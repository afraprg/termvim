# Termvim — Architecture

Termvim is a native macOS terminal with shared desktop/browser sessions and opt-in
remote access. This document records the architecture and the decisions behind it.

## 1. Components

```mermaid
flowchart LR
  subgraph Mac["macOS (user account, no root)"]
    App["Termvim.app<br/>Swift · SwiftUI · AppKit · SwiftTerm"]
    Core["termvimd (Go sidecar)<br/>PTYs · sessions · auth · SQLite · tunnels"]
    Shells["Shell processes<br/>zsh / bash / fish / custom"]
    DB[("SQLite<br/>metadata only")]
    KC[("Keychain<br/>tunnel credentials")]
    App -- "Unix socket IPC (admin)<br/>0600 + peer-uid + token" --> Core
    App -- "SecItem" --> KC
    Core -- "PTY master" --> Shells
    Core --> DB
  end
  Browser["Browser on Mac<br/>http://127.0.0.1:port"] -- "HTTP + WS (paired devices only)" --> Core
  Phone["Phone / tablet / other desktop<br/>React · xterm.js"] -- "HTTPS + WSS" --> Edge["Tunnel edge<br/>(ngrok / Cloudflare)<br/>TLS terminates here"]
  Edge -- "tunnel" --> Core
```

| Component | Responsibility |
|---|---|
| `apps/macos` | Windows, sidebar, tabs, split panes, SwiftTerm rendering, preferences, pairing approval, device management, Keychain, notifications. Owns no PTYs. |
| `core` (`termvimd`) | The single authority for terminal sessions: PTY processes, headless terminal state, attach/detach, controller policy, persistence, authentication, the remote web server, tunnel providers. |
| `apps/web` | React + xterm.js client served by the core. Same workspace tree and tab model as the desktop. |
| `core/internal/agent` | The AI assistant: one conversation per session, the agent loop, the approval policy, redaction and the provider clients. It runs commands only through the session manager's shell-integration executor. See [`ai-agent.md`](ai-agent.md). |

The desktop app and the browser speak **the same session protocol** (`docs/protocol.md`).
The desktop uses it over a Unix domain socket, the browser over a WebSocket. Both are
just clients of the core, so "desktop and browser share a shell" is the default
behaviour, not a special case.

## 2. Key decisions

### 2.1 Go instead of Rust for the core

The spec prefers Rust (Tokio/Axum/portable-pty). Rust was not installed on the
development machine and disk space was limited; Go 1.27 was installed. On the user's
instruction, the core is written in Go:

| Concern | Rust plan | Go implementation |
|---|---|---|
| PTY | portable-pty | `github.com/creack/pty` (MIT), the de-facto Go PTY library |
| Async I/O | Tokio | goroutines on the runtime netpoller |
| HTTP/WS | Axum | `net/http` + `github.com/coder/websocket` (ISC) |
| SQLite | rusqlite | `modernc.org/sqlite` (BSD-3, pure Go, no cgo) |
| Headless VT | (vte/alacritty_terminal) | `charm.land/cvt` (MIT) |
| ngrok | ngrok-rust | `golang.ngrok.com/ngrok/v2` (MIT, official SDK) |
| Binary | static, ~5 MB RSS | static; measured 20 MiB RSS with one idle session (`docs/performance.md`) |

Trade-offs: a slightly larger idle footprint (GC heap) and no compile-time data-race
guarantees (mitigated with `go test -race`). Gains: fast builds, a single static binary
with no cgo (trivial universal build with `lipo`), and an official ngrok SDK so the
tunnel runs in-process with no third-party binary to redistribute.

### 2.2 Sidecar + Unix socket, not FFI

The core is a child process of the app (`Contents/MacOS/termvimd`). The app reads
one JSON "ready" line from its stdout (socket path), then talks over a Unix
socket. There is no FFI and no shared memory. The core exits when the app's stdin
pipe closes, so it can never be orphaned.

