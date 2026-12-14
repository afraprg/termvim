import Foundation

/// What a workspace row in the sidebar says about the sessions in it: how
/// many are running, idle, or finished a command while nobody was looking,
/// in one line, and the one state that matters most (for the row's mark).
/// Kept apart from the views so the wording is tested.
public struct WorkspaceSummary: Equatable, Sendable {
    public enum State: Equatable, Sendable {
        /// A command failed while its session was out of sight.
        case failed
        /// A command finished while its session was out of sight.
        case done
        /// A program is running in at least one session.
        case running
        /// Shells are waiting at their prompts.
        case idle
        /// No running sessions.
        case quiet
    }

    public var running = 0
    public var idle = 0
    /// Finished unseen with exit code 0.
    public var done = 0
    /// Finished unseen with a non-zero exit code.
    public var failed = 0
    /// Saved sessions with no shell, and ended ones.
    public var notRunning = 0

    /// Sessions waiting for the user: the count on the row's badge.
    public var attention: Int { done + failed }

    public var state: State {
        if failed > 0 { return .failed }
        if done > 0 { return .done }
        if running > 0 { return .running }
        if idle > 0 { return .idle }
        return .quiet
    }

    /// "2 running · 1 done · 1 idle"; "3 not running"; "No sessions".
    public var detail: String {
        var parts: [String] = []
        if running > 0 { parts.append("\(running) running") }
        if done > 0 { parts.append("\(done) done") }
        if failed > 0 { parts.append("\(failed) failed") }
        if idle > 0 { parts.append("\(idle) idle") }
        if parts.isEmpty { return notRunning > 0 ? "\(notRunning) not running" : "No sessions" }
        return parts.joined(separator: " · ")
    }

    /// The same for VoiceOver: "2 running, 1 finished while you were away".
    public var spoken: String {
        func n(_ k: Int, _ one: String, _ many: String) -> String { "\(k) \(k == 1 ? one : many)" }
        var parts: [String] = []
        if running > 0 { parts.append("\(running) running") }
        if done > 0 { parts.append(n(done, "command", "commands") + " finished while you were away") }
        if failed > 0 { parts.append(n(failed, "command", "commands") + " failed while you were away") }
        if idle > 0 { parts.append("\(idle) idle") }
        if parts.isEmpty { return notRunning > 0 ? "\(notRunning) not running" : "no sessions" }
        return parts.joined(separator: ", ")
    }

    /// - Parameter unseen: sessions that finished a command out of sight,
    ///   with that command's exit code.
    public init(_ sessions: [SessionInfo], unseen: [String: Int]) {
        for s in sessions {
            guard s.status == "running" else { notRunning += 1; continue }
            if s.activity == "busy" {
                running += 1
            } else if let code = unseen[s.id] {
                if code == 0 { done += 1 } else { failed += 1 }
            } else {
                idle += 1
            }
        }
    }

    public init() {}
}
