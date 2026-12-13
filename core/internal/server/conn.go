package server

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"termvim/core/internal/auth"
	"termvim/core/internal/protocol"
	"termvim/core/internal/session"
)

// transport writes frames to one client.
type transport interface {
	WriteText(ctx context.Context, b []byte) error
	WriteBinary(ctx context.Context, b []byte) error
	Close(reason string)
}

// Conn is one connected client (desktop over IPC, or a browser over WS).
type Conn struct {
	srv       *Server
	id        uint64
	desktop   bool
	via       string // "ipc" | "local" | tunnel provider
	principal *auth.Principal
	tr        transport

	ctrl chan []byte
	wake chan struct{}
	done chan struct{}
	once sync.Once

	ai aiLimiter

	mu     sync.Mutex
	subs   map[uint32]*session.Subscriber
	nextCh uint32
	hello  bool

	// afterReply runs once the current request's response is queued. Only the
	// connection's reader goroutine touches it.
	afterReply []func()
}

func newConn(srv *Server, tr transport, desktop bool, via string, p *auth.Principal) *Conn {
	return &Conn{
		srv: srv, tr: tr, desktop: desktop, via: via, principal: p,
		ctrl: make(chan []byte, 1024),
		wake: make(chan struct{}, 1),
		done: make(chan struct{}),
		subs: map[uint32]*session.Subscriber{},
	}
}

// Remote reports whether this is a browser connection.
func (c *Conn) Remote() bool { return !c.desktop }

func (c *Conn) notify() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// send queues a JSON message. A client that cannot keep up with control
// messages is disconnected rather than buffering without bound.
func (c *Conn) send(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		c.srv.log.Error("marshal", "err", err)
		return
	}
	select {
	case <-c.done:
	case c.ctrl <- b:
	default:
		c.close("control queue overflow")
	}
}

func (c *Conn) close(reason string) {
	c.once.Do(func() {
		close(c.done)
		c.tr.Close(reason)
		c.mu.Lock()
		subs := c.subs
		c.subs = map[uint32]*session.Subscriber{}
		c.mu.Unlock()
		for _, s := range subs {
			s.Detach()
		}
		c.srv.removeConn(c)
	})
}

// writeLoop is the only goroutine writing to the transport, which keeps
// frames ordered and naturally batches output while the socket is busy.
func (c *Conn) writeLoop() {
	timeout := 30 * time.Second
	if c.desktop {
		timeout = 2 * time.Minute
	}
	write := func(text bool, b []byte) bool {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		var err error
		if text {
			err = c.tr.WriteText(ctx, b)
		} else {
			err = c.tr.WriteBinary(ctx, b)
		}
		if err != nil {
			c.close("write failed")
			return false
		}
		return true
	}
	for {
		select {
		case <-c.done:
			return
		case b := <-c.ctrl:
			if !write(true, b) {
				return
			}
		case <-c.wake:
		}
		// Flush pending control messages first (responses precede the data
		// they describe, e.g. "attached" before the snapshot).
		for drained := false; !drained; {
			select {
			case b := <-c.ctrl:
				if !write(true, b) {
					return
				}
			default:
				drained = true
			}
		}
		c.mu.Lock()
		subs := make([]*session.Subscriber, 0, len(c.subs))
		for _, s := range c.subs {
			subs = append(subs, s)
		}
		c.mu.Unlock()
		for _, s := range subs {
			for _, f := range s.Drain() {
				if !write(false, f) {
					return
				}
			}
		}
	}
}

func (c *Conn) handleBinary(b []byte) {
	op, ch, payload, err := protocol.DecodeHeader(b)
	if err != nil || op != protocol.OpInput {
		return
	}
	if len(payload) > protocol.MaxInputPayload {
		c.send(protocol.NewEvent("error", protocol.Errf(protocol.CodeTooLarge, "input frame too large")))
		return
	}
	c.mu.Lock()
	sub := c.subs[ch]
	c.mu.Unlock()
	if sub == nil {
		return
	}
	if c.principal != nil && !c.principal.CanInteract(sub.Session().ID()) {
		return
	}
	if err := sub.Input(payload); err != nil {
		c.send(protocol.NewEvent("error", protocol.AsError(err)))
	}
}

// addSub makes a subscription's frames flow to this client. It is called
// after the attach response is queued, so the client always learns the
// channel before receiving its first frame.
func (c *Conn) addSub(sub *session.Subscriber) {
	select {
	case <-c.done:
		sub.Detach() // the connection closed while attaching
		return
	default:
	}
	c.mu.Lock()
	c.subs[sub.Ch] = sub
	c.mu.Unlock()
	// Re-check: close() may have swapped the map between the select and Lock.
	select {
	case <-c.done:
		if c.takeSub(sub.Ch) != nil {
			sub.Detach()
		}
		return
	default:
	}
	c.notify()
}

func (c *Conn) takeSub(ch uint32) *session.Subscriber {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.subs[ch]
	delete(c.subs, ch)
	return s
}

func (c *Conn) sub(ch uint32) *session.Subscriber {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.subs[ch]
}

func (c *Conn) allocCh() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextCh++
	return c.nextCh
}

// detachSession drops every attachment to a session (e.g. access revoked).
func (c *Conn) detachSession(id string) {
	c.mu.Lock()
	var subs []*session.Subscriber
	for ch, s := range c.subs {
		if s.Session().ID() == id {
			subs = append(subs, s)
			delete(c.subs, ch)
		}
	}
	c.mu.Unlock()
	for _, s := range subs {
		s.Detach()
		c.send(protocol.NewEvent("detached", map[string]any{"ch": s.Ch}))
	}
}
