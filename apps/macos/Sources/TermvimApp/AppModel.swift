import AppKit
import SwiftUI
import TermvimKit
import UserNotifications

/// App-wide state: the core connection, the workspace tree, remote access
/// and pairing. Everything here runs on the main actor; IPC callbacks hop
/// over from the connection's reader thread.
@MainActor
final class AppModel: ObservableObject {
    static let shared = AppModel()

    enum Phase: Equatable {
        case starting
        case ready
        case failed(String)
    }

    @Published var phase: Phase = .starting
    @Published var groups: [GroupInfo] = []
    @Published var sessions: [String: SessionInfo] = [:]
    @Published var profiles: [ProfileInfo] = []
    @Published var coreSettings: [String: JSONValue] = [:]
    @Published var remote: RemoteStatus?
    @Published var pairingRequests: [PairingRequest] = []
    @Published var devices: [DeviceInfo] = []
    @Published var ticket: PairingTicket?
    @Published var availability: [TunnelAvailability] = []
    @Published var toast: String?
    /// Sessions that finished a command while out of sight, with its exit
    /// code: the sidebar's "done" and "failed" marks. Cleared once shown.
    @Published var unseenFinished: [String: Int] = [:]

    /// When each running session was first seen running.
    private var runningSince: [String: Date] = [:]
    /// Sessions ended with Terminate: their panes stay and offer a restart.
    private var terminating: Set<String> = []

    private(set) var conn: CoreConnection?
    private var core: CoreProcess?
    let router = ChannelRouter()
    let keychain = KeychainStore()
    private var treeRefresh: Task<Void, Never>?
    private var started = false

    // MARK: - startup

    func start() {
        guard !started else { return }
        started = true
        phase = .starting
        Task { await connect() }
    }

    func restartCore() {
        conn?.close()
        conn = nil
        core?.stop()
        core = nil
        started = false
        start()
    }

    private func connect() async {
        guard let exe = CoreProcess.locateExecutable() else {
            phase = .failed("The terminal core (termvimd) was not found. Build it with scripts/build.sh.")
            return
        }
        let dataDir = ProcessInfo.processInfo.environment["TERMVIM_DATA_DIR"].map { URL(fileURLWithPath: $0) }
            ?? CoreProcess.defaultDataDir
        let proc = CoreProcess(executable: exe, dataDir: dataDir, webRoot: CoreProcess.locateWebRoot())
        proc.onExit = { status in
            Task { @MainActor in
                AppModel.shared.coreExited(status)
            }
        }
        do {
            LaunchClock.mark("starting core")
            let ep = try await Task.detached { try proc.start() }.value
            LaunchClock.mark("core ready")
            core = proc
            let c = try CoreConnection.connect(socketPath: ep.socketPath)
            let router = self.router
            c.start(
                onEvent: { name, data in
                    // control/detached are routed straight to terminals.
                    if router.handleEvent(name, data) { return }
                    Task { @MainActor in AppModel.shared.handleEvent(name, data) }
                },
                onFrame: { router.deliver($0) },
                onClose: { _ in Task { @MainActor in AppModel.shared.connectionClosed() } }
            )
            try await c.hello(token: ep.token)
            LaunchClock.mark("connected")
            conn = c
            await refreshTree()
            await refreshSettings()
            await refreshRemote()
            await refreshDevices()
            await AIStore.shared.connected()
            phase = .ready
            LaunchClock.mark("state loaded")
        } catch {
            phase = .failed(error.localizedDescription)
        }
    }

    private func coreExited(_ status: Int32) {
        if phase == .ready {
            phase = .failed("The terminal core stopped unexpectedly (status \(status)). Running sessions were closed.")
        }
    }

    private func connectionClosed() {
        if phase == .ready {
            phase = .failed("Lost connection to the terminal core.")
        }
        conn = nil
    }

    /// Stops the core: closing its stdin asks it to end every session.
    func shutdown() {
        conn?.close()
        core?.stop()
    }

    // MARK: - requests

    @discardableResult
    func call(_ t: String, _ data: [String: Any]? = nil) async throws -> Data? {
        guard let conn else { throw CoreError.closed }
        return try await conn.call(t, data)
    }

