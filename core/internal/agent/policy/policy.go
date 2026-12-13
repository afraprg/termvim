// Package policy rates shell commands proposed by the AI agent and decides
// whether they may run without asking. It parses the command into a syntax
// tree and rates every simple command inside it (pipes, chains, subshells,
// command and process substitutions), plus redirections.
//
// This is a guard rail, not a sandbox: an approved command runs with the
// user's full permissions.
package policy

import (
	"path"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// Risk levels, ordered.
const (
	Low    = "low"    // read-only
	Medium = "medium" // changes state, or cannot be judged
	High   = "high"   // destructive, privileged or irreversible
)

func rank(r string) int {
	switch r {
	case Low:
		return 0
	case Medium:
		return 1
	}
	return 2
}

// Assessment is the policy's view of one command line.
type Assessment struct {
	Risk      string   `json:"risk"`
	Sensitive bool     `json:"sensitive"`         // output may contain secrets
	Remote    bool     `json:"remote"`            // reaches another host or container
	Programs  []string `json:"programs"`          // programs invoked
	Reasons   []string `json:"reasons,omitempty"` // human-readable, most important first
}

func (a *Assessment) raise(r, reason string) {
	if rank(r) > rank(a.Risk) {
		a.Risk = r
	}
	if reason != "" && !slices.Contains(a.Reasons, reason) {
		a.Reasons = append(a.Reasons, reason)
	}
}

// Modes.
const (
	ModeAsk   = "ask"   // every command asks
	ModeSmart = "smart" // read-only commands run; others ask
	ModeAuto  = "auto"  // everything but high-risk or sensitive runs
)

// ValidMode reports whether m is a known mode.
func ValidMode(m string) bool { return m == ModeAsk || m == ModeSmart || m == ModeAuto }

// NeedsApproval decides whether an assessed command must be approved.
func NeedsApproval(mode string, a Assessment) bool {
	if a.Risk == High || a.Sensitive {
		return true
	}
	switch mode {
	case ModeAuto:
		return false
	case ModeSmart:
		return a.Risk != Low
	}
	return true
}

// AllowsConversationScope reports whether "allow for this conversation" may
// be offered: never for high-risk or sensitive commands.
func AllowsConversationScope(a Assessment) bool { return a.Risk != High && !a.Sensitive }

// Assess parses and rates a command line.
func Assess(command string) Assessment {
	a := Assessment{Risk: Low}
	if strings.TrimSpace(command) == "" {
		a.raise(High, "empty command")
		return a
	}
	var file *syntax.File
	var err error
	for _, v := range []syntax.LangVariant{syntax.LangBash, syntax.LangZsh, syntax.LangPOSIX} {
		file, err = syntax.NewParser(syntax.Variant(v)).Parse(strings.NewReader(command), "")
		if err == nil {
			break
		}
	}
	if err != nil {
		a.raise(High, "the command could not be parsed, so it cannot be checked")
		return a
	}
	w := &walker{a: &a}
	for _, st := range file.Stmts {
		w.stmt(st)
	}
	if len(a.Programs) == 0 && a.Risk == Low && !w.sawCall {
		a.raise(Medium, "changes shell state")
	}
	return a
}

type walker struct {
	a        *Assessment
	sawCall  bool
	pipeFrom []string // programs on the left of the current pipe
}

func (w *walker) stmt(st *syntax.Stmt) {
	if st == nil {
		return
	}
	if st.Background {
		w.a.raise(Medium, "runs in the background")
	}
	for _, r := range st.Redirs {
		w.redirect(r)
	}
	w.command(st.Cmd)
}

func (w *walker) command(c syntax.Command) {
	switch c := c.(type) {
	case *syntax.CallExpr:
		w.call(c)
	case *syntax.BinaryCmd:
		if c.Op.String() == "|" || c.Op.String() == "|&" {
			w.stmt(c.X)
			left := programsOf(c.X)
			w.pipeFrom = append(w.pipeFrom, left...)
			w.stmt(c.Y)
			w.pipeFrom = nil
			return
		}
		w.stmt(c.X)
		w.stmt(c.Y)
	case *syntax.Subshell:
		for _, s := range c.Stmts {
			w.stmt(s)
		}
	case *syntax.Block:
		for _, s := range c.Stmts {
			w.stmt(s)
		}
	case *syntax.IfClause:
		for ic := c; ic != nil; ic = ic.Else {
			for _, s := range ic.Cond {
				w.stmt(s)
			}
			for _, s := range ic.Then {
				w.stmt(s)
			}
		}
	case *syntax.WhileClause:
		w.a.raise(Medium, "contains a loop")
		for _, s := range c.Cond {
			w.stmt(s)
		}
		for _, s := range c.Do {
			w.stmt(s)
		}
	case *syntax.ForClause:
		w.a.raise(Medium, "contains a loop")
		for _, s := range c.Do {
			w.stmt(s)
		}
	case *syntax.CaseClause:
		for _, it := range c.Items {
			for _, s := range it.Stmts {
				w.stmt(s)
			}
		}
	case *syntax.FuncDecl:
		w.a.raise(Medium, "defines a shell function")
		w.stmt(c.Body)
	case *syntax.DeclClause:
		w.a.raise(Medium, "changes shell variables")
		w.substitutions(c)
	case *syntax.ArithmCmd, *syntax.TestClause:
		w.substitutions(c)
	case *syntax.LetClause:
		w.a.raise(Medium, "changes shell variables")
	case nil:
	default:
		w.a.raise(Medium, "uses a shell construct the policy does not rate")
		w.substitutions(c)
	}
}

// substitutions rates command and process substitutions inside a node.
func (w *walker) substitutions(n syntax.Node) {
	syntax.Walk(n, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CmdSubst:
			w.a.raise(Low, "uses command substitution")
			for _, s := range n.Stmts {
				w.stmt(s)
			}
			return false
		case *syntax.ProcSubst:
			w.a.raise(Low, "uses process substitution")
			for _, s := range n.Stmts {
				w.stmt(s)
			}
			return false
		}
		return true
	})
}

