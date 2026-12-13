package vtstate

import (
	"bytes"
	"testing"
)

// BenchmarkWriteText measures the headless emulator on plain text lines, the
// common case for build logs and `cat`.
func BenchmarkWriteText(b *testing.B) {
	line := bytes.Repeat([]byte("The quick brown fox jumps over the lazy dog 0123456789 "), 2)
	line = append(line[:len(line)-1], '\r', '\n')
	chunk := bytes.Repeat(line, 600) // ~67 KB
	t := New(120, 40, 5000, nil)
	defer t.Close()
	b.SetBytes(int64(len(chunk)))
	b.ResetTimer()
	for range b.N {
		t.Write(chunk)
	}
}

// BenchmarkWriteColored measures SGR-heavy output (ls --color, compilers).
func BenchmarkWriteColored(b *testing.B) {
	var buf bytes.Buffer
	for i := range 600 {
		buf.WriteString("\x1b[3")
		buf.WriteByte(byte('0' + i%8))
		buf.WriteString("mword\x1b[0m some \x1b[1mbold\x1b[0m text and more text here\r\n")
	}
	chunk := buf.Bytes()
	t := New(120, 40, 5000, nil)
	defer t.Close()
	b.SetBytes(int64(len(chunk)))
	b.ResetTimer()
	for range b.N {
		t.Write(chunk)
	}
}
