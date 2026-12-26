import AppKit
import SwiftUI
import TermvimKit

struct Tab: Codable, Hashable, Identifiable {
    var id = UUID()
    /// The panes, split any number of times (see `SplitNode`).
    var root: SplitNode
    var pinned = false
    var customTitle: String?
    /// The pane that receives keys.
    var focusedPaneID: UUID

    init(pane: Pane) {
        root = .pane(pane)
        focusedPaneID = pane.id
    }

    var panes: [Pane] { root.panes }
    var isSplit: Bool { root.isSplit }
    var primary: Pane { panes.first { $0.id == focusedPaneID } ?? panes[0] }

    private enum CodingKeys: String, CodingKey {
        case id, root, pinned, customTitle, focusedPaneID
        // Before splits could nest: at most two panes and one direction.
        case panes, vertical, focusedPane
    }

    init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decodeIfPresent(UUID.self, forKey: .id) ?? UUID()
        pinned = try c.decodeIfPresent(Bool.self, forKey: .pinned) ?? false
        customTitle = try c.decodeIfPresent(String.self, forKey: .customTitle)
        if let r = try c.decodeIfPresent(SplitNode.self, forKey: .root) {
            root = r
            focusedPaneID = try c.decodeIfPresent(UUID.self, forKey: .focusedPaneID) ?? r.panes[0].id
        } else {
            let old = try c.decode([Pane].self, forKey: .panes)
            guard let first = old.first else {
                throw DecodingError.dataCorruptedError(forKey: .panes, in: c, debugDescription: "tab without panes")
            }
            let vertical = try c.decodeIfPresent(Bool.self, forKey: .vertical) ?? false
            root = old.dropFirst().reduce(.pane(first)) { node, p in
                .split(id: UUID(), vertical: vertical, ratio: 0.5, first: node, second: .pane(p))
            }
            let f = try c.decodeIfPresent(Int.self, forKey: .focusedPane) ?? 0
            focusedPaneID = old[min(max(f, 0), old.count - 1)].id
        }
    }

    func encode(to encoder: Encoder) throws {
        var c = encoder.container(keyedBy: CodingKeys.self)
        try c.encode(id, forKey: .id)
        try c.encode(root, forKey: .root)
        try c.encode(pinned, forKey: .pinned)
        try c.encodeIfPresent(customTitle, forKey: .customTitle)
        try c.encode(focusedPaneID, forKey: .focusedPaneID)
    }
}

/// The tabs of one window. Closing a tab detaches its terminals; whether the
/// session also ends follows the close-tab preference.
///
/// Every workspace has its own tabs: a tab belongs to the workspace of its
/// first pane's session, and the tab bar shows only the active workspace's
/// tabs. Selecting a tab in another workspace (from the sidebar or the
/// palette) switches to that workspace.
@MainActor
final class WindowModel: ObservableObject {
    /// All tabs of the window, in every workspace.
    @Published var tabs: [Tab] = []
    @Published var selected: UUID? {
        didSet {
            guard selected != oldValue else { return }
            if let t = selectedTab, let ws = workspaceID(of: t) {
                if ws != workspaceID { workspaceID = ws }
                lastSelected[ws] = t.id
            }
            markWantsFocus()
            markShownSeen()
        }
    }
    /// The active workspace (top-level group): its tabs are shown and new
    /// sessions go into it. Use `activeWorkspaceID`, which checks it exists.
    @Published var workspaceID: String?
    /// The tab each workspace showed last, to return to it.
    private var lastSelected: [String: UUID] = [:]
    /// The "New Workspace" name prompt (⌃⌘N or the + in the rail).
    @Published var newWorkspacePrompt = false
    /// The window showing this model, so menu commands act on the key window.
    weak var window: NSWindow? {
        didSet {
            guard let window, window !== oldValue else { return }
            Self.all.add(self)
            // Coming back to a window (another Space, un-minimised) shows its
            // tab: finished commands there are seen.
            visibilityObservers = [NSWindow.didChangeOcclusionStateNotification, NSWindow.didBecomeKeyNotification].map {
                NotificationCenter.default.addObserver(forName: $0, object: window, queue: .main) { [weak self] _ in
                    MainActor.assumeIsolated { self?.markShownSeen() }
                }
            }
        }
    }
    private static let all = NSHashTable<WindowModel>.weakObjects()
    private var visibilityObservers: [NSObjectProtocol] = []

