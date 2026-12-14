import { Terminal, type ITheme } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { WebglAddon } from '@xterm/addon-webgl';
import { Unicode11Addon } from '@xterm/addon-unicode11';
import type { CoreClient } from './client';
import { Frame, Op } from './protocol';

export const darkTheme: ITheme = {
  background: '#16171b', foreground: '#e6e6e8', cursor: '#e6e6e8', cursorAccent: '#16171b',
  selectionBackground: '#3a4a6b',
  black: '#1d1f24', red: '#ff6b6b', green: '#7ee2a8', yellow: '#f5d76e', blue: '#6aa8ff',
  magenta: '#d38cff', cyan: '#5fd7e6', white: '#d8d8dc',
  brightBlack: '#5c616c', brightRed: '#ff8f8f', brightGreen: '#a2f0c4', brightYellow: '#ffe598',
  brightBlue: '#94c2ff', brightMagenta: '#e3b1ff', brightCyan: '#8ee8f2', brightWhite: '#ffffff',
};

export const lightTheme: ITheme = {
  background: '#fbfbfa', foreground: '#1f2328', cursor: '#1f2328', cursorAccent: '#fbfbfa',
  selectionBackground: '#b6d3ff',
  black: '#24292f', red: '#cf222e', green: '#1a7f37', yellow: '#9a6700', blue: '#0969da',
  magenta: '#8250df', cyan: '#1b7c83', white: '#6e7781',
  brightBlack: '#57606a', brightRed: '#a40e26', brightGreen: '#2da44e', brightYellow: '#bf8700',
  brightBlue: '#218bff', brightMagenta: '#a475f9', brightCyan: '#3192aa', brightWhite: '#8c959f',
};

export interface AttachState {
  attached: boolean;
  controller: boolean;
  interactive: boolean;
  cols: number;
  rows: number;
  error?: string;
}

const EMPTY = new Uint8Array(0);
const FONT_FAMILY = 'ui-monospace, "SF Mono", SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", monospace';

/**
 * TerminalSession binds one xterm.js instance to one core session. The core
 * is authoritative for the PTY size: this client renders at that size and
 * only resizes the PTY while it holds control.
 */
export class TerminalSession {
  readonly term: Terminal;
  readonly sessionId: string;
  private fit = new FitAddon();
  private webgl: WebglAddon | null = null;
  private host: HTMLDivElement;
  private client: CoreClient;
  private ch: number | null = null;
  private offset: number | null = null;
  private resizeObs: ResizeObserver | null = null;
  private resizeTimer = 0;
  private listeners = new Set<() => void>();
  private wantAttached = false;
  private attaching = false;
  state: AttachState = { attached: false, controller: false, interactive: false, cols: 80, rows: 24 };
  fontSize = 13;
  fitWidth = true;
  /** Transforms typed input (modifier latches from the toolbar). */
  inputFilter: (data: string) => string = (d) => d;

  constructor(client: CoreClient, sessionId: string, opts: { fontSize: number; fitWidth: boolean; dark: boolean; screenReader?: boolean }) {
    this.client = client;
    this.sessionId = sessionId;
    this.fontSize = opts.fontSize;
    this.fitWidth = opts.fitWidth;
    this.host = document.createElement('div');
    this.host.className = 'xterm-host';
    this.term = new Terminal({
      allowProposedApi: true,
      fontFamily: FONT_FAMILY,
      fontSize: this.fontSize,
      lineHeight: 1.1,
      scrollback: 5000,
      screenReaderMode: opts.screenReader ?? false,
      cursorBlink: false,
      macOptionIsMeta: true,
      theme: opts.dark ? darkTheme : lightTheme,
      cols: 80,
      rows: 24,
      // OSC 8 links: the program picks the target and the visible text can
      // say anything, so only http(s) opens, after showing the real URL, in
      // a window with no access back to this page.
      linkHandler: { activate: (_e, uri) => openTerminalLink(uri), allowNonHttpProtocols: false },
    });
    this.term.loadAddon(this.fit);
    this.term.loadAddon(new Unicode11Addon());
    this.term.unicode.activeVersion = '11';
    this.installQuerySuppression();
    this.term.onData((d) => this.send(this.inputFilter(d)));
    this.term.onBinary((d) => {
      const b = new Uint8Array(d.length);
      for (let i = 0; i < d.length; i++) b[i] = d.charCodeAt(i) & 0xff;
      this.send(b);
    });
  }

