import XCTest
@testable import TermvimKit

final class WireTests: XCTestCase {
    /// Pairing waits for the public address: a link made earlier only holds the loopback one.
    func testRemoteIsConnectingUntilTheTunnelIsOnline() throws {
        func status(_ enabled: Bool, _ provider: String, _ state: String) throws -> RemoteStatus {
            let json = #"{"enabled":\#(enabled),"connected":0,"tunnel":{"provider":"\#(provider)","state":"\#(state)","since":0}}"#
            return try JSONDecoder().decode(RemoteStatus.self, from: Data(json.utf8))
        }
        XCTAssertTrue(try status(true, "cloudflare", "starting").isConnecting)
        XCTAssertTrue(try status(true, "ngrok", "reconnecting").isConnecting)
        XCTAssertFalse(try status(true, "cloudflare", "online").isConnecting)
        XCTAssertFalse(try status(true, "cloudflare", "error").isConnecting)
        XCTAssertFalse(try status(true, "none", "stopped").isConnecting)
        XCTAssertFalse(try status(false, "cloudflare", "starting").isConnecting)
    }

    func testDecodeOutput() throws {
        let b: [UInt8] = [0x01, 0, 0, 0, 7, 0, 0, 0, 0, 0, 0, 1, 0, 0x68, 0x69]
        XCTAssertEqual(try Wire.decodeFrame(b), .output(ch: 7, offset: 256, data: [0x68, 0x69]))
    }

    func testDecodeSnapshotAndResize() throws {
        var b: [UInt8] = [0x03, 0, 0, 0, 2]
        b += [0, 0, 0, 0, 0, 0, 0, 9] // offset
        b += [0, 80, 0, 24] // cols, rows
        b += Array("hi".utf8)
        XCTAssertEqual(try Wire.decodeFrame(b), .snapshot(ch: 2, offset: 9, cols: 80, rows: 24, data: Array("hi".utf8)))
        XCTAssertEqual(try Wire.decodeFrame([0x04, 0, 0, 0, 3, 0x01, 0x2C, 0, 50] as [UInt8]), .resize(ch: 3, cols: 300, rows: 50))
    }

    func testDecodeRejectsTruncatedAndUnknown() {
        XCTAssertThrowsError(try Wire.decodeFrame([0x01, 0, 0] as [UInt8]))
        XCTAssertThrowsError(try Wire.decodeFrame([0x01, 0, 0, 0, 1, 0] as [UInt8]))
        XCTAssertThrowsError(try Wire.decodeFrame([0x09, 0, 0, 0, 1] as [UInt8]))
    }

    func testDecodeSliceWithNonZeroStartIndex() throws {
        let all: [UInt8] = [0xFF, 0xFF, 0x04, 0, 0, 0, 1, 0, 10, 0, 5]
        XCTAssertEqual(try Wire.decodeFrame(all[2...]), .resize(ch: 1, cols: 10, rows: 5))
    }

    func testEncodeInput() {
        XCTAssertEqual(Wire.encodeInput(ch: 0x01020304, bytes: Array("ls".utf8)), [0x02, 1, 2, 3, 4, 0x6C, 0x73])
    }

    func testIPCRoundTripAcrossPartialReads() throws {
        let a = Wire.encodeIPC(kind: .json, payload: Array("{\"t\":\"ping\"}".utf8))
        let b = Wire.encodeIPC(kind: .binary, payload: [1, 2, 3])
        let stream = a + b
        var dec = IPCFrameDecoder()
        var got: [(Wire.IPCKind, [UInt8])] = []
        for byte in stream { // worst case: one byte per read
            dec.append([byte])
            while let (k, p) = try dec.next() { got.append((k, Array(p))) }
        }
        XCTAssertEqual(got.count, 2)
        XCTAssertEqual(got[0].0, .json)
        XCTAssertEqual(String(decoding: got[0].1, as: UTF8.self), "{\"t\":\"ping\"}")
        XCTAssertEqual(got[1].0, .binary)
        XCTAssertEqual(got[1].1, [1, 2, 3])
    }

    func testIPCRejectsOversizedFrame() {
        var dec = IPCFrameDecoder()
        dec.append([0x7F, 0xFF, 0xFF, 0xFF, 0x01])
        XCTAssertThrowsError(try dec.next())
    }

