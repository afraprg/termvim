// Package agent runs the AI terminal agent: one conversation per terminal
// session, a tool loop that executes commands through the approval policy and
// the shell-integration executor, and events for every client watching.
// See docs/ai-agent.md.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"termvim/core/internal/agent/llm"
	"termvim/core/internal/agent/policy"
	"termvim/core/internal/protocol"
	"termvim/core/internal/session"
)

// Terminal is what the agent needs from the session manager.
type Terminal interface {
	Status(id string) (session.TerminalStatus, error)
	RecentText(id string, lines int) (string, error)
	Exec(ctx context.Context, id, command string, o session.ExecOptions) (*session.ExecResult, error)
}

// Store persists conversations and settings.
type Store interface {
	LoadConversation(id string) ([]byte, error) // nil, nil when absent
	SaveConversation(id string, data []byte) error
	DeleteConversation(id string) error
	PurgeConversations(before time.Time) error
	ClearConversations() error
	Setting(key string, v any) error
	PutSetting(key string, value json.RawMessage) error
	Audit(kind, deviceID string, detail map[string]any)
}

// Limits bound one run.
type Limits struct {
	ToolCalls      int
	Turns          int
	Duration       time.Duration // active time (waiting for the user does not count)
	CommandTimeout time.Duration // default per command
	MaxTimeout     time.Duration
	ModelOutput    int // bytes of command output sent to the model
	Concurrent     int // runs at once across all conversations
	ApprovalTTL    time.Duration
	CompactAt      int // history size (bytes of JSON) that triggers compaction
}

// DefaultLimits are documented in docs/ai-agent.md.
var DefaultLimits = Limits{
	ToolCalls: 40, Turns: 60, Duration: 30 * time.Minute,
	CommandTimeout: 60 * time.Second, MaxTimeout: 600 * time.Second,
	ModelOutput: 12 << 10, Concurrent: 3, ApprovalTTL: 10 * time.Minute,
	CompactAt: 400 << 10,
}

// Settings are the user's AI preferences (setting key "ai").
type Settings struct {
	Enabled       bool              `json:"enabled"`
	Provider      string            `json:"provider,omitempty"` // "" = first connected
	Models        map[string]string `json:"models,omitempty"`   // default model per provider
	Mode          string            `json:"mode"`               // ask | smart | auto
	Effort        string            `json:"effort,omitempty"`   // Anthropic effort
	RetentionDays int               `json:"retentionDays"`      // 0 = memory only
}

// DefaultSettings applies when nothing is stored.
func DefaultSettings() Settings {
	return Settings{Enabled: true, Mode: policy.ModeSmart, Effort: "high", RetentionDays: 30, Models: map[string]string{}}
}

// Providers known to the agent, in preference order.
var providerOrder = []string{"anthropic", "openai", "chatgpt", "mock"}

var providerNames = map[string]string{
	"anthropic": "Anthropic (Claude API)",
	"openai":    "OpenAI API",
	"chatgpt":   "ChatGPT plan",
	"mock":      "Mock (tests)",
}

var providerBilling = map[string]string{
	"anthropic": "Billed to your Claude Console account (API usage).",
	"openai":    "Billed to your OpenAI Platform account (API usage).",
	"chatgpt":   "Uses your ChatGPT plan's limits. Not API billing.",
	"mock":      "No requests leave this Mac.",
}

// Options configure an Agent.
type Options struct {
	Terminal Terminal
	Store    Store
	Log      *slog.Logger
	Limits   Limits
	// Emit delivers an event to clients allowed to see the session.
	Emit func(ev protocol.Event, sessionID string)
}

// Agent owns all conversations.
type Agent struct {
	term   Terminal
	store  Store
	log    *slog.Logger
	limits Limits
	emit   func(ev protocol.Event, sessionID string)
	sem    chan struct{}

	mu        sync.Mutex
	convs     map[string]*conversation
	settings  Settings
	providers map[string]llm.Provider
	provErr   map[string]string
	chatgpt   *ChatGPTAuth
}

