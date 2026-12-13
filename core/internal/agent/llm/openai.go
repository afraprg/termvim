package llm

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

// OpenAI talks to the OpenAI Responses API, either with a Platform API key
// (billed to the API account) or with a ChatGPT plan token from Sign in with
// ChatGPT (billed to the user's ChatGPT plan). The request rules for plan
// tokens (store=false, stream=true, no max_output_tokens) are applied to both.
type OpenAI struct {
	c OpenAIConfig
}

// OpenAIConfig configures the provider.
type OpenAIConfig struct {
	ID      string // "openai" or "chatgpt"
	BaseURL string // default https://api.openai.com/v1
	// Token returns the bearer token (API key or plan access token).
	Token func(ctx context.Context) (string, error)
	// Plan selects the ChatGPT plan model list format and request limits.
	Plan bool
	HTTP *http.Client
}

// NewOpenAI creates the provider.
func NewOpenAI(c OpenAIConfig) *OpenAI {
	if c.BaseURL == "" {
		c.BaseURL = "https://api.openai.com/v1"
	}
	if c.ID == "" {
		c.ID = "openai"
	}
	if c.HTTP == nil {
		c.HTTP = &http.Client{Timeout: 0}
	}
	return &OpenAI{c: c}
}

func (o *OpenAI) ID() string { return o.c.ID }

func (o *OpenAI) request(ctx context.Context, method, path string, body any) (*http.Response, error) {
	tok, err := o.c.Token(ctx)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, o.c.BaseURL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
	}
	resp, err := o.c.HTTP.Do(req)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return nil, &Error{Kind: ErrCanceled, Message: "request canceled"}
		}
		return nil, &Error{Kind: ErrNetwork, Message: "could not reach the OpenAI API", Retryable: true}
	}
	if resp.StatusCode >= 300 {
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, openAIHTTPError(resp.StatusCode, b, o.c.Plan)
	}
	return resp, nil
}

