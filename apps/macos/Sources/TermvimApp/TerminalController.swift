import AppKit
import SwiftTerm
import SwiftUI
import TermvimKit

/// SwiftTerm view that drops terminal-generated replies (DA, DSR/CPR, OSC
/// colour queries…) unless this client controls the session. The program
/// gets exactly one answer: from the controlling client, or from the core's
/// emulator when no client controls the session.
final class TermView: TerminalView {
    private let flag = NSLock()
    private var _answersQueries = false

    var answersQueries: Bool {
        get { flag.lock(); defer { flag.unlock() }; return _answersQueries }
        set { flag.lock(); _answersQueries = newValue; flag.unlock() }
    }

    // SwiftTerm does not say whether the cursor is hidden, only when it changes.
    private nonisolated(unsafe) var _cursorHidden = false // under `flag`
    private var cursorHidden: Bool { flag.lock(); defer { flag.unlock() }; return _cursorHidden }

    nonisolated override func showCursor(source: Terminal) {
        flag.lock(); _cursorHidden = false; flag.unlock()
        super.showCursor(source: source)
    }

    nonisolated override func hideCursor(source: Terminal) {
        flag.lock(); _cursorHidden = true; flag.unlock()
        super.hideCursor(source: source)
    }

    // MARK: - VoiceOver
    //
    // SwiftTerm exposes nothing to accessibility on macOS. The visible screen
    // is offered as a read-only text area, one line per row, with the
    // insertion point at the cursor, so VoiceOver can read and review it.

    /// VoiceOver name, set by the pane ("Terminal, <session>").
    var axName = "Terminal"

    /// SwiftTerm 1.99.6 keeps its screen model in an internal `terminal`
    /// property with no public accessor on macOS; reflection reads it
    /// without patching the package (pinned exactly in Package.swift).
    private lazy var screen: Terminal? = {
        var m: Mirror? = Mirror(reflecting: self)
        while let cur = m {
            if let t = cur.children.first(where: { $0.label == "terminal" })?.value as? Terminal { return t }
            m = cur.superclassMirror
        }
        return nil
    }()

    /// True while a full-screen program (vim, less, top) uses the alternate screen.
    var isAlternateScreen: Bool { screen?.isCurrentBufferAlternate ?? false }

    /// The wheel goes to the program, not to the scrollback.
    var programUsesWheel: Bool { isAlternateScreen || (screen?.mouseMode ?? .off) != .off }

    /// Showing the live screen, not the scrollback.
    var isAtBottom: Bool { !canScroll || scrollPosition >= 1 }
    var isAtTop: Bool { !canScroll || scrollPosition <= 0 }

    /// The last row with text, and the cursor's row unless it is hidden.
    var lastRows: (text: Int, cursor: Int?) {
        guard let t = screen else { return (0, nil) }
        var row = t.rows - 1
        while row > 0, t.getLine(row: row)?.translateToString(trimRight: true).allSatisfy(\.isWhitespace) ?? true { row -= 1 }
        return (row, cursorHidden ? nil : cursorRow)
    }

    private func axScreen() -> (text: NSString, starts: [Int]) {
        guard let t = screen else { return ("", [0]) }
        var starts: [Int] = []
        var parts: [String] = []
        var pos = 0
        for row in 0..<t.rows {
            let line = t.getLine(row: row)?.translateToString(trimRight: true) ?? ""
            starts.append(pos)
            parts.append(line)
            pos += (line as NSString).length + 1
        }
        return (parts.joined(separator: "\n") as NSString, starts)
    }

    private func clamp(_ r: NSRange, _ length: Int) -> NSRange {
        let loc = min(max(0, r.location), length)
        return NSRange(location: loc, length: min(max(0, r.length), length - loc))
    }

