import Foundation

// AI assistant types and event handling; see docs/protocol.md §2.4.
// Mirrors core/internal/agent (conversation.go, agent.go).

public struct AIContext: Codable, Hashable, Sendable {
    public var kind: String
    public var program: String?
}

public struct AICommand: Codable, Hashable, Sendable {
    public var command: String
    public var purpose: String?
    public var phase: String
    public var risk: String
    public var sensitive: Bool?
    public var remote: Bool?
    public var reasons: [String]?
    public var context: AIContext
    public var cwd: String?
    public var status: String
    public var approvedBy: String?
    public var exitCode: Int?
    public var durationMs: Int64?
    public var output: String?
    public var truncated: Bool?
    public var redactions: Int?
    public var interrupted: Bool?
    public var cwdAfter: String?
    public var error: String?
    public var timeoutSec: Int?
    /// Live tail while running, from `command.output`; never sent in items.
    public var liveOutput: String?

    public var isRunning: Bool { status == "running" }
}

public struct AIOption: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    public var label: String
    public var description: String?
}

public struct AIAnswer: Codable, Hashable, Sendable {
    public var choices: [String]?
    public var text: String?
    public var by: String?
}

public struct AIQuestion: Codable, Hashable, Sendable {
    public var question: String
    public var mode: String // single | multiple | text
    public var options: [AIOption]?
    public var recommended: String?
    public var allowCustom: Bool
    public var status: String
    public var answer: AIAnswer?

    public var isOpen: Bool { status == "open" }
}

public struct AIApproval: Codable, Hashable, Sendable {
    public var commandItem: String?
    public var action: String
    public var reason: String?
    public var risk: String
    public var sensitive: Bool?
    public var allowConversation: Bool
    public var desktopOnly: Bool
    public var status: String
    public var decision: String?
    public var by: String?
    public var expiresAt: Int64

    public var isOpen: Bool { status == "open" }
}

public struct AIPlanStep: Codable, Hashable, Sendable {
    public var title: String
    public var status: String
}

public struct AICheck: Codable, Hashable, Sendable {
    public var description: String
    public var commandId: String?
    public var passed: Bool
    public var evidence: String?
    public var valid: Bool
}

public struct AIResult: Codable, Hashable, Sendable {
    public var outcome: String
    public var claimed: String?
    public var summary: String
    public var checks: [AICheck]?
    public var downgraded: String?
}

public struct AIItem: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    public var kind: String
    public var ts: Int64
    public var run: Int
    public var text: String?
    public var streaming: Bool?
    public var command: AICommand?
    public var question: AIQuestion?
    public var approval: AIApproval?
    public var plan: [AIPlanStep]?
    public var result: AIResult?

    public init(id: String, kind: String, ts: Int64, run: Int, text: String? = nil, streaming: Bool? = nil) {
        self.id = id
        self.kind = kind
        self.ts = ts
        self.run = run
        self.text = text
        self.streaming = streaming
    }
}

public struct AIUsage: Codable, Hashable, Sendable {
    public var inputTokens: Int64
    public var outputTokens: Int64
    public var cachedTokens: Int64?
}

public struct AIOverride: Codable, Hashable, Sendable {
    public var mode: String?
    public var provider: String?
    public var model: String?

    public init(mode: String? = nil, provider: String? = nil, model: String? = nil) {
        self.mode = mode
        self.provider = provider
        self.model = model
    }
}

/// One terminal session's AI conversation, as kept by a client.
public struct AISnapshot: Codable, Hashable, Sendable {
    public var session: String
    public var seq: UInt64
    public var state: String
    public var busy: Bool
    public var run: Int
    public var mode: String
    public var provider: String
    public var model: String
    public var override: AIOverride?
    public var items: [AIItem]
    public var usage: AIUsage?

    public init(session: String) {
        self.session = session
        seq = 0
        state = "idle"
        busy = false
        run = 0
        mode = "smart"
        provider = ""
        model = ""
        items = []
    }

    /// The first open question or approval, which needs the user.
    public var needsUser: AIItem? {
        items.first { ($0.question?.isOpen ?? false) || ($0.approval?.isOpen ?? false) }
    }

