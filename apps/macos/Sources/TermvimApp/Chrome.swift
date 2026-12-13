import AppKit
import SwiftUI

/// Window chrome colours derived from the terminal theme, so the title bar,
/// tabs, rail and sidebar read as part of the terminal instead of a grey
/// frame around it.
struct Chrome: Equatable {
    var background: Color
    /// Title bar behind unselected tabs, and bars inside panes: a step away
    /// from the terminal background.
    var bar: Color
    /// The rail and the sidebar: almost the terminal's own background, so the
    /// navigator reads as part of the terminal and not as a frame beside it.
    var sidebar: Color
    /// The line between the sidebar and the terminal. Clear: the faint change
    /// of tone is the edge. A real line only with Increase Contrast.
    var sidebarEdge: Color
    var foreground: Color
    var secondary: Color
    /// Non-essential hints only (shortcut labels); still ≥ 4.5:1 on `bar`.
    var tertiary: Color
    var separator: Color
    var hover: Color
    var selection: Color
    var isDark: Bool

    static func from(_ theme: Theme, highContrast: Bool) -> Chrome {
        let bg = theme.backgroundColor.usingColorSpace(.sRGB) ?? theme.backgroundColor
        let fg = (NSColor(hex: theme.foreground) ?? (theme.isDark ? .white : .black)).usingColorSpace(.sRGB) ?? .white
        let dark = theme.isDark
        let bar = bg.blended(withFraction: dark ? 0.22 : 0.05, of: .black) ?? bg
        let sidebar = bg.blended(withFraction: dark ? 0.07 : 0.02, of: .black) ?? bg
        func mix(_ f: CGFloat) -> Color { Color(nsColor: bg.blended(withFraction: f, of: fg) ?? bg) }
        return Chrome(
            background: Color(nsColor: bg),
            bar: Color(nsColor: bar),
            sidebar: Color(nsColor: sidebar),
            sidebarEdge: highContrast ? Color(nsColor: fg.withAlphaComponent(0.45)) : .clear,
            foreground: Color(nsColor: fg),
            secondary: Color(nsColor: fg.withAlphaComponent(highContrast ? 0.9 : 0.74)),
            tertiary: Color(nsColor: fg.withAlphaComponent(highContrast ? 0.8 : 0.58)),
            separator: Color(nsColor: fg.withAlphaComponent(highContrast ? 0.45 : 0.14)),
            hover: mix(highContrast ? 0.16 : 0.08),
            selection: mix(highContrast ? 0.26 : 0.15),
            isDark: dark
        )
    }
}

private struct ChromeKey: EnvironmentKey {
    static let defaultValue = Chrome.from(Theme.builtIn[0], highContrast: false)
}

extension EnvironmentValues {
    var chrome: Chrome {
        get { self[ChromeKey.self] }
        set { self[ChromeKey.self] = newValue }
    }
}

/// What the window's title bar looks like, read from the NSWindow.
struct TitlebarMetrics: Equatable {
    /// Height of the title bar strip (traffic lights are centred in it).
    var height: CGFloat = 28
    /// Space the traffic lights take at the leading edge; 0 in full screen.
    var lightsWidth: CGFloat = 78
    /// Width of the sidebar rail: the traffic lights with the same margin on
    /// both sides, so the rail sits exactly under them.
    var railWidth: CGFloat = 70
}

/// Gives SwiftUI access to its NSWindow: matches the window to the theme and
/// reports title bar metrics.
struct WindowConfigurator: NSViewRepresentable {
    var isDark: Bool
    var background: NSColor
    @Binding var metrics: TitlebarMetrics
    /// Called with the window once the view is in it.
    var onWindow: (NSWindow) -> Void = { _ in }

    func makeNSView(context: Context) -> ProbeView {
        let v = ProbeView()
        v.onWindow = { [weak v] in v.map { apply($0) } }
        return v
    }

    func updateNSView(_ v: ProbeView, context: Context) {
        v.onWindow = { [weak v] in v.map { apply($0) } }
        apply(v)
    }

