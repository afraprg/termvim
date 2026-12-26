import AppKit
import Combine
import CoreImage
import CoreImage.CIFilterBuiltins
import SwiftUI
import TermvimKit

/// Remote access on one page. Off: choose how devices reach this Mac and
/// turn it on. On: devices, pairing and recent activity.
struct RemoteAccessView: View {
    @EnvironmentObject var app: AppModel

    var body: some View {
        VStack(spacing: 0) {
            StatusHeader()
            Divider()
            if app.remote?.enabled == true {
                RemoteOnView()
            } else {
                RemoteSetupView()
            }
        }
        .frame(minWidth: 560, minHeight: 560)
        .onAppear { PairingWindowPresenter.shared.wire(openWindow) }
        .task {
            await app.refreshRemote()
            await app.refreshDevices()
            await app.detectTunnels()
        }
    }

    @Environment(\.openWindow) private var openWindow
}

/// What remote access is doing right now, in words, with its colour and icon.
struct RemoteSummary {
    var title: String
    var detail: String?
    var symbol: String
    var color: Color
    var isError = false

    @MainActor
    init(_ r: RemoteStatus?) {
        guard let r, r.enabled else {
            title = "Remote access is off"
            detail = "Your terminal can only be used on this Mac."
            symbol = "antenna.radiowaves.left.and.right.slash"
            color = .secondary
            return
        }
        symbol = "antenna.radiowaves.left.and.right"
        let p = ActivityLine.providerName(r.tunnel.provider)
        if r.tunnel.provider == "none" {
            title = "On, for this Mac only"
            detail = "Only browsers on this Mac can connect."
            color = .blue
            return
        }
        switch r.tunnel.state {
        case "online":
            title = "On via \(p)"
            detail = nil
            color = .green
        case "starting":
            title = "Connecting to \(p)…"
            color = .orange
        case "reconnecting":
            title = "Reconnecting to \(p)…"
            detail = "Devices cannot connect until the connection is back."
            color = .orange
        case "error":
            title = "The \(p) connection failed"
            detail = r.tunnel.error
            color = .red
            isError = true
        default:
            title = "\(p): \(r.tunnel.state)"
            color = .orange
        }
    }
}

private struct StatusHeader: View {
    @EnvironmentObject var app: AppModel

    var body: some View {
        let s = RemoteSummary(app.remote)
        HStack(alignment: .center, spacing: 14) {
            Image(systemName: s.symbol)
                .font(.system(size: 18, weight: .medium))
                .foregroundStyle(s.color)
                .frame(width: 40, height: 40)
                .background(s.color.opacity(0.15), in: Circle())
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 3) {
                Text(s.title).font(.title3.weight(.semibold)).accessibilityAddTraits(.isHeader)
                if enabled, let url = app.remote?.tunnel.publicUrl ?? (app.remote?.tunnel.provider == "none" ? app.remote?.localUrl : nil) {
                    HStack(spacing: 6) {
                        Text(url).font(.callout.monospaced()).foregroundStyle(.secondary)
                            .lineLimit(1).truncationMode(.middle).textSelection(.enabled)
                        Button { copy(url); app.show("Address copied. New devices need a pairing link.") } label: { Image(systemName: "doc.on.doc") }
                            .buttonStyle(.borderless).help("Copy address, for devices that are already paired")
                            .accessibilityLabel("Copy address")
                    }
                }
                if let d = s.detail, !d.isEmpty {
                    Text(d).font(.callout).foregroundStyle(s.isError ? Color.red : Color.secondary)
                        .fixedSize(horizontal: false, vertical: true).textSelection(.enabled)
                }
            }
            Spacer(minLength: 8)
            if enabled {
                Button("Turn Off") { app.disableRemote() }
                    .controlSize(.large)
                    .help("Disconnects every device and closes the public address")
            }
        }
        .padding(.horizontal, 20).padding(.vertical, 16)
    }

    private var enabled: Bool { app.remote?.enabled == true }
}

func copy(_ s: String) {
    NSPasteboard.general.clearContents()
    NSPasteboard.general.setString(s, forType: .string)
}

/// A titled block of content on a card.
private struct Card<Content: View>: View {
    var padding: CGFloat = 14
    @ViewBuilder var content: Content

    var body: some View {
        content
            .padding(padding)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
            .overlay(RoundedRectangle(cornerRadius: 10).stroke(Color(nsColor: .separatorColor)))
    }
}

private struct SectionTitle: View {
    var text: String
    var body: some View {
        Text(text).font(.headline).accessibilityAddTraits(.isHeader)
    }
}

// MARK: - setup (remote access off)

