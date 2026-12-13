import CoreGraphics
import Foundation
import XCTest
@testable import TermvimKit

final class SplitLayoutTests: XCTestCase {
    private func pane(_ s: String) -> Pane { Pane(sessionID: s) }

    /// a | b, with b split into c over d:
    ///   +---+---+
    ///   |   | b |
    ///   | a +---+
    ///   |   | d |
    ///   +---+---+
    private func threeWay() -> (SplitNode, a: Pane, b: Pane, d: Pane) {
        let a = pane("a"), b = pane("b"), d = pane("d")
        let root = SplitNode.pane(a)
            .splitting(a.id, with: b, vertical: false)
            .splitting(b.id, with: d, vertical: true)
        return (root, a, b, d)
    }

    func testSplittingNestsAndKeepsReadingOrder() {
        let (root, a, b, d) = threeWay()
        XCTAssertEqual(root.panes.map(\.sessionID), ["a", "b", "d"])
        let f = root.frames()
        XCTAssertEqual(f[a.id], CGRect(x: 0, y: 0, width: 0.5, height: 1))
        XCTAssertEqual(f[b.id], CGRect(x: 0.5, y: 0, width: 0.5, height: 0.5))
        XCTAssertEqual(f[d.id], CGRect(x: 0.5, y: 0.5, width: 0.5, height: 0.5))
        // Any pane can be split again, any number of times.
        let e = pane("e")
        let more = root.splitting(a.id, with: e, vertical: false)
        XCTAssertEqual(more.panes.map(\.sessionID), ["a", "e", "b", "d"])
        XCTAssertEqual(more.frames()[e.id]?.width ?? 0, 0.25, accuracy: 1e-9)
    }

    func testNeighboursFollowTheScreenNotTheTree() {
        let (root, a, b, d) = threeWay()
        XCTAssertEqual(root.neighbor(of: a.id, .right), b.id) // top of the two, level with a's centre is a tie
        XCTAssertEqual(root.neighbor(of: b.id, .left), a.id)
        XCTAssertEqual(root.neighbor(of: d.id, .left), a.id)
        XCTAssertEqual(root.neighbor(of: b.id, .down), d.id)
        XCTAssertEqual(root.neighbor(of: d.id, .up), b.id)
        XCTAssertNil(root.neighbor(of: a.id, .left))
        XCTAssertNil(root.neighbor(of: a.id, .up))
        XCTAssertNil(root.neighbor(of: b.id, .right))
    }

    func testNeighbourPrefersThePaneLevelWithTheCurrentOne() {
        // a over c on the left, b on the right with its divider low: from the
        // lower-left pane, "right" goes to the pane beside it, not the first one.
        let a = pane("a"), b = pane("b"), c = pane("c"), d = pane("d")
        var root = SplitNode.pane(a).splitting(a.id, with: b, vertical: false)
        root = root.splitting(a.id, with: c, vertical: true)
        root = root.splitting(b.id, with: d, vertical: true)
        guard case let .split(_, _, _, _, .split(rightID, _, _, _, _)) = root else { return XCTFail("shape") }
        root = root.settingRatio(rightID, 0.2)
        XCTAssertEqual(root.neighbor(of: c.id, .right), d.id)
        XCTAssertEqual(root.neighbor(of: a.id, .right), d.id) // a's centre (y 0.25) is beside d (0.2…1)
    }

    func testClosingAPaneGivesItsSpaceToTheSibling() {
        let (root, a, b, d) = threeWay()
        let old = root.frames()[b.id]!
        let rest = root.removing(b.id)!
        XCTAssertEqual(rest.panes.map(\.sessionID), ["a", "d"])
        XCTAssertEqual(rest.frames()[d.id], CGRect(x: 0.5, y: 0, width: 0.5, height: 1))
        XCTAssertEqual(rest.pane(at: CGPoint(x: old.midX, y: old.midY)), d.id)
        XCTAssertEqual(rest.removing(a.id), .pane(d))
        XCTAssertNil(SplitNode.pane(a).removing(a.id))
        XCTAssertEqual(root.removing { $0.sessionID != "a" }, .pane(a))
    }

    func testRatioIsClampedSoNoPaneDisappears() {
        let (root, _, _, _) = threeWay()
        guard case let .split(id, _, _, _, _) = root else { return XCTFail("shape") }
        guard case let .split(_, _, r, _, _) = root.settingRatio(id, 0.99) else { return XCTFail("shape") }
        XCTAssertEqual(r, 1 - SplitNode.minRatio, accuracy: 1e-9)
        guard case let .split(_, _, r2, _, _) = root.settingRatio(id, -3) else { return XCTFail("shape") }
        XCTAssertEqual(r2, SplitNode.minRatio, accuracy: 1e-9)
    }

    func testRoundTripsThroughJSON() throws {
        let (root, _, _, _) = threeWay()
        let data = try JSONEncoder().encode(root)
        XCTAssertEqual(try JSONDecoder().decode(SplitNode.self, from: data), root)
    }
}
