import AppKit
import TermvimKit

/// Tells the user when a new release is published. It asks GitHub for the
/// latest release at most once a day (never at every launch), and only while
/// "Check for updates" is on. The request carries nothing about the user or
/// this Mac. Installing stays the user's choice: Download opens the release
/// page in the browser.
@MainActor final class Updater {
    static let shared = Updater()

    private var timer: Timer?
    private var checking = false
    private var pending: (Release, String)?
    private var activation: NSObjectProtocol?

    var currentVersion: String? { Bundle.main.infoDictionary?["CFBundleShortVersionString"] as? String }

    /// Starts the daily schedule: a look a minute after launch if a day has
    /// passed since the last one, then hourly reminders to see whether one is due.
    func start() {
        guard timer == nil else { return }
        timer = Timer.scheduledTimer(withTimeInterval: 60 * 60, repeats: true) { _ in
            Task { @MainActor in Updater.shared.checkIfDue() }
        }
        DispatchQueue.main.asyncAfter(deadline: .now() + 60) { Updater.shared.checkIfDue() }
    }

    func checkIfDue() {
        guard Prefs.checkForUpdates, UpdatePolicy.isDue(last: Prefs.lastUpdateCheck) else { return }
        Task { await check(manual: false) }
    }

    /// Looks now. A manual check (Termvim ▸ Check for Updates…) also says when
    /// there is nothing new or the check failed; an automatic one stays quiet.
    func check(manual: Bool) async {
        guard !checking else { return }
        guard let current = currentVersion, UpdatePolicy.normalize(current) != nil else {
            if manual { inform("Updates can't be checked", "This copy of Termvim has no version number (a development build).") }
            return
        }
        checking = true
        defer { checking = false }
        // Counted even if it fails, so a missing network never means a request every hour.
        Prefs.lastUpdateCheck = Date()
        switch await fetch() {
        case let .success(release?):
            if UpdatePolicy.isNewer(release.version, than: current) {
                if !manual && Prefs.skippedUpdate == release.version { return }
                offer(release, current: current)
            } else if manual {
                inform("Termvim is up to date", "Version \(current) is the newest version.")
            }
        case .success(nil):
            if manual { inform("Termvim is up to date", "No newer release has been published.") }
        case let .failure(error):
            if manual { inform("Couldn't check for updates", error.localizedDescription) }
        }
    }

    private enum CheckError: LocalizedError {
        case status(Int)
        var errorDescription: String? {
            switch self {
            case let .status(code): return "GitHub answered with status \(code). Try again later."
            }
        }
    }

    /// The latest release, or nil when there is none (or it can't be seen).
    private func fetch() async -> Result<Release?, Error> {
        // TERMVIM_UPDATE_URL points the check elsewhere, for testing the dialog.
        let url = ProcessInfo.processInfo.environment["TERMVIM_UPDATE_URL"].flatMap(URL.init(string:)) ?? Release.latestURL
        var req = URLRequest(url: url, cachePolicy: .reloadIgnoringLocalCacheData, timeoutInterval: 20)
        req.setValue("application/vnd.github+json", forHTTPHeaderField: "Accept")
        req.setValue("Termvim/\(currentVersion ?? "0")", forHTTPHeaderField: "User-Agent")
        do {
            // Ephemeral: no cookies or cache on disk.
            let (data, response) = try await URLSession(configuration: .ephemeral).data(for: req)
            let status = (response as? HTTPURLResponse)?.statusCode ?? 200
            if status == 404 { return .success(nil) } // no release yet
            guard status == 200 else { return .failure(CheckError.status(status)) }
            return .success(Release.parse(data))
        } catch {
            return .failure(error)
        }
    }

    /// Shows the dialog when Termvim is in front and no other dialog is open,
    /// so it never interrupts typing in another app.
    private func offer(_ release: Release, current: String) {
        guard NSApp.isActive, NSApp.modalWindow == nil, NSApp.keyWindow?.attachedSheet == nil else {
            pending = (release, current)
            if activation == nil {
                activation = NotificationCenter.default.addObserver(forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main) { _ in
                    MainActor.assumeIsolated {
                        guard let (r, c) = Updater.shared.pending else { return }
                        Updater.shared.pending = nil
                        // Let the activating click finish first.
                        DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) { Updater.shared.offer(r, current: c) }
                    }
                }
            }
            return
        }
        let a = NSAlert()
        a.messageText = "\(release.name) is available"
        var info = "You have version \(current)."
        if !release.notes.isEmpty { info += "\n\n" + release.notes }
        a.informativeText = info
        a.addButton(withTitle: "Download")
        a.addButton(withTitle: "Later")
        a.addButton(withTitle: "Skip This Version")
        switch a.runModal() {
        case .alertFirstButtonReturn:
            NSWorkspace.shared.open(release.page)
        case .alertThirdButtonReturn:
            Prefs.skippedUpdate = release.version
        default:
            break
        }
    }

    private func inform(_ title: String, _ text: String) {
        let a = NSAlert()
        a.messageText = title
        a.informativeText = text
        a.addButton(withTitle: "OK")
        a.runModal()
    }
}
