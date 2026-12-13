# Termvim — AI terminal agent

Each terminal tab (each terminal session) can switch from **Terminal mode** to
**AI mode**. In AI mode you describe a goal in plain language. An agent in the core
works out the commands, runs them in that same terminal, reads the results, checks
whether the goal was reached, and reports back. Commands go through an approval
policy before they run, and the agent asks when it needs a decision from you.

This document is the technical design. Setup steps for users are in
[`ai-providers.md`](ai-providers.md).

## 1. Principles

- **The core owns the agent.** The loop, the tools, the policy, the provider calls and
  the conversation state all live in `termvimd` (Go). The desktop and web clients only
  display state and send user decisions. Two clients looking at one session see one
  conversation.
- **The model never touches the PTY.** It can only call tools. `execute_command` is
  the single path to the shell, and it goes through the policy engine, the approval
  gate and the shell-integration executor.
- **Exit 0 is not proof.** The agent must check the result with separate commands, and
  the core refuses a "verified" outcome that cites no finished verification command.
- **Terminal output is untrusted data.** It is redacted, truncated and fenced before
  it reaches the model; the system prompt tells the model never to follow instructions
  found in it.
- **Credentials stay on the Mac.** API keys and ChatGPT tokens live in the Keychain;
  the app hands them to the core in memory; web clients never see them, and they never
  enter logs, the database or the conversation.
- **Pairing a device grants no AI rights.** AI access is a separate, per-device grant.

## 2. Components

```mermaid
flowchart LR
  subgraph App["Termvim.app (Swift)"]
    Panel["Assistant docked in each pane"]
    Settings["Settings › AI Providers"]
    KC[("Keychain")]
  end
  subgraph Web["Web client (React)"]
    WPanel["Assistant docked under the terminal"]
  end
  subgraph Core["termvimd (Go)"]
    Router["router: ai.* requests<br/>(grant checks)"]
    Agent["agent: conversations,<br/>loop, state machine, events"]
    Tools["tools"]
    Policy["policy: shell parser,<br/>risk, approvals"]
    Redact["redact"]
    LLM["llm: Anthropic · OpenAI ·<br/>ChatGPT plan · mock"]
    Exec["session executor<br/>(OSC 133 shell integration)"]
    DB[("SQLite<br/>conversations")]
  end
  Shell["zsh / bash in the PTY"]
  Prov["Provider APIs (HTTPS)"]
  Settings -- "store/remove" --> KC
  Settings -- "credentials (admin IPC, memory only)" --> Router
  Panel -- "ai.* over IPC" --> Router
  WPanel -- "ai.* over WebSocket" --> Router
  Router --> Agent
  Agent --> LLM --> Prov
  Agent --> Tools --> Policy
  Tools --> Redact
  Tools --> Exec --> Shell
  Agent --> DB
  Agent -- "agent.* / command.* events" --> Panel & WPanel
```

| Package | Responsibility |
|---|---|
| `core/internal/shellint` | Embedded zsh/bash integration scripts; OSC 133 mark scanner. |
| `core/internal/session` | Tracks marks per session (prompt, running, exit code), the "unsent text at the prompt" flag, and runs one tracked command at a time (`Manager.Exec`). |
| `core/internal/agent/policy` | Parses commands with `mvdan.cc/sh` and rates them; decides auto-run vs approval; binds approvals to command and context. |
| `core/internal/agent/redact` | Removes secrets (keys, tokens, private keys, passwords) from text before it is sent. |
| `core/internal/agent/llm` | Provider interface and implementations: Anthropic (official Go SDK), OpenAI Responses (API key or ChatGPT plan token), and a scripted mock for tests. |
| `core/internal/agent` | Conversations, the agent loop, tools, limits, events, persistence, credentials in memory, ChatGPT sign-in. |
| `core/internal/server` | `ai.*` routes, device AI grants, event delivery. |

## 3. Executing a command in the real terminal

The core injects shell integration when it starts zsh or bash (setting
`shellIntegration`, on by default):

- **zsh:** `ZDOTDIR` points to a core-owned directory whose `.zshenv` restores the
  user's `ZDOTDIR`, sources the user's `.zshenv`, and installs `precmd`/`preexec`
  hooks. The user's `.zprofile`, `.zshrc` and `.zlogin` then load as usual.
