package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"termvim/core/internal/protocol"
	"termvim/core/internal/session"
	"termvim/core/internal/store"
	"termvim/core/internal/tunnel"
)

// ---------- harness ----------

type harness struct {
	t      *testing.T
	srv    *Server
	sm     *session.Manager
	st     *store.Store
	sock   string
	token  string
	fake   *fakeTunnel
	webDir string
}

func newHarness(t *testing.T) *harness { return newHarnessCfg(t, nil) }

func newHarnessCfg(t *testing.T, mutate func(*session.Config)) *harness {
	t.Helper()
	dir, err := os.MkdirTemp("", "tv")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	st, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Seed([]protocol.ProfileInfo{{ID: "sh", Name: "sh", Command: "/bin/sh"}}); err != nil {
		t.Fatal(err)
	}
	st.PutSetting("defaultProfile", json.RawMessage(`"sh"`))
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := session.DefaultConfig("test")
	cfg.TerminateGrace = 300 * time.Millisecond
	if mutate != nil {
		mutate(&cfg)
	}
	sm, err := session.NewManager(cfg, st, log)
	if err != nil {
		t.Fatal(err)
	}
	webDir := filepath.Join(dir, "web")
	os.MkdirAll(filepath.Join(webDir, "assets"), 0o755)
	os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<!doctype html><title>Termvim</title>"), 0o644)
	fake := &fakeTunnel{}
	srv := New(Options{Version: "test", Log: log, Store: st, Sessions: sm, WebRoot: webDir, IPCToken: "secret-token",
		Providers: map[string]tunnel.Provider{"fake": fake}})
	sock := filepath.Join(dir, "c.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go srv.ServeIPC(ln)
	t.Cleanup(func() {
		ln.Close()
		srv.Shutdown()
		sm.Shutdown()
		st.Close()
	})
	return &harness{t: t, srv: srv, sm: sm, st: st, sock: sock, token: "secret-token", fake: fake, webDir: webDir}
}

// msgClient is a protocol client usable over IPC or WebSocket.
type msgClient struct {
	t       *testing.T
	sendTxt func([]byte) error
	sendBin func([]byte) error
	mu      sync.Mutex
	nextID  uint64
	waiters map[uint64]chan protocol.Response
	events  chan protocol.Event
	frames  chan protocol.Frame
	closed  chan struct{}
}

type rawResponse struct {
	T     string          `json:"t"`
	ID    uint64          `json:"id"`
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data"`
	Error *protocol.Error `json:"error"`
	Ev    string          `json:"ev"`
}

func newMsgClient(t *testing.T) *msgClient {
	return &msgClient{t: t, waiters: map[uint64]chan protocol.Response{},
		events: make(chan protocol.Event, 256), frames: make(chan protocol.Frame, 4096), closed: make(chan struct{})}
}

func (c *msgClient) onText(b []byte) {
	var r rawResponse
	if err := json.Unmarshal(b, &r); err != nil {
		c.t.Errorf("bad json %q", b)
		return
	}
	if r.T == "res" {
		c.mu.Lock()
		w := c.waiters[r.ID]
		delete(c.waiters, r.ID)
		c.mu.Unlock()
		if w != nil {
			w <- protocol.Response{T: r.T, ID: r.ID, OK: r.OK, Data: r.Data, Error: r.Error}
		}
		return
	}
	select {
	case c.events <- protocol.Event{T: r.T, Ev: r.Ev, Data: r.Data}:
	default:
	}
}

func (c *msgClient) onBinary(b []byte) {
	f, err := protocol.DecodeFrame(b)
	if err != nil {
		c.t.Errorf("bad frame: %v", err)
		return
	}
	f.Data = append([]byte(nil), f.Data...)
	c.frames <- f
}

func (c *msgClient) call(t string, data any) (json.RawMessage, *protocol.Error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan protocol.Response, 1)
	c.waiters[id] = ch
	c.mu.Unlock()
	raw, _ := json.Marshal(data)
	b, _ := json.Marshal(protocol.Request{T: t, ID: id, Data: raw})
	if err := c.sendTxt(b); err != nil {
		return nil, &protocol.Error{Code: "io", Message: err.Error()}
	}
	select {
	case r := <-ch:
		if !r.OK {
			return nil, r.Error
		}
		d, _ := r.Data.(json.RawMessage)
		return d, nil
	case <-c.closed:
		return nil, &protocol.Error{Code: "closed", Message: "connection closed"}
	case <-time.After(10 * time.Second):
		c.t.Fatalf("timeout waiting for %s", t)
		return nil, nil
	}
}