    public enum ApplyResult: Equatable, Sendable {
        case applied
        case ignored // duplicate, other session or not an AI event
        case resync  // a gap: fetch ai.get again
    }

    struct Event: Decodable {
        var session: String?
        var seq: UInt64?
        var state: String?
        var run: Int?
        var provider: String?
        var model: String?
        var mode: String?
        var item: AIItem?
        var itemId: String?
        var delta: String?
        var output: String?
        var usage: AIUsage?
        var override: AIOverride?
        var snapshot: AISnapshot?
    }

    static let itemEvents: Set<String> = [
        "agent.item", "agent.plan.updated", "agent.question.requested", "agent.approval.requested",
        "command.started", "command.completed", "agent.verification.updated",
    ]

    /// Applies one AI event. Events are numbered per conversation: duplicates
    /// are ignored and a gap asks for a fresh `ai.get`.
    public mutating func apply(event name: String, data: Data?) -> ApplyResult {
        guard name.hasPrefix("agent.") || name.hasPrefix("command."),
              let data, let ev = try? JSONDecoder().decode(Event.self, from: data),
              ev.session == session, let seq = ev.seq else { return .ignored }
        if seq <= self.seq { return .ignored }
        if seq != self.seq + 1 { return .resync }
        self.seq = seq
        if Self.itemEvents.contains(name), let item = ev.item {
            upsert(item)
            return .applied
        }
        switch name {
        case "agent.message.delta":
            guard let id = ev.itemId else { break }
            if let i = items.firstIndex(where: { $0.id == id }) {
                items[i].text = (items[i].text ?? "") + (ev.delta ?? "")
                items[i].streaming = true
            } else {
                items.append(AIItem(id: id, kind: "assistant", ts: Int64(Date().timeIntervalSince1970 * 1000),
                                    run: run, text: ev.delta ?? "", streaming: true))
            }
        case "command.output":
            if let id = ev.itemId, let i = items.firstIndex(where: { $0.id == id }), items[i].command != nil {
                items[i].command?.liveOutput = ev.output ?? ""
            }
        case "agent.state":
            if let s = ev.state { state = s }
        case "agent.started":
            busy = true
            if let r = ev.run { run = r }
            if let p = ev.provider { provider = p }
            if let m = ev.model { model = m }
        case "agent.idle":
            busy = false
        case "agent.usage":
            usage = ev.usage
        case "agent.configured":
            override = ev.override
            if let m = ev.mode { mode = m }
            if let p = ev.provider { provider = p }
            if let m = ev.model { model = m }
        case "agent.reset":
            if var s = ev.snapshot {
                s.seq = seq
                self = s
            }
        default:
            break
        }
        return .applied
    }

    private mutating func upsert(_ item: AIItem) {
        guard let i = items.firstIndex(where: { $0.id == item.id }) else {
            items.append(item)
            return
        }
        var next = item
        // A running command keeps its live tail until it completes.
        if next.command?.isRunning == true, next.command?.liveOutput == nil {
            next.command?.liveOutput = items[i].command?.liveOutput
        }
        items[i] = next
    }
}

public struct AIProviderStatus: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    public var name: String
    public var connected: Bool
    public var billing: String
    public var model: String?
    public var error: String?
    public var account: String?
    public var plan: String?
}

public struct AISettings: Codable, Hashable, Sendable {
    public var enabled: Bool
    public var provider: String?
    public var models: [String: String]?
    public var mode: String
    public var effort: String?
    public var retentionDays: Int

    public init(enabled: Bool = true, provider: String? = nil, models: [String: String]? = nil,
                mode: String = "smart", effort: String? = "high", retentionDays: Int = 30) {
        self.enabled = enabled
        self.provider = provider
        self.models = models
        self.mode = mode
        self.effort = effort
        self.retentionDays = retentionDays
    }
}

/// `ai.status` for the desktop.
public struct AIStatus: Codable, Hashable, Sendable {
    public var enabled: Bool
    public var provider: String
    public var model: String
    public var mode: String
    public var providers: [AIProviderStatus]?
    public var settings: AISettings?

    public var isReady: Bool { enabled && !provider.isEmpty }
}

public struct AIModel: Codable, Hashable, Sendable, Identifiable {
    public var id: String
    public var name: String
}
