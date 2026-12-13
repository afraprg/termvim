package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"termvim/core/internal/agent/llm"
	"termvim/core/internal/agent/policy"
	"termvim/core/internal/session"
)

var errExpired = errors.New("expired")

// runState is one run: from a user message to a result.
type runState struct {
	a       *Agent
	c       *conversation
	ctx     context.Context
	start   time.Time
	waited  time.Duration
	calls   int
	turns   int
	changed bool // a change-phase command ran
	result  *ResultItem
	nudged  bool
	cutoffs int
	model   string
	pid     string
}

func (a *Agent) runLoop(ctx context.Context, c *conversation, text, pid, model string) {
	r := &runState{a: a, c: c, ctx: ctx, start: time.Now(), pid: pid, model: model}
	final, errMsg := r.loop(text)
	r.finish(final, errMsg)
}

// finish closes the run: open requests are cancelled and the final state
// and event are announced.
func (r *runState) finish(final, errMsg string) {
	c := r.c
	c.mu.Lock()
	for id, ch := range c.waiters {
		close(ch)
		delete(c.waiters, id)
	}
	for _, it := range c.items {
		if it.Run != c.run {
			continue
		}
		changed := false
		if it.Question != nil && it.Question.Status == "open" {
			it.Question.Status = "cancelled"
			changed = true
		}
		if it.Approval != nil && it.Approval.Status == "open" {
			it.Approval.Status = "cancelled"
			changed = true
		}
		if it.Command != nil && (it.Command.Status == CmdPending || it.Command.Status == CmdRunning) {
			it.Command.Status = CmdCancelled
			changed = true
		}
		if it.Streaming {
			it.Streaming = false
			changed = true
		}
		if changed {
			c.updateLocked(it, "")
		}
	}
	if errMsg != "" {
		c.addLocked(&Item{Kind: KindError, Text: errMsg}, "")
	}
	switch final {
	case StateCancelled:
		res := &Item{Kind: KindResult, Result: &ResultItem{Outcome: "cancelled", Summary: "Stopped."}}
		c.addLocked(res, "")
		c.setStateLocked(StateCancelled)
		c.emitLocked("agent.cancelled", map[string]any{"run": c.run})
	case StateFailed:
		c.setStateLocked(StateFailed)
		c.emitLocked("agent.failed", map[string]any{"run": c.run, "error": errMsg})
	default:
		c.setStateLocked(StateCompleted)
		data := map[string]any{"run": c.run}
		if r.result != nil {
			data["outcome"] = r.result.Outcome
		}
		c.emitLocked("agent.completed", data)
	}
	c.cancel = nil
	c.emitLocked("agent.idle", map[string]any{"run": c.run})
	c.mu.Unlock()
	c.save()
}

func (r *runState) active() time.Duration { return time.Since(r.start) - r.waited }

