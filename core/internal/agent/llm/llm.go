// Package llm is the provider-independent interface the agent uses to talk
// to language models, with implementations for Anthropic, OpenAI (API key or
// ChatGPT plan) and a scripted mock for tests.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

// ToolSpec describes a tool the model may call. Properties is the JSON schema
// "properties" object.
type ToolSpec struct {
	Name        string
	Description string
	Properties  map[string]any
	Required    []string
}

// ToolCall is a model's request to run a tool.
type ToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// ToolResult answers a ToolCall.
type ToolResult struct {
	CallID  string `json:"callId"`
	Content string `json:"content"`
	IsError bool   `json:"isError,omitempty"`
}

// Message is the provider-neutral history: what is stored and what a new
// thread is built from.
type Message struct {
	Role        string       `json:"role"` // "user" | "assistant"
	Text        string       `json:"text,omitempty"`
	ToolCalls   []ToolCall   `json:"toolCalls,omitempty"`
	ToolResults []ToolResult `json:"toolResults,omitempty"`
}

// Turn is the next user turn: new text, tool results, or both.
type Turn struct {
	Text    string
	Results []ToolResult
}

// Options are fixed for a thread.
type Options struct {
	System    string
	Tools     []ToolSpec
	MaxTokens int
	Effort    string // provider-specific level, "" = provider default
}

// Usage counts tokens for one reply.
type Usage struct {
	InputTokens  int64 `json:"inputTokens"`
	OutputTokens int64 `json:"outputTokens"`
	CachedTokens int64 `json:"cachedTokens,omitempty"`
}

// Stop reasons.
const (
	StopEnd       = "end"
	StopToolUse   = "tool_use"
	StopMaxTokens = "max_tokens"
	StopRefusal   = "refusal"
)

// Reply is one model response.
type Reply struct {
	Text      string
	ToolCalls []ToolCall
	Stop      string
	Usage     Usage
}

// Thread holds one conversation in the provider's native format. Send only
// appends to it, so provider state (thinking, reasoning items) carries over.
// If Send fails, the thread is left as before the call.
type Thread interface {
	Send(ctx context.Context, t Turn, onText func(string)) (*Reply, error)
}

// Model is a selectable model.
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Provider creates threads.
type Provider interface {
	ID() string
	Models(ctx context.Context) ([]Model, error)
	NewThread(model string, history []Message, o Options) Thread
}

// Error kinds.
const (
	ErrAuth        = "auth"         // credentials rejected or missing
	ErrPermission  = "permission"   // not allowed (plan, region, policy)
	ErrRateLimit   = "rate_limit"   // too many requests or usage limit
	ErrOverloaded  = "overloaded"   // provider busy or unavailable
	ErrBadRequest  = "bad_request"  // the request was invalid
	ErrNetwork     = "network"      // could not reach the provider
	ErrUnavailable = "unavailable"  // provider not configured
	ErrCanceled    = "canceled"     // context canceled
	ErrProtocol    = "protocol"     // malformed response
	ErrUsageLimit  = "usage_limit"  // ChatGPT plan usage limit
	ErrNotEligible = "not_eligible" // ChatGPT plan not eligible
)

// Error is a classified provider error. Message never contains credentials.
type Error struct {
	Kind      string
	Status    int
	Message   string
	Retryable bool
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s (HTTP %d): %s", e.Kind, e.Status, e.Message)
	}
	return e.Kind + ": " + e.Message
}

// Kind returns the error kind of err, or "".
func Kind(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	if errors.Is(err, context.Canceled) {
		return ErrCanceled
	}
	return ""
}

// kindForStatus maps an HTTP status to an error kind.
func kindForStatus(status int) (string, bool) {
	switch {
	case status == 401:
		return ErrAuth, false
	case status == 403:
		return ErrPermission, false
	case status == 429:
		return ErrRateLimit, true
	case status == 529 || status == 503 || status >= 500:
		return ErrOverloaded, true
	case status >= 400:
		return ErrBadRequest, false
	}
	return ErrProtocol, false
}

func httpStatusText(status int) string {
	if t := http.StatusText(status); t != "" {
		return t
	}
	return "error"
}