func (c *msgClient) must(t string, data any, out any) {
	c.t.Helper()
	raw, err := c.call(t, data)
	if err != nil {
		c.t.Fatalf("%s: %v", t, err)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			c.t.Fatalf("%s decode: %v", t, err)
		}
	}
}

func (c *msgClient) waitEvent(name string) protocol.Event {
	c.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case ev := <-c.events:
			if ev.Ev == name {
				return ev
			}
		case <-deadline:
			c.t.Fatalf("timeout waiting for event %s", name)
		}
	}
}

// waitOutput accumulates frames for ch until contains(s).
func (c *msgClient) waitOutput(ch uint32, s string) []protocol.Frame {
	c.t.Helper()
	var buf bytes.Buffer
	var got []protocol.Frame
	deadline := time.After(10 * time.Second)
	for {
		select {
		case f := <-c.frames:
			if f.Ch != ch {
				continue
			}
			got = append(got, f)
			buf.Write(f.Data)
			if strings.Contains(buf.String(), s) {
				return got
			}
		case <-deadline:
			c.t.Fatalf("timeout waiting for %q on ch %d; got %q", s, ch, buf.String())
		}
	}
}

func (h *harness) desktop() *msgClient {
	h.t.Helper()
	nc, err := net.Dial("unix", h.sock)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { nc.Close() })
	c := newMsgClient(h.t)
	var wmu sync.Mutex
	write := func(kind byte, b []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		var hdr [5]byte
		binary.BigEndian.PutUint32(hdr[:4], uint32(len(b)+1))
		hdr[4] = kind
		_, err := nc.Write(append(hdr[:], b...))
		return err
	}
	c.sendTxt = func(b []byte) error { return write(ipcKindJSON, b) }
	c.sendBin = func(b []byte) error { return write(ipcKindBinary, b) }
	go func() {
		defer close(c.closed)
		r := bufio.NewReader(nc)
		var hdr [5]byte
		for {
			if _, err := io.ReadFull(r, hdr[:]); err != nil {
				return
			}
			p := make([]byte, binary.BigEndian.Uint32(hdr[:4])-1)
			if _, err := io.ReadFull(r, p); err != nil {
				return
			}
			if hdr[4] == ipcKindJSON {
				c.onText(p)
			} else {
				c.onBinary(p)
			}
		}
	}()
	return c
}

// browser is an HTTP client with a cookie jar and a fixed Origin.
type browser struct {
	t      *testing.T
	base   string
	origin string
	host   string // Host header override
	hc     *http.Client
	csrf   string
}

func newBrowser(t *testing.T, base string) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: base, origin: base, hc: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

