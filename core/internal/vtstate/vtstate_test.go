package vtstate

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

func TestSplitSafe(t *testing.T) {
	cases := []struct {
		in, safe string
	}{
		{"hello", "hello"},
		{"abc\x1b", "abc"},
		{"abc\x1b[", "abc"},
		{"abc\x1b[31", "abc"},
		{"abc\x1b[31m", "abc\x1b[31m"},
		{"abc\x1b]0;title", "abc"},
		{"abc\x1b]0;title\x07", "abc\x1b]0;title\x07"},
		{"abc\x1b]0;title\x1b\\", "abc\x1b]0;title\x1b\\"},
		{"abc\x1b(", "abc"},
		{"abc\x1b(B", "abc\x1b(B"},
		{"abc\x1b=", "abc\x1b="},
		{"é"[:1], ""},
		{"ab" + "€"[:2], "ab"},
		{"ab€", "ab€"},
		{"ab" + "😀"[:3], "ab"},
	}
	for _, c := range cases {
		safe, rest := SplitSafe([]byte(c.in))
		if string(safe) != c.safe {
			t.Errorf("SplitSafe(%q) safe=%q want %q", c.in, safe, c.safe)
		}
		if string(safe)+string(rest) != c.in {
			t.Errorf("SplitSafe(%q) lost bytes", c.in)
		}
	}
	// Very long unterminated sequences are released.
	long := append([]byte("\x1b]52;c;"), bytes.Repeat([]byte("A"), 5000)...)
	if safe, _ := SplitSafe(long); len(safe) != len(long) {
		t.Errorf("long OSC was held back")
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	src := New(40, 6, 100, nil)
	defer src.Close()
	src.Write([]byte("\x1b[1;32mgreen\x1b[0m plain\r\n"))
	for i := 0; i < 10; i++ {
		src.Write([]byte("line " + strings.Repeat("x", i) + "\r\n"))
	}
	src.Write([]byte("\x1b[38;2;1;2;3mtruecolor\x1b[m 日本語 wide"))
	src.Write([]byte("\x1b[?2004h\x1b[?1000h\x1b[?1006h\x1b[?25l"))

	dst := New(40, 6, 100, nil)
	defer dst.Close()
	snap := src.Snapshot(1000)
	dst.Write(snap)
	if a, b := src.PlainText(), dst.PlainText(); a != b {
		t.Fatalf("screen mismatch\nsrc %q\ndst %q", a, b)
	}
	if a, b := src.emu.CursorPosition(), dst.emu.CursorPosition(); a != b {
		t.Fatalf("cursor mismatch %v vs %v", a, b)
	}
	if dst.emu.ScrollbackLen() != src.emu.ScrollbackLen() {
		t.Fatalf("scrollback %d vs %d", dst.emu.ScrollbackLen(), src.emu.ScrollbackLen())
	}
	for _, m := range []int{2004, 1000, 1006} {
		if !dst.modes[m] {
			t.Errorf("mode %d not restored", m)
		}
	}
	if !dst.emu.CursorHidden() {
		t.Error("cursor visibility not restored")
	}
	// Colors survive.
	cell := dst.emu.CellAt(0, 5)
	if cell == nil || cell.Style.Fg == nil {
		t.Fatalf("truecolor cell lost: %+v", cell)
	}
}

// Mouse modes are one tracking mode and one encoding, not flags: a snapshot
// sets only the current ones and never resets one, because terminals turn
// tracking off when any tracking mode is reset.
func TestSnapshotMouseModes(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"tcell", "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?1000h\x1b[?1002h\x1b[?1006h", "\x1b[?1002h\x1b[?1006h"},
		{"switch down", "\x1b[?1003h\x1b[?1000h", "\x1b[?1000h"},
		{"reset another", "\x1b[?1003h\x1b[?1000l", ""},
		{"off", "\x1b[?1002h\x1b[?1006h\x1b[?1002l", "\x1b[?1006h"},
		{"x10", "\x1b[?9h", "\x1b[?9h"},
		{"encoding", "\x1b[?1000h\x1b[?1006h\x1b[?1015h\x1b[?1006l", "\x1b[?1000h\x1b[?1015h"},
		{"encoding off", "\x1b[?1000h\x1b[?1006h\x1b[?1006l", "\x1b[?1000h"},
	}
	mouse := []string{"9", "1000", "1001", "1002", "1003", "1005", "1006", "1015"}
	for _, c := range cases {
		src := New(20, 4, 10, nil)
		src.Write([]byte(c.in))
		snap := string(src.Snapshot(0))
		var got strings.Builder
		for _, m := range mouse {
			if strings.Contains(snap, "\x1b[?"+m+"l") {
				t.Errorf("%s: snapshot resets mouse mode %s: %q", c.name, m, snap)
			}
		}
		for i := 0; i < len(snap); {
			j := strings.Index(snap[i:], "\x1b[?")
			if j < 0 {
				break
			}
			i += j
			k := strings.IndexAny(snap[i+3:], "hl")
			seq := snap[i : i+3+k+1]
			for _, m := range mouse {
				if seq == "\x1b[?"+m+"h" {
					got.WriteString(seq)
				}
			}
			i += len(seq)
		}
		if got.String() != c.want {
			t.Errorf("%s: snapshot sets %q, want %q", c.name, got.String(), c.want)
		}
		dst := New(20, 4, 10, nil)
		dst.Write([]byte(snap))
		if dst.mouse != src.mouse {
			t.Errorf("%s: replayed mouse modes %+v, want %+v", c.name, dst.mouse, src.mouse)
		}
		src.Close()
		dst.Close()
	}
}

