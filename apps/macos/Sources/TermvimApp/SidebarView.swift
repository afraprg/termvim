import SwiftUI
import TermvimKit
import UniformTypeIdentifiers

/// Workspaces, groups and sessions. Docked beside the terminal ("Keep
/// open"), or sliding over it from the rail ("Show when needed").
struct SidebarPanel: View {
    enum Style { case docked, overlay }

    @EnvironmentObject var app: AppModel
    @ObservedObject var win: WindowModel
    var style: Style
    /// Docked: title bar height, so the header lines up with the traffic lights.
    var headerHeight: CGFloat
    var lightsWidth: CGFloat
    @Environment(\.chrome) private var chrome
    @State private var rename: RenameTarget?
    @State private var renameText = ""
    @State private var newGroupParent: String??
    @State private var newGroupName = ""
    @State private var confirmDelete: DeleteTarget?
    @FocusState private var filterFocused: Bool

    enum RenameTarget: Identifiable {
        case session(String), group(String)
        var id: String {
            switch self {
            case let .session(s): return "s" + s
            case let .group(g): return "g" + g
            }
        }
    }

    struct DeleteTarget: Identifiable {
        var id: String
        var isGroup: Bool
        var title: String
        var running: Int
    }

    var body: some View {
        VStack(spacing: 0) {
            header
            filterField.padding(.horizontal, 10).padding(.bottom, 6)
            list
            // Over the terminal, the rail beside it already has these.
            SidebarFooter(showStatus: style == .docked)
        }
        .background(chrome.sidebar, ignoresSafeAreaEdges: []) // not over the tabs above the sliding panel
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Sessions sidebar")
        .onExitCommand { if style == .overlay { win.hideSidebarPeek() } }
        .onAppear { if style == .overlay { filterFocused = true } }
        .alert("Rename", isPresented: Binding(get: { rename != nil }, set: { if !$0 { rename = nil } })) {
            TextField("Name", text: $renameText)
            Button("Rename") {
                switch rename {
                case let .session(id)?: app.renameSession(id, renameText)
                case let .group(id)?: app.renameGroup(id, renameText)
                case nil: break
                }
                rename = nil
            }
            Button("Cancel", role: .cancel) { rename = nil }
        }
        .alert(newGroupParent == .some(nil) ? "New Workspace" : "New Group",
               isPresented: Binding(get: { newGroupParent != nil }, set: { if !$0 { newGroupParent = nil } })) {
            TextField("Name", text: $newGroupName)
            Button("Create") {
                if case let .some(parent) = newGroupParent, !newGroupName.isEmpty {
                    app.createGroup(name: newGroupName, parent: parent)
                }
                newGroupParent = nil
            }
            Button("Cancel", role: .cancel) { newGroupParent = nil }
        } message: {
            Text(newGroupParent == .some(nil)
                 ? "A workspace is a top-level collection of groups and sessions, such as a project."
                 : "Groups organise sessions inside a workspace.")
        }
        .confirmationDialog(deleteTitle, isPresented: Binding(get: { confirmDelete != nil }, set: { if !$0 { confirmDelete = nil } }),
                            titleVisibility: .visible, presenting: confirmDelete) { t in
            Button(t.running > 0 ? "Terminate and Delete" : "Delete", role: .destructive) {
                if t.isGroup {
                    Task { _ = await app.deleteGroup(t.id, terminate: true) }
                } else {
                    app.deleteSession(t.id, terminate: true)
                }
            }
            Button("Cancel", role: .cancel) {}
        } message: { t in
            if t.running > 0 {
                Text("\(t.running) running session\(t.running == 1 ? "" : "s") will be terminated. Programs running in \(t.running == 1 ? "it" : "them") will be stopped.")
            } else {
                Text("This cannot be undone.")
            }
        }
    }

    // MARK: - header

