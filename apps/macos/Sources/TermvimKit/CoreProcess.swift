import Foundation

/// Where to reach a running core.
public struct CoreEndpoint: Sendable, Equatable {
    public var socketPath: String
    public var token: String
    public var pid: Int32?
    public var version: String?
}

/// Starts and supervises the `termvimd` sidecar.
///
/// The core runs as the current user (it refuses to run as root). Its stdin
/// is a pipe held by this process, so the core shuts down cleanly when the
/// app exits for any reason, including a crash.
public final class CoreProcess: @unchecked Sendable {
    public let executable: URL
    public let dataDir: URL
    public let webRoot: URL?
    public private(set) var process: Process?
    private var stdinPipe: Pipe?
    public var onExit: (@Sendable (Int32) -> Void)?

    public init(executable: URL, dataDir: URL, webRoot: URL?) {
        self.executable = executable
        self.dataDir = dataDir
        self.webRoot = webRoot
    }

    /// Default data directory: ~/Library/Application Support/Termvim.
    public static var defaultDataDir: URL {
        FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask)[0]
            .appendingPathComponent("Termvim", isDirectory: true)
    }

    /// Finds the core binary: inside the app bundle when packaged, otherwise
    /// TERMVIM_CORE (development) or the repository's build directory.
    public static func locateExecutable(bundle: Bundle = .main) -> URL? {
        let fm = FileManager.default
        var candidates: [URL] = []
        if let env = ProcessInfo.processInfo.environment["TERMVIM_CORE"], !env.isEmpty {
            candidates.append(URL(fileURLWithPath: env))
        }
        if let exe = bundle.executableURL {
            candidates.append(exe.deletingLastPathComponent().appendingPathComponent("termvimd"))
            // swift run from apps/macos: .build/<config>/Termvim -> repo/build/termvimd
            var dir = exe.deletingLastPathComponent()
            for _ in 0..<6 {
                candidates.append(dir.appendingPathComponent("build/termvimd"))
                dir = dir.deletingLastPathComponent()
            }
        }
        return candidates.first { fm.isExecutableFile(atPath: $0.path) }
    }

    /// Finds the built web client: bundled Resources/web, TERMVIM_WEB, or apps/web/dist.
    public static func locateWebRoot(bundle: Bundle = .main) -> URL? {
        let fm = FileManager.default
        var candidates: [URL] = []
        if let env = ProcessInfo.processInfo.environment["TERMVIM_WEB"], !env.isEmpty {
            candidates.append(URL(fileURLWithPath: env))
        }
        if let res = bundle.resourceURL {
            candidates.append(res.appendingPathComponent("web"))
        }
        if let exe = bundle.executableURL {
            var dir = exe.deletingLastPathComponent()
            for _ in 0..<6 {
                candidates.append(dir.appendingPathComponent("apps/web/dist"))
                dir = dir.deletingLastPathComponent()
            }
        }
        return candidates.first { fm.fileExists(atPath: $0.appendingPathComponent("index.html").path) }
    }

    /// Launches the core and waits for its ready line. If a core is already
    /// running for this data directory (for example a second app instance
    /// during development), its endpoint is returned instead.
    public func start(timeout: TimeInterval = 10) throws -> CoreEndpoint {
        let fm = FileManager.default
        try fm.createDirectory(at: dataDir, withIntermediateDirectories: true,
                               attributes: [.posixPermissions: 0o700])
        let logDir = dataDir.appendingPathComponent("logs", isDirectory: true)
        try? fm.createDirectory(at: logDir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700])
        let logURL = logDir.appendingPathComponent("core.log")
        rotateLog(logURL)
        if !fm.fileExists(atPath: logURL.path) {
            fm.createFile(atPath: logURL.path, contents: nil, attributes: [.posixPermissions: 0o600])
        }

        let p = Process()
        p.executableURL = executable
        var args = ["--data-dir", dataDir.path, "--watch-stdin"]
        if let webRoot { args += ["--web-root", webRoot.path] }
        p.arguments = args
        let inPipe = Pipe(), outPipe = Pipe()
        p.standardInput = inPipe
        p.standardOutput = outPipe
        // Logs are structured metadata only; terminal content is never logged.
        let logHandle = try? FileHandle(forWritingTo: logURL)
        logHandle?.seekToEndOfFile()
        p.standardError = logHandle ?? FileHandle.nullDevice
        var env = ProcessInfo.processInfo.environment
        env.removeValue(forKey: "TERMVIM_CORE")
        env.removeValue(forKey: "TERMVIM_WEB")
        p.environment = env

        let ready = ReadyLine()
        outPipe.fileHandleForReading.readabilityHandler = { h in
            let d = h.availableData
            if d.isEmpty {
                h.readabilityHandler = nil
                ready.finish(nil)
                return
            }
            ready.append(d)
        }
        p.terminationHandler = { [weak self] proc in
            ready.finish(nil)
            self?.onExit?(proc.terminationStatus)
        }
        try p.run()
        process = p
        stdinPipe = inPipe

        guard let line = ready.wait(timeout: timeout) else {
            if !p.isRunning {
                // Most likely another core owns the data directory.
                if let ep = try? Self.existingEndpoint(dataDir: dataDir) { process = nil; return ep }
                throw CoreError(code: "unavailable", message: "The terminal core exited during startup (status \(p.terminationStatus)). See \(logURL.path).")
            }
            p.terminate()
            throw CoreError(code: "unavailable", message: "The terminal core did not start in time.")
        }
        struct Ready: Decodable { var ready: Bool; var socket: String; var tokenFile: String; var pid: Int32; var version: String }
        guard let r = try? JSONDecoder().decode(Ready.self, from: Data(line.utf8)), r.ready else {
            throw CoreError(code: "unavailable", message: "Unexpected output from the terminal core.")
        }
        let token = try String(contentsOfFile: r.tokenFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)
        return CoreEndpoint(socketPath: r.socket, token: token, pid: r.pid, version: r.version)
    }

    /// Endpoint of a core already running for `dataDir`.
    public static func existingEndpoint(dataDir: URL) throws -> CoreEndpoint {
        let tokenFile = dataDir.appendingPathComponent("core.token")
        let token = try String(contentsOf: tokenFile, encoding: .utf8).trimmingCharacters(in: .whitespacesAndNewlines)
        var sock = dataDir.appendingPathComponent("core.sock").path
        if sock.utf8.count > 100 {
            sock = (NSTemporaryDirectory() as NSString).appendingPathComponent("termvim-\(getuid())/core.sock")
        }
        return CoreEndpoint(socketPath: sock, token: token, pid: nil, version: nil)
    }

    /// Asks the core to shut down (closing stdin) and waits briefly.
    public func stop(wait: TimeInterval = 5) {
        guard let p = process else { return }
        try? stdinPipe?.fileHandleForWriting.close()
        let deadline = Date().addingTimeInterval(wait)
        while p.isRunning && Date() < deadline { usleep(20_000) }
        if p.isRunning { p.terminate() }
        process = nil
    }

    private func rotateLog(_ url: URL) {
        let fm = FileManager.default
        guard let size = (try? fm.attributesOfItem(atPath: url.path))?[.size] as? Int, size > 5 << 20 else { return }
        let old = url.appendingPathExtension("1")
        try? fm.removeItem(at: old)
        try? fm.moveItem(at: url, to: old)
    }
}

/// Collects the first stdout line of the core.
private final class ReadyLine: @unchecked Sendable {
    private let lock = NSCondition()
    private var buf = Data()
    private var line: String?
    private var done = false

    func append(_ d: Data) {
        lock.lock()
        defer { lock.unlock() }
        guard line == nil else { return }
        buf.append(d)
        if let i = buf.firstIndex(of: 0x0A) {
            line = String(decoding: buf[buf.startIndex..<i], as: UTF8.self)
            done = true
            lock.broadcast()
        }
    }

    func finish(_ l: String?) {
        lock.lock()
        defer { lock.unlock() }
        if line == nil { line = l }
        done = true
        lock.broadcast()
    }

    func wait(timeout: TimeInterval) -> String? {
        lock.lock()
        defer { lock.unlock() }
        let deadline = Date().addingTimeInterval(timeout)
        while !done && lock.wait(until: deadline) {}
        return line
    }
}
