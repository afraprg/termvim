import AppKit
import SwiftUI
import TermvimKit

/// Root view of a terminal window: title bar with tabs, sidebar (docked or
/// rail), panes.
struct WindowRoot: View {
    @EnvironmentObject var app: AppModel
    @StateObject private var win = WindowModel()
    @SceneStorage("termvim.tabs") private var saved: Data?
    @State private var restored = false
    @State private var metrics = TitlebarMetrics()
    @State private var theme = Theme.current
    @State private var newWorkspaceName = ""
    @State private var resizeHover = false
    @AppStorage(Prefs.sidebarModeKey) private var sidebarMode = Prefs.SidebarMode.onDemand
    @AppStorage(Prefs.sidebarWidthKey) private var sidebarWidth = 250.0
    @Environment(\.colorSchemeContrast) private var contrast
    @Environment(\.accessibilityReduceMotion) private var reduceMotion
    @Environment(\.openWindow) private var openWindow

    private var chrome: Chrome { Chrome.from(theme, highContrast: contrast == .increased) }

    var body: some View {
        Group {
            switch app.phase {
            case .starting:
                VStack(spacing: 0) {
                    Color.clear.frame(height: metrics.height).background(WindowDragArea())
                    ProgressView("Starting the terminal core…")
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                }
            case let .failed(msg):
                VStack(spacing: 12) {
                    Image(systemName: "exclamationmark.triangle").font(.largeTitle).foregroundStyle(.orange)
                        .accessibilityHidden(true)
                    Text("Termvim could not start").font(.title2).accessibilityAddTraits(.isHeader)
                    Text(msg).multilineTextAlignment(.center).foregroundStyle(.secondary).frame(maxWidth: 460)
                    Button("Try Again") { app.restartCore() }.keyboardShortcut(.defaultAction)
                }
                .padding(40)
                .frame(maxWidth: .infinity, maxHeight: .infinity)
            case .ready:
                ready.onAppear { restore() }
            }
        }
        .foregroundStyle(chrome.foreground)
        .background(chrome.background)
        .environment(\.chrome, chrome)
        .background(WindowConfigurator(isDark: theme.isDark, background: theme.backgroundColor, metrics: $metrics,
                                       onWindow: { win.window = $0 }))
        .ignoresSafeArea(.container, edges: .top)
        .frame(minWidth: 640, minHeight: 360)
        .overlay(alignment: .bottom) { ToastView() }
        .focusedSceneObject(win)
        // In every phase, so the Dock icon can reopen a window closed early.
        .onAppear { PairingWindowPresenter.shared.wire(openWindow) }
        .onChange(of: win.tabs) { _, _ in persist() }
        .onChange(of: win.selected) { _, _ in persist() }
        .onChange(of: win.workspaceID) { _, _ in persist() }
        .alert("New Workspace", isPresented: $win.newWorkspacePrompt) {
            TextField("Name", text: $newWorkspaceName)
            Button("Create") {
                win.createWorkspace(named: newWorkspaceName)
                newWorkspaceName = ""
            }
            .keyboardShortcut(.defaultAction)
            Button("Cancel", role: .cancel) { newWorkspaceName = "" }
        } message: {
            Text("A workspace has its own tabs, groups and sessions, such as one per project.")
        }
        .onChange(of: app.sessions) { _, s in win.prune(existing: s) }
        .onChange(of: sidebarMode) { _, _ in win.sidebarPeek = false }
        .onReceive(NotificationCenter.default.publisher(for: .termvimAppearanceChanged)) { _ in
            theme = Theme.current
            win.applyAppearance()
        }
        .onDisappear { win.detachAll() }
        .navigationTitle(win.selectedTab.map { win.title(for: $0) } ?? "Termvim")
    }