func (r *runState) loop(text string) (string, string) {
	c, a := r.c, r.a
	p := a.provider(r.pid)
	if p == nil {
		return StateFailed, "The AI provider was disconnected."
	}
	if err := r.maybeCompact(p); err != nil {
		if r.ctx.Err() != nil {
			return StateCancelled, ""
		}
		return StateFailed, "Could not summarize the earlier conversation: " + err.Error()
	}
	c.mu.Lock()
	key := r.pid + "/" + r.model
	if c.thread == nil || c.threadOf != key {
		c.thread = p.NewThread(r.model, c.history, r.options())
		c.threadOf = key
	}
	thread := c.thread
	turn := llm.Turn{Text: r.contextBlock() + "\n\n" + text, Results: c.pending}
	c.mu.Unlock()

	for {
		if r.ctx.Err() != nil {
			return StateCancelled, ""
		}
		if r.turns >= a.limits.Turns {
			return StateFailed, fmt.Sprintf("Stopped: the run reached its limit of %d model turns.", a.limits.Turns)
		}
		if r.active() > a.limits.Duration {
			return StateFailed, fmt.Sprintf("Stopped: the run reached its time limit of %s.", a.limits.Duration)
		}
		r.turns++
		if r.turns > 1 {
			c.setState(StateAnalyzing)
		}
		reply, err := r.send(thread, turn)
		if err != nil {
			if r.ctx.Err() != nil {
				c.mu.Lock()
				c.pending = turn.Results
				c.mu.Unlock()
				return StateCancelled, ""
			}
			c.mu.Lock()
			c.pending = turn.Results
			c.mu.Unlock()
			a.setProviderError(r.pid, err)
			return StateFailed, "The AI provider returned an error: " + providerErr(err).Message
		}
		c.save()
		if len(reply.ToolCalls) == 0 {
			switch reply.Stop {
			case llm.StopRefusal:
				return StateFailed, "The model declined this request."
			case llm.StopMaxTokens:
				if r.cutoffs < 2 {
					r.cutoffs++
					turn = llm.Turn{Text: "(Termvim) Your reply was cut off at the output limit. Continue where you stopped, more briefly."}
					continue
				}
				return StateFailed, "The model's replies kept exceeding the output limit."
			}
			if r.changed && !r.nudged {
				// Changes were made but no result was reported: ask once.
				r.nudged = true
				turn = llm.Turn{Text: "(Termvim) You made changes but did not call report_result. Verify the result if you have not, then call report_result."}
				continue
			}
			if r.changed {
				r.addResult(&ResultItem{Outcome: "unverified", Summary: "The assistant stopped without reporting whether the goal was reached."})
			}
			return StateCompleted, ""
		}
		results, done, limitMsg := r.runTools(reply.ToolCalls)
		if done || limitMsg != "" || r.ctx.Err() != nil {
			c.mu.Lock()
			c.pending = results
			c.mu.Unlock()
			if r.ctx.Err() != nil {
				return StateCancelled, ""
			}
			if limitMsg != "" {
				return StateFailed, limitMsg
			}
			if r.result != nil && r.result.Outcome == "failed" {
				return StateFailed, ""
			}
			return StateCompleted, ""
		}
		turn = llm.Turn{Results: results}
	}
}

func (r *runState) options() llm.Options {
	o := llm.Options{System: systemPrompt, Tools: toolSpecs, MaxTokens: 32000}
	if r.pid == "anthropic" {
		o.Effort = r.a.Settings().Effort
	}
	return o
}

// send streams one model turn into an assistant item and records history.
func (r *runState) send(thread llm.Thread, turn llm.Turn) (*llm.Reply, error) {
	c := r.c
	var item *Item
	var buf strings.Builder
	var full strings.Builder
	last := time.Now()
	flush := func() {
		if buf.Len() == 0 {
			return
		}
		c.mu.Lock()
		if item == nil {
			item = c.addLocked(&Item{Kind: KindAssistant, Streaming: true}, "")
		}
		item.Text = full.String()
		c.emitLocked("agent.message.delta", map[string]any{"itemId": item.ID, "delta": buf.String()})
		c.mu.Unlock()
		buf.Reset()
		last = time.Now()
	}
	onText := func(s string) {
		buf.WriteString(s)
		full.WriteString(s)
		if time.Since(last) > 60*time.Millisecond || buf.Len() > 2048 {
			flush()
		}
	}
	var reply *llm.Reply
	err := llm.Retry(r.ctx, 2, func() error {
		if full.Len() > 0 {
			// A retry restarts the reply.
			buf.Reset()
			full.Reset()
			c.mu.Lock()
			if item != nil {
				item.Text = ""
				c.updateLocked(item, "")
			}
			c.mu.Unlock()
		}
		var err error
		reply, err = thread.Send(r.ctx, turn, onText)
		return err
	})
	flush()
	c.mu.Lock()
	defer c.mu.Unlock()
	if item != nil {
		item.Streaming = false
		if err == nil {
			item.Text = strings.TrimSpace(reply.Text)
		}
		c.updateLocked(item, "")
	} else if err == nil && strings.TrimSpace(reply.Text) != "" {
		c.addLocked(&Item{Kind: KindAssistant, Text: strings.TrimSpace(reply.Text)}, "")
	}
	if err != nil {
		return nil, err
	}
	c.history = append(c.history,
		llm.Message{Role: "user", Text: turn.Text, ToolResults: turn.Results},
		llm.Message{Role: "assistant", Text: reply.Text, ToolCalls: reply.ToolCalls})
	c.pending = nil
	c.usage.InputTokens += reply.Usage.InputTokens
	c.usage.OutputTokens += reply.Usage.OutputTokens
	c.usage.CachedTokens += reply.Usage.CachedTokens
	c.emitLocked("agent.usage", map[string]any{"usage": c.usage})
	return reply, nil
}

