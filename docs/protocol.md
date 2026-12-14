# Termvim — Session protocol

The desktop app and the web client speak one protocol to the core. Version: `1`
(`protocol.Version`). Reference implementations:

- Go: `core/internal/protocol`
- Swift: `apps/macos/Sources/TermvimKit/Wire.swift`
- TypeScript: `apps/web/src/protocol.ts`

## 1. Transports

| Client | Transport | Authentication |
|---|---|---|
| Desktop app, `termvimctl`, tests | Unix socket `<data dir>/core.sock` | peer UID + `hello{token}` with the token from `core.token` |
| Browser | WebSocket `/ws` on the web listener (loopback or tunnel) | login cookie from pairing, same-origin `Origin` header |

**IPC framing.** Each message is `[u32 BE length][u8 kind][payload]`, where length
counts the kind byte and the payload. Kind `1` is JSON, kind `2` a binary frame. At
most 16 MiB per frame.

**WebSocket framing.** Text messages are JSON, binary messages are binary frames. One
frame per message. permessage-deflate is negotiated when the browser offers it.

## 2. JSON messages

```jsonc
// request (client → core)
{"t": "attach", "id": 7, "data": {"session": "…", "cols": 120, "rows": 40}}
// response
{"t": "res", "id": 7, "ok": true, "data": {"ch": 3, "controller": true, "interactive": true, "session": {…}}}
{"t": "res", "id": 7, "ok": false, "error": {"code": "forbidden", "message": "…"}}
// event (core → client, unsolicited)
{"t": "ev", "ev": "session.updated", "data": {…}}
```

Error codes: `bad_request`, `unauthorized`, `forbidden`, `not_found`, `conflict`,
`rate_limited`, `too_large`, `internal`, `unavailable`. JSON messages are limited
to 64 KiB.

The first request on the IPC socket must be `hello`; anything else is refused and the
connection closed. On the WebSocket, `hello` returns the device's grant.

### 2.1 Requests available to every client

Browsers are additionally limited by their grant: read-only devices cannot send
input, take control, start or create sessions; scoped devices see only their sessions;
remote clients create only ephemeral sessions.

| Request | Data | Result |
|---|---|---|
| `hello` | `{token?, client}` | `{protocol, version, desktop, device?}` |
| `tree.get` | – | `{groups, sessions, profiles}` |
| `session.create` | `{name?, groupId?, profileId?, cwd?, cwdFrom?, ephemeral, start, cols?, rows?}` | `SessionInfo` |
| `session.start` | `{id, cols?, rows?}` | `SessionInfo` |
| `session.terminate` | `{id}` | – (SIGHUP → SIGTERM → SIGKILL) |
| `session.foreground` | `{id}` | `{busy, name}`: whether a program other than the shell is running |
| `attach` | `{session, mode: "interactive"\|"view", cols, rows, takeControl, resume?, start?}` | `{ch, controller, interactive, session}` |
| `detach` | `{ch}` | – |
| `resize` | `{ch, cols, rows}` | `{applied}`: applied only for the controller |
| `control.take` | `{ch, cols, rows}` | – |
| `clear` | `{ch}` | – (⌘K; interactive attachments only, see below) |
| `ping` | – | `{ts}` |

**`clear`** erases the scrollback and the screen for every client, as ⌘K does in
iTerm and Ghostty. The core writes the erase into the session's output stream, so its
own emulator, every attached client and later resumes agree:

- at a shell prompt (shell integration says so, or without it the shell owns the
  terminal), `ESC[H ESC[2J ESC[3J`, then a form feed (Ctrl-L) to the shell so it
  redraws the prompt and the line being edited;
- while another program runs, the rows above the cursor and the scrollback
  (`ESC[nS ESC[nA ESC[3J`), so the output continues on the cursor line;
- nothing on the alternate screen (full-screen programs).

`ESC[3J` (ED 3) erases only the scrollback, as in xterm.

### 2.2 Desktop-only requests (refused for browsers)

| Group | Requests |
|---|---|
| Sessions | `session.update`, `session.delete`, `sessions.reorder` |
| Groups | `group.create`, `group.update`, `group.delete` (`terminate: false` first: returns `conflict` with the running count), `groups.reorder` |
| Profiles and settings | `profile.put`, `profile.delete`, `settings.get`, `settings.put` |
| Pairing | `pairing.create {ttlSec?}` → `{url, localUrl, expiresAt}`, `pairing.cancel`, `pairing.pending`, `pairing.approve {id, grant}`, `pairing.deny {id}` |
| Devices | `devices.list`, `device.update`, `device.revoke`, `device.disconnect` |
| Remote | `remote.status`, `remote.enable {port?, tunnel: {provider, authtoken?, domain?, mode?, token?, hostname?}}`, `remote.disable`, `tunnel.detect` |
| Audit | `audit.list {limit?}` |
| AI | `ai.configure`, `ai.settings.put`, `ai.credentials.set`, `ai.credentials.remove`, `ai.provider.test`, `ai.models`, `ai.history.clear`, `ai.chatgpt.signin` (see 2.4) |

