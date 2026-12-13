import { useEffect, useRef, useState } from 'react';
import { applyModifiers, keySequence, LatchState, nextLatch, ToolbarKey } from '../keys';
import { Icon, IconName } from './Icon';

export interface KeyToolbarProps {
  ctrl: LatchState;
  alt: LatchState;
  onCtrl: (s: LatchState) => void;
  onAlt: (s: LatchState) => void;
  /** Sends a sequence; the parent applies and consumes latches. */
  onKey: (seq: string) => void;
  appCursor: () => boolean;
  onPaste: () => void;
  onCompose: () => void;
  onKeyboard: () => void;
  disabled?: boolean;
}

interface KeyDef {
  key: ToolbarKey;
  aria: string;
  label?: string;
  icon?: IconName;
  /** Repeats while held, like a hardware key. */
  repeat?: boolean;
}

// One row with nothing hidden: nine equal keys fit a 375 px phone.
const MAIN: KeyDef[] = [
  { key: 'Tab', aria: 'Tab', icon: 'tab' },
  { key: 'Left', aria: 'Left', icon: 'left', repeat: true },
  { key: 'Up', aria: 'Up', icon: 'up', repeat: true },
  { key: 'Down', aria: 'Down', icon: 'down', repeat: true },
  { key: 'Right', aria: 'Right', icon: 'right', repeat: true },
];

const EXTRA: KeyDef[] = [
  { key: 'Home', aria: 'Home', label: 'Home' },
  { key: 'End', aria: 'End', label: 'End' },
  { key: 'PageUp', aria: 'Page Up', label: 'PgUp', repeat: true },
  { key: 'PageDown', aria: 'Page Down', label: 'PgDn', repeat: true },
];

/** Characters that take two or three taps on a phone keyboard. */
const SYMBOLS: { ch: string; aria: string }[] = [
  { ch: '~', aria: 'Tilde' },
  { ch: '/', aria: 'Slash' },
  { ch: '|', aria: 'Pipe' },
  { ch: '-', aria: 'Hyphen' },
  { ch: '_', aria: 'Underscore' },
  { ch: '\\', aria: 'Backslash' },
  { ch: '`', aria: 'Backtick' },
  { ch: '$', aria: 'Dollar' },
];

function latchClass(s: LatchState) {
  return s === 'off' ? 'key' : s === 'once' ? 'key latched' : 'key locked';
}

function latchHint(name: string, s: LatchState) {
  return s === 'off' ? `${name}: applies to the next key` : s === 'once' ? `${name} is on for the next key. Tap again to lock.` : `${name} is locked. Tap to release.`;
}

/**
 * A key that fires on click and, when `repeat` is set, keeps firing while it
 * is held. The click after a hold is swallowed so the key is not sent twice.
 */
function Key({ def, fire, disabled }: { def: KeyDef; fire: () => void; disabled?: boolean }) {
  const timers = useRef<{ delay?: ReturnType<typeof setTimeout>; every?: ReturnType<typeof setInterval>; held: boolean }>({ held: false });
  const fireRef = useRef(fire);
  fireRef.current = fire;
  const stop = () => {
    clearTimeout(timers.current.delay);
    clearInterval(timers.current.every);
  };
  useEffect(() => stop, []);
  return (
    <button
      className="key"
      aria-label={def.aria}
      disabled={disabled}
      onPointerDown={(e) => {
        e.preventDefault(); // keep focus (and the soft keyboard) in the terminal
        if (!def.repeat) return;
        timers.current.held = false;
        timers.current.delay = setTimeout(() => {
          timers.current.held = true;
          fireRef.current();
          timers.current.every = setInterval(() => fireRef.current(), 70);
        }, 380);
      }}
      onPointerUp={stop}
      onPointerLeave={stop}
      onPointerCancel={stop}
      onContextMenu={(e) => e.preventDefault()}
      onClick={() => {
        if (timers.current.held) {
          timers.current.held = false;
          return;
        }
        fire();
      }}
    >
      {def.icon ? <Icon name={def.icon} size={18} /> : def.label}
    </button>
  );
}

/**
 * Extra keys for touch keyboards. Ctrl/Alt latch for the next key (tap) or
 * lock (tap twice); e.g. Ctrl then "c" sends ^C. The keys used most stay in
 * one row; "More" opens the rest above it.
 */