private struct RemoteSetupView: View {
    @EnvironmentObject var app: AppModel
    @AppStorage("remote.provider") private var provider = "ngrok"
    @AppStorage("remote.port") private var port = 7681
    @AppStorage("remote.ngrokDomain") private var ngrokDomain = ""
    @AppStorage("remote.cfMode") private var cfMode = "quick"
    @AppStorage("remote.cfHostname") private var cfHostname = ""
    @State private var secret = ""
    @State private var hasSecret = false
    @State private var busy = false
    @State private var error: String?
    @State private var confirming = false
    @State private var advanced = false

    var body: some View {
        VStack(spacing: 0) {
            ScrollView {
                VStack(alignment: .leading, spacing: 18) {
                    VStack(alignment: .leading, spacing: 10) {
                        Text("Use your terminal sessions from your phone or another computer, in a browser.")
                            .font(.body).fixedSize(horizontal: false, vertical: true)
                        HStack(alignment: .top, spacing: 10) {
                            step(1, "Turn it on", "Choose how devices reach this Mac.")
                            step(2, "Scan a QR code", "It opens Termvim in the device’s browser.")
                            step(3, "Approve here", "Nothing connects until you approve it on this Mac.")
                        }
                    }

                    VStack(alignment: .leading, spacing: 8) {
                        SectionTitle(text: "How devices reach this Mac")
                        ProviderCard(title: "ngrok", symbol: "globe",
                                     subtitle: "A public address through ngrok. Needs a free ngrok account.",
                                     selected: provider == "ngrok", note: note(for: "ngrok")) { provider = "ngrok" } content: {
                            credentialField(label: "ngrok authtoken", help: "Find it at dashboard.ngrok.com → Your Authtoken. It is stored in your login Keychain.")
                            TextField("Reserved domain (optional, e.g. myname.ngrok.app)", text: $ngrokDomain)
                                .textFieldStyle(.roundedBorder)
                        }
                        ProviderCard(title: "Cloudflare Tunnel", symbol: "cloud",
                                     subtitle: "A public address through Cloudflare. Needs cloudflared installed; no account for a temporary address.",
                                     selected: provider == "cloudflare", note: note(for: "cloudflare")) { provider = "cloudflare" } content: {
                            Picker("Address", selection: $cfMode) {
                                Text("Temporary address (random trycloudflare.com name)").tag("quick")
                                Text("Your own domain (needs a tunnel token)").tag("token")
                            }
                            .pickerStyle(.radioGroup)
                            if cfMode == "token" {
                                credentialField(label: "Tunnel token", help: "In the Cloudflare dashboard (Zero Trust → Networks → Tunnels), create a tunnel, route a public hostname to http://127.0.0.1:\(String(port)), and paste its token. Stored in your login Keychain.")
                                TextField("Public hostname (e.g. term.example.com)", text: $cfHostname).textFieldStyle(.roundedBorder)
                            }
                        }
                        ProviderCard(title: "This Mac only", symbol: "desktopcomputer",
                                     subtitle: "No public address. For trying it out in a browser on this Mac.",
                                     selected: provider == "none", note: nil) { provider = "none" } content: {
                            EmptyView()
                        }
                    }

                    protection

                    DisclosureGroup("Advanced", isExpanded: $advanced) {
                        HStack {
                            Text("Local port")
                            TextField("Local port", value: $port, format: .number.grouping(.never))
                                .labelsHidden().frame(width: 80).textFieldStyle(.roundedBorder)
                            Text("The web client listens on 127.0.0.1 only.").font(.caption).foregroundStyle(.secondary)
                            Spacer()
                        }
                        .padding(.top, 6)
                    }
                    .font(.callout)
                }
                .padding(20)
            }
            Divider()
            HStack(spacing: 10) {
                if let error {
                    Label(error, systemImage: "exclamationmark.triangle.fill")
                        .foregroundStyle(.red).font(.callout).lineLimit(3).textSelection(.enabled)
                } else if !canEnable {
                    Text(blockedReason).font(.callout).foregroundStyle(.secondary)
                }
                Spacer()
                if busy { ProgressView().controlSize(.small) }
                Button(busy ? "Turning On…" : "Turn On Remote Access") {
                    if provider == "none" { enable() } else { confirming = true }
                }
                .controlSize(.large)
                .buttonStyle(.borderedProminent)
                .disabled(busy || !canEnable)
            }
            .padding(.horizontal, 20).padding(.vertical, 12)
        }
        .onAppear(perform: loadSecret)
        .onChange(of: provider) { _, _ in loadSecret(); error = nil }
        .onChange(of: cfMode) { _, _ in loadSecret() }
        .confirmationDialog("Turn on remote access?", isPresented: $confirming, titleVisibility: .visible) {
            Button("Turn On") { enable() }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("Your terminal will be reachable through a public \(ActivityLine.providerName(provider)) address. Only devices you approve can use it, but anyone with the address can reach the pairing page.")
        }
    }

