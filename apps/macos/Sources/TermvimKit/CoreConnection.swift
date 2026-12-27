import Foundation

/// An error reported by the core in a response.
public struct CoreError: Error, LocalizedError, Equatable, Sendable {
    public var code: String
    public var message: String

    public init(code: String, message: String) {
        self.code = code
        self.message = message
    }

    public var errorDescription: String? { message }

    public static let closed = CoreError(code: "offline", message: "The terminal core is not connected.")
    public static func timeout(_ t: String) -> CoreError { CoreError(code: "timeout", message: "\(t) timed out") }
}

/// A connection to the terminal core over its private Unix socket.
///
/// Requests are JSON; terminal data travels as binary frames. Responses and
/// events are parsed on a dedicated reader thread; `onEvent`, `onFrame` and
/// `onClose` are invoked on that thread, so receivers hop to their own
/// queues. All public methods are thread-safe.
public final class CoreConnection: @unchecked Sendable {
    public typealias EventHandler = @Sendable (_ name: String, _ data: Data?) -> Void
    public typealias FrameHandler = @Sendable (Frame) -> Void

    private let fd: Int32
    private let writeQueue = DispatchQueue(label: "termvim.ipc.write")
    private let lock = NSLock()
    private var nextID = 1
    private var pending: [Int: (Result<Data?, Error>) -> Void] = [:]
    private var closed = false
    private var handlers: (event: EventHandler?, frame: FrameHandler?, close: (@Sendable (Error?) -> Void)?) = (nil, nil, nil)

    private init(fd: Int32) {
        self.fd = fd
    }

