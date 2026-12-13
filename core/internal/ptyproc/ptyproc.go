// Package ptyproc starts and manages a single process attached to a PTY.
package ptyproc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// Spec describes the process to start.
type Spec struct {
	Command    string
	Args       []string
	Env        []string
	Dir        string
	Cols, Rows uint16
	// Login starts the program as a login shell (argv[0] prefixed with "-"),
	// matching Terminal.app and iTerm2 defaults.
	Login bool
}

// Process is a running program on a PTY.
type Process struct {
	cmd      *exec.Cmd
	tty      *os.File
	wmu      sync.Mutex
	done     chan struct{}
	exitCode int
	closed   sync.Once
}

// Start spawns spec on a new PTY.
func Start(spec Spec) (*Process, error) {
	if strings.TrimSpace(spec.Command) == "" {
		return nil, errors.New("ptyproc: empty command")
	}
	path, err := exec.LookPath(spec.Command)
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(path, spec.Args...)
	if spec.Login {
		cmd.Args[0] = "-" + filepath.Base(path)
	}
	cmd.Env = spec.Env
	cmd.Dir = spec.Dir
	if spec.Cols == 0 {
		spec.Cols = 80
	}
	if spec.Rows == 0 {
		spec.Rows = 24
	}
	tty, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: spec.Cols, Rows: spec.Rows})
	if err != nil {
		return nil, err
	}
	p := &Process{cmd: cmd, tty: tty, done: make(chan struct{})}
	go p.wait()
	return p, nil
}

func (p *Process) wait() {
	err := p.cmd.Wait()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				code = 128 + int(ws.Signal())
			} else {
				code = ee.ExitCode()
			}
		} else {
			code = -1
		}
	}
	p.exitCode = code
	close(p.done)
}

// Pid returns the process id of the started program (also its process group).
func (p *Process) Pid() int { return p.cmd.Process.Pid }

// Read reads program output.
func (p *Process) Read(b []byte) (int, error) { return p.tty.Read(b) }

// Write sends input to the program. Writes are serialised so concurrent
// writers never interleave within a single call.
func (p *Process) Write(b []byte) (int, error) {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	return p.tty.Write(b)
}

// Resize changes the PTY window size (delivers SIGWINCH).
func (p *Process) Resize(cols, rows uint16) error {
	return pty.Setsize(p.tty, &pty.Winsize{Cols: cols, Rows: rows})
}

// Done is closed when the process has exited.
func (p *Process) Done() <-chan struct{} { return p.done }

// ExitCode is valid after Done is closed. Signals map to 128+signo.
func (p *Process) ExitCode() int {
	<-p.done
	return p.exitCode
}

// Exited reports whether the process has exited.
func (p *Process) Exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

// Terminate stops the process group gracefully: SIGHUP, then SIGTERM, then
// SIGKILL, waiting grace between steps.
func (p *Process) Terminate(grace time.Duration) {
	pid := p.Pid()
	for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGTERM, syscall.SIGKILL} {
		if p.Exited() {
			return
		}
		_ = syscall.Kill(-pid, sig)
		_ = syscall.Kill(pid, sig)
		if sig == syscall.SIGKILL {
			break
		}
		select {
		case <-p.done:
			return
		case <-time.After(grace):
		}
	}
	select {
	case <-p.done:
	case <-time.After(grace):
	}
}

// Close releases the PTY master. Call after the process has exited.
func (p *Process) Close() error {
	var err error
	p.closed.Do(func() { err = p.tty.Close() })
	return err
}

// ForegroundProcess returns the pid and command name of the PTY's foreground
// process group leader. ok is false if it cannot be determined.
func (p *Process) ForegroundProcess() (pid int, name string, ok bool) {
	sc, err := p.tty.SyscallConn()
	if err != nil {
		return 0, "", false
	}
	var pgid int
	var ierr error
	if err := sc.Control(func(fd uintptr) {
		pgid, ierr = unix.IoctlGetInt(int(fd), unix.TIOCGPGRP)
	}); err != nil || ierr != nil || pgid <= 0 {
		return 0, "", false
	}
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pgid)
	if err != nil {
		return pgid, "", true
	}
	return pgid, cstr(kp.Proc.P_comm[:]), true
}

// IsBusy reports whether a program other than the shell itself is in the
// foreground, e.g. to confirm before closing.
func (p *Process) IsBusy() bool {
	pgid, _, ok := p.ForegroundProcess()
	return ok && pgid != p.Pid()
}

// CurrentDir returns the working directory of the shell process, using
// lsof(8) which ships with macOS. It is only called on demand.
func (p *Process) CurrentDir() (string, error) {
	out, err := exec.Command("/usr/sbin/lsof", "-a", "-p", itoa(p.Pid()), "-d", "cwd", "-Fn").Output()
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "n/") {
			return line[1:], nil
		}
	}
	return "", errors.New("ptyproc: cwd not found")
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

func itoa(i int) string {
	var buf [20]byte
	n := len(buf)
	neg := i < 0
	if neg {
		i = -i
	}
	for {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
		if i == 0 {
			break
		}
	}
	if neg {
		n--
		buf[n] = '-'
	}
	return string(buf[n:])
}

// DefaultShell returns the user's login shell from $SHELL, or /bin/zsh.
func DefaultShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		if _, err := os.Stat(s); err == nil {
			return s
		}
	}
	return "/bin/zsh"
}

// BuildEnv returns the environment for a new terminal: the inherited
// environment minus internal variables, plus terminal identification.
func BuildEnv(base []string, extra map[string]string, version string) []string {
	drop := map[string]bool{
		"TERMVIM_CORE_TOKEN": true, "NGROK_AUTHTOKEN": true, "TUNNEL_TOKEN": true,
		"TERM_SESSION_ID": true, "ITERM_SESSION_ID": true, "TMUX": true, "TMUX_PANE": true,
	}
	set := map[string]string{
		"TERM":                 "xterm-256color",
		"COLORTERM":            "truecolor",
		"TERM_PROGRAM":         "Termvim",
		"TERM_PROGRAM_VERSION": version,
	}
	out := make([]string, 0, len(base)+len(set)+len(extra))
	hasLang := false
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if drop[k] {
			continue
		}
		if _, overridden := set[k]; overridden {
			continue
		}
		if _, overridden := extra[k]; overridden {
			continue
		}
		if k == "LANG" {
			hasLang = true
		}
		out = append(out, kv)
	}
	if !hasLang {
		out = append(out, "LANG=en_US.UTF-8")
	}
	for k, v := range set {
		out = append(out, k+"="+v)
	}
	for k, v := range extra {
		out = append(out, k+"="+v)
	}
	return out
}
