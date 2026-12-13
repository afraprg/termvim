import Foundation

/// Turns raw terminal output into complete lines of plain text, for speaking
/// new output with VoiceOver. Escape sequences are dropped; a bare carriage
/// return starts the line over (progress bars keep their last state); a line
/// is reported once its newline arrives. Input may be split anywhere,
/// including inside an escape sequence or a UTF-8 character.
public struct OutputLines {
    private enum State { case text, esc, escIntermediate, csi, osc, oscEsc, string, stringEsc }

    private var state = State.text
    private var line: [UInt8] = []
    private var pendingCR = false
    private let maxLine = 4096

    public init() {}

    public mutating func reset() {
        state = .text
        line.removeAll()
        pendingCR = false
    }

    /// Feeds output and returns the lines it completed, trimmed, without
    /// blank lines.
    public mutating func feed<S: Sequence>(_ bytes: S) -> [String] where S.Element == UInt8 {
        var out: [String] = []
        for b in bytes {
            switch state {
            case .text:
                text(b, &out)
            case .esc:
                switch b {
                case 0x5B: state = .csi // [
                case 0x5D: state = .osc // ]
                case 0x50, 0x58, 0x5E, 0x5F: state = .string // P X ^ _
                case 0x20...0x2F: state = .escIntermediate
                default: state = .text // two-byte sequence (ESC 7, ESC M, …)
                }
            case .escIntermediate:
                if !(0x20...0x2F).contains(b) { state = .text }
            case .csi:
                if (0x40...0x7E).contains(b) { state = .text }
            case .osc:
                if b == 0x07 { state = .text } else if b == 0x1B { state = .oscEsc }
            case .oscEsc:
                state = b == 0x5C ? .text : .osc
            case .string:
                if b == 0x1B { state = .stringEsc } else if b == 0x07 { state = .text }
            case .stringEsc:
                state = b == 0x5C ? .text : .string
            }
        }
        return out
    }

    private mutating func text(_ b: UInt8, _ out: inout [String]) {
        if pendingCR {
            pendingCR = false
            if b != 0x0A { line.removeAll() } // bare CR: the line is redrawn
        }
        switch b {
        case 0x1B:
            state = .esc
        case 0x0A, 0x0B, 0x0C:
            let s = String(decoding: line, as: UTF8.self).trimmingCharacters(in: .whitespaces)
            line.removeAll(keepingCapacity: true)
            if !s.isEmpty { out.append(s) }
        case 0x0D:
            pendingCR = true
        case 0x08:
            // Drop the last character, including its UTF-8 continuation bytes.
            while let last = line.popLast(), last & 0xC0 == 0x80 {}
        case 0x09:
            append(0x20)
        case 0x00...0x1F, 0x7F:
            break
        default:
            append(b)
        }
    }

    private mutating func append(_ b: UInt8) {
        if line.count < maxLine { line.append(b) }
    }
}
