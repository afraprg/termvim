package session

import (
	"sync"

	"termvim/core/internal/protocol"
)

const maxCoalesce = 128 << 10 // largest OUTPUT frame produced by coalescing

type item struct {
	op         byte
	off        uint64
	data       []byte
	cols, rows uint16
}

// Subscriber is one client attachment to a session (one channel on one
// connection). Output is queued here by the session and drained by the
// connection's writer goroutine.
type Subscriber struct {
	Ch          uint32
	Interactive bool
	Remote      bool
	Desktop     bool
	DeviceID    string

	s         *Session
	notify    func()
	onControl func(isController bool)

	mu           sync.Mutex
	items        []item
	bytes        int
	limit        int
	needSnapshot bool
	detached     bool
	wantCols     int
	wantRows     int
}

// Session returns the attached session.
func (sub *Subscriber) Session() *Session { return sub.s }

// pushOutput queues output; called with the session lock held.
func (sub *Subscriber) pushOutput(off uint64, data []byte) {
	sub.mu.Lock()
	if sub.detached || sub.needSnapshot {
		sub.mu.Unlock()
		return
	}
	if sub.bytes+len(data) > sub.limit {
		// Slow client: drop the backlog and resynchronise with a snapshot.
		sub.items = nil
		sub.bytes = 0
		sub.needSnapshot = true
		sub.mu.Unlock()
		sub.notify()
		return
	}
	if n := len(sub.items); n > 0 {
		last := &sub.items[n-1]
		if last.op == protocol.OpOutput && last.off+uint64(len(last.data)) == off && len(last.data)+len(data) <= maxCoalesce {
			last.data = append(last.data, data...)
			sub.bytes += len(data)
			sub.mu.Unlock()
			sub.notify()
			return
		}
	}
	sub.items = append(sub.items, item{op: protocol.OpOutput, off: off, data: append([]byte(nil), data...)})
	sub.bytes += len(data)
	sub.mu.Unlock()
	sub.notify()
}

// requestSnapshot forces a resync; called with the session lock held.
func (sub *Subscriber) requestSnapshot() {
	sub.mu.Lock()
	sub.items = nil
	sub.bytes = 0
	sub.needSnapshot = true
	sub.mu.Unlock()
	sub.notify()
}

// Drain returns the encoded frames queued for this subscriber, building a
// snapshot first if one is needed. It is called by the connection writer.
func (sub *Subscriber) Drain() [][]byte {
	sub.mu.Lock()
	need := sub.needSnapshot
	detached := sub.detached
	sub.mu.Unlock()
	if detached {
		return nil
	}
	var frames [][]byte
	if need {
		if f := sub.s.snapshotFor(sub); f != nil {
			frames = append(frames, f)
		}
	}
	sub.mu.Lock()
	items := sub.items
	sub.items = nil
	sub.bytes = 0
	sub.mu.Unlock()
	for _, it := range items {
		switch it.op {
		case protocol.OpOutput:
			frames = append(frames, protocol.EncodeOutput(sub.Ch, it.off, it.data))
		case protocol.OpResize:
			frames = append(frames, protocol.EncodeResize(sub.Ch, it.cols, it.rows))
		}
	}
	return frames
}

// Pending reports whether Drain would return anything.
func (sub *Subscriber) Pending() bool {
	sub.mu.Lock()
	defer sub.mu.Unlock()
	return !sub.detached && (sub.needSnapshot || len(sub.items) > 0)
}

// Input writes keyboard/paste input to the session.
func (sub *Subscriber) Input(data []byte) error {
	if !sub.Interactive {
		return protocol.Errf(protocol.CodeForbidden, "read-only attachment")
	}
	return sub.s.input(sub, data)
}

// Clear empties the screen and the scrollback for every client (⌘K).
func (sub *Subscriber) Clear() error {
	if !sub.Interactive {
		return protocol.Errf(protocol.CodeForbidden, "read-only attachment")
	}
	return sub.s.clear(sub)
}

// Resize requests a PTY size; applied only for the controller (or claims
// control when there is none).
func (sub *Subscriber) Resize(cols, rows int) (applied bool) {
	return sub.s.requestResize(sub, cols, rows)
}

// TakeControl makes this attachment the size controller.
func (sub *Subscriber) TakeControl(cols, rows int) error {
	if !sub.Interactive {
		return protocol.Errf(protocol.CodeForbidden, "read-only attachment cannot take control")
	}
	sub.s.takeControl(sub, cols, rows)
	return nil
}

// IsController reports whether this attachment controls the PTY size.
func (sub *Subscriber) IsController() bool {
	sub.s.mu.Lock()
	defer sub.s.mu.Unlock()
	return sub.s.controller == sub
}

// Detach removes the attachment.
func (sub *Subscriber) Detach() { sub.s.detach(sub) }