// runTools executes the calls in order.
func (r *runState) runTools(calls []llm.ToolCall) ([]llm.ToolResult, bool, string) {
	var out []llm.ToolResult
	done := false
	limitMsg := ""
	for _, call := range calls {
		if done || limitMsg != "" || r.ctx.Err() != nil {
			out = append(out, llm.ToolResult{CallID: call.ID, Content: "Not run: the run ended before this call.", IsError: true})
			continue
		}
		r.calls++
		if r.calls > r.a.limits.ToolCalls {
			limitMsg = fmt.Sprintf("Stopped: the run reached its limit of %d tool calls.", r.a.limits.ToolCalls)
			out = append(out, llm.ToolResult{CallID: call.ID, Content: "Not run: tool call limit reached.", IsError: true})
			continue
		}
		content, isErr, finished := r.tool(call)
		out = append(out, llm.ToolResult{CallID: call.ID, Content: content, IsError: isErr})
		if finished {
			done = true
		}
	}
	return out, done, limitMsg
}

func errResult(err error) (string, bool, bool) { return "Error: " + err.Error(), true, false }

func (r *runState) tool(call llm.ToolCall) (string, bool, bool) {
	switch call.Name {
	case "execute_command":
		var in execInput
		if err := decode(call.Input, &in); err != nil {
			return errResult(err)
		}
		if err := in.validate(); err != nil {
			return errResult(err)
		}
		return r.execute(in)
	case "get_working_directory":
		st, err := r.a.term.Status(r.c.id)
		if err != nil {
			return errResult(errors.New("the terminal session is not running"))
		}
		cwd := st.Cwd
		if cwd == "" {
			cwd = "unknown"
		}
		return fence("terminal_context", "cwd: "+cwd), false, false
	case "get_shell_information":
		st, err := r.a.term.Status(r.c.id)
		if err != nil {
			return errResult(errors.New("the terminal session is not running"))
		}
		b, _ := json.MarshalIndent(map[string]any{
			"shell": st.Shell, "shell_integration": st.Integration, "os": osVersion(),
			"context": contextLabel(st.Context), "cwd": st.Cwd,
		}, "", "  ")
		return fence("terminal_context", string(b)), false, false
	case "get_terminal_status":
		st, err := r.a.term.Status(r.c.id)
		if err != nil {
			return errResult(errors.New("the terminal session is not running"))
		}
		b, _ := json.MarshalIndent(st, "", "  ")
		return fence("terminal_context", string(b)), false, false
	case "get_recent_output":
		var in linesInput
		if err := decode(call.Input, &in); err != nil {
			return errResult(err)
		}
		if in.Lines <= 0 {
			in.Lines = 50
		}
		if in.Lines > 200 {
			in.Lines = 200
		}
		txt, err := r.a.term.RecentText(r.c.id, in.Lines)
		if err != nil {
			return errResult(errors.New("the terminal session is not running"))
		}
		txt, n := redactText(txt)
		txt, _ = headTail(txt, 2<<10, r.a.limits.ModelOutput-2<<10)
		note := ""
		if n > 0 {
			note = fmt.Sprintf("(%d secrets redacted)\n", n)
		}
		return note + fence("recent_output", txt), false, false
	case "get_command_status":
		var in commandIDInput
		if err := decode(call.Input, &in); err != nil {
			return errResult(err)
		}
		r.c.mu.Lock()
		it := r.c.byID[in.CommandID]
		var cmd CommandItem
		if it != nil && it.Command != nil {
			cmd = *it.Command
		}
		r.c.mu.Unlock()
		if it == nil || it.Command == nil {
			return errResult(errors.New("no command with that command_id in this conversation"))
		}
		return r.describeCommand(in.CommandID, &cmd), false, false
	case "ask_user":
		var in askInput
		if err := decode(call.Input, &in); err != nil {
			return errResult(err)
		}
		q, err := in.toItem()
		if err != nil {
			return errResult(err)
		}
		return r.ask(q)
	case "request_approval":
		var in approvalInput
		if err := decode(call.Input, &in); err != nil {
			return errResult(err)
		}
		if err := checkText("action", in.Action, 1000, true); err != nil {
			return errResult(err)
		}
		if err := checkText("reason", in.Reason, 1000, false); err != nil {
			return errResult(err)
		}
		ap := &ApprovalItem{Action: in.Action, Reason: in.Reason, Risk: policy.Medium, Status: "open"}
		d, err := r.waitApproval(ap)
		if err != nil {
			return r.waitErr(err)
		}
		if d.approve == "deny" {
			return "The user denied this. Do not do it; choose another approach or stop and report.", false, false
		}
		return "The user approved.", false, false
	case "update_execution_plan":
		var in planInput
		if err := decode(call.Input, &in); err != nil {
			return errResult(err)
		}
		if err := in.validate(); err != nil {
			return errResult(err)
		}
		c := r.c
		c.mu.Lock()
		if it := c.byID[c.planItem]; it != nil && it.Run == c.run {
			it.Plan = in.Steps
			c.updateLocked(it, "agent.plan.updated")
		} else {
			it := c.addLocked(&Item{Kind: KindPlan, Plan: in.Steps}, "agent.plan.updated")
			c.planItem = it.ID
		}
		c.mu.Unlock()
		return "Plan updated.", false, false
	case "report_result":
		var in resultInput
		if err := decode(call.Input, &in); err != nil {
			return errResult(err)
		}
		if err := in.validate(); err != nil {
			return errResult(err)
		}
		res := r.checkResult(in)
		r.addResult(res)
		return "Result recorded: " + res.Outcome + ".", false, true
	}
	return errResult(fmt.Errorf("unknown tool %q", call.Name))
}

