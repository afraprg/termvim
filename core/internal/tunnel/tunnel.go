// Package tunnel exposes the remote web handler to the internet through a
// pluggable provider. Providers only ever receive the remote web handler; no
// admin endpoint is reachable through them.
package tunnel

import (
	"context"
	"net/http"
	"net/url"
	"sync"
	"time"

	"termvim/core/internal/protocol"
)

// States.
const (
	StateStopped      = "stopped"
	StateStarting     = "starting"
	StateOnline       = "online"
	StateReconnecting = "reconnecting"
	StateError        = "error"
)

// Config holds provider settings. Credentials are supplied by the desktop
// app from the Keychain and kept only in memory.
type Config struct {
	Provider  string `json:"provider"`            // "none" | "ngrok" | "cloudflare"
	Authtoken string `json:"authtoken,omitempty"` // ngrok
	Domain    string `json:"domain,omitempty"`    // ngrok reserved domain (optional)
	Mode      string `json:"mode,omitempty"`      // cloudflare: "quick" | "token"
	Token     string `json:"token,omitempty"`     // cloudflare tunnel token
	Hostname  string `json:"hostname,omitempty"`  // cloudflare public hostname (token mode)
	Port      int    `json:"port,omitempty"`      // cloudflare token mode origin port
	Binary    string `json:"binary,omitempty"`    // cloudflared path override
}

// Redacted returns a copy safe for logs.
func (c Config) Redacted() Config {
	if c.Authtoken != "" {
		c.Authtoken = "[redacted]"
	}
	if c.Token != "" {
		c.Token = "[redacted]"
	}
	return c
}

// Availability describes whether a provider can run on this machine.
type Availability struct {
	Provider    string `json:"provider"`
	Available   bool   `json:"available"`
	Version     string `json:"version,omitempty"`
	Detail      string `json:"detail,omitempty"`
	NeedsSignup bool   `json:"needsSignup"`
}

// Provider is a tunnel implementation.
type Provider interface {
	Name() string
	Detect(ctx context.Context) Availability
	Validate(cfg Config) error
	// Start begins serving h through the tunnel. It returns once the tunnel
	// is starting; status changes are reported through onStatus.
	Start(ctx context.Context, cfg Config, h http.Handler, onStatus func(protocol.TunnelStatus)) error
	Stop() error
	Status() protocol.TunnelStatus
}

// statusBox is a helper for providers to track and publish status.
type statusBox struct {
	mu       sync.Mutex
	st       protocol.TunnelStatus
	onStatus func(protocol.TunnelStatus)
}

func (b *statusBox) set(state, publicURL, errMsg string) {
	b.mu.Lock()
	b.st.State = state
	if publicURL != "" || state == StateStopped {
		b.st.PublicURL = publicURL
	}
	b.st.Error = errMsg
	b.st.Since = time.Now().Unix()
	st, fn := b.st, b.onStatus
	b.mu.Unlock()
	if fn != nil {
		fn(st)
	}
}

func (b *statusBox) get() protocol.TunnelStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.st
}

// HostOf returns the host[:port] of a public URL.
func HostOf(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err != nil {
		return ""
	}
	return u.Host
}
