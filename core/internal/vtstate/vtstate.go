// Package vtstate keeps a headless terminal emulator per session and turns
// its state into a replayable snapshot for newly attached clients.
package vtstate

import (
	"bytes"
	"io"
	"net/url"
	"strconv"
	"strings"

	vt "charm.land/cvt"
	"github.com/charmbracelet/x/ansi"
)

// Terminal wraps a headless emulator. It is not safe for concurrent use; the
// owning session serialises access.
type Terminal struct {
	emu   *vt.Emulator
	modes map[int]bool // DEC private modes explicitly set/reset by the program
	mouse mouseModes
	title string
	cwd   string
	bell  bool
	hist  history // older scrollback, rendered to compact ANSI lines
}

// HotScrollback is the most scrollback the emulator keeps as cells. Cells
// cost ~115 bytes each, so a full 5000-line, 111-column scrollback held as
// cells is ~64 MiB; as rendered text it is well under 1 MiB. The owner calls
// Compact periodically to move lines from the emulator into history.
const HotScrollback = 1000

const historyMaxBytes = 2 << 20

// history is a bounded list of rendered scrollback lines, oldest first.
type history struct {
	lines    []string
	bytes    int
	maxLines int
}

func (h *history) push(l string) {
	h.lines = append(h.lines, l)
	h.bytes += len(l)
	drop := 0
	for len(h.lines)-drop > h.maxLines || (h.bytes > historyMaxBytes && drop < len(h.lines)-1) {
		h.bytes -= len(h.lines[drop])
		drop++
	}
	if drop > 0 {
		clear(h.lines[:drop])
		h.lines = h.lines[drop:]
	}
}

func (h *history) reset() {
	h.lines = nil
	h.bytes = 0
}

// New creates a terminal of the given size. reply receives the emulator's
// answers to terminal queries (DA, DSR, …); it is called from a separate
// goroutine and must not block for long.
func New(cols, rows, scrollback int, reply func([]byte)) *Terminal {
	e := vt.NewEmulator(cols, rows)
	e.SetScrollbackSize(max(1, min(scrollback, HotScrollback)))
	t := &Terminal{emu: e, modes: make(map[int]bool), hist: history{maxLines: scrollback}}
	e.SetCallbacks(vt.Callbacks{
		Title:            func(s string) { t.title = s },
		WorkingDirectory: func(s string) { t.cwd = parseOSC7(s) },
		Bell:             func() { t.bell = true },
		EnableMode: func(m ansi.Mode) {
			if dm, ok := m.(ansi.DECMode); ok {
				t.modes[int(dm)] = true
				t.mouse.set(int(dm), true)
			}
		},
		DisableMode: func(m ansi.Mode) {
			if dm, ok := m.(ansi.DECMode); ok {
				t.modes[int(dm)] = false
				t.mouse.set(int(dm), false)
			}
		},
	})
	// The emulator writes query replies into an io.Pipe; drain it so Write
	// never blocks.
	go func() {
		buf := make([]byte, 1024)
		for {
			n, err := e.Read(buf)
			if n > 0 && reply != nil {
				reply(append([]byte(nil), buf[:n]...))
			}
			if err != nil {
				return
			}
		}
	}()
	return t
}

var clearScrollback = []byte("\x1b[3J")

// Write feeds program output into the emulator.
//
// ED 3 is handled here: the emulator erases the screen as well as the
// scrollback, but xterm, SwiftTerm and xterm.js erase only the scrollback,
// and the core must agree with its clients. (The session splits writes on
// sequence boundaries, so the sequence arrives whole.)
func (t *Terminal) Write(p []byte) {
	for {
		i := bytes.Index(p, clearScrollback)
		if i < 0 {
			break
		}
		if i > 0 {
			_, _ = t.emu.Write(p[:i])
		}
		if sb := t.emu.Scrollback(); sb != nil {
			sb.Clear()
		}
		t.hist.reset()
		p = p[i+len(clearScrollback):]
	}
	if len(p) > 0 {
		_, _ = t.emu.Write(p)
	}
}

// PendingScrollback is the number of scrollback lines still held as cells.
func (t *Terminal) PendingScrollback() int { return t.emu.ScrollbackLen() }

// Compact renders the emulator's scrollback lines into history and frees
// their cells. If the emulator's buffer filled up since the last call, lines
// may have been dropped in between, so older history is discarded to keep
// the scrollback contiguous.
func (t *Terminal) Compact() {
	sb := t.emu.Scrollback()
	n := sb.Len()
	if n == 0 || t.hist.maxLines <= 0 {
		sb.Clear()
		return
	}
	if n >= sb.MaxLines() {
		t.hist.reset()
	}
	for i := max(0, n-t.hist.maxLines); i < n; i++ {
		t.hist.push(sb.Line(i).Render())
	}
	sb.Clear()
}

