package session

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/ptyproc"
	"termvim/core/internal/vtstate"
)

// Session is a live (running or exited) terminal session.
type Session struct {
	m  *Manager
	id string

	mu             sync.Mutex
	proc           *ptyproc.Process
	term           *vtstate.Terminal
	ring           *ring
	offset         uint64 // total bytes published
	sizeChangedAt  uint64 // offset of the last PTY resize
	carry          []byte
	carryGen       uint64
	subs           map[*Subscriber]struct{}
	controller     *Subscriber
	cols, rows     int
	status         string
	exitCode       *int
	title          string
	cwd            string
	updatePending  bool
	compactPending bool // a scrollback compaction is scheduled
	track          tracker
	shell          string

	hasController atomic.Bool
	replies       chan []byte
	done          chan struct{}
	doneOnce      sync.Once

	// Activity for session lists (see refreshActivityLocked).
	actBusy    bool
	actProgram string
	actSince   time.Time
	actPending bool
}

func newSession(m *Manager, id string) *Session {
	s := &Session{
		m:       m,
		id:      id,
		ring:    newRing(m.cfg.RingBytes),
		subs:    make(map[*Subscriber]struct{}),
		status:  protocol.StatusStopped,
		replies: make(chan []byte, 64),
		done:    make(chan struct{}),
	}
	go s.replyLoop()
	return s
}

// ID returns the session id.
func (s *Session) ID() string { return s.id }

// start spawns the process. Called without s.mu held.
func (s *Session) start(spec ptyproc.Spec) error {
	proc, err := ptyproc.Start(spec)
	if err != nil {
		return err
	}
	term := vtstate.New(int(spec.Cols), int(spec.Rows), s.m.cfg.ScrollbackLines, s.queueReply)
	readerDone := make(chan struct{})

	s.mu.Lock()
	oldTerm := s.term
	s.proc = proc
	s.term = term
	s.cols, s.rows = int(spec.Cols), int(spec.Rows)
	s.sizeChangedAt = s.offset
	s.status = protocol.StatusRunning
	s.exitCode = nil
	s.carry = nil
	s.title = ""
	s.track = tracker{}
	s.actBusy, s.actProgram, s.actSince = false, "", time.Now()
	s.shell = spec.Command
	// A restart replaces the screen: everyone resynchronises.
	for sub := range s.subs {
		sub.requestSnapshot()
	}
	s.mu.Unlock()
	if oldTerm != nil {
		oldTerm.Close()
	}

	go s.readLoop(proc, readerDone)
	go s.waitLoop(proc, readerDone)
	go s.activityLoop(proc)
	return nil
}

func (s *Session) queueReply(b []byte) {
	select {
	case <-s.done:
	case s.replies <- b:
	default: // drop rather than block the emulator
	}
}

// replyLoop forwards the headless emulator's query replies to the program
// only when no client controls the session (the controller's terminal
// answers otherwise).
func (s *Session) replyLoop() {
	for {
		select {
		case <-s.done:
			return
		case r := <-s.replies:
			if s.hasController.Load() {
				continue
			}
			s.mu.Lock()
			p := s.proc
			running := s.status == protocol.StatusRunning
			s.mu.Unlock()
			if running && p != nil {
				_, _ = p.Write(r)
			}
		}
	}
}

// readLoop drains the PTY as fast as the program writes and hands the bytes
// to a processing goroutine. macOS PTYs return small reads (~170 bytes on
// average under load) and have a small kernel buffer, so processing inline
// would stall the program while the emulator runs; batching also amortises
// per-write costs. The queue is bounded, so a program that outpaces the
// emulator is still throttled by the PTY.
func (s *Session) readLoop(proc *ptyproc.Process, done chan struct{}) {
	defer close(done)
	q := newInputQueue(1 << 20)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		var batch []byte
		for {
			var more bool
			batch, more = q.take(batch[:0])
			if len(batch) > 0 {
				s.ingest(proc, batch)
			}
			if !more {
				return
			}
			if cap(batch) > 4<<20 {
				batch = nil // do not pin a large buffer after a burst
			}
		}
	}()
	buf := make([]byte, 32<<10)
	for {
		n, err := proc.Read(buf)
		if n > 0 {
			q.put(buf[:n])
		}
		if err != nil {
			break
		}
	}
	q.close()
	<-finished // everything read is processed before the exit is reported
}

// inputQueue is a bounded byte queue between the PTY reader and the
// processor.
type inputQueue struct {
	mu     sync.Mutex
	cond   sync.Cond
	buf    []byte
	max    int
	closed bool
}