    /// Whether a session is in the selected tab of a window on screen.
    static func isShowing(session id: String) -> Bool {
        all.allObjects.contains { $0.isOnScreen && $0.selectedTab?.panes.contains { $0.sessionID == id } == true }
    }

    private var isOnScreen: Bool {
        guard let w = window else { return false }
        return w.isVisible && !w.isMiniaturized && w.occlusionState.contains(.visible)
    }

    private func markShownSeen() {
        guard isOnScreen, let t = selectedTab else { return }
        app.markSeen(t.panes.map(\.sessionID))
    }

    /// The model of a terminal window; nil for Settings and other windows.
    static func model(for window: NSWindow?) -> WindowModel? {
        guard let window else { return nil }
        return all.allObjects.first { $0.window === window }
    }
    /// The sidebar sliding over the terminal ("Show when needed" mode).
    @Published var sidebarPeek = false
    /// Workspace the sidebar should scroll to when it opens.
    @Published var focusWorkspace: String?
    @Published var paletteOpen = false
    /// Panes with the assistant open. It is docked inside the pane and talks
    /// to that pane's session, so each tab or split has its own conversation.
    @Published var aiPanes: Set<UUID> = []
    /// Panes whose assistant is collapsed to its one-line input.
    @Published var aiCollapsed: Set<UUID> = []
    /// The pane whose assistant input should take keyboard focus, and a
    /// counter so the same pane can be asked again.
    @Published var aiFocusRequest: (pane: UUID?, n: Int) = (nil, 0)

    private var controllers: [UUID: TerminalController] = [:]
    private let app: AppModel

    init() {
        app = AppModel.shared
    }

    var selectedTab: Tab? { tabs.first { $0.id == selected } }

    // MARK: - workspaces

    /// The workspace a tab belongs to: that of its first pane's session.
    func workspaceID(of tab: Tab) -> String? {
        guard let g = app.sessions[tab.panes[0].sessionID]?.groupId else { return nil }
        return app.workspace(of: g)?.id
    }

    /// The active workspace, or the first one if it was deleted.
    var activeWorkspaceID: String? {
        if let id = workspaceID, app.group(id) != nil { return id }
        return app.workspaces.first?.id
    }

    /// The tabs shown in the tab bar: the active workspace's. A tab whose
    /// session is unknown shows in the active workspace rather than vanish.
    var visibleTabs: [Tab] {
        let active = activeWorkspaceID
        return tabs.filter { t in
            guard let ws = workspaceID(of: t) else { return true }
            return ws == active || app.group(ws) == nil
        }
    }

    /// Shows a workspace's tabs, returning to the tab it showed last. A
    /// workspace with no open tabs gets a new terminal. From the sidebar,
    /// the sidebar stays open on the workspace's sessions.
    func switchWorkspace(_ id: String, closeSidebar: Bool = true) {
        if closeSidebar { hideSidebarPeek() }
        if let s = selected, let t = selectedTab, let ws = workspaceID(of: t) { lastSelected[ws] = s }
        workspaceID = id
        let visible = visibleTabs
        if let last = lastSelected[id], visible.contains(where: { $0.id == last }) {
            selected = last
        } else if let first = visible.first {
            selected = first.id
        } else {
            selected = nil
            newTab()
        }
        // Keyboard focus stays in a sidebar that slides over the terminal.
        if !sidebarPeek { focusTerminal() }
    }

    /// ⌃⌘↓ / ⌃⌘↑: the next or previous workspace in the rail.
    func switchWorkspace(by delta: Int) {
        let all = app.workspaces
        guard all.count > 1 else { NSSound.beep(); return }
        let i = all.firstIndex { $0.id == activeWorkspaceID } ?? 0
        switchWorkspace(all[(i + delta + all.count) % all.count].id)
    }

    /// ⌃⌘1–9: the workspace at that place in the rail (9 is the last).
    func switchWorkspace(index: Int) {
        let all = app.workspaces
        guard !all.isEmpty else { return }
        if index == 9 { switchWorkspace(all[all.count - 1].id); return }
        guard index - 1 < all.count else { NSSound.beep(); return }
        switchWorkspace(all[index - 1].id)
    }

    /// Creates a workspace, switches to it and opens a terminal in it.
    func createWorkspace(named name: String) {
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        let n = trimmed.isEmpty ? "Workspace \(app.workspaces.count + 1)" : trimmed
        app.perform("New workspace") {
            let g = try await self.app.createWorkspace(name: n)
            self.switchWorkspace(g.id)
        }
    }