// A visible cursor is shown explicitly: SwiftTerm's reset keeps a hidden
// cursor hidden, and the client may have been mid-frame (hidden) when the
// snapshot came.
func TestSnapshotShowsCursor(t *testing.T) {
	src := New(20, 4, 10, nil)
	defer src.Close()
	src.Write([]byte("\x1b[?25lframe\x1b[2;3H\x1b[?25h"))
	snap := src.Snapshot(0)
	if !bytes.Contains(snap, []byte("\x1b[?25h")) || bytes.Contains(snap, []byte("\x1b[?25l")) {
		t.Fatalf("snapshot of a visible cursor: %q", snap)
	}
	dst := New(20, 4, 10, nil)
	defer dst.Close()
	dst.Write([]byte("\x1b[?25l"))
	dst.Write(snap)
	if dst.emu.CursorHidden() {
		t.Fatal("cursor still hidden after the snapshot")
	}
}

func TestSnapshotAltScreen(t *testing.T) {
	src := New(30, 5, 100, nil)
	defer src.Close()
	src.Write([]byte("shell prompt $ vim\r\n\x1b[?1049h\x1b[H\x1b[2J~\r\n~\r\n\x1b[5;1H-- INSERT --\x1b[1;1H"))
	dst := New(30, 5, 100, nil)
	defer dst.Close()
	dst.Write(src.Snapshot(100))
	if !dst.AltScreen() {
		t.Fatal("alt screen not active after snapshot")
	}
	if src.PlainText() != dst.PlainText() {
		t.Fatalf("alt screen mismatch\n%q\n%q", src.PlainText(), dst.PlainText())
	}
}

func TestQueryReplies(t *testing.T) {
	got := make(chan []byte, 4)
	term := New(80, 24, 10, func(b []byte) { got <- b })
	defer term.Close()
	term.Write([]byte("\x1b[6n"))
	if r := <-got; !bytes.Contains(r, []byte("R")) {
		t.Fatalf("unexpected CPR reply %q", r)
	}
}

// scrollbackText renders every scrollback line (history, then hot) as plain
// text by replaying a snapshot into a fresh terminal with a large hot buffer.
func scrollbackText(t *testing.T, src *Terminal) []string {
	t.Helper()
	dst := New(src.emu.Width(), src.emu.Height(), HotScrollback, nil)
	defer dst.Close()
	dst.Write(src.Snapshot(HotScrollback))
	var out []string
	sb := dst.emu.Scrollback()
	for i := range sb.Len() {
		var line strings.Builder
		for _, c := range sb.Line(i) {
			line.WriteString(c.Content)
		}
		out = append(out, strings.TrimRight(line.String(), " "))
	}
	return out
}