    private var header: some View {
        HStack(spacing: 2) {
            if style == .docked {
                Color.clear.frame(width: lightsWidth)
            } else {
                Text("Sessions")
                    .font(.system(size: 13, weight: .semibold))
                    .foregroundStyle(chrome.foreground)
                    .accessibilityAddTraits(.isHeader)
                    .padding(.leading, 12)
            }
            Spacer(minLength: 0)
            newMenu
            if style == .docked {
                IconButton(symbol: "sidebar.left", label: "Collapse Sidebar",
                           help: "Collapse to the rail; show the sidebar only when needed (⌃⌘S)") {
                    win.setSidebarPinned(false)
                }
            } else {
                IconButton(symbol: "pin", label: "Keep Sidebar Open",
                           help: "Keep the sidebar open beside the terminal") {
                    win.setSidebarPinned(true)
                }
                IconButton(symbol: "xmark", label: "Close Sidebar", help: "Close (Esc)") {
                    win.hideSidebarPeek()
                }
            }
        }
        .padding(.trailing, 6)
        .frame(height: style == .docked ? headerHeight : 40)
        .background(style == .docked ? AnyView(WindowDragArea()) : AnyView(Color.clear))
    }

    private var newMenu: some View {
        Menu {
            if let ws = win.currentWorkspaceID {
                Button("New Session in “\(app.group(ws)?.name ?? "Workspace")”") { win.newSavedSession(in: ws) }
            }
            Button("New Group…") { newGroupParent = .some(win.currentWorkspaceID ?? app.workspaces.first?.id); newGroupName = "" }
            Button("New Workspace…") { newGroupParent = .some(nil); newGroupName = "" }
        } label: {
            Image(systemName: "plus").font(.system(size: 13)).foregroundStyle(chrome.secondary)
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .frame(width: 28, height: 28)
        .help("New session, group or workspace")
        .accessibilityLabel("New")
    }

    private var filterField: some View {
        HStack(spacing: 6) {
            Image(systemName: "magnifyingglass").font(.system(size: 11)).foregroundStyle(chrome.secondary)
                .accessibilityHidden(true)
            TextField("Filter sessions", text: $win.sidebarFilter)
                .textFieldStyle(.plain)
                .font(.system(size: 12))
                .focused($filterFocused)
                .onSubmit(openFirstMatch)
                .accessibilityLabel("Filter sessions")
                .accessibilityHint("Type to filter; press Return to open the first match")
            if !win.sidebarFilter.isEmpty {
                Button { win.sidebarFilter = "" } label: {
                    Image(systemName: "xmark.circle.fill").font(.system(size: 11)).foregroundStyle(chrome.secondary)
                }
                .buttonStyle(.plain)
                .accessibilityLabel("Clear filter")
            }
        }
        .padding(.horizontal, 8)
        .frame(height: 26)
        .background(chrome.hover, in: RoundedRectangle(cornerRadius: 6))
    }

    // MARK: - list

    private var list: some View {
        ScrollViewReader { proxy in
            List {
                ForEach(app.workspaces) { ws in
                    Section {
                        GroupContents(group: ws, depth: 0, actions: actions, currentSession: currentSession)
                        if app.sessions(in: ws.id).isEmpty && app.children(of: ws.id).isEmpty && win.sidebarFilter.isEmpty {
                            Button("New Session") { win.newSavedSession(in: ws.id) }
                                .buttonStyle(.link)
                                .font(.system(size: 12))
                        }
                    } header: {
                        WorkspaceHeader(group: ws, menu: { AnyView(groupMenu(ws)) })
                            .onDrop(of: [.plainText], isTargeted: nil) { handleDrop($0, into: ws.id) }
                    }
                    .id(ws.id)
                }
            }
            .listStyle(.sidebar)
            .scrollContentBackground(.hidden)
            .environment(\.defaultMinListRowHeight, 26)
            .onAppear { scrollToFocus(proxy) }
            .onChange(of: win.focusWorkspace) { _, _ in scrollToFocus(proxy) }
        }
    }

    private var currentSession: String? { win.selectedTab?.primary.sessionID }

    private func scrollToFocus(_ proxy: ScrollViewProxy) {
        guard let id = win.focusWorkspace else { return }
        proxy.scrollTo(id, anchor: .top)
    }

    private func openFirstMatch() {
        let f = win.sidebarFilter.trimmingCharacters(in: .whitespaces).lowercased()
        guard !f.isEmpty else { return }
        let match = app.sessions.values
            .filter { sessionMatches($0, f) }
            .sorted { ($0.sortOrder, $0.createdAt) < ($1.sortOrder, $1.createdAt) }
            .first
        if let m = match { actions.open(m.id) }
    }

    private var deleteTitle: String {
        guard let t = confirmDelete else { return "" }
        return "Delete “\(t.title)”?"
    }

    private var actions: SidebarActions {
        SidebarActions(
            open: { id in
                win.open(sessionID: id)
                if style == .overlay { win.hideSidebarPeek() } else { win.focusTerminal() }
            },
            newSession: { win.newSavedSession(in: $0) },
            newGroup: { parent in newGroupParent = .some(parent); newGroupName = "" },
            renameSession: { id in renameText = app.sessions[id]?.name ?? ""; rename = .session(id) },
            renameGroup: { id in renameText = app.group(id)?.name ?? ""; rename = .group(id) },
            deleteSession: { id in
                guard let s = app.sessions[id] else { return }
                confirmDelete = DeleteTarget(id: id, isGroup: false, title: s.name, running: s.isRunning ? 1 : 0)
            },
            deleteGroup: { id in
                Task {
                    // The core refuses when sessions are running; ask first.
                    if let n = await app.deleteGroup(id, terminate: false) {
                        confirmDelete = DeleteTarget(id: id, isGroup: true, title: app.group(id)?.name ?? "group", running: n)
                    }
                }
            },
            drop: handleDrop,
            groupMenu: { AnyView(groupMenu($0)) },
            filter: win.sidebarFilter
        )
    }

    @ViewBuilder
    private func groupMenu(_ g: GroupInfo) -> some View {
        Button("New Session") { win.newSavedSession(in: g.id) }
        Button("New Group…") { newGroupParent = .some(g.id); newGroupName = "" }
        Divider()
        Button("Rename…") { actions.renameGroup(g.id) }
        Button("Delete…", role: .destructive) { actions.deleteGroup(g.id) }
    }

    private func handleDrop(_ providers: [NSItemProvider], into groupID: String) -> Bool {
        guard let p = providers.first else { return false }
        _ = p.loadObject(ofClass: NSString.self) { obj, _ in
            guard let s = obj as? String else { return }
            Task { @MainActor in
                if s.hasPrefix("session:") {
                    app.moveSession(String(s.dropFirst(8)), toGroup: groupID)
                } else if s.hasPrefix("group:") {
                    let id = String(s.dropFirst(6))
                    if id != groupID { app.moveGroup(id, toParent: groupID) }
                }
            }
        }
        return true
    }
}

struct WorkspaceHeader: View {
    let group: GroupInfo
    let menu: () -> AnyView
    @Environment(\.chrome) private var chrome
    @State private var hover = false