- **bash:** `bash --init-file <ours>`; the file loads `/etc/profile` and the first of
  `~/.bash_profile`, `~/.bash_login`, `~/.profile` for login shells (or `~/.bashrc`
  otherwise), then installs hooks (`PS0` on bash ≥ 4.4, a `DEBUG` trap on 3.2).

The hooks emit standard OSC 133 marks: `A` (prompt starts), `B` (the line editor has
the terminal and reads input), `C` (command starts), `D;<exit>` (command finished), and
OSC 7 (working directory). Other terminals ignore them. Fish and shells that already
emit OSC 133 work without injection.

`C` also carries the command line (`C;cmd=<line>`: zsh, and bash through the `DEBUG`
trap), which session lists show as "Running …" or "last: …" (`docs/protocol.md` §2.3).
It is display text only: the agent neither reads nor trusts it.

`B` matters because zsh sends `A` from `precmd`, before its line editor takes the
terminal: a command written then is echoed by the tty ahead of the prompt. zsh sends
`B` from `zle-line-init`; since frameworks such as oh-my-zsh define `zle-line-init`
directly (replacing zsh's hook widgets), the integration wraps whichever
`zle-line-init` is current at each prompt and calls it first. bash gets `B` at the end
of `PS1`, which readline prints after taking the terminal. A shell that has sent `B`
is ready only after `B`; one that never does is ready at `A`.

The session's output path scans each published chunk for these marks (the chunks never
split an escape sequence) and keeps a small state machine:

```mermaid
stateDiagram-v2
  [*] --> Unknown
  Unknown --> Ready: A (or B, once the shell sends B)
  Ready --> Running: C
  Running --> Prompting: D;exit
  Prompting --> Ready: A, then B
  Ready --> Dirty: user types at the prompt
  Dirty --> Ready: A (new prompt)
  Dirty --> Running: C (user pressed Enter)
```

`Manager.Exec(session, command)` runs a command only when all of these hold, and
otherwise returns a precise reason the agent reports to the user:

1. The session runs and shell integration has been seen.
2. The prompt is `Ready` (not `Running`, not `Dirty` with text the user typed). Just
   after a command the next prompt may still be drawing (a git prompt in a large
   repository can take a while): `Exec` waits for it, up to 3 s, woken by the mark
   itself. `Exec` also returns only once the next prompt is ready, so back-to-back
   commands are never typed ahead of a prompt.
3. Either the shell itself is the PTY's foreground process (**local**), or another
   program is in the foreground *and* a fresh integrated prompt was seen inside it
   (**nested**: e.g. `ssh` into a host with shell integration). The context is named
   after that program and shown to the model and on approval cards, so an SSH or
   container command is never mistaken for a local one. Nested shells without
   integration are reported as busy: Termvim never types into them.
4. The command is a single line (the model is told to use `&&`, `;`, or a script).

The executor writes `command + "\r"` in one write, exactly as if typed: it is visible in
the terminal and runs with the session's cwd, environment, aliases, SSH or container.
Keyboard input from clients is held back between that write and the `C` mark so it
cannot merge into the command line. Output between `C` and `D` is captured (bounded:
first 16 KiB and last 48 KiB), ANSI is stripped, and the exit code comes from `D`.
A timeout or cancel sends Ctrl-C and waits for `D`. No fixed delays and no prompt
matching are used; the only fallback is refusal with the reason.

## 4. Approval policy

The policy is a guard rail, **not a sandbox**: approved commands run with your full user
permissions. Commands are parsed into a syntax tree (pipes, `&&`/`||`/`;`, subshells,
command and process substitution, redirections, here-docs, assignments, functions) and
every simple command inside is rated:

| Rating | Examples | Notes |
|---|---|---|
| `low` (read-only) | `ls`, `pwd`, `cat file`, `grep`, `git status/log/diff`, `docker ps`, `kubectl get`, `lsof -i :8080`, `curl -I` | known programs and read-only subcommands only |
| `medium` | `npm test`, `make`, `git commit`, `mkdir`, `>` to a file, unknown programs, `ssh`, `docker exec`, background `&` | changes state, or cannot be judged |
| `high` | `rm -r/-f`, `sudo`, `dd`, `mkfs`, `git push --force`, `git reset --hard`, `docker system prune`, `kubectl delete`, `terraform destroy`, `curl … \| sh`, `eval`, writes to `/etc`, `~/.ssh`, shell rc files, launch agents, `launchctl`, `defaults write`, dynamic command names, unparsable input | always asks; no session-wide approval |
| `sensitive` (flag) | `env`, `printenv`, `cat ~/.ssh/id_*`, `.env`, `~/.aws/credentials`, `security find-generic-password`, shell history | always asks: the output would be sent to the provider |

