import { describe, expect, it } from 'vitest';
import { parseInline, parseMarkdown } from './markdown';

describe('parseMarkdown', () => {
  it('reads paragraphs, headings and lists', () => {
    const blocks = parseMarkdown(
      ["I'll look first.", 'Then set it up.', '', "## What I'll check", '', '- The files', '  in this folder', '- A `build` directory', '  - nested', '1. List the files', '2) Create the output'].join('\n'),
    );
    expect(blocks).toEqual([
      { kind: 'paragraph', text: "I'll look first.\nThen set it up." },
      { kind: 'heading', level: 2, text: "What I'll check" },
      { kind: 'item', marker: '•', text: 'The files in this folder', depth: 0 },
      { kind: 'item', marker: '•', text: 'A `build` directory', depth: 0 },
      { kind: 'item', marker: '•', text: 'nested', depth: 1 },
      { kind: 'item', marker: '1.', text: 'List the files', depth: 0 },
      { kind: 'item', marker: '2.', text: 'Create the output', depth: 0 },
    ]);
  });

  it('keeps the lines of a code block', () => {
    expect(parseMarkdown('Run:\n```sh\nls -la\n  mkdir -p build\n\n# not a heading\n```\nDone.')).toEqual([
      { kind: 'paragraph', text: 'Run:' },
      { kind: 'code', language: 'sh', text: 'ls -la\n  mkdir -p build\n\n# not a heading' },
      { kind: 'paragraph', text: 'Done.' },
    ]);
  });

  it('shows the code so far while a fence is still streaming', () => {
    expect(parseMarkdown('```\nnpm ru')).toEqual([{ kind: 'code', language: '', text: 'npm ru' }]);
  });

  it('reads quotes, tables and rules', () => {
    expect(parseMarkdown('> careful\n> here\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n---\nend')).toEqual([
      { kind: 'quote', text: 'careful\nhere' },
      { kind: 'code', language: '', text: '| a | b |\n|---|---|\n| 1 | 2 |' },
      { kind: 'paragraph', text: 'end' },
    ]);
  });

  it('leaves text that only looks like Markdown alone', () => {
    expect(parseMarkdown('#hashtag\n-flag\n2024.10 release')).toEqual([{ kind: 'paragraph', text: '#hashtag\n-flag\n2024.10 release' }]);
    expect(parseMarkdown('')).toEqual([]);
  });
});

describe('parseInline', () => {
  it('styles code, bold and italic', () => {
    expect(parseInline('Run `ls -la` with **no network**, *please*.')).toEqual([
      { text: 'Run ' },
      { text: 'ls -la', style: 'code' },
      { text: ' with ' },
      { text: 'no network', style: 'bold' },
      { text: ', ' },
      { text: 'please', style: 'italic' },
      { text: '.' },
    ]);
  });

  it('shows where a link goes and never makes one', () => {
    expect(parseInline('See [the docs](https://example.com/x) now')).toEqual([{ text: 'See ' }, { text: 'the docs (https://example.com/x)' }, { text: ' now' }]);
  });

  it('leaves stars in code and arithmetic alone', () => {
    expect(parseInline('`a * b` and 2 * 3 * 4')).toEqual([{ text: 'a * b', style: 'code' }, { text: ' and 2 * 3 * 4' }]);
  });
});