Admin IPC is reachable only through a `0600` socket inside a `0700` directory. The core
checks the peer UID (`LOCAL_PEERCRED`) and a random token from a `0600` file. The web
listener and tunnels serve a **separate HTTP handler**, which has no route to any
admin operation (pairing approval, device management, tunnel control, preferences).

### 2.3 Rendering

- Desktop: SwiftTerm `TerminalView` (MIT; AppKit; CoreText/Metal rendering), driven
  as a "headless backend": bytes from the core go into `feed(byteArray:)`, and
  keystrokes come back via `TerminalViewDelegate.send`. No `LocalProcess`.
- Web: xterm.js with the WebGL addon, falling back to the DOM renderer.
- Core: `charm.land/cvt` as a **headless** emulator, used only to build
  snapshots and to answer terminal queries when no client controls the session.

No terminal engine is written from scratch.

### 2.4 Session state synchronisation

Replaying raw output is not enough: Claude Code, vim and htop redraw incrementally, so
a late joiner would see garbage. Every session therefore keeps:

1. **A headless emulator** fed with every byte, giving the current screen, scrollback,
   cursor, alternate-screen state and modes.
2. **A raw ring buffer** (up to 1 MiB, grown on demand), indexed by absolute stream offset.

The PTY is drained by a reader goroutine into a bounded 1 MiB queue; a second
goroutine feeds the emulator, ring and clients in batches. macOS PTYs return
small reads (~170 bytes under load) and have a small kernel buffer, so processing
inline would stall the program while the emulator runs. When the queue is full the
reader stops reading, so a program that outpaces the emulator is throttled by the PTY
as usual.

**Scrollback compaction.** The emulator stores cells (~115 bytes each), so 5000 lines
of 111-column text would cost ~64 MiB per session. The emulator keeps at most
1000 scrollback lines as cells; at most 250 ms after lines scroll off, they are
rendered to compact ANSI text (bounded to the scrollback limit and 2 MiB) and the
cells are freed. With full scrollback a session's emulator now uses ~6 MiB, most of
it a fixed parser buffer. If more than 1000 lines arrive between two compactions,
older history is dropped so the scrollback stays contiguous. `ESC[3J` clears both.

```mermaid
sequenceDiagram
  participant P as PTY
  participant S as Session (core)
  participant D as Desktop
  participant W as Browser
  P->>S: output bytes (split on escape-sequence boundaries)
  S->>S: emulator.Write · ring.Write · offset += n
  S-->>D: OUTPUT(ch, offset, bytes)
  W->>S: attach(session, resumeOffset?)
  alt resumeOffset still inside ring
    S-->>W: OUTPUT(ring[resumeOffset:])
  else new client or too old
    S-->>W: SNAPSHOT(offset, cols, rows, ANSI screen + scrollback + modes)
  end
  S-->>W: OUTPUT(ch, offset, bytes) ... (same stream as desktop)
  W->>S: INPUT(ch, bytes)
  S->>P: write
```

- The snapshot is a byte stream that rebuilds the state on a **reset** client
  terminal of the PTY size. It contains the scrollback tail, the
  alternate-screen switch, the screen cells with SGR, the cursor position/style/visibility,
  and the input modes (DECCKM, keypad, bracketed paste, mouse tracking/encoding,
  focus events). Mouse tracking (9, 1000–1003) and mouse encoding (1005, 1006, 1015)
  are each one setting, followed as terminals do: only the current mode is set, and
  none is reset, because resetting any tracking mode turns tracking off in xterm,
  SwiftTerm and xterm.js. The cursor's visibility is always sent: SwiftTerm's reset
  keeps a hidden cursor hidden.
- The snapshot and the live stream share one lock, so a snapshot at offset *N* is
  always followed by exactly the bytes from *N*.
- The PTY reader never sends a frame that ends inside a UTF-8 sequence or an escape
  sequence (`splitSafe`). Every offset is a valid resume point.

### 2.5 Backpressure and slow clients

The PTY reader never blocks on clients. Each attachment has a bounded pending
queue (2 MiB). Output is appended under the session lock, and consecutive chunks are
coalesced into one frame. Each connection's single writer goroutine drains the queue,
which naturally batches output while the socket is busy. When a client falls
more than 2 MiB behind, its queue is dropped and it gets a fresh **snapshot** instead.
A slow phone on a bad network never slows the desktop or the shell.

