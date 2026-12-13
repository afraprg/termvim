// Key sequences for the mobile keyboard toolbar and modifier latching.

export type ToolbarKey =
  | 'Escape' | 'Tab' | 'Up' | 'Down' | 'Left' | 'Right'
  | 'Home' | 'End' | 'PageUp' | 'PageDown';

export interface Mods {
  ctrl: boolean;
  alt: boolean;
}

/** xterm modifier parameter: 1 + shift(1) + alt(2) + ctrl(4). */
function modParam(m: Mods): number {
  return 1 + (m.alt ? 2 : 0) + (m.ctrl ? 4 : 0);
}

/**
 * Sequence for a toolbar key. appCursor is DECCKM (application cursor keys),
 * which vim/less/etc. enable.
 */
export function keySequence(key: ToolbarKey, mods: Mods, appCursor: boolean): string {
  const p = modParam(mods);
  const arrow = (c: string) => (p > 1 ? `\x1b[1;${p}${c}` : appCursor ? `\x1bO${c}` : `\x1b[${c}`);
  const tilde = (n: number) => (p > 1 ? `\x1b[${n};${p}~` : `\x1b[${n}~`);
  switch (key) {
    case 'Escape':
      return mods.alt ? '\x1b\x1b' : '\x1b';
    case 'Tab':
      if (mods.ctrl) return '\x1b[9;5u';
      return mods.alt ? '\x1b\t' : '\t';
    case 'Up':
      return arrow('A');
    case 'Down':
      return arrow('B');
    case 'Right':
      return arrow('C');
    case 'Left':
      return arrow('D');
    case 'Home':
      return arrow('H');
    case 'End':
      return arrow('F');
    case 'PageUp':
      return tilde(5);
    case 'PageDown':
      return tilde(6);
  }
}

/**
 * Applies latched modifiers to typed text (from the soft keyboard). Only the
 * first character is modified; the rest is passed through.
 */
export function applyModifiers(data: string, mods: Mods): string {
  if (!mods.ctrl && !mods.alt) return data;
  if (data.length === 0) return data;
  const [first, rest] = [data[0], data.slice(1)];
  let out = first;
  if (mods.ctrl) out = ctrlChar(first);
  if (mods.alt) out = '\x1b' + out;
  return out + rest;
}

/** Control character for ch: Ctrl+C → \x03, Ctrl+[ → ESC, Ctrl+Space → NUL. */
export function ctrlChar(ch: string): string {
  const c = ch.toUpperCase().charCodeAt(0);
  if (c >= 0x40 && c <= 0x5f) return String.fromCharCode(c - 0x40); // @ A-Z [ \ ] ^ _
  if (ch === ' ' || ch === '2') return '\x00';
  if (ch === '?' ) return '\x7f';
  if (ch >= '3' && ch <= '7') return String.fromCharCode(0x1b + (ch.charCodeAt(0) - 0x33)); // 3→ESC … 7→US
  if (ch === '8') return '\x7f';
  return ch;
}

export type LatchState = 'off' | 'once' | 'locked';

/** Tap cycles off → once; tapping again while "once" locks; tapping a locked key turns it off. */
export function nextLatch(s: LatchState): LatchState {
  return s === 'off' ? 'once' : s === 'once' ? 'locked' : 'off';
}

/** After a key is sent, one-shot latches release; locked ones stay. */
export function consumeLatch(s: LatchState): LatchState {
  return s === 'once' ? 'off' : s;
}
