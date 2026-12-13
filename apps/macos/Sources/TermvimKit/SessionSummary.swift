import Foundation

/// What a session list says about one session: a title that tells sessions
/// apart, and one line on what the terminal is doing. Kept apart from the
/// views so the wording is tested, and the same for sighted and VoiceOver
/// users.
public struct SessionSummary: Equatable, Sendable {
    public enum State: Equatable, Sendable {
        /// A program has the terminal.
        case busy
        /// The shell is waiting at its prompt.
        case idle
        /// Saved, with no shell running: it starts when opened.
        case notRunning
        /// The shell ended; the tab is still there.
        case ended
    }

    public var state: State
    /// The session's own name, or the folder it is in when it was never named.
    public var title: String
    /// One line: "Running npm run dev · 12m", "Idle 2h · last: git status".
    public var detail: String
    /// The same in full words, for VoiceOver and the tooltip.
    public var spoken: String
    /// The last command failed (shown as a warning, not only in words).
    public var failed: Bool

    /// The name the core gives a session nobody named.
    public static let defaultName = "Terminal"

    public init(_ s: SessionInfo, now: Date = Date(), home: String = NSHomeDirectory()) {
        let dir = s.currentDir ?? s.cwd ?? ""
        let named = !s.name.isEmpty && s.name != Self.defaultName
        let folder = Self.folderName(dir, home: home)
        title = named ? s.name : (folder ?? (s.name.isEmpty ? Self.defaultName : s.name))
        // The path adds something unless the title already is that folder.
        let path = dir.isEmpty || (!named && dir == home) ? nil : Self.abbreviate(dir, home: home)
        failed = false

        switch s.status {
        case "running":
            let since = s.activitySince.map { Date(timeIntervalSince1970: Double($0) / 1000) }
            let age = since.map { max(0, now.timeIntervalSince($0)) }
            let command = s.command.flatMap { $0.isEmpty ? nil : $0 }
            if s.activity == "busy" {
                state = .busy
                let what = command ?? s.program.flatMap { $0.isEmpty ? nil : $0 } ?? "a command"
                detail = "Running \(what)" + (Self.short(age).map { " · \($0)" } ?? "")
                spoken = "running \(what)" + (Self.long(age).map { " for \($0)" } ?? "")
            } else {
                state = .idle
                let idle = "Idle" + (Self.short(age).map { " \($0)" } ?? "")
                let idleSpoken = "idle" + (Self.long(age).map { " for \($0)" } ?? "")
                if let command {
                    failed = (s.lastExit ?? 0) != 0
                    detail = "\(idle) · \(failed ? "failed" : "last"): \(command)"
                    spoken = "\(idleSpoken), last command \(command)"
                        + (failed ? " failed with exit code \(s.lastExit ?? 0)" : "")
                } else {
                    detail = idle + (path.map { " · \($0)" } ?? "")
                    spoken = idleSpoken
                }
            }
        case "exited":
            state = .ended
            let code = s.exitCode ?? 0
            detail = code == 0 ? "Ended" : "Ended with exit code \(code)"
            spoken = detail.prefix(1).lowercased() + detail.dropFirst()
        default:
            state = .notRunning
            detail = "Not running" + (path.map { " · \($0)" } ?? "")
            spoken = "not running, starts when opened"
        }
        if let path { spoken += ", in \(path)" }
    }

    /// "~/src/api" → "api"; the home folder → "Home"; nil when unknown.
    static func folderName(_ dir: String, home: String) -> String? {
        if dir.isEmpty { return nil }
        if dir == home { return "Home" }
        if dir == "/" { return "/" }
        let last = (dir as NSString).lastPathComponent
        return last.isEmpty ? nil : last
    }

    public static func abbreviate(_ path: String, home: String = NSHomeDirectory()) -> String {
        if path == home { return "~" }
        if path.hasPrefix(home + "/") { return "~" + path.dropFirst(home.count) }
        return path
    }

    /// "12m", "3h", "2d"; nothing under a minute.
    static func short(_ age: TimeInterval?) -> String? {
        guard let age, age >= 60 else { return nil }
        if age < 3600 { return "\(Int(age / 60))m" }
        if age < 86400 { return "\(Int(age / 3600))h" }
        return "\(Int(age / 86400))d"
    }

    static func long(_ age: TimeInterval?) -> String? {
        guard let age, age >= 60 else { return nil }
        func unit(_ n: Int, _ word: String) -> String { "\(n) \(word)\(n == 1 ? "" : "s")" }
        if age < 3600 { return unit(Int(age / 60), "minute") }
        if age < 86400 { return unit(Int(age / 3600), "hour") }
        return unit(Int(age / 86400), "day")
    }
}
