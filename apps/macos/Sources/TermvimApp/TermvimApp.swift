import AppKit
import SwiftUI
import TermvimKit

@main
struct TermvimApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate
    @StateObject private var app = AppModel.shared

    init() {
        // The View menu has its own full-screen item on ⌘Return; without this
        // AppKit adds a second one. Read when the menus are built, so it is
        // registered before the application starts.
        UserDefaults.standard.register(defaults: ["NSFullScreenMenuItemEverywhere": false])
    }

    var body: some Scene {
        WindowGroup("Termvim", id: "main") {
            WindowRoot()
                .environmentObject(app)
                .onAppear { app.start() }
        }
        // The terminal fills the window; the title bar is drawn by TopBar in
        // the theme's colours (see Chrome.swift).
        .windowStyle(.hiddenTitleBar)
        .commands { TermvimCommands() }

        Window("Remote Access", id: "remote") {
            RemoteAccessView().environmentObject(app)
        }
        .keyboardShortcut("r", modifiers: [.command, .shift])
        .defaultSize(width: 600, height: 640)

        Window("Approve Device", id: "pairing") {
            PairingApprovalWindow().environmentObject(app)
        }
        .windowResizability(.contentSize)

        Settings {
            SettingsView().environmentObject(app)
        }

        // In the menu bar only while remote access is on (or a device waits):
        // it is how you see and stop remote access with every window closed.
        MenuBarExtra(isInserted: Binding(get: { app.remote?.enabled == true || !app.pairingRequests.isEmpty },
                                         set: { _ in })) {
            MenuBarContent().environmentObject(app)
        } label: {
            MenuBarLabel().environmentObject(app)
        }
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationWillFinishLaunching(_ notification: Notification) {
        // Running unbundled (swift run) still gets a Dock icon and menu bar.
        NSApp.setActivationPolicy(.regular)
        // Termvim has its own tab bar; native window tabs would duplicate it
        // (and its menu items clash with ours).
        NSWindow.allowsAutomaticWindowTabbing = false
    }

    func applicationDidFinishLaunching(_ notification: Notification) {
        LaunchClock.mark("did finish launching")
        NSApp.activate(ignoringOtherApps: true)
        Task { @MainActor in
            AppModel.shared.start()
            Updater.shared.start()
        }
    }

    func applicationShouldTerminate(_ sender: NSApplication) -> NSApplication.TerminateReply {
        let running = MainActor.assumeIsolated { AppModel.shared.sessions.values.filter(\.isRunning).count }
        if running > 0 && Prefs.confirmQuit {
            let a = NSAlert()
            a.messageText = "Quit Termvim?"
            a.informativeText = "\(running) running session\(running == 1 ? "" : "s") will be ended, including programs running in them and any remote connections."
            a.addButton(withTitle: "Quit")
            a.addButton(withTitle: "Cancel")
            if a.runModal() != .alertFirstButtonReturn { return .terminateCancel }
        }
        return .terminateNow
    }

    func applicationWillTerminate(_ notification: Notification) {
        MainActor.assumeIsolated { AppModel.shared.shutdown() }
    }

    func applicationShouldTerminateAfterLastWindowClosed(_ sender: NSApplication) -> Bool { false }

    /// A click on the Dock icon with every window closed opens a terminal
    /// window; SwiftUI does not do it by itself here. Minimised and hidden
    /// windows are left to AppKit, which brings them back.
    func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
        MainActor.assumeIsolated {
            guard !flag, !sender.isHidden, !sender.windows.contains(where: \.isMiniaturized),
                  let open = PairingWindowPresenter.shared.open else { return true }
            open("main")
            return false
        }
    }
}

struct TermvimCommands: Commands {
    /// For menu titles only (SwiftUI updates them when it changes).
    @FocusedObject private var win: WindowModel?

