package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"sort"
	"strings"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// DefaultAnthropicModel is used when no model is chosen.
const DefaultAnthropicModel = "claude-opus-5-5"

// Anthropic talks to the Claude API with an API key from the Claude Console.
type Anthropic struct {
	client anthropic.Client
}

// AnthropicConfig configures the provider. BaseURL is for tests.
type AnthropicConfig struct {
	APIKey  string
	BaseURL string
}

// NewAnthropic creates the provider. It ignores ANTHROPIC_* environment
// variables and profile files: only the key Termvim was given is used.
func NewAnthropic(c AnthropicConfig) *Anthropic {
	opts := []option.RequestOption{
		option.WithoutEnvironmentDefaults(),
		option.WithAPIKey(c.APIKey),
		option.WithMaxRetries(2),
	}
	if c.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(c.BaseURL))
	}
	return &Anthropic{client: anthropic.NewClient(opts...)}
}

func (a *Anthropic) ID() string { return "anthropic" }

// Models lists the models the key can use, newest first.
func (a *Anthropic) Models(ctx context.Context) ([]Model, error) {
	pager := a.client.Models.ListAutoPaging(ctx, anthropic.ModelListParams{})
	var out []Model
	for pager.Next() {
		m := pager.Current()
		out = append(out, Model{ID: m.ID, Name: m.DisplayName})
	}
	if err := pager.Err(); err != nil {
		return nil, anthropicError(err)
	}
	return out, nil
}

// NewThread starts a conversation from neutral history.
func (a *Anthropic) NewThread(model string, history []Message, o Options) Thread {
	if model == "" {
		model = DefaultAnthropicModel
	}
	t := &anthropicThread{p: a, model: model, o: o}
	for _, m := range history {
		if p, ok := anthropicMessage(m); ok {
			t.msgs = append(t.msgs, p)
		}
	}
	tools := make([]anthropic.BetaToolUnionParam, 0, len(o.Tools))
	names := make([]string, 0, len(o.Tools))
	byName := map[string]ToolSpec{}
	for _, s := range o.Tools {
		names = append(names, s.Name)
		byName[s.Name] = s
	}
	sort.Strings(names) // a deterministic tool list keeps the prompt cache valid
	for _, n := range names {
		s := byName[n]
		tools = append(tools, anthropic.BetaToolUnionParam{OfTool: &anthropic.BetaToolParam{
			Name:        s.Name,
			Description: anthropic.String(s.Description),
			InputSchema: anthropic.BetaToolInputSchemaParam{
				Properties:  s.Properties,
				Required:    s.Required,
				ExtraFields: map[string]any{"additionalProperties": false},
			},
			// Streamed requests with client tools: stream inputs as they are
			// generated. The agent validates every input before running it.
			EagerInputStreaming: anthropic.Bool(true),
		}})
	}
	t.tools = tools
	return t
}

func anthropicMessage(m Message) (anthropic.BetaMessageParam, bool) {
	var blocks []anthropic.BetaContentBlockParamUnion
	switch m.Role {
	case "user":
		for _, r := range m.ToolResults {
			blocks = append(blocks, anthropic.NewBetaToolResultBlock(r.CallID, r.Content, r.IsError))
		}
		if m.Text != "" {
			blocks = append(blocks, anthropic.NewBetaTextBlock(m.Text))
		}
		if len(blocks) == 0 {
			return anthropic.BetaMessageParam{}, false
		}
		return anthropic.NewBetaUserMessage(blocks...), true
	case "assistant":
		if m.Text != "" {
			blocks = append(blocks, anthropic.NewBetaTextBlock(m.Text))
		}
		for _, c := range m.ToolCalls {
			var in any = map[string]any{}
			if len(c.Input) > 0 {
				_ = json.Unmarshal(c.Input, &in)
			}
			blocks = append(blocks, anthropic.NewBetaToolUseBlock(c.ID, in, c.Name))
		}
		if len(blocks) == 0 {
			return anthropic.BetaMessageParam{}, false
		}
		return anthropic.BetaMessageParam{OfAssistant: &anthropic.BetaAssistantMessageParam{Content: blocks}}, true
	}
	return anthropic.BetaMessageParam{}, false
}

type anthropicThread struct {
	p     *Anthropic
	model string
	o     Options
	tools []anthropic.BetaToolUnionParam
	msgs  []anthropic.BetaMessageParam
}