// Models lists the available models.
func (o *OpenAI) Models(ctx context.Context) ([]Model, error) {
	resp, err := o.request(ctx, http.MethodGet, "/models", nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var body struct {
		Data []struct {
			ID      string `json:"id"`
			Created int64  `json:"created"`
		} `json:"data"`
		Models []struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
			Visibility  string `json:"visibility"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&body); err != nil {
		return nil, &Error{Kind: ErrProtocol, Message: "could not read the model list"}
	}
	var out []Model
	if o.c.Plan || len(body.Models) > 0 {
		// ChatGPT plan: keep the server's order; only listed models.
		for _, m := range body.Models {
			if m.Visibility == "list" {
				out = append(out, Model{ID: m.Slug, Name: m.DisplayName})
			}
		}
		return out, nil
	}
	sort.Slice(body.Data, func(i, j int) bool { return body.Data[i].Created > body.Data[j].Created })
	for _, m := range body.Data {
		if isChatModel(m.ID) {
			out = append(out, Model{ID: m.ID, Name: m.ID})
		}
	}
	return out, nil
}

func isChatModel(id string) bool {
	for _, skip := range []string{"embedding", "tts", "whisper", "dall-e", "image", "audio", "realtime", "transcribe", "moderation", "search", "davinci", "babbage", "sora"} {
		if strings.Contains(id, skip) {
			return false
		}
	}
	for _, p := range []string{"gpt-", "o1", "o3", "o4", "chatgpt-", "codex"} {
		if strings.HasPrefix(id, p) {
			return true
		}
	}
	return false
}

// NewThread starts a conversation from neutral history.
func (o *OpenAI) NewThread(model string, history []Message, opt Options) Thread {
	t := &openAIThread{p: o, model: model, o: opt}
	for _, m := range history {
		t.items = append(t.items, openAIItems(m)...)
	}
	names := make([]string, 0, len(opt.Tools))
	byName := map[string]ToolSpec{}
	for _, s := range opt.Tools {
		names = append(names, s.Name)
		byName[s.Name] = s
	}
	sort.Strings(names)
	for _, n := range names {
		s := byName[n]
		req := s.Required
		if req == nil {
			req = []string{}
		}
		t.tools = append(t.tools, map[string]any{
			"type": "function", "name": s.Name, "description": s.Description, "strict": false,
			"parameters": map[string]any{"type": "object", "properties": s.Properties, "required": req, "additionalProperties": false},
		})
	}
	return t
}

func textItem(role, kind, text string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"type": "message", "role": role, "content": []map[string]any{{"type": kind, "text": text}}})
	return b
}

func openAIItems(m Message) []json.RawMessage {
	var out []json.RawMessage
	switch m.Role {
	case "user":
		for _, r := range m.ToolResults {
			b, _ := json.Marshal(map[string]any{"type": "function_call_output", "call_id": r.CallID, "output": r.Content})
			out = append(out, b)
		}
		if m.Text != "" {
			out = append(out, textItem("user", "input_text", m.Text))
		}
	case "assistant":
		if m.Text != "" {
			out = append(out, textItem("assistant", "output_text", m.Text))
		}
		for _, c := range m.ToolCalls {
			args := string(c.Input)
			if args == "" {
				args = "{}"
			}
			b, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": args})
			out = append(out, b)
		}
	}
	return out
}

type openAIThread struct {
	p     *OpenAI
	model string
	o     Options
	tools []map[string]any
	items []json.RawMessage
}

func (t *openAIThread) Send(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
	if t.model == "" {
		return nil, &Error{Kind: ErrBadRequest, Message: "no model selected: choose one in Settings ▸ AI"}
	}
	user := openAIItems(Message{Role: "user", Text: turn.Text, ToolResults: turn.Results})
	if len(user) == 0 {
		return nil, &Error{Kind: ErrBadRequest, Message: "empty turn"}
	}
	input := append(t.items[:len(t.items):len(t.items)], user...)
	body := map[string]any{
		"model":  t.model,
		"input":  input,
		"stream": true,
		"store":  false,
		// Reasoning is returned encrypted so it can be sent back next turn
		// without server-side storage.
		"include": []string{"reasoning.encrypted_content"},
	}
	if t.o.System != "" {
		body["instructions"] = t.o.System
	}
	if len(t.tools) > 0 {
		body["tools"] = t.tools
	}
	if t.o.Effort != "" {
		body["reasoning"] = map[string]any{"effort": t.o.Effort}
	}
	if !t.p.c.Plan && t.o.MaxTokens > 0 {
		body["max_output_tokens"] = t.o.MaxTokens
	}
	resp, err := t.p.request(ctx, http.MethodPost, "/responses", body)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	out, err := readResponseStream(ctx, resp.Body, onText, t.p.c.Plan)
	if err != nil {
		return nil, err
	}
	// Append the output items (reasoning included) without server ids:
	// with store=false the server keeps nothing they could refer to.
	next := input[:len(input):len(input)]
	for _, it := range out.items {
		next = append(next, stripID(it))
	}
	t.items = next
	return out.reply, nil
}

func stripID(item json.RawMessage) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(item, &m) != nil {
		return item
	}
	delete(m, "id")
	delete(m, "status")
	b, err := json.Marshal(m)
	if err != nil {
		return item
	}
	return b
}

type streamResult struct {
	reply *Reply
	items []json.RawMessage
}

// readResponseStream parses Responses API server-sent events.
func readResponseStream(ctx context.Context, r io.Reader, onText func(string), plan bool) (*streamResult, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	res := &streamResult{reply: &Reply{Stop: StopEnd}}
	var done bool
	var data bytes.Buffer
	var items []json.RawMessage
	handle := func(payload []byte) error {
		var ev struct {
			Type     string          `json:"type"`
			Delta    string          `json:"delta"`
			Item     json.RawMessage `json:"item"`
			Code     string          `json:"code"`
			Message  string          `json:"message"`
			Response struct {
				Output []json.RawMessage `json:"output"`
				Usage  struct {
					InputTokens        int64 `json:"input_tokens"`
					OutputTokens       int64 `json:"output_tokens"`
					InputTokensDetails struct {
						CachedTokens int64 `json:"cached_tokens"`
					} `json:"input_tokens_details"`
				} `json:"usage"`
				Error *struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
				IncompleteDetails *struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
			} `json:"response"`
		}
		if err := json.Unmarshal(payload, &ev); err != nil {
			return &Error{Kind: ErrProtocol, Message: "malformed event from the OpenAI API"}
		}
		switch ev.Type {
		case "response.output_text.delta":
			if onText != nil {
				onText(ev.Delta)
			}
		case "response.output_item.done":
			if len(ev.Item) > 0 {
				items = append(items, ev.Item)
			}
		case "response.completed", "response.incomplete":
			done = true
			if len(ev.Response.Output) > 0 {
				items = ev.Response.Output
			}
			u := ev.Response.Usage
			res.reply.Usage = Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CachedTokens: u.InputTokensDetails.CachedTokens}
			if ev.Type == "response.incomplete" {
				res.reply.Stop = StopMaxTokens
				if d := ev.Response.IncompleteDetails; d != nil && d.Reason == "content_filter" {
					res.reply.Stop = StopRefusal
				}
			}
		case "response.failed":
			code, msg := "", "the response failed"
			if e := ev.Response.Error; e != nil {
				code, msg = e.Code, e.Message
			}
			return openAICodeError(code, msg, 0, plan)
		case "error":
			return openAICodeError(ev.Code, ev.Message, 0, plan)
		}
		return nil
	}
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			if data.Len() > 0 {
				if err := handle(data.Bytes()); err != nil {
					return nil, err
				}
				data.Reset()
			}
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			v := bytes.TrimSpace(line[5:])
			if bytes.Equal(v, []byte("[DONE]")) {
				continue
			}
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.Write(v)
		}
	}
	if data.Len() > 0 {
		if err := handle(data.Bytes()); err != nil {
			return nil, err
		}
	}
	if err := sc.Err(); err != nil || !done {
		if ctx.Err() != nil {
			return nil, &Error{Kind: ErrCanceled, Message: "request canceled"}
		}
		return nil, &Error{Kind: ErrNetwork, Message: "the response stream ended early", Retryable: true}
	}
	var text []string
	for _, it := range items {
		var m struct {
			Type      string `json:"type"`
			CallID    string `json:"call_id"`
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
			Content   []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(it, &m) != nil {
			continue
		}
		switch m.Type {
		case "message":
			for _, c := range m.Content {
				if c.Type == "output_text" {
					text = append(text, c.Text)
				} else if c.Type == "refusal" {
					res.reply.Stop = StopRefusal
				}
			}
		case "function_call":
			raw := json.RawMessage(m.Arguments)
			if !json.Valid(raw) {
				raw = json.RawMessage(`{"INVALID_JSON":` + mustJSON(m.Arguments) + `}`)
			}
			res.reply.ToolCalls = append(res.reply.ToolCalls, ToolCall{ID: m.CallID, Name: m.Name, Input: raw})
		}
	}
	res.reply.Text = strings.Join(text, "")
	if len(res.reply.ToolCalls) > 0 && res.reply.Stop == StopEnd {
		res.reply.Stop = StopToolUse
	}
	res.items = items
	return res, nil
}

func openAIHTTPError(status int, body []byte, plan bool) error {
	var b struct {
		Error *struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(body, &b)
	code, msg := "", ""
	if b.Error != nil {
		code, msg = b.Error.Code, b.Error.Message
	} else if b.Detail != "" {
		msg = b.Detail
	}
	return openAICodeError(code, msg, status, plan)
}

// openAICodeError classifies errors, including the ChatGPT plan's codes.
func openAICodeError(code, msg string, status int, plan bool) error {
	if msg == "" {
		msg = httpStatusText(status)
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	switch code {
	case "subscription_sharing_user_not_eligible":
		return &Error{Kind: ErrNotEligible, Status: status, Message: "this ChatGPT plan cannot be used here (not eligible)"}
	case "subscription_sharing_usage_limit_exceeded":
		return &Error{Kind: ErrUsageLimit, Status: status, Message: "the ChatGPT plan's usage limit was reached; see https://chatgpt.com/settings/usage"}
	case "subscription_sharing_usage_unavailable", "subscription_sharing_user_unavailable":
		return &Error{Kind: ErrOverloaded, Status: status, Message: "ChatGPT plan usage is temporarily unavailable", Retryable: true}
	case "subscription_sharing_unsupported_capability":
		return &Error{Kind: ErrBadRequest, Status: status, Message: "the ChatGPT plan does not support part of this request: " + msg}
	case "subscription_sharing_invalid_user":
		return &Error{Kind: ErrAuth, Status: status, Message: "the ChatGPT account was not accepted"}
	case "invalid_api_key":
		return &Error{Kind: ErrAuth, Status: status, Message: "the API key was rejected"}
	case "insufficient_quota":
		return &Error{Kind: ErrRateLimit, Status: status, Message: "the API account has no quota left: " + msg}
	}
	kind, retry := kindForStatus(status)
	if status == 0 {
		kind, retry = ErrProtocol, false
		if strings.Contains(code, "rate_limit") {
			kind, retry = ErrRateLimit, true
		} else if strings.Contains(code, "server_error") || strings.Contains(code, "overloaded") {
			kind, retry = ErrOverloaded, true
		}
	}
	if kind == ErrAuth {
		if plan {
			msg = "the ChatGPT sign-in was not accepted (" + msg + ")"
		} else {
			msg = "the API key was rejected (" + msg + ")"
		}
	}
	return &Error{Kind: kind, Status: status, Message: msg, Retryable: retry}
}

// Retry runs f with bounded backoff for retryable provider errors.
func Retry(ctx context.Context, attempts int, f func() error) error {
	var err error
	delay := time.Second
	for i := 0; i < attempts; i++ {
		err = f()
		var e *Error
		if err == nil || !errors.As(err, &e) || !e.Retryable || i == attempts-1 {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(delay):
		}
		delay *= 2
	}
	return err
}