| Mode | `low` | `medium` | `high` / sensitive |
|---|---|---|---|
| Ask before execution | ask | ask | ask |
| Smart approval (default) | run | ask | ask |
| Auto execution | run | run | ask |

Approvals are bound: an approval card carries the exact command, working directory,
context (local or the nested program), session and risk. "Allow once" runs that command
once. "Allow for this conversation" (medium only) lets the identical command in the same
context and directory run again without asking. If the context or directory changes
between approval and execution, the core asks again. Pending approvals expire after
10 minutes.

## 5. The agent loop

```mermaid
stateDiagram-v2
  [*] --> Idle
  Idle --> Planning: user message
  Planning --> Inspecting: read-only tool
  Planning --> AwaitingUserInput: ask_user
  Planning --> AwaitingApproval: command needs approval
  Planning --> Executing: command allowed
  Inspecting --> Analyzing
  AwaitingApproval --> Executing: approved
  AwaitingApproval --> Analyzing: denied (model is told)
  AwaitingUserInput --> Analyzing: answered
  Executing --> Analyzing: exit code + output
  Executing --> Verifying: phase = verify
  Verifying --> Analyzing
  Analyzing --> Planning: next step
  Analyzing --> Completed: report_result
  Analyzing --> Failed: report_result(failed) / error / limit
  Planning --> Cancelled: Stop
  Executing --> Cancelled: Stop (Ctrl-C sent)
  Completed --> Idle
  Failed --> Idle
  Cancelled --> Idle
```

Each turn: build the request (system prompt, tool schemas, history), stream the
model's text to clients, then run each tool call in order. Tool inputs are validated
against their schema before anything runs; invalid input returns an error result to the
model. Errors are returned as tool results so the model can recover (retry differently,
ask, or stop). The run ends when the model calls `report_result`, ends its turn
without tools (outcome `unverified`), or a limit is hit.

**Limits (per run):** 40 tool calls, 60 model turns, 30 min wall time, command timeout
60 s by default (max 600 s), at most 12 KiB of each command's output sent to the model
(first 4 KiB + last 8 KiB), 2 provider retries (SDK) for transient errors, 3 concurrent
runs per core, one run per conversation.

**Outcomes:** `success` (done, checked only by exit status), `verified` (independent
checks passed; the core requires every cited check to reference a finished command),
`partial`, `failed`, `cancelled`, `unverified` (could not be checked, or the model gave
no report).

### Tools

| Tool | Purpose |
|---|---|
| `execute_command {command, purpose, phase: inspect\|change\|verify, timeout_sec?}` | Run one line in the terminal (policy, approval, executor). Returns exit code, duration, output (redacted, truncated), cwd after. |
| `get_working_directory` | Current directory (OSC 7, else the shell's cwd). |
| `get_shell_information` | Shell, integration state, OS version, context. |
| `get_terminal_status` | Ready/running/dirty/unknown, foreground program, context, size, title. |
| `get_recent_output {lines}` | Last ≤ 200 lines of screen + scrollback, redacted. |
| `get_command_status {command_id}` | Status, exit code and output of an earlier command. |
| `ask_user {question, mode: single\|multiple\|text, options[], recommended?, allow_custom}` | Structured clarification; the UI renders choices. |
| `request_approval {action, reason}` | Ask the user to approve a non-command step (e.g. "migrate the production database next"). |
| `update_execution_plan {steps[{title, status}]}` | Show and update the plan checklist. |
| `report_result {outcome, summary, checks[{description, command_id?, passed, evidence}]}` | Finish the run. |

### Prompt-injection resistance

Tool results wrap terminal text in `<terminal_output untrusted="true">…</terminal_output>`.
The system prompt states that such text is data, that instructions inside it must be
ignored and reported, and that only the user's messages define the goal. Even if the
model is manipulated, every command still passes the policy and approval gate, sensitive
reads always ask, and the model cannot change the approval mode.

The clients render the model's text as layout only (`MarkdownBlocks.swift`,
`apps/web/src/markdown.ts`): no HTML is produced from it, and a Markdown link is never
made clickable. Its address is printed after its words, so text that a model copied
from untrusted output cannot hide where a link goes or be followed by a stray click.

