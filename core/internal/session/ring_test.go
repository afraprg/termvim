package session

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// TestRingMatchesReference checks the growing circular buffer against a
// naive "keep the last max bytes" model, across growth and wrap-around.
func TestRingMatchesReference(t *testing.T) {
	for _, capacity := range []int{0, 1, 7, 100, 40 << 10} {
		rng := rand.New(rand.NewPCG(1, uint64(capacity)))
		r := newRing(capacity)
		var all []byte
		for i := range 400 {
			n := rng.IntN(3 * max(capacity, 8) / 2)
			if i%50 == 0 {
				n = 0
			}
			p := make([]byte, n)
			for j := range p {
				p[j] = byte(rng.IntN(256))
			}
			r.write(p)
			all = append(all, p...)
			if r.end != uint64(len(all)) {
				t.Fatalf("cap %d: end %d, want %d", capacity, r.end, len(all))
			}
			keep := min(len(all), capacity)
			if r.start() != uint64(len(all)-keep) {
				t.Fatalf("cap %d: start %d, want %d", capacity, r.start(), len(all)-keep)
			}
			if len(r.buf) > capacity {
				t.Fatalf("cap %d: buffer grew to %d", capacity, len(r.buf))
			}
			// Every available offset returns the right suffix.
			for _, off := range []uint64{r.start(), r.end, (r.start() + r.end) / 2} {
				got, ok := r.since(off)
				if !ok || !bytes.Equal(got, all[off:]) {
					t.Fatalf("cap %d: since(%d) wrong (ok=%v)", capacity, off, ok)
				}
			}
			if r.start() > 0 {
				if _, ok := r.since(r.start() - 1); ok {
					t.Fatalf("cap %d: evicted offset still served", capacity)
				}
			}
			if _, ok := r.since(r.end + 1); ok {
				t.Fatalf("cap %d: future offset served", capacity)
			}
		}
	}
}

func TestRingStartsSmall(t *testing.T) {
	r := newRing(1 << 20)
	r.write([]byte("hello"))
	if len(r.buf) > 16<<10 {
		t.Fatalf("idle ring allocated %d bytes", len(r.buf))
	}
}