    var body: some View {
        HStack(spacing: 6) {
            Text(group.name)
                .font(.system(size: 11, weight: .semibold))
                .foregroundStyle(chrome.secondary)
                .textCase(.uppercase)
            Spacer()
            Menu { menu() } label: {
                Image(systemName: "ellipsis").font(.system(size: 11)).foregroundStyle(chrome.secondary)
            }
            .menuStyle(.borderlessButton)
            .menuIndicator(.hidden)
            .fixedSize()
            .opacity(hover ? 1 : 0.0001) // stays reachable by keyboard and VoiceOver
            .accessibilityLabel("\(group.name) actions")
        }
        .contentShape(Rectangle())
        .onHover { hover = $0 }
        .contextMenu { menu() }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Workspace \(group.name)")
        .accessibilityAddTraits(.isHeader)
    }
}

struct SidebarActions {
    var open: (String) -> Void
    var newSession: (String) -> Void
    var newGroup: (String) -> Void
    var renameSession: (String) -> Void
    var renameGroup: (String) -> Void
    var deleteSession: (String) -> Void
    var deleteGroup: (String) -> Void
    var drop: ([NSItemProvider], String) -> Bool
    var groupMenu: (GroupInfo) -> AnyView
    var filter: String
}

struct GroupContents: View {
    @EnvironmentObject var app: AppModel
    let group: GroupInfo
    let depth: Int
    let actions: SidebarActions
    let currentSession: String?

