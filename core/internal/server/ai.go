package server

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"termvim/core/internal/agent"
	"termvim/core/internal/protocol"
)

// AI requests. Every request names a session; browser connections need the
// device's AI grant for it (view < prompt < approve), on top of seeing the
// session. Configuration, credentials and provider management are desktop
// only (aiDesktopRoutes).

// registerAIRoutes is called from the router's init.
func registerAIRoutes() {
	for k, v := range map[string]handler{
		"ai.status":  (*Conn).hAIStatus,
		"ai.get":     (*Conn).hAIGet,
		"ai.send":    (*Conn).hAISend,
		"ai.answer":  (*Conn).hAIAnswer,
		"ai.approve": (*Conn).hAIApprove,
		"ai.cancel":  (*Conn).hAICancel,
		"ai.reset":   (*Conn).hAIReset,
	} {
		commonRoutes[k] = v
	}
	for k, v := range map[string]handler{
		"ai.configure":          (*Conn).hAIConfigure,
		"ai.settings.put":       (*Conn).hAISettingsPut,
		"ai.credentials.set":    (*Conn).hAICredentialsSet,
		"ai.credentials.remove": (*Conn).hAICredentialsRemove,
		"ai.provider.test":      (*Conn).hAIProviderTest,
		"ai.models":             (*Conn).hAIModels,
		"ai.history.clear":      (*Conn).hAIHistoryClear,
		"ai.chatgpt.signin":     (*Conn).hAIChatGPTSignIn,
	} {
		desktopRoutes[k] = v
	}
}

// aiLimiter bounds AI requests that cost money or interrupt the user.
type aiLimiter struct {
	mu    sync.Mutex
	times []time.Time
}

func (l *aiLimiter) allow(n int, per time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	keep := l.times[:0]
	for _, t := range l.times {
		if now.Sub(t) < per {
			keep = append(keep, t)
		}
	}
	l.times = keep
	if len(l.times) >= n {
		return false
	}
	l.times = append(l.times, now)
	return true
}

func (c *Conn) actor() agent.Actor {
	if c.desktop || c.principal == nil {
		return agent.Actor{Desktop: true}
	}
	return agent.Actor{DeviceID: c.principal.DeviceID, Name: c.principal.DeviceName, Grant: c.principal.AI}
}

// aiAllowed checks the connection's AI grant for a session.
func (c *Conn) aiAllowed(sessionID, want string) error {
	if c.desktop {
		return nil
	}
	if c.principal == nil || !c.principal.AIAllows(sessionID, want) {
		if c.principal != nil && c.principal.CanView(sessionID) && c.principal.AI == "none" {
			return protocol.Errf(protocol.CodeForbidden, "AI access is not enabled for this device; allow it on the Mac")
		}
		return errForbidden
	}
	return nil
}

func (c *Conn) aiRate() error {
	n, per := 30, time.Minute
	if c.desktop {
		n = 120
	}
	if !c.ai.allow(n, per) {
		return protocol.Errf(protocol.CodeRateLimited, "too many AI requests; wait a moment")
	}
	return nil
}

type aiSessionReq struct {
	Session string `json:"session"`
}

func (c *Conn) hAIStatus(json.RawMessage) (any, error) {
	if !c.desktop && (c.principal == nil || !protocol.AIAtLeast(c.principal.AI, "view")) {
		return map[string]any{"enabled": false, "access": "none"}, nil
	}
	st := c.srv.agent.Status()
	if !c.desktop {
		// Remote devices see what is needed to use the panel, not settings
		// or provider errors.
		var prov []map[string]any
		for _, p := range st.Providers {
			if p.Connected {
				prov = append(prov, map[string]any{"id": p.ID, "name": p.Name, "connected": true, "billing": p.Billing})
			}
		}
		return map[string]any{"enabled": st.Enabled, "provider": st.Provider, "model": st.Model, "mode": st.Mode,
			"providers": prov, "access": c.principal.AI}, nil
	}
	return st, nil
}

func (c *Conn) hAIGet(raw json.RawMessage) (any, error) {
	var r aiSessionReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if err := c.aiAllowed(r.Session, "view"); err != nil {
		return nil, err
	}
	if _, ok := c.srv.sm.Info(r.Session); !ok {
		return nil, protocol.Errf(protocol.CodeNotFound, "session not found")
	}
	return c.srv.agent.Get(r.Session), nil
}

