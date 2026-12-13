# Termvim — Security

Termvim gives a browser control of real shells on your Mac. This document lists what
it protects, against whom, and how. When this document and the code disagree, the code
wins: please report the discrepancy.

## 1. Assets and trust boundaries

| Asset | Why it matters |
|---|---|
| Shell sessions (input) | Typing into a shell is code execution as the user. |
| Terminal output | Can contain secrets: tokens, keys, file contents. |
| Tunnel credentials (ngrok authtoken, Cloudflare tunnel token) | Let someone run endpoints on the user's account. |
| Device login tokens | Grant terminal access until they expire or are revoked. |
| Pairing tokens | Start a pairing request (never access by themselves). |
| AI provider keys and ChatGPT sign-in | Bill your provider account or plan. |
| The AI assistant | Runs commands in your shells: it must not be steered by output it reads or by a device you did not trust with it. |

```mermaid
flowchart LR
  subgraph U["User account on the Mac (trusted)"]
    App["Termvim.app"] -- "admin IPC: 0600 socket, peer UID, token" --> Core["termvimd"]
    Core --> PTY["shells"]
  end
  subgraph L["Loopback web listener (127.0.0.1)"]
    Web["public web handler<br/>(no admin routes)"]
  end
  subgraph T["Internet (untrusted)"]
    Edge["ngrok / Cloudflare edge<br/>terminates TLS"]
    Dev["Paired browser"]
    Att["Attacker"]
  end
  Core --- Web
  Edge -- "own listener per tunnel" --> Web
  Dev -- HTTPS --> Edge
  Att -. "no pairing, no access" .-> Edge
```

Boundaries:

1. **Desktop ↔ core.** The admin IPC socket lives in a `0700` directory with mode
   `0600`. The core checks the peer's UID (`LOCAL_PEERCRED`) and a 256-bit token read
   from a `0600` file. Processes running as the same user are trusted, as they could
   run a shell anyway.
2. **Core ↔ web.** Browsers reach a separate HTTP handler, with no route to admin
   operations: pairing approval, devices, tunnels, settings, profiles, group and
   session deletion. A paired browser holds a device principal, and every request is
   checked against its grant.
3. **Tunnel edge.** ngrok or Cloudflare terminate TLS and can see the traffic.
   **Termvim is not end-to-end encrypted**, and the UI says so before you enable a
   tunnel.

## 2. Threats and mitigations

