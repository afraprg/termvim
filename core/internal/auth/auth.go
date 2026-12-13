// Package auth implements device pairing, device grants, login sessions and
// CSRF tokens for the remote web interface. Secrets are random 256-bit values;
// only their SHA-256 hashes are stored. Nothing here is ever logged.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/store"
)

// Defaults.
const (
	DefaultPairingTTL    = 2 * time.Minute
	PendingTTL           = 5 * time.Minute
	MaxPending           = 3
	DefaultTempDuration  = 8 * time.Hour
	DefaultTrustDuration = 30 * 24 * time.Hour
	TempIdleTimeout      = 2 * time.Hour
	TrustedIdleTimeout   = 7 * 24 * time.Hour
	touchInterval        = time.Minute
)

// Pairing states.
const (
	StatePending  = "pending"
	StateApproved = "approved"
	StateDenied   = "denied"
	StateExpired  = "expired"
)

var (
	ErrInvalidToken = protocol.Errf(protocol.CodeUnauthorized, "invalid or expired pairing link")
	ErrRateLimited  = protocol.Errf(protocol.CodeRateLimited, "too many pairing attempts; try again later")
	ErrNoSession    = protocol.Errf(protocol.CodeUnauthorized, "not authenticated")
)

// Principal is an authenticated remote device.
type Principal struct {
	DeviceID   string
	DeviceName string
	Mode       string
	Sessions   map[string]bool // nil = all sessions
	CanCreate  bool
	Trusted    bool
	AI         string // AI grant: none | view | prompt | approve
	ExpiresAt  int64
	tokenHash  []byte
}

// AIAllows reports whether the device's AI grant includes want for a session
// it can see. "prompt" and "approve" also need interactive access.
func (p *Principal) AIAllows(sessionID, want string) bool {
	if !p.CanView(sessionID) || !protocol.AIAtLeast(p.AI, want) {
		return false
	}
	if want != "view" && !p.CanInteract(sessionID) {
		return false
	}
	return true
}

// CanView reports whether the device may see the session.
func (p *Principal) CanView(sessionID string) bool {
	return p.Sessions == nil || p.Sessions[sessionID]
}

// CanInteract reports whether the device may send input to the session.
func (p *Principal) CanInteract(sessionID string) bool {
	return p.Mode == "interactive" && p.CanView(sessionID)
}

// Interactive reports whether the device has interactive access at all.
func (p *Principal) Interactive() bool { return p.Mode == "interactive" }

// TokenHash identifies the login session (used to close it on logout).
func (p *Principal) TokenHash() []byte { return p.tokenHash }

type pending struct {
	req        protocol.PairingRequest
	secretHash [32]byte
	state      string
	grant      protocol.Grant
	expires    time.Time
}

// Hooks notify the desktop.
type Hooks struct {
	PairingRequested func(protocol.PairingRequest)
	PairingResolved  func(id, state string)
	DevicesChanged   func()
	DeviceRevoked    func(deviceID string)
}

// Manager holds pairing state (in memory) and devices (in SQLite).
type Manager struct {
	st    *store.Store
	now   func() time.Time
	hooks Hooks
	key   [32]byte // CSRF HMAC key, per process

	mu        sync.Mutex
	tokens    map[[32]byte]time.Time // pairing token hash → expiry
	pending   map[string]*pending    // by request id
	bySecret  map[[32]byte]*pending
	limiter   *limiter
	lastTouch map[string]time.Time
}

// New creates a Manager.
func New(st *store.Store, hooks Hooks) *Manager {
	m := &Manager{
		st: st, now: time.Now, hooks: hooks,
		tokens:    map[[32]byte]time.Time{},
		pending:   map[string]*pending{},
		bySecret:  map[[32]byte]*pending{},
		limiter:   newLimiter(),
		lastTouch: map[string]time.Time{},
	}
	if _, err := rand.Read(m.key[:]); err != nil {
		panic(err)
	}
	if m.hooks.PairingRequested == nil {
		m.hooks.PairingRequested = func(protocol.PairingRequest) {}
	}
	if m.hooks.PairingResolved == nil {
		m.hooks.PairingResolved = func(string, string) {}
	}
	if m.hooks.DevicesChanged == nil {
		m.hooks.DevicesChanged = func() {}
	}
	if m.hooks.DeviceRevoked == nil {
		m.hooks.DeviceRevoked = func(string) {}
	}
	return m
}

