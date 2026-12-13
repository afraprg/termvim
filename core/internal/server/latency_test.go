package server

import (
	"bytes"
	"sort"
	"testing"
	"time"

	"termvim/core/internal/protocol"
)

// TestWebKeystrokeLatency measures the keystroke round trip for a paired
// browser connection over loopback (WebSocket with compression), without a
// browser. It guards against batching delays creeping into the web path.
func TestWebKeystrokeLatency(t *testing.T) {
	h := newHarness(t)
	d := h.desktopReady()
	st := h.enableRemote(d, "none")
	var prof protocol.ProfileInfo
	d.must("profile.put", map[string]any{"name": "cat", "command": "/bin/sh", "args": []string{"-c", "stty raw -echo; exec cat"}}, &prof)
	var info protocol.SessionInfo
	d.must("session.create", map[string]any{"profileId": prof.ID, "start": true, "cols": 80, "rows": 24}, &info)
	b := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive"})
	web, _, err := b.ws()
	if err != nil {
		t.Fatal(err)
	}
	var att struct{ Ch uint32 }
	web.must("attach", map[string]any{"session": info.ID, "cols": 80, "rows": 24, "takeControl": true}, &att)
	time.Sleep(300 * time.Millisecond)
	for len(web.frames) > 0 {
		<-web.frames
	}
	var ds []time.Duration
	for i := range 200 {
		c := byte('a' + i%26)
		t0 := time.Now()
		web.sendBin(protocol.EncodeInput(att.Ch, []byte{c}))
		for {
			f := <-web.frames
			if f.Op == protocol.OpOutput && bytes.IndexByte(f.Data, c) >= 0 {
				break
			}
		}
		ds = append(ds, time.Since(t0))
	}
	sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
	t.Logf("web keystroke round trip: p50 %v p99 %v (n=%d)", ds[len(ds)/2], ds[len(ds)*99/100], len(ds))
	if ds[len(ds)/2] > 5*time.Millisecond {
		t.Errorf("median round trip %v: something is batching", ds[len(ds)/2])
	}
}