    private func step(_ n: Int, _ title: String, _ text: String) -> some View {
        HStack(alignment: .top, spacing: 8) {
            Text("\(n)")
                .font(.caption.weight(.bold))
                .frame(width: 20, height: 20)
                .background(Color.accentColor.opacity(0.18), in: Circle())
                .accessibilityHidden(true)
            VStack(alignment: .leading, spacing: 2) {
                Text(title).font(.callout.weight(.semibold))
                Text(text).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .combine)
        .accessibilityLabel("Step \(n): \(title). \(text)")
    }

    private var protection: some View {
        VStack(alignment: .leading, spacing: 6) {
            Label("Every device needs your approval on this Mac, with a matching code. You can remove a device at any time.",
                  systemImage: "checkmark.shield")
            if provider == "none" {
                Label("Nothing leaves this Mac.", systemImage: "lock")
            } else {
                Label("Not end-to-end encrypted: traffic is encrypted to \(ActivityLine.providerName(provider)) and from there to this Mac, so \(ActivityLine.providerName(provider)) can read your terminal traffic.",
                      systemImage: "eye")
            }
        }
        .font(.callout)
        .foregroundStyle(.secondary)
        .labelStyle(TopAlignedLabel())
        .fixedSize(horizontal: false, vertical: true)
    }

    private var keychainKey: KeychainStore.Key? {
        switch provider {
        case "ngrok": return .ngrokAuthtoken
        case "cloudflare": return cfMode == "token" ? .cloudflareTunnelToken : nil
        default: return nil
        }
    }

    private func loadSecret() {
        secret = ""
        hasSecret = keychainKey.map { app.keychain.has($0) } ?? false
    }

    private var canEnable: Bool {
        if keychainKey != nil { return hasSecret || !secret.isEmpty }
        if provider == "cloudflare", let a = app.availability.first(where: { $0.provider == "cloudflare" }) { return a.available }
        return true
    }

    private var blockedReason: String {
        switch provider {
        case "ngrok": return "Enter your ngrok authtoken to continue."
        case "cloudflare": return cfMode == "token" ? "Enter the tunnel token to continue." : "Install cloudflared to continue."
        default: return ""
        }
    }

    private func note(for p: String) -> ProviderCardNote? {
        guard let a = app.availability.first(where: { $0.provider == p }) else { return nil }
        if a.available {
            return ProviderCardNote(text: a.version.map { "\(a.detail ?? "Ready") (\($0))" } ?? (a.detail ?? "Ready"), ok: true)
        }
        return ProviderCardNote(text: a.detail ?? "Not available", ok: false)
    }

    @ViewBuilder
    private func credentialField(label: String, help: String) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack {
                SecureField(hasSecret ? "\(label) (saved in Keychain)" : label, text: $secret)
                    .textFieldStyle(.roundedBorder)
                    .accessibilityLabel(label)
                if hasSecret {
                    Button("Remove") {
                        if let k = keychainKey { app.keychain.delete(k) }
                        loadSecret()
                    }
                    .help("Delete the saved credential from your Keychain")
                }
            }
            Text(help).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
        }
    }

    private func enable() {
        error = nil
        busy = true
        var cfg = TunnelConfig(provider: provider)
        do {
            if let k = keychainKey {
                if !secret.isEmpty {
                    try app.keychain.set(k, secret.trimmingCharacters(in: .whitespacesAndNewlines))
                    secret = ""
                    hasSecret = true
                }
                guard let v = app.keychain.get(k) else { throw CoreError(code: "keychain", message: "Credential not found in Keychain.") }
                if provider == "ngrok" { cfg.authtoken = v } else { cfg.token = v }
            }
        } catch {
            self.error = error.localizedDescription
            busy = false
            return
        }
        if provider == "ngrok" { cfg.domain = ngrokDomain }
        if provider == "cloudflare" {
            cfg.mode = cfMode
            if cfMode == "token" { cfg.hostname = cfHostname; cfg.port = port }
        }
        Task {
            defer { busy = false }
            do {
                try await app.enableRemote(cfg, port: port)
            } catch {
                self.error = error.localizedDescription
            }
        }
    }
}

private struct TopAlignedLabel: LabelStyle {
    func makeBody(configuration: Configuration) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            configuration.icon.frame(width: 18)
            configuration.title
        }
    }
}

private struct ProviderCardNote {
    var text: String
    var ok: Bool
}

/// One way of reaching this Mac. Selecting it reveals its settings.
private struct ProviderCard<Content: View>: View {
    var title: String
    var symbol: String
    var subtitle: String
    var selected: Bool
    var note: ProviderCardNote?
    var select: () -> Void
    @ViewBuilder var content: Content