// New creates the agent and loads its settings.
func New(o Options) *Agent {
	if o.Limits.ToolCalls == 0 {
		o.Limits = DefaultLimits
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	a := &Agent{
		term: o.Terminal, store: o.Store, log: o.Log, limits: o.Limits, emit: o.Emit,
		sem:       make(chan struct{}, o.Limits.Concurrent),
		convs:     map[string]*conversation{},
		settings:  DefaultSettings(),
		providers: map[string]llm.Provider{},
		provErr:   map[string]string{},
	}
	if o.Store != nil {
		var s Settings
		if err := o.Store.Setting("ai", &s); err == nil {
			a.settings = normalize(s)
		}
	}
	return a
}

func normalize(s Settings) Settings {
	d := DefaultSettings()
	if !policy.ValidMode(s.Mode) {
		s.Mode = d.Mode
	}
	switch s.Effort {
	case "", "low", "medium", "high", "xhigh", "max":
	default:
		s.Effort = d.Effort
	}
	if s.RetentionDays < 0 || s.RetentionDays > 3650 {
		s.RetentionDays = d.RetentionDays
	}
	if s.Models == nil {
		s.Models = map[string]string{}
	}
	return s
}

// Settings returns the current settings.
func (a *Agent) Settings() Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.settings
	s.Models = map[string]string{}
	for k, v := range a.settings.Models {
		s.Models[k] = v
	}
	return s
}

// PutSettings validates, stores and applies settings.
func (a *Agent) PutSettings(s Settings) (Settings, error) {
	if !policy.ValidMode(s.Mode) {
		return Settings{}, protocol.Errf(protocol.CodeBadRequest, "mode must be ask, smart or auto")
	}
	if s.Provider != "" && providerNames[s.Provider] == "" {
		return Settings{}, protocol.Errf(protocol.CodeBadRequest, "unknown provider")
	}
	for p, m := range s.Models {
		if providerNames[p] == "" || len(m) > 200 {
			return Settings{}, protocol.Errf(protocol.CodeBadRequest, "invalid model")
		}
	}
	s = normalize(s)
	if a.store != nil {
		b, _ := json.Marshal(s)
		if err := a.store.PutSetting("ai", b); err != nil {
			return Settings{}, err
		}
	}
	a.mu.Lock()
	a.settings = s
	a.mu.Unlock()
	if s.RetentionDays == 0 && a.store != nil {
		_ = a.store.ClearConversations()
	}
	a.broadcastStatus()
	return s, nil
}

// SetProvider registers (or with nil removes) a provider instance.
func (a *Agent) SetProvider(id string, p llm.Provider) {
	a.mu.Lock()
	if p == nil {
		delete(a.providers, id)
	} else {
		a.providers[id] = p
	}
	delete(a.provErr, id)
	a.mu.Unlock()
	a.broadcastStatus()
}

// SetCredential connects a provider with an API key held in memory only.
func (a *Agent) SetCredential(id, secret string) error {
	secret = strings.TrimSpace(secret)
	if secret == "" || len(secret) > 4096 || !utf8.ValidString(secret) || strings.ContainsAny(secret, "\r\n\t ") {
		return protocol.Errf(protocol.CodeBadRequest, "the key is empty or malformed")
	}
	switch id {
	case "anthropic":
		a.SetProvider(id, llm.NewAnthropic(llm.AnthropicConfig{APIKey: secret}))
	case "openai":
		a.SetProvider(id, llm.NewOpenAI(llm.OpenAIConfig{ID: "openai", Token: func(context.Context) (string, error) { return secret, nil }}))
	default:
		return protocol.Errf(protocol.CodeBadRequest, "this provider does not take an API key")
	}
	return nil
}

// RemoveCredential disconnects a provider.
func (a *Agent) RemoveCredential(id string) {
	if id == "chatgpt" {
		a.mu.Lock()
		ca := a.chatgpt
		a.mu.Unlock()
		if ca != nil {
			ca.SignOut()
		}
	}
	a.SetProvider(id, nil)
}

func (a *Agent) provider(id string) llm.Provider {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.providers[id]
}

// providerFor picks the provider and model for a conversation.
func (a *Agent) providerFor(o Override) (string, string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := o.Provider
	if id == "" || a.providers[id] == nil {
		id = a.settings.Provider
	}
	if id == "" || a.providers[id] == nil {
		id = ""
		for _, p := range providerOrder {
			if a.providers[p] != nil {
				id = p
				break
			}
		}
	}
	model := ""
	if o.Model != "" && (o.Provider == "" || o.Provider == id) {
		model = o.Model
	}
	if model == "" {
		model = a.settings.Models[id]
	}
	if model == "" && id == "anthropic" {
		model = llm.DefaultAnthropicModel
	}
	return id, model
}