    /// The window commands act on: the key window's model. SwiftUI's focused
    /// value may be missing just after a new terminal takes focus, and ⌘W
    /// then closed the whole window. Nil when the key window is not a
    /// terminal window (Settings, Remote Access).
    private var target: WindowModel? {
        guard let w = NSApp.keyWindow else { return win }
        return WindowModel.model(for: w) ?? w.sheetParent.flatMap { WindowModel.model(for: $0) }
    }
    @Environment(\.openWindow) private var openWindow
    @AppStorage(Prefs.sidebarModeKey) private var sidebarMode = Prefs.SidebarMode.onDemand
    @AppStorage(Prefs.aiShortcutKey) private var aiShortcut = Prefs.AIShortcut.cmdI

    var body: some Commands {
        CommandGroup(after: .appInfo) {
            Button("Check for Updates…") { Task { await Updater.shared.check(manual: true) } }
        }
        CommandGroup(replacing: .sidebar) {
            Button(win?.aiOpen == true ? "Hide Assistant" : "Show Assistant") { target?.toggleAI() }
                .keyboardShortcut(aiShortcut.shortcut)
            Divider()
            Button(sidebarMode == .pinned ? "Collapse Sidebar" : (win?.sidebarPeek == true ? "Hide Sidebar" : "Show Sidebar")) {
                target?.toggleSidebar()
            }
            .keyboardShortcut("s", modifiers: [.command, .control])
            Toggle("Keep Sidebar Open", isOn: Binding(get: { sidebarMode == .pinned },
                                                      set: { pinned in
                                                          if let w = target { w.setSidebarPinned(pinned) } else { sidebarMode = pinned ? .pinned : .onDemand }
                                                      }))
            Divider()
            Button("Command Palette…") { target?.togglePalette() }
                .keyboardShortcut("p", modifiers: [.command, .shift])
            Divider()
            // ⌘Return, as in iTerm and Ghostty. It replaces the item macOS
            // adds (see applicationWillFinishLaunching); fn-F still works.
            Button("Toggle Full Screen") {
                (NSApp.keyWindow ?? NSApp.mainWindow)?.toggleFullScreen(nil)
            }
            .keyboardShortcut(.return, modifiers: .command)
            Divider()
        }
        // macOS's own Close and Close All: Close Window (⇧⌘W) replaces them,
        // and ⌘W is Close (pane or tab) below.
        CommandGroup(replacing: .saveItem) {}
        CommandGroup(after: .newItem) {
            Button("New Tab") { target?.newTab() }
                .keyboardShortcut("t")
            Button("New Workspace…") { target?.newWorkspacePrompt = true }
                .keyboardShortcut("n", modifiers: [.command, .control])
            // As in Ghostty: ⌘W closes the focused pane, or the tab when it has
            // one pane. A fixed title, so SwiftUI never swaps the item.
            Button("Close") {
                if let w = target { w.closeFocused() } else { NSApp.keyWindow?.performClose(nil) }
            }
            .keyboardShortcut("w")
            Button("Close Tab") {
                if let w = target, let id = w.selected { w.close(id) } else { NSApp.keyWindow?.performClose(nil) }
            }
            .keyboardShortcut("w", modifiers: [.command, .option])
            Button("Close Window") { NSApp.keyWindow?.performClose(nil) }
                .keyboardShortcut("w", modifiers: [.command, .shift])
            Divider()
            Button("Split Right") { target?.splitFocused(vertical: false) }
                .keyboardShortcut("d")
            Button("Split Down") { target?.splitFocused(vertical: true) }
                .keyboardShortcut("d", modifiers: [.command, .shift])
        }
        CommandGroup(after: .textEditing) {
            Button("Find…") { sendFind(.showFindPanel) }.keyboardShortcut("f")
            Button("Find Next") { sendFind(.next) }.keyboardShortcut("g")
            Button("Find Previous") { sendFind(.previous) }.keyboardShortcut("g", modifiers: [.command, .shift])
        }
        CommandMenu("Terminal") {
            Button("Clear") { target?.focusedController()?.clearScreen() }
                .keyboardShortcut("k")
            Divider()
            Button("Bigger") { bumpFont(1) }.keyboardShortcut("+")
            Button("Smaller") { bumpFont(-1) }.keyboardShortcut("-")
            Button("Actual Size") { Prefs.fontSize = 13; NotificationCenter.default.post(name: .termvimAppearanceChanged, object: nil) }
                .keyboardShortcut("0")
            Divider()
            Button("Take Control of Size") { target?.focusedController()?.takeControl() }
                .keyboardShortcut("f", modifiers: [.command, .option])
            Button("Restart Session") { target?.focusedController()?.restartSession() }
            Divider()
            Button("Remote Access…") { openWindow(id: "remote") }
        }
        CommandGroup(before: .windowList) {
            Button("Select Pane Left") { target?.moveFocus(.left) }.keyboardShortcut(.leftArrow, modifiers: [.command, .option])
            Button("Select Pane Right") { target?.moveFocus(.right) }.keyboardShortcut(.rightArrow, modifiers: [.command, .option])
            Button("Select Pane Above") { target?.moveFocus(.up) }.keyboardShortcut(.upArrow, modifiers: [.command, .option])
            Button("Select Pane Below") { target?.moveFocus(.down) }.keyboardShortcut(.downArrow, modifiers: [.command, .option])
            Divider()
            Button("Show Next Tab") { target?.selectNext(1) }.keyboardShortcut("]", modifiers: [.command, .shift])
            Button("Show Previous Tab") { target?.selectNext(-1) }.keyboardShortcut("[", modifiers: [.command, .shift])
            ForEach(1...9, id: \.self) { i in
                Button("Select Tab \(i)") { target?.select(index: i) }.keyboardShortcut(KeyEquivalent(Character("\(i)")))
            }
            Divider()
            Button("Next Workspace") { target?.switchWorkspace(by: 1) }
                .keyboardShortcut(.downArrow, modifiers: [.command, .control])
            Button("Previous Workspace") { target?.switchWorkspace(by: -1) }
                .keyboardShortcut(.upArrow, modifiers: [.command, .control])
            ForEach(1...9, id: \.self) { i in
                Button("Workspace \(i)") { target?.switchWorkspace(index: i) }
                    .keyboardShortcut(KeyEquivalent(Character("\(i)")), modifiers: [.command, .control])
            }
            Divider()
        }
    }

