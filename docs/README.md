# Termvim — Technical documentation

For what Termvim does and how to use it, see the [main README](../README.md). This
folder is for people building, reviewing or changing Termvim.

## How it fits together

- **Native app:** Swift, SwiftUI and AppKit, rendered with SwiftTerm (Metal). The window
  is mostly terminal; the title bar and tabs take the theme's colours.
- **Terminal core:** a Go sidecar (`termvimd`) that owns every PTY. The desktop and
  browsers are both clients of it, so a session keeps running when you close a tab, and
  any client can attach at any time.
- **Web client:** React and xterm.js, mobile-first, served by the core to paired
  browsers.
- **Remote access** is off by default. When on, the core is reached through ngrok,
  Cloudflare or loopback only, and every device needs approval on the Mac.

```mermaid
flowchart LR
  App["Termvim.app"] -- "Unix socket" --> Core["termvimd"]
  Core --> Shells["your shells"]
  Browser["paired browser"] -- "HTTPS via tunnel, or local" --> Core
```

## Build from source

```bash
scripts/build.sh --universal   # needs Xcode/Swift 6, Go 1.26+, Node 20+
open build/Termvim.app
scripts/package-dmg.sh         # optional: build/Termvim-<version>.dmg
```

Tests:

```bash
(cd core && go vet ./... && go test -race ./...)
(cd apps/macos && swift build && swift test)
(cd apps/web && npm run typecheck && npm test && npx playwright test)
```

## Documents

| Document | Contents |
|---|---|
| [design.md](design.md) | architecture and decisions |
| [security.md](security.md) | threat model, pairing, mitigations |
| [protocol.md](protocol.md) | the session protocol |
| [ai-agent.md](ai-agent.md) | the AI assistant: loop, approvals, terminal integration |
| [ai-providers.md](ai-providers.md) | AI provider setup, billing, what is shared, limitations |
| [performance.md](performance.md) | measured benchmarks |
| [development.md](development.md) | building, running, testing |
| [distribution.md](distribution.md) | packaging, signing, releases and update checks |
| [implementation-plan.md](implementation-plan.md) | status, limitations, next steps |
