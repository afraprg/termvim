package agent

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"termvim/core/internal/agent/llm"
	"termvim/core/internal/protocol"
)

// ChatGPT sign-in follows OpenAI's "Sign in with ChatGPT" token sharing for
// open-source, locally run apps: a public OAuth client with PKCE, a loopback
// redirect on 127.0.0.1, dynamic client registration on first sign-in, ID
// token validation against the published JWKS, rotating refresh tokens and
// revocation on sign-out. Tokens never leave the Mac: the core keeps them in
// memory and hands them to the app (desktop IPC only) to store in Keychain.

// ChatGPTConfig holds the endpoints (overridable for tests).
type ChatGPTConfig struct {
	Issuer    string // https://auth.openai.com
	APIBase   string // https://api.openai.com/v1
	AppName   string // agent_name_hint
	HTTP      *http.Client
	OpenURL   func(string) // optional; the app opens the browser otherwise
	Listen    func() (net.Listener, error)
	SignInTTL time.Duration
}

const chatgptScope = "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"
const chatgptResource = "https://api.openai.com/v1"
const planScope = "chatgpt.tokens.use.direct"

// ChatGPTCredential is the stored record (Keychain, via the app).
type ChatGPTCredential struct {
	ClientID     string   `json:"client_id"`
	HostID       string   `json:"ext_agent_host_id"`
	Subject      string   `json:"subject"`
	Email        string   `json:"email,omitempty"`
	IDToken      string   `json:"id_token"`
	AccessToken  string   `json:"access_token"`
	RefreshToken string   `json:"refresh_token"`
	ExpiresAt    int64    `json:"expires_at"` // unix seconds
	EarliestAt   int64    `json:"earliest_refresh_at,omitempty"`
	Scopes       []string `json:"scopes"`
}

// ChatGPTAuth manages one ChatGPT plan connection.
type ChatGPTAuth struct {
	a   *Agent
	cfg ChatGPTConfig

	mu      sync.Mutex
	cred    *ChatGPTCredential
	hostID  string
	pending *signIn
	refresh sync.Mutex // serializes refreshes (rotating tokens)
}

type signIn struct {
	state, nonce, verifier, clientID, redirect string
	ln                                         net.Listener
	srv                                        *http.Server
	done                                       chan error
}

