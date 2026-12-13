import Foundation

/// A remote-access audit event in plain words, for the Activity list.
public struct ActivityLine: Equatable, Sendable {
    public enum Level: Sendable { case info, attention }

    public var text: String
    public var symbol: String
    public var level: Level

    /// Events that repeat another line: every approval is followed by
    /// `device.paired`, which names the device.
    public static func isRedundant(kind: String) -> Bool { kind == "pairing.approved" }

    /// `device` is the device's name when it is still paired.
    public static func describe(kind: String, detail: [String: String], device: String?) -> ActivityLine {
        let who = device.map { "“\($0)”" } ?? "A device"
        func line(_ text: String, _ symbol: String, _ level: Level = .info) -> ActivityLine {
            ActivityLine(text: text, symbol: symbol, level: level)
        }
        switch kind {
        case "remote.enabled":
            return line("Remote access turned on (\(providerName(detail["provider"])))", "antenna.radiowaves.left.and.right")
        case "remote.disabled":
            switch detail["reason"] {
            case "shutdown":
                return line("Remote access turned off because Termvim quit", "antenna.radiowaves.left.and.right.slash")
            case "reconfigure":
                return line("Remote access restarted with new settings", "arrow.triangle.2.circlepath")
            default:
                return line("Remote access turned off", "antenna.radiowaves.left.and.right.slash")
            }
        case "pairing.token_created":
            return line("Pairing code shown" + (minutes(detail["ttlSec"]).map { ", valid for \($0)" } ?? ""), "qrcode")
        case "pairing.requested":
            return line("\(detail["device"].map { "“\($0)”" } ?? "A device") asked to pair", "person.badge.key")
        case "pairing.approved":
            return line("You approved a device: \(access(detail))", "checkmark.circle")
        case "pairing.denied":
            return line("You denied a pairing request", "xmark.circle")
        case "pairing.rate_limited":
            return line("Too many pairing attempts; further attempts were blocked for a minute", "exclamationmark.triangle", .attention)
        case "pairing.token_rejected":
            return line("Someone opened an expired or invalid pairing link", "exclamationmark.triangle", .attention)
        case "device.paired":
            return line("You approved \(who.lowercasedFirst): \(access(detail))", "checkmark.circle")
        case "device.connected":
            return line("\(who) connected", "arrow.right.circle")
        case "device.disconnected":
            return line("\(who) disconnected", "arrow.left.circle")
        case "device.disconnected_by_owner":
            return line("You disconnected \(who.lowercasedFirst)", "arrow.left.circle")
        case "device.logout":
            return line("\(who) signed out", "rectangle.portrait.and.arrow.right")
        case "device.revoked":
            return line("You removed \(who.lowercasedFirst)", "trash")
        case "device.updated":
            return line("Access changed for \(who.lowercasedFirst): \(mode(detail["mode"]))", "slider.horizontal.3")
        case "session.created_remote":
            return line("\(who) opened a new session", "plus.rectangle")
        case "session.terminated_remote":
            return line("\(who) ended a session", "xmark.rectangle")
        case "tunnel.error":
            return line("The \(providerName(detail["provider"])) connection failed", "exclamationmark.triangle", .attention)
        case "tunnel.reconnecting":
            return line("The \(providerName(detail["provider"])) connection dropped; reconnecting", "arrow.triangle.2.circlepath", .attention)
        default:
            return line(kind.replacingOccurrences(of: ".", with: " ").replacingOccurrences(of: "_", with: " "), "circle")
        }
    }

    public static func providerName(_ p: String?) -> String {
        switch p {
        case "ngrok": return "ngrok"
        case "cloudflare": return "Cloudflare"
        case "none": return "this Mac only"
        default: return p ?? "unknown"
        }
    }

    static func mode(_ m: String?) -> String { m == "read" ? "view only" : "can type" }

    static func access(_ d: [String: String]) -> String {
        mode(d["mode"]) + ", " + (d["trusted"] == "true" ? "for 30 days" : "for 8 hours")
    }

    static func minutes(_ sec: String?) -> String? {
        guard let s = sec.flatMap(Int.init), s > 0 else { return nil }
        if s % 60 == 0 { return "\(s / 60) minute\(s == 60 ? "" : "s")" }
        return "\(s) seconds"
    }
}

private extension String {
    /// "A device" → "a device" mid-sentence; quoted names are unchanged.
    var lowercasedFirst: String { hasPrefix("A ") ? "a" + dropFirst() : self }
}