func (w *walker) redirect(r *syntax.Redirect) {
	if r.Word != nil {
		w.substitutions(r.Word)
	}
	op := r.Op.String()
	target, ok := wordString(r.Word)
	switch op {
	case ">", ">>", "&>", "&>>", ">|", "<>":
		if ok && (target == "/dev/null" || target == "/dev/stdout" || target == "/dev/stderr") {
			return
		}
		if !ok {
			w.a.raise(High, "writes to a file whose name is computed at run time")
			return
		}
		if p := protectedPath(target); p != "" {
			w.a.raise(High, "writes to "+p)
			return
		}
		w.a.raise(Medium, "writes to "+target)
	case "<", "<&":
		if ok && sensitivePath(target) {
			w.a.Sensitive = true
			w.a.raise(Low, "reads "+target+", which may contain secrets")
		}
	}
}

func (w *walker) call(c *syntax.CallExpr) {
	w.sawCall = true
	for _, as := range c.Assigns {
		if as.Value != nil {
			w.substitutions(as.Value)
		}
	}
	for _, arg := range c.Args {
		w.substitutions(arg)
	}
	if len(c.Args) == 0 {
		w.a.raise(Medium, "changes shell variables")
		return
	}
	words := make([]string, len(c.Args))
	dynamic := make([]bool, len(c.Args))
	for i, a := range c.Args {
		s, ok := wordString(a)
		words[i], dynamic[i] = s, !ok
	}
	if dynamic[0] {
		w.a.raise(High, "the program name is computed at run time")
		return
	}
	w.rate(words, dynamic)
}

