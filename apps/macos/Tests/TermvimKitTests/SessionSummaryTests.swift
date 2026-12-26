import XCTest
@testable import TermvimKit

/// The wording of a session row: what it is and what it is doing.
final class SessionSummaryTests: XCTestCase {
    private let home = "/Users/me"
    private let now = Date(timeIntervalSince1970: 1_000_000)

    private func session(_ json: String) throws -> SessionInfo {
        let base = #""id":"s1","groupId":"g1","ephemeral":true,"sortOrder":0,"clients":1,"remoteClients":0,"createdAt":1"#
        return try JSONDecoder().decode(SessionInfo.self, from: Data("{\(base),\(json)}".utf8))
    }

    private func summary(_ json: String) throws -> SessionSummary {
        SessionSummary(try session(json), now: now, home: home)
    }

    /// Unix ms, a number of seconds before `now`.
    private func ago(_ seconds: Int) -> Int { (1_000_000 - seconds) * 1000 }

    func testDecodesActivityFromTheCore() throws {
        let s = try session(#""name":"Terminal","status":"running","activity":"busy","program":"node","command":"npm run dev","activitySince":5"#)
        XCTAssertEqual(s.activity, "busy")
        XCTAssertEqual(s.program, "node")
        XCTAssertEqual(s.command, "npm run dev")
        XCTAssertEqual(s.activitySince, 5)
        XCTAssertNil(s.lastExit)
        // An older core sends none of it.
        XCTAssertNil(try session(#""name":"x","status":"running""#).activity)
    }

    func testUnnamedSessionIsTitledByItsFolder() throws {
        XCTAssertEqual(try summary(#""name":"Terminal","status":"running","currentDir":"/Users/me/src/api""#).title, "api")
        XCTAssertEqual(try summary(#""name":"Terminal","status":"running","currentDir":"/Users/me""#).title, "Home")
        XCTAssertEqual(try summary(#""name":"Terminal","status":"stopped","cwd":"/Users/me/src/api""#).title, "api")
        XCTAssertEqual(try summary(#""name":"Terminal","status":"running""#).title, "Terminal")
        // A name the user chose always wins.
        XCTAssertEqual(try summary(#""name":"Deploys","status":"running","currentDir":"/Users/me/src/api""#).title, "Deploys")
    }

    func testBusySaysWhatIsRunningAndForHowLong() throws {
        var s = try summary(#""name":"Terminal","status":"running","currentDir":"/Users/me/src/api","activity":"busy","program":"node","command":"npm run dev","activitySince":\#(ago(12 * 60 + 5))"#)
        XCTAssertEqual(s.state, .busy)
        XCTAssertEqual(s.detail, "Running npm run dev · 12m")
        XCTAssertEqual(s.spoken, "running npm run dev for 12 minutes, in ~/src/api")
        // No command line (no shell integration): the program.
        s = try summary(#""name":"Terminal","status":"running","activity":"busy","program":"vim","activitySince":\#(ago(10))"#)
        XCTAssertEqual(s.detail, "Running vim")
        // Neither (a shell function): still says it is busy.
        s = try summary(#""name":"Terminal","status":"running","activity":"busy""#)
        XCTAssertEqual(s.detail, "Running a command")
    }

    func testIdleSaysWhatRanLast() throws {
        var s = try summary(#""name":"Terminal","status":"running","currentDir":"/Users/me","activity":"idle","command":"git status","lastExit":0,"activitySince":\#(ago(2 * 3600 + 60))"#)
        XCTAssertEqual(s.state, .idle)
        XCTAssertFalse(s.failed)
        XCTAssertEqual(s.detail, "Idle 2h · last: git status")
        XCTAssertEqual(s.spoken, "idle for 2 hours, last command git status")
        s = try summary(#""name":"Terminal","status":"running","currentDir":"/Users/me/src/api","activity":"idle","command":"git push","lastExit":128,"activitySince":\#(ago(30))"#)
        XCTAssertTrue(s.failed)
        XCTAssertEqual(s.detail, "Idle · failed: git push")
        XCTAssertEqual(s.spoken, "idle, last command git push failed with exit code 128, in ~/src/api")
    }

    func testIdleWithNothingRunYetShowsWhereItIs() throws {
        XCTAssertEqual(try summary(#""name":"Deploys","status":"running","currentDir":"/Users/me/src/api","activity":"idle""#).detail, "Idle · ~/src/api")
        // Titled "Home" already: the path would only repeat it.
        XCTAssertEqual(try summary(#""name":"Terminal","status":"running","currentDir":"/Users/me","activity":"idle""#).detail, "Idle")
        // A core that reports no activity still gets a plain answer.
        XCTAssertEqual(try summary(#""name":"Terminal","status":"running","currentDir":"/Users/me/x""#).detail, "Idle · ~/x")
    }

    func testExitClosesPaneUnlessTheShellFailedToStart() {
        XCTAssertTrue(SessionInfo.exitClosesPane(code: 0, ranFor: 0.1))
        // `false; exit` ends with 1, ⌃C then `exit` with 130.
        XCTAssertTrue(SessionInfo.exitClosesPane(code: 1, ranFor: 30))
        XCTAssertTrue(SessionInfo.exitClosesPane(code: 130, ranFor: 30))
        XCTAssertFalse(SessionInfo.exitClosesPane(code: 127, ranFor: 0.1))
    }

    func testNotRunningAndEnded() throws {
        var s = try summary(#""name":"Notes","status":"stopped","cwd":"/Users/me/notes""#)
        XCTAssertEqual(s.state, .notRunning)
        XCTAssertEqual(s.detail, "Not running · ~/notes")
        XCTAssertEqual(s.spoken, "not running, starts when opened, in ~/notes")
        s = try summary(#""name":"Terminal","status":"exited","exitCode":2"#)
        XCTAssertEqual(s.state, .ended)
        XCTAssertEqual(s.detail, "Ended with exit code 2")
        XCTAssertEqual(try summary(#""name":"Terminal","status":"exited","exitCode":0"#).detail, "Ended")
    }

    func testDurations() {
        XCTAssertNil(SessionSummary.short(59))
        XCTAssertEqual(SessionSummary.short(60), "1m")
        XCTAssertEqual(SessionSummary.short(3600 * 5 + 10), "5h")
        XCTAssertEqual(SessionSummary.short(86400 * 3), "3d")
        XCTAssertEqual(SessionSummary.long(60), "1 minute")
        XCTAssertEqual(SessionSummary.long(86400 * 2), "2 days")
    }
}
