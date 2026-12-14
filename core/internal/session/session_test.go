package session

import (
	"bytes"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/store"
	"termvim/core/internal/vtstate"
)

type fixture struct {
	t       *testing.T
	m       *Manager
	st      *store.Store
	groupID string
}

func newFixture(t *testing.T, mutate ...func(*Config)) *fixture {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Seed(nil); err != nil {
		t.Fatal(err)
	}
	gs, _ := st.Groups()
	cfg := DefaultConfig("test")
	cfg.TerminateGrace = 500 * time.Millisecond
	for _, f := range mutate {
		f(&cfg)
	}
	m, err := NewManager(cfg, st, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Shutdown)
	return &fixture{t: t, m: m, st: st, groupID: gs[0].ID}
}

// profile registers a profile running command args and returns its id.
func (f *fixture) profile(command string, args ...string) string {
	id := store.NewID()
	if err := f.st.PutProfile(protocol.ProfileInfo{ID: id, Name: id, Command: command, Args: args}, 0); err != nil {
		f.t.Fatal(err)
	}
	return id
}

func (f *fixture) create(profileID string, ephemeral bool, cols, rows int) protocol.SessionInfo {
	info, err := f.m.Create(CreateOptions{GroupID: f.groupID, ProfileID: profileID, Ephemeral: ephemeral, Start: true, Cols: cols, Rows: rows})
	if err != nil {
		f.t.Fatal(err)
	}
	return info
}

// client collects frames for one subscriber and mirrors them into a
// headless terminal, like a real client would.
type client struct {
	t      *testing.T
	mu     sync.Mutex
	sub    *Subscriber
	frames []protocol.Frame
	term   *vtstate.Terminal
	raw    bytes.Buffer
	wake   chan struct{}
	ctrl   bool
}

func (f *fixture) attach(id string, o AttachOptions) *client {
	c := &client{t: f.t, wake: make(chan struct{}, 1)}
	o.Notify = func() {
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
	o.OnControl = func(b bool) { c.mu.Lock(); c.ctrl = b; c.mu.Unlock() }
	if o.Cols == 0 {
		o.Cols, o.Rows = 80, 24
	}
	sub, err := f.m.Attach(id, false, o)
	if err != nil {
		f.t.Fatal(err)
	}
	c.sub = sub
	c.term = vtstate.New(o.Cols, o.Rows, 1000, nil)
	return c
}

func (c *client) pump() {
	for _, b := range c.sub.Drain() {
		fr, err := protocol.DecodeFrame(b)
		if err != nil {
			c.t.Fatal(err)
		}
		c.mu.Lock()
		c.frames = append(c.frames, fr)
		switch fr.Op {
		case protocol.OpSnapshot:
			c.term.Close()
			c.term = vtstate.New(int(fr.Cols), int(fr.Rows), 1000, nil)
			c.term.Write(fr.Data)
			c.raw.Write(fr.Data)
		case protocol.OpOutput:
			c.term.Write(fr.Data)
			c.raw.Write(fr.Data)
		case protocol.OpResize:
			c.term.Resize(int(fr.Cols), int(fr.Rows))
		}
		c.mu.Unlock()
	}
}

// waitFor pumps until cond holds on the mirrored screen text or raw bytes.
func (c *client) waitFor(desc string, cond func(screen, raw string) bool) {
	c.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		c.pump()
		c.mu.Lock()
		ok := cond(c.term.PlainText(), c.raw.String())
		c.mu.Unlock()
		if ok {
			return
		}
		select {
		case <-c.wake:
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			c.mu.Lock()
			defer c.mu.Unlock()
			c.t.Fatalf("timeout waiting for %s; screen=%q", desc, c.term.PlainText())
		}
	}
}

func contains(s string) func(string, string) bool {
	return func(screen, raw string) bool { return strings.Contains(raw, s) }
}

func TestOutputInputAndEcho(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/cat"), true, 80, 24)
	c := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true})
	if err := c.sub.Input([]byte("hello termvim\r")); err != nil {
		t.Fatal(err)
	}
	c.waitFor("echo", contains("hello termvim"))
	if c.frames[0].Op != protocol.OpSnapshot {
		t.Fatalf("first frame should be a snapshot, got op %d", c.frames[0].Op)
	}
}

