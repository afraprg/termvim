package server

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/coder/websocket"

	"termvim/core/internal/auth"
	"termvim/core/internal/protocol"
)

// webHandler serves the remote web app, its small JSON API and the session
// WebSocket. One instance exists per listener; `via` and `secure` come from
// the listener that accepted the connection, never from request headers.
type webHandler struct {
	srv    *Server
	via    string
	secure bool // TLS terminated at a tunnel edge
	hostOK func(host string) bool
}

func (s *Server) webHandler(via string, secure bool, hostOK func(string) bool) http.Handler {
	return &webHandler{srv: s, via: via, secure: secure, hostOK: hostOK}
}

func (h *webHandler) cookieName(base string) string {
	if h.secure {
		return "__Host-" + base
	}
	return base
}

func (h *webHandler) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: h.cookieName(name), Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: h.secure, SameSite: http.SameSiteStrictMode,
	})
}

func (h *webHandler) cookie(r *http.Request, name string) string {
	c, err := r.Cookie(h.cookieName(name))
	if err != nil {
		return ""
	}
	return c.Value
}

func (h *webHandler) securityHeaders(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	ws := "ws://" + r.Host
	if h.secure {
		ws = "wss://" + r.Host
		hd.Set("Strict-Transport-Security", "max-age=31536000")
	}
	hd.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
		"img-src 'self' data: blob:; font-src 'self' data:; connect-src 'self' "+ws+"; worker-src 'self' blob:; "+
		"manifest-src 'self'; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	hd.Set("X-Content-Type-Options", "nosniff")
	hd.Set("X-Frame-Options", "DENY")
	hd.Set("Referrer-Policy", "no-referrer")
	hd.Set("Cross-Origin-Opener-Policy", "same-origin")
	hd.Set("Cross-Origin-Resource-Policy", "same-origin")
	hd.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=()")
}

func (h *webHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.securityHeaders(w, r)
	// Host allow-list: defeats DNS rebinding against the loopback listener
	// and requests for other names through the tunnel.
	if !h.hostOK(r.Host) {
		http.Error(w, "misdirected request", http.StatusMisdirectedRequest)
		return
	}
	switch {
	case r.URL.Path == "/ws":
		h.serveWS(w, r)
	case strings.HasPrefix(r.URL.Path, "/api/"):
		w.Header().Set("Cache-Control", "no-store")
		h.serveAPI(w, r)
	default:
		h.serveStatic(w, r)
	}
}

// originOK requires a same-origin Origin header (CSRF and cross-site
// WebSocket hijacking protection).
func (h *webHandler) originOK(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	scheme := "http"
	if h.secure {
		scheme = "https"
	}
	return u.Scheme == scheme && u.Host == r.Host
}

