package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// MockTurn is one scripted model reply.
type MockTurn struct {
	Text    string     `json:"text,omitempty"`
	Calls   []MockCall `json:"calls,omitempty"`
	DelayMS int        `json:"delayMs,omitempty"` // between streamed words
	Error   string     `json:"error,omitempty"`   // return an Error of this kind
	Stop    string     `json:"stop,omitempty"`
}

// MockCall is one scripted tool call.
type MockCall struct {
	Name  string         `json:"name"`
	Input map[string]any `json:"input"`
}

// Mock replays a script. It never contacts a network service; it is for
// tests and is enabled only by TERMVIM_AI_MOCK_SCRIPT or in Go tests.
type Mock struct {
	mu    sync.Mutex
	turns []MockTurn
	next  int
	// Received records every turn sent, for assertions.
	Received []Turn
	calls    int
	// Script, if set, produces the reply to the n-th turn (from 0) instead
	// of the fixed list; Go tests use it to react to tool results.
	Script func(n int, t Turn) MockTurn
}

// NewMock creates a mock with a script.
func NewMock(turns []MockTurn) *Mock { return &Mock{turns: turns} }

// LoadMock reads a JSON script ({"turns": [...]}) from a file.
func LoadMock(path string) (*Mock, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s struct {
		Turns []MockTurn `json:"turns"`
	}
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	return NewMock(s.Turns), nil
}

func (m *Mock) ID() string { return "mock" }

func (m *Mock) Models(context.Context) ([]Model, error) {
	return []Model{{ID: "mock-1", Name: "Mock (tests)"}}, nil
}

func (m *Mock) NewThread(model string, history []Message, o Options) Thread {
	return &mockThread{m: m}
}

// Sent returns the turns received so far.
func (m *Mock) Sent() []Turn {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Turn(nil), m.Received...)
}

type mockThread struct{ m *Mock }

func (t *mockThread) Send(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
	m := t.m
	m.mu.Lock()
	m.Received = append(m.Received, turn)
	var mt MockTurn
	if m.Script != nil {
		n := m.next
		m.next++
		m.mu.Unlock()
		mt = m.Script(n, turn)
		m.mu.Lock()
	} else if m.next < len(m.turns) {
		mt = m.turns[m.next]
		m.next++
	} else {
		mt = MockTurn{Text: "Done."}
	}
	m.mu.Unlock()
	if mt.Error != "" {
		return nil, &Error{Kind: mt.Error, Message: "mock error"}
	}
	words := splitWords(mt.Text)
	for _, w := range words {
		if mt.DelayMS > 0 {
			select {
			case <-ctx.Done():
				return nil, &Error{Kind: ErrCanceled, Message: "request canceled"}
			case <-time.After(time.Duration(mt.DelayMS) * time.Millisecond):
			}
		}
		if onText != nil {
			onText(w)
		}
	}
	if ctx.Err() != nil {
		return nil, &Error{Kind: ErrCanceled, Message: "request canceled"}
	}
	r := &Reply{Text: mt.Text, Stop: StopEnd, Usage: Usage{InputTokens: 100, OutputTokens: int64(len(words))}}
	for _, c := range mt.Calls {
		m.mu.Lock()
		m.calls++
		id := fmt.Sprintf("call_%d", m.calls)
		m.mu.Unlock()
		b, _ := json.Marshal(c.Input)
		if c.Input == nil {
			b = []byte("{}")
		}
		r.ToolCalls = append(r.ToolCalls, ToolCall{ID: id, Name: c.Name, Input: b})
	}
	if len(r.ToolCalls) > 0 {
		r.Stop = StopToolUse
	}
	if mt.Stop != "" {
		r.Stop = mt.Stop
	}
	return r, nil
}

func splitWords(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' {
			out = append(out, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