func TestReadOnlyCannotInputOrResize(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/cat"), true, 80, 24)
	c := f.attach(info.ID, AttachOptions{Interactive: false, TakeControl: true})
	if err := c.sub.Input([]byte("x")); err == nil {
		t.Fatal("read-only input accepted")
	}
	if c.sub.Resize(40, 10) {
		t.Fatal("read-only resize applied")
	}
	if c.sub.IsController() {
		t.Fatal("read-only attachment became controller")
	}
	if c.sub.TakeControl(40, 10) == nil {
		t.Fatal("read-only take control allowed")
	}
}

func TestResizePolicy(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/sh"), true, 80, 24)
	desk := f.attach(info.ID, AttachOptions{Interactive: true, Desktop: true, TakeControl: true, Cols: 80, Rows: 24})
	phone := f.attach(info.ID, AttachOptions{Interactive: true, Remote: true, TakeControl: true, Cols: 40, Rows: 20})
	desk.waitFor("initial snapshot", func(string, string) bool { return len(desk.frames) > 0 })
	if !desk.sub.IsController() || phone.sub.IsController() {
		t.Fatal("first attacher should control")
	}
	if phone.sub.Resize(40, 20) {
		t.Fatal("non-controller resize applied")
	}
	if err := phone.sub.TakeControl(40, 20); err != nil {
		t.Fatal(err)
	}
	if !phone.sub.IsController() || desk.sub.IsController() {
		t.Fatal("take control did not transfer")
	}
	if err := phone.sub.Input([]byte("stty size\r")); err != nil {
		t.Fatal(err)
	}
	phone.waitFor("stty 20 40", contains("20 40"))
	desk.waitFor("resync snapshot on desktop", func(string, string) bool {
		// waitFor already holds desk.mu.
		for _, fr := range desk.frames[1:] {
			if fr.Op == protocol.OpSnapshot && fr.Cols == 40 && fr.Rows == 20 {
				return true
			}
		}
		return false
	})
	// Every client converges on the core's screen after a resize.
	live := f.m.Live(info.ID)
	desk.waitFor("desktop matches core after resize", func(string, string) bool {
		return desk.term.PlainText() == live.PlainText()
	})
	// Desktop typing reclaims control at its own size.
	desk.sub.Resize(80, 24) // remembered, not applied
	if err := desk.sub.Input([]byte("stty size\r")); err != nil {
		t.Fatal(err)
	}
	desk.waitFor("stty 24 80", contains("24 80"))
	if !desk.sub.IsController() {
		t.Fatal("desktop input did not reclaim control")
	}
}

func TestSnapshotReproducesScreen(t *testing.T) {
	f := newFixture(t)
	script := `printf '\033[31mred\033[0m line\r\n'; i=0; while [ $i -lt 60 ]; do echo "scroll $i"; i=$((i+1)); done; ` +
		`printf '\033[?1h\033[?2004h\033[?1049h\033[2J\033[Hfull screen app\033[5;10Hcursor here'; sleep 30`
	info := f.create(f.profile("/bin/sh", "-c", script), true, 80, 24)
	first := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true})
	first.waitFor("app drawn", func(screen, _ string) bool { return strings.Contains(screen, "cursor here") })

	late := f.attach(info.ID, AttachOptions{Interactive: false, Remote: true})
	late.waitFor("late joiner screen", func(screen, _ string) bool { return strings.Contains(screen, "cursor here") })
	s := f.m.Live(info.ID)
	if got, want := late.term.PlainText(), s.PlainText(); got != want {
		t.Fatalf("snapshot mismatch\n got %q\nwant %q", got, want)
	}
	if !late.term.AltScreen() {
		t.Fatal("alt screen not restored")
	}
	snap := string(late.frames[0].Data)
	for _, seq := range []string{"\x1b[?1h", "\x1b[?2004h", "\x1b[?1049h", "\x1b[5;21H"} {
		if !strings.Contains(snap, seq) {
			t.Errorf("snapshot missing %q", seq)
		}
	}
}

