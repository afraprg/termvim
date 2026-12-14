import AppKit
import SwiftUI
import TermvimKit
import UniformTypeIdentifiers

struct SettingsView: View {
    var body: some View {
        TabView {
            GeneralSettings().tabItem { Label("General", systemImage: "gearshape") }
            AppearanceSettings().tabItem { Label("Appearance", systemImage: "paintpalette") }
            ProfilesSettings().tabItem { Label("Profiles", systemImage: "terminal") }
            AISettingsPane().tabItem { Label("AI", systemImage: "sparkles") }
            ShortcutsSettings().tabItem { Label("Shortcuts", systemImage: "keyboard") }
        }
        .frame(width: 580, height: 560)
    }
}

private struct GeneralSettings: View {
    @EnvironmentObject var app: AppModel
    @State private var closeTab = Prefs.closeTab
    @State private var clipboard = Prefs.clipboardWrite
    @State private var bell = Prefs.audibleBell
    @State private var optionMeta = Prefs.optionAsMeta
    @State private var confirmQuit = Prefs.confirmQuit
    @State private var defaultCwd = ""
    @AppStorage(Prefs.sidebarModeKey) private var sidebarMode = Prefs.SidebarMode.onDemand
    @AppStorage(Prefs.speakOutputKey) private var speakOutput = true
    @AppStorage(Prefs.checkForUpdatesKey) private var checkUpdates = true