func TestCompactKeepsScrollbackAndFreesCells(t *testing.T) {
	src := New(40, 5, 300, nil)
	defer src.Close()
	want := []string{}
	for i := range 120 {
		l := fmt.Sprintf("\x1b[3%dmrow %03d\x1b[m tail", i%8, i)
		src.Write([]byte(l + "\r\n"))
		if i%37 == 0 {
			src.Compact() // interleave history and hot lines
		}
	}
	for i := range 120 {
		want = append(want, fmt.Sprintf("row %03d tail", i))
	}
	got := scrollbackText(t, src)
	// 120 lines written into a 5-row screen: the last 4 are still on screen.
	if len(got) != 116 || got[0] != want[0] || got[115] != want[115] {
		t.Fatalf("scrollback after interleaved compaction: %d lines, first %q last %q", len(got), got[0], got[len(got)-1])
	}
	src.Compact()
	if n := src.PendingScrollback(); n != 0 {
		t.Fatalf("%d lines still held as cells", n)
	}
	if got2 := scrollbackText(t, src); strings.Join(got2, "\n") != strings.Join(got, "\n") {
		t.Fatal("compaction changed the scrollback")
	}
	// Colours survive compaction.
	snap := src.Snapshot(1000)
	if i := bytes.Index(snap, []byte("row 003")); i < 0 || !bytes.Contains(snap[max(0, i-12):i], []byte("33m")) {
		t.Fatalf("colour of row 003 lost in history: %q", snap[max(0, i-12):max(0, i)])
	}
	// ED 3 clears history too, and leaves the screen alone, as in xterm.
	screen := src.PlainText()
	src.Write([]byte("\x1b[3J"))
	if got := scrollbackText(t, src); len(got) != 0 {
		t.Fatalf("history survived ED 3: %d lines", len(got))
	}
	if got := src.PlainText(); got != screen || strings.TrimSpace(got) == "" {
		t.Fatalf("ED 3 changed the screen: %q, was %q", got, screen)
	}
}

func TestCompactAfterFloodStaysContiguous(t *testing.T) {
	src := New(40, 5, 5000, nil)
	defer src.Close()
	for i := range 50 {
		src.Write([]byte(fmt.Sprintf("old %d\r\n", i)))
	}
	src.Compact()
	// More than the hot buffer holds arrives before the next compaction.
	for i := range HotScrollback + 500 {
		src.Write([]byte(fmt.Sprintf("flood %d\r\n", i)))
	}
	src.Compact()
	got := scrollbackText(t, src)
	for _, l := range got {
		if strings.HasPrefix(l, "old") {
			t.Fatal("history kept across a gap")
		}
	}
	if len(got) == 0 || !strings.HasPrefix(got[len(got)-1], "flood") {
		t.Fatalf("flood tail missing: %d lines", len(got))
	}
}

func TestCompactBoundsMemory(t *testing.T) {
	line := append(bytes.Repeat([]byte("The quick brown fox jumps over the lazy dog 0123456789 "), 2), '\r', '\n')
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	x := New(120, 40, 5000, nil)
	for i := range 6000 {
		x.Write(line)
		if i%500 == 0 {
			x.Compact()
		}
	}
	x.Compact()
	runtime.GC()
	runtime.ReadMemStats(&b)
	mib := float64(int64(b.HeapAlloc)-int64(a.HeapAlloc)) / (1 << 20)
	t.Logf("emulator with 5000 lines of scrollback: %.1f MiB live heap", mib)
	if mib > 12 {
		t.Fatalf("%.1f MiB: scrollback not compacted", mib)
	}
	runtime.KeepAlive(x)
}