func newInputQueue(max int) *inputQueue {
	q := &inputQueue{max: max}
	q.cond.L = &q.mu
	return q
}

func (q *inputQueue) put(p []byte) {
	q.mu.Lock()
	for len(q.buf) > 0 && len(q.buf)+len(p) > q.max {
		q.cond.Wait()
	}
	q.buf = append(q.buf, p...)
	q.cond.Broadcast()
	q.mu.Unlock()
}

// take appends everything queued to dst; more is false once the queue is
// closed and drained.
func (q *inputQueue) take(dst []byte) (out []byte, more bool) {
	q.mu.Lock()
	for len(q.buf) == 0 && !q.closed {
		q.cond.Wait()
	}
	out = append(dst, q.buf...)
	q.buf = q.buf[:0]
	more = !q.closed
	q.cond.Broadcast()
	q.mu.Unlock()
	return out, more
}

func (q *inputQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.cond.Broadcast()
	q.mu.Unlock()
}

func (s *Session) ingest(proc *ptyproc.Process, p []byte) {
	s.mu.Lock()
	if s.proc != proc {
		s.mu.Unlock()
		return
	}
	data := p
	if len(s.carry) > 0 {
		data = append(s.carry, p...)
		s.carry = nil
	}
	safe, rest := vtstate.SplitSafe(data)
	if len(rest) > 0 {
		s.carry = append([]byte(nil), rest...)
		s.carryGen++
		gen := s.carryGen
		time.AfterFunc(25*time.Millisecond, func() { s.flushCarry(gen) })
	}
	if len(safe) > 0 {
		s.publishLocked(safe)
	}
	s.mu.Unlock()
}

func (s *Session) flushCarry(gen uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.carryGen == gen && len(s.carry) > 0 {
		c := s.carry
		s.carry = nil
		s.publishLocked(c)
	}
}

// publishLocked feeds the emulator, the ring and every subscriber.
func (s *Session) publishLocked(data []byte) {
	s.term.Write(data)
	if !s.compactPending && s.term.PendingScrollback() > 0 {
		// Move scrolled-off lines out of the emulator's cell storage soon,
		// batched so a flood costs at most a few compactions per second.
		s.compactPending = true
		time.AfterFunc(250*time.Millisecond, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.compactPending = false
			if s.term != nil {
				s.term.Compact()
			}
		})
	}
	s.trackLocked(data)
	s.ring.write(data)
	off := s.offset
	s.offset += uint64(len(data))
	for sub := range s.subs {
		sub.pushOutput(off, data)
	}
	if t := s.term.Title(); t != s.title {
		s.title = t
		s.scheduleUpdateLocked()
	}
	if c := s.term.Cwd(); c != s.cwd {
		s.cwd = c
		s.scheduleUpdateLocked()
	}
}

// scheduleUpdateLocked coalesces session.updated events (titles can change
// many times per second, e.g. spinners).
func (s *Session) scheduleUpdateLocked() {
	if s.updatePending {
		return
	}
	s.updatePending = true
	time.AfterFunc(150*time.Millisecond, func() {
		s.mu.Lock()
		s.updatePending = false
		s.mu.Unlock()
		s.m.emitUpdated(s.id)
	})
}

func (s *Session) waitLoop(proc *ptyproc.Process, readerDone chan struct{}) {
	<-proc.Done()
	select {
	case <-readerDone:
	case <-time.After(300 * time.Millisecond):
	}
	s.mu.Lock()
	if s.proc != proc {
		s.mu.Unlock()
		return
	}
	if len(s.carry) > 0 {
		c := s.carry
		s.carry = nil
		s.publishLocked(c)
	}
	code := proc.ExitCode()
	s.status = protocol.StatusExited
	s.exitCode = &code
	empty := len(s.subs) == 0
	s.mu.Unlock()
	_ = proc.Close()

	s.m.emit(protocol.NewEvent("session.exited", map[string]any{"id": s.id, "exitCode": code}), s.id)
	if empty {
		s.m.reap(s)
	}
	s.m.emitUpdated(s.id)
}

// AttachOptions configures a new attachment.
type AttachOptions struct {
	Ch          uint32
	Interactive bool
	Remote      bool
	Desktop     bool
	DeviceID    string
	TakeControl bool
	Cols, Rows  int
	Resume      *uint64
	Notify      func()
	OnControl   func(bool)
}