func (t *anthropicThread) Send(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
	user, ok := anthropicMessage(Message{Role: "user", Text: turn.Text, ToolResults: turn.Results})
	if !ok {
		return nil, &Error{Kind: ErrBadRequest, Message: "empty turn"}
	}
	msgs := append(t.msgs[:len(t.msgs):len(t.msgs)], user)
	maxTokens := int64(t.o.MaxTokens)
	if maxTokens <= 0 {
		maxTokens = 32000
	}
	params := anthropic.BetaMessageNewParams{
		Model:     anthropic.Model(t.model),
		MaxTokens: maxTokens,
		Messages:  msgs,
		Tools:     t.tools,
		Thinking: anthropic.BetaThinkingConfigParamUnion{
			OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{},
		},
		// Cache the stable prefix (tools, system, earlier turns).
		CacheControl: anthropic.BetaCacheControlEphemeralParam{},
		// A policy refusal is re-served by a fallback model inside the call.
		Fallbacks: anthropic.BetaFallbacksParamOfDefault(),
		Betas:     []anthropic.AnthropicBeta{anthropic.AnthropicBetaServerSideFallback2026_07_01},
	}
	if t.o.System != "" {
		params.System = []anthropic.BetaTextBlockParam{{Text: t.o.System}}
	}
	if t.o.Effort != "" {
		params.OutputConfig = anthropic.BetaOutputConfigParam{Effort: anthropic.BetaOutputConfigEffort(t.o.Effort)}
	}
	stream := t.p.client.Beta.Messages.NewStreaming(ctx, params)
	defer stream.Close()
	var msg anthropic.BetaMessage
	for stream.Next() {
		ev := stream.Current()
		if err := msg.Accumulate(ev); err != nil {
			return nil, &Error{Kind: ErrProtocol, Message: "could not read the response stream"}
		}
		if d, ok := ev.AsAny().(anthropic.BetaRawContentBlockDeltaEvent); ok {
			if td, ok := d.Delta.AsAny().(anthropic.BetaTextDelta); ok && onText != nil {
				onText(td.Text)
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, anthropicError(err)
	}
	r := &Reply{Usage: Usage{
		InputTokens:  msg.Usage.InputTokens + msg.Usage.CacheCreationInputTokens + msg.Usage.CacheReadInputTokens,
		OutputTokens: msg.Usage.OutputTokens,
		CachedTokens: msg.Usage.CacheReadInputTokens,
	}}
	var text []string
	for _, b := range msg.Content {
		switch v := b.AsAny().(type) {
		case anthropic.BetaTextBlock:
			text = append(text, v.Text)
		case anthropic.BetaToolUseBlock:
			raw := json.RawMessage(v.JSON.Input.Raw())
			if !json.Valid(raw) {
				raw = json.RawMessage(`{"INVALID_JSON":` + mustJSON(v.JSON.Input.Raw()) + `}`)
			}
			r.ToolCalls = append(r.ToolCalls, ToolCall{ID: v.ID, Name: v.Name, Input: raw})
		}
	}
	r.Text = strings.Join(text, "")
	switch msg.StopReason {
	case anthropic.BetaStopReasonToolUse:
		r.Stop = StopToolUse
	case anthropic.BetaStopReasonMaxTokens:
		r.Stop = StopMaxTokens
	case anthropic.BetaStopReasonRefusal:
		r.Stop = StopRefusal
	default:
		r.Stop = StopEnd
	}
	// Append the response unchanged (thinking blocks included).
	t.msgs = append(msgs, msg.ToParam())
	return r, nil
}

func mustJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func anthropicError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &Error{Kind: ErrCanceled, Message: "request canceled"}
	}
	var ae *anthropic.Error
	if errors.As(err, &ae) {
		kind, retry := kindForStatus(ae.StatusCode)
		msg := ae.Message
		if msg == "" {
			msg = httpStatusText(ae.StatusCode)
		}
		if ae.StatusCode == 401 {
			msg = "the API key was rejected (" + msg + ")"
		}
		return &Error{Kind: kind, Status: ae.StatusCode, Message: msg, Retryable: retry}
	}
	var ue *url.Error
	var ne net.Error
	if errors.As(err, &ue) || errors.As(err, &ne) {
		return &Error{Kind: ErrNetwork, Message: "could not reach the Claude API", Retryable: true}
	}
	return &Error{Kind: ErrProtocol, Message: "unexpected response from the Claude API"}
}