// SetClock replaces the clock (tests).
func (m *Manager) SetClock(now func() time.Time) { m.now = now }

func randomToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func hashToken(t string) [32]byte { return sha256.Sum256([]byte(t)) }

func verificationCode() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	n := binary.BigEndian.Uint64(b[:]) % 1_000_000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

// CreatePairingToken issues a new single-use pairing token and invalidates
// any previous one. The token is only ever placed in a URL fragment.
func (m *Manager) CreatePairingToken(ttl time.Duration) (string, time.Time) {
	if ttl <= 0 || ttl > 15*time.Minute {
		ttl = DefaultPairingTTL
	}
	tok := randomToken()
	exp := m.now().Add(ttl)
	m.mu.Lock()
	m.tokens = map[[32]byte]time.Time{hashToken(tok): exp}
	m.mu.Unlock()
	m.st.Audit("pairing.token_created", "", map[string]any{"ttlSec": int(ttl.Seconds())})
	return tok, exp
}

// CancelPairing invalidates all pairing tokens and pending requests.
func (m *Manager) CancelPairing() {
	m.mu.Lock()
	m.tokens = map[[32]byte]time.Time{}
	var ids []string
	for id, p := range m.pending {
		if p.state == StatePending {
			p.state = StateDenied
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.hooks.PairingResolved(id, StateDenied)
	}
}

// StartPairing consumes a pairing token and creates a pending request that
// must be approved on the desktop. It returns the pending secret (to be set
// as an HttpOnly cookie) and the request.
func (m *Manager) StartPairing(token, deviceName, userAgent, remoteAddr, via string) (string, protocol.PairingRequest, error) {
	now := m.now()
	if !m.limiter.allow("global", 10, time.Minute, now) || !m.limiter.allow("ip:"+remoteAddr, 5, time.Minute, now) {
		m.st.Audit("pairing.rate_limited", "", map[string]any{"via": via})
		return "", protocol.PairingRequest{}, ErrRateLimited
	}
	h := hashToken(token)
	m.mu.Lock()
	m.gcLocked(now)
	var match bool
	var exp time.Time
	for k, e := range m.tokens {
		if subtle.ConstantTimeCompare(k[:], h[:]) == 1 {
			match, exp = true, e
		}
	}
	if !match || !now.Before(exp) {
		m.mu.Unlock()
		m.st.Audit("pairing.token_rejected", "", map[string]any{"via": via})
		return "", protocol.PairingRequest{}, ErrInvalidToken
	}
	delete(m.tokens, h) // single use, whatever happens next
	open := 0
	for _, p := range m.pending {
		if p.state == StatePending {
			open++
		}
	}
	if open >= MaxPending {
		m.mu.Unlock()
		return "", protocol.PairingRequest{}, ErrRateLimited
	}
	secret := randomToken()
	p := &pending{
		req: protocol.PairingRequest{
			ID: store.NewID(), Code: verificationCode(),
			DeviceName: sanitize(deviceName, 64, "Browser"), UserAgent: sanitize(userAgent, 256, ""),
			RemoteAddr: sanitize(remoteAddr, 64, ""), Via: via,
			CreatedAt: now.Unix(), ExpiresAt: now.Add(PendingTTL).Unix(),
		},
		secretHash: hashToken(secret),
		state:      StatePending,
		expires:    now.Add(PendingTTL),
	}
	m.pending[p.req.ID] = p
	m.bySecret[p.secretHash] = p
	m.mu.Unlock()
	m.st.Audit("pairing.requested", "", map[string]any{"request": p.req.ID, "via": via, "device": p.req.DeviceName})
	m.hooks.PairingRequested(p.req)
	return secret, p.req, nil
}

func sanitize(s string, max int, def string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
	if len(s) > max {
		s = s[:max]
	}
	if s == "" {
		return def
	}
	return s
}

func (m *Manager) gcLocked(now time.Time) {
	for k, e := range m.tokens {
		if !now.Before(e) {
			delete(m.tokens, k)
		}
	}
	for id, p := range m.pending {
		if !now.Before(p.expires) {
			if p.state == StatePending {
				p.state = StateExpired
				go m.hooks.PairingResolved(id, StateExpired)
			}
			// Keep resolved entries briefly so the browser can read the outcome.
			if now.After(p.expires.Add(time.Minute)) {
				delete(m.pending, id)
				delete(m.bySecret, p.secretHash)
			}
		}
	}
}

// Pending returns open pairing requests.
func (m *Manager) Pending() []protocol.PairingRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.gcLocked(m.now())
	out := []protocol.PairingRequest{}
	for _, p := range m.pending {
		if p.state == StatePending {
			out = append(out, p.req)
		}
	}
	return out
}

