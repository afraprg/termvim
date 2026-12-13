package session

// ring is a fixed-capacity circular byte buffer addressed by absolute stream
// offset. It keeps the most recent cap bytes of output so reconnecting
// clients can resume without a snapshot.
type ring struct {
	buf  []byte // grows on demand up to max, then wraps
	max  int
	head int    // index of the oldest byte
	n    int    // bytes stored
	end  uint64 // absolute offset one past the newest byte
}

func newRing(capacity int) *ring { return &ring{max: capacity} }

func (r *ring) write(p []byte) {
	r.end += uint64(len(p))
	if r.max == 0 || len(p) == 0 {
		return
	}
	if len(r.buf) < r.max {
		// Growth phase: the buffer is linear (head == 0, never wrapped).
		need := r.n + len(p)
		if need > len(r.buf) {
			size := min(r.max, max(need, 2*len(r.buf), 16<<10))
			nb := make([]byte, size)
			copy(nb, r.buf[:r.n])
			r.buf = nb
		}
		if need <= len(r.buf) {
			copy(r.buf[r.n:], p)
			r.n = need
			return
		}
		// Reached max: fall through to the circular case.
	}
	c := len(r.buf)
	if len(p) >= c {
		copy(r.buf, p[len(p)-c:])
		r.head, r.n = 0, c
		return
	}
	tail := (r.head + r.n) % c
	k := copy(r.buf[tail:], p)
	if k < len(p) {
		copy(r.buf, p[k:])
	}
	r.n += len(p)
	if r.n > c {
		r.head = (r.head + r.n - c) % c
		r.n = c
	}
}

// start is the oldest offset still available.
func (r *ring) start() uint64 { return r.end - uint64(r.n) }

// since returns a copy of the bytes from off to end, or ok=false if off is
// no longer (or not yet) available.
func (r *ring) since(off uint64) (data []byte, ok bool) {
	if off > r.end || off < r.start() {
		return nil, false
	}
	k := int(r.end - off)
	out := make([]byte, k)
	if k == 0 {
		return out, true
	}
	c := len(r.buf)
	from := (r.head + r.n - k) % c
	m := copy(out, r.buf[from:min(from+k, c)])
	if m < k {
		copy(out[m:], r.buf[:k-m])
	}
	return out, true
}