func (b *browser) do(method, path string, body any, hdr map[string]string) (int, map[string]any) {
	var rd io.Reader
	if body != nil {
		j, _ := json.Marshal(body)
		rd = bytes.NewReader(j)
	}
	req, _ := http.NewRequest(method, b.base+path, rd)
	if b.origin != "" {
		req.Header.Set("Origin", b.origin)
	}
	if b.host != "" {
		req.Host = b.host
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := b.hc.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	data, _ := io.ReadAll(resp.Body)
	_ = json.Unmarshal(data, &out)
	return resp.StatusCode, out
}

func (b *browser) ws() (*msgClient, *websocket.Conn, error) {
	u, _ := url.Parse(b.base)
	hdr := http.Header{}
	hdr.Set("Origin", b.origin)
	for _, ck := range b.hc.Jar.Cookies(u) {
		hdr.Add("Cookie", ck.Name+"="+ck.Value)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, "ws://"+u.Host+"/ws", &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		if resp != nil {
			return nil, nil, fmt.Errorf("status %d: %w", resp.StatusCode, err)
		}
		return nil, nil, err
	}
	conn.SetReadLimit(protocol.MaxIPCFrame)
	c := newMsgClient(b.t)
	c.sendTxt = func(p []byte) error { return conn.Write(context.Background(), websocket.MessageText, p) }
	c.sendBin = func(p []byte) error { return conn.Write(context.Background(), websocket.MessageBinary, p) }
	go func() {
		defer close(c.closed)
		for {
			typ, p, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			if typ == websocket.MessageText {
				c.onText(p)
			} else {
				c.onBinary(p)
			}
		}
	}()
	c.must("hello", map[string]any{"client": "test"}, nil)
	return c, conn, nil
}

// fakeTunnel is a test double for the provider interface; it serves the
// handler on a loopback port and reports a fake public URL whose host is
// that port, so host checks can be exercised.
type fakeTunnel struct {
	mu       sync.Mutex
	st       protocol.TunnelStatus
	srv      *http.Server
	ln       net.Listener
	started  int
	stopped  int
	failNext bool
}

func (f *fakeTunnel) Name() string { return "fake" }
func (f *fakeTunnel) Detect(context.Context) tunnel.Availability {
	return tunnel.Availability{Provider: "fake", Available: true}
}
func (f *fakeTunnel) Validate(tunnel.Config) error  { return nil }
func (f *fakeTunnel) Status() protocol.TunnelStatus { f.mu.Lock(); defer f.mu.Unlock(); return f.st }
func (f *fakeTunnel) Start(_ context.Context, _ tunnel.Config, h http.Handler, on func(protocol.TunnelStatus)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failNext {
		f.failNext = false
		return protocol.Errf(protocol.CodeBadRequest, "fake failure")
	}
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	f.ln = ln
	f.srv = &http.Server{Handler: h}
	go f.srv.Serve(ln)
	f.started++
	f.st = protocol.TunnelStatus{Provider: "fake", State: tunnel.StateOnline, PublicURL: "https://" + ln.Addr().String()}
	go on(f.st)
	return nil
}
func (f *fakeTunnel) Stop() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.srv != nil {
		f.srv.Close()
	}
	f.stopped++
	f.st = protocol.TunnelStatus{Provider: "fake", State: tunnel.StateStopped}
	return nil
}

// ---------- tests ----------

func (h *harness) desktopReady() *msgClient {
	d := h.desktop()
	d.must("hello", map[string]any{"token": h.token, "client": "desktop"}, nil)
	return d
}

func TestIPCRequiresToken(t *testing.T) {
	h := newHarness(t)
	d := h.desktop()
	if _, err := d.call("tree.get", nil); err == nil || err.Code != protocol.CodeUnauthorized {
		t.Fatalf("request before hello: %v", err)
	}
	d2 := h.desktop()
	if _, err := d2.call("hello", map[string]any{"token": "wrong"}); err == nil {
		t.Fatal("wrong token accepted")
	}
	select {
	case <-d2.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("connection with wrong token not closed")
	}
}

