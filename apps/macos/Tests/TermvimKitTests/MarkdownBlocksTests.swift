import XCTest
@testable import TermvimKit

final class MarkdownBlocksTests: XCTestCase {
    func testParagraphsHeadingsAndLists() {
        let blocks = MarkdownBlock.parse("""
        I'll look first.
        Then set it up.

        ## What I'll check

        - The files
          in this folder
        - A `build` directory
          - nested
        1. List the files
        2) Create the output
        """)
        XCTAssertEqual(blocks, [
            .paragraph("I'll look first.\nThen set it up."),
            .heading(level: 2, text: "What I'll check"),
            .item(marker: "•", text: "The files in this folder", depth: 0),
            .item(marker: "•", text: "A `build` directory", depth: 0),
            .item(marker: "•", text: "nested", depth: 1),
            .item(marker: "1.", text: "List the files", depth: 0),
            .item(marker: "2.", text: "Create the output", depth: 0),
        ])
    }

    func testCodeKeepsItsLines() {
        let blocks = MarkdownBlock.parse("Run:\n```sh\nls -la\n  mkdir -p build\n\n# not a heading\n```\nDone.")
        XCTAssertEqual(blocks, [
            .paragraph("Run:"),
            .code(language: "sh", text: "ls -la\n  mkdir -p build\n\n# not a heading"),
            .paragraph("Done."),
        ])
    }

    func testStreamingInsideAFenceShowsCodeSoFar() {
        XCTAssertEqual(MarkdownBlock.parse("```\nnpm ru"), [.code(language: "", text: "npm ru")])
    }

    func testQuotesTablesAndRules() {
        let blocks = MarkdownBlock.parse("> careful\n> here\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n---\nend")
        XCTAssertEqual(blocks, [
            .quote("careful\nhere"),
            .code(language: "", text: "| a | b |\n|---|---|\n| 1 | 2 |"),
            .paragraph("end"),
        ])
    }

    func testThingsThatOnlyLookLikeMarkdown() {
        // No space after the marker: not a heading, not a list.
        XCTAssertEqual(MarkdownBlock.parse("#hashtag\n-flag\n2024.10 release"), [.paragraph("#hashtag\n-flag\n2024.10 release")])
        XCTAssertEqual(MarkdownBlock.parse(""), [])
    }
}