func (r *runState) addResult(res *ResultItem) {
	c := r.c
	c.mu.Lock()
	c.addLocked(&Item{Kind: KindResult, Result: res}, "agent.verification.updated")
	c.mu.Unlock()
	r.result = res
}

// checkResult validates the model's claimed outcome against what ran.
// "verified" needs at least one check citing a finished command, and every
// check must have passed.
func (r *runState) checkResult(in resultInput) *ResultItem {
	res := &ResultItem{Outcome: in.Outcome, Summary: in.Summary}
	valid, failed := 0, 0
	r.c.mu.Lock()
	for _, ch := range in.Checks {
		k := Check{Description: ch.Description, CommandID: ch.CommandID, Passed: ch.Passed, Evidence: ch.Evidence}
		if it := r.c.byID[ch.CommandID]; it != nil && it.Command != nil && it.Command.Status == CmdDone && it.Command.ExitCode != nil {
			k.Valid = true
			valid++
		}
		if !ch.Passed {
			failed++
		}
		res.Checks = append(res.Checks, k)
	}
	r.c.mu.Unlock()
	switch {
	case in.Outcome == "verified" && failed > 0:
		res.Claimed, res.Outcome = in.Outcome, "partial"
		res.Downgraded = "a verification check did not pass"
	case in.Outcome == "verified" && valid == 0:
		res.Claimed, res.Outcome = in.Outcome, "unverified"
		res.Downgraded = "no check cites a finished verification command"
	case in.Outcome == "success" && failed > 0:
		res.Claimed, res.Outcome = in.Outcome, "partial"
		res.Downgraded = "a check did not pass"
	}
	return res
}

