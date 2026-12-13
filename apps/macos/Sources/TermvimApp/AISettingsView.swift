import AppKit
import SwiftUI
import TermvimKit

/// Settings ▸ AI: the assistant, providers and privacy.
struct AISettingsPane: View {
    @ObservedObject private var ai = AIStore.shared
    @AppStorage(Prefs.aiShortcutKey) private var shortcut = Prefs.AIShortcut.cmdI
    @State private var confirmClear = false

    private var settings: AISettingsValue { AISettingsValue(ai.status?.settings ?? AISettings()) }

    var body: some View {
        Form {
            Section {
                Toggle("Enable the assistant", isOn: bind(\.enabled))
                Picker("Show or hide with", selection: $shortcut) {
                    ForEach(Prefs.AIShortcut.allCases) { Text($0.label).tag($0) }
                }
                Picker("Approvals", selection: bind(\.mode)) {
                    Text("Ask before every command").tag("ask")
                    Text("Smart: run read-only commands, ask for the rest").tag("smart")
                    Text("Auto: ask only for high-risk commands").tag("auto")
                }
                .pickerStyle(.radioGroup)
                Text("High-risk commands (deleting files, sudo, changing system settings, anything touching secrets) always ask, in every mode, and only this Mac can approve them. Approval is a policy, not a sandbox: an approved command runs with your permissions.")
                    .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            } header: { Text("Assistant") }

            Section {
                Picker("Default provider", selection: bind(\.provider)) {
                    Text("First connected").tag("")
                    ForEach(ai.status?.providers?.filter { $0.id != "mock" } ?? []) { p in
                        Text(p.name).tag(p.id).disabled(!p.connected)
                    }
                }
                ProviderRow(id: "anthropic", kind: .apiKey(placeholder: "sk-ant-…", link: "https://console.anthropic.com/settings/keys"))
                ProviderRow(id: "openai", kind: .apiKey(placeholder: "sk-…", link: "https://platform.openai.com/api-keys"))
                ProviderRow(id: "chatgpt", kind: .signIn)
                Picker("Reasoning effort (Claude)", selection: bind(\.effort)) {
                    ForEach(["low", "medium", "high", "xhigh", "max"], id: \.self) { Text($0.capitalized).tag($0) }
                }
                Text("Keys and sign-ins are kept in your login Keychain and used only by this Mac's terminal core. They are never sent to paired devices or included in conversations or logs.")
                    .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            } header: { Text("Providers") }

            Section {
                Picker("Keep conversations", selection: bind(\.retentionDays)) {
                    Text("Until Termvim quits").tag(0)
                    Text("7 days").tag(7)
                    Text("30 days").tag(30)
                    Text("90 days").tag(90)
                }
                Button("Clear All Conversations…", role: .destructive) { confirmClear = true }
                Text("Conversations are stored on this Mac with secrets masked. The provider receives your messages, the commands the assistant runs and their output (secrets masked, at most 12 KB each), the current folder and the shell. Environment variables, scrollback and other tabs are not sent unless the assistant runs a command that prints them, and commands that read secrets need your approval.")
                    .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                Text("Paired devices get no AI access unless you allow it for each device in Remote Access.")
                    .font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            } header: { Text("Privacy") }
        }
        .formStyle(.grouped)
        .task { await ai.refreshStatus() }
        .confirmationDialog("Clear all AI conversations?", isPresented: $confirmClear) {
            Button("Clear", role: .destructive) { ai.clearHistory() }
        } message: {
            Text("This removes every stored conversation. It cannot be undone.")
        }
    }

    private func bind<T>(_ kp: WritableKeyPath<AISettingsValue, T>) -> Binding<T> {
        Binding(get: { settings[keyPath: kp] }, set: { v in
            var s = settings
            s[keyPath: kp] = v
            ai.putSettings(s.value)
        })
    }
}

/// Non-optional view of the settings for bindings.
private struct AISettingsValue {
    var value: AISettings
    init(_ v: AISettings) { value = v }
    var enabled: Bool { get { value.enabled } set { value.enabled = newValue } }
    var mode: String { get { value.mode } set { value.mode = newValue } }
    var provider: String { get { value.provider ?? "" } set { value.provider = newValue } }
    var effort: String { get { value.effort ?? "high" } set { value.effort = newValue } }
    var retentionDays: Int { get { value.retentionDays } set { value.retentionDays = newValue } }
}

