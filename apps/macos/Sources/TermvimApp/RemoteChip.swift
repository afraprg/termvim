import SwiftUI
import TermvimKit

/// Title bar status, shown in every window while remote access is on or a
/// device is waiting. Remote access is never on without this being visible,
/// and turning it off is one click away.
struct RemoteChip: View {
    @EnvironmentObject var app: AppModel
    @Environment(\.chrome) private var chrome
    @Environment(\.openWindow) private var openWindow
    @State private var open = false
    @State private var hover = false

    var body: some View {
        if app.remote?.enabled == true || !app.pairingRequests.isEmpty {
            Button {
                if app.pairingRequests.isEmpty { open.toggle() } else { openWindow(id: "pairing") }
            } label: {
                // Text stays in the foreground colour (readable on any theme);
                // the icon and the fill carry the state colour.
                HStack(spacing: 5) {
                    Image(systemName: symbol).font(.system(size: 10, weight: .semibold)).foregroundStyle(tint)
                    Text(text).font(.system(size: 11.5, weight: .medium)).lineLimit(1).foregroundStyle(chrome.foreground)
                }
                .padding(.horizontal, 8)
                .frame(height: 20)
                .background(tint.opacity(hover ? 0.3 : 0.18), in: Capsule())
                .contentShape(Capsule())
            }
            .buttonStyle(.plain)
            .onHover { hover = $0 }
            .help(app.pairingRequests.isEmpty ? "Remote access: \(RemoteSummary(app.remote).title)" : "Review the device waiting for approval")
            .accessibilityLabel(accessibilityText)
            .popover(isPresented: $open, arrowEdge: .bottom) {
                RemotePopover(close: { open = false }).environmentObject(app)
            }
        }
    }

    private var waiting: Int { app.pairingRequests.count }
    private var connected: Int { app.devices.filter { $0.connected > 0 }.count }

    private var text: String {
        if waiting > 0 { return "Approve device…" }
        guard let r = app.remote else { return "" }
        if connected > 0 { return "\(connected) device\(connected == 1 ? "" : "s") connected" }
        switch (r.tunnel.provider, r.tunnel.state) {
        case ("none", _): return "Remote on · this Mac"
        case (_, "online"): return "Remote on"
        case (_, "error"): return "Remote error"
        default: return "Remote connecting…"
        }
    }

    private var symbol: String {
        if waiting > 0 { return "person.badge.key.fill" }
        if app.remote?.tunnel.state == "error" { return "exclamationmark.triangle.fill" }
        return "antenna.radiowaves.left.and.right"
    }

    private var tint: Color {
        if waiting > 0 { return .accentColor }
        if connected > 0 { return .orange }
        return RemoteSummary(app.remote).color
    }

    private var accessibilityText: String {
        if waiting > 0 { return "\(waiting) device\(waiting == 1 ? "" : "s") waiting for approval" }
        return "Remote access: \(RemoteSummary(app.remote).title)" + (connected > 0 ? ", \(connected) connected" : "")
    }
}

private struct RemotePopover: View {
    @EnvironmentObject var app: AppModel
    @Environment(\.openWindow) private var openWindow
    var close: () -> Void

    var body: some View {
        let s = RemoteSummary(app.remote)
        VStack(alignment: .leading, spacing: 12) {
            HStack(alignment: .top, spacing: 10) {
                Image(systemName: s.symbol).foregroundStyle(s.color).font(.system(size: 15, weight: .medium))
                    .accessibilityHidden(true)
                VStack(alignment: .leading, spacing: 2) {
                    Text("Remote access: \(s.title)").font(.headline).fixedSize(horizontal: false, vertical: true)
                    if let url = app.remote?.tunnel.publicUrl ?? app.remote?.localUrl {
                        Text(url).font(.caption.monospaced()).foregroundStyle(.secondary)
                            .lineLimit(1).truncationMode(.middle).textSelection(.enabled)
                    }
                    if let d = s.detail, s.isError {
                        Text(d).font(.caption).foregroundStyle(.red).fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
            Divider()
            if app.devices.isEmpty {
                Text("No devices are paired.").font(.callout).foregroundStyle(.secondary)
            } else {
                VStack(alignment: .leading, spacing: 8) {
                    ForEach(app.devices) { d in
                        HStack(spacing: 8) {
                            Image(systemName: deviceSymbol(d.userAgent)).frame(width: 18)
                                .foregroundStyle(d.connected > 0 ? Color.primary : Color.secondary)
                                .accessibilityHidden(true)
                            Text(d.name).lineLimit(1)
                            Spacer(minLength: 12)
                            Text(d.connected > 0 ? "Connected" : (d.lastSeenAt.map { $0 > 0 ? relative($0) : "Not connected" } ?? "Not connected"))
                                .font(.caption)
                                .foregroundStyle(d.connected > 0 ? Color.orange : Color.secondary)
                            if d.connected > 0 {
                                Button("Disconnect") { app.disconnect(d) }.controlSize(.small)
                            }
                        }
                        .font(.callout)
                        .accessibilityElement(children: .contain)
                    }
                }
            }
            Divider()
            HStack {
                Button("Turn Off") { app.disableRemote(); close() }
                    .help("Disconnects every device and closes the public address")
                Spacer()
                Button("Pair a Device…") {
                    close()
                    openWindow(id: "remote")
                    Task { try? await app.createPairing() }
                }
                .disabled(app.remote?.isConnecting == true)
                Button("Manage…") { close(); openWindow(id: "remote") }
            }
        }
        .padding(14)
        .frame(width: 340)
        .task { await app.refreshDevices() }
    }
}