func TestSlowClientGetsResync(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.PendingLimit = 64 << 10 })
	info := f.create(f.profile("/bin/sh", "-c", `i=0; while [ $i -lt 20000 ]; do echo "line $i padding padding padding"; i=$((i+1)); done; echo DONE; sleep 30`), true, 80, 24)
	fast := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true})
	slow := f.attach(info.ID, AttachOptions{Interactive: false})
	fast.waitFor("fast done", func(screen, _ string) bool { return strings.Contains(screen, "DONE") })
	// The slow client never drained; its backlog must be bounded.
	slow.sub.mu.Lock()
	backlog, need := slow.sub.bytes, slow.sub.needSnapshot
	slow.sub.mu.Unlock()
	if backlog > 64<<10 || !need {
		t.Fatalf("slow client backlog=%d needSnapshot=%v", backlog, need)
	}
	slow.waitFor("slow resync", func(screen, _ string) bool { return strings.Contains(screen, "DONE") })
	if slow.frames[0].Op != protocol.OpSnapshot {
		t.Fatal("slow client did not receive a snapshot")
	}
}

func TestResumeFromOffset(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/cat"), true, 80, 24)
	a := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true})
	// Drain the initial snapshot first: it is rendered lazily at drain time,
	// so input sent before that would be folded into it.
	a.waitFor("initial snapshot", func(string, string) bool { return len(a.frames) > 0 })
	a.sub.Input([]byte("one\r"))
	a.waitFor("one", contains("one"))
	a.mu.Lock()
	last := a.frames[len(a.frames)-1]
	resume := last.Offset // a snapshot resumes at its own offset
	if last.Op == protocol.OpOutput {
		resume += uint64(len(last.Data))
	}
	a.mu.Unlock()
	a.sub.Detach()

	b := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true, Resume: &resume})
	b.sub.Input([]byte("two\r"))
	b.waitFor("two", contains("two"))
	if b.frames[0].Op != protocol.OpOutput || b.frames[0].Offset != resume {
		t.Fatalf("expected resumed output at %d, got op=%d off=%d", resume, b.frames[0].Op, b.frames[0].Offset)
	}
	stale := uint64(0)
	c := f.attach(info.ID, AttachOptions{Resume: &stale})
	c.pump()
	if len(c.frames) == 0 {
		c.waitFor("any", func(string, string) bool { return len(c.frames) > 0 })
	}
	// offset 0 is still in the ring here, so resume is fine; a future offset is not.
	future := resume + 1<<30
	d := f.attach(info.ID, AttachOptions{Resume: &future})
	d.waitFor("snapshot", func(string, string) bool { return len(d.frames) > 0 })
	if d.frames[0].Op != protocol.OpSnapshot {
		t.Fatal("invalid resume offset should produce a snapshot")
	}
}

func TestExitDetectionAndEphemeralReap(t *testing.T) {
	f := newFixture(t)
	exited := make(chan int, 1)
	f.m.SetEmitter(func(ev protocol.Event, id string) {
		if ev.Ev == "session.exited" {
			exited <- ev.Data.(map[string]any)["exitCode"].(int)
		}
	})
	info := f.create(f.profile("/bin/sh", "-c", "echo bye; exit 3"), true, 80, 24)
	select {
	case code := <-exited:
		if code != 3 {
			t.Fatalf("exit code %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no exit event")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := f.m.Info(info.ID); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("ephemeral session not reaped")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestSavedSessionSurvivesExitAndRestarts(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/cat"), false, 80, 24)
	c := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true})
	if err := f.m.Terminate(info.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		i, _ := f.m.Info(info.ID)
		if i.Status == protocol.StatusExited {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("status %s", i.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := f.m.Start(info.ID, 80, 24); err != nil {
		t.Fatal(err)
	}
	c.sub.Input([]byte("again\r"))
	c.waitFor("restarted", contains("again"))
	c.sub.Detach()
	defs, _ := f.st.SessionDefs()
	if len(defs) != 1 {
		t.Fatalf("saved definition missing: %d", len(defs))
	}
}

func TestDeleteRunningRequiresConfirmation(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/cat"), false, 80, 24)
	err := f.m.Delete(info.ID, false)
	if pe, ok := err.(*protocol.Error); !ok || pe.Code != protocol.CodeConflict {
		t.Fatalf("expected conflict, got %v", err)
	}
	if !f.m.IsRunning(info.ID) {
		t.Fatal("session was killed without confirmation")
	}
	if err := f.m.Delete(info.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentClients(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/cat"), true, 80, 24)
	var clients []*client
	for i := 0; i < 8; i++ {
		clients = append(clients, f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: i == 0}))
	}
	var wg sync.WaitGroup
	for i, c := range clients {
		wg.Add(1)
		go func(i int, c *client) {
			defer wg.Done()
			c.sub.Input([]byte("msg" + string(rune('a'+i)) + "\r"))
		}(i, c)
	}
	wg.Wait()
	for _, c := range clients {
		for i := range clients {
			c.waitFor("all messages", contains("msg"+string(rune('a'+i))))
		}
	}
}

func TestClearWhileProgramRuns(t *testing.T) {
	f := newFixture(t)
	script := `i=0; while [ $i -lt 60 ]; do echo "scroll $i"; i=$((i+1)); done; printf 'partial'; exec sleep 30`
	info := f.create(f.profile("/bin/sh", "-c", script), true, 80, 24)
	c := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true})
	c.waitFor("output", func(screen, _ string) bool { return strings.Contains(screen, "partial") })
	// The foreground program is sleep, not a shell: only the rows above the
	// cursor and the scrollback go, and the cursor line stays.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, name := f.m.Foreground(info.ID); name == "sleep" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("sleep never took the terminal")
		}
	}
	if err := c.sub.Clear(); err != nil {
		t.Fatal(err)
	}
	c.waitFor("cleared", func(screen, _ string) bool { return !strings.Contains(screen, "scroll") })
	if got := strings.TrimRight(c.term.PlainText(), " \n"); got != "partial" {
		t.Fatalf("client screen %q, want only the cursor line", got)
	}
	if got, err := f.m.RecentText(info.ID, 0); err != nil || got != "partial" {
		t.Fatalf("core scrollback and screen %q (%v), want only the cursor line", got, err)
	}
	late := f.attach(info.ID, AttachOptions{Interactive: false})
	late.waitFor("late snapshot", func(screen, _ string) bool { return strings.Contains(screen, "partial") })
	if strings.Contains(string(late.frames[0].Data), "scroll") {
		t.Fatal("snapshot after clear still has the old output")
	}
	if err := late.sub.Clear(); err == nil {
		t.Fatal("read-only attachment cleared the screen")
	}
}