    var body: some View {
        ForEach(app.children(of: group.id)) { child in
            DisclosureGroup(isExpanded: Binding(get: { !child.collapsed || !actions.filter.isEmpty },
                                                set: { app.setGroupCollapsed(child.id, !$0) })) {
                GroupContents(group: child, depth: depth + 1, actions: actions, currentSession: currentSession)
            } label: {
                Label(child.name, systemImage: "folder")
                    .font(.system(size: 12))
                    .contextMenu { actions.groupMenu(child) }
                    .onDrag { NSItemProvider(object: "group:\(child.id)" as NSString) }
                    .onDrop(of: [.plainText], isTargeted: nil) { actions.drop($0, child.id) }
                    .accessibilityLabel("Group \(child.name)")
                    .accessibilityAction(named: "Rename") { actions.renameGroup(child.id) }
                    .accessibilityAction(named: "New Session") { actions.newSession(child.id) }
            }
        }
        ForEach(filtered) { s in
            SessionRow(session: s, current: s.id == currentSession, keep: s.ephemeral ? { app.saveSession(s.id) } : nil)
                .contentShape(Rectangle())
                .onTapGesture { actions.open(s.id) }
                .onDrag { NSItemProvider(object: "session:\(s.id)" as NSString) }
                .accessibilityAction(.default) { actions.open(s.id) }
                .accessibilityAction(named: s.ephemeral ? "Keep in Sidebar" : "Open") {
                    if s.ephemeral { app.saveSession(s.id) } else { actions.open(s.id) }
                }
                .accessibilityAction(named: "Rename") { actions.renameSession(s.id) }
                .accessibilityAction(named: "Delete") { actions.deleteSession(s.id) }
                .contextMenu {
                    Button("Open") { actions.open(s.id) }
                    if s.ephemeral { Button("Keep in Sidebar") { app.saveSession(s.id) } }
                    Button("Rename…") { actions.renameSession(s.id) }
                    Menu("Move to") {
                        ForEach(app.groups) { g in
                            if g.id != s.groupId { Button(g.name) { app.moveSession(s.id, toGroup: g.id) } }
                        }
                    }
                    Divider()
                    if s.isRunning { Button("Terminate") { app.terminateSession(s.id) } }
                    Button("Delete…", role: .destructive) { actions.deleteSession(s.id) }
                }
        }
    }

    private var filtered: [SessionInfo] {
        let all = app.sessions(in: group.id)
        let f = actions.filter.trimmingCharacters(in: .whitespaces).lowercased()
        guard !f.isEmpty else { return all }
        return all.filter { sessionMatches($0, f) }
    }
}

/// A session: what it is (its name, or the folder it is in) and what it is
/// doing, in words. Shape and colour of the mark repeat the state; nothing is
/// said by colour or type style alone.
struct SessionRow: View {
    let session: SessionInfo
    var current = false
    var keep: (() -> Void)?
    @Environment(\.chrome) private var chrome
    @State private var hover = false

    var body: some View {
        // "Running … · 12m" and "Idle 2h" keep up with the clock.
        TimelineView(.periodic(from: .now, by: 30)) { time in
            row(SessionSummary(session, now: time.date))
        }
    }