    var body: some View {
        VStack(alignment: .leading, spacing: 10) {
            Button(action: select) {
                HStack(alignment: .top, spacing: 10) {
                    Image(systemName: selected ? "largecircle.fill.circle" : "circle")
                        .foregroundStyle(selected ? Color.accentColor : Color.secondary)
                        .font(.system(size: 15))
                    VStack(alignment: .leading, spacing: 2) {
                        HStack(spacing: 6) {
                            Image(systemName: symbol).foregroundStyle(.secondary)
                            Text(title).font(.body.weight(.semibold))
                        }
                        Text(subtitle).font(.callout).foregroundStyle(.secondary)
                            .fixedSize(horizontal: false, vertical: true).multilineTextAlignment(.leading)
                        if let note, selected || !note.ok {
                            Label(note.text, systemImage: note.ok ? "checkmark.circle" : "exclamationmark.circle")
                                .font(.caption).foregroundStyle(note.ok ? Color.secondary : Color.orange)
                        }
                    }
                    Spacer(minLength: 0)
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .accessibilityElement(children: .ignore)
            .accessibilityLabel("\(title). \(subtitle)" + (note.map { " \($0.text)" } ?? ""))
            .accessibilityAddTraits(selected ? [.isButton, .isSelected] : .isButton)
            .accessibilityAction(.default, select)
            if selected {
                VStack(alignment: .leading, spacing: 10) { content }
                    .padding(.leading, 25)
            }
        }
        .padding(12)
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color(nsColor: .controlBackgroundColor), in: RoundedRectangle(cornerRadius: 10))
        .overlay(RoundedRectangle(cornerRadius: 10)
            .stroke(selected ? Color.accentColor : Color(nsColor: .separatorColor), lineWidth: selected ? 1.5 : 1))
    }
}

// MARK: - on: devices, pairing, activity

private struct RemoteOnView: View {
    @EnvironmentObject var app: AppModel
    @State private var now = Date()
    @State private var pairError: String?
    @State private var events: [AuditEvent] = []
    @State private var allActivity = false
    @State private var editing: DeviceInfo?
    @State private var removing: DeviceInfo?
    @Environment(\.openWindow) private var openWindow
    private let timer = Timer.publish(every: 1, on: .main, in: .common).autoconnect()

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 22) {
                if let req = app.pairingRequests.first {
                    // The approval itself is in its own window (it opens by
                    // itself); one place to decide, not two.
                    Card(padding: 12) {
                        HStack(spacing: 10) {
                            Image(systemName: "person.badge.key.fill").foregroundStyle(Color.accentColor)
                                .font(.system(size: 18)).accessibilityHidden(true)
                            VStack(alignment: .leading, spacing: 1) {
                                Text("“\(req.deviceName)” is waiting for your approval").font(.body.weight(.semibold))
                                if app.pairingRequests.count > 1 {
                                    Text("and \(app.pairingRequests.count - 1) more").font(.caption).foregroundStyle(.secondary)
                                }
                            }
                            Spacer()
                            Button("Review…") { openWindow(id: "pairing") }
                                .buttonStyle(.borderedProminent)
                        }
                    }
                }
                if let t = activeTicket {
                    PairingTicketCard(ticket: t, now: now)
                }
                devices
                activity
            }
            .padding(20)
        }
        .onReceive(timer) { now = $0 }
        .task { await reload() }
        .onReceive(app.$devices) { _ in Task { await reload() } }
        .onReceive(app.$remote) { _ in Task { await reload() } }
        .sheet(item: $editing) { d in DeviceEditor(device: d) }
        .confirmationDialog("Remove “\(removing?.name ?? "")”?", isPresented: Binding(get: { removing != nil }, set: { if !$0 { removing = nil } }),
                            titleVisibility: .visible, presenting: removing) { d in
            Button("Remove Device", role: .destructive) { app.revoke(d) }
        } message: { _ in
            Text("It is disconnected now and must be paired again to get access.")
        }
    }

    private var activeTicket: PairingTicket? {
        guard let t = app.ticket, Double(t.expiresAt) > now.timeIntervalSince1970 else { return nil }
        return t
    }

    private func reload() async {
        events = await app.auditEvents().filter { !ActivityLine.isRedundant(kind: $0.kind) }
    }

    private var connecting: Bool { app.remote?.isConnecting == true }

    private func startPairing() {
        Task {
            do { try await app.createPairing(); pairError = nil } catch { pairError = error.localizedDescription }
        }
    }

    // MARK: devices

    private var devices: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                SectionTitle(text: "Devices")
                Spacer()
                if !app.devices.isEmpty && activeTicket == nil {
                    Button("Pair a Device", systemImage: "qrcode", action: startPairing)
                        .disabled(connecting)
                }
            }
            if app.devices.isEmpty {
                Card(padding: 22) {
                    VStack(spacing: 8) {
                        Image(systemName: "iphone.and.arrow.forward").font(.system(size: 28)).foregroundStyle(.secondary)
                            .accessibilityHidden(true)
                        Text("No devices yet").font(.headline)
                        Text("Pair your phone or another computer to use your terminal from it.")
                            .font(.callout).foregroundStyle(.secondary).multilineTextAlignment(.center)
                        if activeTicket == nil {
                            Button("Pair a Device", systemImage: "qrcode", action: startPairing)
                                .buttonStyle(.borderedProminent).controlSize(.large).padding(.top, 4)
                                .disabled(connecting)
                        }
                    }
                    .frame(maxWidth: .infinity)
                }
            } else {
                VStack(spacing: 8) {
                    ForEach(app.devices) { d in
                        DeviceRow(device: d, edit: { editing = d }, remove: { removing = d })
                    }
                }
            }
            if connecting && activeTicket == nil {
                Text("You can pair a device once the public address is ready.").font(.callout).foregroundStyle(.secondary)
            }
            if let pairError {
                Label(pairError, systemImage: "exclamationmark.triangle.fill").foregroundStyle(.red).font(.callout)
            }
        }
    }

    // MARK: activity

    private var activity: some View {
        VStack(alignment: .leading, spacing: 10) {
            HStack {
                SectionTitle(text: "Recent activity")
                Spacer()
                if events.count > 6 {
                    Button(allActivity ? "Show Less" : "Show All (\(events.count))") { allActivity.toggle() }
                        .buttonStyle(.link)
                }
            }
            if events.isEmpty {
                Text("Nothing yet.").font(.callout).foregroundStyle(.secondary)
            } else {
                Card(padding: 0) {
                    VStack(spacing: 0) {
                        let shown = allActivity ? events : Array(events.prefix(6))
                        ForEach(Array(shown.enumerated()), id: \.element.id) { i, e in
                            if i > 0 { Divider().padding(.leading, 40) }
                            ActivityRow(event: e, device: app.devices.first { $0.id == e.deviceId }?.name)
                        }
                    }
                }
                Text("Only events are recorded, never what is typed or shown in a terminal.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
    }
}

private struct ActivityRow: View {
    let event: AuditEvent
    let device: String?

    var body: some View {
        let line = ActivityLine.describe(kind: event.kind, detail: event.detail, device: device)
        let date = Date(timeIntervalSince1970: TimeInterval(event.ts))
        HStack(alignment: .firstTextBaseline, spacing: 10) {
            Image(systemName: line.symbol)
                .foregroundStyle(line.level == .attention ? Color.orange : Color.secondary)
                .frame(width: 18)
                .accessibilityHidden(true)
            Text(line.text).font(.callout).fixedSize(horizontal: false, vertical: true)
            Spacer(minLength: 8)
            Text(when(date)).font(.caption.monospacedDigit()).foregroundStyle(.secondary)
        }
        .padding(.horizontal, 12).padding(.vertical, 8)
        .accessibilityElement(children: .combine)
    }

    private func when(_ d: Date) -> String {
        if Calendar.current.isDateInToday(d) { return d.formatted(date: .omitted, time: .shortened) }
        return d.formatted(.dateTime.day().month(.abbreviated).hour().minute())
    }
}

private struct DeviceRow: View {
    @EnvironmentObject var app: AppModel
    let device: DeviceInfo
    var edit: () -> Void
    var remove: () -> Void

    var body: some View {
        Card(padding: 12) {
            HStack(spacing: 12) {
                Image(systemName: deviceSymbol(device.userAgent))
                    .font(.system(size: 20))
                    .foregroundStyle(device.connected > 0 ? Color.primary : Color.secondary)
                    .frame(width: 30)
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 3) {
                    HStack(spacing: 8) {
                        Text(device.name).font(.body.weight(.semibold)).lineLimit(1)
                        if device.connected > 0 {
                            Label("Connected now", systemImage: "circle.fill")
                                .labelStyle(DotLabel())
                                .font(.caption.weight(.medium)).foregroundStyle(.green)
                        }
                    }
                    Text(summary).font(.callout).foregroundStyle(.secondary).lineLimit(2)
                }
                Spacer(minLength: 8)
                if device.connected > 0 {
                    Button("Disconnect") { app.disconnect(device) }
                        .help("Closes its connections now. It stays paired and can reconnect.")
                }
                Button("Edit…", action: edit)
                Button("Remove…", role: .destructive, action: remove)
            }
        }
        .accessibilityElement(children: .contain)
        .accessibilityLabel("\(device.name), \(device.connected > 0 ? "connected now, " : "")\(summary)")
    }

    private var summary: String {
        var parts = [device.isInteractive ? "Can type" : "View only"]
        if let s = device.sessions { parts.append("\(s.count) session\(s.count == 1 ? "" : "s")") } else { parts.append("all sessions") }
        if device.canCreate { parts.append("can open sessions") }
        switch device.ai ?? "none" {
        case "view": parts.append("sees the assistant")
        case "prompt": parts.append("can use the assistant")
        case "approve": parts.append("can use and approve the assistant")
        default: break
        }
        if device.connected == 0 {
            if let l = device.lastSeenAt, l > 0 { parts.append("last seen \(relative(l))") } else { parts.append("never connected") }
        }
        if let e = device.expiresAt, e > 0 { parts.append("paired \(until(e))") }
        return parts.joined(separator: " · ")
    }
}

private struct DotLabel: LabelStyle {
    func makeBody(configuration: Configuration) -> some View {
        HStack(spacing: 4) {
            configuration.icon.font(.system(size: 6))
            configuration.title
        }
    }
}

func deviceSymbol(_ ua: String) -> String {
    if ua.contains("iPhone") { return "iphone" }
    if ua.contains("iPad") { return "ipad" }
    if ua.contains("Android") { return ua.contains("Mobile") ? "candybarphone" : "ipad.landscape" }
    if ua.contains("Macintosh") { return "laptopcomputer" }
    if ua.contains("Windows") || ua.contains("Linux") { return "desktopcomputer" }
    return "globe"
}

func deviceKind(_ ua: String) -> String {
    for k in ["iPhone", "iPad", "Android", "Windows", "Linux"] where ua.contains(k) { return k }
    if ua.contains("Macintosh") { return "Mac" }
    return ua.isEmpty ? "Unknown browser" : String(ua.prefix(40))
}

func relative(_ unix: Int64) -> String {
    let f = RelativeDateTimeFormatter()
    f.unitsStyle = .short
    return f.localizedString(for: Date(timeIntervalSince1970: TimeInterval(unix)), relativeTo: Date())
}

/// "until 21:54", "until tomorrow, 09:10" or "until 12 Jan".
func until(_ unix: Int64) -> String {
    let d = Date(timeIntervalSince1970: TimeInterval(unix))
    let time = d.formatted(date: .omitted, time: .shortened)
    if Calendar.current.isDateInToday(d) { return "until \(time)" }
    if Calendar.current.isDateInTomorrow(d) { return "until tomorrow, \(time)" }
    return "until \(d.formatted(.dateTime.day().month(.abbreviated)))"
}

// MARK: - pairing

/// The QR code with what happens next.
private struct PairingTicketCard: View {
    @EnvironmentObject var app: AppModel
    let ticket: PairingTicket
    let now: Date

    var body: some View {
        let localOnly = ticket.url == nil
        let link = ticket.url ?? ticket.localUrl ?? ""
        let left = max(0, Int(Double(ticket.expiresAt) - now.timeIntervalSince1970))
        Card(padding: 16) {
            HStack(alignment: .top, spacing: 18) {
                if let img = QRCode.image(for: link, size: 180) {
                    Image(nsImage: img).interpolation(.none).resizable().frame(width: 180, height: 180)
                        .padding(8).background(.white, in: RoundedRectangle(cornerRadius: 8))
                        .opacity(localOnly ? 0.35 : 1)
                        .accessibilityLabel(localOnly ? "Pairing QR code, not usable from other devices" : "Pairing QR code")
                }
                VStack(alignment: .leading, spacing: 10) {
                    Text("Pair a device").font(.headline).accessibilityAddTraits(.isHeader)
                    if localOnly {
                        step(1, "Open the link in a browser on this Mac. Phones cannot reach this address: turn remote access on with ngrok or Cloudflare for that.")
                    } else {
                        step(1, "Scan the code with the device’s camera.")
                    }
                    step(2, "The device shows a 6-digit code.")
                    step(3, "Approve it here if the codes match.")
                    HStack(spacing: 8) {
                        ProgressView(value: Double(left), total: 120).frame(width: 70)
                            .accessibilityHidden(true)
                        Text("Works once · expires in \(left / 60):\(String(format: "%02d", left % 60))")
                            .font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                    }
                    HStack {
                        if localOnly, let u = URL(string: link) {
                            Button("Open in Browser") { NSWorkspace.shared.open(u) }.buttonStyle(.borderedProminent)
                        }
                        Button("Copy Link") { copy(link); app.show("Pairing link copied") }
                        if let local = ticket.localUrl, !localOnly {
                            Button("Copy Local Link") { copy(local); app.show("Local pairing link copied") }
                                .help("For a browser on this Mac")
                        }
                        Button("Cancel", role: .cancel) { app.cancelPairing() }
                    }
                }
            }
        }
    }

    private func step(_ n: Int, _ text: String) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text("\(n).").font(.callout.weight(.semibold).monospacedDigit()).foregroundStyle(.secondary)
            Text(text).font(.callout).fixedSize(horizontal: false, vertical: true)
        }
        .accessibilityElement(children: .combine)
    }
}