func (r *runState) waitErr(err error) (string, bool, bool) {
	if errors.Is(err, errExpired) {
		return "The request expired without an answer. Do not proceed with that step; report what you have.", true, false
	}
	return "Not done: the run was stopped.", true, false
}

// wait blocks until the item is decided, the run stops, or ttl passes.
func (r *runState) wait(id string, ttl time.Duration) (decision, error) {
	ch := make(chan decision, 1)
	r.c.mu.Lock()
	r.c.waiters[id] = ch
	r.c.mu.Unlock()
	t0 := time.Now()
	defer func() { r.waited += time.Since(t0) }()
	var expire <-chan time.Time
	if ttl > 0 {
		t := time.NewTimer(ttl)
		defer t.Stop()
		expire = t.C
	}
	remove := func() {
		r.c.mu.Lock()
		delete(r.c.waiters, id)
		r.c.mu.Unlock()
	}
	select {
	case d, ok := <-ch:
		if !ok {
			return decision{}, context.Canceled
		}
		return d, nil
	case <-r.ctx.Done():
		remove()
		return decision{}, r.ctx.Err()
	case <-expire:
		remove()
		return decision{}, errExpired
	}
}

func (r *runState) ask(q *QuestionItem) (string, bool, bool) {
	c := r.c
	c.mu.Lock()
	it := c.addLocked(&Item{Kind: KindQuestion, Question: q}, "agent.question.requested")
	c.setStateLocked(StateAwaitingUserInput)
	c.mu.Unlock()
	d, err := r.wait(it.ID, 0)
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.setStateLocked(StateAnalyzing)
	if err != nil {
		q.Status = "cancelled"
		c.updateLocked(it, "")
		return r.waitErr(err)
	}
	if d.dismissed {
		q.Status = "dismissed"
		q.Answer = &Answer{By: d.by}
		c.updateLocked(it, "")
		return "The user dismissed the question without answering. Do not ask it again; continue only if a safe choice is obvious, otherwise stop and report.", false, false
	}
	q.Status = "answered"
	q.Answer = &Answer{Choices: d.choices, Text: d.text, By: d.by}
	c.updateLocked(it, "")
	var labels []string
	for _, id := range d.choices {
		for _, o := range q.Options {
			if o.ID == id {
				labels = append(labels, o.Label)
			}
		}
	}
	var sb strings.Builder
	if len(labels) > 0 {
		sb.WriteString("The user chose: " + strings.Join(labels, "; ") + "\n")
	}
	if d.text != "" {
		sb.WriteString("The user wrote: " + d.text + "\n")
	}
	return strings.TrimSpace(sb.String()), false, false
}

// waitApproval shows an approval card and waits for the decision.
func (r *runState) waitApproval(ap *ApprovalItem) (decision, error) {
	c := r.c
	ttl := r.a.limits.ApprovalTTL
	ap.ExpiresAt = time.Now().Add(ttl).UnixMilli()
	c.mu.Lock()
	it := c.addLocked(&Item{Kind: KindApproval, Approval: ap}, "agent.approval.requested")
	prev := c.state
	c.setStateLocked(StateAwaitingApproval)
	c.mu.Unlock()
	d, err := r.wait(it.ID, ttl)
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case errors.Is(err, errExpired):
		ap.Status = "expired"
	case err != nil:
		ap.Status = "cancelled"
	case d.approve == "deny":
		ap.Status, ap.Decision, ap.By = "denied", "deny", d.by
	default:
		ap.Status, ap.Decision, ap.By = "approved", d.approve, d.by
	}
	c.updateLocked(it, "")
	if prev != StateAwaitingApproval {
		c.setStateLocked(prev)
	}
	return d, err
}

