/**
 * The block structure of an assistant message: enough Markdown to show what
 * models write (paragraphs, headings, lists, code, quotes) without a full
 * parser. Same rules as the Mac app's MarkdownBlocks.swift. The text is model
 * output: nothing here interprets it beyond layout, and nothing becomes HTML.
 */
export type MarkdownBlock =
  | { kind: 'paragraph'; text: string }
  | { kind: 'heading'; level: number; text: string }
  | { kind: 'item'; marker: string; text: string; depth: number }
  | { kind: 'code'; language: string; text: string }
  | { kind: 'quote'; text: string };

function heading(t: string): MarkdownBlock | null {
  const m = /^(#{1,6}) +(.*)$/.exec(t);
  return m ? { kind: 'heading', level: m[1].length, text: m[2].trim() } : null;
}

function item(line: string): MarkdownBlock | null {
  const lead = /^[ \t]*/.exec(line)![0];
  const indent = [...lead].reduce((n, c) => n + (c === '\t' ? 4 : 1), 0);
  const depth = Math.min(3, Math.floor(indent / 2));
  const t = line.slice(lead.length);
  let m = /^[-*+] +(.+)$/.exec(t);
  if (m) return { kind: 'item', marker: '•', text: m[1].trim(), depth };
  m = /^(\d{1,3})[.)] +(.+)$/.exec(t);
  if (m) return { kind: 'item', marker: `${m[1]}.`, text: m[2].trim(), depth };
  return null;
}

export function parseMarkdown(source: string): MarkdownBlock[] {
  const out: MarkdownBlock[] = [];
  let para: string[] = [];
  let quote: string[] = [];
  let table: string[] = [];
  let code: { lang: string; lines: string[] } | null = null;

  const flush = () => {
    if (para.length) out.push({ kind: 'paragraph', text: para.join('\n') });
    if (quote.length) out.push({ kind: 'quote', text: quote.join('\n') });
    if (table.length) out.push({ kind: 'code', language: '', text: table.join('\n') });
    para = [];
    quote = [];
    table = [];
  };

  for (const line of source.replace(/\r\n/g, '\n').split('\n')) {
    const trimmed = line.trim();
    if (code) {
      if (trimmed.startsWith('```')) {
        out.push({ kind: 'code', language: code.lang, text: code.lines.join('\n') });
        code = null;
      } else {
        code.lines.push(line);
      }
      continue;
    }
    if (trimmed.startsWith('```')) {
      flush();
      code = { lang: trimmed.slice(3).trim(), lines: [] };
      continue;
    }
    if (!trimmed) {
      flush();
      continue;
    }
    const h = heading(trimmed);
    if (h) {
      flush();
      out.push(h);
      continue;
    }
    const li = item(line);
    if (li) {
      flush();
      out.push(li);
      continue;
    }
    if (trimmed.startsWith('>')) {
      if (para.length || table.length) flush();
      quote.push(trimmed.slice(1).trim());
      continue;
    }
    // A table keeps its columns in fixed-width type.
    if (trimmed.startsWith('|')) {
      if (para.length || quote.length) flush();
      table.push(trimmed);
      continue;
    }
    if (trimmed.length >= 3 && /^[-*_]+$/.test(trimmed)) {
      flush(); // a rule
      continue;
    }
    // An indented line after a list item continues it.
    const last = out[out.length - 1];
    if (line.startsWith('  ') && !para.length && !quote.length && !table.length && last?.kind === 'item') {
      out[out.length - 1] = { ...last, text: `${last.text} ${trimmed}` };
      continue;
    }
    if (quote.length || table.length) flush();
    para.push(trimmed);
  }
  // Still streaming inside a fence: show what there is as code.
  if (code) out.push({ kind: 'code', language: code.lang, text: code.lines.join('\n') });
  flush();
  return out;
}

/** A run of inline text. Links carry no href: the address is shown, not followed. */
export type InlineRun = { text: string; style?: 'code' | 'bold' | 'italic' };

const inlinePattern = /`([^`\n]+)`|\*\*([^*\n]+)\*\*|__([^_\n]+)__|\*([^*\s][^*\n]*)\*|\[([^\]\n]+)\]\(([^)\s]+)\)/g;

export function parseInline(text: string): InlineRun[] {
  const runs: InlineRun[] = [];
  let at = 0;
  for (const m of text.matchAll(inlinePattern)) {
    if (m.index > at) runs.push({ text: text.slice(at, m.index) });
    if (m[1] !== undefined) runs.push({ text: m[1], style: 'code' });
    else if (m[2] !== undefined || m[3] !== undefined) runs.push({ text: m[2] ?? m[3], style: 'bold' });
    else if (m[4] !== undefined) runs.push({ text: m[4], style: 'italic' });
    // Show where a link goes instead of hiding the address behind its words.
    else runs.push({ text: m[5] === m[6] ? m[5] : `${m[5]} (${m[6]})` });
    at = m.index + m[0].length;
  }
  if (at < text.length) runs.push({ text: text.slice(at) });
  return runs;
}