/// What a device may do. Shared by approval and editing.
struct AccessOptions: View {
    @EnvironmentObject var app: AppModel
    @Binding var interactive: Bool
    @Binding var allSessions: Bool
    @Binding var chosen: Set<String>
    @Binding var canCreate: Bool
    /// AI assistant access: none | view | prompt | approve.
    @Binding var ai: String
    /// Only when approving: how long the device stays paired.
    var trusted: Binding<Bool>?

    var body: some View {
        Grid(alignment: .leadingFirstTextBaseline, horizontalSpacing: 12, verticalSpacing: 10) {
            GridRow {
                Text("Access").foregroundStyle(.secondary).gridColumnAlignment(.trailing)
                Picker("Access", selection: $interactive) {
                    Text("Can type").tag(true)
                    Text("View only").tag(false)
                }
                .pickerStyle(.segmented).labelsHidden().fixedSize()
            }
            GridRow {
                Text("Sessions").foregroundStyle(.secondary)
                VStack(alignment: .leading, spacing: 6) {
                    Picker("Sessions", selection: $allSessions) {
                        Text("All").tag(true)
                        Text("Only chosen").tag(false)
                    }
                    .pickerStyle(.segmented).labelsHidden().fixedSize()
                    if !allSessions {
                        ScrollView {
                            VStack(alignment: .leading, spacing: 4) {
                                ForEach(app.sessions.values.sorted { $0.name < $1.name }) { s in
                                    Toggle(isOn: Binding(get: { chosen.contains(s.id) },
                                                         set: { if $0 { chosen.insert(s.id) } else { chosen.remove(s.id) } })) {
                                        Text(s.name) + Text((s.currentDir ?? s.cwd).map { "  " + abbreviatePath($0) } ?? "").foregroundStyle(.secondary)
                                    }
                                }
                            }
                            .frame(maxWidth: .infinity, alignment: .leading)
                        }
                        .frame(maxHeight: 110)
                        if chosen.isEmpty {
                            Text("Choose at least one session.").font(.caption).foregroundStyle(.orange)
                        }
                    }
                    if interactive {
                        Toggle("Can also open new sessions", isOn: $canCreate)
                    }
                }
            }
            GridRow {
                Text("Assistant").foregroundStyle(.secondary)
                VStack(alignment: .leading, spacing: 4) {
                    Picker("Assistant", selection: $ai) {
                        Text("No access").tag("none")
                        Text("See conversations").tag("view")
                        if interactive {
                            Text("Ask").tag("prompt")
                            Text("Ask and approve").tag("approve")
                        }
                    }
                    .labelsHidden().fixedSize()
                    Text(aiHelp).font(.caption).foregroundStyle(.secondary).fixedSize(horizontal: false, vertical: true)
                }
            }
            if let trusted {
                GridRow {
                    Text("Stays paired").foregroundStyle(.secondary)
                    VStack(alignment: .leading, spacing: 4) {
                        Picker("Stays paired", selection: trusted) {
                            Text("8 hours").tag(false)
                            Text("30 days").tag(true)
                        }
                        .pickerStyle(.segmented).labelsHidden().fixedSize()
                        Text(trusted.wrappedValue
                             ? "Ends sooner after 7 days without use."
                             : "Ends sooner after 2 hours without use, or when Termvim quits.")
                            .font(.caption).foregroundStyle(.secondary)
                    }
                }
            }
        }
        .onChange(of: interactive) { _, i in if !i && (ai == "prompt" || ai == "approve") { ai = "view" } }
    }