func contextLabel(x session.ExecContext) string {
	if x.Kind == "nested" {
		return "nested (inside " + x.Program + ", not on this Mac)"
	}
	return x.Kind
}

func approvalKey(cmd string, x session.ExecContext, cwd string) string {
	return cmd + "\x00" + x.Kind + "\x00" + x.Program + "\x00" + cwd
}

func (r *runState) refuse(item *Item, msg string) (string, bool, bool) {
	c := r.c
	c.mu.Lock()
	item.Command.Status = CmdRefused
	item.Command.Error = msg
	if item.ID == "" {
		c.addLocked(item, "")
	} else {
		c.updateLocked(item, "")
	}
	c.mu.Unlock()
	return "Not run: " + msg, true, false
}

func (r *runState) execute(in execInput) (string, bool, bool) {
	a, c := r.a, r.c
	item := &Item{Kind: KindCommand, Command: &CommandItem{Command: in.Command, Purpose: in.Purpose, Phase: in.Phase, Status: CmdPending, Timeout: in.TimeoutSec}}
	st, err := a.term.Status(c.id)
	if err != nil || !st.Running {
		return r.refuse(item, "the terminal session is not running")
	}
	item.Command.Context = st.Context
	item.Command.Cwd = st.Cwd
	if !st.Integration {
		return r.refuse(item, "shell integration is not active in this terminal ("+st.Shell+"), so Termvim cannot tell where a command starts and ends. Ask the user to open a zsh or bash tab.")
	}
	switch {
	case st.Prompt == session.PromptRunning || st.Context.Kind == "busy":
		fg := st.Foreground
		if fg == "" {
			fg = "a program"
		}
		return r.refuse(item, fg+" is running in the terminal. Wait for it, or ask the user to finish it.")
	case st.Prompt == session.PromptDirty:
		return r.refuse(item, "the user has typed text at the prompt. Ask them to clear or run it.")
	case st.Prompt != session.PromptReady:
		return r.refuse(item, "the terminal is not at a prompt yet")
	}

	as := policy.Assess(in.Command)
	if st.Context.Kind == "nested" {
		as.Remote = true
		if as.Risk == policy.Low {
			as.Risk = policy.Medium
			as.Reasons = append(as.Reasons, "runs inside "+st.Context.Program+", not on this Mac")
		}
	}
	item.Command.Risk = as.Risk
	item.Command.Sensitive = as.Sensitive
	item.Command.Remote = as.Remote
	item.Command.Reasons = as.Reasons
	mode := a.modeFor(c.override)
	key := approvalKey(in.Command, st.Context, st.Cwd)

	// Fields are set before the item is published; afterwards it is only
	// changed under c.mu (clients read it concurrently).
	c.mu.Lock()
	needs := policy.NeedsApproval(mode, as)
	preApproved := c.allowed[key] && policy.AllowsConversationScope(as)
	switch {
	case !needs:
		item.Command.ApprovedBy = "policy"
	case preApproved:
		item.Command.ApprovedBy = "conversation"
	}
	c.addLocked(item, "")
	c.mu.Unlock()

	if needs && !preApproved {
		ap := &ApprovalItem{
			CommandItem: item.ID, Action: in.Command, Reason: in.Purpose, Risk: as.Risk, Sensitive: as.Sensitive,
			AllowConversation: policy.AllowsConversationScope(as),
			DesktopOnly:       as.Risk == policy.High || as.Sensitive,
			Status:            "open",
		}
		d, err := r.waitApproval(ap)
		if err != nil {
			c.mu.Lock()
			if errors.Is(err, errExpired) {
				item.Command.Status = CmdDenied
				item.Command.Error = "the approval expired"
			} else {
				item.Command.Status = CmdCancelled
			}
			c.updateLocked(item, "")
			c.mu.Unlock()
			return r.waitErr(err)
		}
		if d.approve == "deny" {
			c.mu.Lock()
			item.Command.Status = CmdDenied
			c.updateLocked(item, "")
			c.mu.Unlock()
			return "The user denied this command. Do not run it or a variant of it. Choose another approach, ask the user, or stop and report.", true, false
		}
		c.mu.Lock()
		item.Command.ApprovedBy = d.approve
		if d.approve == "conversation" {
			c.allowed[key] = true
		}
		c.updateLocked(item, "")
		c.mu.Unlock()
		// The terminal may have changed while waiting: the approval is
		// bound to the context and directory it was given for.
		st2, err := a.term.Status(c.id)
		if err != nil || st2.Context != st.Context || st2.Cwd != st.Cwd {
			return r.refuse(item, "the terminal's context or directory changed after approval; check the terminal status and request the command again")
		}
	}

	timeout := a.limits.CommandTimeout
	if in.TimeoutSec > 0 {
		timeout = time.Duration(in.TimeoutSec) * time.Second
	}
	if timeout > a.limits.MaxTimeout {
		timeout = a.limits.MaxTimeout
	}
	phaseState := map[string]string{"inspect": StateInspecting, "change": StateExecuting, "verify": StateVerifying}[in.Phase]
	if in.Phase == "change" {
		r.changed = true
	}
	res, err := a.term.Exec(r.ctx, c.id, in.Command, session.ExecOptions{
		Timeout: timeout,
		BeforeWrite: func(x session.ExecContext) error {
			if x != st.Context {
				return errors.New("the terminal context changed")
			}
			return nil
		},
		OnStart: func() {
			c.mu.Lock()
			item.Command.Status = CmdRunning
			c.updateLocked(item, "command.started")
			c.setStateLocked(phaseState)
			c.mu.Unlock()
		},
		OnOutput: func(out []byte, total int) {
			txt, _ := redactText(cleanOutput(out))
			c.mu.Lock()
			c.emitLocked("command.output", map[string]any{"itemId": item.ID, "output": tailText(txt, 4<<10), "bytes": total})
			c.mu.Unlock()
		},
	})
	if err != nil {
		var ee *session.ExecError
		if errors.As(err, &ee) {
			return r.refuse(item, ee.Message)
		}
		if r.ctx.Err() != nil {
			c.mu.Lock()
			item.Command.Status = CmdCancelled
			c.updateLocked(item, "")
			c.mu.Unlock()
			return "Not run: the run was stopped.", true, false
		}
		return r.refuse(item, err.Error())
	}
	out, n := redactText(cleanOutput(res.Output))
	display, cut := headTail(out, 4<<10, 12<<10)
	c.mu.Lock()
	cmd := item.Command
	cmd.Status = CmdDone
	if res.Interrupted {
		cmd.Interrupted = true
		if r.ctx.Err() != nil {
			cmd.Status = CmdCancelled
		} else {
			cmd.Status = CmdTimedOut
		}
	}
	if res.Finished && res.ExitCode >= 0 && !res.NoStartMark {
		code := res.ExitCode
		cmd.ExitCode = &code
	}
	cmd.DurationMS = res.Duration.Milliseconds()
	cmd.Output = display
	cmd.Truncated = cut || res.Truncated
	cmd.Redactions = n
	cmd.CwdAfter = res.CwdAfter
	c.updateLocked(item, "command.completed")
	c.setStateLocked(StateAnalyzing)
	snapshot := *cmd
	c.mu.Unlock()
	if a.store != nil {
		exit := -1
		if snapshot.ExitCode != nil {
			exit = *snapshot.ExitCode
		}
		a.store.Audit("ai.command", "", map[string]any{"session": c.id, "risk": snapshot.Risk, "approvedBy": snapshot.ApprovedBy, "exitCode": exit, "status": snapshot.Status})
	}
	if r.ctx.Err() != nil {
		return "Interrupted: the run was stopped.", true, false
	}
	return r.describeCommandFull(item.ID, &snapshot, out), false, false
}

