package session

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/shellint"
)

// integratedFixture runs real shells with Termvim's shell integration and a
// scratch HOME, so the user's dotfiles do not affect the test.
func integratedFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(t.TempDir(), "si")
	if err := shellint.Install(dir); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, func(c *Config) {
		c.ShellIntegrationDir = dir
		var env []string
		for _, kv := range c.BaseEnv {
			k, _, _ := strings.Cut(kv, "=")
			switch k {
			case "HOME", "ZDOTDIR", "PROMPT_COMMAND", "BASH_ENV", "ENV":
				continue
			}
			env = append(env, kv)
		}
		c.BaseEnv = append(env, "HOME="+home)
	})
	return f, home
}

func waitPrompt(t *testing.T, m *Manager, id string, want string) TerminalStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, err := m.Status(id)
		if err == nil && st.Prompt == want {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("prompt state %q, want %q", st.Prompt, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitPromptShowing is waitPrompt that shows the terminal output on failure.
func waitPromptShowing(t *testing.T, m *Manager, c *client, id string, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		st, err := m.Status(id)
		if err == nil && st.Prompt == want {
			return
		}
		if time.Now().After(deadline) {
			c.pump()
			c.mu.Lock()
			raw := c.raw.String()
			c.mu.Unlock()
			if len(raw) > 1200 {
				raw = raw[len(raw)-1200:]
			}
			info, _ := m.Info(id)
			ps, _ := exec.Command("ps", "-o", "pid,ppid,pgid,tpgid,stat,wchan,command", "-g", strconv.Itoa(info.Pid)).CombinedOutput()
			t.Fatalf("prompt state %q, want %q; processes:\n%s\nterminal output ends with %q", st.Prompt, want, ps, raw)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func execErr(err error) string {
	var e *ExecError
	if errors.As(err, &e) {
		return e.Reason
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func testShellExec(t *testing.T, shell string, args ...string) {
	if _, err := os.Stat(shell); err != nil {
		t.Skip(shell + " not installed")
	}
	f, home := integratedFixture(t)
	info := f.create(f.profile(shell, args...), true, 100, 30)
	c := f.attach(info.ID, AttachOptions{Ch: 1, Interactive: true, Desktop: true, TakeControl: true, Cols: 100, Rows: 30})
	st := waitPrompt(t, f.m, info.ID, PromptReady)
	if !st.Integration || st.Context.Kind != "local" {
		t.Fatalf("status %+v", st)
	}

	ctx := context.Background()
	res, err := f.m.Exec(ctx, info.ID, "echo tv-$((6*7)); printf 'two\\n'", ExecOptions{Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Finished || res.ExitCode != 0 || !strings.Contains(string(res.Output), "tv-42") || !strings.Contains(string(res.Output), "two") {
		t.Fatalf("result %+v output %q", res, res.Output)
	}
	if strings.Contains(string(res.Output), "echo tv-") {
		t.Fatalf("captured output includes the typed command line: %q", res.Output)
	}

	runBackToBack(t, f, c, info.ID)

	res, err = f.m.Exec(ctx, info.ID, "sh -c 'exit 7'", ExecOptions{Timeout: 10 * time.Second})
	if err != nil || res.ExitCode != 7 {
		t.Fatalf("exit code: %+v %v", res, err)
	}
	// A bare subshell finishes even where bash 3.2 cannot report its start.
	res, err = f.m.Exec(ctx, info.ID, "(exit 3)", ExecOptions{Timeout: 10 * time.Second})
	if err != nil || !res.Finished || (res.ExitCode != 3 && !res.NoStartMark) {
		t.Fatalf("subshell: %+v %v", res, err)
	}

	// The working directory follows cd (state lives in the real shell).
	sub := filepath.Join(home, "dir with space")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	res, err = f.m.Exec(ctx, info.ID, "cd \""+sub+"\"", ExecOptions{Timeout: 10 * time.Second})
	if err != nil || res.CwdAfter != sub {
		t.Fatalf("cwd after cd: %q (%v)", res.CwdAfter, err)
	}

	// A timeout interrupts the command with Ctrl-C.
	start := time.Now()
	res, err = f.m.Exec(ctx, info.ID, "sleep 30", ExecOptions{Timeout: 500 * time.Millisecond})
	if err != nil || !res.Interrupted || !res.Finished || time.Since(start) > 8*time.Second {
		t.Fatalf("timeout: %+v %v", res, err)
	}
	waitPrompt(t, f.m, info.ID, PromptReady)

	// The command is visible in the terminal, as if typed.
	c.waitFor("command echoed", contains("tv-42"))

	// A program in the foreground makes the terminal busy.
	if err := c.sub.Input([]byte("sleep 3\r")); err != nil {
		t.Fatal(err)
	}
	waitPrompt(t, f.m, info.ID, PromptRunning)
	if _, err := f.m.Exec(ctx, info.ID, "echo no", ExecOptions{}); execErr(err) != "busy" {
		t.Fatalf("busy: %v", err)
	}
	waitPrompt(t, f.m, info.ID, PromptReady)

	// Unsent text at the prompt is never mixed with a command.
	if err := c.sub.Input([]byte("ech")); err != nil {
		t.Fatal(err)
	}
	// Wait until the line editor has drawn the keys: a Ctrl-C sent while
	// zsh is still handling earlier keys flushes them and leaves no new
	// prompt (a zsh/tty race no typist hits).
	c.waitFor("typed text shown", func(screen, _ string) bool {
		return strings.Contains(screen, "% ech") || strings.Contains(screen, "$ ech")
	})
	if _, err := f.m.Exec(ctx, info.ID, "echo no", ExecOptions{}); execErr(err) != "dirty" {
		t.Fatalf("dirty: %v", err)
	}
	if err := c.sub.Input([]byte{0x03}); err != nil { // Ctrl-C clears the line
		t.Fatal(err)
	}
	waitPromptShowing(t, f.m, c, info.ID, PromptReady)

	// A nested shell without integration is busy, not a target.
	if err := c.sub.Input([]byte("/bin/sh\r")); err != nil {
		t.Fatal(err)
	}
	waitPrompt(t, f.m, info.ID, PromptRunning)
	if _, err := f.m.Exec(ctx, info.ID, "echo no", ExecOptions{}); execErr(err) != "busy" {
		t.Fatalf("nested: %v", err)
	}
	if _, err := f.m.Exec(ctx, info.ID, "echo a\necho b", ExecOptions{}); execErr(err) != "multiline" {
		t.Fatalf("multiline: %v", err)
	}
}

func TestExecZsh(t *testing.T) { testShellExec(t, "/bin/zsh") }

// runBackToBack runs commands one after another: each waits for the next
// prompt, so its line is never echoed ahead of the prompt.
func runBackToBack(t *testing.T, f *fixture, c *client, id string) {
	t.Helper()
	for i := range 5 {
		if _, err := f.m.Exec(context.Background(), id, "echo tv-seq-"+strconv.Itoa(i), ExecOptions{Timeout: 10 * time.Second}); err != nil {
			t.Fatalf("command %d: %v", i, err)
		}
	}
	// The shell reports when its line editor reads input (B).
	s := f.m.liveSession(id)
	s.mu.Lock()
	sawB := s.track.sawB
	s.mu.Unlock()
	if !sawB {
		t.Fatalf("no B mark from the shell")
	}
	c.waitFor("commands shown after their prompts", func(screen, _ string) bool {
		if !strings.Contains(screen, "tv-seq-4\n") {
			return false
		}
		for _, line := range strings.Split(screen, "\n") {
			if strings.Contains(line, "echo tv-seq-") && !strings.Contains(line, "% echo") && !strings.Contains(line, "$ echo") {
				t.Fatalf("command echoed ahead of its prompt: %q\n%s", line, screen)
			}
		}
		return true
	})
}

// oh-my-zsh defines zle-line-init directly, which replaces zsh's hook
// widgets; the integration must still report when input is read.
func TestExecZshCustomLineInit(t *testing.T) {
	f, home := integratedFixture(t)
	rc := "PS1='%% '\nfunction zle-line-init() { echoti smkx 2>/dev/null; typeset -g TV_OWN_INIT=1; }\nzle -N zle-line-init\n"
	if err := os.WriteFile(filepath.Join(home, ".zshrc"), []byte(rc), 0o600); err != nil {
		t.Fatal(err)
	}
	info := f.create(f.profile("/bin/zsh"), true, 100, 30)
	c := f.attach(info.ID, AttachOptions{Ch: 1, Interactive: true, Desktop: true, TakeControl: true, Cols: 100, Rows: 30})
	waitPrompt(t, f.m, info.ID, PromptReady)
	runBackToBack(t, f, c, info.ID)
	// The user's own zle-line-init still runs.
	res, err := f.m.Exec(context.Background(), info.ID, "echo own-$TV_OWN_INIT", ExecOptions{Timeout: 10 * time.Second})
	if err != nil || !strings.Contains(string(res.Output), "own-1") {
		t.Fatalf("user's zle-line-init did not run: %+v %v", res, err)
	}
}
func TestExecBash(t *testing.T) { testShellExec(t, "/bin/bash") }

func TestNoIntegrationRefuses(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/sh"), true, 80, 24)
	_ = f.attach(info.ID, AttachOptions{Ch: 1, Interactive: true, Desktop: true, TakeControl: true, Cols: 80, Rows: 24})
	time.Sleep(200 * time.Millisecond)
	if _, err := f.m.Exec(context.Background(), info.ID, "echo hi", ExecOptions{}); execErr(err) != "no_integration" {
		t.Fatalf("got %v", err)
	}
}

func TestScanMarks(t *testing.T) {
	var got []string
	shellint.Scan([]byte("a\x1b]133;A\x07b\x1b]133;C\x1b\\out\x1b]133;D;130\x07\x1b]133;D\x07"), func(m shellint.Mark) {
		got = append(got, string(m.Kind)+":"+strconv.Itoa(m.ExitCode))
	})
	if strings.Join(got, ",") != "A:-1,C:-1,D:130,D:-1" {
		t.Fatal(got)
	}
	if !isTerminalReport([]byte("\x1b[12;4R")) || isTerminalReport([]byte("\x1b[A")) || isTerminalReport([]byte("ls")) {
		t.Fatal("terminal report detection")
	}
}

func TestExecBash5(t *testing.T) { testShellExec(t, "/opt/homebrew/bin/bash") }

func TestScanCommand(t *testing.T) {
	var got []string
	in := "\x1b]133;C;cmd=git  commit -m \"a;b\"\x07" +
		"\x1b]133;C\x07" +
		"\x1b]133;C;cmd=" + strings.Repeat("é", 300) + "\x07" +
		"\x1b]133;C;cmd=a\tb‮c \xff\x1b\\"
	shellint.Scan([]byte(in), func(m shellint.Mark) { got = append(got, m.Command) })
	if len(got) != 4 || got[0] != `git commit -m "a;b"` || got[1] != "" {
		t.Fatalf("%q", got)
	}
	if n := len([]rune(got[2])); n != shellint.MaxCommandLen+1 || !strings.HasSuffix(got[2], "…") {
		t.Fatalf("long command kept %d characters", n)
	}
	// Tabs become spaces; invisible direction overrides and bad bytes go.
	if got[3] != "a bc" {
		t.Fatalf("%q", got[3])
	}
}

// waitInfo polls a session's info until cond holds.
func waitInfo(t *testing.T, m *Manager, id, desc string, cond func(protocol.SessionInfo) bool) protocol.SessionInfo {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		info, _ := m.Info(id)
		if cond(info) {
			return info
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: info %+v", desc, info)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// The session list says what a terminal is doing: idle or busy, the program,
// the command line (from shell integration) and how the last one ended.
func testShellActivity(t *testing.T, shell string) {
	if _, err := os.Stat(shell); err != nil {
		t.Skip(shell + " not installed")
	}
	f, _ := integratedFixture(t)
	var mu sync.Mutex
	var seen []protocol.SessionInfo
	f.m.SetEmitter(func(ev protocol.Event, _ string) {
		if info, ok := ev.Data.(protocol.SessionInfo); ok && ev.Ev == "session.updated" {
			mu.Lock()
			seen = append(seen, info)
			mu.Unlock()
		}
	})
	info := f.create(f.profile(shell), true, 100, 30)
	c := f.attach(info.ID, AttachOptions{Ch: 1, Interactive: true, Desktop: true, TakeControl: true, Cols: 100, Rows: 30})
	waitPrompt(t, f.m, info.ID, PromptReady)
	got := waitInfo(t, f.m, info.ID, "idle at the first prompt", func(i protocol.SessionInfo) bool { return i.Activity == protocol.ActivityIdle })
	if got.Command != "" || got.Program != "" || got.LastExit != nil || got.ActivitySince == 0 {
		t.Fatalf("fresh shell: %+v", got)
	}

	start := time.Now()
	if err := c.sub.Input([]byte("sleep 30\r")); err != nil {
		t.Fatal(err)
	}
	got = waitInfo(t, f.m, info.ID, "busy with sleep", func(i protocol.SessionInfo) bool {
		return i.Activity == protocol.ActivityBusy && i.Program == "sleep"
	})
	if got.Command != "sleep 30" || got.LastExit != nil || got.ActivitySince < start.UnixMilli() {
		t.Fatalf("running: %+v", got)
	}
	if err := c.sub.Input([]byte{0x03}); err != nil {
		t.Fatal(err)
	}
	got = waitInfo(t, f.m, info.ID, "idle after ^C", func(i protocol.SessionInfo) bool {
		return i.Activity == protocol.ActivityIdle && i.LastExit != nil
	})
	if got.Command != "sleep 30" || *got.LastExit != 130 || got.Program != "" {
		t.Fatalf("after ^C: %+v", got)
	}
	// Clients were told, not only those that ask again.
	mu.Lock()
	var busy, idle bool
	for _, i := range seen {
		busy = busy || (i.Activity == protocol.ActivityBusy && i.Program == "sleep" && i.Command == "sleep 30")
		idle = idle || (busy && i.Activity == protocol.ActivityIdle && i.LastExit != nil && *i.LastExit == 130)
	}
	mu.Unlock()
	if !busy || !idle {
		t.Fatalf("session.updated events: busy %v, idle %v in %d events", busy, idle, len(seen))
	}

	// A quick command still replaces the last one.
	waitPrompt(t, f.m, info.ID, PromptReady)
	if err := c.sub.Input([]byte("true\r")); err != nil {
		t.Fatal(err)
	}
	waitInfo(t, f.m, info.ID, "last command true", func(i protocol.SessionInfo) bool {
		return i.Activity == protocol.ActivityIdle && i.Command == "true" && i.LastExit != nil && *i.LastExit == 0
	})
}

func TestActivityZsh(t *testing.T)  { testShellActivity(t, "/bin/zsh") }
func TestActivityBash(t *testing.T) { testShellActivity(t, "/bin/bash") }

// zsh: a line typed with a leading space is not reported, as with
// HIST_IGNORE_SPACE.
func TestActivityZshLeadingSpace(t *testing.T) {
	f, _ := integratedFixture(t)
	info := f.create(f.profile("/bin/zsh"), true, 100, 30)
	c := f.attach(info.ID, AttachOptions{Ch: 1, Interactive: true, Desktop: true, TakeControl: true, Cols: 100, Rows: 30})
	waitPrompt(t, f.m, info.ID, PromptReady)
	if err := c.sub.Input([]byte(" sh -c 'exit 4' # tv-private\r")); err != nil {
		t.Fatal(err)
	}
	got := waitInfo(t, f.m, info.ID, "command finished", func(i protocol.SessionInfo) bool {
		return i.LastExit != nil && *i.LastExit == 4
	})
	if got.Command != "" {
		t.Fatalf("command reported: %q", got.Command)
	}
}

// Without shell integration the foreground program is still noticed.
func TestActivityNoIntegration(t *testing.T) {
	f := newFixture(t)
	info := f.create(f.profile("/bin/sh"), true, 80, 24)
	c := f.attach(info.ID, AttachOptions{Ch: 1, Interactive: true, Desktop: true, TakeControl: true})
	c.waitFor("prompt", func(screen, _ string) bool { return strings.Contains(screen, "$") })
	if err := c.sub.Input([]byte("sleep 30\r")); err != nil {
		t.Fatal(err)
	}
	got := waitInfo(t, f.m, info.ID, "busy with sleep", func(i protocol.SessionInfo) bool {
		return i.Activity == protocol.ActivityBusy && i.Program == "sleep"
	})
	if got.Command != "" {
		t.Fatalf("command without integration: %q", got.Command)
	}
	_ = c.sub.Input([]byte{0x03})
	waitInfo(t, f.m, info.ID, "idle again", func(i protocol.SessionInfo) bool {
		return i.Activity == protocol.ActivityIdle && i.Program == "" && i.LastExit == nil
	})
}

// At a prompt, clear erases everything and the shell redraws its prompt.
func TestClearAtPromptZsh(t *testing.T) {
	f, _ := integratedFixture(t)
	info := f.create(f.profile("/bin/zsh", "-i"), true, 80, 24)
	c := f.attach(info.ID, AttachOptions{Interactive: true, TakeControl: true})
	waitPromptShowing(t, f.m, c, info.ID, PromptReady)
	if err := c.sub.Input([]byte("seq 1 60\r")); err != nil {
		t.Fatal(err)
	}
	c.waitFor("seq output", func(screen, _ string) bool { return strings.Contains(screen, "\n60\n") })
	waitPromptShowing(t, f.m, c, info.ID, PromptReady)
	prompt, err := f.m.RecentText(info.ID, 1)
	if err != nil || strings.TrimSpace(prompt) == "" {
		t.Fatalf("no prompt line: %q (%v)", prompt, err)
	}
	if err := c.sub.Clear(); err != nil {
		t.Fatal(err)
	}
	c.waitFor("prompt redrawn on a cleared screen", func(screen, _ string) bool {
		return !strings.Contains(screen, "60") && strings.TrimSpace(screen) != ""
	})
	got, _ := f.m.RecentText(info.ID, 0)
	if got != prompt {
		t.Fatalf("after clear the core has %q, want only the prompt %q", got, prompt)
	}
	if got := strings.TrimRight(c.term.PlainText(), " \n"); got != prompt {
		t.Fatalf("after clear the client shows %q, want only the prompt %q", got, prompt)
	}
	if st, _ := f.m.Status(info.ID); st.Prompt != PromptReady {
		t.Fatalf("clear marked the prompt %q", st.Prompt)
	}
}
