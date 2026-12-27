import SwiftUI
import TermvimKit

/// The title bar. With one tab it shows the title, like a plain terminal
/// window; with more it holds the tabs. Pinned tabs stay at the left.
struct TopBar: View {
    @EnvironmentObject var app: AppModel
    @ObservedObject var win: WindowModel
    var leadingInset: CGFloat
    var height: CGFloat
    @Environment(\.chrome) private var chrome
    @State private var renaming: UUID?
    @State private var renameText = ""

    /// The active workspace's tabs; each workspace has its own.
    private var tabs: [Tab] { win.visibleTabs }

    /// With more than one workspace, the title says which one is shown.
    private var singleTitle: String {
        let title = win.selectedTab.map { win.title(for: $0) } ?? "Termvim"
        guard app.workspaces.count > 1, let ws = win.activeWorkspaceID.flatMap({ app.group($0)?.name }) else { return title }
        return "\(ws) — \(title)"
    }

    var body: some View {
        Group {
            if tabs.count <= 1 {
                TitleLayout(leading: leadingInset) {
                    Text(singleTitle)
                        .font(.system(size: 13, weight: .semibold))
                        .foregroundStyle(chrome.secondary)
                        .lineLimit(1)
                        .truncationMode(.middle)
                        .frame(maxWidth: .infinity)
                        .clipped()
                        .allowsHitTesting(false)
                        .accessibilityAddTraits(.isHeader)
                    controls
                }
            } else {
                HStack(spacing: 0) {
                    Color.clear.frame(width: leadingInset)
                    tabStrip
                    controls
                }
            }
        }
        .frame(height: height)
        .background(WindowDragArea())
        .background(tabs.count <= 1 ? chrome.background : chrome.bar)
        .alert("Rename Tab", isPresented: Binding(get: { renaming != nil }, set: { if !$0 { renaming = nil } })) {
            TextField("Title (empty to follow the program)", text: $renameText)
            Button("Rename") {
                if let id = renaming { win.rename(id, renameText) }
                renaming = nil
            }
            Button("Cancel", role: .cancel) { renaming = nil }
        }
    }

    private var controls: some View {
        HStack(spacing: 0) {
            RemoteChip().padding(.leading, 8)
            AIToggle(win: win).padding(.leading, 4)
            newTabButton.padding(.horizontal, 6)
        }
    }

