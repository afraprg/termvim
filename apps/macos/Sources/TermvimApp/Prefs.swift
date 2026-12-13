import AppKit
import SwiftTerm
import SwiftUI

/// UI preferences stored in UserDefaults. Shell and core settings (default
/// profile, default directory) live in the core's database instead.
enum Prefs {
    enum ClipboardWrite: String, CaseIterable, Identifiable {
        case ask, allow, deny
        var id: String { rawValue }
        var label: String {
            switch self {
            case .ask: return "Ask every time"
            case .allow: return "Always allow"
            case .deny: return "Never allow"
            }
        }
    }

    enum CloseTab: String, CaseIterable, Identifiable {
        /// Closing a tab ends unsaved (ephemeral) sessions and detaches saved ones.
        case endUnsaved
        /// Closing a tab only detaches; the session keeps running in the sidebar.
        case detach
        var id: String { rawValue }
        var label: String {
            switch self {
            case .endUnsaved: return "End unsaved sessions, keep saved ones running"
            case .detach: return "Keep every session running"
            }
        }
    }

    /// How the sessions sidebar is shown. Stored under `sidebarModeKey` and
    /// read with @AppStorage so every window follows a change at once.
    enum SidebarMode: String, CaseIterable, Identifiable {
        /// The full sidebar stays docked beside the terminal.
        case pinned
        /// A narrow rail; the full sidebar slides over the terminal on demand.
        case onDemand
        var id: String { rawValue }
        var label: String {
            switch self {
            case .pinned: return "Keep open"
            case .onDemand: return "Show when needed"
            }
        }
    }

    static let sidebarModeKey = "sidebarMode"
    static let sidebarWidthKey = "sidebarWidth"
    static let speakOutputKey = "speakOutput"
    static let aiShortcutKey = "aiShortcut"

    /// The shortcut that shows or hides the AI panel (Settings ▸ AI).
    enum AIShortcut: String, CaseIterable, Identifiable {
        case cmdI, cmdJ, cmdShiftA, cmdOptI, none
        var id: String { rawValue }
        var label: String {
            switch self {
            case .cmdI: return "⌘I"
            case .cmdJ: return "⌘J"
            case .cmdShiftA: return "⇧⌘A"
            case .cmdOptI: return "⌥⌘I"
            case .none: return "None"
            }
        }
        var shortcut: KeyboardShortcut? {
            switch self {
            case .cmdI: return KeyboardShortcut("i", modifiers: .command)
            case .cmdJ: return KeyboardShortcut("j", modifiers: .command)
            case .cmdShiftA: return KeyboardShortcut("a", modifiers: [.command, .shift])
            case .cmdOptI: return KeyboardShortcut("i", modifiers: [.command, .option])
            case .none: return nil
            }
        }
    }

    static let d = UserDefaults.standard

    static var sidebarMode: SidebarMode {
        get { SidebarMode(rawValue: d.string(forKey: sidebarModeKey) ?? "") ?? .onDemand }
        set { d.set(newValue.rawValue, forKey: sidebarModeKey) }
    }

    /// Speak new terminal output while VoiceOver is running.
    static var speakOutput: Bool {
        get { d.object(forKey: speakOutputKey) as? Bool ?? true }
        set { d.set(newValue, forKey: speakOutputKey) }
    }

    static var fontName: String {
        get { d.string(forKey: "fontName") ?? "SF Mono" }
        set { d.set(newValue, forKey: "fontName") }
    }

    static var fontSize: Double {
        get { let v = d.double(forKey: "fontSize"); return v > 0 ? v : 13 }
        set { d.set(min(max(newValue, 6), 48), forKey: "fontSize") }
    }

    static var themeID: String {
        get { d.string(forKey: "theme") ?? "termvim-dark" }
        set { d.set(newValue, forKey: "theme") }
    }

    static var clipboardWrite: ClipboardWrite {
        get { ClipboardWrite(rawValue: d.string(forKey: "clipboardWrite") ?? "") ?? .ask }
        set { d.set(newValue.rawValue, forKey: "clipboardWrite") }
    }

    static var closeTab: CloseTab {
        get { CloseTab(rawValue: d.string(forKey: "closeTab") ?? "") ?? .endUnsaved }
        set { d.set(newValue.rawValue, forKey: "closeTab") }
    }

    static var audibleBell: Bool {
        get { d.object(forKey: "audibleBell") as? Bool ?? true }
        set { d.set(newValue, forKey: "audibleBell") }
    }

    static var optionAsMeta: Bool {
        get { d.object(forKey: "optionAsMeta") as? Bool ?? true }
        set { d.set(newValue, forKey: "optionAsMeta") }
    }

    static var confirmQuit: Bool {
        get { d.object(forKey: "confirmQuit") as? Bool ?? true }
        set { d.set(newValue, forKey: "confirmQuit") }
    }