    private func apply(_ v: ProbeView) {
        guard let w = v.window else { return }
        onWindow(w)
        let appearance = NSAppearance(named: isDark ? .darkAqua : .aqua)
        if w.appearance?.name != appearance?.name { w.appearance = appearance }
        if w.backgroundColor != background { w.backgroundColor = background }
        w.titlebarAppearsTransparent = true
        let m = measure(w)
        if m != metrics { DispatchQueue.main.async { metrics = m } }
    }

    private func measure(_ w: NSWindow) -> TitlebarMetrics {
        // The buttons' positions do not change in full screen, where they are
        // hidden; the rail keeps the width it had so nothing jumps.
        if w.styleMask.contains(.fullScreen) {
            return TitlebarMetrics(height: 30, lightsWidth: 0, railWidth: Self.lastRailWidth)
        }
        let h = max(28, w.frame.height - w.contentLayoutRect.height)
        var lights: CGFloat = 78
        var rail = Self.lastRailWidth
        if let zoom = w.standardWindowButton(.zoomButton), !zoom.isHidden {
            lights = zoom.frame.maxX + 14
            if let close = w.standardWindowButton(.closeButton), !close.isHidden, close.frame.minX > 0 {
                rail = (zoom.frame.maxX + close.frame.minX).rounded()
                Self.lastRailWidth = rail
            }
        }
        return TitlebarMetrics(height: h.rounded(), lightsWidth: lights, railWidth: rail)
    }

    @MainActor private static var lastRailWidth: CGFloat = 70

    final class ProbeView: NSView {
        var onWindow: (() -> Void)?
        private var observers: [NSObjectProtocol] = []

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            observers.forEach(NotificationCenter.default.removeObserver)
            observers = []
            guard let w = window else { return }
            for n in [NSWindow.didEnterFullScreenNotification, NSWindow.didExitFullScreenNotification,
                      NSWindow.didResizeNotification] {
                observers.append(NotificationCenter.default.addObserver(forName: n, object: w, queue: .main) { [weak self] _ in
                    self?.onWindow?()
                })
            }
            onWindow?()
        }

        deinit { observers.forEach(NotificationCenter.default.removeObserver) }
    }
}

/// Empty title bar space: drags the window, and a double click zooms or
/// minimises it as set in System Settings.
struct WindowDragArea: NSViewRepresentable {
    func makeNSView(context: Context) -> NSView { DragView() }
    func updateNSView(_ nsView: NSView, context: Context) {}

    final class DragView: NSView {
        override var mouseDownCanMoveWindow: Bool { true }

        override func mouseDown(with event: NSEvent) {
            guard let w = window else { return }
            if event.clickCount == 2 {
                switch UserDefaults.standard.string(forKey: "AppleActionOnDoubleClick") {
                case "Minimize": w.performMiniaturize(nil)
                case "None": break
                default: w.performZoom(nil)
                }
            } else {
                w.performDrag(with: event)
            }
        }
    }
}

/// A square icon button with a hover highlight, tooltip and VoiceOver label.
struct IconButton: View {
    var symbol: String
    var label: String
    var help: String?
    var size: CGFloat = 28
    var tint: Color?
    var action: () -> Void
    @Environment(\.chrome) private var chrome
    @State private var hover = false

    var body: some View {
        Button(action: action) {
            Image(systemName: symbol)
                .font(.system(size: size * 0.5, weight: .regular))
                .foregroundStyle(tint ?? chrome.secondary)
                .frame(width: size, height: size)
                .background(hover ? chrome.hover : .clear, in: RoundedRectangle(cornerRadius: 6))
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hover = $0 }
        .help(help ?? label)
        .accessibilityLabel(label)
    }
}

/// Posts a VoiceOver announcement.
@MainActor
func announce(_ text: String, priority: NSAccessibilityPriorityLevel = .medium) {
    guard !text.isEmpty else { return }
    NSAccessibility.post(element: NSApp.mainWindow ?? NSApp as Any, notification: .announcementRequested,
                         userInfo: [.announcement: text, .priority: priority.rawValue])
}
