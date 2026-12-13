import XCTest
@testable import TermvimKit

final class SudoTouchIDTests: XCTestCase {
    func testReadsTheConfiguration() {
        XCTAssertFalse(SudoTouchID.isEnabled(config: nil))
        XCTAssertFalse(SudoTouchID.isEnabled(config: ""))
        // The template macOS ships: the line is commented out.
        XCTAssertFalse(SudoTouchID.isEnabled(config: """
            # sudo_local: local config file which survives system update and is included for sudo
            # uncomment following line to enable Touch ID for sudo
            #auth       sufficient     pam_tid.so
            """))
        XCTAssertTrue(SudoTouchID.isEnabled(config: "auth       sufficient     pam_tid.so\n"))
        XCTAssertTrue(SudoTouchID.isEnabled(config: "  auth\tsufficient\tpam_tid.so"))
        XCTAssertTrue(SudoTouchID.isEnabled(config: """
            auth       optional       /opt/homebrew/lib/pam/pam_reattach.so
            auth       sufficient     pam_tid.so
            """))
        XCTAssertTrue(SudoTouchID.isEnabled(config: "auth sufficient /usr/lib/pam/pam_tid.so.2"))
        // Other modules, other PAM types and look-alikes are not Touch ID.
        XCTAssertFalse(SudoTouchID.isEnabled(config: "auth sufficient pam_smartcard.so"))
        XCTAssertFalse(SudoTouchID.isEnabled(config: "account required pam_tid.so"))
        XCTAssertFalse(SudoTouchID.isEnabled(config: "auth sufficient my_pam_tid.sox"))
    }

    /// Runs the real commands against a scratch file (without sudo), to check
    /// that turning it on twice adds one line, keeps other lines, and that
    /// turning it off removes only the Touch ID line.
    func testCommandsEditOnlyTheTouchIDLine() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent("tid-\(UUID().uuidString.prefix(8))")
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: dir) }
        let file = dir.appendingPathComponent("sudo_local").path
        func local(_ cmd: String) -> String {
            cmd.replacingOccurrences(of: SudoTouchID.configPath, with: file)
                .replacingOccurrences(of: "sudo ", with: "")
        }
        func run(_ cmd: String) throws {
            let p = Process()
            p.executableURL = URL(fileURLWithPath: "/bin/sh")
            p.arguments = ["-c", cmd]
            try p.run()
            p.waitUntilExit()
            XCTAssertEqual(p.terminationStatus, 0, cmd)
        }
        func contents() -> String { (try? String(contentsOfFile: file, encoding: .utf8)) ?? "" }

        // No file yet.
        try run(local(SudoTouchID.enableCommand))
        XCTAssertTrue(SudoTouchID.isEnabled(config: contents()))
        try run(local(SudoTouchID.enableCommand))
        XCTAssertEqual(contents(), SudoTouchID.line + "\n")

        // Another line the user added is kept both ways.
        let other = "auth       optional       /opt/homebrew/lib/pam/pam_reattach.so"
        try (other + "\n").write(toFile: file, atomically: true, encoding: .utf8)
        try run(local(SudoTouchID.enableCommand))
        XCTAssertEqual(contents(), other + "\n" + SudoTouchID.line + "\n")
        try run(local(SudoTouchID.disableCommand))
        XCTAssertEqual(contents(), other + "\n")
        XCTAssertFalse(SudoTouchID.isEnabled(config: contents()))
    }

    func testCommandsUseTheSystemPath() {
        XCTAssertTrue(SudoTouchID.enableCommand.contains("sudo tee -a /etc/pam.d/sudo_local"))
        XCTAssertTrue(SudoTouchID.disableCommand.hasPrefix("sudo sed -i '' "))
        XCTAssertFalse(SudoTouchID.enableCommand.contains("\n"))
        XCTAssertTrue(SudoTouchID.disableCommand.hasSuffix(" /etc/pam.d/sudo_local"))
    }
}