func TestClearLeavesFullScreenProgramsAlone(t *testing.T) {
	f := newFixture(t)
	script := `printf '\033[?1049h\033[2J\033[Hfull screen app'; sleep 30`
	info := f.create(f.profile("/bin/sh", "-c", script), true, 80, 24)
	c := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true})
	c.waitFor("app drawn", func(screen, _ string) bool { return strings.Contains(screen, "full screen app") })
	before := c.raw.Len()
	if err := c.sub.Clear(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	c.pump()
	if c.raw.Len() != before || !strings.Contains(c.term.PlainText(), "full screen app") {
		t.Fatalf("clear touched a full-screen program: screen %q", c.term.PlainText())
	}
}

// A client that makes the terminal shorter must not cost anyone the line the
// cursor is on (here a program's partial output on the bottom row).
func TestShrinkKeepsCursorLineForEveryClient(t *testing.T) {
	f := newFixture(t)
	script := `i=0; while [ $i -lt 40 ]; do echo "line $i"; i=$((i+1)); done; printf 'still running...'; exec sleep 30`
	info := f.create(f.profile("/bin/sh", "-c", script), true, 80, 24)
	desk := f.attach(info.ID, AttachOptions{Interactive: true, Desktop: true, TakeControl: true, Cols: 80, Rows: 24})
	viewer := f.attach(info.ID, AttachOptions{Interactive: false, Remote: true})
	desk.waitFor("output", func(screen, _ string) bool { return strings.Contains(screen, "still running...") })
	if !desk.sub.Resize(80, 20) {
		t.Fatal("controller resize not applied")
	}
	for _, c := range []*client{desk, viewer} {
		c.waitFor("snapshot at the new size", func(string, string) bool {
			last := c.frames[len(c.frames)-1]
			return last.Op == protocol.OpSnapshot && last.Rows == 20
		})
		rows := strings.Split(c.term.PlainText(), "\n")
		if got := strings.TrimRight(rows[19], " "); got != "still running..." {
			t.Fatalf("bottom row after shrinking is %q, want the partial line; screen %q", got, rows)
		}
		if got := strings.TrimRight(rows[18], " "); got != "line 39" {
			t.Fatalf("row above the cursor is %q, want line 39", got)
		}
	}
	if got, want := desk.term.PlainText(), f.m.Live(info.ID).PlainText(); got != want {
		t.Fatalf("client and core differ after shrinking\n got %q\nwant %q", got, want)
	}
}