    private var tabStrip: some View {
        GeometryReader { geo in
            let count = CGFloat(max(tabs.count, 1))
            let width = min(240, max(118, (geo.size.width - 1) / count))
            ScrollViewReader { proxy in
                ScrollView(.horizontal, showsIndicators: false) {
                    HStack(spacing: 0) {
                        ForEach(Array(tabs.enumerated()), id: \.element.id) { i, tab in
                            TabItem(tab: tab, index: i, count: tabs.count, title: win.title(for: tab),
                                    selected: tab.id == win.selected,
                                    nextSelected: i + 1 < tabs.count && tabs[i + 1].id == win.selected,
                                    session: app.sessions[tab.primary.sessionID], width: width, height: height,
                                    select: { win.selected = tab.id; win.focusTerminal() },
                                    close: { win.close(tab.id) },
                                    rename: { renameText = tab.customTitle ?? ""; renaming = tab.id },
                                    togglePin: { win.togglePin(tab.id) })
                                .id(tab.id)
                                .onDrag { NSItemProvider(object: "tab:\(tab.id.uuidString)" as NSString) }
                                .onDrop(of: [.plainText], isTargeted: nil) { providers in
                                    dropTab(providers, before: tab.id)
                                }
                                .contextMenu { menu(tab) }
                        }
                    }
                }
                .onChange(of: win.selected) { _, id in
                    if let id { withAnimation { proxy.scrollTo(id) } }
                }
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("Tabs")
    }

    private var newTabButton: some View {
        Menu {
            Button("New Tab") { win.newTab() }
            if !app.profiles.isEmpty {
                Section("New Tab with Profile") {
                    ForEach(app.profiles) { p in
                        Button(p.name) { win.newTab(profileID: p.id) }
                    }
                }
            }
        } label: {
            Image(systemName: "plus")
                .font(.system(size: 13, weight: .medium))
                .foregroundStyle(chrome.secondary)
        } primaryAction: {
            win.newTab()
        }
        .menuStyle(.borderlessButton)
        .menuIndicator(.hidden)
        .fixedSize()
        .frame(width: 28, height: 28)
        .contentShape(Rectangle())
        .help("New Tab (⌘T). Hold for profiles.")
        .accessibilityLabel("New Tab")
    }

    @ViewBuilder
    private func menu(_ tab: Tab) -> some View {
        Button("Rename Tab…") { renameText = tab.customTitle ?? ""; renaming = tab.id }
        Button(tab.pinned ? "Unpin Tab" : "Pin Tab") { win.togglePin(tab.id) }
        Button("Duplicate Tab") { win.duplicate(tab) }
        Button("Split Right") { win.split(tab.id, vertical: false) }
        Button("Split Down") { win.split(tab.id, vertical: true) }
        if let s = app.sessions[tab.primary.sessionID], s.ephemeral {
            Button("Keep Session in Sidebar") { app.saveSession(s.id) }
        }
        Divider()
        Button("Close Tab") { win.close(tab.id) }
        Button("Close Other Tabs") { win.closeOthers(tab.id) }
    }

    private func dropTab(_ providers: [NSItemProvider], before target: UUID) -> Bool {
        guard let p = providers.first else { return false }
        _ = p.loadObject(ofClass: NSString.self) { obj, _ in
            guard let s = obj as? String, s.hasPrefix("tab:"), let id = UUID(uuidString: String(s.dropFirst(4))) else { return }
            Task { @MainActor in win.move(id, before: target) }
        }
        return true
    }
}

/// The title bar with one tab: the title, then the controls at the trailing
/// edge. The controls' width changes with the remote chip, so the title is
/// placed around their real size (see TitlePlacement).
private struct TitleLayout: Layout {
    var leading: CGFloat

    func sizeThatFits(proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) -> CGSize {
        let ideal = subviews.map { $0.sizeThatFits(.unspecified) }
        return CGSize(width: proposal.width ?? leading + ideal.reduce(0) { $0 + $1.width },
                      height: proposal.height ?? ideal.map(\.height).max() ?? 0)
    }

    func placeSubviews(in bounds: CGRect, proposal: ProposedViewSize, subviews: Subviews, cache: inout ()) {
        guard subviews.count == 2 else { return }
        let controls = subviews[1].sizeThatFits(.unspecified)
        subviews[1].place(at: CGPoint(x: bounds.maxX, y: bounds.midY), anchor: .trailing, proposal: ProposedViewSize(controls))
        // Rounded up: a fraction of a point short would add an ellipsis.
        let ideal = subviews[0].sizeThatFits(.unspecified)
        let span = TitlePlacement.span(title: ideal.width.rounded(.up), bar: bounds.width, leading: leading, controls: controls.width)
        subviews[0].place(at: CGPoint(x: bounds.minX + span.x, y: bounds.midY), anchor: .leading,
                          proposal: ProposedViewSize(width: span.width, height: ideal.height))
    }
}

/// One tab. The selected tab takes the terminal's background so it joins
/// the terminal below; close sits at the leading edge and shows on hover;
/// the ⌘-number shortcut shows at the trailing edge.
struct TabItem: View {
    let tab: Tab
    let index: Int
    let count: Int
    let title: String
    let selected: Bool
    let nextSelected: Bool
    let session: SessionInfo?
    let width: CGFloat
    let height: CGFloat
    let select: () -> Void
    let close: () -> Void
    let rename: () -> Void
    let togglePin: () -> Void
    @Environment(\.chrome) private var chrome
    @State private var hover = false

    var body: some View {
        HStack(spacing: 4) {
            Button(action: close) {
                Image(systemName: "xmark")
                    .font(.system(size: 9, weight: .bold))
                    .frame(width: 18, height: 18)
                    .background(hover ? chrome.hover : .clear, in: RoundedRectangle(cornerRadius: 4))
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .foregroundStyle(chrome.secondary)
            .opacity(hover ? 1 : 0)
            .help("Close Tab (⌘W)")
            .accessibilityHidden(true) // offered as a VoiceOver action on the tab
            Spacer(minLength: 0)
            indicators
            Text(title)
                .font(.system(size: 12, weight: selected ? .semibold : .regular))
                .foregroundStyle(selected ? chrome.foreground : chrome.secondary)
                .lineLimit(1)
                .truncationMode(.middle)
            Spacer(minLength: 0)
            Text(index < 9 ? "⌘\(index + 1)" : "")
                .font(.system(size: 11).monospacedDigit())
                .foregroundStyle(chrome.tertiary)
                .frame(width: 22, alignment: .trailing)
                .opacity(width >= 150 ? 1 : 0)
                .accessibilityHidden(true)
        }
        .padding(.horizontal, 6)
        .frame(width: width, height: height)
        .background(selected ? chrome.background : hover ? chrome.hover : .clear)
        .overlay(alignment: .trailing) {
            if !selected && !nextSelected {
                chrome.separator.frame(width: 1, height: height * 0.5)
            }
        }
        .contentShape(Rectangle())
        .onTapGesture(perform: select)
        .onHover { hover = $0 }
        .help(session?.currentDir ?? title)
        .accessibilityElement(children: .ignore)
        .accessibilityLabel(accessibilityText)
        .accessibilityAddTraits(selected ? [.isButton, .isSelected] : .isButton)
        .accessibilityAction(.default, select)
        .accessibilityAction(named: "Close Tab", close)
        .accessibilityAction(named: "Rename Tab", rename)
        .accessibilityAction(named: tab.pinned ? "Unpin Tab" : "Pin Tab", togglePin)
    }

    @ViewBuilder
    private var indicators: some View {
        if tab.pinned {
            Image(systemName: "pin.fill").font(.system(size: 9)).foregroundStyle(chrome.secondary)
        }
        if let s = session, !s.isRunning {
            StatusIcon(status: s.status)
        }
        if case let .split(_, vertical, _, _, _) = tab.root {
            Image(systemName: tab.panes.count > 2 ? "rectangle.split.2x2" : vertical ? "rectangle.split.1x2" : "rectangle.split.2x1")
                .font(.system(size: 10)).foregroundStyle(chrome.secondary)
        }
        if let r = session?.remoteClients, r > 0 {
            Image(systemName: "antenna.radiowaves.left.and.right").font(.system(size: 10)).foregroundStyle(.orange)
        }
    }

    private var accessibilityText: String {
        var parts = ["Tab \(index + 1) of \(count)", title]
        if tab.pinned { parts.append("pinned") }
        if let s = session, !s.isRunning { parts.append(StatusIcon.describe(s.status)) }
        if tab.isSplit { parts.append("split into \(tab.panes.count) panes") }
        if let r = session?.remoteClients, r > 0 { parts.append("\(r) remote device\(r == 1 ? "" : "s") connected") }
        return parts.joined(separator: ", ")
    }
}

/// Shows or hides the assistant in the focused pane. The dot means a pane in
/// this tab whose assistant is hidden is waiting for an answer or approval.
struct AIToggle: View {
    @ObservedObject var win: WindowModel
    @ObservedObject private var ai = AIStore.shared
    @AppStorage(Prefs.aiShortcutKey) private var shortcut = Prefs.AIShortcut.cmdI

    var body: some View {
        let waiting = win.selectedTab?.panes.contains { p in
            ai.conversations[p.sessionID]?.needsUser != nil && !win.aiPanes.contains(p.id)
        } ?? false
        IconButton(symbol: win.aiOpen ? "sparkles.rectangle.stack.fill" : "sparkles",
                   label: win.aiOpen ? "Hide Assistant" : "Show Assistant",
                   help: (win.aiOpen ? "Hide Assistant" : "Show Assistant") + (shortcut == .none ? "" : " (\(shortcut.label))"),
                   size: 26, tint: win.aiOpen ? .accentColor : nil) { win.toggleAI() }
            .overlay(alignment: .topTrailing) {
                if waiting {
                    Circle().fill(.orange).frame(width: 7, height: 7).offset(x: -3, y: 3).accessibilityHidden(true)
                }
            }
            .accessibilityValue(waiting ? "Waiting for you" : "")
    }
}