func (s *Session) attach(o AttachOptions) *Subscriber {
	sub := &Subscriber{
		Ch: o.Ch, Interactive: o.Interactive, Remote: o.Remote, Desktop: o.Desktop, DeviceID: o.DeviceID,
		s: s, notify: o.Notify, onControl: o.OnControl, limit: s.m.cfg.PendingLimit,
		wantCols: o.Cols, wantRows: o.Rows,
	}
	if sub.notify == nil {
		sub.notify = func() {}
	}
	if sub.onControl == nil {
		sub.onControl = func(bool) {}
	}
	s.mu.Lock()
	sub.needSnapshot = true
	if o.Resume != nil && *o.Resume >= s.sizeChangedAt {
		if data, ok := s.ring.since(*o.Resume); ok {
			sub.needSnapshot = false
			if len(data) > 0 {
				sub.items = []item{{op: protocol.OpOutput, off: *o.Resume, data: data}}
				sub.bytes = len(data)
			}
		}
	}
	s.subs[sub] = struct{}{}
	if o.TakeControl && sub.Interactive && s.controller == nil {
		s.setControllerLocked(sub)
		if o.Cols > 0 && o.Rows > 0 {
			s.applySizeLocked(o.Cols, o.Rows)
		}
	}
	s.mu.Unlock()
	sub.notify()
	return sub
}

func (s *Session) detach(sub *Subscriber) {
	s.mu.Lock()
	if _, ok := s.subs[sub]; !ok {
		s.mu.Unlock()
		return
	}
	delete(s.subs, sub)
	sub.mu.Lock()
	sub.detached = true
	sub.items = nil
	sub.mu.Unlock()
	if s.controller == sub {
		s.controller = nil
		s.hasController.Store(false)
	}
	reap := s.status == protocol.StatusExited && len(s.subs) == 0
	s.mu.Unlock()
	if reap {
		s.m.reap(s)
	}
	s.m.emitUpdated(s.id)
}

func (s *Session) setControllerLocked(sub *Subscriber) {
	old := s.controller
	if old == sub {
		return
	}
	s.controller = sub
	s.hasController.Store(sub != nil)
	if old != nil {
		old.onControl(false)
	}
	if sub != nil {
		sub.onControl(true)
	}
}

func clampSize(cols, rows int) (int, int) {
	cols = max(2, min(cols, 1000))
	rows = max(1, min(rows, 500))
	return cols, rows
}

func (s *Session) applySizeLocked(cols, rows int) {
	cols, rows = clampSize(cols, rows)
	if cols == s.cols && rows == s.rows {
		return
	}
	s.cols, s.rows = cols, rows
	s.sizeChangedAt = s.offset
	if s.status == protocol.StatusRunning && s.proc != nil {
		_ = s.proc.Resize(uint16(cols), uint16(rows))
	}
	if s.term != nil {
		s.term.Resize(cols, rows)
	}
	// Every client resyncs from the core's emulator instead of resizing its
	// own: terminal emulators reflow differently on resize, and the program's
	// redraw (relative cursor moves after SIGWINCH) would land on diverging
	// screens. Snapshots render lazily at drain time, so a burst of resizes
	// costs one snapshot per client.
	for sub := range s.subs {
		sub.requestSnapshot()
	}
}

func (s *Session) requestResize(sub *Subscriber, cols, rows int) bool {
	if cols <= 0 || rows <= 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sub.wantCols, sub.wantRows = cols, rows
	if !sub.Interactive {
		return false
	}
	if s.controller == nil {
		s.setControllerLocked(sub)
	}
	if s.controller != sub {
		return false
	}
	s.applySizeLocked(cols, rows)
	return true
}

func (s *Session) takeControl(sub *Subscriber, cols, rows int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.subs[sub]; !ok {
		return
	}
	if cols > 0 && rows > 0 {
		sub.wantCols, sub.wantRows = cols, rows
	}
	s.setControllerLocked(sub)
	if sub.wantCols > 0 && sub.wantRows > 0 {
		s.applySizeLocked(sub.wantCols, sub.wantRows)
	}
}

func (s *Session) input(sub *Subscriber, data []byte) error {
	s.mu.Lock()
	if _, ok := s.subs[sub]; !ok {
		s.mu.Unlock()
		return protocol.Errf(protocol.CodeNotFound, "not attached")
	}
	if s.status != protocol.StatusRunning || s.proc == nil {
		s.mu.Unlock()
		return nil
	}
	if s.noteInputLocked(data) {
		s.mu.Unlock()
		return protocol.Errf(protocol.CodeConflict, "input paused: the assistant is starting a command")
	}
	// The desktop owner reclaims the size by typing into the session.
	if sub.Desktop && s.controller != sub && s.m.cfg.DesktopTakesControlOnInput {
		s.setControllerLocked(sub)
		if sub.wantCols > 0 && sub.wantRows > 0 {
			s.applySizeLocked(sub.wantCols, sub.wantRows)
		}
	}
	p := s.proc
	s.mu.Unlock()
	_, err := p.Write(data)
	return err
}