    func controller(for pane: Pane) -> TerminalController {
        if let c = controllers[pane.id] { return c }
        let c = TerminalController(paneID: pane.id, sessionID: pane.sessionID, app: app)
        // SwiftUI may draw a pane once more while it closes. Attaching it again
        // then would keep its session alive and listed after the tab is gone.
        guard tabs.contains(where: { $0.root.contains(pane.id) }) else { return c }
        c.wantsFocus = selectedTab?.focusedPaneID == pane.id
        // Clicking into a pane (or VoiceOver moving focus) makes it the one
        // that receives keys and that splits and shortcuts act on.
        c.onFocused = { [weak self] in self?.paneFocused(pane.id) }
        controllers[pane.id] = c
        c.attach()
        return c
    }

    func focusedController() -> TerminalController? {
        selectedTab.map { controller(for: $0.primary) }
    }

    func title(for tab: Tab) -> String {
        if let t = tab.customTitle, !t.isEmpty { return t }
        return app.sessions[tab.primary.sessionID]?.tabTitle ?? "Terminal"
    }

    /// The workspace shown in the window (highlighted in the rail).
    var currentWorkspaceID: String? { activeWorkspaceID }

    // MARK: - sidebar and palette

    /// ⌃⌘S: collapses a docked sidebar to the rail, or shows/hides the
    /// sidebar over the terminal.
    func toggleSidebar() {
        if Prefs.sidebarMode == .pinned {
            Prefs.sidebarMode = .onDemand
            sidebarPeek = false
        } else {
            sidebarPeek.toggle()
        }
        if !sidebarPeek { focusTerminal() }
    }

    func showSidebar(workspace: String? = nil) {
        focusWorkspace = workspace
        if Prefs.sidebarMode == .onDemand { sidebarPeek = true }
    }

    func hideSidebarPeek() {
        guard sidebarPeek else { return }
        sidebarPeek = false
        focusTerminal()
    }

    func setSidebarPinned(_ pinned: Bool) {
        Prefs.sidebarMode = pinned ? .pinned : .onDemand
        sidebarPeek = false
    }

    func togglePalette() {
        paletteOpen.toggle()
        if !paletteOpen { focusTerminal() }
    }

    // MARK: - AI panel

    /// Whether the focused pane of the selected tab has its assistant open.
    var aiOpen: Bool { selectedTab.map { aiPanes.contains($0.focusedPaneID) } ?? false }

    /// Shows or hides the assistant in the focused pane (tab or split).
    func toggleAI() {
        guard let pane = selectedTab?.focusedPaneID else { return }
        if aiPanes.contains(pane) {
            aiPanes.remove(pane)
            aiCollapsed.remove(pane)
            focusTerminal()
        } else {
            aiPanes.insert(pane)
            aiCollapsed.remove(pane)
            focusAI(pane)
        }
    }

    func focusAI(_ pane: UUID) {
        aiFocusRequest = (pane, aiFocusRequest.n + 1)
    }

    func closeAI(_ pane: UUID) {
        aiPanes.remove(pane)
        aiCollapsed.remove(pane)
        if selectedTab?.focusedPaneID == pane { focusTerminal() }
    }

    func focusTerminal() {
        markWantsFocus()
        DispatchQueue.main.async { self.focusedController()?.focus() }
    }

    /// Only the focused pane takes keyboard focus when its view lands in the
    /// window (panes move in the view tree when a tab is split).
    private func markWantsFocus() {
        let focused = selectedTab?.focusedPaneID
        for (id, c) in controllers { c.wantsFocus = id == focused }
    }

    // MARK: - opening

    /// Selects the tab showing a session, or opens one.
    func open(sessionID: String) {
        if let t = tabs.first(where: { $0.panes.contains { $0.sessionID == sessionID } }) {
            selected = t.id
            return
        }
        let tab = Tab(pane: Pane(sessionID: sessionID))
        insert(tab)
    }

    private func insert(_ tab: Tab) {
        if let sel = tabs.firstIndex(where: { $0.id == selected }) {
            tabs.insert(tab, at: max(sel + 1, firstUnpinnedIndex))
        } else {
            tabs.append(tab)
        }
        selected = tab.id
    }

    private var firstUnpinnedIndex: Int { tabs.firstIndex { !$0.pinned } ?? tabs.count }

