import { describe, expect, it } from 'vitest';
import { applyModifiers, consumeLatch, ctrlChar, keySequence, nextLatch } from './keys';
import { decodeFrame, encodeInput, Op } from './protocol';

const none = { ctrl: false, alt: false };

describe('keySequence', () => {
  it('honours application cursor mode', () => {
    expect(keySequence('Up', none, false)).toBe('\x1b[A');
    expect(keySequence('Up', none, true)).toBe('\x1bOA');
    expect(keySequence('Home', none, false)).toBe('\x1b[H');
  });
  it('encodes modifiers xterm-style', () => {
    expect(keySequence('Left', { ctrl: true, alt: false }, true)).toBe('\x1b[1;5D');
    expect(keySequence('Right', { ctrl: false, alt: true }, false)).toBe('\x1b[1;3C');
    expect(keySequence('PageUp', none, false)).toBe('\x1b[5~');
    expect(keySequence('PageDown', { ctrl: true, alt: false }, false)).toBe('\x1b[6;5~');
  });
  it('sends escape and tab', () => {
    expect(keySequence('Escape', none, false)).toBe('\x1b');
    expect(keySequence('Tab', none, false)).toBe('\t');
  });
});

describe('modifier latches', () => {
  it('maps ctrl combinations', () => {
    expect(ctrlChar('c')).toBe('\x03');
    expect(ctrlChar('d')).toBe('\x04');
    expect(ctrlChar('r')).toBe('\x12');
    expect(ctrlChar('[')).toBe('\x1b');
    expect(ctrlChar(' ')).toBe('\x00');
  });
  it('applies only to the first character', () => {
    expect(applyModifiers('c', { ctrl: true, alt: false })).toBe('\x03');
    expect(applyModifiers('x', { ctrl: false, alt: true })).toBe('\x1bx');
    expect(applyModifiers('ab', { ctrl: true, alt: false })).toBe('\x01b');
    expect(applyModifiers('ab', none)).toBe('ab');
  });
  it('cycles and consumes', () => {
    expect(nextLatch('off')).toBe('once');
    expect(nextLatch('once')).toBe('locked');
    expect(nextLatch('locked')).toBe('off');
    expect(consumeLatch('once')).toBe('off');
    expect(consumeLatch('locked')).toBe('locked');
  });
});

describe('protocol frames', () => {
  it('decodes output and snapshot frames', () => {
    const out = new Uint8Array([Op.Output, 0, 0, 0, 7, 0, 0, 0, 0, 0, 0, 1, 0, 104, 105]);
    const f = decodeFrame(out.buffer);
    expect(f).toMatchObject({ op: Op.Output, ch: 7, offset: 256 });
    expect(new TextDecoder().decode(f.data)).toBe('hi');
    const snap = new Uint8Array([Op.Snapshot, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 5, 0, 80, 0, 24, 65]);
    expect(decodeFrame(snap.buffer)).toMatchObject({ op: Op.Snapshot, offset: 5, cols: 80, rows: 24 });
    const rs = new Uint8Array([Op.Resize, 0, 0, 0, 2, 0, 40, 0, 20]);
    expect(decodeFrame(rs.buffer)).toMatchObject({ op: Op.Resize, ch: 2, cols: 40, rows: 20 });
  });
  it('rejects short frames', () => {
    expect(() => decodeFrame(new Uint8Array([1, 0]).buffer)).toThrow();
  });
  it('encodes input', () => {
    expect([...encodeInput(3, new Uint8Array([97]))]).toEqual([Op.Input, 0, 0, 0, 3, 97]);
  });
});

describe('terminal links', () => {
  it('opens only http(s) links, after confirmation', async () => {
    const { openTerminalLink } = await import('./terminalSession');
    const opened: string[] = [];
    const orig = window.open;
    window.open = ((u: string) => (opened.push(u), null)) as typeof window.open;
    try {
      expect(openTerminalLink('javascript:alert(1)', () => true)).toBe(false);
      expect(openTerminalLink('file:///etc/passwd', () => true)).toBe(false);
      expect(openTerminalLink('vscode://x', () => true)).toBe(false);
      expect(openTerminalLink('https://example.com/a', () => false)).toBe(false);
      expect(openTerminalLink('https://example.com/a', () => true)).toBe(true);
      expect(opened).toEqual(['https://example.com/a']);
    } finally {
      window.open = orig;
    }
  });
});