// Approve approves a pending request with the given grant. The device and
// its login session are created when the browser collects the result.
func (m *Manager) Approve(id string, g protocol.Grant) error {
	if g.Mode != "read" && g.Mode != "interactive" {
		return protocol.Errf(protocol.CodeBadRequest, "mode must be read or interactive")
	}
	ai, ok := protocol.NormalizeAI(g.AI, g.Mode)
	if !ok {
		return protocol.Errf(protocol.CodeBadRequest, "ai must be none, view, prompt or approve")
	}
	g.AI = ai
	m.mu.Lock()
	m.gcLocked(m.now())
	p, ok := m.pending[id]
	if !ok || p.state != StatePending {
		m.mu.Unlock()
		return protocol.Errf(protocol.CodeNotFound, "pairing request not found or expired")
	}
	p.state = StateApproved
	p.grant = g
	m.mu.Unlock()
	m.st.Audit("pairing.approved", "", map[string]any{"request": id, "mode": g.Mode, "trusted": g.Trusted})
	m.hooks.PairingResolved(id, StateApproved)
	return nil
}

// Deny rejects a pending request.
func (m *Manager) Deny(id string) error {
	m.mu.Lock()
	p, ok := m.pending[id]
	if !ok || p.state != StatePending {
		m.mu.Unlock()
		return protocol.Errf(protocol.CodeNotFound, "pairing request not found or expired")
	}
	p.state = StateDenied
	m.mu.Unlock()
	m.st.Audit("pairing.denied", "", map[string]any{"request": id})
	m.hooks.PairingResolved(id, StateDenied)
	return nil
}

// PairingResult is returned to the browser polling its request.
type PairingResult struct {
	State     string
	Code      string
	AuthToken string // set exactly once, when the approval is collected
	ExpiresAt int64
}

// PairingStatus reports the state of the request identified by the pending
// secret. On approval it creates the device and returns a login token once.
func (m *Manager) PairingStatus(secret string) (PairingResult, error) {
	h := hashToken(secret)
	now := m.now()
	m.mu.Lock()
	m.gcLocked(now)
	p, ok := m.bySecret[h]
	if !ok {
		m.mu.Unlock()
		return PairingResult{}, protocol.Errf(protocol.CodeNotFound, "no pairing request")
	}
	res := PairingResult{State: p.state, Code: p.req.Code}
	if p.state != StateApproved {
		if p.state != StatePending {
			delete(m.pending, p.req.ID)
			delete(m.bySecret, h)
		}
		m.mu.Unlock()
		return res, nil
	}
	// Collect: single use.
	delete(m.pending, p.req.ID)
	delete(m.bySecret, h)
	req, g := p.req, p.grant
	m.mu.Unlock()

	dur := time.Duration(g.DurationSec) * time.Second
	if dur <= 0 {
		dur = DefaultTempDuration
		if g.Trusted {
			dur = DefaultTrustDuration
		}
	}
	dev := store.Device{DeviceInfo: protocol.DeviceInfo{
		ID: store.NewID(), Name: req.DeviceName, UserAgent: req.UserAgent, Mode: g.Mode,
		Sessions: normalizeSessions(g.Sessions), CanCreate: g.CanCreate, Trusted: g.Trusted, AI: g.AI,
		CreatedAt: now.Unix(), LastSeenAt: now.Unix(), ExpiresAt: now.Add(dur).Unix(),
	}}
	if err := m.st.PutDevice(dev); err != nil {
		return PairingResult{}, err
	}
	tok, err := m.issueSession(dev, now)
	if err != nil {
		return PairingResult{}, err
	}
	m.st.Audit("device.paired", dev.ID, map[string]any{"mode": dev.Mode, "trusted": dev.Trusted, "ai": dev.AI, "via": req.Via})
	m.hooks.DevicesChanged()
	res.AuthToken = tok
	res.ExpiresAt = dev.ExpiresAt
	return res, nil
}