    func testModelsDecodeCoreJSON() throws {
        let json = """
        {"groups":[{"id":"g1","name":"Personal","sortOrder":0,"collapsed":false}],
         "sessions":[{"id":"s1","groupId":"g1","name":"zsh","ephemeral":true,"sortOrder":0,"status":"running",
                      "pid":42,"cols":80,"rows":24,"clients":1,"remoteClients":0,"createdAt":1}],
         "profiles":[{"id":"default","name":"Default","command":"/bin/zsh","login":true}]}
        """
        let tree = try JSONDecoder().decode(Tree.self, from: Data(json.utf8))
        XCTAssertEqual(tree.groups.first?.isWorkspace, true)
        XCTAssertEqual(tree.sessions.first?.isRunning, true)
        XCTAssertEqual(tree.sessions.first?.displayTitle, "zsh")
        let audit = try JSONDecoder().decode(AuditEvent.self, from: Data(#"{"id":1,"ts":2,"kind":"device.revoked","deviceId":"d","detail":{"n":3,"via":"ngrok"}}"#.utf8))
        XCTAssertEqual(audit.detail["n"], "3")
        XCTAssertEqual(audit.detail["via"], "ngrok")
    }
}

final class AISnapshotTests: XCTestCase {
    private func ev(_ obj: [String: Any]) -> Data {
        try! JSONSerialization.data(withJSONObject: obj)
    }

    func testAppliesEventsInOrderAndStreams() throws {
        var s = AISnapshot(session: "s1")
        XCTAssertEqual(s.apply(event: "agent.item", data: ev(["session": "s1", "seq": 1,
            "item": ["id": "u", "kind": "user", "ts": 1, "run": 1, "text": "hi"]])), .applied)
        XCTAssertEqual(s.apply(event: "agent.started", data: ev(["session": "s1", "seq": 2, "run": 1, "provider": "mock", "model": "m"])), .applied)
        _ = s.apply(event: "agent.message.delta", data: ev(["session": "s1", "seq": 3, "itemId": "a", "delta": "Hel"]))
        _ = s.apply(event: "agent.message.delta", data: ev(["session": "s1", "seq": 4, "itemId": "a", "delta": "lo"]))
        XCTAssertEqual(s.items.map { $0.text }, ["hi", "Hello"])
        XCTAssertTrue(s.busy)
        XCTAssertEqual(s.provider, "mock")
        _ = s.apply(event: "agent.idle", data: ev(["session": "s1", "seq": 5, "run": 1]))
        XCTAssertFalse(s.busy)
        XCTAssertEqual(s.seq, 5)
    }

    func testDuplicatesAndGaps() {
        var s = AISnapshot(session: "s1")
        s.seq = 5
        XCTAssertEqual(s.apply(event: "agent.state", data: ev(["session": "s1", "seq": 5, "state": "planning"])), .ignored)
        XCTAssertEqual(s.apply(event: "agent.state", data: ev(["session": "s1", "seq": 7, "state": "planning"])), .resync)
        XCTAssertEqual(s.apply(event: "agent.state", data: ev(["session": "s2", "seq": 6, "state": "planning"])), .ignored)
        XCTAssertEqual(s.apply(event: "session.updated", data: ev(["session": "s1", "seq": 6])), .ignored)
        XCTAssertEqual(s.apply(event: "agent.state", data: ev(["session": "s1", "seq": 6, "state": "planning"])), .applied)
        XCTAssertEqual(s.state, "planning")
    }

    func testCommandLiveOutputAndQuestion() throws {
        var s = AISnapshot(session: "s")
        let cmd: [String: Any] = ["id": "c", "kind": "command", "ts": 1, "run": 1,
            "command": ["command": "make", "phase": "change", "risk": "medium", "context": ["kind": "local"], "status": "running"]]
        _ = s.apply(event: "command.started", data: ev(["session": "s", "seq": 1, "item": cmd]))
        _ = s.apply(event: "command.output", data: ev(["session": "s", "seq": 2, "itemId": "c", "output": "building", "bytes": 8]))
        XCTAssertEqual(s.items[0].command?.liveOutput, "building")
        var done = cmd
        done["command"] = ["command": "make", "phase": "change", "risk": "medium", "context": ["kind": "local"],
                           "status": "done", "exitCode": 0, "output": "ok"]
        _ = s.apply(event: "command.completed", data: ev(["session": "s", "seq": 3, "item": done]))
        XCTAssertNil(s.items[0].command?.liveOutput)
        XCTAssertEqual(s.items[0].command?.exitCode, 0)

        _ = s.apply(event: "agent.question.requested", data: ev(["session": "s", "seq": 4, "item": [
            "id": "q", "kind": "question", "ts": 2, "run": 1,
            "question": ["question": "Port?", "mode": "single", "options": [["id": "a", "label": "80"]], "allowCustom": true, "status": "open"]]]))
        XCTAssertEqual(s.needsUser?.id, "q")

        let reset: [String: Any] = ["session": "s", "seq": 3, "state": "idle", "busy": false, "run": 0, "mode": "smart",
                                    "provider": "", "model": "", "override": [:] as [String: Any], "items": [] as [Any],
                                    "usage": ["inputTokens": 0, "outputTokens": 0]]
        XCTAssertEqual(s.apply(event: "agent.reset", data: ev(["session": "s", "seq": 5, "snapshot": reset])), .applied)
        XCTAssertTrue(s.items.isEmpty)
        XCTAssertEqual(s.seq, 5)
    }
}