    private func row(_ sum: SessionSummary) -> some View {
        HStack(alignment: .top, spacing: 8) {
            SessionStateIcon(state: sum.state, failed: sum.failed, exitCode: session.exitCode)
                .frame(width: 14, height: 15) // centred on the title's line
            VStack(alignment: .leading, spacing: 2) {
                Text(sum.title)
                    .font(.system(size: 12.5, weight: current ? .semibold : .medium))
                    .foregroundStyle(chrome.foreground)
                    .lineLimit(1)
                Text(sum.detail)
                    .font(.system(size: 11))
                    .foregroundStyle(chrome.secondary)
                    .lineLimit(1).truncationMode(.tail)
            }
            Spacer(minLength: 4)
            if session.remoteClients > 0 {
                Label("\(session.remoteClients)", systemImage: "antenna.radiowaves.left.and.right")
                    .font(.system(size: 10, weight: .semibold))
                    .foregroundStyle(.orange)
                    .help("\(session.remoteClients) remote device\(session.remoteClients == 1 ? "" : "s") connected")
            }
            if let keep {
                if hover {
                    Button("Keep", action: keep)
                        .buttonStyle(.plain)
                        .font(.system(size: 10.5, weight: .medium))
                        .foregroundStyle(chrome.foreground)
                        .padding(.horizontal, 7).padding(.vertical, 2)
                        .background(chrome.selection, in: Capsule())
                        .help("Keep this terminal in the sidebar after its tab closes")
                        .accessibilityHidden(true) // offered as a VoiceOver action on the row
                }
            } else {
                Image(systemName: "bookmark.fill")
                    .font(.system(size: 9))
                    .foregroundStyle(chrome.secondary.opacity(0.7))
                    .frame(height: 15)
                    .help("Saved: stays in the sidebar when its tab closes")
                    .accessibilityHidden(true)
            }
        }
        .padding(.vertical, 4)
        .padding(.horizontal, 5)
        .background(current ? chrome.selection : hover ? chrome.hover : .clear, in: RoundedRectangle(cornerRadius: 6))
        .onHover { hover = $0 }
        .help(tooltip(sum))
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(accessibilityText(sum))
        .accessibilityAddTraits(current ? [.isButton, .isSelected] : .isButton)
    }

    /// Everything the row may have cut short, on separate lines.
    private func tooltip(_ sum: SessionSummary) -> String {
        var lines = [sum.detail]
        if let d = session.currentDir ?? session.cwd, !d.isEmpty { lines.append(abbreviatePath(d)) }
        if let c = session.lastExit, c != 0, sum.state == .idle { lines.append("Exit code \(c)") }
        lines.append(session.ephemeral
                     ? "Temporary: closes with its tab. Keep it to save it in the sidebar."
                     : sum.state == .notRunning ? "Saved. Click to start it." : "Saved: stays in the sidebar when its tab closes.")
        return lines.joined(separator: "\n")
    }

    private func accessibilityText(_ sum: SessionSummary) -> String {
        var parts = [sum.title, sum.spoken]
        if session.remoteClients > 0 {
            parts.append("\(session.remoteClients) remote device\(session.remoteClients == 1 ? "" : "s") connected")
        }
        parts.append(session.ephemeral ? "temporary, closes with its tab" : "saved")
        if current { parts.append("in the current tab") }
        return parts.joined(separator: ", ")
    }
}

/// A session's state by shape as well as colour: filled (busy), ring (idle),
/// exclamation (the last command failed), dashed (not running), cross (ended).
struct SessionStateIcon: View {
    let state: SessionSummary.State
    var failed = false
    var exitCode: Int?

    var body: some View {
        Image(systemName: symbol)
            .font(.system(size: size, weight: .bold))
            .foregroundStyle(color)
            .accessibilityHidden(true) // the row says it in words
    }

    private var symbol: String {
        switch state {
        case .busy: return "circle.fill"
        case .idle: return failed ? "exclamationmark.circle" : "circle"
        case .notRunning: return "circle.dashed"
        case .ended: return "xmark.circle.fill"
        }
    }

    private var size: CGFloat {
        switch state {
        case .busy, .idle: return failed ? 10.5 : 8.5
        case .notRunning: return 9.5
        case .ended: return 10.5
        }
    }

