// Package server connects clients (desktop IPC, browser WebSocket) to the
// session manager, and owns remote access (web listeners and tunnels).
package server

import (
	"log/slog"
	"strings"
	"sync"
	"time"

	"termvim/core/internal/agent"
	"termvim/core/internal/auth"
	"termvim/core/internal/protocol"
	"termvim/core/internal/session"
	"termvim/core/internal/store"
	"termvim/core/internal/tunnel"
)

// Options configures a Server.
type Options struct {
	Version  string
	Log      *slog.Logger
	Store    *store.Store
	Sessions *session.Manager
	WebRoot  string // directory with the built web app
	IPCToken string
	// Providers overrides tunnel providers (tests).
	Providers map[string]tunnel.Provider
	// AILimits overrides the agent's limits (tests).
	AILimits agent.Limits
}

// Server is the hub for all client connections.
type Server struct {
	version  string
	log      *slog.Logger
	st       *store.Store
	sm       *session.Manager
	auth     *auth.Manager
	webRoot  string
	ipcToken string

	mu     sync.Mutex
	conns  map[*Conn]struct{}
	nextID uint64

	remote *remote
	agent  *agent.Agent
	stop   chan struct{}
}

// New creates the server and wires session/auth events to clients.
func New(o Options) *Server {
	s := &Server{
		version: o.Version, log: o.Log, st: o.Store, sm: o.Sessions,
		webRoot: o.WebRoot, ipcToken: o.IPCToken,
		conns: map[*Conn]struct{}{},
		stop:  make(chan struct{}),
	}
	s.auth = auth.New(o.Store, auth.Hooks{
		PairingRequested: func(r protocol.PairingRequest) {
			s.broadcast(protocol.NewEvent("pairing.request", r), "")
		},
		PairingResolved: func(id, state string) {
			s.broadcast(protocol.NewEvent("pairing.resolved", map[string]string{"id": id, "state": state}), "")
		},
		DevicesChanged: func() { s.broadcast(protocol.NewEvent("devices.changed", nil), "") },
		DeviceRevoked:  func(id string) { s.disconnectDevice(id, "device access changed") },
	})
	providers := o.Providers
	if providers == nil {
		providers = map[string]tunnel.Provider{
			"ngrok":      tunnel.NewNgrok(o.Version),
			"cloudflare": tunnel.NewCloudflare(),
		}
	}
	s.remote = newRemote(s, providers)
	s.agent = agent.New(agent.Options{Terminal: o.Sessions, Store: o.Store, Log: o.Log, Limits: o.AILimits, Emit: s.broadcast})
	s.sm.SetEmitter(func(ev protocol.Event, sessionID string) {
		if ev.Ev == "session.removed" && sessionID != "" {
			go s.agent.Forget(sessionID)
		}
		s.broadcast(ev, sessionID)
	})
	go s.revalidateLoop()
	return s
}

// Agent exposes the AI agent (provider setup in main, tests).
func (s *Server) Agent() *agent.Agent { return s.agent }

// Auth exposes the auth manager (tests).
func (s *Server) Auth() *auth.Manager { return s.auth }

func (s *Server) addConn(c *Conn) {
	s.mu.Lock()
	s.nextID++
	c.id = s.nextID
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	if c.principal != nil {
		s.broadcast(protocol.NewEvent("client.connected", map[string]any{
			"deviceId": c.principal.DeviceID, "deviceName": c.principal.DeviceName, "via": c.via,
		}), "")
		s.broadcast(protocol.NewEvent("devices.changed", nil), "")
		s.st.Audit("device.connected", c.principal.DeviceID, map[string]any{"via": c.via})
	}
}

func (s *Server) removeConn(c *Conn) {
	s.mu.Lock()
	_, ok := s.conns[c]
	delete(s.conns, c)
	s.mu.Unlock()
	if ok && c.principal != nil {
		s.broadcast(protocol.NewEvent("client.disconnected", map[string]any{
			"deviceId": c.principal.DeviceID, "deviceName": c.principal.DeviceName, "via": c.via,
		}), "")
		s.broadcast(protocol.NewEvent("devices.changed", nil), "")
		s.st.Audit("device.disconnected", c.principal.DeviceID, map[string]any{"via": c.via})
	}
}

func (s *Server) connsSnapshot() []*Conn {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Conn, 0, len(s.conns))
	for c := range s.conns {
		out = append(out, c)
	}
	return out
}

// desktopOnly events never reach browser clients.
func desktopOnly(ev string) bool {
	for _, p := range []string{"pairing.", "devices.", "remote.", "client.", "settings.", "ai.credentials."} {
		if strings.HasPrefix(ev, p) {
			return true
		}
	}
	return false
}

// broadcast delivers an event to every connection allowed to see it.
func (s *Server) broadcast(ev protocol.Event, sessionID string) {
	for _, c := range s.connsSnapshot() {
		if !c.desktop {
			if desktopOnly(ev.Ev) {
				continue
			}
			if sessionID != "" && !c.principal.CanView(sessionID) {
				continue
			}
			if handled, ok := aiEventAllowed(c, ev.Ev, sessionID); handled && !ok {
				continue
			}
		}
		c.mu.Lock()
		ready := c.hello
		c.mu.Unlock()
		if !ready {
			continue
		}
		if ev.Ev == "ai.status" && !c.desktop {
			// The full status has settings, provider errors and the ChatGPT
			// account: browsers are told it changed and fetch their own view.
			c.send(protocol.NewEvent("ai.status", map[string]any{"changed": true}))
			continue
		}
		c.send(ev)
	}
}

// disconnectDevice closes every connection of a device.
func (s *Server) disconnectDevice(deviceID, reason string) {
	for _, c := range s.connsSnapshot() {
		if c.principal != nil && c.principal.DeviceID == deviceID {
			c.close(reason)
		}
	}
}

// closeWebConns closes all browser connections.
func (s *Server) closeWebConns(reason string) {
	for _, c := range s.connsSnapshot() {
		if !c.desktop {
			c.close(reason)
		}
	}
}

// connectedCounts returns live web connections per device.
func (s *Server) connectedCounts() map[string]int {
	out := map[string]int{}
	for _, c := range s.connsSnapshot() {
		if c.principal != nil {
			out[c.principal.DeviceID]++
		}
	}
	return out
}

// revalidateLoop drops web connections whose login expired, and purges
// expired rows.
func (s *Server) revalidateLoop() {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	purge := time.Now()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
		}
		for _, c := range s.connsSnapshot() {
			if c.principal != nil && !s.auth.StillValid(c.principal) {
				c.close("login expired")
			}
		}
		if time.Since(purge) > 10*time.Minute {
			purge = time.Now()
			_ = s.st.PurgeExpired(time.Now().Unix())
		}
	}
}

// Shutdown stops remote access and closes all connections.
func (s *Server) Shutdown() {
	select {
	case <-s.stop:
		return
	default:
		close(s.stop)
	}
	s.remote.disable("shutdown")
	for _, c := range s.connsSnapshot() {
		c.close("shutdown")
	}
}