func (a *Agent) modeFor(o Override) string {
	if o.Mode != "" {
		return o.Mode
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.settings.Mode
}

// ProviderStatus describes one provider for the settings UI.
type ProviderStatus struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Billing   string `json:"billing"`
	Model     string `json:"model,omitempty"`
	Error     string `json:"error,omitempty"`
	Account   string `json:"account,omitempty"` // ChatGPT: email from the ID token
	Plan      string `json:"plan,omitempty"`
}

// Status is returned by ai.status.
type Status struct {
	Enabled   bool             `json:"enabled"`
	Provider  string           `json:"provider"` // active default provider ("" = none)
	Model     string           `json:"model"`
	Mode      string           `json:"mode"`
	Providers []ProviderStatus `json:"providers"`
	Settings  Settings         `json:"settings"`
	Limits    map[string]any   `json:"limits"`
}

// Status reports providers and settings. It never includes credentials.
func (a *Agent) Status() Status {
	pid, model := a.providerFor(Override{})
	s := a.Settings()
	st := Status{Enabled: s.Enabled, Provider: pid, Model: model, Mode: s.Mode, Settings: s,
		Limits: map[string]any{
			"toolCalls": a.limits.ToolCalls, "turns": a.limits.Turns, "durationSec": int(a.limits.Duration.Seconds()),
			"commandTimeoutSec": int(a.limits.CommandTimeout.Seconds()), "modelOutputBytes": a.limits.ModelOutput,
		}}
	a.mu.Lock()
	ca := a.chatgpt
	for _, id := range providerOrder {
		if id == "mock" && a.providers[id] == nil {
			continue
		}
		ps := ProviderStatus{ID: id, Name: providerNames[id], Connected: a.providers[id] != nil, Billing: providerBilling[id], Error: a.provErr[id], Model: a.settings.Models[id]}
		if id == "anthropic" && ps.Model == "" {
			ps.Model = llm.DefaultAnthropicModel
		}
		st.Providers = append(st.Providers, ps)
	}
	a.mu.Unlock()
	if ca != nil {
		for i := range st.Providers {
			if st.Providers[i].ID == "chatgpt" {
				st.Providers[i].Account, st.Providers[i].Plan = ca.Account()
			}
		}
	}
	return st
}

func (a *Agent) broadcastStatus() {
	if a.emit != nil {
		a.emit(protocol.NewEvent("ai.status", a.Status()), "")
	}
}

func (a *Agent) setProviderError(id string, err error) {
	a.mu.Lock()
	if err == nil {
		delete(a.provErr, id)
	} else {
		a.provErr[id] = err.Error()
	}
	a.mu.Unlock()
}

