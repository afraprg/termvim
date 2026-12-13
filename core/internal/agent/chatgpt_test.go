package agent

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"termvim/core/internal/protocol"
)

// fakeIssuer speaks the token-sharing OAuth endpoints with a real RSA key.
type fakeIssuer struct {
	t       *testing.T
	srv     *httptest.Server
	key     *rsa.PrivateKey
	mu      sync.Mutex
	nonce   string
	scope   string
	forms   []url.Values
	refresh int
	revoked []string
	badSig  bool
}

func newFakeIssuer(t *testing.T) *fakeIssuer {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeIssuer{t: t, key: k, scope: "openid profile email offline_access resource.invoke chatgpt.tokens.use.direct"}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		e := big.NewInt(int64(k.E)).Bytes()
		json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kid": "k1", "kty": "RSA", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(k.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(e),
		}}})
	})
	mux.HandleFunc("/api/accounts/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		f.forms = append(f.forms, r.PostForm)
		f.mu.Unlock()
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			if r.PostForm.Get("client_id") != "oaiapp_1" || r.PostForm.Get("code") != "the-code" || r.PostForm.Get("code_verifier") == "" {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"invalid_grant"}`)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"access_token": "at-1", "refresh_token": "rt-1", "id_token": f.idToken("oaiapp_1"),
				"expires_in": 3600, "scope": f.scope, "token_type": "Bearer",
			})
		case "refresh_token":
			f.mu.Lock()
			f.refresh++
			n := f.refresh
			f.mu.Unlock()
			if r.PostForm.Get("refresh_token") == "rt-dead" {
				w.WriteHeader(400)
				fmt.Fprint(w, `{"error":"refresh_token_reused"}`)
				return
			}
			json.NewEncoder(w).Encode(map[string]any{
				"access_token": fmt.Sprintf("at-r%d", n), "refresh_token": fmt.Sprintf("rt-r%d", n), "expires_in": 3600, "scope": f.scope,
			})
		}
	})
	mux.HandleFunc("/api/accounts/oauth/revoke", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		f.mu.Lock()
		f.revoked = append(f.revoked, r.PostForm.Get("token"))
		f.mu.Unlock()
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIssuer) idToken(aud string) string {
	b64 := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	f.mu.Lock()
	nonce := f.nonce
	f.mu.Unlock()
	h := b64(map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"})
	p := b64(map[string]any{"iss": f.srv.URL, "aud": aud, "sub": "user-1", "email": "u@example.com", "nonce": nonce, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()})
	sum := sha256.Sum256([]byte(h + "." + p))
	sig, _ := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if f.badSig {
		sig[0] ^= 0xff
	}
	return h + "." + p + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func signInVia(t *testing.T, a *Agent, f *fakeIssuer, ca *ChatGPTAuth, clientID string) (int, string) {
	t.Helper()
	res, err := ca.StartSignIn()
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(res.URL)
	q := u.Query()
	if u.Path != "/api/accounts/authorize" || q.Get("code_challenge_method") != "S256" || q.Get("resource") != "https://api.openai.com/v1" ||
		!strings.Contains(q.Get("scope"), "chatgpt.tokens.use.direct") || !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") ||
		!strings.HasPrefix(q.Get("ext_agent_host_id"), "urn:uuid:") {
		t.Fatalf("authorize URL %s", res.URL)
	}
	f.mu.Lock()
	f.nonce = q.Get("nonce")
	f.mu.Unlock()
	cb := q.Get("redirect_uri") + "?" + url.Values{"code": {"the-code"}, "state": {q.Get("state")}, "client_id": {clientID}}.Encode()
	resp, err := http.Get(cb)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, res.URL + "\n" + string(body)
}

func TestChatGPTSignInRefreshSignOut(t *testing.T) {
	f := newFakeIssuer(t)
	var mu sync.Mutex
	var published []string
	a := New(Options{Emit: func(ev protocol.Event, _ string) {
		if ev.Ev == "ai.credentials.updated" {
			mu.Lock()
			published = append(published, ev.Data.(map[string]any)["secret"].(string))
			mu.Unlock()
		}
	}})
	ca := a.EnableChatGPT(ChatGPTConfig{Issuer: f.srv.URL, APIBase: f.srv.URL + "/v1"}, "")

	// A dynamic registration that returns no issued client is incomplete.
	if code, _ := signInVia(t, a, f, ca, ""); code != 400 || a.provider("chatgpt") != nil {
		t.Fatalf("no client id: %d", code)
	}
	code, body := signInVia(t, a, f, ca, "oaiapp_1")
	if code != 200 || a.provider("chatgpt") == nil {
		t.Fatalf("sign-in: %d %s", code, body)
	}
	if !strings.Contains(body, "client_id=dynamic_agent_client") || !strings.Contains(body, "agent_name_hint=Termvim") {
		t.Fatalf("first sign-in must register dynamically: %s", body)
	}
	email, plan := ca.Account()
	if email != "u@example.com" || plan != "Using ChatGPT plan" {
		t.Fatal(email, plan)
	}
	mu.Lock()
	if len(published) != 1 || !strings.Contains(published[0], `"refresh_token":"rt-1"`) {
		t.Fatalf("published %v", published)
	}
	mu.Unlock()

	// Expired access token: refreshed once, rotated token published.
	ca.mu.Lock()
	ca.cred.ExpiresAt = time.Now().Unix()
	ca.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if tok, err := ca.token(context.Background()); err != nil || tok != "at-r1" {
				t.Errorf("token %q %v", tok, err)
			}
		}()
	}
	wg.Wait()
	f.mu.Lock()
	if f.refresh != 1 {
		t.Fatalf("refreshes %d", f.refresh)
	}
	last := f.forms[len(f.forms)-1]
	f.mu.Unlock()
	if last.Get("client_id") != "oaiapp_1" || last.Get("refresh_token") != "rt-1" || last.Get("scope") != "" {
		t.Fatalf("refresh form %v", last)
	}

	// A returning sign-in reuses the issued client and hints the account;
	// a different client in the callback is rejected.
	code, body = signInVia(t, a, f, ca, "oaiapp_other")
	if code != 400 || !strings.Contains(body, "client_id=oaiapp_1") || !strings.Contains(body, "id_token_hint=") || strings.Contains(body, "agent_name_hint") {
		t.Fatalf("returning sign-in: %d %s", code, body)
	}

	// Restore from the stored record works without a browser.
	mu.Lock()
	rec := published[len(published)-1]
	mu.Unlock()
	a2 := New(Options{})
	ca2 := a2.EnableChatGPT(ChatGPTConfig{Issuer: f.srv.URL, APIBase: f.srv.URL + "/v1"}, "")
	if err := ca2.Restore(rec); err != nil || a2.provider("chatgpt") == nil {
		t.Fatalf("restore: %v", err)
	}

	a.RemoveCredential("chatgpt")
	f.mu.Lock()
	revoked := append([]string(nil), f.revoked...)
	f.mu.Unlock()
	if len(revoked) != 1 || revoked[0] != "rt-r1" || a.provider("chatgpt") != nil {
		t.Fatalf("sign-out revoked %v", revoked)
	}
	mu.Lock()
	if published[len(published)-1] != "" {
		t.Fatal("sign-out did not clear the stored record")
	}
	mu.Unlock()
}

func TestChatGPTRejectsBadTokenAndMissingScope(t *testing.T) {
	f := newFakeIssuer(t)
	a := New(Options{})
	ca := a.EnableChatGPT(ChatGPTConfig{Issuer: f.srv.URL}, "")
	f.badSig = true
	if code, _ := signInVia(t, a, f, ca, "oaiapp_1"); code != 400 || a.provider("chatgpt") != nil {
		t.Fatal("accepted a bad signature")
	}
	f.badSig = false
	f.scope = "openid profile email offline_access"
	if code, body := signInVia(t, a, f, ca, "oaiapp_1"); code != 400 || !strings.Contains(body, "not granted") || a.provider("chatgpt") != nil {
		t.Fatalf("accepted a sign-in without plan scope: %s", body)
	}
}

func TestChatGPTUnusableRefreshSignsOut(t *testing.T) {
	f := newFakeIssuer(t)
	a := New(Options{})
	ca := a.EnableChatGPT(ChatGPTConfig{Issuer: f.srv.URL}, "")
	rec, _ := json.Marshal(ChatGPTCredential{ClientID: "oaiapp_1", RefreshToken: "rt-dead", AccessToken: "old", ExpiresAt: 1, Scopes: []string{planScope}})
	if err := ca.Restore(string(rec)); err != nil {
		t.Fatal(err)
	}
	if _, err := ca.token(context.Background()); err == nil || !strings.Contains(err.Error(), "sign in again") {
		t.Fatalf("err %v", err)
	}
	if a.provider("chatgpt") != nil {
		t.Fatal("provider kept after an unusable refresh token")
	}
}