    override func isAccessibilityElement() -> Bool { true }
    override func accessibilityRole() -> NSAccessibility.Role? { .textArea }
    override func accessibilityRoleDescription() -> String? { "terminal" }
    override func accessibilityLabel() -> String? { axName }
    override func accessibilityValue() -> Any? { axScreen().text as String }
    override func accessibilityNumberOfCharacters() -> Int { axScreen().text.length }
    override func accessibilityVisibleCharacterRange() -> NSRange { NSRange(location: 0, length: axScreen().text.length) }
    override func accessibilitySelectedText() -> String? { "" }

    override func accessibilityString(for range: NSRange) -> String? {
        let s = axScreen().text
        return s.substring(with: clamp(range, s.length))
    }

    override func accessibilityLine(for index: Int) -> Int {
        let starts = axScreen().starts
        return max(0, (starts.lastIndex { $0 <= index }) ?? 0)
    }

    override func accessibilityRange(forLine line: Int) -> NSRange {
        let (text, starts) = axScreen()
        guard starts.indices.contains(line) else { return NSRange(location: NSNotFound, length: 0) }
        let end = line + 1 < starts.count ? starts[line + 1] : text.length
        return NSRange(location: starts[line], length: end - starts[line])
    }

    private var cursorRow: Int {
        guard let t = screen else { return 0 }
        return min(max(0, t.getCursorLocation().y), max(0, t.rows - 1))
    }

    override func accessibilityInsertionPointLineNumber() -> Int { cursorRow }

    override func accessibilitySelectedTextRange() -> NSRange {
        let (text, starts) = axScreen()
        guard let t = screen else { return NSRange(location: 0, length: 0) }
        let row = cursorRow
        guard starts.indices.contains(row) else { return NSRange(location: 0, length: 0) }
        let lineEnd = row + 1 < starts.count ? starts[row + 1] - 1 : text.length
        return NSRange(location: min(starts[row] + t.getCursorLocation().x, lineEnd), length: 0)
    }

    override func accessibilityFrame(for range: NSRange) -> NSRect {
        guard let t = screen else { return .zero }
        let first = accessibilityLine(for: range.location)
        let last = accessibilityLine(for: max(range.location, range.location + range.length - 1))
        let rowHeight = bounds.height / CGFloat(max(t.rows, 1))
        // TerminalView is not flipped: row 0 is at the top.
        let local = NSRect(x: 0, y: bounds.height - CGFloat(last + 1) * rowHeight,
                           width: bounds.width, height: CGFloat(last - first + 1) * rowHeight)
        guard let w = window else { return .zero }
        return w.convertToScreen(convert(local, to: nil))
    }

    /// With Metal on, SwiftTerm draws in a subview that covers the terminal.
    /// A click lands on that view, which cannot take keys, so AppKit left the
    /// keys where they were and clicking another pane did not focus it. Clicks
    /// on such views go to the terminal itself (controls such as the scroller
    /// keep theirs).
    override func hitTest(_ point: NSPoint) -> NSView? {
        guard let v = super.hitTest(point) else { return nil }
        return v === self || v is NSControl || v.acceptsFirstResponder ? v : self
    }

    // MARK: - Cursor
    //
    // The cursor never blinks. With Metal on, every blink is a frame, and
    // in a full-screen window those idle frames hold all of the layer's
    // drawables. Each key then waited up to ~0.5 s: SwiftTerm resets the
    // blink on key down under the lock its render thread holds while it
    // waits for a drawable. A blinking style a program asks for (DECSCUSR,
    // e.g. vim or a shell's vi mode) is stored as its steady form: the
    // Metal renderer reads the style from the terminal, not from the view.

    nonisolated static func steady(_ style: CursorStyle) -> CursorStyle {
        switch style {
        case .blinkBlock: return .steadyBlock
        case .blinkUnderline: return .steadyUnderline
        case .blinkBar: return .steadyBar
        default: return style
        }
    }

    /// Called by the terminal, under its lock, after it stored `newStyle`.
    nonisolated override func cursorStyleChanged(source: Terminal, newStyle: CursorStyle) {
        let steady = Self.steady(newStyle)
        if steady != newStyle {
            source.setCursorStyle(steady) // stores it and calls back with the steady style
            return
        }
        super.cursorStyleChanged(source: source, newStyle: newStyle)
    }

