package server

import (
	"net/http/httptest"
	"testing"
)

// Forwarding headers sent by the client must not choose the address used
// for rate limiting and shown on the approval card.
func TestRemoteAddrTrustsOnlyTheEdge(t *testing.T) {
	cases := []struct {
		via  string
		hdr  map[string][]string
		want string
	}{
		{"local", map[string][]string{"X-Forwarded-For": {"6.6.6.6"}, "Cf-Connecting-Ip": {"6.6.6.6"}}, "192.0.2.1"},
		{"ngrok", map[string][]string{"X-Forwarded-For": {"6.6.6.6, 203.0.113.7"}}, "203.0.113.7"},
		{"ngrok", map[string][]string{"X-Forwarded-For": {"6.6.6.6", "203.0.113.7"}}, "203.0.113.7"},
		{"ngrok", map[string][]string{"Cf-Connecting-Ip": {"6.6.6.6"}}, "192.0.2.1"},
		{"cloudflare", map[string][]string{"Cf-Connecting-Ip": {"203.0.113.9"}, "X-Forwarded-For": {"6.6.6.6"}}, "203.0.113.9"},
		{"cloudflare", map[string][]string{"X-Forwarded-For": {"6.6.6.6"}}, "192.0.2.1"},
	}
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/api/pair/start", nil)
		r.RemoteAddr = "192.0.2.1:5555"
		for k, vs := range c.hdr {
			for _, v := range vs {
				r.Header.Add(k, v)
			}
		}
		h := &webHandler{via: c.via}
		if got := h.remoteAddr(r); got != c.want {
			t.Errorf("via %s %v: got %s, want %s", c.via, c.hdr, got, c.want)
		}
	}
}