    private var color: Color {
        switch state {
        case .busy, .idle: return failed ? .orange : .green
        case .notRunning: return .secondary
        case .ended: return (exitCode ?? 0) == 0 ? .secondary : .red
        }
    }
}

/// The sidebar filter: name, title, folder, and what is running or ran last.
func sessionMatches(_ s: SessionInfo, _ lowercasedFilter: String) -> Bool {
    [s.name, s.title, s.currentDir, s.command, s.program]
        .contains { ($0 ?? "").lowercased().contains(lowercasedFilter) }
}

func abbreviatePath(_ path: String) -> String {
    let home = NSHomeDirectory()
    if path == home { return "~" }
    if path.hasPrefix(home + "/") { return "~" + path.dropFirst(home.count) }
    return path
}

/// Session status by shape and colour, never colour alone.
struct StatusIcon: View {
    let status: String

    var body: some View {
        Image(systemName: symbol)
            .font(.system(size: status == "running" ? 7 : 10, weight: .bold))
            .foregroundStyle(color)
            .frame(width: 12)
            .help(Self.describe(status).capitalized)
            .accessibilityLabel(Self.describe(status))
    }

    private var symbol: String {
        switch status {
        case "running": return "circle.fill"
        case "exited": return "xmark.circle.fill"
        default: return "pause.circle"
        }
    }

    private var color: Color {
        switch status {
        case "running": return .green
        case "exited": return .red
        default: return .secondary
        }
    }

    static func describe(_ status: String) -> String {
        switch status {
        case "running": return "running"
        case "exited": return "exited"
        case "stopped": return "stopped"
        default: return status
        }
    }
}

/// A workspace's initials. Neutral unless the workspace has its own colour:
/// the rail must not be louder than the terminal beside it.
struct WorkspaceBadge: View {
    let group: GroupInfo
    var size: CGFloat = 30
    var current = false
    @Environment(\.chrome) private var chrome

    var body: some View {
        let custom = group.color.flatMap { NSColor(hex: $0) }.map { Color(nsColor: $0) }
        RoundedRectangle(cornerRadius: size * 0.26)
            .fill(custom ?? (current ? chrome.selection : chrome.hover))
            .frame(width: size, height: size)
            .overlay {
                Text(initials)
                    .font(.system(size: size * 0.4, weight: .semibold, design: .rounded))
                    .foregroundStyle(custom != nil ? Color.white : current ? chrome.foreground : chrome.secondary)
            }
            .accessibilityHidden(true)
    }

    private var initials: String {
        let words = group.name.split(whereSeparator: { $0 == " " || $0 == "-" || $0 == "_" })
        let s = words.prefix(2).compactMap(\.first).map(String.init).joined()
        return s.isEmpty ? "?" : s.uppercased()
    }
}

/// "Show when needed": a narrow strip with the sidebar button, one badge
/// per workspace, remote access and settings.
struct SidebarRail: View {
    @EnvironmentObject var app: AppModel
    @ObservedObject var win: WindowModel
    /// As wide as the traffic lights above it.
    var width: CGFloat = 70
    @Environment(\.chrome) private var chrome
    @Environment(\.openWindow) private var openWindow
    /// ⌃⌘ held down: the workspace shortcut hints light up.
    @State private var shortcutKeysHeld = false
    @State private var flagsMonitor: Any?