// Models lists a provider's models.
func (a *Agent) Models(ctx context.Context, id string) ([]llm.Model, error) {
	p := a.provider(id)
	if p == nil {
		return nil, protocol.Errf(protocol.CodeUnavailable, "%s is not connected", providerNames[id])
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	ms, err := p.Models(ctx)
	a.setProviderError(id, err)
	if err != nil {
		return nil, providerErr(err)
	}
	return ms, nil
}

// Test checks a provider's credentials with a model listing (no inference).
func (a *Agent) Test(ctx context.Context, id string) error {
	_, err := a.Models(ctx, id)
	a.broadcastStatus()
	return err
}

func providerErr(err error) *protocol.Error {
	var e *llm.Error
	if errors.As(err, &e) {
		code := protocol.CodeUnavailable
		switch e.Kind {
		case llm.ErrAuth, llm.ErrPermission, llm.ErrNotEligible:
			code = protocol.CodeForbidden
		case llm.ErrRateLimit, llm.ErrUsageLimit:
			code = protocol.CodeRateLimited
		case llm.ErrBadRequest:
			code = protocol.CodeBadRequest
		}
		return protocol.Errf(code, "%s", e.Error())
	}
	return protocol.Errf(protocol.CodeUnavailable, "the provider request failed")
}

// conv returns the conversation of a session, loading it if stored.
func (a *Agent) conv(id string) *conversation {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c := a.convs[id]; c != nil {
		return c
	}
	c := &conversation{a: a, id: id, state: StateIdle, byID: map[string]*Item{}, allowed: map[string]bool{}, waiters: map[string]chan decision{}}
	if a.store != nil && a.settings.RetentionDays != 0 {
		if b, err := a.store.LoadConversation(id); err == nil && b != nil {
			if err := c.decode(b); err != nil {
				a.log.Warn("ai conversation unreadable; starting fresh", "session", id)
				c.items, c.history, c.pending = nil, nil, nil
				c.byID = map[string]*Item{}
			}
		}
	}
	a.convs[id] = c
	return c
}

// Get returns a conversation snapshot.
func (a *Agent) Get(sessionID string) Snapshot {
	c := a.conv(sessionID)
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

// Actor is who makes a request.
type Actor struct {
	Desktop  bool
	DeviceID string
	Name     string
	Grant    string // device AI grant: none | view | prompt | approve
}

func (ac Actor) label() string {
	if ac.Desktop {
		return "desktop"
	}
	if ac.Name != "" {
		return ac.Name
	}
	return "remote device"
}

// Send adds a user message and starts a run.
func (a *Agent) Send(ac Actor, sessionID, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return protocol.Errf(protocol.CodeBadRequest, "the message is empty")
	}
	if len(text) > 16<<10 || !utf8.ValidString(text) {
		return protocol.Errf(protocol.CodeTooLarge, "the message is too long (16 KiB at most)")
	}
	if !a.Settings().Enabled {
		return protocol.Errf(protocol.CodeUnavailable, "AI mode is turned off in Settings")
	}
	if _, err := a.term.Status(sessionID); err != nil {
		return protocol.Errf(protocol.CodeNotFound, "the terminal session is not running")
	}
	c := a.conv(sessionID)
	c.mu.Lock()
	if c.cancel != nil {
		// A free-text reply to an open question answers it.
		for i := len(c.items) - 1; i >= 0; i-- {
			it := c.items[i]
			if it.Question != nil && it.Question.Status == "open" && (it.Question.AllowCustom || it.Question.Mode == "text") {
				c.mu.Unlock()
				return a.Answer(ac, sessionID, it.ID, nil, text, false)
			}
		}
		c.mu.Unlock()
		return protocol.Errf(protocol.CodeConflict, "the assistant is working; wait, answer its request, or stop it")
	}
	pid, model := a.providerFor(c.override)
	if pid == "" {
		c.mu.Unlock()
		return protocol.Errf(protocol.CodeUnavailable, "no AI provider is connected; add one in Settings › AI Providers")
	}
	select {
	case a.sem <- struct{}{}:
	default:
		c.mu.Unlock()
		return protocol.Errf(protocol.CodeRateLimited, "too many assistant runs at once; try again when one finishes")
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	c.done = make(chan struct{})
	c.run++
	c.planItem = ""
	c.addLocked(&Item{Kind: KindUser, Text: text}, "")
	c.emitLocked("agent.started", map[string]any{"run": c.run, "provider": pid, "model": model})
	c.setStateLocked(StatePlanning)
	done := c.done
	c.mu.Unlock()
	if a.store != nil {
		a.store.Audit("ai.run", ac.DeviceID, map[string]any{"session": sessionID, "provider": pid, "model": model, "by": ac.label()})
	}
	go func() {
		defer func() { <-a.sem }()
		defer close(done)
		a.runLoop(ctx, c, text, pid, model)
	}()
	return nil
}

// Cancel stops the running run of a session.
func (a *Agent) Cancel(sessionID string) {
	a.mu.Lock()
	c := a.convs[sessionID]
	a.mu.Unlock()
	if c == nil {
		return
	}
	c.mu.Lock()
	cancel, done := c.cancel, c.done
	c.mu.Unlock()
	if cancel != nil {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
		}
	}
}

// Reset clears a conversation (stopping any run).
func (a *Agent) Reset(sessionID string) {
	a.Cancel(sessionID)
	c := a.conv(sessionID)
	c.mu.Lock()
	c.items, c.history, c.pending = nil, nil, nil
	c.byID = map[string]*Item{}
	c.allowed = map[string]bool{}
	c.thread, c.threadOf = nil, ""
	c.usage = llm.Usage{}
	c.state = StateIdle
	c.emitLocked("agent.reset", map[string]any{"snapshot": c.snapshotLocked()})
	c.mu.Unlock()
	if a.store != nil {
		_ = a.store.DeleteConversation(sessionID)
	}
}

// Forget drops a conversation when its session is deleted.
func (a *Agent) Forget(sessionID string) {
	a.Cancel(sessionID)
	a.mu.Lock()
	delete(a.convs, sessionID)
	a.mu.Unlock()
	if a.store != nil {
		_ = a.store.DeleteConversation(sessionID)
	}
}

// ClearHistory removes every stored conversation.
func (a *Agent) ClearHistory() error {
	a.mu.Lock()
	ids := make([]string, 0, len(a.convs))
	for id := range a.convs {
		ids = append(ids, id)
	}
	a.mu.Unlock()
	sort.Strings(ids)
	for _, id := range ids {
		a.Reset(id)
	}
	if a.store != nil {
		return a.store.ClearConversations()
	}
	return nil
}

// Purge applies the retention period.
func (a *Agent) Purge() {
	days := a.Settings().RetentionDays
	if a.store == nil || days == 0 {
		return
	}
	_ = a.store.PurgeConversations(time.Now().Add(-time.Duration(days) * 24 * time.Hour))
}

// Configure sets a conversation's overrides (desktop only).
func (a *Agent) Configure(sessionID string, o Override) (Snapshot, error) {
	if o.Mode != "" && !policy.ValidMode(o.Mode) {
		return Snapshot{}, protocol.Errf(protocol.CodeBadRequest, "mode must be ask, smart or auto")
	}
	if o.Provider != "" && providerNames[o.Provider] == "" {
		return Snapshot{}, protocol.Errf(protocol.CodeBadRequest, "unknown provider")
	}
	if len(o.Model) > 200 {
		return Snapshot{}, protocol.Errf(protocol.CodeBadRequest, "invalid model")
	}
	c := a.conv(sessionID)
	c.mu.Lock()
	c.override = o
	s := c.snapshotLocked()
	c.emitLocked("agent.configured", map[string]any{"override": o, "mode": s.Mode, "provider": s.Provider, "model": s.Model})
	c.mu.Unlock()
	c.save()
	return s, nil
}

// Answer replies to an open question.
func (a *Agent) Answer(ac Actor, sessionID, itemID string, choices []string, text string, dismiss bool) error {
	if len(text) > 4096 || len(choices) > 16 {
		return protocol.Errf(protocol.CodeTooLarge, "the answer is too long")
	}
	c := a.conv(sessionID)
	c.mu.Lock()
	defer c.mu.Unlock()
	it := c.byID[itemID]
	ch := c.waiters[itemID]
	if it == nil || it.Question == nil || it.Question.Status != "open" || ch == nil {
		return protocol.Errf(protocol.CodeNotFound, "this question is no longer open")
	}
	q := it.Question
	if !dismiss {
		valid := map[string]bool{}
		for _, o := range q.Options {
			valid[o.ID] = true
		}
		for _, ch := range choices {
			if !valid[ch] {
				return protocol.Errf(protocol.CodeBadRequest, "unknown choice")
			}
		}
		if q.Mode == "single" && len(choices) > 1 {
			return protocol.Errf(protocol.CodeBadRequest, "choose one option")
		}
		if text != "" && !q.AllowCustom && q.Mode != "text" {
			return protocol.Errf(protocol.CodeBadRequest, "this question takes one of its options")
		}
		if len(choices) == 0 && strings.TrimSpace(text) == "" {
			return protocol.Errf(protocol.CodeBadRequest, "choose an option or type an answer")
		}
	}
	delete(c.waiters, itemID)
	ch <- decision{choices: choices, text: strings.TrimSpace(text), dismissed: dismiss, by: ac.label()}
	return nil
}

// Approve decides an open approval.
func (a *Agent) Approve(ac Actor, sessionID, itemID, dec string) error {
	switch dec {
	case "once", "conversation", "deny":
	default:
		return protocol.Errf(protocol.CodeBadRequest, "decision must be once, conversation or deny")
	}
	c := a.conv(sessionID)
	c.mu.Lock()
	defer c.mu.Unlock()
	it := c.byID[itemID]
	ch := c.waiters[itemID]
	if it == nil || it.Approval == nil || it.Approval.Status != "open" || ch == nil {
		return protocol.Errf(protocol.CodeNotFound, "this approval is no longer open")
	}
	ap := it.Approval
	if dec == "conversation" && !ap.AllowConversation {
		return protocol.Errf(protocol.CodeForbidden, "this command can only be allowed once")
	}
	if !ac.Desktop && dec != "deny" {
		if ac.Grant != "approve" {
			return protocol.Errf(protocol.CodeForbidden, "this device may not approve commands")
		}
		if ap.DesktopOnly || dec == "conversation" {
			return protocol.Errf(protocol.CodeForbidden, "approve this on the Mac")
		}
	}
	delete(c.waiters, itemID)
	ch <- decision{approve: dec, by: ac.label()}
	if a.store != nil {
		a.store.Audit("ai.approval", ac.DeviceID, map[string]any{"session": sessionID, "decision": dec, "risk": ap.Risk, "by": ac.label()})
	}
	return nil
}