    func call<T: Decodable & Sendable>(_ t: String, _ data: [String: Any]? = nil, as: T.Type) async throws -> T {
        guard let conn else { throw CoreError.closed }
        return try await conn.call(t, data, as: T.self)
    }

    /// Runs a request and shows its error, if any, as a toast.
    func perform(_ what: String, _ body: @escaping () async throws -> Void) {
        Task {
            do { try await body() } catch { show("\(what): \(error.localizedDescription)") }
        }
    }

    func show(_ message: String) {
        toast = message
        Task {
            try? await Task.sleep(nanoseconds: 4_000_000_000)
            if toast == message { toast = nil }
        }
    }

    // MARK: - tree

    func refreshTree() async {
        guard let tree = try? await call("tree.get", as: Tree.self) else { return }
        groups = tree.groups.sorted { ($0.sortOrder, $0.name) < ($1.sortOrder, $1.name) }
        sessions = Dictionary(uniqueKeysWithValues: tree.sessions.map { ($0.id, $0) })
        profiles = tree.profiles
        tree.sessions.forEach(noteRunning)
    }

    private func noteRunning(_ s: SessionInfo) {
        if !s.isRunning {
            runningSince.removeValue(forKey: s.id)
        } else if runningSince[s.id] == nil {
            runningSince[s.id] = Date()
        }
    }

    /// A shell ended: its panes close in every window, unless it was
    /// terminated from the app or failed to start.
    private func sessionExited(_ id: String, code: Int) {
        let ranFor = runningSince.removeValue(forKey: id).map { Date().timeIntervalSince($0) } ?? 0
        let terminated = terminating.remove(id) != nil
        sessions[id]?.status = "exited"
        sessions[id]?.exitCode = code
        if !terminated, SessionInfo.exitClosesPane(code: code, ranFor: ranFor) {
            WindowModel.closePanes(ofExited: id)
        }
    }

    private func scheduleTreeRefresh() {
        treeRefresh?.cancel()
        treeRefresh = Task {
            try? await Task.sleep(nanoseconds: 50_000_000)
            guard !Task.isCancelled else { return }
            await refreshTree()
        }
    }

    var workspaces: [GroupInfo] { groups.filter { $0.isWorkspace } }

    // MARK: - finished out of sight

    /// A command that ends while its session is not on screen waits for the
    /// user, as a mark in the sidebar, until they look at it or it runs again.
    private func noteActivity(old: SessionInfo?, new: SessionInfo) {
        if new.status != "running" || new.activity == "busy" {
            markSeen([new.id])
        } else if old?.activity == "busy", new.activity == "idle", !WindowModel.isShowing(session: new.id) {
            unseenFinished[new.id] = new.lastExit ?? 0
        }
    }

    func markSeen<S: Sequence>(_ ids: S) where S.Element == String {
        for id in ids where unseenFinished[id] != nil { unseenFinished.removeValue(forKey: id) }
    }

    /// What a workspace's sessions are doing, for its sidebar and rail rows.
    func summary(ofWorkspace id: String) -> WorkspaceSummary {
        WorkspaceSummary(sessions.values.filter { workspace(of: $0.groupId)?.id == id }, unseen: unseenFinished)
    }

    func children(of groupID: String) -> [GroupInfo] {
        groups.filter { $0.parentId == groupID }
    }

    func sessions(in groupID: String) -> [SessionInfo] {
        sessions.values.filter { $0.groupId == groupID }
            .sorted { ($0.sortOrder, $0.createdAt) < ($1.sortOrder, $1.createdAt) }
    }

    func group(_ id: String) -> GroupInfo? { groups.first { $0.id == id } }

    /// The workspace (top-level group) containing a group.
    func workspace(of groupID: String) -> GroupInfo? {
        var g = group(groupID)
        var depth = 0
        while let cur = g, !cur.isWorkspace, depth < 64 {
            g = group(cur.parentId ?? "")
            depth += 1
        }
        return g
    }