// Resize changes the emulator size.
//
// When the screen loses rows at or above the cursor's, the emulator would cut
// off the cursor's line (a prompt, or a program's partial output) and clamp
// the cursor onto the line above. xterm, SwiftTerm and xterm.js scroll the top
// lines into the scrollback instead, so the cursor keeps its line; every
// client resyncs from this emulator after a resize, so it must do the same.
// SU scrolls the lines into the scrollback and leaves the cursor in place;
// the resize then clamps the cursor to the last row, which holds its line.
// (The resize resets scroll margins anyway; a program's partial margins on the
// main screen limit this scroll to them. The alternate screen has no
// scrollback, and full-screen programs redraw after a resize.)
func (t *Terminal) Resize(cols, rows int) {
	if y := t.emu.CursorPosition().Y; rows > 0 && y >= rows && !t.emu.IsAltScreen() {
		_, _ = t.emu.Write([]byte("\x1b[" + strconv.Itoa(y-rows+1) + "S"))
	}
	t.emu.Resize(cols, rows)
}

// Close stops the reply goroutine.
func (t *Terminal) Close() { _ = t.emu.Close() }

// Title returns the last OSC 0/2 title.
func (t *Terminal) Title() string { return t.title }

// Cwd returns the last OSC 7 working directory.
func (t *Terminal) Cwd() string { return t.cwd }

// TakeBell reports and clears a pending bell.
func (t *Terminal) TakeBell() bool {
	b := t.bell
	t.bell = false
	return b
}

// CursorRow returns the cursor's row on the screen, counted from 0.
func (t *Terminal) CursorRow() int { return t.emu.CursorPosition().Y }

// AltScreen reports whether the alternate screen is active.
func (t *Terminal) AltScreen() bool { return t.emu.IsAltScreen() }

// RecentText returns the last n lines of scrollback and screen as plain text,
// without trailing blank lines.
func (t *Terminal) RecentText(n int) string {
	var lines []string
	for _, l := range t.hist.lines {
		lines = append(lines, ansi.Strip(l))
	}
	if sb := t.emu.Scrollback(); sb != nil {
		for i := 0; i < sb.Len(); i++ {
			lines = append(lines, ansi.Strip(sb.Line(i).Render()))
		}
	}
	lines = append(lines, strings.Split(t.emu.String(), "\n")...)
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i, l := range lines {
		lines[i] = strings.TrimRight(l, " ")
	}
	return strings.Join(lines, "\n")
}

// PlainText returns the visible screen as plain text (tests, search).
func (t *Terminal) PlainText() string { return t.emu.String() }

// restorableModes are re-applied after the screen contents in a snapshot.
// 1049/1047 are handled separately; 25 comes from CursorHidden; the mouse
// modes come from mouseModes.
var restorableModes = []int{
	1,    // DECCKM application cursor keys
	6,    // DECOM origin mode
	7,    // DECAWM autowrap
	1004, // focus events
	2004, // bracketed paste
}

// mouseModes follows the mouse tracking and encoding modes as terminals do.
// Each group is one setting, not a set of flags: setting a mode replaces the
// group's current one. Resetting any tracking mode turns tracking off (xterm,
// SwiftTerm and xterm.js agree), and resetting the current encoding returns
// to the default one.
//
// A snapshot must replay only the current modes, and only set them. Replayed
// flag by flag, a program that resets every mode before setting the ones it
// wants (tcell does: ?1000l ?1002l ?1003l ?1006l, then ?1000h ?1002h ?1006h)
// got ?1002h then ?1003l, and its clients lost the mouse after every resize.
type mouseModes struct {
	tracking int // 9, 1000, 1001, 1002 or 1003; 0 is off
	encoding int // 1005, 1006 or 1015; 0 is the default (X10) encoding
}

func (m *mouseModes) set(mode int, on bool) {
	switch mode {
	case 9, 1000, 1001, 1002, 1003:
		if on {
			m.tracking = mode
		} else {
			m.tracking = 0
		}
	case 1005, 1006, 1015:
		if on {
			m.encoding = mode
		} else if m.encoding == mode {
			m.encoding = 0
		}
	}
}

