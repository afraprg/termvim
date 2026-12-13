package tunnel

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"golang.ngrok.com/ngrok/v2"

	"termvim/core/internal/protocol"
)

// fakeAgent stands in for the ngrok SDK agent. Like the real one, its
// listener stops accepting as soon as the context given to Listen ends.
type fakeAgent struct {
	ngrok.Agent
	listenCtx context.Context
}

func (a *fakeAgent) Listen(ctx context.Context, _ ...ngrok.EndpointOption) (ngrok.EndpointListener, error) {
	a.listenCtx = ctx
	return &fakeListener{ctx: ctx, closed: make(chan struct{})}, nil
}

func (a *fakeAgent) Disconnect() error { return nil }

type fakeListener struct {
	ngrok.EndpointListener
	ctx    context.Context
	closed chan struct{}
}

func (l *fakeListener) Accept() (net.Conn, error) {
	select {
	case <-l.ctx.Done():
		return nil, errors.New("failed to accept connection: Listener closed")
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *fakeListener) Close() error {
	select {
	case <-l.closed:
	default:
		close(l.closed)
	}
	return nil
}

func (l *fakeListener) Addr() net.Addr { return &net.TCPAddr{} }

func (l *fakeListener) URL() *url.URL {
	return &url.URL{Scheme: "https", Host: "example.ngrok-free.app"}
}

// The agent session must outlive Start: a context that ends when Start
// returns tears the tunnel down right after it comes online (seen against
// the real ngrok service).
func TestNgrokTunnelOutlivesStart(t *testing.T) {
	fa := &fakeAgent{}
	n := NewNgrok("test")
	n.newAgent = func(...ngrok.AgentOption) (ngrok.Agent, error) { return fa, nil }

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	err := n.Start(ctx, Config{Provider: "ngrok", Authtoken: "test-token"}, http.NotFoundHandler(), func(protocol.TunnelStatus) {})
	cancel() // the caller's context ends, as it does in the server
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if st := n.Status(); st.State != StateOnline || st.PublicURL != "https://example.ngrok-free.app" {
		t.Fatalf("after Start returned: state %q (%s), want online", st.State, st.Error)
	}
	if fa.listenCtx.Err() != nil {
		t.Fatal("agent context ended with Start")
	}

	if err := n.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if fa.listenCtx.Err() == nil {
		t.Fatal("agent context still live after Stop")
	}
	if st := n.Status(); st.State != StateStopped {
		t.Fatalf("after Stop: state %q, want stopped", st.State)
	}
}