  /** Only the controller's terminal answers terminal queries; see design.md §2.6. */
  private installQuerySuppression() {
    const p = this.term.parser;
    const swallow = () => !this.state.controller;
    p.registerCsiHandler({ final: 'c' }, swallow); // DA1
    p.registerCsiHandler({ prefix: '>', final: 'c' }, swallow); // DA2
    p.registerCsiHandler({ prefix: '=', final: 'c' }, swallow); // DA3
    p.registerCsiHandler({ final: 'n' }, swallow); // DSR / CPR
    p.registerCsiHandler({ prefix: '?', final: 'n' }, swallow);
    p.registerCsiHandler({ intermediates: '$', final: 'p' }, swallow); // DECRQM
    p.registerCsiHandler({ prefix: '?', intermediates: '$', final: 'p' }, swallow);
    p.registerCsiHandler({ prefix: '>', final: 'q' }, swallow); // XTVERSION
    p.registerCsiHandler({ final: 't' }, (params) => !this.state.controller && [11, 13, 14, 15, 16, 18, 19, 20, 21].includes(Number(params[0])));
    p.registerDcsHandler({ intermediates: '$', final: 'q' }, swallow); // DECRQSS
    for (const id of [4, 10, 11, 12]) {
      p.registerOscHandler(id, (data) => !this.state.controller && data.includes('?'));
    }
  }

  onChange(h: () => void): () => void {
    this.listeners.add(h);
    return () => this.listeners.delete(h);
  }

  private emit() {
    this.listeners.forEach((h) => h());
  }

  private setState(p: Partial<AttachState>) {
    this.state = { ...this.state, ...p };
    this.emit();
  }

  private send(data: string | Uint8Array) {
    if (this.ch == null || !this.state.interactive) return;
    this.client.sendInput(this.ch, data);
  }

  /** Sends raw input (toolbar keys, composed commands). */
  input(data: string) {
    this.send(data);
  }

  paste(text: string) {
    if (!this.state.interactive) return;
    this.term.paste(text); // honours bracketed paste mode
  }

  get appCursor(): boolean {
    return this.term.modes.applicationCursorKeysMode;
  }

  mount(parent: HTMLElement) {
    parent.appendChild(this.host);
    if (!this.term.element) {
      this.term.open(this.host);
      try {
        this.webgl = new WebglAddon();
        this.webgl.onContextLoss(() => {
          this.webgl?.dispose();
          this.webgl = null;
        });
        this.term.loadAddon(this.webgl);
      } catch {
        this.webgl = null; // DOM renderer fallback
      }
    }
    this.resizeObs = new ResizeObserver(() => this.layoutSoon());
    this.resizeObs.observe(parent);
    this.layout();
  }

  unmount() {
    this.resizeObs?.disconnect();
    this.resizeObs = null;
    this.host.remove();
  }

  focus() {
    this.term.focus();
  }

  /** Shows the soft keyboard, or hides it when the terminal already has focus. */
  toggleKeyboard() {
    if (this.host.contains(document.activeElement)) this.term.blur();
    else this.term.focus();
  }

  setFont(size: number, fitWidth: boolean) {
    this.fontSize = size;
    this.fitWidth = fitWidth;
    this.layout();
  }

  /** Mirrors the screen into DOM text for assistive technology. */
  setScreenReader(on: boolean) {
    this.term.options.screenReaderMode = on;
  }

  setDark(dark: boolean) {
    this.term.options.theme = dark ? darkTheme : lightTheme;
  }

  private layoutSoon() {
    window.clearTimeout(this.resizeTimer);
    this.resizeTimer = window.setTimeout(() => this.layout(), 60);
  }

  /** Sizes the terminal: controllers fit the PTY to the viewport, viewers fit the font to the PTY. */
  layout() {
    const parent = this.host.parentElement;
    if (!parent || !this.term.element) return;
    if (this.state.controller) {
      this.term.options.fontSize = this.fontSize;
      const dims = this.fit.proposeDimensions();
      if (dims && dims.cols > 1 && dims.rows > 0 && (dims.cols !== this.state.cols || dims.rows !== this.state.rows) && this.ch != null) {
        this.client.request('resize', { ch: this.ch, cols: dims.cols, rows: dims.rows }).catch(() => {});
      }
      return;
    }
    let size = this.fontSize;
    if (this.fitWidth) {
      const ratio = charWidthRatio();
      const avail = parent.clientWidth - 8;
      size = Math.max(5, Math.min(this.fontSize, Math.floor((avail / (this.state.cols * ratio)) * 10) / 10));
    }
    if (this.term.options.fontSize !== size) this.term.options.fontSize = size;
  }