### 2.3 Events

`SessionInfo` (in `tree`, `session.updated` and the session requests) says what a
running session is doing, for session lists:

| Field | Meaning |
|---|---|
| `activity` | `busy`: a program has the terminal. `idle`: the shell is at its prompt. Absent when not running. |
| `program` | Name of the foreground program while busy (`vim`, `node`). Read from the process table, at most 2 s stale. |
| `command` | The command line running now, or the last one run. Only with shell integration, which reports it in the `C` mark (`OSC 133 ; C ; cmd=<line>`): one line, no control characters, at most 200 characters. zsh leaves out a line typed with a leading space. It arrives through terminal output, so it is **untrusted display text**. |
| `lastExit` | Exit code of the last finished command, while idle and known. |
| `activitySince` | Unix ms when the session became busy or idle. |

All are optional: a client must show a session without them.

| Event | When |
|---|---|
| `tree.changed` | groups, session definitions or profiles changed |
| `session.updated` | title, cwd, status, client counts or activity changed (coalesced to ≤ 1 per 150 ms) |
| `session.exited` | a process exited (`{id, exitCode}`) |
| `session.removed` | a session disappeared |
| `control` | `{ch, controller}`: this attachment gained or lost size control |
| `detached` | `{ch}`: the core ended an attachment (session deleted, device revoked, …) |
| `settings.changed` | desktop only |
| `remote.status` | remote access or tunnel state changed (desktop only) |
| `pairing.request`, `pairing.resolved` | a pairing request arrived or was approved/denied/expired (desktop only) |
| `devices.changed`, `client.connected`, `client.disconnected` | desktop only |
| `error` | a non-request error, e.g. a tunnel failure |

### 2.4 AI assistant

The core runs one AI conversation per terminal session. The design is in
[`ai-agent.md`](ai-agent.md). Browsers need the device's **AI grant** for the
session, in addition to seeing it: `none` (the default), `view`, `prompt` or
`approve`. `prompt` and `approve` also need interactive access, so read-only
devices are capped at `view`. The grant is part of `Grant` (`pairing.approve`,
`device.update`) as `ai`, and appears in `DeviceInfo.ai` and in the `hello` device.

| Request | Data | Result | Browser needs |
|---|---|---|---|
| `ai.status` | – | providers, active provider and model, mode, settings (desktop); a reduced view for browsers | `view` (else `{access: "none"}`) |
| `ai.get` | `{session}` | `Snapshot` | `view` |
| `ai.send` | `{session, text}` (≤ 16 KiB) | – (starts a run; a reply to an open free-text question answers it) | `prompt` |
| `ai.answer` | `{session, itemId, choices?, text?, dismiss?}` | – | `prompt` |
| `ai.approve` | `{session, itemId, decision: once\|conversation\|deny}` | – | `prompt` to deny, `approve` for `once`; `conversation`, high-risk and sensitive commands are desktop only |
| `ai.cancel` | `{session}` | – (stops the run; Ctrl-C to a running command) | `prompt` |
| `ai.reset` | `{session}` | – (clears the conversation) | `prompt` |

Desktop only:

| Request | Data | Result |
|---|---|---|
| `ai.configure` | `{session, mode?, provider?, model?}` | `Snapshot` (per-tab overrides; `""` = default) |
| `ai.settings.put` | `Settings {enabled, provider, models{}, mode, effort, retentionDays}` | `Settings` |
| `ai.credentials.set` | `{provider: anthropic\|openai\|chatgpt, secret}` | `Status` (the secret is held in memory; for `chatgpt` it is the stored sign-in record) |
| `ai.credentials.remove` | `{provider}` | `Status` (ChatGPT: revokes the refresh token) |
| `ai.provider.test` | `{provider}` | `{ok}` (lists models; no inference) |
| `ai.models` | `{provider}` | `[{id, name}]` |
| `ai.history.clear` | – | – |
| `ai.chatgpt.signin` | – | `{url}` to open in the browser; the result arrives as `ai.status` and `ai.credentials.updated` |

AI requests are rate limited per connection (30 per minute for browsers).

**Snapshot.** `{session, seq, state, busy, run, mode, provider, model, override,
items[], usage}`. `state` is one of `idle`, `planning`, `inspecting`,
`awaiting_user_input`, `awaiting_approval`, `executing`, `analyzing`, `verifying`,
`completed`, `failed`, `cancelled`. Each item has `{id, kind, ts, run}` and one of:

| `kind` | Fields |
|---|---|
| `user`, `assistant`, `notice`, `error` | `text` (`streaming` while an assistant reply arrives) |
| `command` | `command {command, purpose, phase, risk, sensitive, remote, reasons[], context{kind, program}, cwd, status, approvedBy, exitCode?, durationMs, output, truncated, redactions, interrupted, cwdAfter, error, timeoutSec}` |
| `question` | `question {question, mode: single\|multiple\|text, options[{id, label, description}], recommended, allowCustom, status, answer?}` |
| `approval` | `approval {commandItem?, action, reason, risk, sensitive, allowConversation, desktopOnly, status, decision, by, expiresAt}` |
| `plan` | `plan [{title, status}]` |
| `result` | `result {outcome, claimed?, summary, checks[{description, commandId, passed, evidence, valid}], downgraded?}` |

Command statuses: `pending`, `running`, `done`, `denied`, `refused`, `cancelled`,
`timed_out`. Outcomes: `success`, `verified`, `partial`, `failed`, `cancelled`,
`unverified`.

**Events.** Every AI event carries `{session, seq}`; `seq` grows by one per
conversation. Clients apply an event only when `seq == lastSeq + 1`, ignore
`seq <= lastSeq` (duplicates), and call `ai.get` again on a gap or after
reconnecting.

| Event | Data (besides `session`, `seq`) | Client action |
|---|---|---|
| `agent.started` | `{run, provider, model}` | mark busy |
| `agent.state` | `{state}` | set state |
| `agent.item`, `agent.plan.updated`, `agent.question.requested`, `agent.approval.requested`, `command.started`, `command.completed`, `agent.verification.updated` | `{item}` | insert or replace the item by id |
| `agent.message.delta` | `{itemId, delta}` | append to the item's text |
| `command.output` | `{itemId, output, bytes}` | live tail of a running command (redacted, ≤ 4 KiB) |
| `agent.usage` | `{usage}` | token counts |
| `agent.configured` | `{override, mode, provider, model}` | per-tab settings |
| `agent.completed`, `agent.failed`, `agent.cancelled` | `{run, outcome? , error?}` | run finished |
| `agent.idle` | `{run}` | not busy |
| `agent.reset` | `{snapshot}` | replace everything |
| `ai.status` | `Status` | providers changed (no `seq`) |
| `ai.credentials.updated` | `{provider, secret, hostId}` | desktop only: store the ChatGPT sign-in record in Keychain (`secret: ""` = remove) |

## 3. Binary frames

All integers are big-endian. `ch` is the channel from `attach`. `offset` is the
absolute byte offset in the session's output stream.

| Op | Direction | Layout |
|---|---|---|
| `0x01` OUTPUT | core → client | `[op][u32 ch][u64 offset][bytes…]` |
| `0x02` INPUT | client → core | `[op][u32 ch][bytes…]` (≤ 64 KiB; clients split larger pastes) |
| `0x03` SNAPSHOT | core → client | `[op][u32 ch][u64 offset][u16 cols][u16 rows][ANSI…]` |
| `0x04` RESIZE | core → client | `[op][u32 ch][u16 cols][u16 rows]` (reserved; the core now resyncs with SNAPSHOT) |

Guarantees:

- After an `attach` response, the first frame on the channel is a SNAPSHOT, or
  OUTPUT from the requested `resume` offset if the core still has those bytes.
- Frames on a channel are contiguous: each OUTPUT starts where the previous frame
  ended. A SNAPSHOT at offset *N* is followed by OUTPUT from *N*.
- No OUTPUT ends inside a UTF-8 or escape sequence, so every offset is a valid resume
  point.
- A SNAPSHOT replaces everything: the client resets its terminal (`ESC c`), sets the
  size to `cols × rows`, and writes the ANSI payload.
- The core sends a SNAPSHOT when a client attaches, when it falls more than 2 MiB
  behind, and on every PTY resize.

## 4. Typical exchanges

```mermaid
sequenceDiagram
  participant C as Client
  participant S as Core
  C->>S: attach {session, cols, rows, takeControl}
  S-->>C: res {ch: 1, controller: true}
  S-->>C: SNAPSHOT(ch 1, offset 5120, 120×40)
  C->>S: INPUT(ch 1, "ls\r")
  S-->>C: OUTPUT(ch 1, offset 5120, "ls\r\n…")
  Note over C,S: connection drops; the client remembers offset 6000
  C->>S: attach {session, resume: 6000}
  S-->>C: res {ch: 1}
  S-->>C: OUTPUT(ch 1, offset 6000, missed bytes)
```

## 5. Web HTTP API

Served only on the web listener. Every response carries the security headers
described in `docs/security.md`.

| Request | Purpose |
|---|---|
| `GET /api/me` | `{authenticated, csrf?, device?}` |
| `POST /api/pair/start {token, name}` | consumes a pairing token; returns `{code, expiresAt}` and sets the pending cookie |
| `POST /api/pair/status` | `{state: pending\|approved\|denied\|expired, code}`; on approval, sets the login cookie |
| `POST /api/logout` (header `X-CSRF-Token`) | ends this device's login |
| `GET /ws` | WebSocket upgrade (login cookie + same Origin) |
| everything else | the static web client (`index.html`, hashed assets) |