func normalizeSessions(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return append([]string(nil), s...)
}

func (m *Manager) issueSession(dev store.Device, now time.Time) (string, error) {
	tok := randomToken()
	h := hashToken(tok)
	err := m.st.PutAuthSession(store.AuthSession{
		TokenHash: h[:], DeviceID: dev.ID, CreatedAt: now.Unix(), LastUsedAt: now.Unix(), ExpiresAt: dev.ExpiresAt,
	})
	return tok, err
}

// Authenticate validates a login token from a cookie.
func (m *Manager) Authenticate(token string) (*Principal, error) {
	if token == "" || len(token) > 128 {
		return nil, ErrNoSession
	}
	h := hashToken(token)
	now := m.now()
	a, err := m.st.AuthSession(h[:])
	if err != nil {
		return nil, ErrNoSession
	}
	dev, err := m.st.Device(a.DeviceID)
	if err != nil || dev.RevokedAt != 0 {
		return nil, ErrNoSession
	}
	idle := TempIdleTimeout
	if dev.Trusted {
		idle = TrustedIdleTimeout
	}
	if now.Unix() >= a.ExpiresAt || (dev.ExpiresAt != 0 && now.Unix() >= dev.ExpiresAt) ||
		now.Sub(time.Unix(a.LastUsedAt, 0)) > idle {
		_ = m.st.DeleteAuthSession(h[:])
		return nil, ErrNoSession
	}
	m.mu.Lock()
	key := string(h[:])
	touch := now.Sub(m.lastTouch[key]) > touchInterval
	if touch {
		m.lastTouch[key] = now
	}
	m.mu.Unlock()
	if touch {
		_ = m.st.TouchAuthSession(h[:], now.Unix())
		_ = m.st.TouchDevice(dev.ID, now.Unix())
	}
	p := &Principal{
		DeviceID: dev.ID, DeviceName: dev.Name, Mode: dev.Mode, CanCreate: dev.CanCreate,
		Trusted: dev.Trusted, ExpiresAt: dev.ExpiresAt, tokenHash: h[:],
	}
	p.AI, _ = protocol.NormalizeAI(dev.AI, dev.Mode)
	if dev.Sessions != nil {
		p.Sessions = map[string]bool{}
		for _, s := range dev.Sessions {
			p.Sessions[s] = true
		}
	}
	return p, nil
}

// StillValid re-checks a principal's login session (periodic revalidation).
func (m *Manager) StillValid(p *Principal) bool {
	a, err := m.st.AuthSession(p.tokenHash)
	if err != nil || m.now().Unix() >= a.ExpiresAt {
		return false
	}
	dev, err := m.st.Device(p.DeviceID)
	return err == nil && dev.RevokedAt == 0
}