**Resizes resynchronise every client with a snapshot.** Terminal emulators reflow
differently on resize (or not at all), and a program redraws after `SIGWINCH` with
relative cursor movement. If each client resized its own screen, their screens would
diverge (seen with the shell prompt on a phone resize). Instead, every attachment
drops its queue and gets a snapshot at the new size from the core's emulator, built
lazily when its writer next drains, so a burst of resizes costs one snapshot per
client. The `RESIZE` frame remains in the protocol for compatibility but is not sent.
Because every client sees the core's screen, the core's emulator shrinks like xterm and
SwiftTerm: when rows go at or above the cursor's, the top lines scroll into the
scrollback and the cursor keeps its line (`vtstate.Terminal.Resize`).

### 2.6 Size and control policy

One PTY has one size. Each session has at most one **controller** attachment:

- Only the controller's `resize` is applied. Passive viewers render at the PTY size
  (the web client scales its font to fit or lets you pan; the Mac app keeps the newest
  lines in view and the wheel moves over rows that do not fit, see `ViewerViewport`).
- A client becomes controller by attaching with `takeControl` while no controller
  exists, by explicit `control.take`, or (desktop only) by typing into the session.
- Read-only attachments can never be controller or send input.
- The controller's terminal answers terminal queries (DA, DSR/CPR, DECRQM, OSC
  colour queries). Non-controllers suppress their replies (xterm.js parser hooks;
  SwiftTerm: replies generated during `feed` are dropped). With no controller, the core's
  headless emulator answers. This prevents duplicate replies when several clients are
  attached.

### 2.7 Session model

```mermaid
stateDiagram-v2
  [*] --> Stopped: definition created / loaded from DB
  Stopped --> Running: start (spawn PTY)
  Running --> Exited: process exits (exit code recorded)
  Exited --> Running: restart (new process, same definition)
  Running --> Stopped: terminate (explicit; SIGHUP→SIGTERM→SIGKILL)
  Exited --> [*]: ephemeral && no attachments
  Stopped --> [*]: delete
```

- A **session definition** (name, group, profile, cwd, icon, colour) is persisted unless
  it is *ephemeral* (⌘T terminals). Ephemeral sessions disappear once they have
  exited and nothing is attached. "Keep in sidebar" turns them into saved sessions.
- A **running session** lives only as long as the core. After a crash or restart,
  definitions come back as *Stopped*. Starting one spawns a **new** shell; nothing claims
  to restore a dead process.
- Closing a tab only detaches. Terminating is a separate, explicit action. The
  "close tab terminates ephemeral sessions" behaviour is a preference.
- In the app, a shell that ends by itself (`exit`, ⌃D) closes its pane, and the tab with
  its last pane. The pane stays, with Restart and Close, when the session was ended
  with Terminate in the app, or when the shell failed within 2 s of starting. A non-zero
  code alone does not count as a failure: `exit` passes on the last command's status.
- Groups form a tree (`parent_id`); top-level groups are shown as *workspaces*.

### 2.8 Remote access

- Off by default. Enabling it starts the local web listener on `127.0.0.1` (with a Host
  header allow-list against DNS rebinding) and, optionally, a tunnel.
- **Each tunnel gets its own listener** (ngrok: an in-process SDK listener; Cloudflare: a
  dedicated loopback port for `cloudflared`). Requests are tagged with how they arrived
  by the listener that accepted them, never by headers.
- Disabling remote access stops the tunnel and the listeners, closes every web
  connection, and invalidates the login sessions of non-trusted devices.
- Pairing, devices, the threat model and TLS trust are described in `docs/security.md`.

```mermaid
stateDiagram-v2
  [*] --> Stopped
  Stopped --> Starting: enable(provider, creds from Keychain)
  Starting --> Online: public URL discovered
  Starting --> Error: auth/config/binary error
  Online --> Reconnecting: edge connection lost
  Reconnecting --> Online: reconnected (URL may change → QR refreshed)
  Reconnecting --> Error: retries exhausted
  Online --> Stopped: disable (close web conns, invalidate temp sessions)
  Error --> Starting: retry
  Error --> Stopped: disable
```

