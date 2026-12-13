package server

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"termvim/core/internal/agent/llm"
	"termvim/core/internal/protocol"
	"termvim/core/internal/session"
	"termvim/core/internal/shellint"
)

// newAIHarness runs zsh with shell integration and a scratch HOME, with the
// scripted mock model. No request leaves the machine.
func newAIHarness(t *testing.T, script func(n int, t llm.Turn) llm.MockTurn) (*harness, string) {
	home := t.TempDir()
	si := filepath.Join(t.TempDir(), "si")
	if err := shellint.Install(si); err != nil {
		t.Fatal(err)
	}
	h := newHarnessCfg(t, func(c *session.Config) {
		c.ShellIntegrationDir = si
		var env []string
		for _, kv := range c.BaseEnv {
			k, _, _ := strings.Cut(kv, "=")
			if k == "HOME" || k == "ZDOTDIR" {
				continue
			}
			env = append(env, kv)
		}
		c.BaseEnv = append(env, "HOME="+home)
	})
	if err := h.st.PutProfile(protocol.ProfileInfo{ID: "zsh", Name: "zsh", Command: "/bin/zsh", Cwd: home}, 1); err != nil {
		t.Fatal(err)
	}
	h.srv.Agent().SetProvider("mock", &llm.Mock{Script: script})
	return h, home
}

func waitAIEvent(t *testing.T, c *msgClient, name string, pred func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case ev := <-c.events:
			if ev.Ev != name {
				continue
			}
			var d map[string]any
			json.Unmarshal(ev.Data.(json.RawMessage), &d)
			if pred == nil || pred(d) {
				return d
			}
		case <-deadline:
			t.Fatalf("timeout waiting for %s", name)
			return nil
		}
	}
}

func noAIEvents(t *testing.T, c *msgClient) {
	t.Helper()
	for {
		select {
		case ev := <-c.events:
			if strings.HasPrefix(ev.Ev, "agent.") || strings.HasPrefix(ev.Ev, "command.") || strings.HasPrefix(ev.Ev, "ai.") {
				t.Fatalf("device without AI access received %s", ev.Ev)
			}
		default:
			return
		}
	}
}