    private var aiHelp: String {
        switch ai {
        case "view": return "Sees the assistant's conversations in its sessions."
        case "prompt": return "Can ask the assistant to do things and answer its questions; commands that need approval wait for this Mac."
        case "approve": return "Can also approve commands. High-risk commands and anything touching secrets still need this Mac."
        default: return "The assistant is hidden on this device."
        }
    }
}

/// Approval of one pairing request: the code to compare comes first.
/// Approving is deliberately slow to do by accident: there is no keyboard
/// default, and the button only works a moment after the request appears,
/// because this window can open while you are typing somewhere else.
struct PairingRequestCard: View {
    @EnvironmentObject var app: AppModel
    let request: PairingRequest
    @State private var interactive = true
    @State private var allSessions = true
    @State private var chosen: Set<String> = []
    @State private var canCreate = false
    @State private var trusted = false
    @State private var ai = "none"
    @State private var armed = false

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            HStack(spacing: 12) {
                Image(systemName: deviceSymbol(request.userAgent)).font(.system(size: 24))
                    .frame(width: 34).accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 2) {
                    Text("“\(request.deviceName)” wants to use your terminal").font(.headline)
                        .fixedSize(horizontal: false, vertical: true)
                    Text("\(deviceKind(request.userAgent)) · \(via) · \(request.remoteAddr)")
                        .font(.caption).foregroundStyle(.secondary).lineLimit(2).textSelection(.enabled)
                }
            }
            VStack(spacing: 6) {
                Text("Does the device show this code?").font(.callout).foregroundStyle(.secondary)
                Text(request.code)
                    .font(.system(size: 34, weight: .semibold, design: .monospaced))
                    .kerning(2)
                    .textSelection(.enabled)
                    .accessibilityLabel("Verification code \(request.code.map(String.init).joined(separator: " "))")
                Text("If it is different, or you did not start this, deny it.")
                    .font(.caption).foregroundStyle(.secondary)
            }
            .frame(maxWidth: .infinity)
            .padding(.vertical, 12)
            .background(Color.accentColor.opacity(0.1), in: RoundedRectangle(cornerRadius: 10))

            AccessOptions(interactive: $interactive, allSessions: $allSessions, chosen: $chosen,
                          canCreate: $canCreate, ai: $ai, trusted: $trusted)

            HStack {
                Button("Deny", role: .destructive) { app.deny(request) }.controlSize(.large)
                Spacer()
                Button("Approve") {
                    app.approve(request, grant: Grant(mode: interactive ? "interactive" : "read",
                                                     sessions: allSessions ? nil : Array(chosen),
                                                     canCreate: interactive && canCreate, trusted: trusted, ai: ai))
                }
                .buttonStyle(.borderedProminent)
                .controlSize(.large)
                .disabled(!armed || (!allSessions && chosen.isEmpty))
            }
        }
        .task {
            try? await Task.sleep(nanoseconds: 1_500_000_000)
            armed = true
        }
    }

    private var via: String {
        request.via == "local" ? "from this Mac" : "through \(ActivityLine.providerName(request.via))"
    }
}