func TestDesktopSessionLifecycle(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	var info protocol.SessionInfo
	d.must("session.create", map[string]any{"ephemeral": true, "start": true, "cols": 80, "rows": 24}, &info)
	if info.Status != protocol.StatusRunning || info.Pid == 0 {
		t.Fatalf("not running: %+v", info)
	}
	var att struct {
		Ch         uint32 `json:"ch"`
		Controller bool   `json:"controller"`
	}
	d.must("attach", map[string]any{"session": info.ID, "cols": 80, "rows": 24, "takeControl": true}, &att)
	if !att.Controller {
		t.Fatal("desktop should control")
	}
	d.sendBin(protocol.EncodeInput(att.Ch, []byte("echo hi-$((40+2))\r")))
	d.waitOutput(att.Ch, "hi-42")
	d.must("session.terminate", map[string]any{"id": info.ID}, nil)
	d.waitEvent("session.exited")
}

// enableRemote turns on local-only remote access and returns the base URL.
func (h *harness) enableRemote(d *msgClient, provider string) protocol.RemoteStatus {
	var st protocol.RemoteStatus
	d.must("remote.enable", map[string]any{"port": 0, "tunnel": map[string]any{"provider": provider}}, &st)
	if !st.Enabled || st.LocalURL == "" {
		h.t.Fatalf("remote not enabled: %+v", st)
	}
	return st
}

// pairBrowser runs the full QR pairing flow and returns a logged-in browser.
func (h *harness) pairBrowser(d *msgClient, base string, grant protocol.Grant) *browser {
	h.t.Helper()
	var pc struct {
		LocalURL string `json:"localUrl"`
	}
	d.must("pairing.create", map[string]any{"ttlSec": 60}, &pc)
	tok := pc.LocalURL[strings.Index(pc.LocalURL, "#t=")+3:]
	b := newBrowser(h.t, base)
	code, body := b.do("POST", "/api/pair/start", map[string]any{"token": tok, "name": "Test Phone"}, nil)
	if code != 200 {
		h.t.Fatalf("pair start %d %v", code, body)
	}
	// Both sides must show the same verification code.
	var req protocol.PairingRequest
	for req.Code != body["code"] {
		ev := d.waitEvent("pairing.request")
		json.Unmarshal(ev.Data.(json.RawMessage), &req)
	}
	// Not approved yet: no access.
	if code, st := b.do("POST", "/api/pair/status", nil, nil); code != 200 || st["state"] != "pending" {
		h.t.Fatalf("status before approval %d %v", code, st)
	}
	if _, _, err := b.ws(); err == nil {
		h.t.Fatal("websocket allowed before approval")
	}
	d.must("pairing.approve", map[string]any{"id": req.ID, "grant": grant}, nil)
	if code, st := b.do("POST", "/api/pair/status", nil, nil); code != 200 || st["state"] != "approved" {
		h.t.Fatalf("status after approval %d %v", code, st)
	}
	code, me := b.do("GET", "/api/me", nil, nil)
	if code != 200 || me["authenticated"] != true {
		h.t.Fatalf("me: %d %v", code, me)
	}
	b.csrf, _ = me["csrf"].(string)
	return b
}

