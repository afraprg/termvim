package tunnel

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	ngrok "golang.ngrok.com/ngrok/v2"

	"termvim/core/internal/protocol"
)

// Ngrok runs an ngrok endpoint in-process using the official Go SDK
// (golang.ngrok.com/ngrok/v2, MIT). An ngrok account and authtoken are
// required; free accounts get one static dev domain and usage limits.
type Ngrok struct {
	Version string

	box    statusBox
	mu     sync.Mutex
	agent  ngrok.Agent
	ln     ngrok.EndpointListener
	srv    *http.Server
	cancel context.CancelFunc

	// newAgent is ngrok.NewAgent; tests replace it to check the agent's
	// lifetime without contacting ngrok.
	newAgent func(...ngrok.AgentOption) (ngrok.Agent, error)
}

func NewNgrok(version string) *Ngrok {
	n := &Ngrok{Version: version}
	n.box.st = protocol.TunnelStatus{Provider: "ngrok", State: StateStopped}
	return n
}

func (n *Ngrok) Name() string { return "ngrok" }

func (n *Ngrok) Detect(context.Context) Availability {
	return Availability{Provider: "ngrok", Available: true, Version: "ngrok-go v2 (built in)", NeedsSignup: true,
		Detail: "Requires a free ngrok account authtoken (dashboard.ngrok.com → Your Authtoken)."}
}

func (n *Ngrok) Validate(cfg Config) error {
	if strings.TrimSpace(cfg.Authtoken) == "" {
		return protocol.Errf(protocol.CodeBadRequest, "an ngrok authtoken is required")
	}
	if cfg.Domain != "" && (strings.ContainsAny(cfg.Domain, "/ :") || !strings.Contains(cfg.Domain, ".")) {
		return protocol.Errf(protocol.CodeBadRequest, "domain must be a bare hostname such as example.ngrok-free.app")
	}
	return nil
}

func (n *Ngrok) Start(ctx context.Context, cfg Config, h http.Handler, onStatus func(protocol.TunnelStatus)) error {
	if err := n.Validate(cfg); err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.agent != nil {
		return protocol.Errf(protocol.CodeConflict, "tunnel already running")
	}
	n.box.mu.Lock()
	n.box.onStatus = onStatus
	n.box.mu.Unlock()
	n.box.set(StateStarting, "", "")

	newAgent := n.newAgent
	if newAgent == nil {
		newAgent = ngrok.NewAgent
	}
	agent, err := newAgent(
		ngrok.WithAuthtoken(cfg.Authtoken),
		ngrok.WithClientInfo("termvim", n.Version),
		ngrok.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		ngrok.WithEventHandler(func(ev ngrok.Event) {
			switch e := ev.(type) {
			case *ngrok.EventAgentDisconnected:
				n.box.set(StateReconnecting, "", errString(e.Error))
			case ngrok.EventAgentDisconnected:
				n.box.set(StateReconnecting, "", errString(e.Error))
			case *ngrok.EventAgentConnectSucceeded, ngrok.EventAgentConnectSucceeded:
				if n.box.get().State == StateReconnecting {
					n.box.set(StateOnline, "", "")
				}
			}
		}),
	)
	if err != nil {
		n.box.set(StateError, "", friendlyNgrokError(err))
		return protocol.Errf(protocol.CodeBadRequest, "%s", friendlyNgrokError(err))
	}
	opts := []ngrok.EndpointOption{ngrok.WithDescription("Termvim remote access")}
	if cfg.Domain != "" {
		opts = append(opts, ngrok.WithURL("https://"+cfg.Domain))
	}
	// The SDK keeps the agent session (and its reconnect loop) alive only as
	// long as the context passed to Listen, so that context must live until
	// Stop, not just until the endpoint is up. The 30 s limit applies to
	// connecting only.
	life, cancel := context.WithCancel(context.Background())
	type result struct {
		ln  ngrok.EndpointListener
		err error
	}
	done := make(chan result, 1)
	go func() {
		ln, err := agent.Listen(life, opts...)
		done <- result{ln, err}
	}()
	var ln ngrok.EndpointListener
	select {
	case r := <-done:
		ln, err = r.ln, r.err
	case <-time.After(30 * time.Second):
		err = errors.New("timed out connecting to ngrok")
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err != nil {
		cancel()
		_ = agent.Disconnect()
		n.box.set(StateError, "", friendlyNgrokError(err))
		return protocol.Errf(protocol.CodeBadRequest, "%s", friendlyNgrokError(err))
	}
	publicURL := ln.URL().String()
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 15 * time.Second}
	n.agent, n.ln, n.srv, n.cancel = agent, ln, srv, cancel
	go func() {
		err := srv.Serve(ln)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			n.box.set(StateError, "", "tunnel listener stopped: "+err.Error())
		}
	}()
	n.box.set(StateOnline, publicURL, "")
	return nil
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return friendlyNgrokError(err)
}

// friendlyNgrokError maps SDK errors to actionable text without echoing
// credentials (the SDK never includes the token in errors).
func friendlyNgrokError(err error) string {
	var ne ngrok.Error
	if errors.As(err, &ne) {
		switch ne.Code() {
		case "ERR_NGROK_105", "ERR_NGROK_107":
			return "ngrok rejected the authtoken (" + ne.Code() + "). Check it at dashboard.ngrok.com."
		case "ERR_NGROK_108":
			return "Your ngrok account is already online elsewhere (" + ne.Code() + "). Free accounts allow one agent session."
		}
		return "ngrok error " + ne.Code() + ": " + firstLine(ne.Error())
	}
	return firstLine(err.Error())
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

func (n *Ngrok) Stop() error {
	n.mu.Lock()
	agent, ln, srv, cancel := n.agent, n.ln, n.srv, n.cancel
	n.agent, n.ln, n.srv, n.cancel = nil, nil, nil, nil
	n.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
		_ = srv.Close()
	}
	if ln != nil {
		_ = ln.Close()
	}
	if agent != nil {
		_ = agent.Disconnect()
	}
	if cancel != nil {
		cancel()
	}
	n.box.set(StateStopped, "", "")
	return nil
}

func (n *Ngrok) Status() protocol.TunnelStatus { return n.box.get() }