  async attach(takeControl: boolean): Promise<void> {
    this.wantAttached = true;
    if (this.attaching || this.ch != null) return;
    this.attaching = true;
    try {
      const dims = this.fit.proposeDimensions();
      const res = await this.client.request<{ ch: number; controller: boolean; interactive: boolean; session: { cols: number; rows: number } }>('attach', {
        session: this.sessionId,
        mode: 'interactive',
        takeControl,
        cols: dims?.cols ?? 80,
        rows: dims?.rows ?? 24,
        resume: this.offset ?? undefined,
      });
      this.ch = res.ch;
      this.client.registerChannel(res.ch, {
        onFrame: (f) => this.onFrame(f),
        onControl: (c) => {
          this.setState({ controller: c });
          this.layout();
        },
        onDetached: () => {
          this.ch = null;
          this.setState({ attached: false, controller: false });
        },
      });
      this.term.options.disableStdin = !res.interactive;
      this.setState({ attached: true, controller: res.controller, interactive: res.interactive, error: undefined });
      if (!this.wantAttached) this.detach();
      else this.layout();
    } catch (e) {
      this.setState({ attached: false, error: (e as Error).message });
    } finally {
      this.attaching = false;
    }
  }

  detach() {
    this.wantAttached = false;
    const ch = this.ch;
    if (ch == null) return;
    this.ch = null;
    this.client.unregisterChannel(ch);
    this.client.request('detach', { ch }).catch(() => {});
    this.setState({ attached: false, controller: false });
  }

  get wantsAttach() {
    return this.wantAttached;
  }

  /** ⌘K: the core erases the scrollback and screen for every client. */
  async clear() {
    if (this.ch == null || !this.state.interactive) return;
    await this.client.request('clear', { ch: this.ch });
  }

  async takeControl() {
    if (this.ch == null) return;
    this.term.options.fontSize = this.fontSize;
    const dims = this.fit.proposeDimensions();
    await this.client.request('control.take', { ch: this.ch, cols: dims?.cols ?? this.state.cols, rows: dims?.rows ?? this.state.rows });
  }

  private onFrame(f: Frame) {
    switch (f.op) {
      case Op.Snapshot: {
        // Sequenced through the write queue so it applies after earlier output.
        const { cols, rows, data, offset } = f;
        const copy = data.slice();
        this.term.write(EMPTY, () => {
          this.term.reset();
          this.term.resize(cols, rows);
          this.setState({ cols, rows });
          this.layout();
        });
        this.term.write(copy);
        this.offset = offset;
        break;
      }
      case Op.Output:
        this.term.write(f.data.slice());
        this.offset = f.offset + f.data.length;
        break;
      case Op.Resize: {
        const { cols, rows } = f;
        this.term.write(EMPTY, () => {
          this.term.resize(cols, rows);
          this.setState({ cols, rows });
          this.layout();
        });
        break;
      }
    }
  }

  dispose() {
    this.detach();
    this.unmount();
    this.webgl?.dispose();
    this.term.dispose();
  }
}

let cachedRatio = 0;
function charWidthRatio(): number {
  if (cachedRatio) return cachedRatio;
  const c = document.createElement('canvas').getContext('2d');
  if (!c) return 0.6;
  c.font = `100px ${FONT_FAMILY}`;
  cachedRatio = c.measureText('MMMMMMMMMM').width / 1000 || 0.6;
  return cachedRatio;
}

/** Opens an OSC 8 link after confirmation; anything but http(s) is refused. */
export function openTerminalLink(uri: string, ask: (msg: string) => boolean = (m) => window.confirm(m)): boolean {
  let url: URL;
  try {
    url = new URL(uri);
  } catch {
    return false;
  }
  if (url.protocol !== 'http:' && url.protocol !== 'https:') return false;
  if (!ask(`Open this link from the terminal?\n\n${url.href}`)) return false;
  window.open(url.href, '_blank', 'noopener,noreferrer');
  return true;
}