    /// Look for a new release once a day (see Updater).
    static let checkForUpdatesKey = "checkForUpdates"
    static var checkForUpdates: Bool {
        get { d.object(forKey: checkForUpdatesKey) as? Bool ?? true }
        set { d.set(newValue, forKey: checkForUpdatesKey) }
    }
    static var lastUpdateCheck: Date? {
        get { d.object(forKey: "lastUpdateCheck") as? Date }
        set { d.set(newValue, forKey: "lastUpdateCheck") }
    }
    /// A version the user chose to skip: not offered again automatically.
    static var skippedUpdate: String? {
        get { d.string(forKey: "skippedUpdate") }
        set { d.set(newValue, forKey: "skippedUpdate") }
    }
}

/// A terminal colour theme. Themes import and export as JSON.
struct Theme: Codable, Identifiable, Hashable {
    var id: String
    var name: String
    var foreground: String
    var background: String
    var cursor: String
    var selection: String
    /// 16 ANSI colours, normal then bright.
    var ansi: [String]

    static let builtIn: [Theme] = [
        Theme(id: "termvim-dark", name: "Termvim Dark", foreground: "#e6e6e8", background: "#16171b",
              cursor: "#e6e6e8", selection: "#3a4a6b",
              ansi: ["#1d1f24", "#ff6b6b", "#7ee2a8", "#f5d76e", "#6aa8ff", "#d38cff", "#5fd7e6", "#d8d8dc",
                     "#5c616c", "#ff8f8f", "#a2f0c4", "#ffe598", "#94c2ff", "#e3b1ff", "#8ee8f2", "#ffffff"]),
        Theme(id: "termvim-light", name: "Termvim Light", foreground: "#1f2328", background: "#fbfbfa",
              cursor: "#1f2328", selection: "#b6d3ff",
              ansi: ["#24292f", "#cf222e", "#1a7f37", "#9a6700", "#0969da", "#8250df", "#1b7c83", "#6e7781",
                     "#57606a", "#a40e26", "#2da44e", "#bf8700", "#218bff", "#a475f9", "#3192aa", "#8c959f"]),
        Theme(id: "solarized-dark", name: "Solarized Dark", foreground: "#839496", background: "#002b36",
              cursor: "#93a1a1", selection: "#073642",
              ansi: ["#073642", "#dc322f", "#859900", "#b58900", "#268bd2", "#d33682", "#2aa198", "#eee8d5",
                     "#002b36", "#cb4b16", "#586e75", "#657b83", "#839496", "#6c71c4", "#93a1a1", "#fdf6e3"]),
    ]

    static var custom: [Theme] {
        get {
            guard let d = Prefs.d.data(forKey: "customThemes") else { return [] }
            return (try? JSONDecoder().decode([Theme].self, from: d)) ?? []
        }
        set { Prefs.d.set(try? JSONEncoder().encode(newValue), forKey: "customThemes") }
    }

    static var all: [Theme] { builtIn + custom }

    static var current: Theme {
        all.first { $0.id == Prefs.themeID } ?? builtIn[0]
    }

    var isDark: Bool {
        let c = NSColor(hex: background) ?? .black
        let rgb = c.usingColorSpace(.sRGB) ?? c
        return (0.299 * rgb.redComponent + 0.587 * rgb.greenComponent + 0.114 * rgb.blueComponent) < 0.5
    }

    var backgroundColor: NSColor { NSColor(hex: background) ?? .black }

    func apply(to view: TerminalView) {
        view.nativeForegroundColor = NSColor(hex: foreground) ?? .white
        view.nativeBackgroundColor = backgroundColor
        view.caretColor = NSColor(hex: cursor) ?? .white
        view.selectedTextBackgroundColor = NSColor(hex: selection) ?? .selectedTextBackgroundColor
        let colors = ansi.compactMap { NSColor(hex: $0) }.map { c -> SwiftTerm.Color in
            let s = c.usingColorSpace(.sRGB) ?? c
            return SwiftTerm.Color(red: UInt16(s.redComponent * 65535), green: UInt16(s.greenComponent * 65535),
                                   blue: UInt16(s.blueComponent * 65535))
        }
        if colors.count == 16 { view.installColors(colors) }
    }

    /// Validates an imported theme.
    static func decode(_ data: Data) throws -> Theme {
        var t = try JSONDecoder().decode(Theme.self, from: data)
        guard t.ansi.count == 16,
              ([t.foreground, t.background, t.cursor, t.selection] + t.ansi).allSatisfy({ NSColor(hex: $0) != nil }) else {
            throw CocoaError(.fileReadCorruptFile)
        }
        if t.id.isEmpty || builtIn.contains(where: { $0.id == t.id }) { t.id = "custom-" + UUID().uuidString.prefix(8) }
        return t
    }
}

extension NSColor {
    convenience init?(hex: String) {
        var s = hex.trimmingCharacters(in: .whitespaces)
        if s.hasPrefix("#") { s.removeFirst() }
        guard s.count == 6, let v = UInt32(s, radix: 16) else { return nil }
        self.init(srgbRed: CGFloat((v >> 16) & 0xFF) / 255, green: CGFloat((v >> 8) & 0xFF) / 255,
                  blue: CGFloat(v & 0xFF) / 255, alpha: 1)
    }
}
