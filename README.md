<p align="center">
  <img src="apps/web/public/icon.svg" width="96" alt="Termvim icon">
</p>

<h1 align="center">Termvim</h1>

<p align="center">
  <b>The Mac terminal for working with AI coding agents.</b><br>
  Run Claude Code, Codex and your own shells side by side. Let them work,<br>
  walk away, and check in from your phone.
</p>

<p align="center">
  <a href="https://afraprg.github.io/termvim/"><b>afraprg.github.io/termvim</b></a>
</p>

<p align="center">
  <a href="https://github.com/afraprg/termvim/releases/latest/download/Termvim.dmg">
    <img src="docs/images/download-macos.svg" width="320" alt="Download Termvim for macOS">
  </a>
</p>

<p align="center">
  <a href="https://github.com/afraprg/termvim/releases/latest/download/Termvim.dmg">⬇️ Termvim.dmg</a>
  &nbsp;·&nbsp; macOS 14 or later &nbsp;·&nbsp; universal app (tested on Apple Silicon)
  &nbsp;·&nbsp; <a href="https://github.com/afraprg/termvim/releases">Release notes</a>
</p>

![Claude Code and Codex running in split panes on the left, and Termvim's assistant fixing a failing test on the right, with three workspaces in the narrow bar on the far left](docs/images/hero.png)

<p align="center"><i><code>claude</code> and <code>codex</code> each in their own pane, while Termvim's built-in assistant finds and fixes a failing test next to them. Each project gets its own workspace (P, W, M on the left).</i></p>

### See it in a minute

<p align="center">
  <a href="https://afraprg.github.io/termvim/demo.mp4"><img src="docs/images/demo.jpg" width="720" alt="Play the 56-second Termvim demo video"></a>
</p>

<p align="center"><i>Agents side by side, the assistant fixing a failing test, a new tab and workspace, then the same sessions on a phone. 56 seconds, no sound. The assistant run is a scripted demo.</i></p>

## Why Termvim

**🤖 One window for all your agents.** Put `claude`, `codex` and your dev server in split
panes and see them all at once. The sidebar shows which terminals are busy, which are
idle, and which command just failed, so you know where to look without clicking
through tabs.

**🔒 Your sessions keep running.** Every shell runs in the background. Keep a session,
then close its tab or even the window, and a long agent run carries on. Open it again
from the sidebar later and it's exactly where you left it.

**📱 Check in from your phone.** Your agent stopped to ask something while you were
away from your desk? Open the same live session on your phone, read what happened and
answer it. The key row has Esc, Ctrl, Tab and the arrows, so menus and prompts work.
No app to install: your phone's browser is enough.

**✨ A built-in assistant that shows its work.** Press ⌘I in any terminal and ask "why
did this fail?" or "fix the tests". It runs commands in that terminal, where you can
see them, explains what it found, and asks before anything that changes things.

**⚡ Native, fast and quiet.** Built in Swift for the Mac, drawn with Metal. Splits,
workspaces, profiles, themes, a command palette and VoiceOver support. No account, no
tracking, no admin rights.

## Made for days like this

- Start a big refactor in `claude`, have `codex` review another branch next to it, and
  keep an eye on both while your tests run in a third pane.
- Leave a long task running, go for lunch, and approve its next step from your phone.
- Ask the assistant why a build failed instead of scrolling back through hundreds of
  lines.
- Keep one workspace per project, each with its own tabs and splits, and switch with
  ⌃⌘1–9.

## Install

1. [Download `Termvim.dmg`](https://github.com/afraprg/termvim/releases/latest/download/Termvim.dmg)
   and open it.
2. Drag **Termvim** to **Applications**.
3. Open Termvim. This build isn't notarized by Apple yet, so macOS blocks the first
   launch. Open **System Settings ▸ Privacy & Security**, scroll down and choose
   **Open Anyway** next to Termvim. You only need to do this once. To do it from a
   terminal instead:

   ```bash
   xattr -dr com.apple.quarantine /Applications/Termvim.app
   ```

**Updates:** Termvim checks for a new release at most once a day and shows a dialog
when one is out. **Download** opens the release page; nothing installs without you. Use
**Termvim ▸ Check for Updates…** to check now, or turn the daily check off in
**Settings ▸ General**.

## Getting started

Termvim works like the terminal you know. These shortcuts get you most of the way:

| To | Do this |
|---|---|
| Open a tab, split right, split down | ⌘T, ⌘D, ⇧⌘D |
| Move between panes | ⌥⌘ and an arrow key, or click the pane |
| Close a pane, or the tab if it has one pane | ⌘W (asks first if a program is running) |
| Close a tab, close the window | ⌥⌘W, ⇧⌘W |
| New workspace | ⌃⌘N, or **+** in the left rail |
| Switch workspace | ⌃⌘↑ / ⌃⌘↓, ⌃⌘1–9, or click it in the rail |
| Switch tab | ⇧⌘[ / ⇧⌘], ⌘1–9 |
| Show the sessions sidebar | ⌃⌘S (**View ▸ Keep Sidebar Open** keeps it there) |
| Find any action or session | ⇧⌘P (command palette) |
| Find text | ⌘F, then ⌘G / ⇧⌘G |
| Text size | ⌘+, ⌘-, ⌘0 |
| Full screen | ⌘Return |
| Ask the assistant | ⌘I, or ✦ in the title bar |
| Remote Access | ⇧⌘R, or the antenna at the bottom of the sidebar |

**Temporary or saved?** A new tab (⌘T) is temporary: closing it ends the shell and it
leaves the list. To keep a session, choose **Keep** next to it in the sidebar. Closing
a saved session's tab only hides it, and the shell keeps running. You can change this in
**Settings ▸ General ▸ When closing a tab**.

## The assistant

![Termvim with the sidebar hidden: vim on the left, and on the right the assistant has found why the tests failed, fixed it with your approval, and checked that they pass](docs/images/assistant.png)

Set it up once in **Settings ▸ AI**: add an API key from Anthropic or OpenAI, or sign in
with ChatGPT. The key is kept in your Keychain. Then press **⌘I** in any terminal and
say what you want, for example "why did the last command fail?" or "run this
project's tests and fix what breaks".

- It works in **the terminal you're looking at**. Each command appears there as if you
  had typed it, and the panel shows the plan, the commands and their results.
- It **asks before commands that could change things**, and always before high-risk
  ones such as deleting files, `sudo`, or reading secrets. You see the exact command
  and why it's asking, then choose **Run Once**, **Always Allow in This Conversation**,
  or **Deny**. The panel's **⋯** menu can make it ask before every command.
- It never types into a running program or a half-typed command line. It waits for
  the prompt.
- Before anything is sent to the AI provider, output is trimmed and secrets in it
  (keys, tokens, passwords) are masked.

Usage is billed by your provider. Termvim adds no charges of its own.

## Your terminal on your phone

Pair your phone once, then check on your agents, answer their questions or run a quick
command from anywhere. It runs in the phone's browser, so there is no app to install.

<p align="center">
  <img src="docs/images/phone-pair.png" width="200" alt="iPhone pairing screen showing the code 860 659">
  &nbsp;&nbsp;
  <img src="docs/images/approve-device.png" width="400" alt="The Mac asks whether to approve Safari on iPhone and shows the same code, 860 659">
</p>
<p align="center">
  <img src="docs/images/phone-home.png" width="200" alt="The session list on an iPhone: claude, weather and dev server">
  &nbsp;&nbsp;
  <img src="docs/images/phone-term.png" width="200" alt="Claude Code running on an iPhone, with a request typed in and Esc, Ctrl, Tab and arrow keys above the keyboard">
</p>
<p align="center"><em>Top: the phone shows a code and you approve it on your Mac. Bottom: your sessions, and Claude Code running on the phone.</em></p>

1. Press **⇧⌘R** and choose how devices reach your Mac:
   - **ngrok**: a public address. Needs a free ngrok account and its authtoken.
   - **Cloudflare Tunnel**: a public address. Needs `cloudflared` (`brew install cloudflared`).
   - **This Mac only**: for trying it out in a browser on the same Mac.
2. Choose **Pair a Device** and scan the QR code with your phone. The link works once,
   for two minutes.
3. Check that the code on the phone matches the one on your Mac, then choose:
   - whether it **can type** or only **view**
   - **all sessions** or only the ones you pick
   - paired for **8 hours** or **30 days**
4. While Remote Access is on, the title bar and the menu bar show it, along with how
   many devices are connected. Click it to disconnect a device or turn Remote Access off.

Remote Access is **off until you turn it on**, and scanning the QR code is never
enough: each device needs your approval on the Mac. Tokens and keys stay in your
Keychain. With ngrok or Cloudflare, the tunnel provider can see the traffic (it isn't
end-to-end encrypted). See the [security notes](docs/security.md) for details.

## Questions

**Does it work with Claude Code, Codex and other agents?** Yes. They're terminal
programs, and Termvim runs them like any other: `claude`, `codex`, or whatever you use.
Run each in its own pane or tab. Keep the session (**Keep** in the sidebar) and it
carries on when you close its tab or the window, until you quit Termvim.

**Do I need the assistant to use Termvim?** No. It's off until you add a key, and
Termvim is a complete terminal without it.

**Do I need an app on my phone?** No. Pairing opens Termvim in your phone's browser.

**Is it free?** Yes, and open source under the MIT license. If you use the assistant,
your AI provider bills you for what it uses.

**Can I use Touch ID instead of my password for `sudo`?** Yes, if you want to. It's a
macOS setting that's off by default. Open **Settings → General → Touch ID for sudo**,
copy the one-line command and run it once in a terminal; macOS asks for your password
one last time. The same place shows whether it's on and how to turn it off. Termvim
only reads `/etc/pam.d/sudo_local` and never changes it for you.

## Privacy

Termvim has no accounts, analytics or tracking. It connects to the internet only:

- for Remote Access, while it is on
- to the AI provider you set up, while the assistant is working
- once a day, to check GitHub for a new release (you can turn this off)

Logs record events (a device connected, a session started), never what you type or
what a terminal shows.

## Uninstall

Delete Termvim from Applications. To also remove your sessions, settings and paired
devices, delete `~/Library/Application Support/Termvim`. Saved keys are in Keychain
Access under `dev.termvim.credentials`.

## For developers

Termvim is a Swift app, a Go terminal core (`termvimd`) that owns every shell, and a
React web client for phones and other computers. To build it, run the tests, or read how
it works, start with [docs/README.md](docs/README.md).

## License

Termvim is released under the [MIT License](LICENSE).
