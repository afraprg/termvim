import XCTest
@testable import TermvimKit

/// Runs the real termvimd (built into <repo>/build by scripts/build.sh or
/// `go build`) in a temporary data directory and drives it over IPC.
final class CoreIntegrationTests: XCTestCase {
    private var core: CoreProcess!
    private var endpoint: CoreEndpoint!
    private var dataDir: URL!

    private static var repoRoot: URL {
        URL(fileURLWithPath: #filePath) // apps/macos/Tests/TermvimKitTests/x.swift
            .deletingLastPathComponent().deletingLastPathComponent()
            .deletingLastPathComponent().deletingLastPathComponent().deletingLastPathComponent()
    }

    override func setUpWithError() throws {
        let exe = Self.repoRoot.appendingPathComponent("build/termvimd")
        try XCTSkipUnless(FileManager.default.isExecutableFile(atPath: exe.path), "build/termvimd not built")
        // Short path: Unix socket paths are limited to 104 bytes.
        dataDir = URL(fileURLWithPath: "/tmp/tvk-\(UUID().uuidString.prefix(8))")
        core = CoreProcess(executable: exe, dataDir: dataDir, webRoot: nil)
        endpoint = try core.start()
    }

    override func tearDownWithError() throws {
        core?.stop()
        if let dataDir { try? FileManager.default.removeItem(at: dataDir) }
    }

    private func connect() async throws -> (CoreConnection, Inbox) {
        let conn = try CoreConnection.connect(socketPath: endpoint.socketPath)
        let inbox = Inbox()
        conn.start(onEvent: { name, _ in inbox.event(name) }, onFrame: { inbox.frame($0) }, onClose: nil)
        try await conn.hello(token: endpoint.token)
        return (conn, inbox)
    }

    func testDataDirectoryAndTokenArePrivate() throws {
        let attrs = try FileManager.default.attributesOfItem(atPath: dataDir.path)
        XCTAssertEqual((attrs[.posixPermissions] as? NSNumber)?.intValue, 0o700)
        let tok = try FileManager.default.attributesOfItem(atPath: dataDir.appendingPathComponent("core.token").path)
        XCTAssertEqual((tok[.posixPermissions] as? NSNumber)?.intValue, 0o600)
        let sock = try FileManager.default.attributesOfItem(atPath: endpoint.socketPath)
        XCTAssertEqual((sock[.posixPermissions] as? NSNumber)?.intValue, 0o600)
    }

    func testRejectsBadToken() async throws {
        let conn = try CoreConnection.connect(socketPath: endpoint.socketPath)
        conn.start(onEvent: nil, onFrame: nil, onClose: nil)
        do {
            try await conn.hello(token: String(repeating: "0", count: 64))
            XCTFail("hello with a wrong token succeeded")
        } catch let e as CoreError {
            XCTAssertEqual(e.code, "unauthorized")
        }
        // Without hello nothing else is allowed either.
        let other = try CoreConnection.connect(socketPath: endpoint.socketPath)
        other.start(onEvent: nil, onFrame: nil, onClose: nil)
        do {
            _ = try await other.call("tree.get")
            XCTFail("request before hello succeeded")
        } catch let e as CoreError {
            XCTAssertEqual(e.code, "unauthorized")
        }
    }

    func testSessionLifecycleOverIPC() async throws {
        let (conn, inbox) = try await connect()
        let tree = try await conn.call("tree.get", as: Tree.self)
        let workspace = try XCTUnwrap(tree.groups.first)
        XCTAssertFalse(tree.profiles.isEmpty)

        let info = try await conn.call("session.create", [
            "groupId": workspace.id, "name": "kit-test", "ephemeral": true, "start": true, "cols": 90, "rows": 30,
        ], as: SessionInfo.self)
        XCTAssertTrue(info.isRunning)

        let att = try await conn.call("attach", ["session": info.id, "mode": "interactive", "cols": 90, "rows": 30, "takeControl": true], as: AttachResult.self)
        XCTAssertTrue(att.controller)
        XCTAssertTrue(att.interactive)
        // The response always precedes the channel's first frame.
        let first = try await inbox.waitFrame(ch: att.ch, timeout: 5)
        guard case let .snapshot(_, _, cols, rows, _) = first else { return XCTFail("first frame is not a snapshot: \(first)") }
        XCTAssertEqual(cols, 90)
        XCTAssertEqual(rows, 30)

        conn.sendInput(ch: att.ch, bytes: Array("echo kit-$((40+2))-ok\r".utf8))
        try await inbox.waitOutput(ch: att.ch, contains: "kit-42-ok", timeout: 10)

        let res = try await conn.call("resize", ["ch": att.ch, "cols": 100, "rows": 31])
        XCTAssertNotNil(res)
        // A resize resyncs every client with a snapshot at the new size, so
        // all of them render the program's redraw on the same screen.
        try await inbox.waitFor(timeout: 5) {
            inbox.frames.contains { if case let .snapshot(ch, _, 100, 31, data) = $0, ch == att.ch { return String(decoding: data, as: UTF8.self).contains("kit-42-ok") }; return false }
        }

        _ = try await conn.call("session.terminate", ["id": info.id])
        try await inbox.waitFor(timeout: 10) { inbox.events.contains("session.exited") }
        conn.close()
    }

    /// The app registers a channel when it gets the attach response. The
    /// response must reach it before the reader hands over the first frame, or
    /// a client that does not control the size never gets a screen.
    func testAttachResponseArrivesBeforeTheFirstFrame() async throws {
        let conn = try CoreConnection.connect(socketPath: endpoint.socketPath)
        let log = Inbox()
        conn.start(onEvent: nil, onFrame: { log.event("frame \($0.channel)") }, onClose: nil)
        try await conn.hello(token: endpoint.token)
        let tree = try await conn.call("tree.get", as: Tree.self)
        let info = try await conn.call("session.create", [
            "groupId": try XCTUnwrap(tree.groups.first).id, "name": "kit-attach", "ephemeral": true, "start": true, "cols": 49, "rows": 45,
        ], as: SessionInfo.self)
        for _ in 0..<20 {
            conn.send("attach", ["session": info.id, "mode": "interactive"], as: AttachResult.self) { r in
                // Slow on purpose: later frames must wait for this to return.
                usleep(2000)
                if case let .success(a) = r { log.event("attached \(a.ch)") }
            }
        }
        try await log.waitFor(timeout: 10) { Set(log.events.filter { $0.hasPrefix("frame") }).count == 20 }
        let events = log.events
        for e in events where e.hasPrefix("attached") {
            let ch = e.dropFirst("attached ".count)
            let frame = try XCTUnwrap(events.firstIndex(of: "frame \(ch)"))
            XCTAssertLessThan(try XCTUnwrap(events.firstIndex(of: e)), frame)
        }
        XCTAssertEqual(events.filter { $0.hasPrefix("attached") }.count, 20)
        _ = try await conn.call("session.terminate", ["id": info.id])
        conn.close()
    }
}

/// Thread-safe collector for events and frames.
final class Inbox: @unchecked Sendable {
    private let lock = NSLock()
    private var _events: [String] = []
    private var _frames: [Frame] = []

