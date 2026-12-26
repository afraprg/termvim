import { useEffect, useRef, useState } from 'react';
import { Icon } from './Icon';

type Phase =
  | { kind: 'starting' }
  | { kind: 'waiting'; code: string; expiresAt: number }
  | { kind: 'approved' }
  | { kind: 'failed'; message: string };

function defaultDeviceName(): string {
  const ua = navigator.userAgent;
  const browser = /Edg\//.test(ua) ? 'Edge' : /Firefox\//.test(ua) ? 'Firefox' : /Chrome\//.test(ua) ? 'Chrome' : /Safari\//.test(ua) ? 'Safari' : 'Browser';
  const os = /iPhone/.test(ua) ? 'iPhone' : /iPad/.test(ua) ? 'iPad' : /Android/.test(ua) ? 'Android' : /Mac OS X/.test(ua) ? 'Mac' : /Windows/.test(ua) ? 'Windows' : /Linux/.test(ua) ? 'Linux' : '';
  return os ? `${browser} on ${os}` : browser;
}

const STEPS = ['Name this device', 'Compare the code', 'Approve on your Mac'];

/** Where the person is in pairing: three short steps, the current one marked. */
function Steps({ current }: { current: number }) {
  return (
    <ol className="steps" aria-label="Pairing steps">
      {STEPS.map((s, i) => (
        <li key={s} className={i < current ? 'done' : i === current ? 'current' : ''} aria-current={i === current ? 'step' : undefined}>
          <span className="step-n">{i < current ? <Icon name="check" size={12} /> : i + 1}</span>
          <span>{s}</span>
        </li>
      ))}
    </ol>
  );
}

function Brand({ title }: { title: string }) {
  return (
    <div className="brand">
      <img src="/icon.svg" alt="" width={40} height={40} />
      <h1>{title}</h1>
    </div>
  );
}

function remaining(expiresAt: number, now: number): string {
  const s = Math.max(0, Math.round(expiresAt - now / 1000));
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
}

/**
 * Pairing page opened from the QR code. The single-use token is read from the
 * URL fragment (never sent to servers or proxies) and removed from history
 * immediately. Access is granted only after the desktop user approves.
 */
export function PairPage({ onPaired }: { onPaired: () => void }) {
  const [phase, setPhase] = useState<Phase>({ kind: 'starting' });
  const [name, setName] = useState(defaultDeviceName());
  const [busy, setBusy] = useState(false);
  const [now, setNow] = useState(Date.now());
  const tokenRef = useRef<string | null>(null);
  const started = useRef(false);

  useEffect(() => {
    const m = /[#&]t=([A-Za-z0-9_-]+)/.exec(location.hash);
    tokenRef.current = m ? m[1] : null;
    history.replaceState(null, '', '/pair');
    if (!tokenRef.current) setPhase({ kind: 'failed', message: 'This pairing link is incomplete.' });
  }, []);

  async function start() {
    if (started.current || !tokenRef.current) return;
    started.current = true;
    setBusy(true);
    const token = tokenRef.current;
    tokenRef.current = null;
    try {
      const r = await fetch('/api/pair/start', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ token, name }),
      });
      const body = await r.json();
      if (!r.ok) {
        setPhase({ kind: 'failed', message: body?.error?.message ?? 'Pairing failed.' });
        return;
      }
      setPhase({ kind: 'waiting', code: body.code, expiresAt: Number(body.expiresAt) || 0 });
    } catch {
      setPhase({ kind: 'failed', message: 'Could not reach your Mac.' });
    }
  }

  useEffect(() => {
    if (phase.kind !== 'waiting') return;
    let stop = false;
    const tick = setInterval(() => setNow(Date.now()), 1000);
    const poll = async () => {
      while (!stop) {
        await new Promise((r) => setTimeout(r, 1500));
        try {
          const r = await fetch('/api/pair/status', { method: 'POST', credentials: 'same-origin' });
          const body = await r.json();
          if (!r.ok) {
            setPhase({ kind: 'failed', message: body?.error?.message ?? 'The pairing request expired.' });
            return;
          }
          if (body.state === 'approved') {
            setPhase({ kind: 'approved' });
            setTimeout(onPaired, 600);
            return;
          }
          if (body.state === 'denied') {
            setPhase({ kind: 'failed', message: 'The request was denied on your Mac.' });
            return;
          }
          if (body.state === 'expired') {
            setPhase({ kind: 'failed', message: 'The request expired before it was approved.' });
            return;
          }
        } catch {
          /* transient; keep polling */
        }
      }
    };
    poll();
    return () => {
      stop = true;
      clearInterval(tick);
    };
  }, [phase.kind, onPaired]);

  return (
    <div className="center-page">
      <main className="card">
        <Brand title="Connect to Termvim" />
        {phase.kind !== 'failed' && <Steps current={phase.kind === 'starting' ? 0 : phase.kind === 'waiting' ? 1 : 3} />}
        {phase.kind === 'starting' && (
          <form
            className="stack"
            onSubmit={(e) => {
              e.preventDefault();
              start();
            }}
          >
            <label className="field">
              <span>Device name</span>
              <input value={name} maxLength={64} onChange={(e) => setName(e.target.value)} autoCapitalize="words" enterKeyHint="go" />
            </label>
            <p className="muted small hint">Shown on your Mac, so you can recognise this device.</p>
            <button className="primary big" type="submit" disabled={!name.trim() || busy}>
              {busy ? 'Requesting…' : 'Request access'}
            </button>
            <p className="note">
              <Icon name="warn" size={16} />
              <span>Only continue if you started this from your own Mac. Approving lets this browser use terminal sessions there.</span>
            </p>
          </form>
        )}
        {phase.kind === 'waiting' && (
          <div className="stack" role="status">
            <p className="lead">Does your Mac show this code?</p>
            <div className="code" data-testid="pair-code">{phase.code}</div>
            <p className="muted">If it matches, choose Approve on your Mac. If it is different, deny it there.</p>
            <p className="waiting">
              <span className="spinner" aria-hidden="true" />
              <span>Waiting for approval on your Mac…</span>
              {phase.expiresAt > 0 && <span className="muted mono">{remaining(phase.expiresAt, now)}</span>}
            </p>
          </div>
        )}
        {phase.kind === 'approved' && (
          <p className="ok result" role="status">
            <Icon name="check" /> Approved. Opening your terminals…
          </p>
        )}
        {phase.kind === 'failed' && (
          <div className="stack" role="alert">
            <p className="error result">
              <Icon name="warn" /> {phase.message}
            </p>
            <p className="muted">
              To try again, open Remote Access in Termvim on your Mac, choose “Pair a Device” and scan the new code. Each code works once and
              expires after a short time.
            </p>
          </div>
        )}
      </main>
    </div>
  );
}

export function NotPaired() {
  return (
    <div className="center-page">
      <main className="card">
        <Brand title="Termvim" />
        <p className="lead">This browser is not paired.</p>
        <p className="muted">This address only opens your terminals in a browser you have already paired. To pair this one:</p>
        <ol className="howto">
          <li>On your Mac, open Termvim and choose Remote Access (⇧⌘R).</li>
          <li>Turn it on, then choose “Pair a Device”.</li>
          <li>Scan the QR code with this device’s camera, or choose “Copy Link” there and open that link in this browser.</li>
        </ol>
      </main>
    </div>
  );
}
