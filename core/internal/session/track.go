package session

import (
	"bytes"
	"context"
	"strings"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/ptyproc"
	"termvim/core/internal/shellint"
)

// Prompt states reported by shell integration (OSC 133 marks).
const (
	PromptUnknown = "unknown" // no marks seen: integration not active
	PromptReady   = "ready"   // a prompt is shown and the line is empty
	PromptDirty   = "dirty"   // a prompt is shown but someone typed into it
	PromptRunning = "running" // a command is running
)

// promptWait bounds the wait for the next prompt after a command (slow
// prompts, such as git status in a large repository, can take a while).
const promptWait = 3 * time.Second

// Capture limits for a tracked command's output.
const (
	captureHead = 16 << 10
	captureTail = 48 << 10
)

// tracker is the per-session shell-integration state. Guarded by Session.mu.
type tracker struct {
	seen     bool
	running  bool          // between C and D
	ready    bool          // the line editor is reading input: after B (or A for shells that send no B), before C
	sawB     bool          // the shell reports B, so readiness waits for it
	dirty    bool          // input arrived at the prompt
	readyCh  chan struct{} // closed when ready becomes true
	promptFg int           // foreground pgid when the last prompt was shown
	exec     *execution
	hold     bool // drop client input: a command line is being written

	// For session lists. cmd is untrusted display text (see shellint.Mark).
	cmd      string    // the command running now, or the last one run
	cmdStart time.Time // when it started
	cmdEnd   time.Time // when it finished (zero while running)
	exit     int       // its exit code; -1 while running or unknown
}

// execution is one command run by Exec.
type execution struct {
	started     chan struct{}
	done        chan struct{}
	start       time.Time
	end         time.Time
	exitCode    int
	isStart     bool
	isDone      bool
	noStartMark bool
	head        []byte
	tail        []byte // ring of the last captureTail bytes
	total       int
}

func (e *execution) write(p []byte) {
	e.total += len(p)
	if n := captureHead - len(e.head); n > 0 {
		k := min(n, len(p))
		e.head = append(e.head, p[:k]...)
		p = p[k:]
	}
	if len(p) == 0 {
		return
	}
	e.tail = append(e.tail, p...)
	if len(e.tail) > captureTail {
		e.tail = append(e.tail[:0], e.tail[len(e.tail)-captureTail:]...)
	}
}

// output returns the captured bytes and whether the middle was dropped.
func (e *execution) output() ([]byte, bool) {
	out := append(append([]byte(nil), e.head...), e.tail...)
	return out, e.total > len(out)
}

// trackLocked updates the shell-integration state from published output and
// captures a tracked command's output. Called with s.mu held.
func (s *Session) trackLocked(data []byte) {
	t := &s.track
	capturing := func() bool { return t.exec != nil && !t.exec.isDone }
	if !shellint.Has(data) {
		if capturing() {
			t.exec.write(data)
		}
		return
	}
	pos := 0
	shellint.Scan(data, func(m shellint.Mark) {
		if capturing() {
			t.exec.write(data[pos:m.Start])
		}
		pos = m.End
		s.applyMarkLocked(m)
	})
	if capturing() {
		t.exec.write(data[pos:])
	}
}