    /// Opens a new unsaved session in the current workspace.
    func newTab(profileID: String? = nil, groupID: String? = nil) {
        let cwdFrom = selectedTab?.primary.sessionID
        let group = groupID ?? currentGroupID()
        app.perform("New tab") {
            let info = try await self.app.createSession(groupID: group, profileID: profileID, cwdFrom: cwdFrom, ephemeral: true)
            LaunchClock.mark("session created")
            self.open(sessionID: info.id)
        }
    }

    /// New saved session in a group (from the sidebar).
    func newSavedSession(in groupID: String) {
        app.perform("New session") {
            let info = try await self.app.createSession(groupID: groupID, ephemeral: false)
            self.open(sessionID: info.id)
        }
    }

    private func currentGroupID() -> String? {
        if let sid = selectedTab?.primary.sessionID, let s = app.sessions[sid] { return s.groupId }
        return activeWorkspaceID
    }

    func duplicate(_ tab: Tab) {
        let src = tab.primary.sessionID
        let group = app.sessions[src]?.groupId
        let profile = app.sessions[src]?.profileId
        app.perform("Duplicate") {
            let info = try await self.app.createSession(groupID: group, profileID: profile, cwdFrom: src, ephemeral: true)
            self.open(sessionID: info.id)
        }
    }

    /// Splits the focused pane of the selected tab, like ⌘D in iTerm and
    /// Ghostty. With no tab open it opens one instead.
    func splitFocused(vertical: Bool) {
        guard let tab = selectedTab else { newTab(); return }
        split(tab.id, pane: tab.focusedPaneID, vertical: vertical)
    }

    /// Splits a pane in half; the new pane (a new shell in the same folder)
    /// goes right of it or below it and takes the focus.
    func split(_ tabID: UUID, pane paneID: UUID? = nil, vertical: Bool) {
        guard let tab = tabs.first(where: { $0.id == tabID }) else { return }
        let target = paneID ?? tab.focusedPaneID
        guard let src = tab.panes.first(where: { $0.id == target })?.sessionID else { return }
        let group = app.sessions[src]?.groupId
        app.perform("Split") {
            let info = try await self.app.createSession(groupID: group, cwdFrom: src, ephemeral: true)
            guard let j = self.tabs.firstIndex(where: { $0.id == tabID }), self.tabs[j].root.contains(target) else { return }
            let new = Pane(sessionID: info.id)
            self.tabs[j].root = self.tabs[j].root.splitting(target, with: new, vertical: vertical)
            self.tabs[j].focusedPaneID = new.id
            self.selected = tabID
            self.focusTerminal()
        }
    }

    /// Moves the focus to the pane next to the focused one (⌥⌘ arrows).
    func moveFocus(_ direction: PaneDirection) {
        guard let i = tabs.firstIndex(where: { $0.id == selected }),
              let next = tabs[i].root.neighbor(of: tabs[i].focusedPaneID, direction) else {
            NSSound.beep()
            return
        }
        tabs[i].focusedPaneID = next
        focusTerminal()
    }

    func setRatio(_ tabID: UUID, split splitID: UUID, _ ratio: Double) {
        guard let i = tabs.firstIndex(where: { $0.id == tabID }) else { return }
        let r = tabs[i].root.settingRatio(splitID, ratio)
        if r != tabs[i].root { tabs[i].root = r }
    }

    private func paneFocused(_ paneID: UUID) {
        guard let i = tabs.firstIndex(where: { $0.root.contains(paneID) }) else { return }
        if tabs[i].focusedPaneID != paneID { tabs[i].focusedPaneID = paneID }
        for (id, c) in controllers where tabs[i].root.contains(id) { c.wantsFocus = id == paneID }
    }

    // MARK: - closing

    /// Closes a tab, confirming first if it would end a busy program.
    func close(_ tabID: UUID) {
        guard let tab = tabs.first(where: { $0.id == tabID }) else { return }
        closePanes(tab.panes) { [weak self] in
            self?.remove(tabID)
        }
    }

    /// Closes the focused pane, or the tab when it has one pane (⌘W).
    func closeFocused() {
        guard let tab = selectedTab else {
            // An empty workspace: only close the window if it has no tabs at all.
            if tabs.isEmpty { window?.performClose(nil) } else { NSSound.beep() }
            return
        }
        closePane(tab.id, pane: tab.focusedPaneID)
    }