func TestPairingAndSharedSession(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	st := h.enableRemote(d, "none")

	var info protocol.SessionInfo
	d.must("session.create", map[string]any{"name": "Claude Code", "start": true, "cols": 80, "rows": 24}, &info)
	var datt struct{ Ch uint32 }
	d.must("attach", map[string]any{"session": info.ID, "cols": 80, "rows": 24, "takeControl": true}, &datt)
	d.sendBin(protocol.EncodeInput(datt.Ch, []byte("echo from-desktop\r")))
	d.waitOutput(datt.Ch, "from-desktop")

	b := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive"})
	web, _, err := b.ws()
	if err != nil {
		t.Fatal(err)
	}
	var tree struct {
		Sessions []protocol.SessionInfo `json:"sessions"`
	}
	web.must("tree.get", nil, &tree)
	if len(tree.Sessions) != 1 || tree.Sessions[0].Pid != info.Pid {
		t.Fatalf("web sees %+v", tree.Sessions)
	}
	var watt struct {
		Ch         uint32 `json:"ch"`
		Controller bool   `json:"controller"`
	}
	web.must("attach", map[string]any{"session": info.ID, "cols": 40, "rows": 20, "takeControl": true}, &watt)
	if watt.Controller {
		t.Fatal("web stole control from desktop on attach")
	}
	// Snapshot contains the desktop's earlier output.
	fr := web.waitOutput(watt.Ch, "from-desktop")
	if fr[0].Op != protocol.OpSnapshot || fr[0].Cols != 80 {
		t.Fatalf("expected 80-col snapshot first, got op=%d cols=%d", fr[0].Op, fr[0].Cols)
	}
	// Input from the web reaches the same shell and the desktop sees it.
	web.sendBin(protocol.EncodeInput(watt.Ch, []byte("echo from-web-$$\r")))
	want := fmt.Sprintf("from-web-%d", info.Pid)
	web.waitOutput(watt.Ch, want)
	d.waitOutput(datt.Ch, want)
	// Same process: still exactly one session, same pid.
	if got, _ := h.sm.Info(info.ID); got.Pid != info.Pid || got.RemoteClients != 1 {
		t.Fatalf("session changed: %+v", got)
	}
	// Desktop-only operations are refused for the browser.
	for _, op := range []string{"pairing.create", "devices.list", "remote.disable", "settings.put", "group.delete", "session.delete"} {
		if _, err := web.call(op, map[string]any{}); err == nil || err.Code != protocol.CodeForbidden {
			t.Errorf("%s from web: %v", op, err)
		}
	}
	// Resize from the non-controller is ignored until it takes control.
	var rr struct{ Applied bool }
	web.must("resize", map[string]any{"ch": watt.Ch, "cols": 40, "rows": 20}, &rr)
	if rr.Applied {
		t.Fatal("non-controller resize applied")
	}
	web.must("control.take", map[string]any{"ch": watt.Ch, "cols": 40, "rows": 20}, nil)
	web.sendBin(protocol.EncodeInput(watt.Ch, []byte("stty size\r")))
	web.waitOutput(watt.Ch, "20 40")
}

func TestReadOnlyAndScopedDevices(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	st := h.enableRemote(d, "none")
	var a, other protocol.SessionInfo
	d.must("session.create", map[string]any{"name": "A", "start": true}, &a)
	d.must("session.create", map[string]any{"name": "Secret", "start": true}, &other)

	b := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "read", Sessions: []string{a.ID}})
	web, _, err := b.ws()
	if err != nil {
		t.Fatal(err)
	}
	var tree struct {
		Sessions []protocol.SessionInfo `json:"sessions"`
	}
	web.must("tree.get", nil, &tree)
	if len(tree.Sessions) != 1 || tree.Sessions[0].ID != a.ID {
		t.Fatalf("scoped device sees %d sessions", len(tree.Sessions))
	}
	if _, err := web.call("attach", map[string]any{"session": other.ID}); err == nil || err.Code != protocol.CodeForbidden {
		t.Fatalf("attach to unauthorised session: %v", err)
	}
	if _, err := web.call("session.create", map[string]any{"start": true}); err == nil {
		t.Fatal("read-only device created a session")
	}
	var watt struct {
		Ch          uint32 `json:"ch"`
		Interactive bool   `json:"interactive"`
	}
	web.must("attach", map[string]any{"session": a.ID, "mode": "interactive", "takeControl": true}, &watt)
	if watt.Interactive {
		t.Fatal("read-only device got an interactive attachment")
	}
	web.sendBin(protocol.EncodeInput(watt.Ch, []byte("echo SHOULD-NOT-RUN\r")))
	var datt struct{ Ch uint32 }
	d.must("attach", map[string]any{"session": a.ID, "takeControl": true}, &datt)
	d.sendBin(protocol.EncodeInput(datt.Ch, []byte("echo marker\r")))
	frames := d.waitOutput(datt.Ch, "marker")
	for _, f := range frames {
		if bytes.Contains(f.Data, []byte("SHOULD-NOT-RUN")) {
			t.Fatal("read-only input reached the shell")
		}
	}
	if _, err := web.call("session.terminate", map[string]any{"id": a.ID}); err == nil {
		t.Fatal("read-only device terminated a session")
	}
	if _, err := web.call("clear", map[string]any{"ch": watt.Ch}); err == nil || err.Code != protocol.CodeForbidden {
		t.Fatalf("read-only device cleared the screen: %v", err)
	}
	d.must("clear", map[string]any{"ch": datt.Ch}, nil)
}