    func createSession(groupID: String?, name: String = "", profileID: String? = nil, cwdFrom: String? = nil,
                       ephemeral: Bool, cols: Int = 100, rows: Int = 30) async throws -> SessionInfo {
        var body: [String: Any] = ["name": name, "ephemeral": ephemeral, "start": true, "cols": cols, "rows": rows]
        if let groupID { body["groupId"] = groupID }
        if let profileID { body["profileId"] = profileID }
        if let cwdFrom { body["cwdFrom"] = cwdFrom }
        let info = try await call("session.create", body, as: SessionInfo.self)
        sessions[info.id] = info
        noteRunning(info)
        return info
    }

    func renameSession(_ id: String, _ name: String) {
        perform("Rename") { try await self.call("session.update", ["id": id, "name": name]) }
    }

    func moveSession(_ id: String, toGroup gid: String) {
        perform("Move") { try await self.call("session.update", ["id": id, "groupId": gid]) }
    }

    func saveSession(_ id: String) {
        perform("Save session") { try await self.call("session.update", ["id": id, "ephemeral": false]) }
    }

    func deleteSession(_ id: String, terminate: Bool) {
        perform("Delete") { try await self.call("session.delete", ["id": id, "terminate": terminate]) }
    }

    func terminateSession(_ id: String) {
        terminating.insert(id)
        perform("Terminate") {
            do { try await self.call("session.terminate", ["id": id]) } catch {
                self.terminating.remove(id)
                throw error
            }
        }
    }

    func foreground(_ id: String) async -> (busy: Bool, name: String) {
        struct FG: Decodable { var busy: Bool; var name: String }
        guard let r = try? await call("session.foreground", ["id": id], as: FG.self) else { return (false, "") }
        return (r.busy, r.name)
    }

    func createGroup(name: String, parent: String?) {
        perform("New group") {
            var body: [String: Any] = ["name": name]
            if let parent { body["parentId"] = parent }
            try await self.call("group.create", body)
        }
    }

    /// Creates a workspace (a top-level group) and returns it.
    func createWorkspace(name: String) async throws -> GroupInfo {
        let g = try await call("group.create", ["name": name], as: GroupInfo.self)
        if !groups.contains(where: { $0.id == g.id }) { groups.append(g) }
        return g
    }

    func renameGroup(_ id: String, _ name: String) {
        perform("Rename group") { try await self.call("group.update", ["id": id, "name": name]) }
    }

    func setGroupCollapsed(_ id: String, _ collapsed: Bool) {
        if let i = groups.firstIndex(where: { $0.id == id }) { groups[i].collapsed = collapsed }
        perform("Update group") { try await self.call("group.update", ["id": id, "collapsed": collapsed]) }
    }

    func moveGroup(_ id: String, toParent parent: String) {
        perform("Move group") { try await self.call("group.update", ["id": id, "parentId": parent]) }
    }

    /// Deletes a group. Returns the number of running sessions when the core
    /// refused because confirmation is needed.
    func deleteGroup(_ id: String, terminate: Bool) async -> Int? {
        do {
            try await call("group.delete", ["id": id, "terminate": terminate])
            return nil
        } catch let e as CoreError where e.code == "conflict" {
            let n = Int(e.message.split(separator: " ").first { Int($0) != nil } ?? "1") ?? 1
            return n
        } catch {
            show("Delete group: \(error.localizedDescription)")
            return nil
        }
    }

    func reorderSessions(group: String, ids: [String]) {
        perform("Reorder") { try await self.call("sessions.reorder", ["groupId": group, "ids": ids]) }
    }

    // MARK: - settings & profiles

    func refreshSettings() async {
        if let s = try? await call("settings.get", as: [String: JSONValue].self) { coreSettings = s }
    }

    func setCoreSetting(_ key: String, _ value: Any?) {
        perform("Save setting") { try await self.call("settings.put", [key: value ?? NSNull()]) }
    }

    func coreString(_ key: String) -> String {
        if case let .string(s)? = coreSettings[key] { return s }
        return ""
    }

    func putProfile(_ p: ProfileInfo) {
        perform("Save profile") {
            var body: [String: Any] = ["id": p.id, "name": p.name, "command": p.command ?? "", "login": p.login ?? true]
            if let a = p.args, !a.isEmpty { body["args"] = a }
            if let e = p.env, !e.isEmpty { body["env"] = e }
            if let c = p.cwd, !c.isEmpty { body["cwd"] = c }
            try await self.call("profile.put", body)
        }
    }

