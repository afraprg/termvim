# Termvim — Development

## Prerequisites

| Tool | Version used | Needed for |
|---|---|---|
| macOS | 14 or later (developed on 27.2) | everything |
| Xcode command-line tools / Xcode | Swift 6.0+ toolchain (developed with Xcode 27.2, Swift 6.4.2) | the app |
| Go | 1.26+ (developed with 1.27.5) | the core |
| Node.js | 20+ (developed with 26) | the web client |
| Google Chrome | any recent | Playwright tests (`channel: 'chrome'`, no browser download) |

Users of the packaged app need none of these.

## Layout

```
core/                 Go module "termvim/core"
  cmd/termvimd        the terminal core (sidecar)
  cmd/termvimctl      admin CLI over the same IPC (scripting, tests, debugging)
  cmd/termvimbench    core benchmarks
  internal/protocol   wire format shared by all clients
  internal/ptyproc    PTY processes
  internal/vtstate    headless emulator, snapshots, scrollback compaction
  internal/session    sessions, attachments, controller policy, backpressure
  internal/store      SQLite (metadata only)
  internal/auth       pairing, devices, login sessions, rate limits
  internal/server     IPC + web listener, routing, remote access
  internal/tunnel     ngrok (in-process SDK) and cloudflared providers
apps/macos/           Swift package
  Sources/TermvimKit  protocol client, models, core process, Keychain
  Sources/TermvimApp  SwiftUI/AppKit app
  Tests/              unit tests + integration tests against the real core
apps/web/             React + TypeScript + Vite + xterm.js
  e2e/                Playwright tests against the real core
scripts/              build, package, benchmarks
docs/                 design, security, protocol, performance, …
```

## Building

```bash
scripts/build.sh              # web + core + app → build/Termvim.app (arm64, ad-hoc signed)
scripts/build.sh --universal  # arm64 + x86_64
scripts/package-dmg.sh        # build/Termvim-<version>.dmg
```

Inner loops:

```bash
scripts/dev-app.sh                          # debug app + core into the existing bundle
(cd core && go build -o ../build/termvimd ./cmd/termvimd && go build -o ../build/termvimctl ./cmd/termvimctl)
(cd apps/web && npm run dev)                # Vite on :5173, proxied to a core on :7681
```

Run the app against a throwaway data directory, so your real sessions, devices and
settings are untouched:

```bash
TERMVIM_DATA_DIR=/tmp/tv-dev build/Termvim.app/Contents/MacOS/Termvim
```

Environment variables (development only):

| Variable | Effect |
|---|---|
| `TERMVIM_DATA_DIR` | data directory (default `~/Library/Application Support/Termvim`) |
| `TERMVIM_CORE` | path to `termvimd` (default: inside the bundle, then `build/termvimd`) |
| `TERMVIM_WEB` | web client directory (default: inside the bundle, then `apps/web/dist`) |
| `TERMVIM_TRACE_LAUNCH=1` | print launch milestones to stderr |

## Driving a core without the app

```bash
build/termvimd --data-dir /tmp/tv &                     # prints a JSON ready line
build/termvimctl --data-dir /tmp/tv status
build/termvimctl --data-dir /tmp/tv new --name demo --saved
build/termvimctl --data-dir /tmp/tv send demo $'echo hi\r'
build/termvimctl --data-dir /tmp/tv remote enable --provider none --port 7681   # local only
build/termvimctl --data-dir /tmp/tv pair            # prints a pairing link (approve in the app, or:)
build/termvimctl --data-dir /tmp/tv pair --approve read
```

**Never enable a public tunnel (`--provider ngrok|cloudflare`) while developing
without meaning to:** it publishes a login page for your shells on the internet. All
automated tests use `--provider none` (loopback only).

## Tests

```bash
(cd core && go vet ./... && go test -race ./...)          # unit + integration (real PTYs)
(cd apps/macos && swift test)                             # needs build/termvimd
(cd apps/web && npm run typecheck && npm test)            # Vitest
(cd apps/web && npx playwright test)                      # needs build/termvimd, termvimctl, apps/web/dist
```

| Suite | Count | Covers |
|---|---|---|
| Go | 9 packages, 74 tests | protocol, sessions (session activity and command lines for lists, resume, snapshots, resize policy, backpressure, shell integration and command execution in real zsh/bash, including back-to-back commands and an oh-my-zsh-style `zle-line-init`), scrollback compaction, ring buffer, pairing and auth, web security negatives, tunnels (fake provider), keystroke latency guard; AI: policy ratings, redaction, agent loop with the mock provider (approvals, questions, cancel, limits, verification downgrade, persistence), provider stream parsing against local servers, ChatGPT sign-in against a fake issuer, device AI grants |
| Swift | 53 tests | wire format, update checks (version order, daily schedule, release parsing), IPC framing, model decoding, session row wording, assistant Markdown blocks, AI event ordering, accessibility and activity text, split layout (nesting, neighbours, closing), real-core integration (permissions, auth, session lifecycle) |
| Vitest | 39 tests | key encoding, latches, key bar (hold to repeat, symbols), session list text, assistant Markdown (blocks, inline, links), protocol frames, AI event ordering, link policy |
| Playwright | 12 tests × desktop/mobile | pairing, single-use links, read-only, unpaired access, revocation, sign out, rate limit, mobile key bar (Ctrl latch; every key on screen and at least 44 px tall); assistant: no access by default, docked under the terminal (which shrinks), small until used with suggestions, replies laid out from Markdown, question → approval → command in the terminal → result with each command shown once, collapse to one line with a short status, prompt-only devices cannot approve |

No test makes a paid AI request: the assistant is tested with the scripted mock
provider (`TERMVIM_AI_MOCK_SCRIPT=/path/script.json`, `{"turns": [...]}`), which the
core enables only when that variable is set.

Set `TERMVIM_E2E_LOG=/path/core.log` to keep the core's (metadata-only) log from
Playwright runs.

## Benchmarks

See `docs/performance.md`. Never publish numbers you did not measure.

## Conventions

- The core is the only owner of PTYs. Clients never spawn shells.
- The core never logs terminal input/output, environment values, tokens or
  credentials. Add new log lines with metadata only.
- Browsers get the web handler only. A new admin capability goes in
  `desktopRoutes` (IPC) and must not be reachable from `serveAPI`/WebSocket.
- Protocol changes: update `docs/protocol.md`, Go, Swift and TypeScript together,
  with tests in each.