    func closePane(_ tabID: UUID, pane paneID: UUID) {
        guard let tab = tabs.first(where: { $0.id == tabID }), let pane = tab.panes.first(where: { $0.id == paneID }) else { return }
        if !tab.isSplit { close(tabID); return }
        closePanes([pane]) { [weak self] in self?.removePane(tabID, pane: paneID) }
    }

    /// Takes one pane out of a split tab.
    private func removePane(_ tabID: UUID, pane paneID: UUID) {
        guard let j = tabs.firstIndex(where: { $0.id == tabID }),
              let old = tabs[j].root.frames()[paneID], let rest = tabs[j].root.removing(paneID) else { return }
        tabs[j].root = rest
        aiPanes.remove(paneID)
        aiCollapsed.remove(paneID)
        if tabs[j].focusedPaneID == paneID {
            // The pane that grows into the closed one's space takes the focus.
            tabs[j].focusedPaneID = rest.pane(at: CGPoint(x: old.midX, y: old.midY)) ?? rest.panes[0].id
        }
        if selected == tabID { focusTerminal() }
    }

    /// Closes the panes of a session whose shell ended (`exit`, ⌃D), in every
    /// window; a tab goes with its last pane.
    static func closePanes(ofExited sessionID: String) {
        for w in all.allObjects { w.closeExited(sessionID) }
    }

    private func closeExited(_ sessionID: String) {
        for tab in tabs {
            for pane in tab.panes where pane.sessionID == sessionID {
                let c = controllers.removeValue(forKey: pane.id)
                if tabs.first(where: { $0.id == tab.id })?.isSplit == true {
                    removePane(tab.id, pane: pane.id)
                } else {
                    remove(tab.id)
                }
                c?.detach()
            }
        }
    }

    func closeOthers(_ tabID: UUID) {
        for t in tabs where t.id != tabID && !t.pinned { close(t.id) }
    }

    private func remove(_ tabID: UUID) {
        guard tabs.contains(where: { $0.id == tabID }) else { return }
        // The tab next to it in the same workspace takes its place. A
        // workspace whose last tab closed shows its empty state while other
        // workspaces have tabs; the window's last tab closes the window.
        let visible = visibleTabs
        let v = visible.firstIndex { $0.id == tabID }
        let wasSelected = selected == tabID
        if let t = tabs.first(where: { $0.id == tabID }) {
            for p in t.panes { aiPanes.remove(p.id); aiCollapsed.remove(p.id) }
        }
        tabs.removeAll { $0.id == tabID }
        if tabs.isEmpty {
            selected = nil
            window?.performClose(nil)
            return
        }
        if wasSelected {
            let rest = visible.filter { $0.id != tabID }
            selected = rest.isEmpty ? nil : rest[min(v ?? 0, rest.count - 1)].id
            focusTerminal()
        }
    }

    private func closePanes(_ panes: [Pane], then done: @escaping () -> Void) {
        Task {
            var ending: [(Pane, SessionInfo)] = []
            if Prefs.closeTab == .endUnsaved {
                for p in panes {
                    if let s = app.sessions[p.sessionID], s.ephemeral, s.isRunning,
                       !otherPanesShow(p.sessionID, excluding: panes) {
                        ending.append((p, s))
                    }
                }
            }
            var busy: [String] = []
            for (_, s) in ending {
                let fg = await app.foreground(s.id)
                if fg.busy { busy.append("\(fg.name) in “\(s.displayTitle)”") }
            }
            if !busy.isEmpty {
                let a = NSAlert()
                a.messageText = "Close and end the running program?"
                a.informativeText = "\(busy.joined(separator: ", ")) is still running. Closing ends it."
                a.addButton(withTitle: "Close")
                a.addButton(withTitle: "Cancel")
                a.addButton(withTitle: "Keep Running in Background")
                switch a.runModal() {
                case .alertFirstButtonReturn: break
                case .alertThirdButtonReturn: ending = []
                default: return
                }
            }
            // Out of the window first, then detached, so nothing attaches again.
            let closing = panes.compactMap { controllers.removeValue(forKey: $0.id) }
            done()
            for c in closing { c.detach() }
            for (_, s) in ending { app.terminateSession(s.id) }
        }
    }

    private func otherPanesShow(_ sessionID: String, excluding: [Pane]) -> Bool {
        let ex = Set(excluding.map(\.id))
        return tabs.contains { $0.panes.contains { $0.sessionID == sessionID && !ex.contains($0.id) } }
    }