    func deleteProfile(_ id: String) {
        perform("Delete profile") { try await self.call("profile.delete", ["id": id]) }
    }

    // MARK: - remote access

    func refreshRemote() async {
        remote = try? await call("remote.status", as: RemoteStatus.self)
    }

    func refreshDevices() async {
        devices = (try? await call("devices.list", as: [DeviceInfo].self)) ?? devices
        pairingRequests = (try? await call("pairing.pending", as: [PairingRequest].self)) ?? pairingRequests
    }

    func detectTunnels() async {
        availability = (try? await call("tunnel.detect", as: [TunnelAvailability].self)) ?? []
    }

    func enableRemote(_ cfg: TunnelConfig, port: Int) async throws {
        var t: [String: Any] = ["provider": cfg.provider]
        if let v = cfg.authtoken { t["authtoken"] = v }
        if let v = cfg.domain, !v.isEmpty { t["domain"] = v }
        if let v = cfg.mode { t["mode"] = v }
        if let v = cfg.token { t["token"] = v }
        if let v = cfg.hostname, !v.isEmpty { t["hostname"] = v }
        remote = try await call("remote.enable", ["port": port, "tunnel": t], as: RemoteStatus.self)
        // Notifications announce pairing requests and tunnel drops, so ask
        // for them when remote access is first used, not at launch.
        requestNotificationPermissionIfBundled()
    }

    func disableRemote() {
        ticket = nil
        perform("Disable remote access") {
            self.remote = try await self.call("remote.disable", as: RemoteStatus.self)
        }
    }

    func createPairing() async throws {
        ticket = try await call("pairing.create", ["ttlSec": 120], as: PairingTicket.self)
    }

    func cancelPairing() {
        ticket = nil
        perform("Cancel pairing") { try await self.call("pairing.cancel") }
    }

    func approve(_ req: PairingRequest, grant: Grant) {
        perform("Approve") {
            var g: [String: Any] = ["mode": grant.mode, "canCreate": grant.canCreate, "trusted": grant.trusted]
            if let s = grant.sessions, !s.isEmpty { g["sessions"] = s }
            if let d = grant.durationSec { g["durationSec"] = d }
            g["ai"] = grant.ai ?? "none"
            try await self.call("pairing.approve", ["id": req.id, "grant": g])
            self.pairingRequests.removeAll { $0.id == req.id }
            self.ticket = nil
        }
    }

    func deny(_ req: PairingRequest) {
        perform("Deny") {
            try await self.call("pairing.deny", ["id": req.id])
            self.pairingRequests.removeAll { $0.id == req.id }
        }
    }

    func updateDevice(_ d: DeviceInfo, mode: String, sessions: [String]?, canCreate: Bool, ai: String) {
        perform("Update device") {
            var g: [String: Any] = ["mode": mode, "canCreate": canCreate, "trusted": d.trusted, "ai": ai]
            if let s = sessions, !s.isEmpty { g["sessions"] = s }
            try await self.call("device.update", ["id": d.id, "grant": g])
        }
    }

    func revoke(_ d: DeviceInfo) {
        perform("Revoke") { try await self.call("device.revoke", ["id": d.id]) }
    }

    func disconnect(_ d: DeviceInfo) {
        perform("Disconnect") { try await self.call("device.disconnect", ["id": d.id]) }
    }

    func auditEvents() async -> [AuditEvent] {
        (try? await call("audit.list", ["limit": 300], as: [AuditEvent].self)) ?? []
    }

    // MARK: - events