// Snapshot returns a byte stream that, written to a freshly reset terminal
// of the same size, reproduces the current scrollback tail, screen, cursor
// and input modes. maxScrollback limits the number of scrollback lines.
//
// Known limitations: scroll margins (DECSTBM), character sets, the current
// SGR pen, and the main screen while the alternate screen is active are not
// reproduced. Applications redraw these on their next update.
func (t *Terminal) Snapshot(maxScrollback int) []byte {
	var b bytes.Buffer
	sb := t.emu.Scrollback()
	n := 0
	if sb != nil {
		n = sb.Len()
	}
	h := len(t.hist.lines)
	start := 0 // index into history followed by the emulator's lines
	if maxScrollback >= 0 && h+n > maxScrollback {
		start = h + n - maxScrollback
	}
	b.Grow((h+n-start)*64 + t.emu.Width()*t.emu.Height()*2 + 256)
	for i := start; i < h; i++ {
		b.WriteString(t.hist.lines[i])
		b.WriteString("\x1b[m\r\n")
	}
	for i := max(0, start-h); i < n; i++ {
		b.WriteString(sb.Line(i).Render())
		b.WriteString("\x1b[m\r\n")
	}
	if t.emu.IsAltScreen() {
		b.WriteString("\x1b[?1049h\x1b[H\x1b[2J")
	}
	rows := t.emu.Height()
	lines := strings.Split(t.emu.Render(), "\n")
	if len(lines) > rows {
		lines = lines[:rows]
	}
	for i, l := range lines {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(l)
		b.WriteString("\x1b[m")
	}
	// Cursor position.
	pos := t.emu.CursorPosition()
	b.WriteString("\x1b[")
	b.WriteString(strconv.Itoa(pos.Y + 1))
	b.WriteByte(';')
	b.WriteString(strconv.Itoa(pos.X + 1))
	b.WriteByte('H')
	// Cursor style (DECSCUSR) and visibility.
	style, blink := t.emu.CursorStyle()
	ps := 1
	switch style {
	case vt.CursorBlock:
		ps = 1
	case vt.CursorUnderline:
		ps = 3
	case vt.CursorBar:
		ps = 5
	}
	if !blink {
		ps++
	}
	b.WriteString("\x1b[")
	b.WriteString(strconv.Itoa(ps))
	b.WriteString(" q")
	// Visibility either way: SwiftTerm's reset (RIS) keeps a hidden cursor
	// hidden, so a client that was hidden mid-frame would stay so.
	if t.emu.CursorHidden() {
		b.WriteString("\x1b[?25l")
	} else {
		b.WriteString("\x1b[?25h")
	}
	for _, m := range restorableModes {
		set, ok := t.modes[m]
		if !ok {
			continue
		}
		b.WriteString("\x1b[?")
		b.WriteString(strconv.Itoa(m))
		if set {
			b.WriteByte('h')
		} else {
			b.WriteByte('l')
		}
	}
	for _, m := range []int{t.mouse.tracking, t.mouse.encoding} {
		if m != 0 {
			b.WriteString("\x1b[?")
			b.WriteString(strconv.Itoa(m))
			b.WriteByte('h')
		}
	}
	if t.modes[66] {
		b.WriteString("\x1b=") // DECKPAM application keypad
	}
	return b.Bytes()
}

func parseOSC7(s string) string {
	if u, err := url.Parse(s); err == nil && u.Scheme == "file" {
		return u.Path
	}
	return s
}

// SplitSafe splits p so that safe never ends inside a UTF-8 sequence or an
// escape sequence; rest must be prepended to the next chunk. To avoid
// unbounded buffering, sequences longer than maxHold are released as-is.
func SplitSafe(p []byte) (safe, rest []byte) {
	const maxHold = 4096
	if len(p) == 0 {
		return p, nil
	}
	// Incomplete escape sequence at the end?
	lo := len(p) - maxHold
	if lo < 0 {
		lo = 0
	}
	if i := bytes.LastIndexByte(p[lo:], 0x1b); i >= 0 {
		i += lo
		if !escComplete(p[i:]) {
			return p[:i], p[i:]
		}
	}
	// Incomplete UTF-8 sequence at the end?
	for k := 1; k <= 3 && k <= len(p); k++ {
		c := p[len(p)-k]
		if c&0xC0 == 0x80 { // continuation byte
			continue
		}
		if c >= 0xC0 { // lead byte
			need := 2
			if c >= 0xF0 {
				need = 4
			} else if c >= 0xE0 {
				need = 3
			}
			if k < need {
				return p[:len(p)-k], p[len(p)-k:]
			}
		}
		break
	}
	return p, nil
}

// escComplete reports whether s (starting with ESC) is a complete sequence.
func escComplete(s []byte) bool {
	if len(s) < 2 {
		return false
	}
	switch s[1] {
	case '[': // CSI: params 0x30–0x3F, intermediates 0x20–0x2F, final 0x40–0x7E
		for _, c := range s[2:] {
			if c >= 0x40 && c <= 0x7E {
				return true
			}
			if c < 0x20 || c > 0x3F {
				return true // malformed; let the terminal deal with it
			}
		}
		return false
	case ']', 'P', '_', '^', 'X': // OSC, DCS, APC, PM, SOS: end with BEL or ST
		for j := 2; j < len(s); j++ {
			if s[j] == 0x07 {
				return true
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return true
			}
		}
		return false
	default:
		// ESC + intermediates (0x20–0x2F) + final.
		for _, c := range s[1:] {
			if c < 0x20 || c > 0x2F {
				return true
			}
		}
		return false
	}
}

// discard is used to satisfy io.Writer in tests.
var _ io.Writer = (*writerAdapter)(nil)

type writerAdapter struct{ t *Terminal }

func (w *writerAdapter) Write(p []byte) (int, error) { w.t.Write(p); return len(p), nil }

// Writer returns an io.Writer that feeds the terminal.
func (t *Terminal) Writer() io.Writer { return &writerAdapter{t} }