### 2.9 Persistence

SQLite (`~/Library/Application Support/Termvim/termvim.db`, WAL, `user_version`
migrations) stores groups, session definitions, profiles, settings, window layout,
devices, hashed login-session tokens, and metadata-only audit events. **No terminal
output or input is ever persisted.** Tunnel credentials live in the Keychain, owned by
the app, and are passed to the core in memory only when a tunnel starts.

### 2.10 macOS window and accessibility

The window is mostly terminal, as in Ghostty. Termvim's own chrome sits around it:

```mermaid
flowchart LR
  subgraph Window
    direction TB
    TopBar["Title bar: tabs (or the title, with one tab), + — theme colours"]
    subgraph Body[" "]
      direction LR
      Side["Sidebar: docked ('Keep open')<br/>or rail + sliding panel ('Show when needed')"]
      Panes["Terminal panes<br/>(unfocused split faded)"]
    end
  end
  Palette["Command palette ⇧⌘P"] -.-> Window
```

- **Chrome follows the theme.** `Chrome.swift` derives every colour of the title bar,
  tabs, rail and sidebar from the terminal theme, and sets the window's appearance
  (dark/light) to match. Increase Contrast strengthens separators and secondary text.
- **The navigator blends into the terminal.** The rail and the docked sidebar use
  `chrome.sidebar`: the terminal background with a faint tint (7 % black on dark
  themes, 2 % on light), and no line beside the terminal. The line comes back only
  with Increase Contrast (`chrome.sidebarEdge`), on the resize handle while the
  pointer is on it, and on the sliding sidebar, which floats over the terminal.
- **Sidebar modes.** "Show when needed" (default) shows a rail with a badge per
  workspace, + for a new workspace, remote access and settings; the full sidebar
  slides over the terminal (⌃⌘S, or "Show in Sidebar" on a badge) and closes on Esc,
  a click outside or opening a session. "Keep open" docks it, resizable. The mode is
  a preference shared by all windows.
- **Workspaces have their own tabs.** A tab belongs to the workspace of its first
  pane's session, and the title bar shows only the current workspace's tabs.
  Clicking a badge in the rail, ⌃⌘1–9 or ⌃⌘↓/↑ switches workspace and returns to the
  tab it showed last; a workspace with no open tabs gets a new terminal. Opening a
  session from another workspace (sidebar, palette) switches to it. Closing the last
  tab of a workspace shows its empty state while other workspaces have tabs in the
  window; closing the window's last tab closes the window (the app keeps running,
  and a click on its Dock icon opens a new window: `applicationShouldHandleReopen`).
  New workspace: ⌃⌘N or + in the rail, then a terminal opens in it. With more than one
  workspace the single-tab title starts with the workspace name.
- **Workspace shortcuts are shown in the rail.** Under each badge, ⌃⌘1–8 by place
  and ⌃⌘9 on the last one (as ⌘9 picks the last tab); with more than nine, the ones
  in between have none. The hint uses the tabs' ⌘1 style: small and quiet, brighter
  for the current workspace and on hover, and all hints light up while ⌃⌘ is held.
  The current-workspace bar stays level with the badge, not the badge and hint.
- **Menu commands act on the key window.** `TermvimCommands` finds the key window's
  `WindowModel` (`WindowModel.model(for:)`, registered by `WindowConfigurator`),
  not SwiftUI's focused value, which may be missing right after a new terminal takes
  focus; ⌘W then fell through to closing the whole window. ⌘W is "Close" (pane, or
  the tab when it has one pane); macOS's own Close items are removed.
- **Rendering.** Terminals draw with SwiftTerm's Metal renderer. CoreText drawing on
  the main thread could not keep up with full-screen programs and made typing lag
  (see `performance.md`). If Metal cannot start, the view stays on CoreText;
  `TERMVIM_METAL=0` forces CoreText.