func (r *runState) describeCommand(id string, cmd *CommandItem) string {
	return r.describeCommandFull(id, cmd, cmd.Output)
}

// describeCommandFull formats a command result for the model.
func (r *runState) describeCommandFull(id string, cmd *CommandItem, out string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "command_id: %s\nstatus: %s\n", id, cmd.Status)
	if cmd.ExitCode != nil {
		fmt.Fprintf(&sb, "exit_code: %d\n", *cmd.ExitCode)
	} else if cmd.Status == CmdDone || cmd.Status == CmdTimedOut {
		sb.WriteString("exit_code: unknown (the shell did not report it)\n")
	}
	if cmd.Status == CmdTimedOut {
		sb.WriteString("interrupted: yes, Ctrl-C was sent after the timeout\n")
	}
	if cmd.Error != "" {
		sb.WriteString("error: " + cmd.Error + "\n")
	}
	if cmd.DurationMS > 0 {
		fmt.Fprintf(&sb, "duration_ms: %d\n", cmd.DurationMS)
	}
	fmt.Fprintf(&sb, "context: %s\n", contextLabel(cmd.Context))
	if cmd.CwdAfter != "" {
		sb.WriteString("cwd_after: " + cmd.CwdAfter + "\n")
	}
	limit := r.a.limits.ModelOutput
	body, cut := headTail(out, limit/3, limit-limit/3)
	if cut || cmd.Truncated {
		fmt.Fprintf(&sb, "output: truncated (%d bytes kept; the middle was omitted)\n", len(body))
	}
	if cmd.Redactions > 0 {
		fmt.Fprintf(&sb, "redactions: %d secrets were replaced with [REDACTED]\n", cmd.Redactions)
	}
	if strings.TrimSpace(body) == "" {
		sb.WriteString("output: (none)")
		return sb.String()
	}
	sb.WriteString(fence("terminal_output", body))
	return sb.String()
}