    private var ready: some View {
        HStack(spacing: 0) {
            if sidebarMode == .pinned {
                SidebarPanel(win: win, style: .docked, headerHeight: metrics.height, lightsWidth: metrics.lightsWidth)
                    .frame(width: sidebarWidth)
                    .overlay(alignment: .trailing) { resizeHandle }
                    .transition(.move(edge: .leading))
            }
            VStack(spacing: 0) {
                // With the rail, tabs start where the rail ends: the rail is as
                // wide as the traffic lights (see TitlebarMetrics.railWidth).
                TopBar(win: win, leadingInset: sidebarMode == .pinned ? 4 : metrics.railWidth + 1, height: metrics.height)
                HStack(spacing: 0) {
                    if sidebarMode == .onDemand {
                        SidebarRail(win: win, width: metrics.railWidth)
                        // No line beside the rail (see Chrome.sidebarEdge).
                        chrome.sidebarEdge.frame(width: 1).accessibilityHidden(true)
                    }
                    ZStack(alignment: .topLeading) {
                        TabContent(win: win)
                        if win.sidebarPeek && sidebarMode == .onDemand {
                            Color.black.opacity(0.18)
                                .contentShape(Rectangle())
                                .onTapGesture { win.hideSidebarPeek() }
                                .accessibilityHidden(true)
                                .transition(.opacity)
                            SidebarPanel(win: win, style: .overlay, headerHeight: 40, lightsWidth: 0)
                                .frame(width: min(max(sidebarWidth, 260), 360))
                                .frame(maxHeight: .infinity)
                                // It floats over the terminal, so it does get an edge.
                                .overlay(alignment: .trailing) { chrome.separator.frame(width: 1) }
                                .shadow(color: .black.opacity(0.35), radius: 16, x: 4)
                                .transition(reduceMotion ? .opacity : .move(edge: .leading).combined(with: .opacity))
                        }
                    }
                }
            }
        }
        .overlay(alignment: .top) {
            if win.paletteOpen {
                ZStack(alignment: .top) {
                    Color.black.opacity(0.2)
                        .contentShape(Rectangle())
                        .onTapGesture { win.togglePalette() }
                        .accessibilityHidden(true)
                    CommandPalette(win: win)
                        .padding(.top, metrics.height + 24)
                        .padding(.bottom, 24)
                        .frame(maxHeight: .infinity, alignment: .top)
                }
                .transition(.opacity)
            }
        }
        .animation(reduceMotion ? nil : .snappy(duration: 0.2), value: win.sidebarPeek)
        .animation(reduceMotion ? nil : .snappy(duration: 0.2), value: sidebarMode)
        .animation(reduceMotion ? nil : .easeOut(duration: 0.12), value: win.paletteOpen)
    }

    /// Drag to resize the docked sidebar.
    private var resizeHandle: some View {
        ZStack {
            // The line shows only while the pointer is on the handle.
            (resizeHover ? chrome.separator : chrome.sidebarEdge).frame(width: 1)
        }
        .frame(width: 7)
        .contentShape(Rectangle())
        .onHover { inside in
            resizeHover = inside
            if inside { NSCursor.resizeLeftRight.push() } else { NSCursor.pop() }
        }
        .gesture(DragGesture(minimumDistance: 1, coordinateSpace: .global).onChanged { v in
            sidebarWidth = min(420, max(190, v.location.x))
        })
        .offset(x: 3)
        .accessibilityHidden(true)
    }

    private func restore() {
        guard !restored else { return }
        restored = true
        LaunchClock.mark("window content")
        win.restore(saved)
        win.prune(existing: app.sessions)
        if win.selectedTab == nil {
            if let t = win.visibleTabs.first ?? win.tabs.first { win.selected = t.id } else { win.newTab() }
        }
    }

    private func persist() {
        if restored { saved = win.encode() }
    }
}

extension Notification.Name {
    static let termvimAppearanceChanged = Notification.Name("termvimAppearanceChanged")
}

struct ToastView: View {
    @EnvironmentObject var app: AppModel

    var body: some View {
        Group {
            if let t = app.toast {
                Text(t)
                    .font(.callout)
                    .padding(.horizontal, 14).padding(.vertical, 8)
                    .background(.regularMaterial, in: Capsule())
                    .padding(.bottom, 16)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
                    .onTapGesture { app.toast = nil }
            }
        }
        .onChange(of: app.toast) { _, t in if let t { announce(t, priority: .high) } }
    }
}

// MARK: - tab content

struct TabContent: View {
    @ObservedObject var win: WindowModel
    @EnvironmentObject var app: AppModel

    private var workspaceName: String? {
        win.activeWorkspaceID.flatMap { app.group($0)?.name }
    }