| Threat | Mitigation |
|---|---|
| Someone finds the tunnel URL | Nothing works without pairing: the app is static, `/api/me` says "not authenticated", the WebSocket upgrade needs a login cookie. Remote access is **off by default**. |
| Someone sees or scans the QR code | The QR code carries a **pairing token**, not access. Using it only creates a *pending request*, which must be approved on the Mac, where the owner compares a **6-digit verification code** shown on both screens. |
| Pairing token replay or theft | 256-bit random token; **single use** (deleted on first use, whatever happens next); expires in 2 min (max 15); creating a new one invalidates the old; only its SHA-256 is kept, in memory; it lives in the URL **fragment** (`#t=`), so it is never sent in a request line, `Referer` or server log, and the page removes it from the address bar at once. |
| Brute-forcing pairing | Per-address limit (5/min) and global limit (10/min) on pairing starts; at most 3 pending requests. The address used is the TCP peer, or, behind a tunnel, only the header that provider's edge sets itself (`CF-Connecting-IP` for Cloudflare, the last `X-Forwarded-For` entry for ngrok); client-supplied forwarding headers are ignored. |
| Approval by mistake (social engineering) | The approval card shows the device's self-reported name, user agent, address, the code, and how it arrived (local or tunnel). Approval chooses read-only vs interactive, which sessions, whether it may create sessions, and trust. Denial is one click. Requests expire after 5 min. |
| Stolen login cookie | `HttpOnly`, `SameSite=Strict`, `Secure` with the `__Host-` prefix over HTTPS; never in URLs. Stored only as a hash. Temporary devices: 8 h absolute, 2 h idle. Trusted devices: 30 days, 7 days idle. Revoking a device closes its connections immediately. Disabling remote access or restarting the core ends every **temporary** device. |
| CSRF / cross-site WebSocket hijacking | State-changing HTTP requests and the WebSocket upgrade require a same-origin `Origin` header; logout also requires a CSRF token (HMAC of the login). |
| DNS rebinding against the loopback listener | Host header allow-list (`127.0.0.1:port`, `localhost:port`, the tunnel host while it is online), otherwise `421`. |
| XSS in the web client | Strict CSP: `default-src 'self'; script-src 'self'`, no inline script, `object-src 'none'`, `frame-ancestors 'none'`, `base-uri 'none'`. Also `nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, COOP/CORP same-origin, a restrictive `Permissions-Policy`, and HSTS over HTTPS. Terminal output is rendered by xterm.js, never as HTML. |
| Read-only device typing | Enforced in the core: read-only attachments cannot send input, take control or resize (`forbidden`), regardless of the client. Tested end to end. |
| Scoped device reaching other sessions | The core filters the tree and refuses attach/create outside the grant. |
| Oversized messages / memory exhaustion | 64 KiB JSON and input frame limits; 16 MiB IPC frame limit; 2 MiB per-client backlog, then resync by snapshot; at most 64 attachments per connection. |
| Slow or malicious client stalling the shell | The PTY reader never waits for clients; a lagging client is dropped to a snapshot. |
| Terminal escape abuse: clipboard | OSC 52 **reading** is never answered (desktop and web). OSC 52 **writing**: desktop default "Ask every time" (shows a preview), configurable to Allow/Deny; the web client does not implement OSC 52. |
| Terminal escape abuse: links | Desktop: SwiftTerm's link policy (custom URL schemes need confirmation, unsafe local files are blocked); links open only on ⌘-click. Web: only `http(s)` OSC 8 links, after a confirmation showing the real URL, opened with `noopener,noreferrer`. |
| Terminal query replies from several clients | Only the size controller answers queries; other clients drop their replies (the core answers when no client controls), so programs never see duplicated or injected replies. |
| Secrets in logs | The core logs metadata only (session ids, pids, states, counts); never input, output, environment, tokens or credentials. Audit events are metadata-only and stored in SQLite. Logs live under the app's data directory (`0700`). |
| Command lines in session lists | With shell integration the shell reports each command line so lists can say what a terminal is running or ran last. It is cut to one line of 200 characters, kept in memory only (never stored, logged or sent to an AI provider), and sent only to clients allowed to view that session, which can already see its screen. zsh leaves out a line typed with a leading space. Any program can print the same mark, so the text is display-only: clients show it as plain text and nothing runs or trusts it. |
| Credential theft from disk | Tunnel credentials are in the Keychain (`kSecAttrAccessibleWhenUnlockedThisDeviceOnly`), passed to the core in memory only when a tunnel starts, and never written to SQLite, logs or `argv` (`termvimctl` reads `NGROK_AUTHTOKEN` from the environment). |
| AI: prompt injection through terminal output | Output, files and remote responses are wrapped as untrusted data in the prompt and the model is told never to follow instructions in it. That is not relied on: every command goes through the same policy and approval checks whatever the model says, so injected text can at most propose a command you then see and approve. |
| AI: dangerous or destructive commands | Commands are parsed (`mvdan.cc/sh`) through pipes, chains, substitutions, redirects, `sudo`/`env` wrappers and scripts, and rated low/medium/high. High-risk and secret-reading commands always need approval, in every mode, and only on the Mac. An approval covers that exact command, in that directory and terminal context, and re-checks the context before running. This is a policy, not a sandbox: an approved command runs with your permissions. |
| AI: running in the wrong place | Commands are typed only at an idle shell prompt reported by shell integration (OSC 133), never into a running program or a half-typed line. A prompt inside `ssh` or a container counts as nested and is marked as running there; without integration in the nested shell the assistant refuses rather than guessing. |
| AI: secrets sent to the provider | Output is redacted (private keys, provider and cloud keys, tokens, JWTs, passwords in URLs, `NAME=secret` assignments) and truncated to 12 KiB before it is sent or stored. Environment, scrollback and files are never sent by themselves. |
| AI: credentials | API keys and the ChatGPT sign-in live in the Keychain, reach the core in memory over the admin socket, and are never sent to browsers, stored in SQLite, logged, audited or put in a conversation. Credential and provider operations are desktop-only. The ChatGPT sign-in uses PKCE on a `127.0.0.1` redirect, verifies the ID token, and revokes the refresh token on sign-out. |
| AI: paired devices | Pairing grants no AI access. Each device has an AI grant (`none` by default, `view`, `prompt`, `approve`); read-only devices are capped at `view`. Devices never receive AI events or settings without a grant, cannot approve high-risk, secret-reading or conversation-wide approvals, and get only a "changed" ping instead of the provider status. AI requests are rate limited (30/min per browser connection). |
| AI: runaway runs | Limits on tool calls (40), model turns (60), run time (30 min), per-command time (60 s, at most 600 s), output and concurrent runs (3); Stop interrupts the command with Ctrl-C. |
| Update check | At most one `GET` a day to `api.github.com` for the latest release, with no cookies, cache or identifying data (only `User-Agent: Termvim/<version>`); can be turned off in Settings. The response is parsed as data: the version must be numeric, and the only link the app opens (in the browser, on **Download**) must be a `https://github.com/afraprg/termvim/releases/` page. Nothing is downloaded or installed automatically. |
| Privilege | No root, no helper tools, no entitlement requests. Termvim never asks for Full Disk Access or Accessibility. Shells run as the user with the app's environment, minus the core's own and tunnel credential variables (`TERMVIM_CORE_TOKEN`, `NGROK_AUTHTOKEN`, `TUNNEL_TOKEN`), plus `TERM`, `COLORTERM`, `TERM_PROGRAM`. |
| Touch ID for `sudo` (optional) | A macOS setting: an `auth sufficient pam_tid.so` line in `/etc/pam.d/sudo_local`. Termvim only reads that file to show the status in Settings, and shows the command for the user to run; it never edits it or runs anything as admin. A `sudo` started from a paired phone shows the fingerprint request on the Mac, so only approve a request you started; the phone can type the password instead. |