/// Standalone window shown when a pairing request arrives. One request at a
/// time; the next shows after this one is decided.
struct PairingApprovalWindow: View {
    @EnvironmentObject var app: AppModel
    @Environment(\.dismissWindow) private var dismiss

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let req = app.pairingRequests.first {
                PairingRequestCard(request: req).id(req.id)
                if app.pairingRequests.count > 1 {
                    Text("\(app.pairingRequests.count - 1) more waiting").font(.caption).foregroundStyle(.secondary)
                }
            } else {
                Text("No devices are waiting for approval.").foregroundStyle(.secondary)
                    .frame(maxWidth: .infinity).padding(30)
            }
        }
        .padding(20)
        .frame(width: 460)
        .fixedSize(horizontal: false, vertical: true)
        .onChange(of: app.pairingRequests) { _, r in if r.isEmpty { dismiss(id: "pairing") } }
    }
}

/// Opens app windows from model code (a pairing request arriving).
@MainActor
final class PairingWindowPresenter {
    static let shared = PairingWindowPresenter()
    var open: ((String) -> Void)?

    /// Called by every view that has an `openWindow` action, so one is
    /// available whichever windows are open.
    func wire(_ action: OpenWindowAction) {
        open = { action(id: $0) }
    }

    func present() {
        NSApp.activate(ignoringOtherApps: true)
        open?("pairing")
    }
}