private struct ProviderRow: View {
    enum Kind { case apiKey(placeholder: String, link: String), signIn }
    let id: String
    let kind: Kind
    @ObservedObject private var ai = AIStore.shared
    @State private var editing = false
    @State private var key = ""
    @State private var busy = false
    @State private var message: String?

    private var p: AIProviderStatus? { ai.provider(id) }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                VStack(alignment: .leading, spacing: 2) {
                    Text(p?.name ?? id).font(.body.weight(.medium))
                    Text(p?.billing ?? "").font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                }
                Spacer()
                status
            }
            if p?.connected == true {
                HStack {
                    if let models = ai.models[id], !models.isEmpty {
                        Picker("Model", selection: Binding(get: { ai.status?.settings?.models?[id] ?? "" }, set: { setModel($0) })) {
                            Text(id == "anthropic" ? "Default (claude-opus-5-5)" : "Choose…").tag("")
                            ForEach(models) { m in Text(m.name.isEmpty ? m.id : m.name).tag(m.id) }
                        }
                        .frame(maxWidth: 300)
                    } else if let m = p?.model, !m.isEmpty {
                        Text("Model: \(m)").font(.caption).foregroundStyle(.secondary)
                    }
                    Spacer()
                    Button("Test") { run { message = await ai.test(id) } }
                    Button(isSignIn ? "Sign Out" : "Remove Key", role: .destructive) { run { await ai.disconnect(id); message = nil } }
                }
                .controlSize(.small)
            } else if isSignIn {
                HStack {
                    Button("Continue with ChatGPT") {
                        run {
                            do { try await ai.signInChatGPT(); message = "Finish signing in in your browser." } catch { message = error.localizedDescription }
                        }
                    }
                    if ai.signingIn { ProgressView().controlSize(.small) }
                }
                .controlSize(.small)
            } else if editing {
                HStack {
                    SecureField("API key", text: $key, prompt: Text(placeholder)).textFieldStyle(.roundedBorder)
                        .onSubmit(save)
                    Button("Save", action: save).disabled(key.isEmpty)
                    Button("Cancel") { editing = false; key = "" }
                }
                .controlSize(.small)
            } else {
                HStack {
                    Button("Add API Key…") { editing = true }
                    if let u = URL(string: link) { Link("Get a key", destination: u).font(.caption) }
                }
                .controlSize(.small)
            }
            if p?.connected == true, id != "anthropic", (p?.model ?? "").isEmpty {
                Text("Choose a model to use this provider.").font(.caption).foregroundStyle(.orange)
            }
            if let m = message ?? p?.error { Text(m).font(.caption).foregroundStyle(.secondary) }
        }
        .padding(.vertical, 2)
        .task(id: p?.connected) { if p?.connected == true, ai.models[id] == nil { await ai.loadModels(id) } }
    }

    private var isSignIn: Bool { if case .signIn = kind { return true } else { return false } }
    private var placeholder: String { if case let .apiKey(p, _) = kind { return p } else { return "" } }
    private var link: String { if case let .apiKey(_, l) = kind { return l } else { return "" } }

    @ViewBuilder private var status: some View {
        if busy {
            ProgressView().controlSize(.small)
        } else if p?.connected == true {
            Label(p?.account ?? "Connected", systemImage: "checkmark.circle.fill").foregroundStyle(.green).font(.caption)
        } else {
            Text("Not connected").font(.caption).foregroundStyle(.secondary)
        }
    }

    private func run(_ f: @escaping () async -> Void) {
        busy = true
        Task { await f(); busy = false }
    }

    private func save() {
        let k = key
        run {
            do {
                try await ai.saveKey(id, k)
                key = ""
                editing = false
                message = await ai.test(id)
            } catch {
                message = error.localizedDescription
            }
        }
    }

    private func setModel(_ m: String) {
        var s = ai.status?.settings ?? AISettings()
        var models = s.models ?? [:]
        models[id] = m.isEmpty ? nil : m
        s.models = models
        ai.putSettings(s)
    }
}