func TestWebSecurityNegatives(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	st := h.enableRemote(d, "none")

	// Pairing token reuse and garbage tokens.
	var pc struct{ LocalURL string }
	d.must("pairing.create", map[string]any{"ttlSec": 60}, &pc)
	tok := pc.LocalURL[strings.Index(pc.LocalURL, "#t=")+3:]
	b := newBrowser(t, st.LocalURL)
	if code, _ := b.do("POST", "/api/pair/start", map[string]any{"token": tok}, nil); code != 200 {
		t.Fatalf("first use %d", code)
	}
	b2 := newBrowser(t, st.LocalURL)
	if code, _ := b2.do("POST", "/api/pair/start", map[string]any{"token": tok}, nil); code != 401 {
		t.Fatalf("token reuse got %d", code)
	}
	// Cross-origin POST refused.
	evil := newBrowser(t, st.LocalURL)
	evil.origin = "https://evil.example"
	if code, _ := evil.do("POST", "/api/pair/start", map[string]any{"token": "x"}, nil); code != 403 {
		t.Fatalf("cross-origin POST got %d", code)
	}
	evil.origin = ""
	if code, _ := evil.do("POST", "/api/pair/start", map[string]any{"token": "x"}, nil); code != 403 {
		t.Fatalf("POST without Origin got %d", code)
	}
	// DNS rebinding: foreign Host header refused.
	rebind := newBrowser(t, st.LocalURL)
	rebind.host = "attacker.example:80"
	if code, _ := rebind.do("GET", "/api/me", nil, nil); code != http.StatusMisdirectedRequest {
		t.Fatalf("foreign Host got %d", code)
	}
	// Unauthenticated WebSocket refused.
	if _, _, err := newBrowser(t, st.LocalURL).ws(); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("unauthenticated ws: %v", err)
	}
	// Security headers present.
	resp, err := http.Get(st.LocalURL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "script-src 'self'") {
		t.Fatalf("CSP: %q", csp)
	}
	// Paired browser: cross-origin WebSocket refused even with a cookie.
	ok := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive"})
	ok.origin = "http://evil.example"
	if _, _, err := ok.ws(); err == nil {
		t.Fatal("cross-origin websocket accepted")
	}
	ok.origin = ok.base
	// Logout requires CSRF token.
	if code, _ := ok.do("POST", "/api/logout", nil, nil); code != 403 {
		t.Fatalf("logout without csrf got %d", code)
	}
	if code, _ := ok.do("POST", "/api/logout", nil, map[string]string{"X-CSRF-Token": ok.csrf}); code != 200 {
		t.Fatalf("logout got %d", code)
	}
	if _, _, err := ok.ws(); err == nil {
		t.Fatal("websocket after logout")
	}
	// Oversized message closes the connection.
	big := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive"})
	web, _, err := big.ws()
	if err != nil {
		t.Fatal(err)
	}
	web.sendTxt(bytes.Repeat([]byte("x"), protocol.MaxControlMessage+1000))
	select {
	case <-web.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("oversized message did not close the connection")
	}
}

