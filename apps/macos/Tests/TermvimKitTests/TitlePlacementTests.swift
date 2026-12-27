import XCTest
@testable import TermvimKit

final class TitlePlacementTests: XCTestCase {
    func testCentredWhenThereIsRoom() {
        let s = TitlePlacement.span(title: 100, bar: 1000, leading: 80, controls: 220)
        XCTAssertEqual(s.x, 450)
        XCTAssertEqual(s.width, 100)
    }

    func testMovesAsideForTheControls() {
        // Narrow window with the sidebar pinned and the remote chip shown.
        let s = TitlePlacement.span(title: 60, bar: 425, leading: 4, controls: 225)
        XCTAssertEqual(s.width, 60)
        XCTAssertEqual(s.x + s.width, 425 - 225 - 10)
    }

    func testShortenedWhenTooLong() {
        let s = TitlePlacement.span(title: 600, bar: 425, leading: 4, controls: 225)
        XCTAssertEqual(s.x, 14)
        XCTAssertEqual(s.width, 176)
    }

    func testClearOfTheLeadingEdge() {
        let s = TitlePlacement.span(title: 300, bar: 480, leading: 120, controls: 40)
        XCTAssertEqual(s.x, 130)
        XCTAssertEqual(s.width, 300)
    }

    func testNoRoomAtAll() {
        XCTAssertEqual(TitlePlacement.span(title: 60, bar: 160, leading: 4, controls: 225).width, 0)
    }
}
