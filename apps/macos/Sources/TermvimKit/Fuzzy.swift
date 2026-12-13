import Foundation

/// Scores `text` against a typed `query` for the command palette: every
/// query character must appear in order (case-insensitive). Higher is better;
/// nil means no match. Matches at the start, at word starts and in runs
/// score higher.
public func fuzzyScore(_ query: String, _ text: String) -> Int? {
    let q = Array(query.lowercased().filter { !$0.isWhitespace })
    if q.isEmpty { return 0 }
    let t = Array(text.lowercased())
    var score = 0
    var qi = 0
    var prev = -2
    for (i, c) in t.enumerated() where qi < q.count && c == q[qi] {
        var s = 1
        if i == prev + 1 { s += 5 } // consecutive
        if i == 0 {
            s += 8
        } else if !t[i - 1].isLetter && !t[i - 1].isNumber {
            s += 6 // word start
        }
        score += s
        prev = i
        qi += 1
    }
    guard qi == q.count else { return nil }
    return score * 100 - t.count // prefer shorter texts on ties
}
