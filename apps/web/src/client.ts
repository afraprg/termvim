import { decodeFrame, encodeInput, Frame, MAX_INPUT_CHUNK, ProtocolError } from './protocol';

export type ConnStatus = 'connecting' | 'online' | 'reconnecting' | 'offline' | 'unauthorized';

export interface ChannelHandler {
  onFrame(f: Frame): void;
  onControl(isController: boolean): void;
  onDetached(): void;
}

type Pending = { resolve: (v: unknown) => void; reject: (e: ProtocolError) => void; timer: number };

export class RequestError extends Error {
  code: string;
  constructor(e: ProtocolError) {
    super(e.message);
    this.code = e.code;
  }
}

/**
 * CoreClient owns the WebSocket to the core: request/response, events,
 * binary channels, and automatic reconnection with backoff. After a
 * reconnect, `onReconnect` listeners re-attach their channels (with resume
 * offsets, so typically only missed bytes are re-sent).
 */
export class CoreClient {
  status: ConnStatus = 'connecting';
  private ws: WebSocket | null = null;
  private nextId = 1;
  private pending = new Map<number, Pending>();
  private channels = new Map<number, ChannelHandler>();
  private eventHandlers = new Map<string, Set<(data: unknown) => void>>();
  private statusHandlers = new Set<(s: ConnStatus) => void>();
  private reconnectHandlers = new Set<() => void>();
  private attempt = 0;
  private retryTimer = 0;
  private closedByUser = false;
  private everOnline = false;
  private encoder = new TextEncoder();

  constructor(private url: string = defaultURL()) {
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible' && (this.status === 'reconnecting' || this.status === 'offline')) {
        this.reconnectNow();
      }
    });
    window.addEventListener('online', () => this.reconnectNow());
  }

  connect(): void {
    this.closedByUser = false;
    this.open();
  }

  close(): void {
    this.closedByUser = true;
    window.clearTimeout(this.retryTimer);
    this.ws?.close();
  }

  private setStatus(s: ConnStatus) {
    if (this.status === s) return;
    this.status = s;
    this.statusHandlers.forEach((h) => h(s));
  }

  private open() {
    window.clearTimeout(this.retryTimer);
    this.setStatus(this.everOnline ? 'reconnecting' : 'connecting');
    const ws = new WebSocket(this.url);
    ws.binaryType = 'arraybuffer';
    this.ws = ws;
    ws.onopen = async () => {
      try {
        await this.request('hello', { client: 'web' });
      } catch {
        ws.close();
        return;
      }
      this.attempt = 0;
      const wasOnline = this.everOnline;
      this.everOnline = true;
      this.setStatus('online');
      if (wasOnline) this.reconnectHandlers.forEach((h) => h());
    };
    ws.onmessage = (ev) => {
      if (typeof ev.data === 'string') this.onText(ev.data);
      else this.onBinary(ev.data as ArrayBuffer);
    };
    ws.onclose = () => {
      if (this.ws !== ws) return;
      this.ws = null;
      for (const [id, p] of this.pending) {
        window.clearTimeout(p.timer);
        p.reject({ code: 'closed', message: 'connection closed' });
        this.pending.delete(id);
      }
      // Channels are server-side state; they are gone with the connection.
      const chans = [...this.channels.values()];
      this.channels.clear();
      chans.forEach((c) => c.onDetached());
      if (this.closedByUser) return;
      this.scheduleReconnect();
    };
  }

  private async scheduleReconnect() {
    // A refused upgrade is indistinguishable from a network error in the
    // browser, so ask whether we are still logged in.
    try {
      const me = await fetch('/api/me', { credentials: 'same-origin' }).then((r) => r.json());
      if (!me.authenticated) {
        this.setStatus('unauthorized');
        return;
      }
    } catch {
      /* offline */
    }
    this.setStatus(navigator.onLine === false ? 'offline' : 'reconnecting');
    const delay = Math.min(10_000, 400 * 2 ** this.attempt) * (0.75 + Math.random() * 0.5);
    this.attempt++;
    this.retryTimer = window.setTimeout(() => this.open(), delay);
  }

  reconnectNow() {
    if (this.closedByUser || this.ws) return;
    this.attempt = 0;
    this.open();
  }

  private onText(text: string) {
    let msg: { t: string; id?: number; ok?: boolean; data?: unknown; error?: ProtocolError; ev?: string };
    try {
      msg = JSON.parse(text);
    } catch {
      return;
    }
    if (msg.t === 'res' && msg.id) {
      const p = this.pending.get(msg.id);
      if (!p) return;
      this.pending.delete(msg.id);
      window.clearTimeout(p.timer);
      if (msg.ok) p.resolve(msg.data);
      else p.reject(msg.error ?? { code: 'internal', message: 'request failed' });
      return;
    }
    if (msg.t === 'ev' && msg.ev) {
      if (msg.ev === 'control') {
        const d = msg.data as { ch: number; controller: boolean };
        this.channels.get(d.ch)?.onControl(d.controller);
      } else if (msg.ev === 'detached') {
        const d = msg.data as { ch: number };
        const c = this.channels.get(d.ch);
        this.channels.delete(d.ch);
        c?.onDetached();
      }
      this.eventHandlers.get(msg.ev)?.forEach((h) => h(msg.data));
      this.eventHandlers.get('*')?.forEach((h) => h({ ev: msg.ev, data: msg.data }));
    }
  }

  private onBinary(buf: ArrayBuffer) {
    let f: Frame;
    try {
      f = decodeFrame(buf);
    } catch {
      return;
    }
    this.channels.get(f.ch)?.onFrame(f);
  }

  request<T = unknown>(t: string, data?: unknown, timeoutMs = 15_000): Promise<T> {
    return new Promise<T>((resolve, reject) => {
      const ws = this.ws;
      if (!ws || ws.readyState !== WebSocket.OPEN) {
        reject(new RequestError({ code: 'offline', message: 'not connected' }));
        return;
      }
      const id = this.nextId++;
      const timer = window.setTimeout(() => {
        this.pending.delete(id);
        reject(new RequestError({ code: 'timeout', message: `${t} timed out` }));
      }, timeoutMs);
      this.pending.set(id, {
        resolve: resolve as (v: unknown) => void,
        reject: (e) => reject(new RequestError(e)),
        timer,
      });
      ws.send(JSON.stringify({ t, id, data }));
    });
  }

  registerChannel(ch: number, h: ChannelHandler) {
    this.channels.set(ch, h);
  }

  unregisterChannel(ch: number) {
    this.channels.delete(ch);
  }

  sendInput(ch: number, data: string | Uint8Array) {
    const ws = this.ws;
    if (!ws || ws.readyState !== WebSocket.OPEN) return false;
    const bytes = typeof data === 'string' ? this.encoder.encode(data) : data;
    for (let i = 0; i < bytes.length; i += MAX_INPUT_CHUNK) {
      ws.send(encodeInput(ch, bytes.subarray(i, i + MAX_INPUT_CHUNK)));
    }
    return true;
  }

  on(ev: string, h: (data: unknown) => void): () => void {
    let set = this.eventHandlers.get(ev);
    if (!set) this.eventHandlers.set(ev, (set = new Set()));
    set.add(h);
    return () => set!.delete(h);
  }

  onStatus(h: (s: ConnStatus) => void): () => void {
    this.statusHandlers.add(h);
    return () => this.statusHandlers.delete(h);
  }

  onReconnect(h: () => void): () => void {
    this.reconnectHandlers.add(h);
    return () => this.reconnectHandlers.delete(h);
  }
}

function defaultURL(): string {
  const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  return `${proto}//${location.host}/ws`;
}
