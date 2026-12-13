package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/tunnel"
)

// DefaultWebPort is the preferred loopback port for the web interface.
const DefaultWebPort = 7681

// remote owns the loopback web listener and the active tunnel provider.
type remote struct {
	s         *Server
	providers map[string]tunnel.Provider

	mu       sync.Mutex
	enabled  bool
	ln       net.Listener
	srv      *http.Server
	localURL string
	cur      tunnel.Provider
}

func newRemote(s *Server, providers map[string]tunnel.Provider) *remote {
	return &remote{s: s, providers: providers}
}

func (r *remote) enable(port int, cfg tunnel.Config) error {
	r.disable("reconfigure")
	if cfg.Provider == "" {
		cfg.Provider = "none"
	}
	var p tunnel.Provider
	if cfg.Provider != "none" {
		p = r.providers[cfg.Provider]
		if p == nil {
			return protocol.Errf(protocol.CodeBadRequest, "unknown tunnel provider %q", cfg.Provider)
		}
		if err := p.Validate(cfg); err != nil {
			return err
		}
	}
	if port <= 0 || port > 65535 {
		port = DefaultWebPort
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return protocol.Errf(protocol.CodeUnavailable, "cannot open local web port: %v", err)
		}
	}
	actual := ln.Addr().(*net.TCPAddr).Port
	allowed := map[string]bool{
		fmt.Sprintf("127.0.0.1:%d", actual): true,
		fmt.Sprintf("localhost:%d", actual): true,
		fmt.Sprintf("[::1]:%d", actual):     true,
	}
	srv := &http.Server{
		Handler:           r.s.webHandler("local", false, func(h string) bool { return allowed[h] }),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()

	r.mu.Lock()
	r.ln, r.srv, r.localURL = ln, srv, fmt.Sprintf("http://127.0.0.1:%d", actual)
	r.mu.Unlock()

	if p != nil {
		h := r.s.webHandler(p.Name(), true, func(host string) bool {
			st := p.Status()
			return (st.State == tunnel.StateOnline || st.State == tunnel.StateReconnecting) &&
				st.PublicURL != "" && host == tunnel.HostOf(st.PublicURL)
		})
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		err := p.Start(ctx, cfg, h, func(st protocol.TunnelStatus) {
			if st.State == tunnel.StateError || st.State == tunnel.StateReconnecting {
				r.s.st.Audit("tunnel."+st.State, "", map[string]any{"provider": st.Provider})
			}
			go r.publish()
		})
		cancel()
		if err != nil {
			_ = p.Stop()
			r.shutdownLocal()
			r.publish()
			return err
		}
	}
	r.mu.Lock()
	r.enabled = true
	r.cur = p
	r.mu.Unlock()
	r.s.st.Audit("remote.enabled", "", map[string]any{"provider": cfg.Provider})
	r.s.log.Info("remote access enabled", "provider", cfg.Provider, "port", actual)
	r.publish()
	return nil
}

func (r *remote) shutdownLocal() {
	r.mu.Lock()
	srv := r.srv
	r.srv, r.ln, r.localURL = nil, nil, ""
	r.mu.Unlock()
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
		_ = srv.Close()
	}
}

// disable stops the tunnel and listeners, closes every browser connection
// and ends login sessions of non-trusted devices.
func (r *remote) disable(reason string) {
	r.mu.Lock()
	was := r.enabled
	p := r.cur
	r.enabled, r.cur = false, nil
	r.mu.Unlock()
	if p != nil {
		_ = p.Stop()
	}
	r.shutdownLocal()
	r.s.closeWebConns("remote access disabled")
	if !was {
		return
	}
	_ = r.s.auth.InvalidateTemporary()
	r.s.auth.CancelPairing()
	r.s.st.Audit("remote.disabled", "", map[string]any{"reason": reason})
	r.s.log.Info("remote access disabled", "reason", reason)
	r.publish()
}

func (r *remote) status() protocol.RemoteStatus {
	r.mu.Lock()
	st := protocol.RemoteStatus{Enabled: r.enabled, LocalURL: r.localURL}
	p := r.cur
	r.mu.Unlock()
	if p != nil {
		st.Tunnel = p.Status()
	} else {
		st.Tunnel = protocol.TunnelStatus{Provider: "none", State: tunnel.StateStopped}
	}
	for _, c := range r.s.connsSnapshot() {
		if !c.desktop {
			st.Connected++
		}
	}
	return st
}

func (r *remote) publish() {
	r.s.broadcast(protocol.NewEvent("remote.status", r.status()), "")
}

func (r *remote) detect() []tunnel.Availability {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	out := []tunnel.Availability{{Provider: "none", Available: true, Detail: "This Mac only (http://127.0.0.1)"}}
	for _, name := range []string{"ngrok", "cloudflare"} {
		if p := r.providers[name]; p != nil {
			out = append(out, p.Detect(ctx))
		}
	}
	return out
}