func TestAIDeviceGrants(t *testing.T) {
	h, _ := newAIHarness(t, func(n int, turn llm.Turn) llm.MockTurn {
		switch n {
		case 0:
			return llm.MockTurn{Calls: []llm.MockCall{{Name: "execute_command", Input: map[string]any{"command": "touch made-by-ai", "purpose": "t", "phase": "change"}}}}
		case 1:
			return llm.MockTurn{Calls: []llm.MockCall{{Name: "report_result", Input: map[string]any{"outcome": "success", "summary": "done"}}}}
		}
		return llm.MockTurn{Text: "?"}
	})
	d := h.desktopReady()
	st := h.enableRemote(d, "none")
	var info protocol.SessionInfo
	d.must("session.create", map[string]any{"name": "AI", "profileId": "zsh", "start": true}, &info)

	none := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive"})
	view := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive", AI: "view"})
	appr := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "interactive", AI: "approve"})
	ro := h.pairBrowser(d, st.LocalURL, protocol.Grant{Mode: "read", AI: "approve"})
	wNone, _, err := none.ws()
	if err != nil {
		t.Fatal(err)
	}
	wView, _, _ := view.ws()
	wAppr, _, _ := appr.ws()
	wRO, _, _ := ro.ws()

	// Pairing alone grants no AI access.
	if _, err := wNone.call("ai.get", map[string]any{"session": info.ID}); err == nil || err.Code != protocol.CodeForbidden || !strings.Contains(err.Message, "not enabled") {
		t.Fatalf("ai.get without grant: %v", err)
	}
	var stat map[string]any
	wNone.must("ai.status", nil, &stat)
	if stat["access"] != "none" || stat["providers"] != nil {
		t.Fatalf("status without grant: %v", stat)
	}
	// View may read, not prompt. Read-only devices are capped at view.
	wView.must("ai.get", map[string]any{"session": info.ID}, nil)
	for _, c := range []*msgClient{wView, wRO} {
		if _, err := c.call("ai.send", map[string]any{"session": info.ID, "text": "hi"}); err == nil || err.Code != protocol.CodeForbidden {
			t.Fatalf("prompt without grant: %v", err)
		}
	}
	// Desktop-only operations.
	for _, op := range []string{"ai.credentials.set", "ai.credentials.remove", "ai.configure", "ai.settings.put", "ai.models", "ai.provider.test", "ai.history.clear", "ai.chatgpt.signin"} {
		if _, err := wAppr.call(op, map[string]any{"session": info.ID, "provider": "anthropic", "secret": "x"}); err == nil || err.Code != protocol.CodeForbidden {
			t.Errorf("%s from web: %v", op, err)
		}
	}

	// Wait for the shell prompt, then the approve device runs a task.
	deadline := time.Now().Add(10 * time.Second)
	for {
		ts, err := h.sm.Status(info.ID)
		if err == nil && ts.Prompt == session.PromptReady {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("shell not ready: %+v", ts)
		}
		time.Sleep(20 * time.Millisecond)
	}
	wAppr.must("ai.send", map[string]any{"session": info.ID, "text": "make a file"}, nil)
	ap := waitAIEvent(t, wAppr, "agent.approval.requested", nil)
	item := ap["item"].(map[string]any)
	// The view device sees the same conversation live.
	waitAIEvent(t, wView, "agent.approval.requested", nil)
	if _, err := wView.call("ai.approve", map[string]any{"session": info.ID, "itemId": item["id"], "decision": "once"}); err == nil {
		t.Fatal("view device approved")
	}
	if _, err := wAppr.call("ai.approve", map[string]any{"session": info.ID, "itemId": item["id"], "decision": "conversation"}); err == nil {
		t.Fatal("device approved for the whole conversation")
	}
	wAppr.must("ai.approve", map[string]any{"session": info.ID, "itemId": item["id"], "decision": "once"}, nil)
	done := waitAIEvent(t, d, "agent.completed", nil)
	if done["outcome"] != "success" {
		t.Fatalf("completed %v", done)
	}
	var snap struct {
		Items []struct {
			Command *struct {
				Status     string `json:"status"`
				ApprovedBy string `json:"approvedBy"`
			} `json:"command"`
			Approval *struct {
				By string `json:"by"`
			} `json:"approval"`
		} `json:"items"`
	}
	wView.must("ai.get", map[string]any{"session": info.ID}, &snap)
	found := false
	for _, it := range snap.Items {
		if it.Command != nil && it.Command.Status == "done" && it.Command.ApprovedBy == "once" {
			found = true
		}
		if it.Approval != nil && it.Approval.By != "Test Phone" {
			t.Errorf("approval by %q", it.Approval.By)
		}
	}
	if !found {
		t.Fatalf("snapshot %+v", snap)
	}
	time.Sleep(100 * time.Millisecond)
	noAIEvents(t, wNone)

	// Credentials set on the desktop are never echoed to anyone.
	var status map[string]any
	d.must("ai.credentials.set", map[string]any{"provider": "anthropic", "secret": "sk-ant-test-key-not-real-0000000000"}, &status)
	b, _ := json.Marshal(status)
	if strings.Contains(string(b), "sk-ant-test") {
		t.Fatal("status echoes the key")
	}
	// Browsers are only told that the status changed: the full status has
	// settings, provider errors and account details.
	pushed := waitAIEvent(t, wView, "ai.status", nil)
	if len(pushed) != 1 || pushed["changed"] != true {
		t.Fatalf("status pushed to a browser: %v", pushed)
	}
	ev, _ := h.st.AuditEvents(50)
	for _, e := range ev {
		eb, _ := json.Marshal(e)
		if strings.Contains(string(eb), "sk-ant-test") || strings.Contains(string(eb), "made-by-ai") {
			t.Fatalf("audit leaks content: %s", eb)
		}
	}
}
