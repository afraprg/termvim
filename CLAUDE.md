# CLAUDE.md

Guidance for AI coding agents working in this repository.

## What this is

A macOS terminal (Swift app) with a Go terminal core (`termvimd`) that owns all PTYs,
and a React/xterm.js web client for paired remote devices. Read `docs/design.md`
first, then `docs/security.md` before touching anything remote-facing.

## Commands

```bash
scripts/build.sh [--universal]                 # full build → build/Termvim.app
scripts/dev-app.sh                             # fast debug rebuild into the bundle
(cd core && go vet ./... && go test -race ./...)
(cd apps/macos && swift build && swift test)   # swift test needs build/termvimd
(cd apps/web && npm run typecheck && npm test)
(cd apps/web && npx playwright test)           # needs build/termvimd, build/termvimctl, apps/web/dist
build/termvimbench --core build/termvimd       # core benchmarks
```

Run the app against a scratch data dir: `TERMVIM_DATA_DIR=/tmp/x build/Termvim.app/Contents/MacOS/Termvim`.

## Rules

- **Remote access stays off by default.** Never start a public tunnel (ngrok or
  Cloudflare) or use real credentials without the user's explicit permission. Tests use
  provider `none` (loopback).
- **Never log** terminal input or output, environment values, tokens or credentials.
  Logs and audit events are metadata only.
- **Admin operations are IPC-only** (`desktopRoutes` in `core/internal/server/router.go`).
  Never expose them through `serveAPI` or the WebSocket.
- **The QR or pairing link never grants access by itself.** Pairing requires desktop
  approval; tokens are single-use, short-lived, hashed, and only in URL fragments.
- **No long-lived credentials in URLs.** Cookies are `HttpOnly`, `SameSite=Strict`, and
  `__Host-`/`Secure` over HTTPS.
- **The core is the only process that spawns shells.** Clients attach to sessions.
- **Protocol changes** go in `docs/protocol.md` and in all three implementations
  (Go `internal/protocol`, Swift `TermvimKit/Wire.swift`, TS `src/protocol.ts`), with
  tests.
- **No mocks for completed features, no invented benchmark or test results.** Run the
  tests after each meaningful change and report failures as they are.
- **Do not weaken** CSP, Origin/Host checks, CSRF, rate limits or read-only enforcement
  to make something easier.
- **No root.** Never request Full Disk Access, Accessibility or similar permissions.
- **When stopping processes, stop only the ones you started** (by pid).

## Gotchas

- SwiftTerm's `TerminalView.resize(cols:rows:)` does a soft reset. The app sizes
  terminals through the view's frame instead (`TerminalController.layoutTerminal`).
- Unix socket paths are limited to 104 bytes: use short temp dirs (`/tmp/x-XXXX`) in
  tests.
- `go build -o build/termvimd` fails if `build/termvimd` is a universal (lipo) file:
  delete it first.
- A resize makes the core resync every client with a snapshot (not a RESIZE frame);
  tests should wait for a snapshot at the new size.
- The main window uses `.windowStyle(.hiddenTitleBar)`: `TopBar` draws the title bar
  (tabs, drag area) in theme colours from `Chrome.swift`, sized from the real title
  bar by `WindowConfigurator`. Keep controls clear of the traffic lights.
- SwiftUI `.background(style)` extends into the safe area by default. Views that
  touch the title bar from below (banners, sliding panels) must use
  `.background(x, ignoresSafeAreaEdges: [])`, or they paint over the tabs.
- A `Button` given `.accessibilityElement(children: .ignore)` loses its press
  action: add `.accessibilityAction(.default, …)`.
- SwiftTerm 1.99.6 has no public screen accessor on macOS; `TermView.screen` reads it
  by reflection for VoiceOver. Check it after any SwiftTerm upgrade.
- The core sends a channel's first frame right after the `attach` response. Register
  the channel in `CoreConnection.send`'s completion (reader thread), not after an
  `await`, or the frame is dropped and a pane sized by a phone stays blank.
- SwiftTerm's `scrollWheel` can't be overridden either. While a session has more rows
  than the pane, `TerminalHostView.hitTest` takes wheel events and `panViewer` moves
  over the hidden rows; check it after a SwiftTerm upgrade.
- macOS PTY reads are small (~170 B under load); keep the reader and the processor
  decoupled (`session.readLoop`).
- Menu commands must act on `TermvimCommands.target` (the key window's
  `WindowModel`), not on `@FocusedObject`, which may be nil just after a new
  terminal takes focus (the likely cause of ⌘W closing the whole window).
- SwiftUI may draw a closing pane once more after its controller was removed.
  `WindowModel.controller(for:)` must not attach a pane that is no longer in a tab, or
  the closed session stays attached and listed as "Ended" (`closePanes` also takes the
  panes out of the window before detaching).
- SwiftTerm's `becomeFirstResponder` can't be overridden from the app (it is not
  `open`); pane focus is tracked by KVO on `window.firstResponder`.
- Register `NSFullScreenMenuItemEverywhere` in `TermvimApp.init`;
  `applicationWillFinishLaunching` is too late.
- Terminals draw with Metal (`TERMVIM_METAL=0` for CoreText). Measure drawing with
  `scripts/bench-render.sh`.
- The cursor never blinks (`TermView.cursorStyleChanged` stores blinking styles as
  steady). In a full-screen window, Metal blink frames hold every drawable and each
  key down waits up to ~0.5 s behind SwiftTerm's render lock. Check fullscreen typing
  after a SwiftTerm upgrade before letting the cursor blink again.
- With Metal on, SwiftTerm draws in a subview that covers the terminal and cannot be
  first responder, so clicks would not focus a pane. `TermView.hitTest` sends those
  clicks to the terminal; check split-pane click focus after any SwiftTerm upgrade.