    /// Drops panes whose session was deleted.
    func prune(existing: [String: SessionInfo]) {
        guard !existing.isEmpty || app.phase == .ready else { return }
        var changed = false
        for i in tabs.indices.reversed() {
            let gone = tabs[i].panes.filter { existing[$0.sessionID] == nil }
            guard !gone.isEmpty else { continue }
            changed = true
            for p in gone { controllers.removeValue(forKey: p.id)?.detach() }
            if let rest = tabs[i].root.removing(where: { existing[$0.sessionID] == nil }) {
                tabs[i].root = rest
                if !rest.contains(tabs[i].focusedPaneID) { tabs[i].focusedPaneID = rest.panes[0].id }
            } else {
                if selected == tabs[i].id { selected = nil }
                tabs.remove(at: i)
            }
        }
        // Stay in the workspace: its next tab, or its empty state.
        if changed && selected == nil { selected = visibleTabs.first?.id }
    }

    /// Detaches every terminal (window closing).
    func detachAll() {
        for (_, c) in controllers { c.detach() }
        controllers.removeAll()
    }

    // MARK: - tab management

    func togglePin(_ tabID: UUID) {
        guard let i = tabs.firstIndex(where: { $0.id == tabID }) else { return }
        var t = tabs.remove(at: i)
        t.pinned.toggle()
        tabs.insert(t, at: t.pinned ? firstUnpinnedIndex : max(firstUnpinnedIndex, 0))
    }

    func rename(_ tabID: UUID, _ title: String) {
        guard let i = tabs.firstIndex(where: { $0.id == tabID }) else { return }
        tabs[i].customTitle = title.isEmpty ? nil : title
    }

    func move(_ tabID: UUID, before target: UUID) {
        guard tabID != target, let from = tabs.firstIndex(where: { $0.id == tabID }) else { return }
        let t = tabs.remove(at: from)
        let to = tabs.firstIndex(where: { $0.id == target }) ?? tabs.count
        tabs.insert(t, at: to)
    }

    func selectNext(_ delta: Int) {
        let tabs = visibleTabs
        guard !tabs.isEmpty else { return }
        let i = tabs.firstIndex { $0.id == selected } ?? 0
        selected = tabs[(i + delta + tabs.count) % tabs.count].id
    }

    func select(index: Int) {
        let tabs = visibleTabs
        guard !tabs.isEmpty else { return }
        selected = tabs[index == 9 ? tabs.count - 1 : min(index - 1, tabs.count - 1)].id
    }

    func focusPane(_ tabID: UUID, _ paneID: UUID) {
        guard let i = tabs.firstIndex(where: { $0.id == tabID }), tabs[i].root.contains(paneID) else { return }
        if tabs[i].focusedPaneID != paneID { tabs[i].focusedPaneID = paneID }
        markWantsFocus()
    }

    // MARK: - persistence (window restoration)

    func encode() -> Data? {
        try? JSONEncoder().encode(Saved(tabs: tabs, selected: selected, workspaceID: workspaceID, lastSelected: lastSelected,
                                        aiPanes: Array(aiPanes.intersection(allPaneIDs)),
                                        aiCollapsed: Array(aiCollapsed.intersection(allPaneIDs))))
    }

    func restore(_ data: Data?) {
        guard tabs.isEmpty, let data, let s = try? JSONDecoder().decode(Saved.self, from: data) else { return }
        tabs = s.tabs.filter { !$0.panes.isEmpty }
        lastSelected = s.lastSelected ?? [:]
        workspaceID = s.workspaceID
        selected = s.selected ?? tabs.first?.id
        aiPanes = Set(s.aiPanes ?? []).intersection(allPaneIDs)
        aiCollapsed = Set(s.aiCollapsed ?? []).intersection(aiPanes)
        // Saved by an earlier version, when the assistant was per tab.
        for t in tabs where s.aiTabs?.contains(t.id) == true { aiPanes.insert(t.focusedPaneID) }
    }

    private var allPaneIDs: Set<UUID> { Set(tabs.flatMap { $0.panes.map(\.id) }) }

    private struct Saved: Codable {
        var tabs: [Tab]
        var selected: UUID?
        var workspaceID: String?
        var lastSelected: [String: UUID]?
        var aiTabs: [UUID]? // read only, from earlier versions
        var aiPanes: [UUID]?
        var aiCollapsed: [UUID]?
    }

    func applyAppearance() {
        for (_, c) in controllers { c.applyAppearance() }
    }
}