    override func send(source: Terminal, data: ArraySlice<UInt8>) {
        guard answersQueries else { return }
        super.send(source: source, data: data)
    }
}

/// Hosts the terminal view. The controlling client's terminal fills the pane;
/// a viewer renders at the PTY size chosen by the controller.
final class TerminalHostView: NSView {
    weak var controller: TerminalController?

    override var isFlipped: Bool { true }

    override init(frame: NSRect) {
        super.init(frame: frame)
        wantsLayer = true
        // The terminal is larger than its pane while another client sets
        // the size. Since macOS 14 views do not clip by default, and AppKit
        // owns the layer's masksToBounds, so ask through the view.
        clipsToBounds = true
    }

    required init?(coder: NSCoder) { fatalError() }

    override func layout() {
        super.layout()
        controller?.layoutTerminal()
    }

    /// SwiftTerm's scrollWheel cannot be overridden from outside the package.
    /// While the session has more rows than the pane, wheel events come here
    /// first, to move over the rows that do not fit.
    override func hitTest(_ point: NSPoint) -> NSView? {
        let v = super.hitTest(point)
        if v != nil, NSApp.currentEvent?.type == .scrollWheel, controller?.viewport.overflows == true { return self }
        return v
    }

    override func scrollWheel(with event: NSEvent) {
        guard let c = controller else { return super.scrollWheel(with: event) }
        if !c.panViewer(with: event) { c.term.scrollWheel(with: event) }
    }

    /// Watches which view has the keys, so a click (or VoiceOver) into this
    /// terminal makes it the focused pane. SwiftTerm's becomeFirstResponder
    /// cannot be overridden from outside the package.
    private var responderObservation: NSKeyValueObservation?

    /// `TERMVIM_METAL=0` turns GPU drawing off, to compare or work around a driver problem.
    private static let useMetal = ProcessInfo.processInfo.environment["TERMVIM_METAL"] != "0"

    override func viewDidMoveToWindow() {
        super.viewDidMoveToWindow()
        responderObservation = window?.observe(\.firstResponder, options: [.new]) { [weak self] w, _ in
            DispatchQueue.main.async {
                guard let self, let c = self.controller, w.firstResponder === c.term else { return }
                c.onFocused?()
            }
        }
        if window != nil, controller?.wantsFocus == true { controller?.focus() }
        // Draw with the GPU. CoreText drawing on the main thread can't keep up
        // with full-screen programs and makes typing lag. SwiftTerm needs the
        // view in a window first; CoreText stays as the fallback.
        if window != nil, Self.useMetal, let t = controller?.term, !t.isUsingMetalRenderer {
            do { try t.setUseMetal(true) } catch { NSLog("termvim: Metal unavailable, drawing with CoreText") }
        }
    }
}

struct AttachState: Equatable {
    var attached = false
    var controller = false
    var interactive = false
    var ptyCols = 0
    var ptyRows = 0
    var error: String?
}

/// Thread-safe frame queue filled by the IPC reader thread.
private final class FrameInbox: @unchecked Sendable {
    private let lock = NSLock()
    private var frames: [Frame] = []
    private var scheduled = false

    /// Returns true when the caller must schedule a drain.
    func push(_ f: Frame) -> Bool {
        lock.lock(); defer { lock.unlock() }
        frames.append(f)
        if scheduled { return false }
        scheduled = true
        return true
    }

    func take() -> [Frame] {
        lock.lock(); defer { lock.unlock() }
        scheduled = false
        let out = frames
        frames = []
        return out
    }
}

/// Binds one terminal pane to one core session. The core is authoritative
/// for the PTY size; this pane only resizes the PTY while it holds control.
@MainActor
final class TerminalController: NSObject, ObservableObject, TerminalViewDelegate {
    let paneID: UUID
    @Published private(set) var sessionID: String
    @Published private(set) var state = AttachState()

