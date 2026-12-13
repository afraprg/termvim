// Package shellint provides Termvim's shell integration: scripts that make
// zsh and bash report prompts, command starts and exit codes with OSC 133
// marks, and a scanner for those marks in terminal output.
package shellint

import (
	"bytes"
	"embed"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
)

//go:embed scripts
var scripts embed.FS

// Install writes the integration scripts into dir (created 0700). It is
// called at every core start, so upgrades replace old scripts.
func Install(dir string) error {
	files := map[string]string{
		"zsh/.zshenv":     "scripts/zshenv",
		"zsh/termvim.zsh": "scripts/termvim.zsh",
		"bash/init.bash":  "scripts/init.bash",
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	for dst, src := range files {
		b, err := scripts.ReadFile(src)
		if err != nil {
			return err
		}
		p := filepath.Join(dir, dst)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, b, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, p); err != nil {
			return err
		}
	}
	return nil
}

// Inject adjusts a shell's arguments and environment so it loads the
// integration. It returns ok=false (and changes nothing) for shells it does
// not know, or when the profile passes its own arguments to bash.
func Inject(dir, command string, args []string, login bool, env map[string]string, lookup func(string) (string, bool)) (newArgs []string, newLogin bool, ok bool) {
	if dir == "" {
		return args, login, false
	}
	switch filepath.Base(command) {
	case "zsh":
		if v, set := lookup("ZDOTDIR"); set {
			env["TERMVIM_ORIG_ZDOTDIR"] = v
		}
		if v, set := env["ZDOTDIR"]; set {
			env["TERMVIM_ORIG_ZDOTDIR"] = v
		}
		env["ZDOTDIR"] = filepath.Join(dir, "zsh")
		env["TERMVIM_SHELL_INTEGRATION_DIR"] = dir
		return args, login, true
	case "bash":
		if len(args) > 0 {
			return args, login, false
		}
		if login {
			env["TERMVIM_BASH_LOGIN"] = "1"
		}
		env["TERMVIM_SHELL_INTEGRATION_DIR"] = dir
		return []string{"--init-file", filepath.Join(dir, "bash", "init.bash")}, false, true
	}
	return args, login, false
}

// Mark is one OSC 133 sequence found in output.
type Mark struct {
	Kind     byte // 'A' prompt start, 'B' prompt end, 'C' command start, 'D' command end
	ExitCode int  // for 'D'; -1 when absent
	// Command is the command line the shell reports with 'C' ("C;cmd=…"),
	// cleaned for display. It comes from terminal output, so it is
	// untrusted text: shown in session lists, never run or trusted.
	Command    string
	Start, End int // byte range of the whole sequence
}

var (
	osc133   = []byte("\x1b]133;")
	cmdParam = []byte(";cmd=")
)

// maxMarkBody bounds a mark's parameters (a command line is cut by the shell
// script well below this).
const maxMarkBody = 1100

// MaxCommandLen is the longest command line kept for display, in characters.
const MaxCommandLen = 200

// CleanCommand makes a reported command line safe to show on one line:
// valid UTF-8, no control characters, single spaces, bounded length.
func CleanCommand(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	n, space := 0, true
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == '\u2028' || r == '\u2029' {
			r = ' '
		}
		if !unicode.IsPrint(r) {
			continue
		}
		if r == ' ' {
			if space {
				continue
			}
			space = true
		} else {
			space = false
		}
		if n == MaxCommandLen {
			return strings.TrimRight(b.String(), " ") + "…"
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimRight(b.String(), " ")
}

// Scan calls fn for every complete OSC 133 sequence in p, in order.
// Sequences end with BEL or ST (ESC \). The caller never splits sequences
// across chunks (the session publishes on sequence boundaries).
func Scan(p []byte, fn func(Mark)) {
	off := 0
	for {
		i := bytes.Index(p[off:], osc133)
		if i < 0 {
			return
		}
		start := off + i
		body := start + len(osc133)
		end, bodyEnd := -1, -1
		for j := body; j < len(p) && j < body+maxMarkBody; j++ {
			if p[j] == 0x07 {
				bodyEnd, end = j, j+1
				break
			}
			if p[j] == 0x1b && j+1 < len(p) && p[j+1] == '\\' {
				bodyEnd, end = j, j+2
				break
			}
		}
		if end < 0 {
			off = body
			continue
		}
		params := p[body:bodyEnd]
		if len(params) > 0 {
			m := Mark{Kind: params[0], ExitCode: -1, Start: start, End: end}
			if m.Kind == 'D' && len(params) > 2 && params[1] == ';' {
				code := params[2:]
				if k := bytes.IndexByte(code, ';'); k >= 0 {
					code = code[:k]
				}
				if n, err := strconv.Atoi(string(code)); err == nil {
					m.ExitCode = n
				}
			}
			if m.Kind == 'C' && bytes.HasPrefix(params[1:], cmdParam) {
				m.Command = CleanCommand(string(params[1+len(cmdParam):]))
			}
			fn(m)
		}
		off = end
	}
}

// Has reports whether p may contain a mark (fast path).
func Has(p []byte) bool { return bytes.Contains(p, osc133) }
