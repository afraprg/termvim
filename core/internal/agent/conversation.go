package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"sync"
	"time"

	"termvim/core/internal/agent/llm"
	"termvim/core/internal/protocol"
	"termvim/core/internal/session"
)

// Agent states.
const (
	StateIdle              = "idle"
	StatePlanning          = "planning"
	StateInspecting        = "inspecting"
	StateAwaitingUserInput = "awaiting_user_input"
	StateAwaitingApproval  = "awaiting_approval"
	StateExecuting         = "executing"
	StateAnalyzing         = "analyzing"
	StateVerifying         = "verifying"
	StateCompleted         = "completed"
	StateFailed            = "failed"
	StateCancelled         = "cancelled"
)

// Item kinds.
const (
	KindUser      = "user"
	KindAssistant = "assistant"
	KindCommand   = "command"
	KindQuestion  = "question"
	KindApproval  = "approval"
	KindPlan      = "plan"
	KindResult    = "result"
	KindNotice    = "notice"
	KindError     = "error"
)

// Item is one entry in a conversation's timeline.
type Item struct {
	ID        string        `json:"id"`
	Kind      string        `json:"kind"`
	TS        int64         `json:"ts"` // unix milliseconds
	Run       int           `json:"run"`
	Text      string        `json:"text,omitempty"`
	Streaming bool          `json:"streaming,omitempty"`
	Command   *CommandItem  `json:"command,omitempty"`
	Question  *QuestionItem `json:"question,omitempty"`
	Approval  *ApprovalItem `json:"approval,omitempty"`
	Plan      []PlanStep    `json:"plan,omitempty"`
	Result    *ResultItem   `json:"result,omitempty"`
}

// Command statuses.
const (
	CmdPending   = "pending"   // waiting for approval
	CmdRunning   = "running"   // written to the terminal
	CmdDone      = "done"      // finished (any exit code)
	CmdDenied    = "denied"    // the user denied it
	CmdRefused   = "refused"   // the terminal could not run it (busy, no integration…)
	CmdCancelled = "cancelled" // the run was stopped
	CmdTimedOut  = "timed_out" // interrupted after the timeout
)

// CommandItem is a command the agent wants to run or ran.
type CommandItem struct {
	Command     string              `json:"command"`
	Purpose     string              `json:"purpose,omitempty"`
	Phase       string              `json:"phase"`
	Risk        string              `json:"risk"`
	Sensitive   bool                `json:"sensitive,omitempty"`
	Remote      bool                `json:"remote,omitempty"`
	Reasons     []string            `json:"reasons,omitempty"`
	Context     session.ExecContext `json:"context"`
	Cwd         string              `json:"cwd,omitempty"`
	Status      string              `json:"status"`
	ApprovedBy  string              `json:"approvedBy,omitempty"` // policy | once | conversation
	ExitCode    *int                `json:"exitCode,omitempty"`
	DurationMS  int64               `json:"durationMs,omitempty"`
	Output      string              `json:"output,omitempty"` // ANSI-free, redacted, bounded
	Truncated   bool                `json:"truncated,omitempty"`
	Redactions  int                 `json:"redactions,omitempty"`
	Interrupted bool                `json:"interrupted,omitempty"`
	CwdAfter    string              `json:"cwdAfter,omitempty"`
	Error       string              `json:"error,omitempty"`
	Timeout     int                 `json:"timeoutSec,omitempty"`
}

// Option is a choice in a question.
type Option struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Answer is the user's reply to a question.
type Answer struct {
	Choices []string `json:"choices,omitempty"`
	Text    string   `json:"text,omitempty"`
	By      string   `json:"by,omitempty"` // "desktop" or a device name
}

// QuestionItem is a clarification question.
type QuestionItem struct {
	Question    string   `json:"question"`
	Mode        string   `json:"mode"` // single | multiple | text
	Options     []Option `json:"options,omitempty"`
	Recommended string   `json:"recommended,omitempty"`
	AllowCustom bool     `json:"allowCustom"`
	Status      string   `json:"status"` // open | answered | dismissed | cancelled
	Answer      *Answer  `json:"answer,omitempty"`
}

// ApprovalItem asks the user to approve a command or another action.
type ApprovalItem struct {
	CommandItem       string `json:"commandItem,omitempty"` // item id of the command
	Action            string `json:"action"`
	Reason            string `json:"reason,omitempty"`
	Risk              string `json:"risk"`
	Sensitive         bool   `json:"sensitive,omitempty"`
	AllowConversation bool   `json:"allowConversation"` // "allow for this conversation" may be offered
	DesktopOnly       bool   `json:"desktopOnly"`       // remote devices may not approve it
	Status            string `json:"status"`            // open | approved | denied | expired | cancelled
	Decision          string `json:"decision,omitempty"`
	By                string `json:"by,omitempty"`
	ExpiresAt         int64  `json:"expiresAt"` // unix milliseconds
}