// EnableChatGPT sets up the ChatGPT provider. hostID is the persisted
// ext_agent_host_id ("" to create one; the caller persists HostID()).
func (a *Agent) EnableChatGPT(cfg ChatGPTConfig, hostID string) *ChatGPTAuth {
	if cfg.Issuer == "" {
		cfg.Issuer = "https://auth.openai.com"
	}
	if cfg.APIBase == "" {
		cfg.APIBase = chatgptResource
	}
	if cfg.AppName == "" {
		cfg.AppName = "Termvim"
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.Listen == nil {
		cfg.Listen = func() (net.Listener, error) { return net.Listen("tcp", "127.0.0.1:0") }
	}
	if cfg.SignInTTL == 0 {
		cfg.SignInTTL = 10 * time.Minute
	}
	if hostID == "" {
		var b [16]byte
		_, _ = rand.Read(b[:])
		b[6] = b[6]&0x0f | 0x40
		b[8] = b[8]&0x3f | 0x80
		h := hex.EncodeToString(b[:])
		hostID = fmt.Sprintf("urn:uuid:%s-%s-%s-%s-%s", h[0:8], h[8:12], h[12:16], h[16:20], h[20:32])
	}
	ca := &ChatGPTAuth{a: a, cfg: cfg, hostID: hostID}
	a.mu.Lock()
	a.chatgpt = ca
	a.mu.Unlock()
	return ca
}

// ChatGPT returns the sign-in manager, if enabled.
func (a *Agent) ChatGPT() *ChatGPTAuth {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.chatgpt
}

// HostID is the persisted, non-identifying host id.
func (ca *ChatGPTAuth) HostID() string { return ca.hostID }

// Account returns the signed-in email and a plan label.
func (ca *ChatGPTAuth) Account() (string, string) {
	ca.mu.Lock()
	defer ca.mu.Unlock()
	if ca.cred == nil {
		return "", ""
	}
	return ca.cred.Email, "Using ChatGPT plan"
}

// Restore loads a stored credential (from Keychain via the app).
func (ca *ChatGPTAuth) Restore(raw string) error {
	var c ChatGPTCredential
	if err := json.Unmarshal([]byte(raw), &c); err != nil || c.ClientID == "" || c.RefreshToken == "" {
		return protocol.Errf(protocol.CodeBadRequest, "the stored ChatGPT sign-in is unreadable; sign in again")
	}
	if !hasScope(c.Scopes, planScope) {
		return protocol.Errf(protocol.CodeForbidden, "this ChatGPT sign-in does not allow plan usage")
	}
	if c.HostID != "" {
		ca.hostID = c.HostID
	}
	ca.mu.Lock()
	ca.cred = &c
	ca.mu.Unlock()
	ca.register()
	return nil
}

func hasScope(scopes []string, s string) bool {
	for _, x := range scopes {
		if x == s {
			return true
		}
	}
	return false
}

func (ca *ChatGPTAuth) register() {
	ca.a.SetProvider("chatgpt", llm.NewOpenAI(llm.OpenAIConfig{
		ID: "chatgpt", BaseURL: ca.cfg.APIBase, Plan: true, Token: ca.token,
		HTTP: &http.Client{},
	}))
}

// publish hands the current credential to the desktop app for Keychain
// storage. The event is desktop-only (prefix "ai.credentials.").
func (ca *ChatGPTAuth) publish() {
	ca.mu.Lock()
	var raw string
	if ca.cred != nil {
		b, _ := json.Marshal(ca.cred)
		raw = string(b)
	}
	ca.mu.Unlock()
	if ca.a.emit != nil {
		ca.a.emit(protocol.NewEvent("ai.credentials.updated", map[string]any{"provider": "chatgpt", "secret": raw, "hostId": ca.hostID}), "")
	}
}

// token returns a valid access token, refreshing near expiry.
func (ca *ChatGPTAuth) token(ctx context.Context) (string, error) {
	ca.mu.Lock()
	c := ca.cred
	ca.mu.Unlock()
	if c == nil {
		return "", &llm.Error{Kind: llm.ErrAuth, Message: "not signed in with ChatGPT"}
	}
	if time.Now().Unix() < c.ExpiresAt-120 {
		return c.AccessToken, nil
	}
	ca.refresh.Lock()
	defer ca.refresh.Unlock()
	ca.mu.Lock()
	c = ca.cred
	ca.mu.Unlock()
	if c == nil {
		return "", &llm.Error{Kind: llm.ErrAuth, Message: "not signed in with ChatGPT"}
	}
	if time.Now().Unix() < c.ExpiresAt-120 {
		return c.AccessToken, nil // refreshed by another caller
	}
	form := url.Values{
		"grant_type": {"refresh_token"}, "client_id": {c.ClientID},
		"refresh_token": {c.RefreshToken}, "resource": {chatgptResource},
	}
	tr, err := ca.tokenRequest(ctx, form)
	if err != nil {
		var te *tokenError
		if errors.As(err, &te) && te.unusable() {
			ca.mu.Lock()
			ca.cred = nil
			ca.mu.Unlock()
			ca.a.SetProvider("chatgpt", nil)
			ca.a.setProviderError("chatgpt", errors.New("the ChatGPT sign-in expired or was revoked; sign in again"))
			ca.publish()
			ca.a.broadcastStatus()
			return "", &llm.Error{Kind: llm.ErrAuth, Message: "the ChatGPT sign-in expired or was revoked; sign in again"}
		}
		return "", &llm.Error{Kind: llm.ErrNetwork, Message: "could not refresh the ChatGPT sign-in", Retryable: true}
	}
	next := *c
	next.AccessToken = tr.AccessToken
	if tr.RefreshToken != "" {
		next.RefreshToken = tr.RefreshToken
	}
	if tr.IDToken != "" {
		next.IDToken = tr.IDToken
	}
	next.ExpiresAt = time.Now().Unix() + tr.ExpiresIn
	next.EarliestAt = tr.EarliestRefreshAt
	if tr.Scope != "" {
		next.Scopes = strings.Fields(tr.Scope)
	}
	ca.mu.Lock()
	ca.cred = &next
	ca.mu.Unlock()
	ca.publish()
	return next.AccessToken, nil
}

type tokenResponse struct {
	AccessToken       string `json:"access_token"`
	RefreshToken      string `json:"refresh_token"`
	IDToken           string `json:"id_token"`
	ExpiresIn         int64  `json:"expires_in"`
	Scope             string `json:"scope"`
	EarliestRefreshAt int64  `json:"earliest_refresh_at"`
}

type tokenError struct {
	Status int
	Code   string
}

func (e *tokenError) Error() string { return fmt.Sprintf("token endpoint: %d %s", e.Status, e.Code) }

func (e *tokenError) unusable() bool {
	switch e.Code {
	case "invalid_grant", "invalid_refresh_token", "token_expired", "refresh_token_expired", "refresh_token_invalidated", "refresh_token_reused":
		return true
	}
	return e.Status == 400 || e.Status == 401
}

func (ca *ChatGPTAuth) tokenRequest(ctx context.Context, form url.Values) (*tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ca.cfg.Issuer+"/api/accounts/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := ca.cfg.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error any `json:"error"`
			Code  string
		}
		_ = json.Unmarshal(body, &e)
		code := ""
		switch v := e.Error.(type) {
		case string:
			code = v
		case map[string]any:
			code, _ = v["code"].(string)
		}
		return nil, &tokenError{Status: resp.StatusCode, Code: code}
	}
	var tr tokenResponse
	if err := json.Unmarshal(body, &tr); err != nil || tr.AccessToken == "" {
		return nil, errors.New("the token response is malformed")
	}
	return &tr, nil
}

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func randomString() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return b64(b[:])
}