// MARK: - editing a device

private struct DeviceEditor: View {
    @EnvironmentObject var app: AppModel
    @Environment(\.dismiss) private var dismiss
    let device: DeviceInfo
    @State private var interactive = true
    @State private var allSessions = true
    @State private var chosen: Set<String> = []
    @State private var canCreate = false
    @State private var ai = "none"

    var body: some View {
        VStack(alignment: .leading, spacing: 14) {
            Text("Access for “\(device.name)”").font(.headline)
            AccessOptions(interactive: $interactive, allSessions: $allSessions, chosen: $chosen, canCreate: $canCreate, ai: $ai, trusted: nil)
            Text("Changes apply at once; the device’s connection restarts.")
                .font(.caption).foregroundStyle(.secondary)
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { dismiss() }
                Button("Save") {
                    app.updateDevice(device, mode: interactive ? "interactive" : "read",
                                     sessions: allSessions ? nil : Array(chosen), canCreate: interactive && canCreate, ai: ai)
                    dismiss()
                }
                .keyboardShortcut(.defaultAction)
                .disabled(!allSessions && chosen.isEmpty)
            }
        }
        .padding(20)
        .frame(width: 440)
        .onAppear {
            interactive = device.isInteractive
            allSessions = device.sessions == nil
            chosen = Set(device.sessions ?? [])
            canCreate = device.canCreate
            ai = device.ai ?? "none"
        }
    }
}

// MARK: - QR

enum QRCode {
    static func image(for text: String, size: CGFloat) -> NSImage? {
        let f = CIFilter.qrCodeGenerator()
        f.message = Data(text.utf8)
        f.correctionLevel = "M"
        guard let out = f.outputImage else { return nil }
        let scale = max(1, floor(size / out.extent.width))
        let scaled = out.transformed(by: CGAffineTransform(scaleX: scale, y: scale))
        let rep = NSCIImageRep(ciImage: scaled)
        let img = NSImage(size: rep.size)
        img.addRepresentation(rep)
        return img
    }
}
