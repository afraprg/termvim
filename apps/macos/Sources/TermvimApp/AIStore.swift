import AppKit
import SwiftUI
import TermvimKit

/// The desktop side of the AI assistant: provider status, the conversations
/// shown in panels, and credentials. Provider credentials live in the
/// Keychain and are handed to the core (which keeps them in memory only) when
/// it starts; they never reach web clients, logs or the conversation.
@MainActor
final class AIStore: ObservableObject {
    static let shared = AIStore()

    @Published var status: AIStatus?
    /// Conversations by terminal session id, for sessions with a panel open.
    @Published var conversations: [String: AISnapshot] = [:]
    @Published var models: [String: [AIModel]] = [:]
    @Published var signingIn = false

    private var app: AppModel { AppModel.shared }
    private var keychain: KeychainStore { app.keychain }
    /// A run with the scripted mock provider (tests, screenshots) never reads,
    /// writes or deletes the real saved keys, so it cannot bill an account or
    /// remove a key by accident.
    private let usesKeychain = ProcessInfo.processInfo.environment["TERMVIM_AI_MOCK_SCRIPT"] == nil
    private var loading: Set<String> = []

    static let providerKeys: [String: KeychainStore.Key] = [
        "anthropic": .anthropicAPIKey, "openai": .openAIAPIKey, "chatgpt": .chatGPT,
    ]

    // MARK: - lifecycle

    /// Called once the core connection is up: hands stored credentials to
    /// the core and loads the status.
    func connected() async {
        for (provider, key) in Self.providerKeys where usesKeychain {
            guard let secret = keychain.get(key), !secret.isEmpty else { continue }
            do {
                try await app.call("ai.credentials.set", ["provider": provider, "secret": secret])
            } catch {
                // A stored ChatGPT sign-in that no longer works is dropped.
                if provider == "chatgpt" { keychain.delete(key) }
            }
        }
        await refreshStatus()
        for id in conversations.keys { await load(id, force: true) }
    }

    func refreshStatus() async {
        status = try? await app.call("ai.status", as: AIStatus.self)
    }

    // MARK: - events

    func handle(_ name: String, _ data: Data?) {
        switch name {
        case "ai.status":
            if let data, let st = try? JSONDecoder().decode(AIStatus.self, from: data) {
                status = st
                if signingIn, st.providers?.first(where: { $0.id == "chatgpt" })?.connected == true {
                    signingIn = false
                    NSApp.activate(ignoringOtherApps: true)
                }
            }
        case "ai.credentials.updated":
            // The ChatGPT sign-in record after sign-in, refresh or sign-out.
            struct U: Decodable { var provider: String; var secret: String }
            guard let data, let u = try? JSONDecoder().decode(U.self, from: data),
                  usesKeychain, let key = Self.providerKeys[u.provider] else { return }
            if u.secret.isEmpty { keychain.delete(key) } else { try? keychain.set(key, u.secret) }
        default:
            guard let id = sessionID(data), var s = conversations[id] else { return }
            switch s.apply(event: name, data: data) {
            case .applied:
                conversations[id] = s
                if name == "agent.approval.requested" || name == "agent.question.requested" { attention(id) }
            case .resync:
                Task { await load(id, force: true) }
            case .ignored:
                break
            }
        }
    }

    private func sessionID(_ data: Data?) -> String? {
        struct S: Decodable { var session: String? }
        guard let data else { return nil }
        return (try? JSONDecoder().decode(S.self, from: data))?.session
    }

    private func attention(_ id: String) {
        if !NSApp.isActive {
            NSApp.requestUserAttention(.informationalRequest)
            app.notify(title: "Termvim AI needs you", body: "The assistant is waiting for your answer or approval.")
        }
    }

    // MARK: - conversations

