import SwiftUI
import TermvimKit

/// ⇧⌘P: every session and window action, reachable by typing. Arrow keys
/// move, Return runs, Esc closes.
struct CommandPalette: View {
    @EnvironmentObject var app: AppModel
    @ObservedObject var win: WindowModel
    @Environment(\.chrome) private var chrome
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings
    @State private var query = ""
    @State private var highlighted = 0
    @FocusState private var focused: Bool

    struct Item: Identifiable {
        var id: String
        var title: String
        var subtitle: String?
        var symbol: String
        var shortcut: String?
        /// Also searched, not shown: a session's command and program.
        var keywords: [String] = []
        var run: () -> Void
    }

    var body: some View {
        let results = filtered
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                Image(systemName: "magnifyingglass").foregroundStyle(chrome.secondary).accessibilityHidden(true)
                TextField("Type a command or session name", text: $query)
                    .textFieldStyle(.plain)
                    .font(.system(size: 15))
                    .focused($focused)
                    .onSubmit { run(results) }
                    .onKeyPress(.downArrow) { move(1, results.count); return .handled }
                    .onKeyPress(.upArrow) { move(-1, results.count); return .handled }
                    .onKeyPress(.escape) { close(); return .handled }
                    .accessibilityLabel("Command palette")
                    .accessibilityHint("\(results.count) results. Use the arrow keys to choose, Return to run.")
            }
            .padding(.horizontal, 14)
            .frame(height: 46)
            chrome.separator.frame(height: 1)
            ScrollViewReader { proxy in
                ScrollView {
                    LazyVStack(spacing: 0) {
                        if results.isEmpty {
                            Text("No matches").foregroundStyle(chrome.secondary).padding(16)
                        }
                        ForEach(Array(results.enumerated()), id: \.element.id) { i, item in
                            row(item, highlighted: i == highlighted)
                                .onTapGesture { item.run(); finish() }
                                .onHover { if $0 { highlighted = i } }
                        }
                    }
                    .padding(6)
                }
                .frame(maxHeight: 340)
                .fixedSize(horizontal: false, vertical: results.count < 9)
                .onChange(of: highlighted) { _, i in
                    let r = filtered
                    if r.indices.contains(i) { proxy.scrollTo(r[i].id) }
                }
            }
        }
        .frame(width: 560)
        .background(chrome.bar, in: RoundedRectangle(cornerRadius: 12))
        .overlay(RoundedRectangle(cornerRadius: 12).stroke(chrome.separator))
        .shadow(color: .black.opacity(0.35), radius: 24, y: 10)
        .onAppear { focused = true }
        .onChange(of: query) { _, _ in highlighted = 0 }
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isModal)
    }

    private func row(_ item: Item, highlighted: Bool) -> some View {
        HStack(spacing: 10) {
            Image(systemName: item.symbol)
                .frame(width: 18)
                .foregroundStyle(highlighted ? chrome.foreground : chrome.secondary)
            VStack(alignment: .leading, spacing: 1) {
                Text(item.title).foregroundStyle(chrome.foreground).lineLimit(1)
                if let s = item.subtitle {
                    Text(s).font(.system(size: 11)).foregroundStyle(chrome.secondary).lineLimit(1).truncationMode(.head)
                }
            }
            Spacer(minLength: 8)
            if let k = item.shortcut {
                Text(k).font(.system(size: 12).monospacedDigit()).foregroundStyle(chrome.secondary)
            }
        }
        .font(.system(size: 13))
        .padding(.horizontal, 10)
        .frame(minHeight: 34)
        .background(highlighted ? chrome.selection : .clear, in: RoundedRectangle(cornerRadius: 7))
        .contentShape(Rectangle())
        .accessibilityElement(children: .ignore)
        .accessibilityLabel([item.title, item.subtitle, item.shortcut.map { "shortcut \($0)" }].compactMap { $0 }.joined(separator: ", "))
        .accessibilityAddTraits(highlighted ? [.isButton, .isSelected] : .isButton)
        .accessibilityAction(.default) { item.run(); finish() }
    }

    private var filtered: [Item] {
        let all = items
        let q = query.trimmingCharacters(in: .whitespaces)
        guard !q.isEmpty else { return all }
        return all.compactMap { item -> (Item, Int)? in
            let a = fuzzyScore(q, item.title)
            let b = item.subtitle.flatMap { fuzzyScore(q, $0) }.map { $0 / 2 }
            let c = item.keywords.compactMap { fuzzyScore(q, $0) }.max().map { $0 / 2 }
            guard let s = [a, b, c].compactMap({ $0 }).max() else { return nil }
            return (item, s)
        }
        .sorted { $0.1 > $1.1 }
        .map(\.0)
    }

    private var items: [Item] {
        var out: [Item] = []
        let sessions = app.sessions.values.sorted { ($0.groupId, $0.sortOrder, $0.createdAt) < ($1.groupId, $1.sortOrder, $1.createdAt) }
        let current = win.selectedTab?.primary.sessionID
        for s in sessions where s.id != current {
            let ws = app.workspace(of: s.groupId)?.name
            let dir = (s.currentDir ?? s.cwd).map(abbreviatePath)
            out.append(Item(id: "s:" + s.id, title: s.name,
                            subtitle: [ws, dir, s.isRunning ? nil : StatusIcon.describe(s.status)].compactMap { $0 }.joined(separator: " · "),
                            symbol: s.isRunning ? "terminal" : "terminal.fill", shortcut: nil,
                            keywords: [s.command, s.program, s.title].compactMap { $0 }) { win.open(sessionID: s.id) })
        }
        let tab = win.selected
        let actions: [Item] = [
            Item(id: "a:newtab", title: "New Tab", symbol: "plus.square", shortcut: "⌘T") { win.newTab() },
            Item(id: "a:newwin", title: "New Window", symbol: "macwindow.badge.plus", shortcut: "⌘N") { openWindow(id: "main") },
            Item(id: "a:splitr", title: "Split Right", symbol: "rectangle.split.2x1", shortcut: "⌘D") { win.splitFocused(vertical: false) },
            Item(id: "a:splitd", title: "Split Down", symbol: "rectangle.split.1x2", shortcut: "⇧⌘D") { win.splitFocused(vertical: true) },
            Item(id: "a:close", title: "Close Tab", symbol: "xmark.square", shortcut: "⌥⌘W") { if let t = tab { win.close(t) } },
            Item(id: "a:newws", title: "New Workspace…", symbol: "square.stack.3d.up", shortcut: "⌃⌘N") { win.newWorkspacePrompt = true },
            Item(id: "a:sidebar", title: Prefs.sidebarMode == .pinned ? "Collapse Sidebar" : "Show Sidebar",
                 symbol: "sidebar.left", shortcut: "⌃⌘S") { win.toggleSidebar() },
            Item(id: "a:pin", title: Prefs.sidebarMode == .pinned ? "Show Sidebar Only When Needed" : "Keep Sidebar Open",
                 symbol: "pin", shortcut: nil) { win.setSidebarPinned(Prefs.sidebarMode != .pinned) },
            Item(id: "a:control", title: "Fit Terminal to This Window", subtitle: "Take control of the terminal size",
                 symbol: "arrow.up.left.and.arrow.down.right", shortcut: "⌥⌘F") { win.focusedController()?.takeControl() },
            Item(id: "a:clear", title: "Clear", subtitle: "Erase the screen and scrollback",
                 symbol: "eraser", shortcut: "⌘K") { win.focusedController()?.clearScreen() },
            Item(id: "a:restart", title: "Restart Session", symbol: "arrow.clockwise", shortcut: nil) { win.focusedController()?.restartSession() },
            Item(id: "a:remote", title: "Remote Access…", subtitle: "Remote access: \(remoteSummary(app.remote))",
                 symbol: "antenna.radiowaves.left.and.right", shortcut: "⇧⌘R") { openWindow(id: "remote") },
            Item(id: "a:settings", title: "Settings…", symbol: "gearshape", shortcut: "⌘,") { openSettings() },
            Item(id: "a:bigger", title: "Bigger Text", symbol: "textformat.size.larger", shortcut: "⌘+") { bumpFont(1) },
            Item(id: "a:smaller", title: "Smaller Text", symbol: "textformat.size.smaller", shortcut: "⌘−") { bumpFont(-1) },
        ]
        // Workspaces other than the one shown, after the actions.
        let workspaces: [Item] = app.workspaces.enumerated().compactMap { i, ws in
            guard ws.id != win.activeWorkspaceID else { return nil }
            return Item(id: "w:" + ws.id, title: "Switch to \(ws.name)", subtitle: "Workspace",
                        symbol: "square.stack.3d.up", shortcut: i < 9 ? "⌃⌘\(i + 1)" : nil) { win.switchWorkspace(ws.id) }
        }
        // Actions first when nothing is typed: they are what people look for.
        return actions + workspaces + out
    }

    private func move(_ d: Int, _ count: Int) {
        guard count > 0 else { return }
        highlighted = (highlighted + d + count) % count
    }

    private func run(_ results: [Item]) {
        guard results.indices.contains(highlighted) else { return }
        results[highlighted].run()
        finish()
    }

    private func finish() {
        win.paletteOpen = false
        win.focusTerminal()
    }

    private func close() {
        win.paletteOpen = false
        win.focusTerminal()
    }
}

func bumpFont(_ d: Double) {
    Prefs.fontSize += d
    NotificationCenter.default.post(name: .termvimAppearanceChanged, object: nil)
}
