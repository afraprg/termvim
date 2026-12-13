import XCTest
@testable import TermvimKit

final class UpdatesTests: XCTestCase {
    func testVersionsCompareByNumber() {
        XCTAssertTrue(UpdatePolicy.isNewer("v0.2.0", than: "0.1.0"))
        XCTAssertTrue(UpdatePolicy.isNewer("0.10.0", than: "0.9.3"))
        XCTAssertTrue(UpdatePolicy.isNewer("1.0", than: "0.9.9"))
        XCTAssertTrue(UpdatePolicy.isNewer("0.1.1", than: "0.1"))
        XCTAssertFalse(UpdatePolicy.isNewer("v0.1.0", than: "0.1.0"))
        XCTAssertFalse(UpdatePolicy.isNewer("0.1", than: "0.1.0"))
        XCTAssertFalse(UpdatePolicy.isNewer("0.0.9", than: "0.1.0"))
        XCTAssertFalse(UpdatePolicy.isNewer("nightly", than: "0.1.0"))
        XCTAssertFalse(UpdatePolicy.isNewer("0.2.0", than: "dev"))
        XCTAssertEqual(UpdatePolicy.normalize("v1.2.3-beta.1"), "1.2.3")
        XCTAssertNil(UpdatePolicy.normalize("1..2"))
    }

    func testChecksAtMostOnceADay() {
        let now = Date(timeIntervalSince1970: 1_800_000_000)
        XCTAssertTrue(UpdatePolicy.isDue(last: nil, now: now))
        XCTAssertFalse(UpdatePolicy.isDue(last: now.addingTimeInterval(-60), now: now))
        XCTAssertFalse(UpdatePolicy.isDue(last: now.addingTimeInterval(-23 * 3600), now: now))
        XCTAssertTrue(UpdatePolicy.isDue(last: now.addingTimeInterval(-24 * 3600), now: now))
        // A clock that was set back does not stop checks for good.
        XCTAssertTrue(UpdatePolicy.isDue(last: now.addingTimeInterval(3 * 24 * 3600), now: now))
    }

    func testParsesTheLatestRelease() throws {
        let json = #"""
        {"tag_name":"v0.2.0","name":"","draft":false,"prerelease":false,
         "html_url":"https://github.com/afraprg/termvim/releases/tag/v0.2.0",
         "body":"## What's new\r\n\r\n- **Faster** scrolling\r\n- See [the docs](https://example.com)\r\n\r\n```\r\nignored\r\n```"}
        """#
        let r = try XCTUnwrap(Release.parse(Data(json.utf8)))
        XCTAssertEqual(r.version, "0.2.0")
        XCTAssertEqual(r.name, "Termvim 0.2.0")
        XCTAssertEqual(r.page.absoluteString, "https://github.com/afraprg/termvim/releases/tag/v0.2.0")
        XCTAssertEqual(r.notes, "What's new\n\n• Faster scrolling\n• See the docs")
    }

    func testRejectsReleasesThatAreNotOurs() {
        func release(_ url: String, tag: String = "v0.2.0", extra: String = "") -> Data {
            Data(#"{"tag_name":"\#(tag)","html_url":"\#(url)"\#(extra)}"#.utf8)
        }
        XCTAssertNil(Release.parse(release("https://evil.example/afraprg/termvim/releases/tag/v0.2.0")))
        XCTAssertNil(Release.parse(release("http://github.com/afraprg/termvim/releases/tag/v0.2.0")))
        XCTAssertNil(Release.parse(release("https://github.com/someone/else/releases/tag/v0.2.0")))
        XCTAssertNil(Release.parse(release("https://github.com/afraprg/termvim/releases/tag/x", tag: "latest")))
        XCTAssertNil(Release.parse(release("https://github.com/afraprg/termvim/releases/tag/v0.2.0", extra: #","prerelease":true"#)))
        XCTAssertNil(Release.parse(Data("not json".utf8)))
    }

    func testLongNotesAreShortened() {
        let notes = UpdatePolicy.plainNotes(String(repeating: "word ", count: 400), limit: 100)
        XCTAssertLessThanOrEqual(notes.count, 101)
        XCTAssertTrue(notes.hasSuffix("…"))
    }
}
