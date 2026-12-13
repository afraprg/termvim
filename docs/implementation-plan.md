# Termvim — Implementation plan and status

Status as of 2026-12-13. "Verified" means exercised by an automated test or by hand
in the running app. Each item says which.

## Phases

| # | Phase | Status |
|---|---|---|
| 1 | Repository review, architecture, core language decision (Go, user's choice) | done |
| 2 | Core: PTYs, sessions, headless state, snapshots, resume, controller policy, backpressure, SQLite, IPC | done; Go tests incl. `-race` |
| 3 | Remote: web listener, pairing, devices, login sessions, CSP/CSRF/Origin/Host checks, tunnel providers | done; Go and Playwright tests; ngrok verified against the real service; Cloudflare **not** exercised (see limitations) |
| 4 | Web client: workspace tree, tabs, xterm.js (WebGL), mobile toolbar, reconnect/resume, fit/take control | done; Vitest and Playwright; checked by hand at 375×812 |
| 5 | macOS app: sidebar, tabs, splits, SwiftTerm, settings, profiles, themes, menu bar extra | done; checked by hand (below) |
| 6 | Remote access UI in the app: providers, Keychain, QR pairing, approval window, devices, audit | done; checked by hand with the local-only provider |
| 7 | E2E tests, benchmarks, packaging (universal .app, DMG) | done |
| 8 | Documentation and final report | done |
| 9 | AI assistant: design (`ai-agent.md`), shell integration and safe execution, policy, redaction, agent loop, Anthropic/OpenAI/ChatGPT providers, protocol in Go/Swift/TS, desktop and web panels, device AI grants | done; Go (`-race`), Swift, Vitest and Playwright tests with the mock provider; desktop panel checked by hand in a test copy; **no real provider was called** (see limitations) |

## Checked by hand in the running app

- **Shared session.** The desktop and a mobile browser shared one shell in both
  directions; remote badges appeared on the tab, sidebar and pane.
- **Size control.** The phone took control ("Fit"); the desktop showed the viewer
  banner above the terminal; typing on the desktop reclaimed control.
- **Full-screen programs across resizes.** vim drawn on the phone mirrored on the
  desktop, then redrew at the desktop's size, and the screens stayed identical. This
  found and fixed a divergence: resizes now resync clients by snapshot.
- **Pairing.** The QR code decoded to exactly the copied link; the approval window
  opened by itself with the matching code; approval works (denial is covered by Go tests).
- **Restarting the core.** Temporary devices were logged out.
- **Window redesign (2026-12-13).**
  - Title bar in the theme's colours with tabs in it; a single tab shows just the
    title. Checked with Termvim Dark and Termvim Light.
  - Sidebar "Show when needed": rail, sidebar sliding over the terminal with the
    filter focused, Esc closes it and returns focus to the terminal. "Keep open":
    docked sidebar; switching modes from the sidebar, the View menu and Settings.
  - Command palette: filtering, Return runs the top match (Split Down).
  - Split panes: the unfocused pane fades; a cols × rows indicator after resizes.
  - Accessibility tree: the terminal is a text area named "Terminal, <session>,
    <pane>", and the rail, sidebar and palette controls have labels.
- **Remote access redesign (2026-12-13),** with provider "none" and a browser on
  this Mac as the device:
  - Setup page: choosing a card (also through its accessibility action), Turn On.
  - Pairing card with a dimmed QR and "Open in Browser" for this-Mac-only.
  - Approval window: matching code, "Only chosen" sessions (Approve is disabled
    until one is chosen), approving.
  - Title bar chip: "Approve device…", "1 device connected", its popover; gone
    after Turn Off.
  - Device list with Connected now / Disconnect / Edit / Remove; activity in plain
    words.
  - Viewer banner while the browser controlled the size. This found and fixed a
    bug: the banner's background covered the title bar.
  - Settings → Appearance theme cards.
  - Not checked: the hover-only "Keep" button on temporary sessions (same action
    as the context menu), the menu bar item appearing and disappearing, and the
    setup page with a real tunnel provider.
- **Web client redesign (2026-12-13),** in a browser on this Mac at 375×812 and
  1280×800, paired through provider "none":
  - Pairing page: steps, code, countdown, approval; the token left the address bar.
  - Phone: the session list as the home screen, opening a session, the drawer,
    the options menu, the key bar and its "More" rows, the compose sheet (a
    command sent and run), sign-out confirmation (cancelled).
  - A view-only device: "View only" chip, no key bar.
  - An exited session: the overlay with Close Tab / Restart.
  - Two browsers on one session: the second showed "Sized for another screen";
    "Fit to this screen" moved the bar to the first.
  - Light and dark schemes; the pinned list at desktop width.
  - This found and fixed a bug: terminals opened after changing the text size or
    colour scheme were created with the old settings.
  - Not checked: a real phone (soft keyboard, safe areas, hold-to-repeat by
    touch; the repeat logic is covered by a unit test), VoiceOver or TalkBack,
    the reconnecting and offline bars, and the keyboard button (it toggles
    focus, which shows nothing without a soft keyboard).
- **Tabs and settings.**
  - New tab, split right, and the per-pane close button.
  - The Settings window; the theme applies live.
  - Unnamed sessions show "Terminal" with the shell title underneath.

## Known limitations

- **Cloudflare Tunnel against the real service was not exercised.** The provider is
  complete but was tested only with availability detection, because it needs the
  user's Cloudflare account and a configured tunnel.
- **ngrok was verified once against the real service** (2026-12-13, free account,
  with the user's authorization): the tunnel came up, and pairing, a shared session in
  both directions, read-only enforcement, revocation, reload and turning it off all
  worked through the public URL. That run found a bug: the agent session was tied to a
  context that ended when `Start` returned, so the tunnel died right after coming
  online. Fixed, with a regression test (`internal/tunnel/ngrok_test.go`). Not yet
  covered: ngrok reconnecting after a network drop, reserved domains, paid-plan
  features.
- **Not end-to-end encrypted.** The tunnel provider terminates TLS. Stated in the UI
  and in `security.md`.
- **Not notarized.** Signing and notarization are scripted but need a Developer ID.
- **Intel.** The universal build compiles and links for x86_64 (`lipo` verified) but
  was not run: the development Mac has no Rosetta and no Intel hardware.
- **Snapshot fidelity.** Scroll margins, character sets, the current SGR pen and the
  main screen behind an active alternate screen are not reproduced; programs redraw
  them on their next update. After an output flood of more than 1000 lines in 250 ms,
  late joiners get only the newest scrollback.
- **Throughput** is bound by the headless emulator (38.5 MiB/s vs 78.8 MiB/s raw PTY).
- **Sessions do not survive the core.** Quitting Termvim ends its shells, as in other
  terminals; saved sessions come back stopped and start new shells. A process
  supervisor (launchd agent) could keep them alive later.
- **Shortcuts** are fixed (except the assistant's, set in Settings → AI); the Settings
  pane lists them.
- **Web OSC 52.** The web client ignores clipboard writes from programs; paste works.
- **VoiceOver was not run.** The accessibility tree was checked (roles and labels),
  but spoken output and screen review were not tried with VoiceOver turned on.
- **SwiftTerm screen access.** SwiftTerm 1.99.6 has no public accessor for its screen
  model on macOS; the terminal's accessibility reads it by reflection
  (`TermView.screen`). Re-check this when upgrading SwiftTerm.
- **UI automation.** The macOS UI has no XCUITest suite; UI behaviour was checked by
  hand. Not checked by hand: drag and drop in the sidebar, multi-window state
  restoration, and the menu bar extra's menu.

- **AI providers were not called for real.** Anthropic and OpenAI clients are tested
  against local servers speaking their streaming formats; the ChatGPT sign-in against
  a fake issuer. Run each once with your own key or account. See `ai-providers.md` for
  what is not offered (Claude.ai subscriptions, Claude OAuth) and why.
- **AI shell integration** covers zsh and bash started by Termvim. fish, nested
  shells over `ssh`/containers without integration, and line-editor plugins that
  rewrite typed input make the assistant refuse to run commands rather than guess.
- **AI panel text direction.** Persian is supported in prompts and replies (the web
  panel sets `dir="auto"`); the macOS panel aligns text by the app's layout direction,
  not per message.

## Remaining work (suggested order)

1. **Run a real Cloudflare Tunnel once** with your own account; fix what it finds.
   For ngrok, test a network drop and reconnect.
2. **Developer ID signing and notarization;** publish the DMG.
3. **XCUITest smoke tests** for tabs, splits, sidebar operations and the pairing
   window.
4. **Async headless emulator:** let the live stream run ahead of the emulator, so
   throughput approaches the raw PTY rate and snapshots wait for the emulator to
   catch up.
5. **Try the app with VoiceOver users**, and tune spoken output (what to skip, how
   much to read).
6. **Configurable shortcuts.**
7. **Optional OSC 52 for the web,** with a confirmation like the desktop's.
8. **Auto-update** (Sparkle, EdDSA), updating the app and core together.
8. **Optional session persistence** across app restarts (launchd-supervised core).
