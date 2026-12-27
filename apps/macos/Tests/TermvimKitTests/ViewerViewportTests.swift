import XCTest
@testable import TermvimKit

/// A phone's 45 rows in a pane that shows 26.
final class ViewerViewportTests: XCTestCase {
    private func view(rows: Int = 45, visible: Int = 26) -> ViewerViewport {
        var v = ViewerViewport()
        v.resize(rows: rows, visible: visible)
        return v
    }

    func testShortOutputStaysAtTheTop() {
        var v = view()
        v.follow(lastRow: 6, cursor: 6)
        XCTAssertEqual(v.top, 0)
        v.follow(lastRow: 25, cursor: 25)
        XCTAssertEqual(v.top, 0)
    }

    func testNewestLinesStayInView() {
        var v = view()
        v.follow(lastRow: 26, cursor: 26)
        XCTAssertEqual(v.top, 1)
        v.follow(lastRow: 44, cursor: 44)
        XCTAssertEqual(v.top, 19)
        v.follow(lastRow: 0, cursor: 0) // cleared
        XCTAssertEqual(v.top, 0)
    }

    func testPromptWithNothingAfterItCounts() {
        var v = view()
        v.follow(lastRow: 30, cursor: 40)
        XCTAssertEqual(v.top, 15)
    }

    func testCursorIsNeverPushedOut() {
        var v = view()
        v.follow(lastRow: 44, cursor: 3) // an editor at the top of a file
        XCTAssertEqual(v.top, 3)
        v.follow(lastRow: 44, cursor: nil) // hidden cursor: only the text counts
        XCTAssertEqual(v.top, 19)
    }

    func testEveryRowCanBeReached() {
        var v = view()
        v.follow(lastRow: 44, cursor: 44)
        XCTAssertEqual(v.pan(30), 19)
        XCTAssertEqual(v.top, 0)
        XCTAssertTrue(v.panned)
        XCTAssertFalse(v.canPan(up: true))
        XCTAssertTrue(v.canPan(up: false))
        v.follow(lastRow: 44, cursor: 44) // output must not pull the view down
        XCTAssertEqual(v.top, 0)
        XCTAssertEqual(v.pan(-30), -19)
        XCTAssertEqual(v.top, 19)
        XCTAssertFalse(v.panned)
        XCTAssertEqual(v.pan(-1), 0)
    }

    func testRowsBelowTheCursorCanBeReached() {
        var v = view()
        v.follow(lastRow: 44, cursor: 3)
        XCTAssertEqual(v.pan(-100), -16)
        XCTAssertEqual(v.top, 19)
        XCTAssertTrue(v.panned)
    }

    func testNewSizeReturnsToTheNewestLines() {
        var v = view()
        v.follow(lastRow: 44, cursor: 44)
        _ = v.pan(10)
        v.resize(rows: 45, visible: 30)
        v.follow(lastRow: 44, cursor: 44)
        XCTAssertEqual(v.top, 15)
        v.resize(rows: 24, visible: 30)
        XCTAssertFalse(v.overflows)
        v.follow(lastRow: 23, cursor: 23)
        XCTAssertEqual(v.top, 0)
    }
}