// screenRows returns the screen's rows as plain text, trailing spaces trimmed.
func screenRows(t *Terminal) []string {
	rows := strings.Split(t.PlainText(), "\n")
	for i, r := range rows {
		rows[i] = strings.TrimRight(r, " ")
	}
	return rows[:t.emu.Height()]
}

// A shrinking screen keeps the cursor's line, as in xterm and SwiftTerm: the
// top lines go to the scrollback.
func TestShrinkKeepsCursorLine(t *testing.T) {
	tm := New(101, 25, 1000, nil)
	defer tm.Close()
	for i := 1; i <= 60; i++ {
		tm.Write([]byte(fmt.Sprintf("line %d\r\n", i)))
	}
	tm.Write([]byte("still running..."))
	tm.Resize(101, 24)
	rows := screenRows(tm)
	if rows[23] != "still running..." || rows[22] != "line 60" || rows[0] != "line 38" {
		t.Fatalf("after shrinking by one row: first %q, last two %q", rows[0], rows[22:])
	}
	if pos := tm.emu.CursorPosition(); pos.Y != 23 || pos.X != 16 {
		t.Fatalf("cursor at %v, want end of the partial line", pos)
	}
	sb := scrollbackText(t, tm)
	if len(sb) == 0 || sb[len(sb)-1] != "line 37" {
		t.Fatalf("scrollback should end with the line scrolled off, got %q", sb[max(0, len(sb)-2):])
	}
	// Shrinking by several rows at once.
	tm.Resize(101, 10)
	rows = screenRows(tm)
	if rows[9] != "still running..." || rows[0] != "line 52" {
		t.Fatalf("after shrinking to 10 rows: %q", rows)
	}
	if sb := scrollbackText(t, tm); sb[len(sb)-1] != "line 51" {
		t.Fatalf("scrollback ends with %q, want line 51", sb[len(sb)-1])
	}
	// Growing back adds rows below; nothing is lost, and output continues
	// on the cursor's line.
	tm.Resize(101, 25)
	tm.Write([]byte(" done\r\n"))
	rows = screenRows(tm)
	if rows[9] != "still running... done" || rows[0] != "line 52" {
		t.Fatalf("after growing back: %q", rows)
	}
}

// Rows below the cursor go first: a screen with room below the cursor keeps
// its top lines.
func TestShrinkWithCursorAboveTheCut(t *testing.T) {
	tm := New(40, 25, 1000, nil)
	defer tm.Close()
	for i := 1; i <= 10; i++ {
		tm.Write([]byte(fmt.Sprintf("line %d\r\n", i)))
	}
	tm.Write([]byte("$ "))
	tm.Resize(40, 15)
	rows := screenRows(tm)
	if rows[0] != "line 1" || rows[10] != "$" {
		t.Fatalf("screen changed: %q", rows)
	}
	if pos := tm.emu.CursorPosition(); pos.Y != 10 || pos.X != 2 {
		t.Fatalf("cursor at %v, want row 10 col 2", pos)
	}
	if sb := scrollbackText(t, tm); len(sb) != 0 {
		t.Fatalf("scrollback grew: %q", sb)
	}
	// Cursor on the new last row: still nothing to scroll.
	tm.Resize(40, 11)
	if rows := screenRows(tm); rows[0] != "line 1" || rows[10] != "$" {
		t.Fatalf("screen changed: %q", rows)
	}
}

// The alternate screen has no scrollback; full-screen programs redraw after
// a resize, so it is left to the emulator.
func TestShrinkOnAltScreen(t *testing.T) {
	tm := New(40, 10, 1000, nil)
	defer tm.Close()
	tm.Write([]byte("shell line\r\n\x1b[?1049h\x1b[H\x1b[2Jtop\x1b[10;1Hbottom"))
	tm.Resize(40, 8)
	if !tm.AltScreen() {
		t.Fatal("left the alternate screen")
	}
	if rows := screenRows(tm); rows[0] != "top" {
		t.Fatalf("alternate screen scrolled: %q", rows)
	}
	if sb := scrollbackText(t, tm); len(sb) != 0 {
		t.Fatalf("alternate screen lines went to the scrollback: %q", sb)
	}
}