func TestRevokeAndDisableCloseConnections(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	st := h.enableRemote(d, "none")
	b := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive"})
	web, _, err := b.ws()
	if err != nil {
		t.Fatal(err)
	}
	var devs []protocol.DeviceInfo
	d.must("devices.list", nil, &devs)
	if len(devs) != 1 || devs[0].Connected != 1 || devs[0].Name != "Test Phone" {
		t.Fatalf("devices: %+v", devs)
	}
	d.must("device.revoke", map[string]any{"id": devs[0].ID}, nil)
	select {
	case <-web.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("revoked device still connected")
	}
	if _, _, err := b.ws(); err == nil {
		t.Fatal("revoked device reconnected")
	}

	// Temporary device loses access when remote access is disabled; trusted keeps it.
	tmp := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive"})
	trusted := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive", Trusted: true})
	w1, _, err := tmp.ws()
	if err != nil {
		t.Fatal(err)
	}
	d.must("remote.disable", nil, nil)
	select {
	case <-w1.closed:
	case <-time.After(3 * time.Second):
		t.Fatal("web connection survived disable")
	}
	if _, err := http.Get(st.LocalURL + "/api/me"); err == nil {
		t.Fatal("web listener still up after disable")
	}
	st2 := h.enableRemote(d, "none")
	tmp.base, tmp.origin = st2.LocalURL, st2.LocalURL
	trusted.base, trusted.origin = st2.LocalURL, st2.LocalURL
	if _, _, err := tmp.ws(); err == nil {
		t.Fatal("temporary device kept access across disable")
	}
	if _, _, err := trusted.ws(); err != nil {
		t.Fatalf("trusted device lost access: %v", err)
	}
}

func TestTunnelLifecycleAndHostCheck(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	h.fake.failNext = true
	if _, err := d.call("remote.enable", map[string]any{"tunnel": map[string]any{"provider": "fake"}}); err == nil {
		t.Fatal("failed tunnel start reported success")
	}
	var after protocol.RemoteStatus
	d.must("remote.status", nil, &after)
	if after.Enabled {
		t.Fatal("remote enabled despite tunnel failure")
	}
	st := h.enableRemote(d, "fake")
	if st.Tunnel.State != tunnel.StateOnline || st.Tunnel.PublicURL == "" {
		t.Fatalf("tunnel status %+v", st.Tunnel)
	}
	var pc struct{ URL string }
	d.must("pairing.create", nil, &pc)
	if !strings.HasPrefix(pc.URL, st.Tunnel.PublicURL+"/pair#t=") {
		t.Fatalf("public pairing URL %q", pc.URL)
	}
	// The tunnel listener rejects plain-http origins (secure=true there)
	// and serves only the web handler.
	tunnelBase := "http://" + tunnel.HostOf(st.Tunnel.PublicURL)
	b := newBrowser(t, tunnelBase)
	if code, _ := b.do("POST", "/api/pair/start", map[string]any{"token": "x"}, nil); code != 403 {
		t.Fatalf("http origin through tunnel got %d", code)
	}
	b.origin = "https://" + tunnel.HostOf(st.Tunnel.PublicURL)
	if code, _ := b.do("POST", "/api/pair/start", map[string]any{"token": "x"}, nil); code != 401 {
		t.Fatalf("bad token through tunnel got %d", code)
	}
	d.must("remote.disable", nil, nil)
	if h.fake.stopped == 0 {
		t.Fatal("tunnel not stopped")
	}
	if _, err := http.Get(tunnelBase + "/"); err == nil {
		t.Fatal("tunnel listener still serving")
	}
}