func (s *Session) applyMarkLocked(m shellint.Mark) {
	t := &s.track
	t.seen = true
	switch m.Kind {
	case 'A':
		if e := t.exec; e != nil && !e.isStart {
			// The shell showed a new prompt without reporting the start
			// (bash 3.2 does not report a bare subshell). The command ran;
			// its exit code is unknown and the capture includes the echo.
			e.isStart, e.isDone, e.noStartMark = true, true, true
			e.start, e.end = time.Now(), time.Now()
			t.hold = false
			close(e.started)
			close(e.done)
		}
		if t.running {
			// A prompt with no D first (a shell that reports no exit codes).
			t.cmdEnd, t.exit = time.Now(), -1
			s.scheduleActivityLocked()
		}
		t.running, t.dirty = false, false
		if t.sawB {
			// zsh sends A before its line editor takes the terminal: input
			// written now would be echoed ahead of the prompt.
			t.ready = false
		} else {
			t.setReady()
		}
		t.promptFg = 0
		if s.proc != nil {
			if pgid, _, ok := s.proc.ForegroundProcess(); ok {
				t.promptFg = pgid
			}
		}
	case 'B':
		t.sawB = true
		if !t.running {
			t.setReady() // dirty is kept: text typed since A is on the line
		}
	case 'C':
		t.ready, t.running, t.dirty = false, true, false
		t.cmd, t.cmdStart, t.cmdEnd, t.exit = m.Command, time.Now(), time.Time{}, -1
		s.scheduleActivityLocked()
		if e := t.exec; e != nil && !e.isStart {
			e.isStart = true
			e.start = time.Now()
			e.head, e.tail, e.total = nil, nil, 0 // drop the echoed command line
			t.hold = false
			close(e.started)
		}
	case 'D':
		if !t.running {
			return
		}
		t.running = false
		t.cmdEnd, t.exit = time.Now(), m.ExitCode
		s.scheduleActivityLocked()
		if e := t.exec; e != nil && e.isStart && !e.isDone {
			e.isDone = true
			e.end = time.Now()
			e.exitCode = m.ExitCode
			close(e.done)
		}
	}
}

func (t *tracker) setReady() {
	t.ready = true
	if t.readyCh != nil {
		close(t.readyCh)
		t.readyCh = nil
	}
}

// awaitPromptLocked waits, up to d, while a command has finished but the
// next prompt is not ready yet. It wakes on the shell's own mark, not on a
// timer. Called and returns with s.mu held.
func (s *Session) awaitPromptLocked(ctx context.Context, d time.Duration) {
	t := &s.track
	deadline := time.NewTimer(d)
	defer deadline.Stop()
	for t.seen && !t.running && !t.ready {
		if t.readyCh == nil {
			t.readyCh = make(chan struct{})
		}
		ch := t.readyCh
		s.mu.Unlock()
		select {
		case <-ch:
		case <-deadline.C:
			s.mu.Lock()
			return
		case <-ctx.Done():
			s.mu.Lock()
			return
		case <-s.done:
			s.mu.Lock()
			return
		}
		s.mu.Lock()
	}
}

// isTerminalReport reports whether client input is only a terminal's
// automatic reply (cursor position, device attributes, focus), which does not
// change the command line.
func isTerminalReport(p []byte) bool {
	if len(p) < 3 || p[0] != 0x1b {
		return false
	}
	switch p[1] {
	case '[':
		last := p[len(p)-1]
		if bytes.IndexByte(p[1:], 0x1b) >= 0 {
			return false
		}
		return last == 'R' || last == 'c' || last == 'n' || last == 'I' || last == 'O' || last == 't' || last == 'y'
	case ']', 'P':
		return true // OSC/DCS replies (colours, XTGETTCAP)
	}
	return false
}

// noteInputLocked records client input for the dirty-prompt check and reports
// whether the input must be held back.
func (s *Session) noteInputLocked(p []byte) (hold bool) {
	t := &s.track
	if t.hold {
		return true
	}
	// At the prompt, or between a command's end and the next prompt
	// (type-ahead lands on the next command line).
	if (t.ready || (t.seen && !t.running)) && !isTerminalReport(p) {
		t.dirty = true
	}
	return false
}

// ExecContext says where a tracked command runs.
type ExecContext struct {
	Kind    string `json:"kind"`              // "local" | "nested"
	Program string `json:"program,omitempty"` // foreground program for nested contexts (e.g. "ssh")
}

// TerminalStatus describes a session for the agent and the UI.
type TerminalStatus struct {
	Running     bool        `json:"running"`
	Integration bool        `json:"integration"`
	Prompt      string      `json:"prompt"`
	Foreground  string      `json:"foreground,omitempty"`
	Context     ExecContext `json:"context"`
	Cols        int         `json:"cols"`
	Rows        int         `json:"rows"`
	Title       string      `json:"title,omitempty"`
	Cwd         string      `json:"cwd,omitempty"`
	Shell       string      `json:"shell,omitempty"`
	AltScreen   bool        `json:"altScreen"`
}