    var body: some View {
        VStack(spacing: 8) {
            IconButton(symbol: "sidebar.left", label: win.sidebarPeek ? "Hide Sidebar" : "Show Sidebar",
                       help: "Show sessions (⌃⌘S)", size: 30) {
                win.toggleSidebar()
            }
            chrome.separator.frame(width: 22, height: 1).accessibilityHidden(true)
            ScrollView(.vertical, showsIndicators: false) {
                VStack(spacing: 10) {
                    let total = app.workspaces.count
                    ForEach(Array(app.workspaces.enumerated()), id: \.element.id) { i, ws in
                        RailWorkspace(group: ws, digit: Self.shortcutDigit(i, of: total), current: ws.id == win.currentWorkspaceID,
                                      sessions: count(in: ws.id), remote: hasRemote(ws.id),
                                      keysHeld: shortcutKeysHeld,
                                      action: { win.switchWorkspace(ws.id) },
                                      showInSidebar: { win.showSidebar(workspace: ws.id) })
                    }
                    IconButton(symbol: "plus", label: "New Workspace", help: "New workspace (⌃⌘N)", size: 30) {
                        win.newWorkspacePrompt = true
                    }
                }
                .padding(.vertical, 2)
            }
            Spacer(minLength: 0)
            RemoteRailButton { openWindow(id: "remote") }
            SettingsLink {
                Image(systemName: "gearshape")
                    .font(.system(size: 15))
                    .foregroundStyle(chrome.secondary)
                    .frame(width: 30, height: 30)
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("Settings (⌘,)")
            .accessibilityLabel("Settings")
        }
        .padding(.vertical, 10)
        .frame(width: width)
        .frame(maxHeight: .infinity)
        .background(chrome.sidebar, ignoresSafeAreaEdges: .top) // the rail column runs up beside the traffic lights
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Sidebar rail")
        .onAppear {
            flagsMonitor = NSEvent.addLocalMonitorForEvents(matching: .flagsChanged) { e in
                let mods = e.modifierFlags.intersection([.control, .command, .option, .shift])
                let held = mods == [.control, .command]
                if held != shortcutKeysHeld { shortcutKeysHeld = held }
                return e
            }
        }
        .onDisappear {
            if let m = flagsMonitor { NSEvent.removeMonitor(m) }
            flagsMonitor = nil
        }
        .animation(.easeOut(duration: 0.12), value: shortcutKeysHeld)
    }

    /// The digit of ⌃⌘1–9 for the workspace at `i`, as `switchWorkspace(index:)`
    /// reads it: 1–8 by place, 9 for the last one; nil for those in between.
    static func shortcutDigit(_ i: Int, of count: Int) -> Int? {
        if i == count - 1 { return min(count, 9) }
        return i < 8 ? i + 1 : nil
    }

    private func count(in workspace: String) -> Int {
        app.sessions.values.filter { s in app.workspace(of: s.groupId)?.id == workspace }.count
    }

    private func hasRemote(_ workspace: String) -> Bool {
        app.sessions.values.contains { s in s.remoteClients > 0 && app.workspace(of: s.groupId)?.id == workspace }
    }
}

struct RailWorkspace: View {
    let group: GroupInfo
    /// The digit of its ⌃⌘ shortcut, if it has one.
    let digit: Int?
    let current: Bool
    let sessions: Int
    let remote: Bool
    /// ⌃⌘ is held: the hint is lit, ready for the digit.
    var keysHeld = false
    let action: () -> Void
    let showInSidebar: () -> Void
    @Environment(\.chrome) private var chrome
    @State private var hover = false

    private var shortcut: String? { digit.map { "⌃⌘\($0)" } }

    var body: some View {
        Button(action: action) {
            VStack(spacing: 2) {
                WorkspaceBadge(group: group, size: 30, current: current)
                    .overlay(alignment: .bottomTrailing) {
                        if remote {
                            Circle().fill(.orange).frame(width: 9, height: 9)
                                .overlay(Circle().stroke(chrome.sidebar, lineWidth: 2))
                                .offset(x: 3, y: 3)
                        }
                    }
                if let shortcut {
                    // Same voice as the ⌘1 labels on tabs: small, quiet, there
                    // to be learnt; brighter for the current workspace, on
                    // hover and while ⌃⌘ is held.
                    Text(shortcut)
                        .font(.system(size: 8.5, weight: keysHeld ? .semibold : .medium).monospacedDigit())
                        .foregroundStyle(keysHeld || hover ? chrome.foreground : current ? chrome.secondary : chrome.tertiary)
                        .fixedSize()
                        .accessibilityHidden(true)
                }
            }
            .frame(maxWidth: .infinity)
            .overlay(alignment: .topLeading) {
                // Which workspace is shown, level with the badge.
                if current {
                    Capsule().fill(chrome.foreground).frame(width: 3, height: 18).offset(x: -1.5, y: 6)
                }
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hover = $0 }
        .help("\(group.name): \(sessions) session\(sessions == 1 ? "" : "s")\(shortcut.map { " (\($0))" } ?? "")")
        .contextMenu {
            Button("Show in Sidebar", action: showInSidebar)
        }
        .accessibilityLabel("Workspace \(group.name), \(sessions) session\(sessions == 1 ? "" : "s")\(remote ? ", remote device connected" : "")")
        .accessibilityAddTraits(current ? .isSelected : [])
        .accessibilityHint("Shows this workspace's tabs\(digit.map { ". Shortcut: Control-Command-\($0)" } ?? "")")
        .accessibilityAction(named: "Show in Sidebar", showInSidebar)
    }
}

struct RemoteRailButton: View {
    @EnvironmentObject var app: AppModel
    let action: () -> Void
    @Environment(\.chrome) private var chrome