// contextBlock describes the terminal for the first turn of a run.
func (r *runState) contextBlock() string {
	st, err := r.a.term.Status(r.c.id)
	if err != nil {
		return fence("terminal_context", "terminal: not running")
	}
	lines := []string{
		"cwd: " + st.Cwd,
		"shell: " + st.Shell,
		"os: " + osVersion(),
		"prompt: " + st.Prompt,
		"context: " + contextLabel(st.Context),
		fmt.Sprintf("shell_integration: %v", st.Integration),
		"approval_mode: " + r.a.modeFor(r.c.override),
	}
	if st.Foreground != "" {
		lines = append(lines, "foreground: "+st.Foreground)
	}
	return "(Termvim) Current terminal state:\n" + fence("terminal_context", strings.Join(lines, "\n"))
}

// maybeCompact replaces a long history with a model-written summary.
func (r *runState) maybeCompact(p llm.Provider) error {
	c := r.c
	c.mu.Lock()
	b, _ := json.Marshal(c.history)
	if len(b) < r.a.limits.CompactAt {
		c.mu.Unlock()
		return nil
	}
	history := append([]llm.Message(nil), c.history...)
	pending := c.pending
	c.mu.Unlock()
	th := p.NewThread(r.model, history, r.options())
	reply, err := th.Send(r.ctx, llm.Turn{Results: pending, Text: "(Termvim) The conversation is getting long. Do not call tools. Write a summary of it for your own later use: the user's goals, what was done (commands and their results), the current state, and anything left open. Under 500 words."}, nil)
	if err != nil {
		return errors.New(providerErr(err).Message)
	}
	c.mu.Lock()
	c.history = []llm.Message{
		{Role: "user", Text: "(Termvim) Summary of the earlier conversation, written by you:\n" + reply.Text},
		{Role: "assistant", Text: "Understood. I will continue from this summary."},
	}
	c.pending = nil
	c.thread, c.threadOf = nil, ""
	c.addLocked(&Item{Kind: KindNotice, Text: "The earlier conversation was summarized to stay within the model's context."}, "")
	c.mu.Unlock()
	return nil
}
