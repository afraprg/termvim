import CoreGraphics
import Foundation

/// One terminal in a tab, showing one session.
public struct Pane: Codable, Hashable, Identifiable, Sendable {
    public var id: UUID
    public var sessionID: String

    public init(id: UUID = UUID(), sessionID: String) {
        self.id = id
        self.sessionID = sessionID
    }
}

public enum PaneDirection: Sendable, CaseIterable {
    case left, right, up, down
}

/// The panes of a tab, split any number of times, as in iTerm and Ghostty:
/// every split divides its space between two children, side by side or
/// stacked.
public indirect enum SplitNode: Codable, Hashable, Sendable {
    case pane(Pane)
    /// `vertical` stacks the children (top, bottom); otherwise they sit side
    /// by side (left, right). `ratio` is the share of the first child.
    case split(id: UUID, vertical: Bool, ratio: Double, first: SplitNode, second: SplitNode)

    /// Smallest share a child keeps when a divider is dragged.
    public static let minRatio = 0.1

    /// Panes in reading order: left to right, top to bottom.
    public var panes: [Pane] {
        switch self {
        case let .pane(p): return [p]
        case let .split(_, _, _, a, b): return a.panes + b.panes
        }
    }

    public var isSplit: Bool {
        if case .split = self { return true }
        return false
    }

    public func contains(_ paneID: UUID) -> Bool {
        panes.contains { $0.id == paneID }
    }

    /// Splits a pane in half; the new pane goes right of it or below it.
    public func splitting(_ paneID: UUID, with new: Pane, vertical: Bool) -> SplitNode {
        switch self {
        case let .pane(p):
            guard p.id == paneID else { return self }
            return .split(id: UUID(), vertical: vertical, ratio: 0.5, first: self, second: .pane(new))
        case let .split(id, v, r, a, b):
            return .split(id: id, vertical: v, ratio: r,
                          first: a.splitting(paneID, with: new, vertical: vertical),
                          second: b.splitting(paneID, with: new, vertical: vertical))
        }
    }

    /// The tree without the panes that match; their siblings take the space.
    /// Nil when no pane is left.
    public func removing(where drop: (Pane) -> Bool) -> SplitNode? {
        switch self {
        case let .pane(p):
            return drop(p) ? nil : self
        case let .split(id, v, r, a, b):
            switch (a.removing(where: drop), b.removing(where: drop)) {
            case let (a?, b?): return .split(id: id, vertical: v, ratio: r, first: a, second: b)
            case let (a?, nil): return a
            case let (nil, b?): return b
            case (nil, nil): return nil
            }
        }
    }

    public func removing(_ paneID: UUID) -> SplitNode? {
        removing { $0.id == paneID }
    }

    /// Sets a divider's position, keeping both sides visible.
    public func settingRatio(_ splitID: UUID, _ ratio: Double) -> SplitNode {
        guard case let .split(id, v, r, a, b) = self else { return self }
        if id == splitID {
            let clamped = min(1 - Self.minRatio, max(Self.minRatio, ratio))
            return .split(id: id, vertical: v, ratio: clamped, first: a, second: b)
        }
        return .split(id: id, vertical: v, ratio: r, first: a.settingRatio(splitID, ratio), second: b.settingRatio(splitID, ratio))
    }

    /// Where each pane sits in `rect` (y grows downwards).
    public func frames(in rect: CGRect = CGRect(x: 0, y: 0, width: 1, height: 1)) -> [UUID: CGRect] {
        switch self {
        case let .pane(p):
            return [p.id: rect]
        case let .split(_, vertical, ratio, a, b):
            let (r1, r2): (CGRect, CGRect)
            if vertical {
                let h = rect.height * ratio
                r1 = CGRect(x: rect.minX, y: rect.minY, width: rect.width, height: h)
                r2 = CGRect(x: rect.minX, y: rect.minY + h, width: rect.width, height: rect.height - h)
            } else {
                let w = rect.width * ratio
                r1 = CGRect(x: rect.minX, y: rect.minY, width: w, height: rect.height)
                r2 = CGRect(x: rect.minX + w, y: rect.minY, width: rect.width - w, height: rect.height)
            }
            return a.frames(in: r1).merging(b.frames(in: r2)) { x, _ in x }
        }
    }

    /// The pane covering a point of the unit square, if any.
    public func pane(at point: CGPoint) -> UUID? {
        frames().first { $0.value.insetBy(dx: -1e-9, dy: -1e-9).contains(point) }?.key
    }

    /// The pane next to `paneID` in a direction, chosen by position on screen
    /// rather than by order in the tree. Among panes touching that edge, the
    /// one level with the current pane's centre wins, then the one sharing the
    /// longest edge, then the topmost or leftmost.
    public func neighbor(of paneID: UUID, _ direction: PaneDirection) -> UUID? {
        let all = frames()
        guard let cur = all[paneID] else { return nil }
        let eps = 1e-6
        struct Candidate { var id: UUID; var gap: Double; var overlap: Double; var centred: Bool; var start: Double }
        var found: [Candidate] = []
        for (id, f) in all where id != paneID {
            let gap: Double
            let overlap: Double
            let centred: Bool
            let start: Double
            switch direction {
            case .left, .right:
                gap = direction == .left ? cur.minX - f.maxX : f.minX - cur.maxX
                overlap = min(cur.maxY, f.maxY) - max(cur.minY, f.minY)
                centred = f.minY <= cur.midY + eps && cur.midY <= f.maxY + eps
                start = f.minY
            case .up, .down:
                gap = direction == .up ? cur.minY - f.maxY : f.minY - cur.maxY
                overlap = min(cur.maxX, f.maxX) - max(cur.minX, f.minX)
                centred = f.minX <= cur.midX + eps && cur.midX <= f.maxX + eps
                start = f.minX
            }
            guard gap > -eps, overlap > eps else { continue }
            found.append(Candidate(id: id, gap: gap, overlap: overlap, centred: centred, start: start))
        }
        return found.min { a, b in
            if abs(a.gap - b.gap) > eps { return a.gap < b.gap }
            if a.centred != b.centred { return a.centred }
            if abs(a.overlap - b.overlap) > eps { return a.overlap > b.overlap }
            return a.start < b.start
        }?.id
    }
}