func (s *Session) promptStateLocked() string {
	t := &s.track
	switch {
	case !t.seen:
		return PromptUnknown
	case t.running:
		return PromptRunning
	case t.ready && t.dirty:
		return PromptDirty
	case t.ready:
		return PromptReady
	}
	return PromptRunning
}

// contextLocked determines where a command typed now would run.
func (s *Session) contextLocked() (ExecContext, string, bool) {
	if s.proc == nil {
		return ExecContext{}, "", false
	}
	pgid, name, ok := s.proc.ForegroundProcess()
	if !ok {
		return ExecContext{}, "", false
	}
	if pgid == s.proc.Pid() {
		return ExecContext{Kind: "local"}, name, true
	}
	// Another program owns the terminal. It is a usable context only if the
	// current prompt was printed while that program was in the foreground,
	// i.e. a shell inside it (ssh, a container) has integration.
	if s.track.ready && s.track.promptFg == pgid {
		return ExecContext{Kind: "nested", Program: name}, name, true
	}
	return ExecContext{}, name, false
}

// Status returns the session's terminal status.
func (m *Manager) Status(id string) (TerminalStatus, error) {
	s := m.liveSession(id)
	if s == nil {
		return TerminalStatus{}, protocol.Errf(protocol.CodeNotFound, "session is not running")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := TerminalStatus{
		Running: s.status == protocol.StatusRunning, Integration: s.track.seen, Prompt: s.promptStateLocked(),
		Cols: s.cols, Rows: s.rows, Title: s.title, Cwd: s.cwd, Shell: s.shell,
	}
	if s.term != nil {
		st.AltScreen = s.term.AltScreen()
	}
	if st.Running {
		ctx, fg, ok := s.contextLocked()
		st.Foreground = fg
		if ok {
			st.Context = ctx
		} else {
			st.Context = ExecContext{Kind: "busy", Program: fg}
		}
	}
	return st, nil
}

// RecentText returns up to lines lines of plain scrollback and screen text.
func (m *Manager) RecentText(id string, lines int) (string, error) {
	s := m.liveSession(id)
	if s == nil {
		return "", protocol.Errf(protocol.CodeNotFound, "session is not running")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.term == nil {
		return "", nil
	}
	return s.term.RecentText(lines), nil
}

func (m *Manager) liveSession(id string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.live[id]
}

// ExecError explains why a command could not be run. Reason is stable.
type ExecError struct {
	Reason  string // not_running | no_integration | busy | dirty | nested_unsupported | multiline | in_progress | not_started
	Message string
}

func (e *ExecError) Error() string { return e.Message }

// ExecResult is the outcome of a tracked command.
type ExecResult struct {
	Context     ExecContext
	ExitCode    int // -1 if unknown
	Output      []byte
	Truncated   bool
	Duration    time.Duration
	Interrupted bool // Ctrl-C was sent (timeout or cancel)
	Finished    bool // the shell reported the end of the command
	NoStartMark bool // the shell did not report the start: exit code unknown, output includes the command line
	CwdBefore   string
	CwdAfter    string
}

// ExecOptions tunes Exec.
type ExecOptions struct {
	Timeout     time.Duration
	StartWait   time.Duration               // how long to wait for the shell to start the command
	OnStart     func()                      // the shell started the command
	OnOutput    func(out []byte, total int) // periodic progress (captured bytes so far)
	BeforeWrite func(ExecContext) error     // last check (approval binding) with the context about to be used
}

// Exec types command into the session's shell, as a user would, once the
// shell is at an empty prompt, and waits for it to finish. It relies on shell
// integration for the start, end and exit code: no fixed delays or prompt
// matching. It never types into a busy program.
func (m *Manager) Exec(ctx context.Context, id, command string, o ExecOptions) (*ExecResult, error) {
	if strings.ContainsAny(command, "\r\n") {
		return nil, &ExecError{"multiline", "the command contains a line break; run one line at a time (use ; or &&, or write a script file)"}
	}
	if strings.TrimSpace(command) == "" {
		return nil, &ExecError{"empty", "the command is empty"}
	}
	if o.Timeout <= 0 {
		o.Timeout = 60 * time.Second
	}
	if o.StartWait <= 0 {
		o.StartWait = 5 * time.Second
	}
	s := m.liveSession(id)
	if s == nil {
		return nil, &ExecError{"not_running", "the terminal session is not running"}
	}
	s.mu.Lock()
	if s.status != protocol.StatusRunning || s.proc == nil {
		s.mu.Unlock()
		return nil, &ExecError{"not_running", "the terminal session is not running"}
	}
	t := &s.track
	if t.exec != nil {
		s.mu.Unlock()
		return nil, &ExecError{"in_progress", "another AI command is already running in this terminal"}
	}
	// Just after a command, the next prompt may still be on its way.
	s.awaitPromptLocked(ctx, promptWait)
	if s.status != protocol.StatusRunning || s.proc == nil {
		s.mu.Unlock()
		return nil, &ExecError{"not_running", "the terminal session is not running"}
	}
	if t.exec != nil {
		s.mu.Unlock()
		return nil, &ExecError{"in_progress", "another AI command is already running in this terminal"}
	}
	switch s.promptStateLocked() {
	case PromptUnknown:
		s.mu.Unlock()
		return nil, &ExecError{"no_integration", "shell integration is not active in this terminal (supported: zsh and bash started by Termvim, or a shell that emits OSC 133 marks), so commands cannot be run and checked safely"}
	case PromptRunning:
		_, fg, _ := s.contextLocked()
		s.mu.Unlock()
		msg := "a program is running in the terminal"
		if fg != "" {
			msg = "\"" + fg + "\" is running in the terminal"
		}
		return nil, &ExecError{"busy", msg + "; wait for it to finish or stop it first"}
	case PromptDirty:
		s.mu.Unlock()
		return nil, &ExecError{"dirty", "someone has typed text at the prompt that was not sent; press Enter or Ctrl-C in the terminal to clear it"}
	}
	ectx, fg, ok := s.contextLocked()
	if !ok {
		s.mu.Unlock()
		return nil, &ExecError{"nested_unsupported", "\"" + fg + "\" is in the foreground without shell integration, so Termvim cannot tell where a command would run"}
	}
	if o.BeforeWrite != nil {
		if err := o.BeforeWrite(ectx); err != nil {
			s.mu.Unlock()
			return nil, err
		}
	}
	e := &execution{started: make(chan struct{}), done: make(chan struct{}), exitCode: -1}
	t.exec = e
	t.hold = true
	proc := s.proc
	cwdBefore := s.cwd
	s.mu.Unlock()

	finish := func() {
		s.mu.Lock()
		if t.exec == e {
			t.exec = nil
		}
		t.hold = false
		s.mu.Unlock()
	}
	defer finish()

	if _, err := proc.Write([]byte(command + "\r")); err != nil {
		return nil, &ExecError{"not_running", "could not write to the terminal: " + err.Error()}
	}
	select {
	case <-e.started:
	case <-time.After(o.StartWait):
		return nil, &ExecError{"not_started", "the shell did not start the command (a line editor plugin may have changed the input); check the terminal"}
	case <-s.done:
		return nil, &ExecError{"not_running", "the terminal session ended"}
	}
	if o.OnStart != nil {
		o.OnStart()
	}
	res := &ExecResult{Context: ectx, ExitCode: -1, CwdBefore: cwdBefore}
	timer := time.NewTimer(o.Timeout)
	defer timer.Stop()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	interrupt := func() bool {
		res.Interrupted = true
		_, _ = proc.Write([]byte{0x03})
		select {
		case <-e.done:
			return true
		case <-time.After(5 * time.Second):
			return false
		case <-s.done:
			return false
		}
	}
	lastTotal := -1
wait:
	for {
		select {
		case <-e.done:
			break wait
		case <-timer.C:
			interrupt()
			break wait
		case <-ctx.Done():
			interrupt()
			break wait
		case <-s.done:
			break wait
		case <-tick.C:
			if o.OnOutput != nil {
				s.mu.Lock()
				out, _ := e.output()
				total := e.total
				s.mu.Unlock()
				if total != lastTotal {
					lastTotal = total
					o.OnOutput(out, total)
				}
			}
		}
	}
	s.mu.Lock()
	res.Output, res.Truncated = e.output()
	res.Finished = e.isDone
	res.NoStartMark = e.noStartMark
	if e.isDone {
		res.ExitCode = e.exitCode
		res.Duration = e.end.Sub(e.start)
	} else {
		res.Duration = time.Since(e.start)
	}
	s.mu.Unlock()
	if res.Finished {
		// The prompt (and its OSC 7) follows D. Returning once it is ready
		// means the next command is not typed ahead of it.
		s.mu.Lock()
		s.awaitPromptLocked(ctx, promptWait)
		if s.track.ready {
			res.CwdAfter = s.cwd
		}
		s.mu.Unlock()
	}
	return res, nil
}

// Activity, for session lists: whether a program has the terminal, and which.
// It changes only in refreshActivityLocked, so every change is announced once.

// scheduleActivityLocked refreshes the activity shortly after a shell mark
// (the shell reports a command before it starts the program) and announces
// the session, since the command or its exit code changed too.
func (s *Session) scheduleActivityLocked() {
	if s.actPending {
		return
	}
	s.actPending = true
	time.AfterFunc(120*time.Millisecond, func() {
		s.mu.Lock()
		s.actPending = false
		s.refreshActivityLocked()
		s.mu.Unlock()
		s.m.emitUpdated(s.id)
	})
}

// refreshActivityLocked reads the foreground program and reports whether the
// activity changed. Called with s.mu held.
func (s *Session) refreshActivityLocked() bool {
	busy, program := false, ""
	if s.proc != nil && s.status == protocol.StatusRunning {
		if pgid, name, ok := s.proc.ForegroundProcess(); ok && pgid != s.proc.Pid() {
			busy, program = true, name
		}
		if s.track.seen && s.track.running {
			busy = true // also a shell function or builtin, which has no process of its own
		}
	}
	if busy == s.actBusy && program == s.actProgram {
		return false
	}
	if busy != s.actBusy {
		s.actSince = time.Now()
	}
	s.actBusy, s.actProgram = busy, program
	return true
}

// activityLoop notices changes the shell does not report: a shell without
// integration, or a different program taking the terminal mid-command.
func (s *Session) activityLoop(proc *ptyproc.Process) {
	tick := time.NewTicker(activityPoll)
	defer tick.Stop()
	for {
		select {
		case <-proc.Done():
			return
		case <-s.done:
			return
		case <-tick.C:
			s.mu.Lock()
			// An integrated shell at its prompt reports the next command itself.
			quiet := s.track.seen && !s.track.running && !s.actBusy
			if s.proc == proc && !quiet && s.refreshActivityLocked() {
				s.scheduleUpdateLocked()
			}
			s.mu.Unlock()
		}
	}
}

const activityPoll = 2 * time.Second

// activityInfoLocked fills the activity fields of a running session's info.
func (s *Session) activityInfoLocked(info *protocol.SessionInfo) {
	t := &s.track
	info.Activity = protocol.ActivityIdle
	since := s.actSince
	if s.actBusy {
		info.Activity = protocol.ActivityBusy
		info.Program = s.actProgram
	}
	if t.seen && !t.cmdStart.IsZero() {
		info.Command = t.cmd
		if t.running {
			since = t.cmdStart
		} else if !t.cmdEnd.IsZero() {
			if !s.actBusy {
				since = t.cmdEnd
				if t.exit >= 0 {
					code := t.exit
					info.LastExit = &code
				}
			}
		}
	}
	if !since.IsZero() {
		info.ActivitySince = since.UnixMilli()
	}
}