// SignInResult is returned when sign-in starts.
type SignInResult struct {
	URL string `json:"url"`
}

// StartSignIn begins the browser flow and returns the authorize URL. The
// result arrives as an ai.status event (and ai.credentials.updated).
func (ca *ChatGPTAuth) StartSignIn() (SignInResult, error) {
	ca.mu.Lock()
	if ca.pending != nil {
		ca.pending.srv.Close()
		ca.pending = nil
	}
	ca.mu.Unlock()
	ln, err := ca.cfg.Listen()
	if err != nil {
		return SignInResult{}, protocol.Errf(protocol.CodeUnavailable, "could not open the local sign-in callback")
	}
	port := ln.Addr().(*net.TCPAddr).Port
	si := &signIn{
		state: randomString(), nonce: randomString(), verifier: randomString(),
		redirect: fmt.Sprintf("http://127.0.0.1:%d/auth/callback", port),
		ln:       ln, done: make(chan error, 1),
	}
	sum := sha256.Sum256([]byte(si.verifier))
	q := url.Values{
		"response_type": {"code"}, "redirect_uri": {si.redirect}, "scope": {chatgptScope},
		"resource": {chatgptResource}, "state": {si.state}, "nonce": {si.nonce},
		"code_challenge_method": {"S256"}, "code_challenge": {b64(sum[:])},
		"ext_agent_host_id": {ca.hostID},
	}
	ca.mu.Lock()
	prev := ca.cred
	ca.mu.Unlock()
	if prev != nil && prev.ClientID != "" {
		// Returning account: reuse its issued client and hint the account.
		si.clientID = prev.ClientID
		q.Set("client_id", prev.ClientID)
		if prev.IDToken != "" {
			q.Set("id_token_hint", prev.IDToken)
		}
		if prev.Email != "" {
			q.Set("login_hint", prev.Email)
		}
	} else {
		q.Set("client_id", "dynamic_agent_client")
		q.Set("agent_name_hint", ca.cfg.AppName)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/callback", func(w http.ResponseWriter, r *http.Request) { ca.callback(si, w, r) })
	si.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ca.mu.Lock()
	ca.pending = si
	ca.mu.Unlock()
	go func() { _ = si.srv.Serve(ln) }()
	go func() {
		select {
		case <-si.done:
		case <-time.After(ca.cfg.SignInTTL):
			ca.a.setProviderError("chatgpt", errors.New("the sign-in timed out"))
			ca.a.broadcastStatus()
		}
		time.Sleep(time.Second) // let the browser receive the page
		si.srv.Close()
		ca.mu.Lock()
		if ca.pending == si {
			ca.pending = nil
		}
		ca.mu.Unlock()
	}()
	u := ca.cfg.Issuer + "/api/accounts/authorize?" + q.Encode()
	if ca.cfg.OpenURL != nil {
		ca.cfg.OpenURL(u)
	}
	return SignInResult{URL: u}, nil
}

func page(w http.ResponseWriter, status int, title, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><meta charset="utf-8"><title>Termvim</title><body style="font:15px -apple-system,sans-serif;max-width:32em;margin:15vh auto;padding:0 1em;color:#222"><h2>%s</h2><p>%s</p><p>You can close this window and return to Termvim.</p>`, html.EscapeString(title), html.EscapeString(msg))
}

func (ca *ChatGPTAuth) callback(si *signIn, w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	fail := func(msg string) {
		page(w, http.StatusBadRequest, "Sign-in not completed", msg)
		ca.a.setProviderError("chatgpt", errors.New(msg))
		ca.a.broadcastStatus()
		select {
		case si.done <- errors.New(msg):
		default:
		}
	}
	if r.Method != http.MethodGet || q.Get("state") != si.state {
		page(w, http.StatusBadRequest, "Sign-in not completed", "This sign-in link is invalid or expired.")
		return
	}
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			fail("ChatGPT sign-in was declined.")
		} else {
			fail("ChatGPT sign-in failed (" + e + ").")
		}
		return
	}
	clientID := si.clientID
	got := q.Get("client_id")
	if clientID == "" {
		if got == "" || got == "dynamic_agent_client" {
			fail("Registration did not complete (no client was issued).")
			return
		}
		clientID = got
	} else if got != "" && got != clientID {
		fail("The sign-in returned a different client; the existing account was kept.")
		return
	}
	code := q.Get("code")
	if code == "" {
		fail("The sign-in returned no code.")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tr, err := ca.tokenRequest(ctx, url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"code_verifier": {si.verifier}, "redirect_uri": {si.redirect}, "resource": {chatgptResource},
	})
	if err != nil {
		fail("The code exchange failed; try signing in again.")
		return
	}
	claims, err := ca.verifyIDToken(ctx, tr.IDToken, clientID, si.nonce)
	if err != nil {
		fail("The ID token could not be verified.")
		return
	}
	sub, _ := claims["sub"].(string)
	email, _ := claims["email"].(string)
	ca.mu.Lock()
	prev := ca.cred
	ca.mu.Unlock()
	if prev != nil && prev.ClientID == clientID && prev.Subject != "" && prev.Subject != sub {
		fail("A different ChatGPT account signed in; the existing account was kept.")
		return
	}
	scopes := strings.Fields(tr.Scope)
	if !hasScope(scopes, planScope) {
		fail("ChatGPT plan usage was not granted for this app. You can allow it in ChatGPT and sign in again.")
		return
	}
	cred := &ChatGPTCredential{
		ClientID: clientID, HostID: ca.hostID, Subject: sub, Email: email, IDToken: tr.IDToken,
		AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken,
		ExpiresAt: time.Now().Unix() + tr.ExpiresIn, EarliestAt: tr.EarliestRefreshAt, Scopes: scopes,
	}
	ca.mu.Lock()
	ca.cred = cred
	ca.mu.Unlock()
	ca.register()
	ca.publish()
	page(w, http.StatusOK, "Signed in", "Termvim can now use your ChatGPT plan.")
	if ca.a.store != nil {
		ca.a.store.Audit("ai.chatgpt.signin", "", nil)
	}
	select {
	case si.done <- nil:
	default:
	}
}

// SignOut revokes the refresh token (best effort) and forgets the tokens.
func (ca *ChatGPTAuth) SignOut() {
	ca.mu.Lock()
	c := ca.cred
	ca.cred = nil
	ca.mu.Unlock()
	if c != nil && c.RefreshToken != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		form := url.Values{"token": {c.RefreshToken}, "token_type_hint": {"refresh_token"}, "client_id": {c.ClientID}}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, ca.cfg.Issuer+"/api/accounts/oauth/revoke", strings.NewReader(form.Encode()))
		if err == nil {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if resp, err := ca.cfg.HTTP.Do(req); err == nil {
				resp.Body.Close()
			}
		}
	}
	ca.publish()
}

// verifyIDToken checks an RS256 ID token against the issuer's JWKS.
func (ca *ChatGPTAuth) verifyIDToken(ctx context.Context, tok, audience, nonce string) (map[string]any, error) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed token")
	}
	hb, err1 := base64.RawURLEncoding.DecodeString(parts[0])
	pb, err2 := base64.RawURLEncoding.DecodeString(parts[1])
	sig, err3 := base64.RawURLEncoding.DecodeString(parts[2])
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, errors.New("malformed token")
	}
	var hdr struct {
		Alg, Kid string
	}
	if err := json.Unmarshal(hb, &hdr); err != nil || hdr.Alg != "RS256" || hdr.Kid == "" {
		return nil, errors.New("unsupported token header")
	}
	key, err := ca.jwk(ctx, hdr.Kid)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], sig); err != nil {
		return nil, errors.New("bad signature")
	}
	var claims map[string]any
	if err := json.Unmarshal(pb, &claims); err != nil {
		return nil, errors.New("malformed claims")
	}
	if claims["iss"] != ca.cfg.Issuer {
		return nil, errors.New("wrong issuer")
	}
	audOK := false
	switch v := claims["aud"].(type) {
	case string:
		audOK = v == audience
	case []any:
		for _, x := range v {
			if x == audience {
				audOK = true
			}
		}
	}
	if !audOK {
		return nil, errors.New("wrong audience")
	}
	exp, _ := claims["exp"].(float64)
	if int64(exp) < time.Now().Add(-time.Minute).Unix() {
		return nil, errors.New("expired")
	}
	if claims["nonce"] != nonce {
		return nil, errors.New("wrong nonce")
	}
	if s, _ := claims["sub"].(string); s == "" {
		return nil, errors.New("no subject")
	}
	return claims, nil
}

func (ca *ChatGPTAuth) jwk(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ca.cfg.Issuer+"/.well-known/jwks.json", nil)
	if err != nil {
		return nil, err
	}
	resp, err := ca.cfg.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var set struct {
		Keys []struct {
			Kid, Kty, N, E string
		}
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&set); err != nil {
		return nil, errors.New("unreadable key set")
	}
	for _, k := range set.Keys {
		if k.Kid != kid || k.Kty != "RSA" {
			continue
		}
		n, err1 := base64.RawURLEncoding.DecodeString(k.N)
		e, err2 := base64.RawURLEncoding.DecodeString(k.E)
		if err1 != nil || err2 != nil || len(e) > 4 {
			return nil, errors.New("bad key")
		}
		ev := 0
		for _, b := range e {
			ev = ev<<8 | int(b)
		}
		return &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: ev}, nil
	}
	return nil, errors.New("unknown key id")
}