    let host: TerminalHostView
    let term: TermView
    private let app: AppModel
    private var ch: UInt32?
    private var offset: UInt64?
    private var wantAttached = false
    private var attaching = false
    private var localCols = 80
    private var localRows = 24
    private var resizeTask: Task<Void, Never>?
    private let inbox = FrameInbox()
    private var clipboardAlertOpen = false
    // Spoken output (VoiceOver).
    private var outputLines = OutputLines()
    private var speakQueue: [String] = []
    private var speakTask: Task<Void, Never>?
    private var skipEchoUntil: Date?
    private var axChangePending = false
    /// The rows in view while another client's size does not fit the pane.
    private(set) var viewport = ViewerViewport()
    private var followTask: Task<Void, Never>?
    private var wheelRest: CGFloat = 0
    private var wheelPans = false
    /// True for the pane that should hold keyboard focus; set by the window.
    var wantsFocus = true
    /// The SwiftUI wrapper allowed to hold `host` (see TerminalRepresentable).
    weak var hostOwner: NSView?
    /// Called when the user (or VoiceOver) moves focus into this terminal.
    var onFocused: (() -> Void)?

    init(paneID: UUID, sessionID: String, app: AppModel) {
        self.paneID = paneID
        self.sessionID = sessionID
        self.app = app
        LaunchClock.mark("terminal view: create")
        host = TerminalHostView(frame: NSRect(x: 0, y: 0, width: 800, height: 500))
        term = TermView(frame: NSRect(x: 0, y: 0, width: 800, height: 500))
        super.init()
        host.controller = self
        host.addSubview(term)
        term.terminalDelegate = self
        term.optionAsMetaKey = Prefs.optionAsMeta
        term.allowMouseReporting = true
        term.setCursorStyle(.steadyBlock) // see TermView.cursorStyleChanged
        applyAppearance()
        term.resize(cols: 80, rows: 24) // establishes localCols/localRows for cell metrics
        LaunchClock.mark("terminal view: ready")
    }

    func applyAppearance() {
        let size = CGFloat(Prefs.fontSize)
        term.font = NSFont(name: Prefs.fontName, size: size) ?? NSFont.monospacedSystemFont(ofSize: size, weight: .regular)
        Theme.current.apply(to: term)
        host.layer?.backgroundColor = Theme.current.backgroundColor.cgColor
        host.needsLayout = true
    }

    func focus() {
        guard let w = host.window else { return }
        w.makeFirstResponder(term)
    }

    // MARK: - attach / detach

    func attach() {
        wantAttached = true
        guard !attaching, ch == nil, let conn = app.conn else { return }
        attaching = true
        // takeControl only applies when nobody controls the session, so the
        // desktop never steals the size from a device that is using it.
        var body: [String: Any] = ["session": sessionID, "mode": "interactive", "takeControl": true,
                                   "cols": localCols, "rows": localRows]
        if let offset { body["resume"] = offset }
        LaunchClock.mark("attach sent")
        let router = app.router
        conn.send("attach", body, as: AttachResult.self) { result in
            // Still on the reader thread: the first frame is right behind the
            // response, so the channel must be registered before returning.
            if case let .success(r) = result { router.register(r.ch, self) }
            DispatchQueue.main.async { MainActor.assumeIsolated { self.attachFinished(result) } }
        }
    }

    private func attachFinished(_ result: Result<AttachResult, Error>) {
        switch result {
        case let .success(r):
            LaunchClock.mark("attached")
            ch = r.ch
            term.answersQueries = r.controller
            state = AttachState(attached: true, controller: r.controller, interactive: r.interactive,
                                ptyCols: r.session.cols ?? localCols, ptyRows: r.session.rows ?? localRows)
            // Now, not at the next layout pass: the waiting snapshot must be
            // parsed at the session's size, or its top rows scroll away.
            if wantAttached { layoutTerminal() }
        case let .failure(error):
            state.error = error.localizedDescription
        }
        attaching = false
        drain()
        if !wantAttached { detach() }
    }