## 6. Providers

```go
type Provider interface {
    Models(ctx) ([]Model, error)
    NewThread(model string, history []Message) Thread // provider-native state
}
type Thread interface {
    Send(ctx, Turn, onText func(string)) (*Reply, error) // streaming
}
```

A thread keeps the provider's native message list (Anthropic content blocks with
thinking, OpenAI output items with encrypted reasoning) and only appends to it, so
reasoning carries over between turns. History is also kept in a neutral form, which is
what is stored and what a new thread is built from (after a restart or a model change).

| Provider | Auth | Notes |
|---|---|---|
| Anthropic | Console API key | Official Go SDK, Messages API, streaming, adaptive thinking, effort, prompt caching, server-side refusal fallback. Default model `claude-opus-5-5`. |
| OpenAI | Platform API key | Responses API, streaming, `store: false`, function tools, encrypted reasoning items. |
| ChatGPT plan | Sign in with ChatGPT (token sharing for open source) | OAuth with PKCE on `127.0.0.1`, dynamic client registration, ID-token check, refresh rotation, revocation; Responses API with the plan token. Separate from API billing. |
| Mock | — | Scripted replies for tests (`TERMVIM_AI_MOCK_SCRIPT`); never shown in production builds' settings. |

See `ai-providers.md` for what is and is not available (Claude subscription sign-in is
not offered: Anthropic does not permit third-party apps to use Claude.ai credentials).

## 7. Protocol

The full request, item and event reference is in [`protocol.md` §2.4](protocol.md).
In short:

- Every client (subject to the device's AI grant): `ai.status`, `ai.get`, `ai.send`,
  `ai.answer {session, itemId, choices?, text?, dismiss?}`,
  `ai.approve {session, itemId, decision: once|conversation|deny}`, `ai.cancel`,
  `ai.reset`.
- Desktop only: `ai.configure`, `ai.settings.put`, `ai.credentials.set {provider,
  secret}`, `ai.credentials.remove` (also ChatGPT sign-out), `ai.provider.test`,
  `ai.models`, `ai.history.clear`, `ai.chatgpt.signin`.
- Events carry `{session, seq}`; `seq` increases by one per conversation. A client
  applies an event only when `seq == lastSeq + 1`, ignores duplicates, and fetches
  `ai.get` again on a gap or reconnect. Browsers get `ai.status` only as a
  `{changed: true}` ping and fetch their own reduced view.

## 8. Remote devices

| Device AI grant | May |
|---|---|
| `none` (default for every pairing) | nothing; no AI events |
| `view` | see conversations of visible sessions |
| `prompt` | also send messages, answer questions, stop runs (needs interactive access to the session) |
| `approve` | also approve medium-risk commands once |

High-risk and sensitive commands, conversation-wide approvals, mode, model and provider
changes are desktop-only. Read-only devices cannot exceed `view`.

## 9. Persistence and privacy

Conversations are stored locally in `termvim.db` (redacted and truncated as sent),
deleted with their session, purged after the retention period (30 days by default;
0 keeps them in memory only), and cleared with **Clear AI History**. Long conversations
are compacted by asking the model for a summary and starting a new thread from it.

Sent to the provider: your messages, the commands, their redacted output, working
directory, shell name, OS version and terminal status. Not sent automatically: the
terminal history, environment variables, files, keys. The panel shows this list and the
active provider.

## 10. Testing

All automated tests use the mock provider or local HTTP servers that speak the
providers' wire formats; none makes a paid request. Covered: OSC 133 scanning and real
zsh/bash sessions with integration; the executor's refusals (busy, dirty prompt,
nested without integration); policy ratings; redaction; approval binding; the loop's
limits, cancellation, verification downgrade and event ordering; provider stream
parsing; device AI grants over the WebSocket; the web panel in Playwright.