// CSRFToken derives the CSRF token bound to a login session.
func (m *Manager) CSRFToken(p *Principal) string {
	mac := hmac.New(sha256.New, m.key[:])
	mac.Write(p.tokenHash)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// CheckCSRF verifies a CSRF header value.
func (m *Manager) CheckCSRF(p *Principal, v string) bool {
	want := m.CSRFToken(p)
	return subtle.ConstantTimeCompare([]byte(want), []byte(v)) == 1
}

// Logout ends a login session.
func (m *Manager) Logout(p *Principal) {
	_ = m.st.DeleteAuthSession(p.tokenHash)
	m.st.Audit("device.logout", p.DeviceID, nil)
}

// Devices lists active devices.
func (m *Manager) Devices() ([]protocol.DeviceInfo, error) {
	ds, err := m.st.Devices()
	if err != nil {
		return nil, err
	}
	now := m.now().Unix()
	out := []protocol.DeviceInfo{}
	for _, d := range ds {
		if d.ExpiresAt != 0 && d.ExpiresAt <= now {
			continue
		}
		out = append(out, d.DeviceInfo)
	}
	return out, nil
}

// UpdateGrant changes a device's permissions.
func (m *Manager) UpdateGrant(id string, g protocol.Grant) error {
	if g.Mode != "read" && g.Mode != "interactive" {
		return protocol.Errf(protocol.CodeBadRequest, "mode must be read or interactive")
	}
	d, err := m.st.Device(id)
	if err != nil || d.RevokedAt != 0 {
		return protocol.Errf(protocol.CodeNotFound, "device not found")
	}
	ai, ok := protocol.NormalizeAI(g.AI, g.Mode)
	if !ok {
		return protocol.Errf(protocol.CodeBadRequest, "ai must be none, view, prompt or approve")
	}
	d.Mode, d.Sessions, d.CanCreate, d.Trusted, d.AI = g.Mode, normalizeSessions(g.Sessions), g.CanCreate, g.Trusted, ai
	if g.DurationSec > 0 {
		d.ExpiresAt = m.now().Add(time.Duration(g.DurationSec) * time.Second).Unix()
	}
	if err := m.st.PutDevice(d); err != nil {
		return err
	}
	m.st.Audit("device.updated", id, map[string]any{"mode": g.Mode, "trusted": g.Trusted, "ai": ai})
	m.hooks.DevicesChanged()
	// Existing connections carry the old grant: drop them so they reconnect.
	m.hooks.DeviceRevoked(id)
	return nil
}

// AddSession extends a scoped device's grant with a session it created.
func (m *Manager) AddSession(deviceID, sessionID string) {
	d, err := m.st.Device(deviceID)
	if err != nil || d.Sessions == nil {
		return
	}
	d.Sessions = append(d.Sessions, sessionID)
	_ = m.st.PutDevice(d)
}

// Revoke revokes a device and ends its sessions and connections.
func (m *Manager) Revoke(id string) error {
	if _, err := m.st.Device(id); err != nil {
		return protocol.Errf(protocol.CodeNotFound, "device not found")
	}
	if err := m.st.RevokeDevice(id); err != nil {
		return err
	}
	m.st.Audit("device.revoked", id, nil)
	m.hooks.DeviceRevoked(id)
	m.hooks.DevicesChanged()
	return nil
}

// InvalidateTemporary ends login sessions of non-trusted devices (remote
// access disabled).
func (m *Manager) InvalidateTemporary() error {
	return m.st.DeleteAuthSessionsExceptTrusted()
}

// ---- rate limiting ----

type limiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func newLimiter() *limiter { return &limiter{hits: map[string][]time.Time{}} }

func (l *limiter) allow(key string, n int, per time.Duration, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	h := l.hits[key]
	cut := 0
	for cut < len(h) && now.Sub(h[cut]) >= per {
		cut++
	}
	h = h[cut:]
	if len(l.hits) > 10000 { // bound memory under attack
		l.hits = map[string][]time.Time{}
	}
	if len(h) >= n {
		l.hits[key] = h
		return false
	}
	l.hits[key] = append(h, now)
	return true
}

// IsAuthError reports whether err means "not authenticated".
func IsAuthError(err error) bool {
	var pe *protocol.Error
	return errors.As(err, &pe) && pe.Code == protocol.CodeUnauthorized
}