func (c *Conn) hAISend(raw json.RawMessage) (any, error) {
	var r struct {
		Session string `json:"session"`
		Text    string `json:"text"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if err := c.aiAllowed(r.Session, "prompt"); err != nil {
		return nil, err
	}
	if err := c.aiRate(); err != nil {
		return nil, err
	}
	return nil, c.srv.agent.Send(c.actor(), r.Session, r.Text)
}

func (c *Conn) hAIAnswer(raw json.RawMessage) (any, error) {
	var r struct {
		Session string   `json:"session"`
		ItemID  string   `json:"itemId"`
		Choices []string `json:"choices"`
		Text    string   `json:"text"`
		Dismiss bool     `json:"dismiss"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if err := c.aiAllowed(r.Session, "prompt"); err != nil {
		return nil, err
	}
	if err := c.aiRate(); err != nil {
		return nil, err
	}
	return nil, c.srv.agent.Answer(c.actor(), r.Session, r.ItemID, r.Choices, r.Text, r.Dismiss)
}

func (c *Conn) hAIApprove(raw json.RawMessage) (any, error) {
	var r struct {
		Session  string `json:"session"`
		ItemID   string `json:"itemId"`
		Decision string `json:"decision"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	want := "approve"
	if r.Decision == "deny" {
		want = "prompt"
	}
	if err := c.aiAllowed(r.Session, want); err != nil {
		return nil, err
	}
	if err := c.aiRate(); err != nil {
		return nil, err
	}
	return nil, c.srv.agent.Approve(c.actor(), r.Session, r.ItemID, r.Decision)
}

func (c *Conn) hAICancel(raw json.RawMessage) (any, error) {
	var r aiSessionReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if err := c.aiAllowed(r.Session, "prompt"); err != nil {
		return nil, err
	}
	go c.srv.agent.Cancel(r.Session)
	return nil, nil
}

func (c *Conn) hAIReset(raw json.RawMessage) (any, error) {
	var r aiSessionReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if err := c.aiAllowed(r.Session, "prompt"); err != nil {
		return nil, err
	}
	if _, ok := c.srv.sm.Info(r.Session); !ok {
		return nil, protocol.Errf(protocol.CodeNotFound, "session not found")
	}
	c.srv.agent.Reset(r.Session)
	return nil, nil
}

func (c *Conn) hAIConfigure(raw json.RawMessage) (any, error) {
	var r struct {
		Session string `json:"session"`
		agent.Override
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if _, ok := c.srv.sm.Info(r.Session); !ok {
		return nil, protocol.Errf(protocol.CodeNotFound, "session not found")
	}
	return c.srv.agent.Configure(r.Session, r.Override)
}

func (c *Conn) hAISettingsPut(raw json.RawMessage) (any, error) {
	var s agent.Settings
	if err := decode(raw, &s); err != nil {
		return nil, err
	}
	out, err := c.srv.agent.PutSettings(s)
	if err == nil {
		c.srv.st.Audit("ai.settings", "", map[string]any{"mode": out.Mode, "provider": out.Provider, "retentionDays": out.RetentionDays, "enabled": out.Enabled})
	}
	return out, err
}

type providerReq struct {
	Provider string `json:"provider"`
}

func (c *Conn) hAICredentialsSet(raw json.RawMessage) (any, error) {
	var r struct {
		Provider string `json:"provider"`
		Secret   string `json:"secret"`
	}
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	var err error
	if r.Provider == "chatgpt" {
		ca := c.srv.agent.ChatGPT()
		if ca == nil {
			return nil, protocol.Errf(protocol.CodeUnavailable, "ChatGPT sign-in is not available")
		}
		err = ca.Restore(r.Secret)
	} else {
		err = c.srv.agent.SetCredential(r.Provider, r.Secret)
	}
	if err != nil {
		return nil, err
	}
	// Never the secret: only which provider was connected.
	c.srv.st.Audit("ai.credentials.set", "", map[string]any{"provider": r.Provider})
	return c.srv.agent.Status(), nil
}

func (c *Conn) hAICredentialsRemove(raw json.RawMessage) (any, error) {
	var r providerReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	c.srv.agent.RemoveCredential(r.Provider)
	c.srv.st.Audit("ai.credentials.removed", "", map[string]any{"provider": r.Provider})
	return c.srv.agent.Status(), nil
}

func (c *Conn) hAIProviderTest(raw json.RawMessage) (any, error) {
	var r providerReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	if err := c.srv.agent.Test(context.Background(), r.Provider); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

func (c *Conn) hAIModels(raw json.RawMessage) (any, error) {
	var r providerReq
	if err := decode(raw, &r); err != nil {
		return nil, err
	}
	return c.srv.agent.Models(context.Background(), r.Provider)
}

func (c *Conn) hAIHistoryClear(json.RawMessage) (any, error) {
	if err := c.srv.agent.ClearHistory(); err != nil {
		return nil, err
	}
	c.srv.st.Audit("ai.history.cleared", "", nil)
	return nil, nil
}

func (c *Conn) hAIChatGPTSignIn(json.RawMessage) (any, error) {
	ca := c.srv.agent.ChatGPT()
	if ca == nil {
		return nil, protocol.Errf(protocol.CodeUnavailable, "ChatGPT sign-in is not available")
	}
	return ca.StartSignIn()
}

// aiEventAllowed filters AI events for browser connections.
func aiEventAllowed(c *Conn, ev, sessionID string) (handled, allowed bool) {
	switch {
	case strings.HasPrefix(ev, "agent.") || strings.HasPrefix(ev, "command."):
		return true, c.principal != nil && c.principal.AIAllows(sessionID, "view")
	case strings.HasPrefix(ev, "ai."):
		return true, c.principal != nil && protocol.AIAtLeast(c.principal.AI, "view") && ev == "ai.status"
	}
	return false, false
}