export function KeyToolbar(p: KeyToolbarProps) {
  const [more, setMore] = useState(false);
  const mods = { ctrl: p.ctrl !== 'off', alt: p.alt !== 'off' };
  const press = (k: ToolbarKey) => p.onKey(keySequence(k, mods, p.appCursor()));
  // Keep focus in the terminal: prevent the button from taking it.
  const keep = (e: React.PointerEvent | React.MouseEvent) => e.preventDefault();
  const altKey = (
    <button className={latchClass(p.alt)} aria-label="Alt" title={latchHint('Alt', p.alt)} aria-pressed={p.alt !== 'off'} onPointerDown={keep} onClick={() => p.onAlt(nextLatch(p.alt))} disabled={p.disabled}>
      Alt
    </button>
  );
  return (
    <div className="key-toolbar" role="toolbar" aria-label="Terminal keys" aria-disabled={p.disabled}>
      {more && (
        <div className="key-more" role="group" aria-label="More keys">
          <div className="key-row">
            {altKey}
            {EXTRA.map((k) => (
              <Key key={k.key} def={k} fire={() => press(k.key)} disabled={p.disabled} />
            ))}
          </div>
          <div className="key-row">
            {SYMBOLS.map((s) => (
              <button key={s.ch} className="key mono" aria-label={s.aria} onPointerDown={keep} onClick={() => p.onKey(applyModifiers(s.ch, mods))} disabled={p.disabled}>
                {s.ch}
              </button>
            ))}
          </div>
          <div className="key-row">
            <button className="key labelled" onClick={p.onPaste} disabled={p.disabled} aria-label="Paste">
              <Icon name="paste" size={17} /> Paste
            </button>
            <button className="key labelled" onClick={p.onCompose} disabled={p.disabled} aria-label="Compose command">
              <Icon name="compose" size={17} /> Compose
            </button>
          </div>
        </div>
      )}
      <div className="key-row key-main">
        <button className="key" aria-label="Escape" onPointerDown={keep} onClick={() => p.onKey(keySequence('Escape', mods, false))} disabled={p.disabled}>
          Esc
        </button>
        <button className={latchClass(p.ctrl)} aria-label="Control" title={latchHint('Ctrl', p.ctrl)} aria-pressed={p.ctrl !== 'off'} onPointerDown={keep} onClick={() => p.onCtrl(nextLatch(p.ctrl))} disabled={p.disabled}>
          Ctrl
        </button>
        {MAIN.map((k) => (
          <Key key={k.key} def={k} fire={() => press(k.key)} disabled={p.disabled} />
        ))}
        <button className={`key${more ? ' on' : ''}${p.alt !== 'off' && !more ? ' hint' : ''}`} aria-label={more ? 'Fewer keys' : 'More keys'} aria-expanded={more} onPointerDown={keep} onClick={() => setMore(!more)}>
          <Icon name="more" size={18} />
        </button>
        <button className="key" aria-label="Keyboard" title="Show or hide the keyboard" onPointerDown={keep} onClick={p.onKeyboard} disabled={p.disabled}>
          <Icon name="keyboard" size={20} />
        </button>
      </div>
    </div>
  );
}

/** A text box for composing a command or prompt before sending it. */
export function ComposeSheet({ onSend, onClose }: { onSend: (text: string, enter: boolean) => void; onClose: () => void }) {
  const [text, setText] = useState('');
  return (
    <div className="sheet" role="dialog" aria-label="Compose command">
      <p className="sheet-title">Write it here, then send it to the terminal</p>
      <textarea
        autoFocus
        value={text}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === 'Escape') onClose();
        }}
        placeholder="Type a command or prompt…"
        autoCapitalize="off"
        autoCorrect="off"
        spellCheck={false}
        rows={4}
      />
      <div className="sheet-actions">
        <button onClick={onClose}>Cancel</button>
        <span className="spacer" />
        <button onClick={() => { onSend(text, false); onClose(); }} disabled={!text} title="Put the text at the prompt without running it">
          Insert
        </button>
        <button className="primary" onClick={() => { onSend(text, true); onClose(); }} disabled={!text}>
          Send and run
        </button>
      </div>
    </div>
  );
}