    func load(_ session: String, force: Bool = false) async {
        guard force || conversations[session] == nil, !loading.contains(session) else { return }
        loading.insert(session)
        defer { loading.remove(session) }
        if let s = try? await app.call("ai.get", ["session": session], as: AISnapshot.self) {
            conversations[session] = s
        } else if conversations[session] == nil {
            conversations[session] = AISnapshot(session: session)
        }
    }

    func send(_ session: String, _ text: String) {
        app.perform("AI") { try await self.app.call("ai.send", ["session": session, "text": text]) }
    }

    func cancel(_ session: String) {
        app.perform("Stop") { try await self.app.call("ai.cancel", ["session": session]) }
    }

    func reset(_ session: String) {
        app.perform("New conversation") { try await self.app.call("ai.reset", ["session": session]) }
    }

    func answer(_ session: String, item: String, choices: [String] = [], text: String = "", dismiss: Bool = false) {
        app.perform("Answer") {
            try await self.app.call("ai.answer", ["session": session, "itemId": item, "choices": choices,
                                                  "text": text, "dismiss": dismiss])
        }
    }

    func approve(_ session: String, item: String, decision: String) {
        app.perform("Approval") {
            try await self.app.call("ai.approve", ["session": session, "itemId": item, "decision": decision])
        }
    }

    func configure(_ session: String, mode: String? = nil, provider: String? = nil, model: String? = nil) {
        var d: [String: Any] = ["session": session]
        let cur = conversations[session]?.override
        d["mode"] = mode ?? cur?.mode ?? ""
        d["provider"] = provider ?? cur?.provider ?? ""
        d["model"] = model ?? (provider != nil ? "" : cur?.model ?? "")
        app.perform("AI settings") {
            let s = try await self.app.call("ai.configure", d, as: AISnapshot.self)
            if var c = self.conversations[session], c.seq <= s.seq { c = s; self.conversations[session] = c }
        }
    }

    // MARK: - providers

    func provider(_ id: String) -> AIProviderStatus? { status?.providers?.first { $0.id == id } }

    func saveKey(_ provider: String, _ secret: String) async throws {
        let s = secret.trimmingCharacters(in: .whitespacesAndNewlines)
        guard let key = Self.providerKeys[provider], !s.isEmpty else { return }
        _ = try await app.call("ai.credentials.set", ["provider": provider, "secret": s])
        if usesKeychain { try keychain.set(key, s) }
        await refreshStatus()
    }

    func disconnect(_ provider: String) async {
        _ = try? await app.call("ai.credentials.remove", ["provider": provider])
        if usesKeychain, let key = Self.providerKeys[provider] { keychain.delete(key) }
        models[provider] = nil
        await refreshStatus()
    }

    func test(_ provider: String) async -> String {
        do {
            _ = try await app.call("ai.provider.test", ["provider": provider])
            await loadModels(provider)
            return "Connected"
        } catch {
            return error.localizedDescription
        }
    }

    func loadModels(_ provider: String) async {
        if let m = try? await app.call("ai.models", ["provider": provider], as: [AIModel].self) { models[provider] = m }
    }

    func signInChatGPT() async throws {
        struct R: Decodable { var url: String }
        let r = try await app.call("ai.chatgpt.signin", as: R.self)
        guard let u = URL(string: r.url), u.scheme == "https" else {
            throw CoreError(code: "internal", message: "Unexpected sign-in address")
        }
        signingIn = true
        NSWorkspace.shared.open(u)
    }

    func putSettings(_ s: AISettings) {
        var d: [String: Any] = ["enabled": s.enabled, "mode": s.mode, "retentionDays": s.retentionDays,
                                "effort": s.effort ?? "high", "models": s.models ?? [:]]
        d["provider"] = s.provider ?? ""
        app.perform("AI settings") {
            try await self.app.call("ai.settings.put", d)
            await self.refreshStatus()
        }
    }

    func clearHistory() {
        app.perform("Clear AI history") {
            try await self.app.call("ai.history.clear")
            for id in self.conversations.keys { await self.load(id, force: true) }
        }
    }
}