// rate rates one simple command given its words.
func (w *walker) rate(words []string, dynamic []bool) {
	prog := path.Base(words[0])
	args := words[1:]
	w.a.Programs = appendUnique(w.a.Programs, prog)

	// Wrappers: rate the wrapped command too.
	switch prog {
	case "sudo", "doas", "su", "pkexec":
		w.a.raise(High, "runs with administrator privileges ("+prog+")")
		return
	case "env", "nice", "nohup", "time", "timeout", "command", "builtin", "exec", "caffeinate", "stdbuf", "xargs":
		inner := skipWrapperArgs(prog, args)
		if prog == "exec" {
			w.a.raise(Medium, "replaces the shell process")
		}
		if prog == "env" && len(inner) == 0 {
			w.a.Sensitive = true
			w.a.raise(Low, "prints environment variables, which may contain secrets")
			return
		}
		if prog == "xargs" {
			w.a.raise(Low, "runs a command for each input line")
			if len(inner) == 0 {
				inner = []string{"echo"}
			}
		}
		if prog == "command" && len(args) > 0 && (args[0] == "-v" || args[0] == "-V") {
			return
		}
		if len(inner) > 0 {
			off := len(words) - len(inner)
			w.rate(inner, dynamic[off:])
		}
		return
	case "eval", "source", ".":
		w.a.raise(High, "runs code that cannot be checked in advance ("+prog+")")
		return
	case "sh", "bash", "zsh", "fish", "dash", "ksh", "python", "python3", "perl", "ruby", "node", "osascript", "deno", "bun":
		if len(w.pipeFrom) > 0 && slices.ContainsFunc(w.pipeFrom, isDownloader) {
			w.a.raise(High, "pipes downloaded content into an interpreter")
			return
		}
		if len(args) > 0 && (args[0] == "--version" || args[0] == "-V" || args[0] == "--help") {
			return
		}
		if prog == "osascript" {
			w.a.raise(High, "runs AppleScript, which can control other apps")
			return
		}
		w.a.raise(Medium, "runs an interpreter ("+prog+")")
		return
	}

	for _, a := range args {
		if sensitivePath(a) {
			w.a.Sensitive = true
			w.a.raise(Low, a+" may contain secrets")
		}
	}

	if r, ok := rules[prog]; ok {
		risk, reason := r(args)
		if strings.HasSuffix(reason, "may contain secrets") {
			w.a.Sensitive = true
		}
		if strings.Contains(reason, "another host") || strings.Contains(reason, "in a container") || strings.Contains(reason, "into a pod") {
			w.a.Remote = true
		}
		w.a.raise(risk, reason)
		return
	}
	if readOnly[prog] {
		return
	}
	w.a.raise(Medium, "\""+prog+"\" is not a known read-only command")
}

func isDownloader(p string) bool {
	return p == "curl" || p == "wget" || p == "fetch" || p == "nc" || p == "base64"
}

func programsOf(st *syntax.Stmt) []string {
	var out []string
	syntax.Walk(st, func(n syntax.Node) bool {
		if c, ok := n.(*syntax.CallExpr); ok && len(c.Args) > 0 {
			if s, ok := wordString(c.Args[0]); ok {
				out = append(out, path.Base(s))
			}
		}
		return true
	})
	return out
}

func skipWrapperArgs(prog string, args []string) []string {
	i := 0
	for i < len(args) {
		a := args[i]
		switch {
		case prog == "env" && strings.Contains(a, "=") && !strings.HasPrefix(a, "-"):
			i++
		case strings.HasPrefix(a, "-"):
			i++
			// Options with a value.
			if (prog == "timeout" && (a == "-s" || a == "-k")) || (prog == "nice" && a == "-n") ||
				(prog == "xargs" && (a == "-n" || a == "-I" || a == "-P" || a == "-L" || a == "-d" || a == "-E" || a == "-s")) ||
				(prog == "env" && (a == "-u" || a == "-C" || a == "-S")) {
				i++
			}
		case prog == "timeout" && i == 0:
			i++ // duration
		default:
			return args[i:]
		}
	}
	return nil
}

func appendUnique(s []string, v string) []string {
	if slices.Contains(s, v) {
		return s
	}
	return append(s, v)
}

// wordString renders a word whose value is known before it runs. $HOME and
// ~ count as known; other expansions do not.
func wordString(w *syntax.Word) (string, bool) {
	if w == nil {
		return "", false
	}
	var b strings.Builder
	ok := true
	var part func(p syntax.WordPart)
	part = func(p syntax.WordPart) {
		switch p := p.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, q := range p.Parts {
				part(q)
			}
		case *syntax.ParamExp:
			if p.Param != nil && p.Param.Value == "HOME" && p.Exp == nil && p.Index == nil && !p.Length {
				b.WriteString("~")
				return
			}
			ok = false
		default:
			ok = false
		}
	}
	for _, p := range w.Parts {
		part(p)
	}
	return b.String(), ok
}
