import XCTest
@testable import TermvimKit

/// The wording of a workspace row: what its sessions are doing.
final class WorkspaceSummaryTests: XCTestCase {
    private func session(_ id: String, _ json: String) throws -> SessionInfo {
        let base = #""groupId":"g1","name":"Terminal","ephemeral":true,"sortOrder":0,"clients":1,"remoteClients":0,"createdAt":1"#
        return try JSONDecoder().decode(SessionInfo.self, from: Data(#"{"id":"\#(id)",\#(base),\#(json)}"#.utf8))
    }

    func testCountsAndWording() throws {
        let all = [
            try session("a", #""status":"running","activity":"busy""#),
            try session("b", #""status":"running","activity":"busy""#),
            try session("c", #""status":"running","activity":"idle""#),
            try session("d", #""status":"running","activity":"idle","lastExit":0"#),
            try session("e", #""status":"stopped""#),
        ]
        let s = WorkspaceSummary(all, unseen: ["d": 0])
        XCTAssertEqual(s.detail, "2 running · 1 done · 1 idle")
        XCTAssertEqual(s.spoken, "2 running, 1 command finished while you were away, 1 idle")
        XCTAssertEqual(s.attention, 1)
        XCTAssertEqual(s.state, .done)
    }

    func testFailureOutranksEverything() throws {
        let all = [
            try session("a", #""status":"running","activity":"busy""#),
            try session("b", #""status":"running","activity":"idle","lastExit":2"#),
            try session("c", #""status":"running","activity":"idle""#),
        ]
        let s = WorkspaceSummary(all, unseen: ["b": 2, "c": 0])
        XCTAssertEqual(s.state, .failed)
        XCTAssertEqual(s.detail, "1 running · 1 done · 1 failed")
        XCTAssertEqual(s.attention, 2)
    }

    func testRunningAgainIsNotWaiting() throws {
        // A session marked unseen that is busy again counts as running.
        let s = WorkspaceSummary([try session("a", #""status":"running","activity":"busy""#)], unseen: ["a": 0])
        XCTAssertEqual(s.state, .running)
        XCTAssertEqual(s.attention, 0)
        XCTAssertEqual(s.detail, "1 running")
    }

    func testQuietWorkspaces() throws {
        XCTAssertEqual(WorkspaceSummary([], unseen: [:]).detail, "No sessions")
        XCTAssertEqual(WorkspaceSummary([], unseen: [:]).state, .quiet)
        let saved = WorkspaceSummary([try session("a", #""status":"stopped""#), try session("b", #""status":"exited","exitCode":0"#)], unseen: [:])
        XCTAssertEqual(saved.detail, "2 not running")
        XCTAssertEqual(saved.state, .quiet)
        XCTAssertEqual(WorkspaceSummary([try session("a", #""status":"running","activity":"idle""#)], unseen: [:]).state, .idle)
    }
}