// clear empties the scrollback and the screen, as ⌘K does in iTerm and
// Ghostty. The erase goes into the output stream, so the core's emulator,
// every client and later resumes agree. At a shell prompt the whole screen
// is erased and the shell gets a form feed (Ctrl-L) to redraw its prompt and
// the line being edited. While a program runs, only the rows above the
// cursor go, so its output continues where it was. Full-screen programs (the
// alternate screen) are left alone, as in Ghostty.
func (s *Session) clear(sub *Subscriber) error {
	s.mu.Lock()
	if _, ok := s.subs[sub]; !ok {
		s.mu.Unlock()
		return protocol.Errf(protocol.CodeNotFound, "not attached")
	}
	if s.status != protocol.StatusRunning || s.proc == nil || s.term == nil || s.term.AltScreen() {
		s.mu.Unlock()
		return nil
	}
	atPrompt := s.atPromptLocked()
	var seq []byte
	switch y := s.term.CursorRow(); {
	case atPrompt:
		seq = []byte("\x1b[H\x1b[2J\x1b[3J")
	case y > 0:
		// Scroll the cursor row to the top, then drop the scrollback.
		seq = fmt.Appendf(nil, "\x1b[%dS\x1b[%dA\x1b[3J", y, y)
	default:
		seq = []byte("\x1b[3J")
	}
	// Output is published on sequence boundaries (see ingest), so this
	// never lands inside the program's own escape sequence.
	s.publishLocked(seq)
	p := s.proc
	s.mu.Unlock()
	if !atPrompt {
		return nil
	}
	_, err := p.Write([]byte{0x0c})
	return err
}

// atPromptLocked reports whether the shell is reading a command line. Shell
// integration says so directly; without it, the shell is at its prompt when
// it owns the terminal. A session that runs another program directly (a
// profile running cat or ssh) is never at a prompt.
func (s *Session) atPromptLocked() bool {
	if s.track.hold {
		return false // the assistant is writing a command line
	}
	if s.track.seen {
		return s.track.ready
	}
	pgid, name, ok := s.proc.ForegroundProcess()
	return ok && pgid == s.proc.Pid() && isShellName(name)
}

func isShellName(name string) bool {
	switch strings.TrimPrefix(name, "-") { // "-zsh" for a login shell
	case "zsh", "bash", "sh", "fish", "dash", "ksh", "mksh", "tcsh", "csh", "nu", "elvish", "xonsh", "pwsh":
		return true
	}
	return false
}

// snapshotFor builds a SNAPSHOT frame for sub and clears its queue
// atomically with respect to new output.
func (s *Session) snapshotFor(sub *Subscriber) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub.mu.Lock()
	if sub.detached {
		sub.mu.Unlock()
		return nil
	}
	sub.items = nil
	sub.bytes = 0
	sub.needSnapshot = false
	sub.mu.Unlock()
	var data []byte
	if s.term != nil {
		lines := s.m.cfg.SnapshotScrollback
		if sub.Remote {
			lines = s.m.cfg.RemoteSnapshotScrollback
		}
		data = s.term.Snapshot(lines)
	}
	return protocol.EncodeSnapshot(sub.Ch, s.offset, uint16(s.cols), uint16(s.rows), data)
}

// PlainText returns the visible screen text (used by tests).
func (s *Session) PlainText() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.term == nil {
		return ""
	}
	return s.term.PlainText()
}

func (s *Session) terminate() {
	s.mu.Lock()
	p := s.proc
	running := s.status == protocol.StatusRunning
	s.mu.Unlock()
	if running && p != nil {
		p.Terminate(s.m.cfg.TerminateGrace)
	}
}

func (s *Session) close() {
	s.doneOnce.Do(func() { close(s.done) })
	s.mu.Lock()
	t := s.term
	for sub := range s.subs {
		sub.mu.Lock()
		sub.detached = true
		sub.items = nil
		sub.mu.Unlock()
	}
	s.subs = map[*Subscriber]struct{}{}
	s.mu.Unlock()
	if t != nil {
		t.Close()
	}
}