    func detach() {
        wantAttached = false
        guard let ch else { return }
        self.ch = nil
        app.router.unregister(ch)
        term.answersQueries = false
        state.attached = false
        state.controller = false
        app.perform("Detach") { try await self.app.call("detach", ["ch": ch]) }
    }

    /// Re-attaches after the session restarted or the core detached us.
    func reattach() {
        offset = nil
        if ch != nil { detach() }
        attach()
    }

    func takeControl() {
        guard let ch else { return }
        app.perform("Take control") {
            try await self.app.call("control.take", ["ch": ch, "cols": self.localColsForFill().cols, "rows": self.localColsForFill().rows])
        }
    }

    /// ⌘K, as in iTerm and Ghostty: the core erases the scrollback and the
    /// screen for every client and has the shell redraw its prompt (`clear`
    /// in docs/protocol.md).
    func clearScreen() {
        guard let ch else { return }
        app.perform("Clear") { try await self.app.call("clear", ["ch": ch]) }
    }

    func controlChanged(_ controller: Bool) {
        term.answersQueries = controller
        state.controller = controller
        host.needsLayout = true
    }

    func detachedByCore() {
        ch = nil
        term.answersQueries = false
        state.attached = false
        state.controller = false
    }

    func restartSession() {
        app.perform("Restart") {
            let fill = self.localColsForFill()
            _ = try await self.app.call("session.start", ["id": self.sessionID, "cols": fill.cols, "rows": fill.rows])
            self.reattach()
        }
    }

    // MARK: - frames

    nonisolated func receive(_ f: Frame) {
        if inbox.push(f) {
            DispatchQueue.main.async { MainActor.assumeIsolated { self.drain() } }
        }
    }

    private func drain() {
        // Frames that beat the attach response to the main thread wait for it;
        // attachFinished drains them.
        guard !attaching else { return }
        var out: [UInt8] = []
        func flush() {
            if !out.isEmpty {
                term.feed(byteArray: out[...])
                out.removeAll(keepingCapacity: true)
            }
        }
        for f in inbox.take() {
            switch f {
            case let .output(_, off, data):
                out += data
                offset = off + UInt64(data.count)
                if voiceOverActive { queueSpeech(outputLines.feed(data)) }
            case let .snapshot(_, off, cols, rows, data):
                flush()
                outputLines.reset()
                setPtySize(cols, rows)
                term.feed(text: "\u{1b}c") // RIS: start from a clean terminal
                term.feed(byteArray: data[...])
                offset = off
                LaunchClock.reportFirstFrame()
            case let .resize(_, cols, rows):
                flush()
                setPtySize(cols, rows)
            }
        }
        flush()
        if viewport.overflows { followOutput() }
        if voiceOverActive { noteScreenChanged() }
    }

    // MARK: - VoiceOver output

    private var voiceOverActive: Bool { NSWorkspace.shared.isVoiceOverEnabled }