    private func sendFind(_ action: NSFindPanelAction) {
        let item = NSMenuItem()
        item.tag = Int(action.rawValue)
        NSApp.sendAction(#selector(NSTextView.performFindPanelAction(_:)), to: nil, from: item)
    }
}

/// Always-rendered menu bar label; also wires the window opener used by
/// model code (pairing requests) since it exists even with no windows open.
struct MenuBarLabel: View {
    @EnvironmentObject var app: AppModel
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        Image(systemName: icon)
            .onAppear { PairingWindowPresenter.shared.wire(openWindow) }
    }

    private var icon: String {
        if !app.pairingRequests.isEmpty { return "person.badge.key" }
        guard let r = app.remote, r.enabled else { return "terminal" }
        return r.tunnel.state == "online" || r.tunnel.provider == "none" ? "antenna.radiowaves.left.and.right" : "exclamationmark.triangle"
    }
}

struct MenuBarContent: View {
    @EnvironmentObject var app: AppModel
    @Environment(\.openWindow) private var openWindow

    var body: some View {
        if let r = app.remote, r.enabled {
            Text(r.tunnel.provider == "none" ? "Remote access: this Mac only" : "Remote access: \(r.tunnel.state)")
            if let u = r.tunnel.publicUrl { Text(u) }
            Text("\(r.connected) device connection\(r.connected == 1 ? "" : "s")")
        } else {
            Text("Remote access is off")
        }
        let running = app.sessions.values.filter(\.isRunning).count
        Text("\(running) running session\(running == 1 ? "" : "s")")
        Divider()
        if !app.pairingRequests.isEmpty {
            Button("Review Pairing Request…") { NSApp.activate(ignoringOtherApps: true); openWindow(id: "pairing") }
        }
        Button("Remote Access…") { NSApp.activate(ignoringOtherApps: true); openWindow(id: "remote") }
        if app.remote?.enabled == true {
            Button("Turn Off Remote Access") { app.disableRemote() }
        }
        Button("New Window") { NSApp.activate(ignoringOtherApps: true); openWindow(id: "main") }
        Divider()
        Button("Quit Termvim") { NSApp.terminate(nil) }.keyboardShortcut("q")
    }
}