// PlanStep is one step of the plan checklist.
type PlanStep struct {
	Title  string `json:"title"`
	Status string `json:"status"` // pending | in_progress | done | skipped | failed
}

// Check is one verification claimed by the model.
type Check struct {
	Description string `json:"description"`
	CommandID   string `json:"commandId,omitempty"`
	Passed      bool   `json:"passed"`
	Evidence    string `json:"evidence,omitempty"`
	Valid       bool   `json:"valid"` // cites a finished command of this conversation
}

// ResultItem is the run's final report.
type ResultItem struct {
	Outcome    string  `json:"outcome"` // success | verified | partial | failed | cancelled | unverified
	Claimed    string  `json:"claimed,omitempty"`
	Summary    string  `json:"summary"`
	Checks     []Check `json:"checks,omitempty"`
	Downgraded string  `json:"downgraded,omitempty"` // why the claimed outcome was lowered
}

// Snapshot is the full state of a conversation, as returned by ai.get.
type Snapshot struct {
	Session  string    `json:"session"`
	Seq      uint64    `json:"seq"`
	State    string    `json:"state"`
	Busy     bool      `json:"busy"`
	Run      int       `json:"run"`
	Mode     string    `json:"mode"`
	Provider string    `json:"provider"`
	Model    string    `json:"model"`
	Override Override  `json:"override"`
	Items    []Item    `json:"items"`
	Usage    llm.Usage `json:"usage"`
}

// Override holds a conversation's own settings ("" = use the default).
type Override struct {
	Mode     string `json:"mode,omitempty"`
	Provider string `json:"provider,omitempty"`
	Model    string `json:"model,omitempty"`
}

const maxItems = 400

// conversation is the agent state of one terminal session.
type conversation struct {
	a  *Agent
	id string // terminal session id

	mu       sync.Mutex
	seq      uint64
	state    string
	run      int
	items    []*Item
	byID     map[string]*Item
	history  []llm.Message
	pending  []llm.ToolResult // results owed to the model (after a stop or report_result)
	override Override
	usage    llm.Usage
	allowed  map[string]bool // conversation-scope approvals: command|context|cwd

	// Run state.
	cancel   context.CancelFunc
	done     chan struct{}
	thread   llm.Thread
	threadOf string // provider/model the thread was made for
	waiters  map[string]chan decision
	planItem string
	updated  time.Time
}

type decision struct {
	approve      string // once | conversation | deny
	choices      []string
	text         string
	dismissed    bool
	by           string
	reason       string
	allowedScope bool
}

func newID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + hex.EncodeToString(b[:])
}

func nowMS() int64 { return time.Now().UnixMilli() }

// emitLocked sends an event with the next sequence number. c.mu is held, so
// events leave in sequence order.
func (c *conversation) emitLocked(name string, data map[string]any) {
	c.seq++
	if data == nil {
		data = map[string]any{}
	}
	data["session"] = c.id
	data["seq"] = c.seq
	c.updated = time.Now()
	if c.a.emit != nil {
		c.a.emit(protocol.NewEvent(name, data), c.id)
	}
}

func (c *conversation) setStateLocked(s string) {
	if c.state == s {
		return
	}
	c.state = s
	c.emitLocked("agent.state", map[string]any{"state": s})
}

func (c *conversation) setState(s string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setStateLocked(s)
}

func cloneItem(it *Item) Item {
	cp := *it
	if it.Command != nil {
		x := *it.Command
		cp.Command = &x
	}
	if it.Question != nil {
		x := *it.Question
		x.Options = append([]Option(nil), it.Question.Options...)
		if it.Question.Answer != nil {
			a := *it.Question.Answer
			x.Answer = &a
		}
		cp.Question = &x
	}
	if it.Approval != nil {
		x := *it.Approval
		cp.Approval = &x
	}
	if it.Result != nil {
		x := *it.Result
		x.Checks = append([]Check(nil), it.Result.Checks...)
		cp.Result = &x
	}
	cp.Plan = append([]PlanStep(nil), it.Plan...)
	return cp
}

// addLocked appends an item and announces it with the given event.
func (c *conversation) addLocked(it *Item, event string) *Item {
	if it.ID == "" {
		it.ID = newID("i")
	}
	it.TS = nowMS()
	it.Run = c.run
	c.items = append(c.items, it)
	c.byID[it.ID] = it
	if len(c.items) > maxItems {
		drop := c.items[:len(c.items)-maxItems]
		for _, d := range drop {
			delete(c.byID, d.ID)
		}
		c.items = append([]*Item(nil), c.items[len(c.items)-maxItems:]...)
	}
	if event == "" {
		event = "agent.item"
	}
	c.emitLocked(event, map[string]any{"item": cloneItem(it)})
	return it
}