    var body: some View {
        IconButton(symbol: remoteSymbol(app.remote), label: "Remote access: \(remoteSummary(app.remote))",
                   help: "Remote access: \(remoteSummary(app.remote))", size: 30, tint: remoteColor(app.remote),
                   action: action)
            .overlay(alignment: .topTrailing) {
                if !app.pairingRequests.isEmpty {
                    Text("\(app.pairingRequests.count)")
                        .font(.system(size: 9, weight: .bold))
                        .foregroundStyle(.white)
                        .padding(.horizontal, 4)
                        .background(.red, in: Capsule())
                        .accessibilityLabel("\(app.pairingRequests.count) device\(app.pairingRequests.count == 1 ? "" : "s") waiting for approval")
                }
            }
    }
}

func remoteSymbol(_ r: RemoteStatus?) -> String {
    r?.enabled == true ? "antenna.radiowaves.left.and.right" : "antenna.radiowaves.left.and.right.slash"
}

func remoteSummary(_ r: RemoteStatus?) -> String {
    guard let r, r.enabled else { return "off" }
    let state: String
    switch (r.tunnel.provider, r.tunnel.state) {
    case ("none", _): state = "this Mac only"
    case (_, "online"): state = "on via \(r.tunnel.provider)"
    case (_, "error"): state = "error"
    case (_, let s): state = s
    }
    return state + (r.connected > 0 ? ", \(r.connected) connected" : "")
}

func remoteColor(_ r: RemoteStatus?) -> Color {
    guard let r, r.enabled else { return .secondary }
    switch r.tunnel.state {
    case "online": return .green
    case "error": return .red
    default: return r.tunnel.provider == "none" ? .blue : .orange
    }
}

struct SidebarFooter: View {
    var showStatus = true
    @EnvironmentObject var app: AppModel
    @Environment(\.openWindow) private var openWindow
    @Environment(\.chrome) private var chrome

    var body: some View {
        VStack(spacing: 0) {
            if showStatus || !app.pairingRequests.isEmpty { chrome.separator.frame(height: 1) }
            if !app.pairingRequests.isEmpty {
                Button { openWindow(id: "pairing") } label: {
                    Label("\(app.pairingRequests.count) device\(app.pairingRequests.count == 1 ? "" : "s") waiting for approval",
                          systemImage: "person.badge.key")
                        .font(.system(size: 12, weight: .semibold))
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, 12).padding(.vertical, 8)
                        .background(Color.accentColor.opacity(0.2))
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
            }
            if showStatus { status }
        }
    }

    private var status: some View {
            HStack(spacing: 4) {
                Button { openWindow(id: "remote") } label: {
                    HStack(spacing: 6) {
                        Image(systemName: remoteSymbol(app.remote)).foregroundStyle(remoteColor(app.remote))
                        Text("Remote access: \(remoteSummary(app.remote))").lineLimit(1)
                            .foregroundStyle(chrome.secondary)
                        Spacer(minLength: 0)
                    }
                    .font(.system(size: 11.5))
                    .padding(.leading, 12)
                    .frame(height: 32)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Open Remote Access (⇧⌘R)")
                SettingsLink {
                    Image(systemName: "gearshape").font(.system(size: 13)).foregroundStyle(chrome.secondary)
                        .frame(width: 28, height: 28).contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Settings (⌘,)")
                .accessibilityLabel("Settings")
                .padding(.trailing, 6)
            }
    }
}