    var body: some View {
        Form {
            Section {
                Picker("Sidebar", selection: $sidebarMode) {
                    ForEach(Prefs.SidebarMode.allCases) { Text($0.label).tag($0) }
                }
                .pickerStyle(.radioGroup)
                Text(sidebarMode == .pinned
                     ? "Workspaces and sessions stay beside the terminal. Collapse them with ⌃⌘S."
                     : "A narrow rail shows your workspaces. Click it or press ⌃⌘S to show sessions over the terminal.")
                    .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            Section("Updates") {
                Toggle("Check for updates once a day", isOn: $checkUpdates)
                    .onChange(of: checkUpdates) { _, v in if v { Updater.shared.checkIfDue() } }
                HStack {
                    Text("Asks GitHub for the latest release. Nothing about you or this Mac is sent, and nothing installs without you.")
                        .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    Button("Check Now") { Task { await Updater.shared.check(manual: true) } }
                }
            }
            Section("Accessibility") {
                Toggle("Speak new terminal output with VoiceOver", isOn: $speakOutput)
                Text("When VoiceOver is on, lines printed in the focused terminal are read aloud. Full-screen programs such as vim are not read; use VoiceOver to review the screen instead.")
                    .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
            Section("Behaviour") {
            Picker("Default profile", selection: Binding(get: { app.coreString("defaultProfile") },
                                                         set: { app.setCoreSetting("defaultProfile", $0.isEmpty ? nil : $0) })) {
                Text("Login shell ($SHELL)").tag("")
                ForEach(app.profiles) { Text($0.name).tag($0.id) }
            }
            HStack {
                TextField("Default directory", text: $defaultCwd, prompt: Text("Home folder"))
                Button("Choose…") {
                    let p = NSOpenPanel()
                    p.canChooseDirectories = true
                    p.canChooseFiles = false
                    if p.runModal() == .OK, let u = p.url { defaultCwd = u.path; saveCwd() }
                }
            }
            .onSubmit(saveCwd)
            Picker("When closing a tab", selection: $closeTab) {
                ForEach(Prefs.CloseTab.allCases) { Text($0.label).tag($0) }
            }
            .onChange(of: closeTab) { _, v in Prefs.closeTab = v }
            Picker("Programs writing the clipboard (OSC 52)", selection: $clipboard) {
                ForEach(Prefs.ClipboardWrite.allCases) { Text($0.label).tag($0) }
            }
            .onChange(of: clipboard) { _, v in Prefs.clipboardWrite = v }
            Toggle("Audible bell", isOn: $bell).onChange(of: bell) { _, v in Prefs.audibleBell = v }
            Toggle("Use Option as Meta key", isOn: $optionMeta).onChange(of: optionMeta) { _, v in
                Prefs.optionAsMeta = v
                NotificationCenter.default.post(name: .termvimAppearanceChanged, object: nil)
            }
            Toggle("Confirm before quitting with running sessions", isOn: $confirmQuit)
                .onChange(of: confirmQuit) { _, v in Prefs.confirmQuit = v }
            Text("Programs can never read the clipboard through escape sequences.")
                .font(.caption).foregroundStyle(.secondary)
            }
            SudoTouchIDSection()
        }
        .formStyle(.grouped)
        .onAppear { defaultCwd = app.coreString("defaultCwd") }
    }

    private func saveCwd() {
        app.setCoreSetting("defaultCwd", defaultCwd.isEmpty ? nil : (defaultCwd as NSString).expandingTildeInPath)
    }
}

/// Optional Touch ID for sudo. Termvim only reads /etc/pam.d/sudo_local; the
/// user turns it on or off by running the shown command themselves.
private struct SudoTouchIDSection: View {
    @State private var enabled = SudoTouchID.isEnabled()
    @State private var copied = false
    private let tick = Timer.publish(every: 2, on: .main, in: .common).autoconnect()

    private var command: String { enabled ? SudoTouchID.disableCommand : SudoTouchID.enableCommand }

    var body: some View {
        Section("Touch ID for sudo") {
            if !SudoTouchID.isSupported {
                Text("This version of macOS doesn't include Touch ID for sudo.")
                    .font(.caption).foregroundStyle(.secondary)
            } else {
                LabeledContent("Status") {
                    Label(enabled ? "On" : "Off", systemImage: enabled ? "touchid" : "key")
                        .foregroundStyle(enabled ? Color.green : Color.secondary)
                }
                Text(enabled
                     ? "When a command runs sudo, macOS asks for your fingerprint first and falls back to your password. To turn it off, run this command in a terminal."
                     : "Optional. To use your fingerprint instead of your password when a command runs sudo, run this command once in a terminal. macOS asks for your password one last time.")
                    .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                Text(command)
                    .font(.system(size: 11, design: .monospaced))
                    .textSelection(.enabled)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(8)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .background(RoundedRectangle(cornerRadius: 6).fill(Color.primary.opacity(0.06)))
                HStack {
                    Text("This is a macOS setting for every terminal on this Mac. Termvim only reads \(SudoTouchID.configPath) and never changes it. On a paired phone the fingerprint request shows on this Mac, so type the password on the phone instead.")
                        .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                    Spacer()
                    Button(copied ? "Copied" : "Copy Command") {
                        NSPasteboard.general.clearContents()
                        NSPasteboard.general.setString(command, forType: .string)
                        copied = true
                    }
                }
            }
        }
        .onReceive(tick) { _ in refresh() }
        .onAppear(perform: refresh)
    }

    private func refresh() {
        let now = SudoTouchID.isEnabled()
        if now != enabled { enabled = now; copied = false }
    }
}

private struct AppearanceSettings: View {
    @State private var fontName = Prefs.fontName
    @State private var fontSize = Prefs.fontSize
    @State private var themeID = Prefs.themeID
    @State private var themes = Theme.all
    @State private var error: String?

    private var monospaced: [String] {
        let names = NSFontManager.shared.availableFontFamilies.filter {
            NSFont(name: $0, size: 12)?.isFixedPitch == true
        }
        return (["SF Mono"] + names).reduce(into: [String]()) { if !$0.contains($1) { $0.append($1) } }
    }

    var body: some View {
        Form {
            Section("Theme") {
                LazyVGrid(columns: [GridItem(.adaptive(minimum: 150), spacing: 12)], spacing: 12) {
                    ForEach(themes) { t in
                        ThemeCard(theme: t, selected: t.id == themeID) { themeID = t.id }
                    }
                }
                .padding(.vertical, 4)
                .onChange(of: themeID) { _, v in Prefs.themeID = v; changed() }
                HStack {
                    Button("Import…", action: importTheme)
                    Button("Export Current…", action: exportTheme)
                    if Theme.custom.contains(where: { $0.id == themeID }) {
                        Button("Delete", role: .destructive) {
                            Theme.custom.removeAll { $0.id == themeID }
                            themes = Theme.all
                            themeID = Theme.builtIn[0].id
                        }
                    }
                    Spacer()
                }
                if let error { Label(error, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.red).font(.callout) }
                Text("The window, tabs and sidebar take their colours from the theme. A theme is a JSON file with foreground, background, cursor, selection and 16 ANSI colours (#rrggbb).")
                    .font(.caption).foregroundStyle(.secondary)
            }
            Section("Text") {
                Picker("Font", selection: $fontName) {
                    ForEach(monospaced, id: \.self) { Text($0).tag($0) }
                }
                .onChange(of: fontName) { _, v in Prefs.fontName = v; changed() }
                Stepper("Size: \(Int(fontSize)) pt", value: $fontSize, in: 6...48)
                    .onChange(of: fontSize) { _, v in Prefs.fontSize = v; changed() }
                Text("The quick brown fox — 0O 1lI {} => !=")
                    // The same lookup the terminal uses.
                    .font(Font(NSFont(name: fontName, size: fontSize) ?? .monospacedSystemFont(ofSize: fontSize, weight: .regular)))
                    .lineLimit(1)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .accessibilityLabel("Font sample")
            }
        }
        .formStyle(.grouped)
    }

    private func changed() {
        NotificationCenter.default.post(name: .termvimAppearanceChanged, object: nil)
    }

    private func importTheme() {
        let p = NSOpenPanel()
        p.allowedContentTypes = [.json]
        guard p.runModal() == .OK, let url = p.url else { return }
        do {
            let t = try Theme.decode(try Data(contentsOf: url))
            Theme.custom.append(t)
            themes = Theme.all
            themeID = t.id
            error = nil
        } catch {
            self.error = "Not a valid theme file."
        }
    }

    private func exportTheme() {
        let p = NSSavePanel()
        p.allowedContentTypes = [.json]
        p.nameFieldStringValue = Theme.current.name + ".json"
        guard p.runModal() == .OK, let url = p.url else { return }
        let enc = JSONEncoder()
        enc.outputFormatting = [.prettyPrinted, .sortedKeys]
        try? enc.encode(Theme.current).write(to: url)
    }
}

/// A theme shown as a small terminal, so it is chosen by looking at it.
private struct ThemeCard: View {
    let theme: Theme
    let selected: Bool
    var select: () -> Void

    private func color(_ hex: String) -> Color { Color(nsColor: NSColor(hex: hex) ?? .gray) }

    var body: some View {
        Button(action: select) {
            VStack(alignment: .leading, spacing: 6) {
                VStack(alignment: .leading, spacing: 4) {
                    HStack(spacing: 0) {
                        Text("➜ ").foregroundStyle(color(theme.ansi[2]))
                        Text("~ ").foregroundStyle(color(theme.ansi[6]))
                        Text("git status").foregroundStyle(color(theme.foreground))
                    }
                    HStack(spacing: 0) {
                        Text("modified: ").foregroundStyle(color(theme.ansi[1]))
                        Text("main.go").foregroundStyle(color(theme.foreground))
                    }
                    HStack(spacing: 3) {
                        ForEach(1..<7, id: \.self) { i in
                            RoundedRectangle(cornerRadius: 2).fill(color(theme.ansi[i])).frame(width: 14, height: 6)
                        }
                    }
                    .padding(.top, 2)
                }
                .font(.system(size: 10, design: .monospaced))
                .padding(9)
                .frame(maxWidth: .infinity, alignment: .leading)
                .background(color(theme.background), in: RoundedRectangle(cornerRadius: 7))
                .overlay(RoundedRectangle(cornerRadius: 7)
                    .stroke(selected ? Color.accentColor : Color(nsColor: .separatorColor), lineWidth: selected ? 2.5 : 1))
                HStack(spacing: 5) {
                    Image(systemName: selected ? "checkmark.circle.fill" : "circle")
                        .foregroundStyle(selected ? Color.accentColor : Color.secondary)
                    Text(theme.name).font(.callout).lineLimit(1)
                }
            }
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .accessibilityLabel(theme.name)
        .accessibilityAddTraits(selected ? .isSelected : [])
    }
}

private struct ProfilesSettings: View {
    @EnvironmentObject var app: AppModel
    @State private var editing: ProfileInfo?

    var body: some View {
        VStack(alignment: .leading) {
            List(app.profiles) { p in
                HStack {
                    VStack(alignment: .leading) {
                        Text(p.name)
                        Text(([p.command ?? ""] + (p.args ?? [])).joined(separator: " "))
                            .font(.caption.monospaced()).foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button("Edit…") { editing = p }
                    Button(role: .destructive) { app.deleteProfile(p.id) } label: { Image(systemName: "trash") }
                        .buttonStyle(.borderless)
                }
            }
            HStack {
                Button("Add Profile…") { editing = ProfileInfo(id: "", name: "", command: "/bin/zsh") }
                Spacer()
            }
            .padding(10)
        }
        .sheet(item: $editing) { ProfileEditor(profile: $0) }
    }
}

private struct ProfileEditor: View {
    @EnvironmentObject var app: AppModel
    @Environment(\.dismiss) private var dismiss
    @State var profile: ProfileInfo
    @State private var args = ""
    @State private var env = ""

    var body: some View {
        Form {
            TextField("Name", text: $profile.name)
            TextField("Command", text: Binding(get: { profile.command ?? "" }, set: { profile.command = $0 }))
            TextField("Arguments (space separated)", text: $args)
            TextField("Start directory", text: Binding(get: { profile.cwd ?? "" }, set: { profile.cwd = $0 }), prompt: Text("Inherit"))
            Toggle("Login shell", isOn: Binding(get: { profile.login ?? true }, set: { profile.login = $0 }))
            TextField("Environment (KEY=value, one per line)", text: $env, axis: .vertical).lineLimit(3...6)
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }
                Button("Save") {
                    profile.args = args.split(separator: " ").map(String.init)
                    var e: [String: String] = [:]
                    for line in env.split(separator: "\n") {
                        let kv = line.split(separator: "=", maxSplits: 1).map(String.init)
                        if kv.count == 2, !kv[0].isEmpty { e[kv[0].trimmingCharacters(in: .whitespaces)] = kv[1] }
                    }
                    profile.env = e
                    app.putProfile(profile)
                    dismiss()
                }
                .keyboardShortcut(.defaultAction)
                .disabled(profile.name.isEmpty || (profile.command ?? "").isEmpty)
            }
        }
        .formStyle(.grouped)
        .frame(width: 460)
        .onAppear {
            args = (profile.args ?? []).joined(separator: " ")
            env = (profile.env ?? [:]).sorted { $0.key < $1.key }.map { "\($0.key)=\($0.value)" }.joined(separator: "\n")
        }
    }
}

private struct ShortcutsSettings: View {
    private let rows: [(String, String)] = [
        ("New Tab", "⌘T"), ("New Window", "⌘N"), ("Close Tab", "⌘W"), ("Close Window", "⇧⌘W"),
        ("Next Tab", "⇧⌘]"), ("Previous Tab", "⇧⌘["), ("Select Tab 1–9", "⌘1 … ⌘9"),
        ("Split Right", "⌘D"), ("Split Down", "⇧⌘D"), ("Find", "⌘F"), ("Clear", "⌘K"),
        ("Bigger / Smaller / Reset Font", "⌘+ / ⌘− / ⌘0"), ("Take Control of Size", "⌥⌘F"),
        ("Remote Access", "⇧⌘R"), ("Show or Collapse Sidebar", "⌃⌘S"), ("Command Palette", "⇧⌘P"),
        ("Settings", "⌘,"), ("Show or Hide Assistant", "Set in Settings ▸ AI (⌘I)"),
    ]

    var body: some View {
        VStack(alignment: .leading) {
            Table(rows.map { ShortcutRow(action: $0.0, keys: $0.1) }) {
                TableColumn("Action", value: \.action)
                TableColumn("Shortcut", value: \.keys)
            }
            Text("Custom shortcuts are not yet configurable; macOS lets you override menu shortcuts in System Settings → Keyboard → Keyboard Shortcuts → App Shortcuts.")
                .font(.caption).foregroundStyle(.secondary).padding(10)
        }
    }

    struct ShortcutRow: Identifiable {
        var action: String
        var keys: String
        var id: String { action }
    }
}
