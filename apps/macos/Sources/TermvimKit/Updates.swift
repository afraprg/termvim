import Foundation

/// A published release, as GitHub's "latest release" API describes it.
public struct Release: Equatable, Sendable {
    public var version: String
    public var name: String
    public var notes: String
    public var page: URL

    /// Where releases are published. The page link from the API is only
    /// followed when it points here.
    public static let repository = "afraprg/termvim"
    public static let latestURL = URL(string: "https://api.github.com/repos/\(repository)/releases/latest")!
    public static let listURL = URL(string: "https://github.com/\(repository)/releases")!

    /// Reads the API's answer. Nil for anything unexpected, including a page
    /// link that does not lead to this repository's releases.
    public static func parse(_ data: Data) -> Release? {
        struct Raw: Decodable {
            var tag_name: String
            var name: String?
            var body: String?
            var html_url: String
            var draft: Bool?
            var prerelease: Bool?
        }
        guard let r = try? JSONDecoder().decode(Raw.self, from: data),
              r.draft != true, r.prerelease != true,
              let version = UpdatePolicy.normalize(r.tag_name),
              let page = URL(string: r.html_url),
              page.scheme == "https", page.host == "github.com",
              page.path.hasPrefix("/\(repository)/releases/")
        else { return nil }
        let name = (r.name?.trimmingCharacters(in: .whitespacesAndNewlines)).flatMap { $0.isEmpty ? nil : $0 } ?? "Termvim \(version)"
        return Release(version: version, name: name, notes: UpdatePolicy.plainNotes(r.body ?? ""), page: page)
    }
}

/// When to look for a new release, and whether one is newer. Termvim asks at
/// most once a day, never at every launch.
public enum UpdatePolicy {
    public static let interval: TimeInterval = 24 * 60 * 60

    /// Due when never checked, or when the last check is a day old. A clock
    /// set back (a last check in the future) counts as due, so it cannot stop
    /// checks for good.
    public static func isDue(last: Date?, now: Date = Date(), interval: TimeInterval = interval) -> Bool {
        guard let last else { return true }
        let age = now.timeIntervalSince(last)
        return age >= interval || age < -60
    }

    /// "v1.2.3" or "1.2" → "1.2.3" / "1.2". Nil when it is not a version.
    public static func normalize(_ tag: String) -> String? {
        var t = tag.trimmingCharacters(in: .whitespaces)
        if t.first == "v" || t.first == "V" { t.removeFirst() }
        let core = t.split(separator: "-", maxSplits: 1).first.map(String.init) ?? t
        let parts = core.split(separator: ".", omittingEmptySubsequences: false)
        guard (1...4).contains(parts.count), parts.allSatisfy({ !$0.isEmpty && $0.allSatisfy(\.isNumber) }) else { return nil }
        return core
    }

    /// True when `remote` is a later version than `local`.
    public static func isNewer(_ remote: String, than local: String) -> Bool {
        guard let r = normalize(remote), let l = normalize(local) else { return false }
        let a = r.split(separator: ".").map { Int($0) ?? 0 }
        let b = l.split(separator: ".").map { Int($0) ?? 0 }
        for i in 0..<max(a.count, b.count) {
            let x = i < a.count ? a[i] : 0, y = i < b.count ? b[i] : 0
            if x != y { return x > y }
        }
        return false
    }

    /// Release notes as short plain text for a dialog: Markdown marks and
    /// links removed, at most `limit` characters.
    public static func plainNotes(_ body: String, limit: Int = 600) -> String {
        var lines: [String] = []
        var inCode = false
        for raw in body.replacingOccurrences(of: "\r\n", with: "\n").split(separator: "\n", omittingEmptySubsequences: false) {
            var l = raw.trimmingCharacters(in: .whitespaces)
            // Code and comments are left out of a dialog.
            if l.hasPrefix("```") { inCode.toggle(); continue }
            if inCode || l.hasPrefix("<!--") { continue }
            while l.hasPrefix("#") { l.removeFirst() }
            if l.hasPrefix("- ") || l.hasPrefix("* ") { l = "• " + l.dropFirst(2) }
            l = l.replacingOccurrences(of: #"\[([^\]]*)\]\([^)]*\)"#, with: "$1", options: .regularExpression)
            l = l.replacingOccurrences(of: #"!\[[^\]]*\]\([^)]*\)"#, with: "", options: .regularExpression)
            l = l.replacingOccurrences(of: "**", with: "").replacingOccurrences(of: "`", with: "")
            l = l.trimmingCharacters(in: .whitespaces)
            if l.isEmpty && (lines.last?.isEmpty ?? true) { continue }
            lines.append(l)
        }
        var text = lines.joined(separator: "\n").trimmingCharacters(in: .whitespacesAndNewlines)
        if text.count > limit {
            text = String(text.prefix(limit)).trimmingCharacters(in: .whitespacesAndNewlines) + "…"
        }
        return text
    }
}