    var body: some View {
        if let tab = win.selectedTab {
            SplitNodeView(win: win, tab: tab, node: tab.root, frames: tab.root.frames())
                .id(tab.id)
        } else {
            VStack(spacing: 10) {
                Text(workspaceName.map { "No open tabs in \($0)" } ?? "No open tabs")
                    .font(.title3).accessibilityAddTraits(.isHeader)
                Text("Open a session from the sidebar, or start a new one.").foregroundStyle(.secondary)
                Button("New Tab") { win.newTab() }.keyboardShortcut(.defaultAction)
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity)
        }
    }
}

/// One node of a tab's split tree: a pane, or two children with a divider.
struct SplitNodeView: View {
    @ObservedObject var win: WindowModel
    let tab: Tab
    let node: SplitNode
    /// Every pane's place in the tab, for "top left"-style names.
    let frames: [UUID: CGRect]

    var body: some View {
        switch node {
        case let .pane(p):
            PaneView(controller: win.controller(for: p), split: tab.isSplit, focused: tab.focusedPaneID == p.id,
                     position: tab.isSplit ? position(frames[p.id]) : nil,
                     onFocus: { win.focusPane(tab.id, p.id) }, onClose: { win.closePane(tab.id, pane: p.id) },
                     win: win, paneID: p.id)
                .id(p.id)
        case let .split(id, vertical, ratio, a, b):
            SplitContainer(id: id, vertical: vertical, ratio: ratio, onRatio: { win.setRatio(tab.id, split: id, $0) }) {
                // AnyView: a view cannot contain its own type directly.
                AnyView(SplitNodeView(win: win, tab: tab, node: a, frames: frames))
            } second: {
                AnyView(SplitNodeView(win: win, tab: tab, node: b, frames: frames))
            }
        }
    }

    private func position(_ f: CGRect?) -> String? {
        guard let f else { return nil }
        let e = 0.001
        let v = f.minY < e && f.maxY > 1 - e ? nil : f.minY < e ? "top" : f.maxY > 1 - e ? "bottom" : "middle"
        let h = f.minX < e && f.maxX > 1 - e ? nil : f.minX < e ? "left" : f.maxX > 1 - e ? "right" : "centre"
        return [v, h].compactMap { $0 }.joined(separator: " ")
    }
}

/// Two panes and a draggable divider. The divider has its own strip rather
/// than overlapping the terminals: AppKit views win hit tests over SwiftUI.
struct SplitContainer<First: View, Second: View>: View {
    let id: UUID
    let vertical: Bool
    let ratio: Double
    let onRatio: (Double) -> Void
    @ViewBuilder var first: First
    @ViewBuilder var second: Second
    @Environment(\.chrome) private var chrome

    private let handle: CGFloat = 5
    /// Smallest size a pane keeps while dragging, in points.
    private let minPane: CGFloat = 60

    var body: some View {
        GeometryReader { g in
            let total = vertical ? g.size.height : g.size.width
            let firstLength = ((total - handle) * ratio).rounded()
            let layout = vertical ? AnyLayout(VStackLayout(spacing: 0)) : AnyLayout(HStackLayout(spacing: 0))
            layout {
                first.frame(width: vertical ? nil : firstLength, height: vertical ? firstLength : nil)
                divider(total: total)
                second.frame(maxWidth: .infinity, maxHeight: .infinity)
            }
        }
        .coordinateSpace(name: id)
    }

    private func divider(total: CGFloat) -> some View {
        ZStack {
            chrome.background
            chrome.separator.frame(width: vertical ? nil : 1, height: vertical ? 1 : nil)
        }
        .frame(width: vertical ? nil : handle, height: vertical ? handle : nil)
        .contentShape(Rectangle())
        .onHover { inside in
            if inside { (vertical ? NSCursor.resizeUpDown : NSCursor.resizeLeftRight).push() } else { NSCursor.pop() }
        }
        .gesture(DragGesture(minimumDistance: 1, coordinateSpace: .named(id)).onChanged { v in
            guard total > handle else { return }
            let lo = min(0.5, minPane / total)
            let at = (vertical ? v.location.y : v.location.x) / total
            onRatio(Double(min(1 - lo, max(lo, at))))
        })
        .accessibilityElement()
        .accessibilityLabel(vertical ? "Horizontal divider" : "Vertical divider")
        .accessibilityValue("\(Int((ratio * 100).rounded())) percent")
        .accessibilityAdjustableAction { direction in
            switch direction {
            case .increment: onRatio(ratio + 0.05)
            case .decrement: onRatio(ratio - 0.05)
            @unknown default: break
            }
        }
    }
}

