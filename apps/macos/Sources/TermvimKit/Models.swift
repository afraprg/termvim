import Foundation

// Mirrors core/internal/protocol/types.go. Fields that the core omits when
// empty are optional here.

public struct SessionInfo: Codable, Identifiable, Hashable, Sendable {
    public var id: String
    public var groupId: String
    public var name: String
    public var title: String?
    public var icon: String?
    public var color: String?
    public var profileId: String?
    public var cwd: String?
    public var currentDir: String?
    public var ephemeral: Bool
    public var sortOrder: Int
    public var status: String
    public var exitCode: Int?
    public var pid: Int?
    public var cols: Int?
    public var rows: Int?
    public var clients: Int
    public var remoteClients: Int
    public var createdAt: Int64
    /// What a running session is doing: "busy" (a program has the terminal)
    /// or "idle" (the shell is at its prompt).
    public var activity: String?
    /// The foreground program while busy, e.g. "vim".
    public var program: String?
    /// The command line running now, or the last one run. Reported by the
    /// shell through terminal output: text to show, never to trust or run.
    public var command: String?
    /// Exit code of the last finished command, when idle and known.
    public var lastExit: Int?
    /// Unix ms: when the session became busy or idle.
    public var activitySince: Int64?

    public var isRunning: Bool { status == "running" }
    public var isExited: Bool { status == "exited" }

    /// Whether a pane closes when its shell ends by itself (`exit`, ⌃D).
    /// `exit` passes on the last command's status, so a non-zero code alone
    /// is no failure. A shell that fails right after it started (a broken
    /// profile) keeps its pane, so the error can be read.
    public static func exitClosesPane(code: Int, ranFor seconds: TimeInterval) -> Bool {
        code == 0 || seconds >= 2
    }

    /// The label shown in tabs and the sidebar: the program's title when it
    /// set one, otherwise the session name.
    public var displayTitle: String {
        if let t = title, !t.trimmingCharacters(in: .whitespaces).isEmpty { return t }
        return name
    }

    /// Title for a tab: the program's title without the "user@host:" prefix
    /// most shells put first, so the part that differs between tabs shows.
    public var tabTitle: String { Self.shortTitle(displayTitle) }

    public static func shortTitle(_ t: String) -> String {
        guard let at = t.firstIndex(of: "@"), let colon = t[at...].firstIndex(of: ":") else { return t }
        let user = t[..<at], host = t[t.index(after: at)..<colon]
        guard !user.isEmpty, !host.isEmpty, !user.contains(" "), !host.contains(" ") else { return t }
        let rest = t[t.index(after: colon)...].trimmingCharacters(in: .whitespaces)
        return rest.isEmpty ? t : rest
    }
}

public struct GroupInfo: Codable, Identifiable, Hashable, Sendable {
    public var id: String
    public var parentId: String?
    public var name: String
    public var icon: String?
    public var color: String?
    public var defaultCwd: String?
    public var profileId: String?
    public var sortOrder: Int
    public var collapsed: Bool

    public var isWorkspace: Bool { (parentId ?? "").isEmpty }
}

public struct ProfileInfo: Codable, Identifiable, Hashable, Sendable {
    public var id: String
    public var name: String
    public var command: String?
    public var args: [String]?
    public var env: [String: String]?
    public var cwd: String?
    public var login: Bool?

    public init(id: String, name: String, command: String, args: [String]? = nil,
                env: [String: String]? = nil, cwd: String? = nil, login: Bool = true) {
        self.id = id
        self.name = name
        self.command = command
        self.args = args
        self.env = env
        self.cwd = cwd
        self.login = login
    }
}

public struct Tree: Codable, Sendable {
    public var groups: [GroupInfo]
    public var sessions: [SessionInfo]
    public var profiles: [ProfileInfo]
}

public struct DeviceInfo: Codable, Identifiable, Hashable, Sendable {
    public var id: String
    public var name: String
    public var userAgent: String
    public var mode: String
    public var sessions: [String]?
    public var canCreate: Bool
    public var trusted: Bool
    public var createdAt: Int64
    public var lastSeenAt: Int64?
    public var expiresAt: Int64?
    public var connected: Int
    /// AI assistant grant: none | view | prompt | approve.
    public var ai: String?

    public var isInteractive: Bool { mode == "interactive" }
}

public struct PairingRequest: Codable, Identifiable, Hashable, Sendable {
    public var id: String
    public var code: String
    public var deviceName: String
    public var userAgent: String
    public var remoteAddr: String
    public var via: String
    public var createdAt: Int64
    public var expiresAt: Int64
}