// updateLocked announces a changed item.
func (c *conversation) updateLocked(it *Item, event string) {
	if event == "" {
		event = "agent.item"
	}
	c.emitLocked(event, map[string]any{"item": cloneItem(it)})
}

func (c *conversation) snapshotLocked() Snapshot {
	s := Snapshot{
		Session: c.id, Seq: c.seq, State: c.state, Busy: c.cancel != nil, Run: c.run,
		Override: c.override, Usage: c.usage,
	}
	s.Mode = c.a.modeFor(c.override)
	s.Provider, s.Model = c.a.providerFor(c.override)
	s.Items = make([]Item, 0, len(c.items))
	for _, it := range c.items {
		s.Items = append(s.Items, cloneItem(it))
	}
	return s
}

// stored is the persisted form of a conversation.
type stored struct {
	Version  int              `json:"v"`
	Items    []*Item          `json:"items"`
	History  []llm.Message    `json:"history"`
	Pending  []llm.ToolResult `json:"pending,omitempty"`
	Override Override         `json:"override"`
	Usage    llm.Usage        `json:"usage"`
	Run      int              `json:"run"`
	Seq      uint64           `json:"seq"`
}

func (c *conversation) encodeLocked() ([]byte, error) {
	// Everything written to disk is redacted, including the user's and the
	// model's own text (a command line can carry a token).
	red := func(s string) string { t, _ := redactText(s); return t }
	items := make([]*Item, 0, len(c.items))
	for _, it := range c.items {
		cp := cloneItem(it)
		cp.Streaming = false
		cp.Text = red(cp.Text)
		if cp.Command != nil {
			cp.Command.Command = red(cp.Command.Command)
			cp.Command.Purpose = red(cp.Command.Purpose)
		}
		if cp.Approval != nil {
			cp.Approval.Action = red(cp.Approval.Action)
		}
		if cp.Question != nil && cp.Question.Answer != nil {
			cp.Question.Answer.Text = red(cp.Question.Answer.Text)
		}
		items = append(items, &cp)
	}
	history := make([]llm.Message, 0, len(c.history))
	for _, m := range c.history {
		m.Text = red(m.Text)
		calls := make([]llm.ToolCall, 0, len(m.ToolCalls))
		for _, tc := range m.ToolCalls {
			if r := red(string(tc.Input)); r != string(tc.Input) {
				// Keep valid JSON: re-encode the redacted strings.
				var v any
				if json.Unmarshal(tc.Input, &v) == nil {
					b, _ := json.Marshal(redactValue(v))
					tc.Input = b
				}
			}
			calls = append(calls, tc)
		}
		m.ToolCalls = calls
		results := make([]llm.ToolResult, 0, len(m.ToolResults))
		for _, r := range m.ToolResults {
			r.Content = red(r.Content)
			results = append(results, r)
		}
		m.ToolResults = results
		history = append(history, m)
	}
	pending := make([]llm.ToolResult, 0, len(c.pending))
	for _, r := range c.pending {
		r.Content = red(r.Content)
		pending = append(pending, r)
	}
	return json.Marshal(stored{Version: 1, Items: items, History: history, Pending: pending,
		Override: c.override, Usage: c.usage, Run: c.run, Seq: c.seq})
}

func (c *conversation) decode(b []byte) error {
	var s stored
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	c.items = s.Items
	for _, it := range c.items {
		c.byID[it.ID] = it
		// Anything left open by a crash is closed.
		if it.Question != nil && it.Question.Status == "open" {
			it.Question.Status = "cancelled"
		}
		if it.Approval != nil && it.Approval.Status == "open" {
			it.Approval.Status = "cancelled"
		}
		if it.Command != nil && (it.Command.Status == CmdPending || it.Command.Status == CmdRunning) {
			it.Command.Status = CmdCancelled
		}
	}
	c.history = s.History
	c.pending = s.Pending
	c.override = s.Override
	c.usage = s.Usage
	c.run = s.Run
	c.seq = s.Seq
	return nil
}

// save persists the conversation unless retention is 0 (memory only).
func (c *conversation) save() {
	if c.a.store == nil || c.a.Settings().RetentionDays == 0 {
		return
	}
	c.mu.Lock()
	b, err := c.encodeLocked()
	c.mu.Unlock()
	if err == nil {
		_ = c.a.store.SaveConversation(c.id, b)
	}
}

// redactValue redacts every string in a decoded JSON value.
func redactValue(v any) any {
	switch x := v.(type) {
	case string:
		t, _ := redactText(x)
		return t
	case map[string]any:
		for k, e := range x {
			x[k] = redactValue(e)
		}
	case []any:
		for i, e := range x {
			x[i] = redactValue(e)
		}
	}
	return v
}