struct PaneView: View {
    @ObservedObject var controller: TerminalController
    @EnvironmentObject var app: AppModel
    @Environment(\.chrome) private var chrome
    var split: Bool
    var focused: Bool
    /// "left", "right", "top" or "bottom" when split; read out by VoiceOver.
    var position: String?
    var onFocus: () -> Void
    var onClose: () -> Void
    /// The window, for the assistant docked in this pane.
    @ObservedObject var win: WindowModel
    var paneID: UUID
    @State private var hover = false
    @State private var paneHeight: CGFloat = 0
    @State private var sizeHUD: String?
    @State private var hudTask: Task<Void, Never>?

    var body: some View {
        let s = controller.state
        let info = app.sessions[controller.sessionID]
        VStack(spacing: 0) {
            // Above the terminal, not over it, so no rows are hidden.
            if s.attached && !s.controller {
                ViewerBanner(state: s, remoteClients: info?.remoteClients ?? 0) { controller.takeControl() }
            }
            ZStack(alignment: .top) {
                TerminalRepresentable(controller: controller)
                    .simultaneousGesture(TapGesture().onEnded { onFocus() })
                if split && !focused {
                    // Like Ghostty: the pane that is not receiving keys is dimmed.
                    chrome.background.opacity(0.45).allowsHitTesting(false)
                }
                if let info, info.isExited || info.status == "stopped" {
                    ExitedOverlay(info: info, restart: { controller.restartSession() }, close: onClose)
                } else if let err = s.error, !s.attached {
                    ExitedOverlay(message: err, restart: { controller.reattach() }, close: onClose)
                }
                if let hud = sizeHUD {
                    Text(hud)
                        .font(.system(size: 13, weight: .semibold).monospacedDigit())
                        .padding(.horizontal, 12).padding(.vertical, 6)
                        .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 8))
                        .frame(maxWidth: .infinity, maxHeight: .infinity)
                        .allowsHitTesting(false)
                        .accessibilityHidden(true)
                }
            }
            if win.aiPanes.contains(paneID) {
                AIDock(win: win, sessionID: controller.sessionID, paneID: paneID, paneHeight: paneHeight, onFocusPane: onFocus)
                    .transition(.move(edge: .bottom).combined(with: .opacity))
            }
        }
        .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { paneHeight = $0 }
        .animation(.snappy(duration: 0.18), value: win.aiPanes.contains(paneID))
        .onHover { hover = $0 }
        .onChange(of: SizeKey(cols: s.ptyCols, rows: s.ptyRows)) { old, new in
            guard old.cols > 0, new.cols > 0, s.attached else { return }
            showSize("\(new.cols) × \(new.rows)")
        }
        .onAppear { controller.term.axName = axName(info) }
        .onChange(of: axName(info)) { _, n in controller.term.axName = n }
        .overlay(alignment: .bottomTrailing) {
            HStack(spacing: 6) {
                if !s.interactive && s.attached {
                    Label("Read-only", systemImage: "eye").font(.caption2.weight(.semibold))
                        .padding(.horizontal, 6).padding(.vertical, 3).background(.thinMaterial, in: Capsule())
                }
                if let r = info?.remoteClients, r > 0 { RemoteBadge(count: r) }
            }
            .padding(8)
            .allowsHitTesting(false)
        }
        .overlay(alignment: .topTrailing) {
            if split {
                IconButton(symbol: "xmark", label: "Close \(position ?? "") Pane", help: "Close Pane", size: 22, action: onClose)
                    .padding(4)
                    .opacity(hover ? 1 : 0)
            }
        }
    }

    private struct SizeKey: Equatable { var cols: Int; var rows: Int }

    private func showSize(_ text: String) {
        sizeHUD = text
        hudTask?.cancel()
        hudTask = Task {
            try? await Task.sleep(nanoseconds: 900_000_000)
            if !Task.isCancelled { sizeHUD = nil }
        }
    }

    private func axName(_ info: SessionInfo?) -> String {
        var name = "Terminal"
        if let n = info?.name { name += ", \(n)" }
        if let p = position { name += ", \(p) pane" }
        if !controller.state.interactive && controller.state.attached { name += ", read-only" }
        return name
    }
}

