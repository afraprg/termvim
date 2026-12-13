package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range events {
		fmt.Fprint(w, e)
	}
}

var tools = []ToolSpec{{Name: "get_working_directory", Description: "cwd", Properties: map[string]any{}}}

// TestAnthropicStream checks the SDK request shape (key header, beta
// fallback, adaptive thinking, eager tool streaming) and stream parsing
// against a local server. No request leaves the machine.
func TestAnthropicStream(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var headers []http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		bodies = append(bodies, m)
		headers = append(headers, r.Header.Clone())
		n := len(bodies)
		mu.Unlock()
		// The SDK sends the key as x-api-key or as a Bearer token,
		// depending on its version; the env key must never appear.
		if r.Header.Get("X-Api-Key") != "test-key" && r.Header.Get("Authorization") != "Bearer test-key" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`)
			return
		}
		if n == 1 {
			sse(w,
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":10,\"output_tokens\":0}}}\n\n",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Checking \"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"cwd.\"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_1\",\"name\":\"get_working_directory\",\"input\":{}}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{}\"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":7}}\n\n",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
			return
		}
		sse(w,
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m2\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-5-5\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":20,\"output_tokens\":0}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"It is /tmp.\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":4}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_API_KEY", "env-key-must-not-be-used")
	t.Setenv("ANTHROPIC_BASE_URL", "http://127.0.0.1:1")

	p := NewAnthropic(AnthropicConfig{APIKey: "test-key", BaseURL: srv.URL})
	th := p.NewThread("", nil, Options{System: "sys", Tools: tools, Effort: "high"})
	var streamed strings.Builder
	r, err := th.Send(context.Background(), Turn{Text: "where am I?"}, func(s string) { streamed.WriteString(s) })
	if err != nil {
		t.Fatal(err)
	}
	if r.Stop != StopToolUse || len(r.ToolCalls) != 1 || r.ToolCalls[0].Name != "get_working_directory" || r.ToolCalls[0].ID != "tu_1" {
		t.Fatalf("reply %+v", r)
	}
	if streamed.String() != "Checking cwd." || r.Text != "Checking cwd." {
		t.Fatalf("text %q / %q", streamed.String(), r.Text)
	}
	r, err = th.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "tu_1", Content: "/tmp"}}}, nil)
	if err != nil || r.Stop != StopEnd || r.Text != "It is /tmp." {
		t.Fatalf("second %+v %v", r, err)
	}
	b := bodies[0]
	if b["model"] != "claude-opus-5-5" || b["fallbacks"] != "default" {
		t.Errorf("model/fallbacks: %v %v", b["model"], b["fallbacks"])
	}
	if th, _ := b["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Errorf("thinking %v", b["thinking"])
	}
	if oc, _ := b["output_config"].(map[string]any); oc["effort"] != "high" {
		t.Errorf("effort %v", b["output_config"])
	}
	tool := b["tools"].([]any)[0].(map[string]any)
	if tool["eager_input_streaming"] != true {
		t.Errorf("tool %v", tool)
	}
	if !strings.Contains(headers[0].Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
		t.Errorf("beta header %q", headers[0].Get("Anthropic-Beta"))
	}
	// The second request carries the whole history: user, assistant (text +
	// tool_use), user (tool_result).
	msgs := bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("history %d", len(msgs))
	}
	last := msgs[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	if last["type"] != "tool_result" || last["tool_use_id"] != "tu_1" {
		t.Errorf("tool result %v", last)
	}

	bad := NewAnthropic(AnthropicConfig{APIKey: "wrong", BaseURL: srv.URL})
	_, err = bad.NewThread("", nil, Options{}).Send(context.Background(), Turn{Text: "x"}, nil)
	if Kind(err) != ErrAuth || strings.Contains(err.Error(), "wrong") {
		t.Fatalf("auth error %v", err)
	}
}

func TestOpenAIStream(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(401)
			fmt.Fprint(w, `{"error":{"message":"Incorrect API key","code":"invalid_api_key"}}`)
			return
		}
		if r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"models":[{"slug":"gpt-5.5","display_name":"GPT-5.5","visibility":"list"},{"slug":"hidden","visibility":"hide"}]}`)
			return
		}
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		bodies = append(bodies, m)
		if len(bodies) == 1 {
			sse(w,
				"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Looking\"}\n\n",
				"data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"id\":\"rs_1\",\"type\":\"reasoning\",\"encrypted_content\":\"enc\",\"summary\":[]},{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"Looking\"}]},{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"c1\",\"name\":\"get_working_directory\",\"arguments\":\"{}\"}],\"usage\":{\"input_tokens\":5,\"output_tokens\":3}}}\n\n")
			return
		}
		if len(bodies) == 2 {
			sse(w, "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"subscription_sharing_usage_limit_exceeded\",\"message\":\"limit\"}}}\n\n")
			return
		}
		sse(w, "data: {\"type\":\"response.completed\",\"response\":{\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"Done\"}]}],\"usage\":{}}}\n\n")
	}))
	defer srv.Close()
	p := NewOpenAI(OpenAIConfig{ID: "chatgpt", BaseURL: srv.URL + "/v1", Plan: true, Token: func(context.Context) (string, error) { return "tok", nil }})
	ms, err := p.Models(context.Background())
	if err != nil || len(ms) != 1 || ms[0].ID != "gpt-5.5" {
		t.Fatalf("models %v %v", ms, err)
	}
	th := p.NewThread("gpt-5.5", nil, Options{System: "sys", Tools: tools, MaxTokens: 100, Effort: "medium"})
	var streamed string
	r, err := th.Send(context.Background(), Turn{Text: "hi"}, func(s string) { streamed += s })
	if err != nil || r.Stop != StopToolUse || len(r.ToolCalls) != 1 || r.ToolCalls[0].ID != "c1" || streamed != "Looking" || r.Text != "Looking" {
		t.Fatalf("reply %+v %v", r, err)
	}
	b := bodies[0]
	if b["store"] != false || b["stream"] != true || b["instructions"] != "sys" {
		t.Errorf("body %v", b)
	}
	if _, ok := b["max_output_tokens"]; ok {
		t.Error("plan requests must omit max_output_tokens")
	}
	_, err = th.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "c1", Content: "/tmp"}}}, nil)
	if Kind(err) != ErrUsageLimit {
		t.Fatalf("usage limit: %v", err)
	}
	// A failed send leaves the thread unchanged; the retry carries the
	// full input again: user, reasoning, message, call, output.
	if _, err = th.Send(context.Background(), Turn{Results: []ToolResult{{CallID: "c1", Content: "/tmp"}}}, nil); err != nil {
		t.Fatal(err)
	}
	in := bodies[2]["input"].([]any)
	if len(in) != 5 {
		t.Fatalf("input items %d: %v", len(in), in)
	}
	for _, it := range in {
		if _, ok := it.(map[string]any)["id"]; ok {
			t.Errorf("item id must be stripped: %v", it)
		}
	}
	if in[4].(map[string]any)["type"] != "function_call_output" {
		t.Errorf("last item %v", in[4])
	}

	bad := NewOpenAI(OpenAIConfig{BaseURL: srv.URL + "/v1", Token: func(context.Context) (string, error) { return "nope", nil }})
	_, err = bad.Models(context.Background())
	if Kind(err) != ErrAuth {
		t.Fatalf("auth %v", err)
	}
}

func TestMock(t *testing.T) {
	m := NewMock([]MockTurn{{Text: "a b", Calls: []MockCall{{Name: "x", Input: map[string]any{"k": 1}}}}})
	th := m.NewThread("", nil, Options{})
	var got []string
	r, err := th.Send(context.Background(), Turn{Text: "go"}, func(s string) { got = append(got, s) })
	if err != nil || r.Stop != StopToolUse || len(got) != 2 || string(r.ToolCalls[0].Input) != `{"k":1}` {
		t.Fatalf("%+v %v %v", r, got, err)
	}
	r, _ = th.Send(context.Background(), Turn{}, nil)
	if r.Text != "Done." || len(m.Sent()) != 2 {
		t.Fatal(r)
	}
}