    var events: [String] { lock.lock(); defer { lock.unlock() }; return _events }
    var frames: [Frame] { lock.lock(); defer { lock.unlock() }; return _frames }

    func event(_ name: String) { lock.lock(); _events.append(name); lock.unlock() }
    func frame(_ f: Frame) { lock.lock(); _frames.append(f); lock.unlock() }

    func waitFor(timeout: TimeInterval, _ cond: () -> Bool) async throws {
        let deadline = Date().addingTimeInterval(timeout)
        while !cond() {
            if Date() > deadline { throw CoreError.timeout("wait") }
            try await Task.sleep(nanoseconds: 10_000_000)
        }
    }

    func waitFrame(ch: UInt32, timeout: TimeInterval) async throws -> Frame {
        var found: Frame?
        try await waitFor(timeout: timeout) {
            found = frames.first { $0.channel == ch }
            return found != nil
        }
        return found!
    }

    func waitOutput(ch: UInt32, contains needle: String, timeout: TimeInterval) async throws {
        try await waitFor(timeout: timeout) {
            var all: [UInt8] = []
            for f in frames where f.channel == ch {
                switch f {
                case let .output(_, _, d), let .snapshot(_, _, _, _, d): all += d
                default: break
                }
            }
            return String(decoding: all, as: UTF8.self).contains(needle)
        }
    }
}