struct RemoteBadge: View {
    var count: Int
    var body: some View {
        Label("\(count)", systemImage: "antenna.radiowaves.left.and.right")
            .font(.caption2.weight(.semibold))
            .padding(.horizontal, 6).padding(.vertical, 3)
            .background(.orange.opacity(0.85), in: Capsule())
            .foregroundStyle(.white)
            .help("\(count) remote device\(count == 1 ? "" : "s") attached to this session")
    }
}

/// Shown above a terminal whose size another client controls.
struct ViewerBanner: View {
    var state: AttachState
    var remoteClients: Int
    var take: () -> Void
    @Environment(\.chrome) private var chrome

    var body: some View {
        HStack(spacing: 8) {
            Image(systemName: "arrow.up.left.and.arrow.down.right").foregroundStyle(.orange).accessibilityHidden(true)
            Text("Sized for \(remoteClients > 0 ? "a remote device" : "another window") (\(state.ptyCols) × \(state.ptyRows)). Typing here takes the size back.")
                .foregroundStyle(chrome.foreground)
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: 4)
            Button("Fit to This Window", action: take).controlSize(.small).help("⌥⌘F")
        }
        .font(.system(size: 11.5))
        .padding(.horizontal, 10)
        .frame(height: 30)
        // Not into the safe area: the title bar is right above and a style
        // background would otherwise paint over the tabs.
        .background(chrome.bar, ignoresSafeAreaEdges: [])
        .overlay(alignment: .bottom) { chrome.separator.frame(height: 1) }
        .accessibilityElement(children: .contain)
    }
}

struct ExitedOverlay: View {
    var info: SessionInfo?
    var message: String?
    var restart: () -> Void
    var close: () -> Void

    init(info: SessionInfo, restart: @escaping () -> Void, close: @escaping () -> Void) {
        self.info = info
        self.restart = restart
        self.close = close
    }

    init(message: String, restart: @escaping () -> Void, close: @escaping () -> Void) {
        self.message = message
        self.restart = restart
        self.close = close
    }

    var body: some View {
        VStack {
            Spacer()
            HStack(spacing: 12) {
                if let info {
                    Text(info.isExited ? "Process exited\(info.exitCode.map { " with code \($0)" } ?? "")." : "Session is not running.")
                } else if let message {
                    Text(message)
                }
                Button(info == nil ? "Reconnect" : "Restart", action: restart).keyboardShortcut(.return, modifiers: [])
                Button("Close", action: close)
            }
            .font(.callout)
            .padding(12)
            .background(.regularMaterial, in: RoundedRectangle(cornerRadius: 10))
            .padding(20)
        }
    }
}

/// Embeds a controller's AppKit terminal view.
struct TerminalRepresentable: NSViewRepresentable {
    let controller: TerminalController

    // A pane gets a new view when its place in the split tree changes, and
    // SwiftUI may still update the old view before removing it. Only the
    // newest wrapper may hold the terminal, or the old one would take it back
    // and leave the pane empty.
    func makeNSView(context: Context) -> NSView {
        let wrapper = NSView()
        controller.hostOwner = wrapper
        embed(in: wrapper)
        return wrapper
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        if controller.hostOwner === nsView, controller.host.superview !== nsView { embed(in: nsView) }
    }

    private func embed(in wrapper: NSView) {
        let h = controller.host
        h.removeFromSuperview()
        h.translatesAutoresizingMaskIntoConstraints = false
        wrapper.addSubview(h)
        NSLayoutConstraint.activate([
            h.leadingAnchor.constraint(equalTo: wrapper.leadingAnchor),
            h.trailingAnchor.constraint(equalTo: wrapper.trailingAnchor),
            h.topAnchor.constraint(equalTo: wrapper.topAnchor),
            h.bottomAnchor.constraint(equalTo: wrapper.bottomAnchor),
        ])
        DispatchQueue.main.async { if controller.wantsFocus { controller.focus() } }
    }
}