    private func handleEvent(_ name: String, _ data: Data?) {
        let dec = JSONDecoder()
        switch name {
        case "tree.changed":
            scheduleTreeRefresh()
        case "session.updated":
            if let d = data, let info = try? dec.decode(SessionInfo.self, from: d) {
                noteActivity(old: sessions[info.id], new: info)
                noteRunning(info)
                sessions[info.id] = info
            }
        case "session.removed":
            struct R: Decodable { var id: String }
            if let d = data, let r = try? dec.decode(R.self, from: d) {
                sessions.removeValue(forKey: r.id)
                runningSince.removeValue(forKey: r.id)
                terminating.remove(r.id)
                markSeen([r.id])
            }
        case "session.exited":
            struct E: Decodable { var id: String; var exitCode: Int }
            if let d = data, let e = try? dec.decode(E.self, from: d) { sessionExited(e.id, code: e.exitCode) }
            scheduleTreeRefresh()
        case "settings.changed":
            Task { await refreshSettings() }
        case "remote.status":
            if let d = data, let st = try? dec.decode(RemoteStatus.self, from: d) {
                let old = remote
                remote = st
                if old?.tunnel.state == "online" && (st.tunnel.state == "reconnecting" || st.tunnel.state == "error") {
                    notify(title: "Remote access interrupted", body: st.tunnel.error ?? "The tunnel is reconnecting.")
                }
                if !st.enabled { ticket = nil }
            }
        case "pairing.request":
            if let d = data, let req = try? dec.decode(PairingRequest.self, from: d) {
                pairingRequests.removeAll { $0.id == req.id }
                pairingRequests.append(req)
                NSApp.requestUserAttention(.criticalRequest)
                notify(title: "Pairing request", body: "\(req.deviceName) wants to connect. Verify code \(req.code) in Termvim.")
                PairingWindowPresenter.shared.present()
            }
        case "pairing.resolved":
            struct R: Decodable { var id: String }
            if let d = data, let r = try? dec.decode(R.self, from: d) { pairingRequests.removeAll { $0.id == r.id } }
        case "devices.changed":
            Task { await refreshDevices() }
        case "client.connected":
            struct C: Decodable { var deviceName: String? }
            if let d = data, let c = try? dec.decode(C.self, from: d), let n = c.deviceName {
                notify(title: "Device connected", body: "\(n) connected to Termvim.")
            }
        case "error":
            if let d = data, let e = try? dec.decode([String: String].self, from: d) { show(e["message"] ?? "Error") }
        default:
            if name.hasPrefix("agent.") || name.hasPrefix("command.") || name.hasPrefix("ai.") {
                AIStore.shared.handle(name, data)
            }
        }
    }

    // MARK: - notifications

    private var canNotify: Bool { Bundle.main.bundleIdentifier != nil }

    private func requestNotificationPermissionIfBundled() {
        guard canNotify else { return }
        UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound]) { _, _ in }
    }

    func notify(title: String, body: String) {
        guard canNotify, !NSApp.isActive || title == "Pairing request" else { return }
        let c = UNMutableNotificationContent()
        c.title = title
        c.body = body
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: UUID().uuidString, content: c, trigger: nil))
    }
}

/// Routes frames and per-channel events from the reader thread to terminals.
final class ChannelRouter: @unchecked Sendable {
    private let lock = NSLock()
    private var sinks: [UInt32: Weak] = [:]

    private struct Weak { weak var sink: TerminalController? }

    func register(_ ch: UInt32, _ sink: TerminalController) {
        lock.lock(); sinks[ch] = Weak(sink: sink); lock.unlock()
    }

    func unregister(_ ch: UInt32) {
        lock.lock(); sinks.removeValue(forKey: ch); lock.unlock()
    }

    private func sink(_ ch: UInt32) -> TerminalController? {
        lock.lock(); defer { lock.unlock() }
        return sinks[ch]?.sink
    }

    func deliver(_ f: Frame) {
        sink(f.channel)?.receive(f)
    }

    /// Handles channel events; returns true when consumed.
    func handleEvent(_ name: String, _ data: Data?) -> Bool {
        guard name == "control" || name == "detached", let data else { return false }
        struct E: Decodable { var ch: UInt32; var controller: Bool? }
        guard let e = try? JSONDecoder().decode(E.self, from: data), let s = sink(e.ch) else { return true }
        if name == "control" {
            let c = e.controller ?? false
            DispatchQueue.main.async { MainActor.assumeIsolated { s.controlChanged(c) } }
        } else {
            unregister(e.ch)
            DispatchQueue.main.async { MainActor.assumeIsolated { s.detachedByCore() } }
        }
        return true
    }
}
