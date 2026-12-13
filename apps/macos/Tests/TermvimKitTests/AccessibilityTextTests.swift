import XCTest
@testable import TermvimKit

final class OutputLinesTests: XCTestCase {
    private func lines(_ chunks: [String]) -> [String] {
        var o = OutputLines()
        return chunks.flatMap { o.feed(Array($0.utf8)) }
    }

    func testPlainLinesAndCRLF() {
        XCTAssertEqual(lines(["one\r\ntwo\nthree"]), ["one", "two"])
    }

    func testPartialLinesAcrossChunks() {
        XCTAssertEqual(lines(["hel", "lo wor", "ld\r", "\n"]), ["hello world"])
    }

    func testEscapesAreDropped() {
        let s = "\u{1b}[1;32mgreen\u{1b}[0m text\u{1b}]0;window title\u{07}\u{1b}]8;;https://x\u{1b}\\link\u{1b}]8;;\u{1b}\\\u{1b}(B\u{1b}7\r\n"
        XCTAssertEqual(lines([s]), ["green textlink"])
    }

    func testEscapeSplitAcrossChunks() {
        XCTAssertEqual(lines(["a\u{1b}", "[3", "1mb\u{1b}]0;ti", "tle\u{07}c\n"]), ["abc"])
    }

    func testBareCarriageReturnRedrawsTheLine() {
        XCTAssertEqual(lines(["progress 10%\rprogress 50%\rprogress 100%\n"]), ["progress 100%"])
    }

    func testBackspaceAndBlankLines() {
        XCTAssertEqual(lines(["ab\u{08}c\n\n   \nnext\n"]), ["ac", "next"])
    }

    func testUTF8SplitAcrossChunks() {
        var o = OutputLines()
        let bytes = Array("héllo ✓\n".utf8)
        var got: [String] = []
        for b in bytes { got += o.feed([b]) }
        XCTAssertEqual(got, ["héllo ✓"])
    }

    func testBackspaceRemovesWholeCharacter() {
        XCTAssertEqual(lines(["a✓\u{08}b\n"]), ["ab"])
    }
}

final class FuzzyTests: XCTestCase {
    func testSubsequenceRequired() {
        XCTAssertNotNil(fuzzyScore("nt", "New Tab"))
        XCTAssertNil(fuzzyScore("tn", "New Tab"))
        XCTAssertEqual(fuzzyScore("", "anything"), 0)
    }

    func testWordStartsAndPrefixRankHigher() {
        let wordStart = fuzzyScore("sr", "Split Right")!
        let scattered = fuzzyScore("sr", "Show Remote Access")!
        let inner = fuzzyScore("sr", "Restart Session")!
        XCTAssertGreaterThan(wordStart, inner)
        XCTAssertGreaterThan(scattered, inner)
        XCTAssertGreaterThan(fuzzyScore("new", "New Tab")!, fuzzyScore("new", "Renew Window")!)
    }

    func testCaseAndSpacesIgnored() {
        XCTAssertNotNil(fuzzyScore("SPLIT r", "split right"))
    }
}

final class TabTitleTests: XCTestCase {
    func testUserHostPrefixDropped() {
        XCTAssertEqual(SessionInfo.shortTitle("ana@mac-mini:~/src/app"), "~/src/app")
        XCTAssertEqual(SessionInfo.shortTitle("ana@mac-mini: ~"), "~")
    }

    func testOtherTitlesKept() {
        XCTAssertEqual(SessionInfo.shortTitle("vim notes.md"), "vim notes.md")
        XCTAssertEqual(SessionInfo.shortTitle("mail to a@b: hello there"), "mail to a@b: hello there")
        XCTAssertEqual(SessionInfo.shortTitle("ana@mac:"), "ana@mac:")
    }
}

final class ActivityLineTests: XCTestCase {
    func testDeviceEventsUseTheName() {
        let l = ActivityLine.describe(kind: "device.paired", detail: ["mode": "read", "trusted": "true", "via": "ngrok"], device: "Ana’s iPhone")
        XCTAssertEqual(l.text, "You approved “Ana’s iPhone”: view only, for 30 days")
        XCTAssertTrue(ActivityLine.isRedundant(kind: "pairing.approved"))
        XCTAssertFalse(ActivityLine.isRedundant(kind: "device.paired"))
        XCTAssertEqual(ActivityLine.describe(kind: "device.revoked", detail: [:], device: nil).text, "You removed a device")
        XCTAssertEqual(ActivityLine.describe(kind: "device.connected", detail: [:], device: nil).text, "A device connected")
    }

    func testRemoteAndPairing() {
        XCTAssertEqual(ActivityLine.describe(kind: "remote.enabled", detail: ["provider": "none"], device: nil).text,
                       "Remote access turned on (this Mac only)")
        XCTAssertEqual(ActivityLine.describe(kind: "remote.disabled", detail: ["reason": "disabled by user"], device: nil).text,
                       "Remote access turned off")
        XCTAssertEqual(ActivityLine.describe(kind: "remote.disabled", detail: ["reason": "shutdown"], device: nil).text,
                       "Remote access turned off because Termvim quit")
        XCTAssertEqual(ActivityLine.describe(kind: "pairing.token_created", detail: ["ttlSec": "120"], device: nil).text,
                       "Pairing code shown, valid for 2 minutes")
        XCTAssertEqual(ActivityLine.describe(kind: "pairing.approved", detail: ["mode": "interactive", "trusted": "false"], device: nil).text,
                       "You approved a device: can type, for 8 hours")
    }

    func testWarningsAndUnknownKinds() {
        XCTAssertEqual(ActivityLine.describe(kind: "pairing.token_rejected", detail: [:], device: nil).level, .attention)
        XCTAssertEqual(ActivityLine.describe(kind: "tunnel.error", detail: ["provider": "ngrok"], device: nil).text, "The ngrok connection failed")
        XCTAssertEqual(ActivityLine.describe(kind: "some.new_kind", detail: [:], device: nil).text, "some new kind")
    }
}