public struct Grant: Codable, Hashable, Sendable {
    public var mode: String
    public var sessions: [String]?
    public var canCreate: Bool
    public var trusted: Bool
    public var durationSec: Int64?
    /// AI assistant grant (none by default; read-only devices are capped at view).
    public var ai: String?

    public init(mode: String, sessions: [String]? = nil, canCreate: Bool = false,
                trusted: Bool = false, durationSec: Int64? = nil, ai: String? = nil) {
        self.mode = mode
        self.sessions = sessions
        self.canCreate = canCreate
        self.trusted = trusted
        self.durationSec = durationSec
        self.ai = ai
    }
}

public struct TunnelStatus: Codable, Hashable, Sendable {
    public var provider: String
    public var state: String
    public var publicUrl: String?
    public var error: String?
    public var since: Int64
}

public struct RemoteStatus: Codable, Hashable, Sendable {
    public var enabled: Bool
    public var localUrl: String?
    public var tunnel: TunnelStatus
    public var connected: Int

    /// The tunnel has no working public address yet (or has lost it for now).
    /// A pairing link made in this state would only hold the loopback address,
    /// which other devices cannot open.
    public var isConnecting: Bool {
        enabled && tunnel.provider != "none" && (tunnel.state == "starting" || tunnel.state == "reconnecting")
    }
}

public struct TunnelAvailability: Codable, Hashable, Sendable {
    public var provider: String
    public var available: Bool
    public var version: String?
    public var detail: String?
    public var needsSignup: Bool
}

/// Tunnel settings sent with remote.enable. Credentials are read from the
/// Keychain just before the call and never persisted by the core.
public struct TunnelConfig: Codable, Hashable, Sendable {
    public var provider: String
    public var authtoken: String?
    public var domain: String?
    public var mode: String?
    public var token: String?
    public var hostname: String?
    public var port: Int?

    public init(provider: String, authtoken: String? = nil, domain: String? = nil, mode: String? = nil,
                token: String? = nil, hostname: String? = nil, port: Int? = nil) {
        self.provider = provider
        self.authtoken = authtoken
        self.domain = domain
        self.mode = mode
        self.token = token
        self.hostname = hostname
        self.port = port
    }
}

public struct PairingTicket: Codable, Hashable, Sendable {
    /// Public (tunnel) pairing URL; the token is in the fragment.
    public var url: String?
    /// Loopback pairing URL for testing on this Mac.
    public var localUrl: String?
    public var expiresAt: Int64
}

public struct AuditEvent: Decodable, Hashable, Identifiable, Sendable {
    public var id: Int64
    public var ts: Int64
    public var kind: String
    public var deviceId: String?
    /// Metadata only (ids, provider names); never terminal content or secrets.
    public var detail: [String: String]

    enum CodingKeys: String, CodingKey { case id, ts, kind, deviceId, detail }

    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        id = try c.decode(Int64.self, forKey: .id)
        ts = try c.decode(Int64.self, forKey: .ts)
        kind = try c.decode(String.self, forKey: .kind)
        deviceId = try c.decodeIfPresent(String.self, forKey: .deviceId)
        var d: [String: String] = [:]
        if let raw = try c.decodeIfPresent(JSONValue.self, forKey: .detail), case let .object(o) = raw {
            for (k, v) in o { d[k] = v.description }
        }
        detail = d
    }
}

/// A loosely typed JSON value, used where the core sends free-form maps.
public enum JSONValue: Decodable, Hashable, Sendable, CustomStringConvertible {
    case string(String), number(Double), bool(Bool), null
    case array([JSONValue]), object([String: JSONValue])

    public init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()
        if c.decodeNil() { self = .null }
        else if let b = try? c.decode(Bool.self) { self = .bool(b) }
        else if let n = try? c.decode(Double.self) { self = .number(n) }
        else if let s = try? c.decode(String.self) { self = .string(s) }
        else if let a = try? c.decode([JSONValue].self) { self = .array(a) }
        else { self = .object(try c.decode([String: JSONValue].self)) }
    }

    public var description: String {
        switch self {
        case let .string(s): return s
        case let .number(n): return n.rounded() == n && abs(n) < 1e15 ? String(Int64(n)) : String(n)
        case let .bool(b): return String(b)
        case .null: return "null"
        case let .array(a): return "[" + a.map(\.description).joined(separator: ", ") + "]"
        case let .object(o): return "{" + o.keys.sorted().map { "\($0): \(o[$0]!.description)" }.joined(separator: ", ") + "}"
        }
    }
}

public struct AttachResult: Codable, Sendable {
    public var ch: UInt32
    public var session: SessionInfo
    public var interactive: Bool
    public var controller: Bool
}

public struct HelloInfo: Codable, Sendable {
    public var `protocol`: Int
    public var version: String
    public var desktop: Bool
}