// remoteAddr is the client address used for pairing rate limits and shown
// on the approval card. Behind a tunnel, only the header that provider's
// edge sets itself is trusted: other forwarding headers are client-supplied
// and pass straight through the tunnel.
func (h *webHandler) remoteAddr(r *http.Request) string {
	switch h.via {
	case "cloudflare":
		// Cloudflare overwrites CF-Connecting-IP with the connecting client.
		if v := strings.TrimSpace(r.Header.Get("Cf-Connecting-Ip")); v != "" {
			return v
		}
	case "ngrok":
		// ngrok appends the client address to X-Forwarded-For; any earlier
		// entries came from the client.
		if vs := r.Header.Values("X-Forwarded-For"); len(vs) > 0 {
			parts := strings.Split(vs[len(vs)-1], ",")
			if v := strings.TrimSpace(parts[len(parts)-1]); v != "" {
				return v
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	pe := protocol.AsError(err)
	status := http.StatusInternalServerError
	switch pe.Code {
	case protocol.CodeBadRequest, protocol.CodeTooLarge:
		status = http.StatusBadRequest
	case protocol.CodeUnauthorized:
		status = http.StatusUnauthorized
	case protocol.CodeForbidden:
		status = http.StatusForbidden
	case protocol.CodeNotFound:
		status = http.StatusNotFound
	case protocol.CodeRateLimited:
		status = http.StatusTooManyRequests
	case protocol.CodeConflict:
		status = http.StatusConflict
	}
	writeJSON(w, status, map[string]any{"error": pe})
}

func (h *webHandler) principal(r *http.Request) (*auth.Principal, error) {
	return h.srv.auth.Authenticate(h.cookie(r, "tv_auth"))
}

func (h *webHandler) serveAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && !h.originOK(r) {
		writeErr(w, protocol.Errf(protocol.CodeForbidden, "cross-origin request refused"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	switch r.Method + " " + r.URL.Path {
	case "GET /api/me":
		p, err := h.principal(r)
		if err != nil {
			writeJSON(w, http.StatusOK, map[string]any{"authenticated": false})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"authenticated": true, "csrf": h.srv.auth.CSRFToken(p),
			"device": map[string]any{"id": p.DeviceID, "name": p.DeviceName, "mode": p.Mode,
				"canCreate": p.CanCreate, "trusted": p.Trusted, "expiresAt": p.ExpiresAt},
		})
	case "POST /api/pair/start":
		var body struct {
			Token string `json:"token"`
			Name  string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeErr(w, protocol.Errf(protocol.CodeBadRequest, "invalid body"))
			return
		}
		secret, req, err := h.srv.auth.StartPairing(body.Token, body.Name, r.UserAgent(), h.remoteAddr(r), h.via)
		if err != nil {
			writeErr(w, err)
			return
		}
		h.setCookie(w, "tv_pair", secret, int((5 * time.Minute).Seconds()))
		writeJSON(w, http.StatusOK, map[string]any{"code": req.Code, "expiresAt": req.ExpiresAt})
	case "POST /api/pair/status":
		secret := h.cookie(r, "tv_pair")
		if secret == "" {
			writeErr(w, protocol.Errf(protocol.CodeNotFound, "no pairing request"))
			return
		}
		res, err := h.srv.auth.PairingStatus(secret)
		if err != nil {
			h.setCookie(w, "tv_pair", "", -1)
			writeErr(w, err)
			return
		}
		if res.State != auth.StatePending {
			h.setCookie(w, "tv_pair", "", -1)
		}
		if res.AuthToken != "" {
			maxAge := int(res.ExpiresAt - time.Now().Unix())
			h.setCookie(w, "tv_auth", res.AuthToken, maxAge)
		}
		writeJSON(w, http.StatusOK, map[string]any{"state": res.State, "code": res.Code})
	case "POST /api/logout":
		p, err := h.principal(r)
		if err != nil {
			writeErr(w, err)
			return
		}
		if !h.srv.auth.CheckCSRF(p, r.Header.Get("X-CSRF-Token")) {
			writeErr(w, protocol.Errf(protocol.CodeForbidden, "invalid CSRF token"))
			return
		}
		h.srv.auth.Logout(p)
		h.setCookie(w, "tv_auth", "", -1)
		h.srv.disconnectDevice(p.DeviceID, "logged out")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	default:
		writeErr(w, protocol.Errf(protocol.CodeNotFound, "not found"))
	}
}

// ---- WebSocket ----

type wsTransport struct{ c *websocket.Conn }

func (t *wsTransport) WriteText(ctx context.Context, b []byte) error {
	return t.c.Write(ctx, websocket.MessageText, b)
}
func (t *wsTransport) WriteBinary(ctx context.Context, b []byte) error {
	return t.c.Write(ctx, websocket.MessageBinary, b)
}
func (t *wsTransport) Close(reason string) {
	if len(reason) > 100 {
		reason = reason[:100]
	}
	_ = t.c.Close(websocket.StatusPolicyViolation, reason)
}

func (h *webHandler) serveWS(w http.ResponseWriter, r *http.Request) {
	p, err := h.principal(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	if !h.originOK(r) {
		writeErr(w, protocol.Errf(protocol.CodeForbidden, "cross-origin WebSocket refused"))
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		OriginPatterns:  []string{r.Host},
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		return
	}
	ws.SetReadLimit(protocol.MaxControlMessage + 64)
	c := newConn(h.srv, &wsTransport{ws}, false, h.via, p)
	h.srv.addConn(c)
	go c.writeLoop()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		t := time.NewTicker(25 * time.Second) // keeps tunnels from idling out
		defer t.Stop()
		for {
			select {
			case <-c.done:
				return
			case <-t.C:
				pctx, pc := context.WithTimeout(ctx, 15*time.Second)
				err := ws.Ping(pctx)
				pc()
				if err != nil {
					c.close("ping timeout")
					return
				}
			}
		}
	}()
	for {
		typ, b, err := ws.Read(ctx)
		if err != nil {
			c.close("read: closed")
			return
		}
		if typ == websocket.MessageText {
			c.handleText(b)
		} else {
			c.handleBinary(b)
		}
	}
}

// ---- static files ----

func (h *webHandler) serveStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	root := h.srv.webRoot
	if root == "" {
		http.Error(w, "web app not bundled", http.StatusNotFound)
		return
	}
	p := path.Clean("/" + r.URL.Path)
	full := filepath.Join(root, filepath.FromSlash(p))
	st, err := os.Stat(full)
	if err != nil || st.IsDir() {
		if strings.HasPrefix(p, "/assets/") || path.Ext(p) != "" && p != "/" {
			http.NotFound(w, r)
			return
		}
		full = filepath.Join(root, "index.html") // SPA route
	}
	f, err := os.Open(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err = f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if strings.HasPrefix(p, "/assets/") {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, filepath.Base(full), st.ModTime(), f)
}
