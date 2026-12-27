/// Which rows of a session show in a pane that is too short for them, because
/// another client (a phone) chose the size. The newest lines stay in view;
/// the user can move over the rows that do not fit.
public struct ViewerViewport: Equatable {
    /// First row of the session's screen that shows in the pane.
    public private(set) var top = 0
    /// The user moved away from the newest lines; output does not move the view.
    public private(set) var panned = false
    /// Where the view rests by itself.
    private var home = 0
    /// The lowest position that still shows something.
    private var end = 0
    private var rows = 0
    private var visible = 0

    public init() {}

    public var overflows: Bool { rows > visible }

    /// Sets the session's rows and how many fit. A new size drops the user's position.
    public mutating func resize(rows: Int, visible: Int) {
        guard rows != self.rows || visible != self.visible else { return }
        self.rows = rows
        self.visible = max(1, visible)
        panned = false
        end = min(end, max(0, rows - self.visible))
        home = min(home, end)
        top = min(top, end)
    }

    /// The screen changed. `lastRow` is the last row with text; `cursor` is
    /// nil while the program hides it. The last text shows, but never at the
    /// price of the cursor: an editor's cursor may be far above it.
    public mutating func follow(lastRow: Int, cursor: Int?) {
        let last = max(lastRow, cursor ?? 0)
        end = min(max(0, last + 1 - visible), max(0, rows - visible))
        home = min(end, cursor ?? end)
        top = panned ? min(top, end) : home
        panned = top != home
    }

    public func canPan(up: Bool) -> Bool { up ? top > 0 : top < end }

    /// Moves the view by `lines` (positive: towards older rows) and returns
    /// how many of them it moved.
    public mutating func pan(_ lines: Int) -> Int {
        let new = min(max(top - lines, 0), max(end, top))
        let moved = top - new
        top = new
        panned = top != home
        return moved
    }
}
