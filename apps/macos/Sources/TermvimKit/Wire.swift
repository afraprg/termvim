import Foundation

/// Binary frame opcodes; see docs/protocol.md.
public enum FrameOp: UInt8, Sendable {
    case output = 0x01
    case input = 0x02
    case snapshot = 0x03
    case resize = 0x04
}

/// A decoded binary frame from the core.
public enum Frame: Equatable, Sendable {
    /// Terminal output starting at `offset` in the session's output stream.
    case output(ch: UInt32, offset: UInt64, data: [UInt8])
    /// A full redraw of the session at `cols`x`rows`; output resumes at `offset`.
    case snapshot(ch: UInt32, offset: UInt64, cols: Int, rows: Int, data: [UInt8])
    /// The PTY size changed.
    case resize(ch: UInt32, cols: Int, rows: Int)

    public var channel: UInt32 {
        switch self {
        case let .output(ch, _, _), let .snapshot(ch, _, _, _, _), let .resize(ch, _, _):
            return ch
        }
    }
}

public enum WireError: Error, Equatable {
    case truncated
    case unknownOpcode(UInt8)
    case frameTooLarge(Int)
}

/// Encoding and decoding of the binary terminal frames and the IPC framing.
public enum Wire {
    /// Largest input payload the core accepts in one frame.
    public static let maxInputPayload = 64 * 1024
    /// Largest IPC frame the core sends or accepts.
    public static let maxIPCFrame = 16 * 1024 * 1024

    public static func decodeFrame<C: RandomAccessCollection>(_ b: C) throws -> Frame where C.Element == UInt8, C.Index == Int {
        let s = b.startIndex
        guard b.count >= 5 else { throw WireError.truncated }
        guard let op = FrameOp(rawValue: b[s]) else { throw WireError.unknownOpcode(b[s]) }
        let ch = readU32(b, s + 1)
        switch op {
        case .output:
            guard b.count >= 13 else { throw WireError.truncated }
            return .output(ch: ch, offset: readU64(b, s + 5), data: Array(b[(s + 13)...]))
        case .snapshot:
            guard b.count >= 17 else { throw WireError.truncated }
            return .snapshot(ch: ch, offset: readU64(b, s + 5),
                             cols: Int(readU16(b, s + 13)), rows: Int(readU16(b, s + 15)),
                             data: Array(b[(s + 17)...]))
        case .resize:
            guard b.count >= 9 else { throw WireError.truncated }
            return .resize(ch: ch, cols: Int(readU16(b, s + 5)), rows: Int(readU16(b, s + 7)))
        case .input:
            throw WireError.unknownOpcode(op.rawValue) // never sent by the core
        }
    }

    /// Encodes one INPUT frame. Callers split payloads larger than `maxInputPayload`.
    public static func encodeInput<C: Collection>(ch: UInt32, bytes: C) -> [UInt8] where C.Element == UInt8 {
        var out = [UInt8]()
        out.reserveCapacity(5 + bytes.count)
        out.append(FrameOp.input.rawValue)
        appendU32(&out, ch)
        out.append(contentsOf: bytes)
        return out
    }

    /// IPC message kinds.
    public enum IPCKind: UInt8, Sendable {
        case json = 0x01
        case binary = 0x02
    }

    /// Frames one IPC message: [u32 BE length = 1 + payload][u8 kind][payload].
    public static func encodeIPC(kind: IPCKind, payload: [UInt8]) -> [UInt8] {
        var out = [UInt8]()
        out.reserveCapacity(5 + payload.count)
        appendU32(&out, UInt32(payload.count + 1))
        out.append(kind.rawValue)
        out.append(contentsOf: payload)
        return out
    }

    static func readU16<C: RandomAccessCollection>(_ b: C, _ i: Int) -> UInt16 where C.Element == UInt8, C.Index == Int {
        UInt16(b[i]) << 8 | UInt16(b[i + 1])
    }

    static func readU32<C: RandomAccessCollection>(_ b: C, _ i: Int) -> UInt32 where C.Element == UInt8, C.Index == Int {
        UInt32(b[i]) << 24 | UInt32(b[i + 1]) << 16 | UInt32(b[i + 2]) << 8 | UInt32(b[i + 3])
    }

    static func readU64<C: RandomAccessCollection>(_ b: C, _ i: Int) -> UInt64 where C.Element == UInt8, C.Index == Int {
        var v: UInt64 = 0
        for k in 0..<8 { v = v << 8 | UInt64(b[i + k]) }
        return v
    }

    static func appendU32(_ out: inout [UInt8], _ v: UInt32) {
        out.append(UInt8(truncatingIfNeeded: v >> 24))
        out.append(UInt8(truncatingIfNeeded: v >> 16))
        out.append(UInt8(truncatingIfNeeded: v >> 8))
        out.append(UInt8(truncatingIfNeeded: v))
    }
}

/// Incremental decoder for the IPC byte stream.
public struct IPCFrameDecoder {
    private var buf: [UInt8] = []
    private var start = 0

    public init() {}

    public mutating func append<C: Collection>(_ bytes: C) where C.Element == UInt8 {
        buf.append(contentsOf: bytes)
    }

    /// Returns the next complete message, or nil when more bytes are needed.
    public mutating func next() throws -> (Wire.IPCKind, ArraySlice<UInt8>)? {
        let avail = buf.count - start
        guard avail >= 5 else { compact(); return nil }
        let n = Int(Wire.readU32(buf, start))
        guard n >= 1, n <= Wire.maxIPCFrame else { throw WireError.frameTooLarge(n) }
        guard avail >= 4 + n else { compact(); return nil }
        guard let kind = Wire.IPCKind(rawValue: buf[start + 4]) else { throw WireError.unknownOpcode(buf[start + 4]) }
        let payload = buf[(start + 5)..<(start + 4 + n)]
        start += 4 + n
        return (kind, payload)
    }

    private mutating func compact() {
        if start > 0 && (start == buf.count || start > 1 << 16) {
            buf.removeSubrange(0..<start)
            start = 0
        }
    }
}