    /// Tells VoiceOver the screen text changed, at most every 250 ms.
    private func noteScreenChanged() {
        guard !axChangePending else { return }
        axChangePending = true
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.25) { [weak self] in
            guard let self else { return }
            self.axChangePending = false
            NSAccessibility.post(element: self.term, notification: .valueChanged)
        }
    }

    /// Speaks completed output lines while this terminal has keyboard focus.
    /// The echo of a command just typed is skipped (VoiceOver already spoke
    /// the keys), and full-screen programs are left to screen review.
    private func queueSpeech(_ lines: [String]) {
        guard !lines.isEmpty, Prefs.speakOutput else { return }
        var lines = lines
        if let until = skipEchoUntil {
            skipEchoUntil = nil
            if Date() < until { lines.removeFirst() }
        }
        guard !lines.isEmpty,
              let w = host.window, w.isKeyWindow, w.firstResponder === term,
              !term.isAlternateScreen else { return }
        speakQueue += lines
        speakTask?.cancel()
        speakTask = Task { [weak self] in
            try? await Task.sleep(nanoseconds: 150_000_000)
            guard let self, !Task.isCancelled else { return }
            let all = self.speakQueue
            self.speakQueue = []
            let maxLines = 12
            var text = all.suffix(maxLines).joined(separator: "\n")
            if all.count > maxLines { text = "\(all.count - maxLines) more lines. " + text }
            NSAccessibility.post(element: self.term, notification: .announcementRequested,
                                 userInfo: [.announcement: text, .priority: NSAccessibilityPriorityLevel.medium.rawValue])
        }
    }

    private func setPtySize(_ cols: Int, _ rows: Int) {
        guard cols != state.ptyCols || rows != state.ptyRows else { return }
        state.ptyCols = cols
        state.ptyRows = rows
        layoutTerminal() // synchronous so the next bytes parse at the new size
    }

    // MARK: - layout

    private var cellSize: CGSize {
        let f = term.getOptimalFrameSize()
        return CGSize(width: f.width / CGFloat(max(localCols, 1)), height: f.height / CGFloat(max(localRows, 1)))
    }

    private var fillRect: NSRect {
        host.bounds.insetBy(dx: 6, dy: 4)
    }

    /// The size this pane would give the PTY if it held control.
    func localColsForFill() -> (cols: Int, rows: Int) {
        let c = cellSize, r = fillRect
        guard c.width > 0, c.height > 0, r.width > 0 else { return (localCols, localRows) }
        return (max(2, Int(r.width / c.width)), max(1, Int(r.height / c.height)))
    }

    func layoutTerminal() {
        let r = fillRect
        guard r.width > 10, r.height > 10 else { return }
        if !state.attached || state.controller || state.ptyCols == 0 {
            viewport = ViewerViewport()
            if term.frame != r { term.frame = r }
            if state.controller && state.attached && (localCols != state.ptyCols || localRows != state.ptyRows) {
                scheduleResize()
            }
        } else {
            let c = cellSize
            let size = NSSize(width: (CGFloat(state.ptyCols) * c.width).rounded(.up) + 0.5,
                              height: (CGFloat(state.ptyRows) * c.height).rounded(.up) + 0.5)
            if term.frame.size != size { term.setFrameSize(size) } // before reading its rows
            viewport.resize(rows: state.ptyRows, visible: Int(r.height / c.height))
            if viewport.overflows { followNow() } else { placeViewer() }
        }
    }

    // MARK: - a session taller than the pane

    /// Moves the terminal so that `viewport.top` is the first row in the pane.
    private func placeViewer() {
        let r = fillRect
        // Without the padding once rows are hidden, or a slice of one would show in it.
        let y = viewport.top == 0 ? r.minY : -(CGFloat(viewport.top) * cellSize.height).rounded()
        let origin = NSPoint(x: r.minX, y: y)
        if term.frame.origin != origin { term.setFrameOrigin(origin) }
    }

    private func followNow() {
        followTask?.cancel()
        followTask = nil
        // In the scrollback the wheel decides what shows.
        if term.isAtBottom {
            let last = term.lastRows
            viewport.follow(lastRow: last.text, cursor: last.cursor)
        }
        placeViewer()
    }

    /// Keeps the newest lines in view after output. Down at once; up only
    /// when it lasts, as programs move the cursor up while they redraw.
    private func followOutput() {
        guard term.isAtBottom else { return }
        var next = viewport
        let last = term.lastRows
        next.follow(lastRow: last.text, cursor: last.cursor)
        if next.top >= viewport.top {
            viewport = next
            placeViewer()
            followTask?.cancel()
            followTask = nil
            return
        }
        guard followTask == nil else { return } // steady output must not put it off
        followTask = Task { [weak self] in
            try? await Task.sleep(nanoseconds: 80_000_000)
            guard !Task.isCancelled, let self, self.viewport.overflows else { return }
            self.followNow()
        }
    }

    /// Moves over the hidden rows. False when the terminal should scroll
    /// instead: rows above the screen are in its scrollback.
    func panViewer(with event: NSEvent) -> Bool {
        guard viewport.overflows, event.scrollingDeltaY != 0 else { return false }
        if event.phase == .began || (event.phase == [] && event.momentumPhase == []) {
            wheelRest = 0
            wheelPans = false
        }
        let up = event.scrollingDeltaY > 0
        guard term.programUsesWheel || (up ? term.isAtTop : term.isAtBottom || viewport.panned) else { return false }
        guard viewport.canPan(up: up) else {
            // The rest of a swipe that moved the view must not reach the program:
            // that counts as typing and would take the size from the phone.
            return wheelPans && term.programUsesWheel
        }
        var lines = event.scrollingDeltaY
        if event.hasPreciseScrollingDeltas {
            wheelRest += lines
            lines = (wheelRest / cellSize.height).rounded(.towardZero)
            wheelRest -= lines * cellSize.height
        } else {
            lines = lines.rounded(up ? .up : .down)
        }
        _ = viewport.pan(Int(lines))
        wheelPans = true
        placeViewer()
        return true
    }

    private func scheduleResize() {
        resizeTask?.cancel()
        resizeTask = Task {
            try? await Task.sleep(nanoseconds: 40_000_000)
            guard !Task.isCancelled, let ch, state.controller else { return }
            let cols = localCols, rows = localRows
            guard cols != state.ptyCols || rows != state.ptyRows else { return }
            _ = try? await app.call("resize", ["ch": ch, "cols": cols, "rows": rows])
        }
    }

    // MARK: - TerminalViewDelegate

    func sizeChanged(source: TerminalView, newCols: Int, newRows: Int) {
        localCols = newCols
        localRows = newRows
        if state.controller && state.attached && (newCols != state.ptyCols || newRows != state.ptyRows) {
            scheduleResize()
        }
    }

    func setTerminalTitle(source: TerminalView, title: String) {}

    func hostCurrentDirectoryUpdate(source: TerminalView, directory: String?) {}

    func send(source: TerminalView, data: ArraySlice<UInt8>) {
        guard state.interactive, let ch, let conn = app.conn else { return }
        if data.contains(0x0D) {
            skipEchoUntil = Date().addingTimeInterval(2)
            speakQueue = []
        }
        conn.sendInput(ch: ch, bytes: data)
    }

    func scrolled(source: TerminalView, position: Double) {
        if viewport.overflows, !viewport.panned { followNow() }
    }

    func rangeChanged(source: TerminalView, startY: Int, endY: Int) {}

    func bell(source: TerminalView) {
        if Prefs.audibleBell { NSSound.beep() }
        if !NSApp.isActive { NSApp.requestUserAttention(.informationalRequest) }
    }

    /// OSC 52: a program asks to write the clipboard. Never silent unless the
    /// user chose to allow it in Settings.
    func clipboardCopy(source: TerminalView, content: Data) {
        switch Prefs.clipboardWrite {
        case .allow:
            writeClipboard(content)
        case .deny:
            break
        case .ask:
            guard !clipboardAlertOpen, let window = host.window else { return }
            clipboardAlertOpen = true
            let text = String(decoding: content, as: UTF8.self)
            let name = app.sessions[sessionID]?.displayTitle ?? "A session"
            let alert = NSAlert()
            alert.messageText = "Allow “\(name)” to copy to the clipboard?"
            let preview = text.count > 200 ? String(text.prefix(200)) + "…" : text
            alert.informativeText = "A program in this terminal wants to replace your clipboard with \(text.count) characters:\n\n\(preview)"
            alert.addButton(withTitle: "Allow")
            alert.addButton(withTitle: "Deny")
            alert.beginSheetModal(for: window) { [weak self] resp in
                self?.clipboardAlertOpen = false
                if resp == .alertFirstButtonReturn { self?.writeClipboard(content) }
            }
        }
    }

    private func writeClipboard(_ content: Data) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(String(decoding: content, as: UTF8.self), forType: .string)
    }

    /// Programs may not read the clipboard (OSC 52 query).
    func clipboardRead(source: TerminalView) -> Data? { nil }
    // Links: SwiftTerm's default policy applies (custom URL schemes need
    // confirmation, unsafe local files are blocked); we don't override it.
}
