import Foundation

/// Touch ID for `sudo` is a macOS feature: one `pam_tid.so` line in
/// /etc/pam.d/sudo_local (a file that survives system updates). Termvim never
/// edits that file and never runs anything as admin. It reads the file to show
/// the current state and gives the user a command to run themselves.
public enum SudoTouchID {
    public static let configPath = "/etc/pam.d/sudo_local"
    public static let modulePath = "/usr/lib/pam/pam_tid.so.2"

    /// The line that turns Touch ID on (macOS ships it commented out in
    /// sudo_local.template).
    public static let line = "auth sufficient pam_tid.so"

    /// Adds the line unless it is already there. Keeps anything else in the
    /// file (for example a pam_reattach line), so it is safe to run twice.
    public static let enableCommand =
        "grep -q '^auth.*pam_tid' \(configPath) 2>/dev/null || echo '\(line)' | sudo tee -a \(configPath)"

    /// Removes only the Touch ID line.
    public static let disableCommand = "sudo sed -i '' '/^auth.*pam_tid/d' \(configPath)"

    /// Whether the given sudo_local contents turn Touch ID on: an `auth` line
    /// that loads pam_tid.so and is not commented out.
    public static func isEnabled(config: String?) -> Bool {
        guard let config else { return false }
        for raw in config.split(whereSeparator: \.isNewline) {
            let line = raw.trimmingCharacters(in: .whitespaces)
            if line.hasPrefix("#") { continue }
            let fields = line.split(whereSeparator: { $0 == " " || $0 == "\t" })
            guard fields.count >= 3, fields[0] == "auth" else { continue }
            // The module may be named bare or by path, with or without a
            // version suffix: pam_tid.so, /usr/lib/pam/pam_tid.so.2.
            let module = fields[2].split(separator: "/").last.map(String.init) ?? ""
            if module == "pam_tid.so" || module.hasPrefix("pam_tid.so.") {
                return true
            }
        }
        return false
    }

    /// Reads the live configuration. The file is world-readable; a missing or
    /// unreadable file means Touch ID for sudo is off.
    public static func isEnabled() -> Bool {
        isEnabled(config: try? String(contentsOfFile: configPath, encoding: .utf8))
    }

    /// Whether this macOS has the Touch ID PAM module at all.
    public static var isSupported: Bool {
        FileManager.default.fileExists(atPath: modulePath)
            || FileManager.default.fileExists(atPath: "/usr/lib/pam/pam_tid.so")
    }
}
