package auth

import (
	"path/filepath"
	"sync"
	"testing"
	"time"

	"termvim/core/internal/protocol"
	"termvim/core/internal/store"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newMgr(t *testing.T) (*Manager, *clock, *[]string) {
	st, err := store.Open(filepath.Join(t.TempDir(), "a.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	var mu sync.Mutex
	var revoked []string
	m := New(st, Hooks{DeviceRevoked: func(id string) { mu.Lock(); revoked = append(revoked, id); mu.Unlock() }})
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	m.SetClock(c.now)
	return m, c, &revoked
}

func pair(t *testing.T, m *Manager, g protocol.Grant) (*Principal, string) {
	t.Helper()
	tok, _ := m.CreatePairingToken(time.Minute)
	secret, req, err := m.StartPairing(tok, "Phone", "UA", "1.2.3.4", "local")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Approve(req.ID, g); err != nil {
		t.Fatal(err)
	}
	res, err := m.PairingStatus(secret)
	if err != nil || res.State != StateApproved || res.AuthToken == "" {
		t.Fatalf("collect: %+v %v", res, err)
	}
	p, err := m.Authenticate(res.AuthToken)
	if err != nil {
		t.Fatal(err)
	}
	return p, res.AuthToken
}

func TestPairingTokenSingleUse(t *testing.T) {
	m, _, _ := newMgr(t)
	tok, _ := m.CreatePairingToken(time.Minute)
	if _, _, err := m.StartPairing(tok, "a", "", "1.1.1.1", "local"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.StartPairing(tok, "b", "", "1.1.1.2", "local"); err != ErrInvalidToken {
		t.Fatalf("replayed token accepted: %v", err)
	}
}

func TestPairingTokenExpires(t *testing.T) {
	m, c, _ := newMgr(t)
	tok, _ := m.CreatePairingToken(30 * time.Second)
	c.add(31 * time.Second)
	if _, _, err := m.StartPairing(tok, "a", "", "1.1.1.1", "local"); err != ErrInvalidToken {
		t.Fatalf("expired token accepted: %v", err)
	}
}

func TestNewTokenInvalidatesOld(t *testing.T) {
	m, _, _ := newMgr(t)
	old, _ := m.CreatePairingToken(time.Minute)
	m.CreatePairingToken(time.Minute)
	if _, _, err := m.StartPairing(old, "a", "", "1.1.1.1", "local"); err != ErrInvalidToken {
		t.Fatal("superseded token accepted")
	}
}

func TestNoAccessBeforeApproval(t *testing.T) {
	m, _, _ := newMgr(t)
	tok, _ := m.CreatePairingToken(time.Minute)
	secret, req, err := m.StartPairing(tok, "Phone", "", "1.1.1.1", "local")
	if err != nil {
		t.Fatal(err)
	}
	res, err := m.PairingStatus(secret)
	if err != nil || res.State != StatePending || res.AuthToken != "" {
		t.Fatalf("pending leaked a token: %+v %v", res, err)
	}
	if res.Code != req.Code || len(res.Code) != 7 {
		t.Fatalf("verification code mismatch %q %q", res.Code, req.Code)
	}
	// Neither the pairing token nor the pending secret authenticates.
	if _, err := m.Authenticate(tok); err == nil {
		t.Fatal("pairing token authenticated")
	}
	if _, err := m.Authenticate(secret); err == nil {
		t.Fatal("pending secret authenticated")
	}
}

func TestDenyAndCollectOnce(t *testing.T) {
	m, _, _ := newMgr(t)
	tok, _ := m.CreatePairingToken(time.Minute)
	secret, req, _ := m.StartPairing(tok, "Phone", "", "1.1.1.1", "local")
	if err := m.Deny(req.ID); err != nil {
		t.Fatal(err)
	}
	res, _ := m.PairingStatus(secret)
	if res.State != StateDenied || res.AuthToken != "" {
		t.Fatalf("denied request: %+v", res)
	}
	if err := m.Approve(req.ID, protocol.Grant{Mode: "interactive"}); err == nil {
		t.Fatal("approved after deny")
	}

	_, tokA := pair(t, m, protocol.Grant{Mode: "read"})
	_ = tokA
	tok2, _ := m.CreatePairingToken(time.Minute)
	secret2, req2, _ := m.StartPairing(tok2, "x", "", "1.1.1.3", "local")
	m.Approve(req2.ID, protocol.Grant{Mode: "read"})
	if r, _ := m.PairingStatus(secret2); r.AuthToken == "" {
		t.Fatal("no token on first collect")
	}
	if _, err := m.PairingStatus(secret2); err == nil {
		t.Fatal("approval collected twice")
	}
}

func TestPendingExpires(t *testing.T) {
	m, c, _ := newMgr(t)
	tok, _ := m.CreatePairingToken(time.Minute)
	secret, req, _ := m.StartPairing(tok, "Phone", "", "1.1.1.1", "local")
	c.add(PendingTTL + time.Second)
	if err := m.Approve(req.ID, protocol.Grant{Mode: "interactive"}); err == nil {
		t.Fatal("approved expired request")
	}
	if res, _ := m.PairingStatus(secret); res.State != StateExpired {
		t.Fatalf("state %s", res.State)
	}
}

func TestRateLimit(t *testing.T) {
	m, _, _ := newMgr(t)
	for i := 0; i < 5; i++ {
		m.StartPairing("bogus", "", "", "9.9.9.9", "local")
	}
	tok, _ := m.CreatePairingToken(time.Minute)
	if _, _, err := m.StartPairing(tok, "", "", "9.9.9.9", "local"); err != ErrRateLimited {
		t.Fatalf("expected rate limit, got %v", err)
	}
}

func TestPermissions(t *testing.T) {
	m, _, _ := newMgr(t)
	ro, _ := pair(t, m, protocol.Grant{Mode: "read"})
	if ro.Interactive() || ro.CanInteract("x") || !ro.CanView("x") {
		t.Fatal("read-only grant wrong")
	}
	scoped, _ := pair(t, m, protocol.Grant{Mode: "interactive", Sessions: []string{"s1"}})
	if !scoped.CanInteract("s1") || scoped.CanView("s2") || scoped.CanInteract("s2") {
		t.Fatal("session scope not enforced")
	}
}

func TestRevokeAndExpiry(t *testing.T) {
	m, c, revoked := newMgr(t)
	p, tok := pair(t, m, protocol.Grant{Mode: "interactive"})
	if err := m.Revoke(p.DeviceID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authenticate(tok); err == nil {
		t.Fatal("revoked device authenticated")
	}
	if len(*revoked) != 1 || m.StillValid(p) {
		t.Fatal("revocation hook / revalidation failed")
	}

	_, tok2 := pair(t, m, protocol.Grant{Mode: "interactive"})
	c.add(TempIdleTimeout + time.Minute)
	if _, err := m.Authenticate(tok2); err == nil {
		t.Fatal("idle session still valid")
	}

	_, tok3 := pair(t, m, protocol.Grant{Mode: "interactive", DurationSec: 3600})
	for i := 0; i < 2; i++ { // stay active, but past the absolute lifetime
		c.add(25 * time.Minute)
		if _, err := m.Authenticate(tok3); err != nil {
			t.Fatalf("active session expired early: %v", err)
		}
	}
	c.add(20 * time.Minute)
	if _, err := m.Authenticate(tok3); err == nil {
		t.Fatal("absolute expiry not enforced")
	}
}

func TestCSRF(t *testing.T) {
	m, _, _ := newMgr(t)
	p, _ := pair(t, m, protocol.Grant{Mode: "read"})
	q, _ := pair(t, m, protocol.Grant{Mode: "read"})
	if !m.CheckCSRF(p, m.CSRFToken(p)) || m.CheckCSRF(p, m.CSRFToken(q)) || m.CheckCSRF(p, "") {
		t.Fatal("csrf check wrong")
	}
}

func TestInvalidateTemporaryKeepsTrusted(t *testing.T) {
	m, _, _ := newMgr(t)
	_, temp := pair(t, m, protocol.Grant{Mode: "read"})
	_, trusted := pair(t, m, protocol.Grant{Mode: "read", Trusted: true})
	if err := m.InvalidateTemporary(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authenticate(temp); err == nil {
		t.Fatal("temporary session survived")
	}
	if _, err := m.Authenticate(trusted); err != nil {
		t.Fatal("trusted session was dropped")
	}
	// The temporary device is revoked (it must pair again), the trusted one stays.
	ds, err := m.Devices()
	if err != nil {
		t.Fatal(err)
	}
	if len(ds) != 1 || !ds[0].Trusted {
		t.Fatalf("devices after invalidation: %+v", ds)
	}
}
