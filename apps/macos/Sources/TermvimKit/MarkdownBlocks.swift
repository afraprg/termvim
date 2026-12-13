import Foundation

/// The block structure of an assistant message: enough Markdown to show
/// what models write (paragraphs, headings, lists, code, quotes) without a
/// full parser. Inline styles are left in the text for the view to render.
/// The text is model output: nothing here interprets it beyond layout.
public enum MarkdownBlock: Equatable, Sendable {
    case paragraph(String)
    case heading(level: Int, text: String)
    /// A list item. `marker` is "•" or "1.", `depth` its nesting (0…3).
    case item(marker: String, text: String, depth: Int)
    case code(language: String, text: String)
    case quote(String)

    public static func parse(_ source: String) -> [MarkdownBlock] {
        var out: [MarkdownBlock] = []
        var para: [String] = []
        var quote: [String] = []
        var table: [String] = []
        var code: (lang: String, lines: [String])?

        func flush() {
            if !para.isEmpty { out.append(.paragraph(para.joined(separator: "\n"))); para = [] }
            if !quote.isEmpty { out.append(.quote(quote.joined(separator: "\n"))); quote = [] }
            if !table.isEmpty { out.append(.code(language: "", text: table.joined(separator: "\n"))); table = [] }
        }

        for raw in source.replacingOccurrences(of: "\r\n", with: "\n").split(separator: "\n", omittingEmptySubsequences: false) {
            let line = String(raw)
            let trimmed = line.trimmingCharacters(in: .whitespaces)
            if var c = code {
                if trimmed.hasPrefix("```") {
                    out.append(.code(language: c.lang, text: c.lines.joined(separator: "\n")))
                    code = nil
                } else {
                    c.lines.append(line)
                    code = c
                }
                continue
            }
            if trimmed.hasPrefix("```") {
                flush()
                code = (String(trimmed.dropFirst(3)).trimmingCharacters(in: .whitespaces), [])
                continue
            }
            if trimmed.isEmpty { flush(); continue }
            if let h = heading(trimmed) { flush(); out.append(h); continue }
            if let i = item(line) { flush(); out.append(i); continue }
            if trimmed.hasPrefix(">") {
                if !para.isEmpty || !table.isEmpty { flush() }
                quote.append(String(trimmed.dropFirst()).trimmingCharacters(in: .whitespaces))
                continue
            }
            // A table keeps its columns in fixed-width type.
            if trimmed.hasPrefix("|") {
                if !para.isEmpty || !quote.isEmpty { flush() }
                table.append(trimmed)
                continue
            }
            if trimmed.allSatisfy({ $0 == "-" || $0 == "*" || $0 == "_" }) && trimmed.count >= 3 { flush(); continue } // a rule
            // An indented line after a list item continues it.
            if line.hasPrefix("  "), para.isEmpty, quote.isEmpty, table.isEmpty,
               case let .item(marker, text, depth)? = out.last {
                out[out.count - 1] = .item(marker: marker, text: text + " " + trimmed, depth: depth)
                continue
            }
            if !quote.isEmpty || !table.isEmpty { flush() }
            para.append(trimmed)
        }
        // Still streaming inside a fence: show what there is as code.
        if let c = code { out.append(.code(language: c.lang, text: c.lines.joined(separator: "\n"))) }
        flush()
        return out
    }

    private static func heading(_ t: String) -> MarkdownBlock? {
        let hashes = t.prefix { $0 == "#" }.count
        guard (1...6).contains(hashes) else { return nil }
        let rest = t.dropFirst(hashes)
        guard rest.first == " " else { return nil }
        return .heading(level: hashes, text: rest.trimmingCharacters(in: .whitespaces))
    }

    private static func item(_ line: String) -> MarkdownBlock? {
        let indent = line.prefix { $0 == " " || $0 == "\t" }.reduce(0) { $0 + ($1 == "\t" ? 4 : 1) }
        let t = line.drop { $0 == " " || $0 == "\t" }
        let depth = min(3, indent / 2)
        if let f = t.first, "-*+".contains(f), t.dropFirst().first == " " {
            let text = t.dropFirst(2).trimmingCharacters(in: .whitespaces)
            return text.isEmpty ? nil : .item(marker: "•", text: text, depth: depth)
        }
        let digits = t.prefix { $0.isASCII && $0.isNumber }
        guard !digits.isEmpty, digits.count <= 3 else { return nil }
        let after = t.dropFirst(digits.count)
        guard let p = after.first, p == "." || p == ")", after.dropFirst().first == " " else { return nil }
        let text = after.dropFirst(2).trimmingCharacters(in: .whitespaces)
        return text.isEmpty ? nil : .item(marker: "\(digits).", text: text, depth: depth)
    }
}