    /// Connects to the socket at `path`. Call `start` after installing handlers.
    public static func connect(socketPath path: String) throws -> CoreConnection {
        let fd = socket(AF_UNIX, SOCK_STREAM, 0)
        guard fd >= 0 else { throw posixError("socket") }
        var on: Int32 = 1
        setsockopt(fd, SOL_SOCKET, SO_NOSIGPIPE, &on, socklen_t(MemoryLayout<Int32>.size))
        var addr = sockaddr_un()
        addr.sun_family = sa_family_t(AF_UNIX)
        let bytes = Array(path.utf8)
        let cap = MemoryLayout.size(ofValue: addr.sun_path)
        guard bytes.count < cap else {
            Darwin.close(fd)
            throw CoreError(code: "bad_request", message: "socket path too long")
        }
        withUnsafeMutableBytes(of: &addr.sun_path) { raw in
            raw.copyBytes(from: bytes)
            raw[bytes.count] = 0
        }
        addr.sun_len = UInt8(MemoryLayout<sockaddr_un>.size)
        let rc = withUnsafePointer(to: &addr) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.connect(fd, $0, socklen_t(MemoryLayout<sockaddr_un>.size))
            }
        }
        guard rc == 0 else {
            let err = posixError("connect")
            Darwin.close(fd)
            throw err
        }
        return CoreConnection(fd: fd)
    }

    /// Installs handlers and starts the reader thread.
    public func start(onEvent: EventHandler?, onFrame: FrameHandler?, onClose: (@Sendable (Error?) -> Void)?) {
        lock.lock()
        handlers = (onEvent, onFrame, onClose)
        lock.unlock()
        let t = Thread { [self] in readLoop() }
        t.name = "termvim.ipc.read"
        t.qualityOfService = .userInteractive
        t.start()
    }

    /// Authenticates with the token the core wrote to its private token file.
    @discardableResult
    public func hello(token: String, client: String = "Termvim for macOS") async throws -> HelloInfo {
        try await call("hello", ["token": token, "client": client], as: HelloInfo.self)
    }

    /// Sends a request and returns the raw JSON of the response's `data`.
    public func call(_ t: String, _ data: [String: Any]? = nil, timeout: TimeInterval = 15) async throws -> Data? {
        try await withCheckedThrowingContinuation { (cont: CheckedContinuation<Data?, Error>) in
            send(t, data, timeout: timeout) { cont.resume(with: $0) }
        }
    }

    /// Sends a request and decodes the response's `data`.
    public func call<T: Decodable>(_ t: String, _ data: [String: Any]? = nil, as: T.Type, timeout: TimeInterval = 15) async throws -> T {
        try Self.decode(try await call(t, data, timeout: timeout), t)
    }

    private static func decode<T: Decodable>(_ raw: Data?, _ t: String) throws -> T {
        do {
            return try JSONDecoder().decode(T.self, from: raw ?? Data("null".utf8))
        } catch {
            throw CoreError(code: "internal", message: "Unexpected response to \(t): \(error)")
        }
    }

    /// Sends a request and hands over the decoded response before any later
    /// event or frame is read. `attach` needs this: the channel's first frame
    /// follows the response at once, and is lost if nobody listens yet.
    public func send<T: Decodable>(_ t: String, _ data: [String: Any]? = nil, as: T.Type, timeout: TimeInterval = 15,
                                   completion: @escaping (Result<T, Error>) -> Void) {
        send(t, data, timeout: timeout) { r in
            completion(r.flatMap { raw in Result { try Self.decode(raw, t) } })
        }
    }

    /// Callback form of `call`, usable from any thread.
    public func send(_ t: String, _ data: [String: Any]?, timeout: TimeInterval = 15,
                     completion: @escaping (Result<Data?, Error>) -> Void) {
        lock.lock()
        if closed {
            lock.unlock()
            completion(.failure(CoreError.closed))
            return
        }
        let id = nextID
        nextID += 1
        pending[id] = completion
        lock.unlock()

        let body: Data
        do {
            var msg: [String: Any] = ["t": t, "id": id]
            if let data { msg["data"] = data }
            body = try JSONSerialization.data(withJSONObject: msg)
        } catch {
            _ = takePending(id)
            completion(.failure(CoreError(code: "bad_request", message: "Cannot encode \(t)")))
            return
        }
        write(Wire.encodeIPC(kind: .json, payload: Array(body)))
        DispatchQueue.global().asyncAfter(deadline: .now() + timeout) { [weak self] in
            self?.takePending(id)?(.failure(CoreError.timeout(t)))
        }
    }

    /// Sends terminal input on a channel, split into frames the core accepts.
    public func sendInput<C: Collection>(ch: UInt32, bytes: C) where C.Element == UInt8 {
        let all = Array(bytes)
        var i = 0
        while i < all.count {
            let end = min(i + Wire.maxInputPayload, all.count)
            write(Wire.encodeIPC(kind: .binary, payload: Wire.encodeInput(ch: ch, bytes: all[i..<end])))
            i = end
        }
    }

    public var isClosed: Bool {
        lock.lock()
        defer { lock.unlock() }
        return closed
    }

    /// Closes the connection. Pending requests fail with `CoreError.closed`.
    public func close() {
        // On the write queue so it can never touch a descriptor number that
        // the reader already closed and the system reused.
        writeQueue.async { [self] in
            if !isClosed { shutdown(fd, SHUT_RDWR) } // wakes the reader, which finishes the close
        }
    }

    // MARK: - internals

    @discardableResult
    private func takePending(_ id: Int) -> ((Result<Data?, Error>) -> Void)? {
        lock.lock()
        defer { lock.unlock() }
        return pending.removeValue(forKey: id)
    }

    private func write(_ bytes: [UInt8]) {
        writeQueue.async { [self] in
            if isClosed { return }
            var off = 0
            while off < bytes.count {
                let n = bytes.withUnsafeBytes { Darwin.write(fd, $0.baseAddress! + off, bytes.count - off) }
                if n < 0 {
                    if errno == EINTR { continue }
                    shutdown(fd, SHUT_RDWR)
                    return
                }
                off += n
            }
        }
    }

    private func readLoop() {
        var decoder = IPCFrameDecoder()
        var buf = [UInt8](repeating: 0, count: 256 * 1024)
        var failure: Error?
        loop: while true {
            let n = buf.withUnsafeMutableBytes { read(fd, $0.baseAddress!, $0.count) }
            if n < 0 {
                if errno == EINTR { continue }
                failure = posixError("read")
                break
            }
            if n == 0 { break }
            decoder.append(buf[0..<n])
            do {
                while let (kind, payload) = try decoder.next() {
                    switch kind {
                    case .json: handleJSON(payload)
                    case .binary:
                        if let f = try? Wire.decodeFrame(payload) {
                            lock.lock()
                            let h = handlers.frame
                            lock.unlock()
                            h?(f)
                        }
                    }
                }
            } catch {
                failure = error
                break loop
            }
        }
        lock.lock()
        closed = true
        let waiting = pending
        pending = [:]
        let onClose = handlers.close
        handlers = (nil, nil, nil)
        lock.unlock()
        writeQueue.sync { _ = Darwin.close(fd) } // after this, queued writes see `closed`
        for (_, c) in waiting { c(.failure(CoreError.closed)) }
        onClose?(failure)
    }

    private func handleJSON(_ payload: ArraySlice<UInt8>) {
        guard let obj = try? JSONSerialization.jsonObject(with: Data(payload)) as? [String: Any],
              let t = obj["t"] as? String else { return }
        let rawData: Data? = obj["data"].flatMap { v in
            v is NSNull ? nil : try? JSONSerialization.data(withJSONObject: v, options: [.fragmentsAllowed])
        }
        if t == "res" {
            guard let id = obj["id"] as? Int, let c = takePending(id) else { return }
            if obj["ok"] as? Bool == true {
                c(.success(rawData))
            } else {
                let e = obj["error"] as? [String: Any]
                c(.failure(CoreError(code: e?["code"] as? String ?? "internal",
                                     message: e?["message"] as? String ?? "Request failed")))
            }
        } else if t == "ev", let name = obj["ev"] as? String {
            lock.lock()
            let h = handlers.event
            lock.unlock()
            h?(name, rawData)
        }
    }
}

func posixError(_ op: String) -> CoreError {
    CoreError(code: "unavailable", message: "\(op): \(String(cString: strerror(errno)))")
}