func TestGroupDeleteRequiresConfirmation(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	var g protocol.GroupInfo
	d.must("group.create", map[string]any{"name": "Backend"}, &g)
	var sub protocol.GroupInfo
	d.must("group.create", map[string]any{"name": "API", "parentId": g.ID}, &sub)
	var s protocol.SessionInfo
	d.must("session.create", map[string]any{"groupId": sub.ID, "name": "server", "start": true}, &s)
	if _, err := d.call("group.delete", map[string]any{"id": g.ID}); err == nil || err.Code != protocol.CodeConflict {
		t.Fatalf("delete group with running session: %v", err)
	}
	if !h.sm.IsRunning(s.ID) {
		t.Fatal("session killed without confirmation")
	}
	if _, err := d.call("group.update", map[string]any{"id": g.ID, "parentId": sub.ID}); err == nil {
		t.Fatal("group cycle allowed")
	}
	d.must("group.delete", map[string]any{"id": g.ID, "terminate": true}, nil)
	var tree struct {
		Groups   []protocol.GroupInfo   `json:"groups"`
		Sessions []protocol.SessionInfo `json:"sessions"`
	}
	d.must("tree.get", nil, &tree)
	for _, x := range tree.Groups {
		if x.ID == g.ID || x.ID == sub.ID {
			t.Fatal("group not deleted")
		}
	}
	if len(tree.Sessions) != 0 {
		t.Fatal("sessions not deleted")
	}
}

func TestReconnectResume(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	st := h.enableRemote(d, "none")
	var info protocol.SessionInfo
	d.must("session.create", map[string]any{"start": true, "cols": 80, "rows": 24}, &info)
	b := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive"})
	web, conn, err := b.ws()
	if err != nil {
		t.Fatal(err)
	}
	var att struct{ Ch uint32 }
	web.must("attach", map[string]any{"session": info.ID, "takeControl": true, "cols": 80, "rows": 24}, &att)
	web.sendBin(protocol.EncodeInput(att.Ch, []byte("echo before\r")))
	frames := web.waitOutput(att.Ch, "before")
	last := frames[len(frames)-1]
	resume := last.Offset + uint64(len(last.Data))
	// Simulated network drop.
	conn.Close(websocket.StatusGoingAway, "")
	<-web.closed
	start := time.Now()
	web2, _, err := b.ws()
	if err != nil {
		t.Fatal(err)
	}
	var att2 struct{ Ch uint32 }
	web2.must("attach", map[string]any{"session": info.ID, "takeControl": true, "cols": 80, "rows": 24, "resume": resume}, &att2)
	web2.sendBin(protocol.EncodeInput(att2.Ch, []byte("echo after\r")))
	fr := web2.waitOutput(att2.Ch, "after")
	t.Logf("reconnect+resume to first output: %v", time.Since(start))
	if fr[0].Op != protocol.OpOutput || fr[0].Offset != resume {
		t.Fatalf("expected resumed output at %d, got op %d off %d", resume, fr[0].Op, fr[0].Offset)
	}
}

func TestLargeOutputStream(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	var info protocol.SessionInfo
	d.must("session.create", map[string]any{"start": true, "cols": 120, "rows": 40}, &info)
	var att struct{ Ch uint32 }
	d.must("attach", map[string]any{"session": info.ID, "takeControl": true, "cols": 120, "rows": 40}, &att)
	start := time.Now()
	d.sendBin(protocol.EncodeInput(att.Ch, []byte("head -c 20000000 /dev/zero | tr '\\0' 'x' | fold -w 100; echo END-$((6*7))-STREAM\r")))
	var total int
	deadline := time.After(60 * time.Second)
	var tail []byte
	for {
		select {
		case f := <-d.frames:
			total += len(f.Data)
			tail = append(tail, f.Data...)
			if len(tail) > 4096 {
				tail = tail[len(tail)-4096:]
			}
			if bytes.Contains(tail, []byte("END-42-STREAM")) {
				el := time.Since(start)
				t.Logf("received %d MB in %v (%.1f MB/s)", total>>20, el, float64(total)/el.Seconds()/1e6)
				if total < 20_000_000 {
					t.Fatalf("only %d bytes for a 20 MB stream", total)
				}
				return
			}
		case <-deadline:
			t.Fatalf("stream incomplete after %d bytes", total)
		}
	}
}