- **Command palette.** Every window action and every session by name, fuzzy-matched,
  fully keyboard-driven.
- **Remote access is always visible while it is on.** A chip in every window's title
  bar (`RemoteChip`) says "Remote on", "N devices connected" or "Approve device…";
  its popover lists devices and has Disconnect and Turn Off. The menu bar item
  appears only while remote access is on or a device waits. Orange always means
  "someone else is in this terminal" (chip, pane badge, session row, rail dot).
- **Remote Access window: one page, two states.** Off: three steps, a card per way
  of reaching the Mac (its settings appear when selected), what protects the
  connection, one button. On: devices, pairing, recent activity. Audit events are
  shown as sentences (`ActivityLine` in TermvimKit).
- **Approving a device** happens in one place, the approval window. The code to
  compare comes first and largest. Approve has no keyboard default and is disabled
  for 1.5 s after the request appears, because the window can open while the user
  is typing elsewhere.
- **A sidebar row says what the terminal is and what it is doing, in words.**
  The title is the name someone gave it, otherwise the folder it is in ("api",
  "Home"), since unnamed sessions were all "Terminal". The line under it reads
  "Running npm run dev · 12m", "Idle 2h · last: git status", "Idle · failed: git
  push", "Not running · ~/notes" or "Ended with exit code 2". The mark repeats the
  state by shape as well as colour: filled (busy), ring (idle), exclamation (the
  last command failed), dashed (not running), cross (ended). The wording lives in
  `SessionSummary` (TermvimKit), is the same for VoiceOver in full words, and is
  unit tested.
- **The sidebar lists workspaces, and says what each is doing.** A row has a mark
  for the state that matters most, the name, a line such as "2 running · 1 done ·
  1 idle" (`WorkspaceSummary`, unit tested), and on the right either how many
  sessions wait for you or its ⌃⌘ shortcut. The current workspace is highlighted
  with its groups and sessions under it. "Done" and "failed" mean a command finished
  while its session was not on screen (`AppModel.unseenFinished`); the mark goes
  once the session is shown or runs again, and the rail shows the same count. "Go
  to…" at the top opens the command palette, which finds sessions by name,
  command and folder.
- **Temporary sessions** (⌘T; they end with their tab and leave the list) show "Keep" on hover;
  saved ones carry a small bookmark. Type style (the old italics) no longer
  carries meaning; the tooltip and VoiceOver say "temporary" or "saved".
- **Backgrounds next to the title bar** must pass `ignoresSafeAreaEdges: []`:
  SwiftUI style backgrounds extend into the title bar's safe area by default and
  would paint over the tabs.
- **Splits.** A tab's panes form a tree (`SplitNode` in TermvimKit): any pane can
  be split again, right (⌘D) or down (⇧⌘D), as in iTerm and Ghostty. ⌥⌘ arrows
  move to the pane next to the focused one by position on screen. ⌘W closes the
  focused pane and the pane that grows into its space takes the focus. Dividers
  are dragged, or adjusted with VoiceOver. Tabs saved before splits could nest
  are read into the tree.
- **Rail width.** The rail is as wide as the traffic lights, with the same margin
  on both sides, measured from the window's buttons; tabs start where the rail
  ends.
- **Accessibility.**
  - Every icon-only control has a VoiceOver label.
  - Tabs and sessions are single elements with state in their label (status,
    remote devices, temporary) and actions (close, rename, pin, keep, delete).
  - Status is shown by shape as well as colour.
  - Reduce Motion turns slides into fades.
  - The terminal is exposed as a read-only text area: one line per row, insertion
    point at the cursor.
  - With VoiceOver on, completed output lines in the focused terminal are spoken
    (`OutputLines` strips escape sequences). The echo of a typed command and
    full-screen programs are skipped.

### 2.11 Web client layout

The web client is used mostly on a phone, one-handed, with a soft keyboard taking
half the screen. Every pixel of chrome costs terminal rows, so:

- **The session list is the home screen** on a phone. Once a session is open the
  list is a drawer; on a computer (900 px or wider with a mouse) it is a column
  beside the terminal. Rows are titled by name, or by folder for unnamed sessions,
  and say what the terminal is doing ("Running npm run dev", "Idle · last: git
  status"), with the state by shape and colour as on the Mac. They also show other
  remote devices in orange (never this one) and "Open" for sessions already in a
  tab here.
- **One bar above the terminal:** sessions button, tabs, and an options menu (new
  terminal, text size, shrink to fit, screen reader support).
- **Status appears only when something is wrong.** "Connected" is not shown; a bar
  appears for connecting (after a short delay), reconnecting and offline. A hidden
  `role="status"` element always carries the state for screen readers and tests.
- **"Sized for another screen · Fit to this screen"** appears when another client
  controls the size and this device may take it, the same wording as the Mac's
  banner. View-only devices get a "View only" chip and no key bar: nothing is
  shown that cannot be used.
- **Key bar.** One row of nine equal keys that never scrolls: Esc, Ctrl, Tab, the
  four arrows, More, Keyboard. Keys are 44 px tall. Arrows and paging keys repeat
  while held. "More" adds rows for Alt, Home/End/PgUp/PgDn, the symbols that are
  slow to reach on a phone keyboard (`~ / | - _ \ $` and the backtick), Paste and
  Compose.
  Buttons keep focus in the terminal so the soft keyboard does not close.
- **Assistant** (devices with an AI grant): docked under the terminal in the same
  column, as on the Mac, so the terminal shrinks rather than being covered. Each
  session has its own open/collapsed state. The drawer's top edge drags (60 % of
  the height by default on a phone, 45 % elsewhere); collapsed, it is one input line
  with a short status ("Approve", "Answer" or a spinner). A question or approval
  reopens it. On a phone the key bar gives way while the conversation is open and
  comes back when it is collapsed; this does not follow input focus, which would
  move the dock under a tap.
- **The conversation (Mac and web, same rules):**
  - Before anything is said the dock is only as tall as its hint and three
    suggestions, which fill the message box; it takes its share of the pane once
    there is a conversation.
  - Replies are laid out: headings, lists, quotes and code blocks (with Copy), bold,
    italic and inline code. A table keeps its columns in fixed-width type. A link is
    never clickable: its address is shown after its words (see `ai-agent.md`).
  - A command appears once. While it waits it is the approval card (the command,
    why the assistant wants it, and "Asks because it …"); afterwards it is one
    compact card: status mark, command, purpose, who approved it, and a pill with
    the outcome ("ok · 2.0 s", "exit 1", "denied") that opens the output.
  - The conversation follows new text only while you are at the bottom; scroll up
    and it stays put. Your own message and anything waiting for you come into view.
  - A provider error is a card with "Try Again", which sends your last message
    again. While the assistant works with nothing streaming, the last line says what
    it is doing ("Thinking…").
  - The header says when it asks ("asks before risky commands"), not the mode's name.
  - Text is capped at 860 px wide in a wide pane; the composer lines up with it.
- **Pairing page:** three named steps, the code large, a countdown, and a failure
  message that says how to get a new code.
- **Destructive or surprising actions ask first:** sign out confirms in place;
  errors are shown in the page, not in `alert()`.
- Icons are inline SVG (`Icon.tsx`): text glyphs such as ☰ or ⌨ render differently
  on every phone. Both colour schemes follow the system; `prefers-reduced-motion`
  removes the slides.

## 3. Repository layout

```
apps/macos     Swift package: TermvimApp (app), TermvimKit (protocol client, models), tests
apps/web       React + TypeScript + Vite + xterm.js; e2e/ holds the Playwright tests
core           Go module: cmd/{termvimd,termvimctl,termvimbench},
               internal/{protocol,ptyproc,vtstate,session,store,auth,server,tunnel,ipcclient}
docs           design, security, protocol, performance, development, distribution, implementation plan
scripts        build.sh, dev-app.sh, package-dmg.sh, bench-app.sh, make-icons.sh,
               render-icon.swift, dmg-layout.swift
```

There are no microservices: one app, one sidecar, one bundled static web build.