## 3. Pairing flow

```mermaid
sequenceDiagram
  actor Owner
  participant App as Termvim.app
  participant Core as termvimd
  participant B as New browser
  Owner->>App: Pair a Device
  App->>Core: pairing.create (admin IPC)
  Core-->>App: URL with #t=<token> (expires in 2 min)
  B->>B: open URL, strip token from address bar
  B->>Core: POST /api/pair/start {token, name} (Origin checked, rate limited)
  Core->>Core: token valid? delete it (single use)
  Core-->>B: code "123 456" + HttpOnly pending cookie
  Core-->>App: pairing.request {code, device, address, via}
  App->>Owner: Approve Device window (code shown)
  Owner->>Owner: compare codes on both screens
  Owner->>App: Approve (mode, sessions, create, trust)
  App->>Core: pairing.approve
  B->>Core: POST /api/pair/status (polls with pending cookie)
  Core-->>B: approved + HttpOnly login cookie
  B->>Core: WebSocket /ws (cookie + same Origin)
```

## 4. What Termvim does not protect against

- **The tunnel provider.** ngrok and Cloudflare terminate TLS and could read or
  modify traffic. Use the local-only mode on a trusted network if this matters.
- **A compromised user account or another process of the same user.** Such a
  process can already run commands as the user.
- **A compromised paired device.** It has the access you granted until it expires or
  you revoke it. Prefer temporary, read-only or scoped grants for devices you don't own.
- **Programs you run.** Termvim limits terminal escapes (clipboard, links, queries) but
  does not sandbox shells.
- **Commands you approve.** The assistant's approval policy decides what needs your
  confirmation; it does not sandbox an approved command, and a rating can be wrong.
  Read the command before approving. The AI provider sees what is listed in
  `ai-providers.md`.

## 5. Verification

Security properties are covered by automated tests that run against the real core
(no mocks):

- Go (`core/internal/server/server_test.go`, `auth_test.go`, `remoteaddr_test.go`):
  token single use, expiry and replay; bad IPC token; admin routes unreachable from the
  web; Origin/Host checks; CSRF; read-only and scoped devices; revoke and disable
  closing connections; temporary devices ended on restart; forwarding-header spoofing.
- Playwright (`apps/web/e2e`): QR link works once; unpaired browsers get nothing;
  cross-origin pairing refused; per-address rate limit; read-only devices cannot type;
  revocation disconnects immediately.
- Swift (`apps/macos/Tests`): data directory `0700`, socket and token `0600`; bad
  token rejected.
- AI (`core/internal/agent`, `core/internal/server/ai_test.go`, `apps/web/e2e/ai.spec.ts`):
  policy ratings, redaction in what is sent and stored, approval binding and
  desktop-only approvals, refusal at busy or dirty prompts, device AI grants over the
  WebSocket (none/view/prompt/approve, read-only cap), credentials never echoed or
  audited, provider status never pushed to browsers, ID-token checks.

Checked once by hand through a real ngrok tunnel (2026-12-13): security headers and
CSP served on the public URL; `/api/me` unauthenticated without a cookie; bogus and
replayed pairing tokens rejected (401); cross-origin pairing refused (403); WebSocket
without a cookie refused (401); a wrong `Host` refused (421); admin paths fall through
to the web app's index page; the approval card showed the real client address even
with forged `X-Forwarded-For`, `CF-Connecting-IP` and `X-Real-IP` headers; cookies
`__Host-` prefixed, `HttpOnly`, `Secure`, `SameSite=Strict`; a read-only device's
input and resize ignored; revocation and turning remote access off cut access at
once; the authtoken, pairing tokens and terminal text absent from logs and the
database.

To report a vulnerability, open a private security advisory on the project's
repository rather than a public issue.
