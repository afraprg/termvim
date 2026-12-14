import { useCallback, useEffect, useMemo, useReducer, useRef, useState } from 'react';
import { ConnStatus, CoreClient } from '../client';
import { applyModifiers, consumeLatch, LatchState } from '../keys';
import { AIStatus, DeviceGrant, SessionInfo, sessionLabel, Tree } from '../protocol';
import { AIDock } from './AIPanel';
import { TerminalSession } from '../terminalSession';
import { Icon } from './Icon';
import { ComposeSheet, KeyToolbar } from './KeyToolbar';
import { Sidebar } from './Sidebar';
import { TabBar } from './TabBar';

export interface Me {
  csrf: string;
  device: DeviceGrant;
}

function useMedia(q: string): boolean {
  const [m, setM] = useState(() => window.matchMedia(q).matches);
  useEffect(() => {
    const mq = window.matchMedia(q);
    const h = () => setM(mq.matches);
    mq.addEventListener('change', h);
    return () => mq.removeEventListener('change', h);
  }, [q]);
  return m;
}

const store = {
  get<T>(k: string, d: T): T {
    try {
      const v = localStorage.getItem(k);
      return v ? (JSON.parse(v) as T) : d;
    } catch {
      return d;
    }
  },
  set(k: string, v: unknown) {
    try {
      localStorage.setItem(k, JSON.stringify(v));
    } catch {
      /* private mode */
    }
  },
};

const statusText: Record<ConnStatus, string> = {
  connecting: 'Connecting…',
  online: 'Connected',
  reconnecting: 'Reconnecting…',
  offline: 'Offline',
  unauthorized: 'Signed out',
};

/** Shown only while something is wrong: being connected needs no label. */
const statusBanner: Partial<Record<ConnStatus, string>> = {
  connecting: 'Connecting to your Mac…',
  reconnecting: 'Connection lost. Reconnecting…',
  offline: 'You are offline. Reconnects when the network is back.',
};

/** "until 22:08", "until tomorrow" or "until 12 Jan" for a Unix time. */
export function pairedUntil(expiresAt: number | undefined, now = new Date()): string {
  if (!expiresAt) return '';
  const d = new Date(expiresAt * 1000);
  const days = Math.round((new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime() - new Date(now.getFullYear(), now.getMonth(), now.getDate()).getTime()) / 86_400_000);
  if (days <= 0) return `until ${d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`;
  if (days === 1) return 'until tomorrow';
  return `until ${d.toLocaleDateString([], { day: 'numeric', month: 'short' })}`;
}

interface PanelProps {
  me: Me;
  tree: Tree;
  active: string | null;
  tabs: string[];
  canCreate: boolean;
  onOpen: (id: string) => void;
  onCreate: (groupId: string) => void;
  onLogout: () => void;
  onClose?: () => void;
  attachedId: string | null;
}

/** Sessions, this device and sign out. The home screen on a phone, a drawer or a column elsewhere. */
function SessionsPanel({ me, tree, active, tabs, canCreate, onOpen, onCreate, onLogout, onClose, attachedId }: PanelProps) {
  const [leaving, setLeaving] = useState(false);
  const until = pairedUntil(me.device.expiresAt);
  return (
    <>
      <div className="panel-head">
        <img src="/icon.svg" width={24} height={24} alt="" />
        <h1>Sessions</h1>
        {onClose && (
          <button className="icon-btn" aria-label="Close sessions" onClick={onClose}>
            <Icon name="close" />
          </button>
        )}
      </div>
      <Sidebar tree={tree} activeId={active} openIds={tabs} attachedId={attachedId} canCreate={canCreate} onOpen={onOpen} onCreate={onCreate} />
      <div className="panel-foot">
        {leaving ? (
          <div className="confirm" role="alertdialog" aria-label="Sign out">
            <p>Sign out? This browser will have to be paired again from your Mac.</p>
            <div className="confirm-actions">
              <button onClick={() => setLeaving(false)}>Cancel</button>
              <button className="danger" onClick={onLogout}>
                Sign Out
              </button>
            </div>
          </div>
        ) : (
          <>
            <div className="device">
              <span className="device-name">{me.device.name}</span>
              <span className="muted small">
                {me.device.mode === 'interactive' ? 'Can type' : 'View only'}
                {until && ` · paired ${until}`}
              </span>
            </div>
            <button className="icon-btn" aria-label="Sign out" title="Sign out" onClick={() => setLeaving(true)}>
              <Icon name="signout" />
            </button>
          </>
        )}
      </div>
    </>
  );
}

export function Workspace({ me, onSignedOut }: { me: Me; onSignedOut: () => void }) {
  const client = useMemo(() => new CoreClient(), []);
  const [status, setStatus] = useState<ConnStatus>('connecting');
  const [tree, setTree] = useState<Tree>({ groups: [], sessions: [], profiles: [] });
  const [treeLoaded, setTreeLoaded] = useState(false);
  const [tabs, setTabs] = useState<string[]>(() => store.get<string[]>('tv.tabs', []));
  const [active, setActive] = useState<string | null>(() => store.get<string | null>('tv.active', null));
  const [drawer, setDrawer] = useState(false);
  const [menu, setMenu] = useState(false);
  const [compose, setCompose] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [ctrl, setCtrl] = useState<LatchState>('off');
  const [alt, setAlt] = useState<LatchState>('off');
  const [fontSize, setFontSize] = useState(() => store.get('tv.fontSize', 13));
  const [fitWidth, setFitWidth] = useState(() => store.get('tv.fitWidth', true));
  const [screenReader, setScreenReader] = useState(() => store.get('tv.screenReader', false));
  const [aiStatus, setAIStatus] = useState<AIStatus | null>(null);
  // Sessions with the assistant open, and those collapsed to one line: each
  // terminal has its own, as each pane does on the Mac.
  const [aiSessions, setAISessions] = useState<string[]>(() => store.get<string[]>('tv.aiSessions', []));
  const [aiCollapsed, setAICollapsed] = useState<string[]>(() => store.get<string[]>('tv.aiCollapsed', []));
  const [, rerender] = useReducer((x: number) => x + 1, 0);
  const dark = useMedia('(prefers-color-scheme: dark)');
  const touch = useMedia('(pointer: coarse)');
  const wide = useMedia('(min-width: 900px)');
  const paneRef = useRef<HTMLDivElement>(null);
  const terms = useRef(new Map<string, TerminalSession>());
  const latch = useRef({ ctrl, alt });
  latch.current = { ctrl, alt };
  const interactiveDevice = me.device.mode === 'interactive';

  const sessions = useMemo(() => new Map(tree.sessions.map((s) => [s.id, s])), [tree]);

  const refresh = useCallback(async () => {
    try {
      setTree(await client.request<Tree>('tree.get'));
      setTreeLoaded(true);
    } catch {
      /* reconnect will retry */
    }
    try {
      setAIStatus(await client.request<AIStatus>('ai.status'));
    } catch {
      setAIStatus(null);
    }
  }, [client]);

  // Connection and events.
  useEffect(() => {
    const offs = [
      client.onStatus((s) => {
        setStatus(s);
        if (s === 'online') refresh();
        if (s === 'unauthorized') onSignedOut();
      }),
      client.on('tree.changed', () => refresh()),
      // Browsers are only told the status changed; they fetch their own view.
      client.on('ai.status', () => {
        client.request<AIStatus>('ai.status').then(setAIStatus, () => {});
      }),
      client.on('session.updated', (d) => {
        const s = d as SessionInfo;
        setTree((t) => (t.sessions.some((x) => x.id === s.id) ? { ...t, sessions: t.sessions.map((x) => (x.id === s.id ? s : x)) } : t));
      }),
      client.on('session.removed', (d) => {
        const id = (d as { id: string }).id;
        setTree((t) => ({ ...t, sessions: t.sessions.filter((x) => x.id !== id) }));
      }),
      client.onReconnect(() => {
        // Re-attach whatever was attached; resume offsets avoid full resends.
        for (const t of terms.current.values()) if (t.wantsAttach) t.attach(true);
      }),
    ];
    client.connect();
    return () => {
      offs.forEach((o) => o());
      client.close();
      terms.current.forEach((t) => t.dispose());
      terms.current.clear();
    };
  }, [client, refresh, onSignedOut]);

  // Drop tabs for sessions this device can no longer see.
  useEffect(() => {
    if (status !== 'online' || !treeLoaded) return;
    setTabs((ts) => {
      const kept = ts.filter((id) => sessions.has(id));
      for (const id of ts) {
        if (!sessions.has(id)) {
          terms.current.get(id)?.dispose();
          terms.current.delete(id);
        }
      }
      return kept.length === ts.length ? ts : kept;
    });
  }, [sessions, status, treeLoaded]);

  useEffect(() => store.set('tv.tabs', tabs), [tabs]);
  useEffect(() => store.set('tv.active', active), [active]);
  useEffect(() => {
    if (treeLoaded && active && !tabs.includes(active)) setActive(tabs[0] ?? null);
  }, [tabs, active, treeLoaded]);

  // New terminals take the settings as they are now, not as they were when the page loaded.
  const termOpts = useRef({ fontSize, fitWidth, dark, screenReader });
  termOpts.current = { fontSize, fitWidth, dark, screenReader };
  const getTerm = useCallback(
    (id: string) => {
      let t = terms.current.get(id);
      if (!t) {
        t = new TerminalSession(client, id, termOpts.current);
        t.inputFilter = (d) => {
          const l = latch.current;
          if (l.ctrl === 'off' && l.alt === 'off') return d;
          setCtrl(consumeLatch);
          setAlt(consumeLatch);
          return applyModifiers(d, { ctrl: l.ctrl !== 'off', alt: l.alt !== 'off' });
        };
        t.onChange(rerender);
        terms.current.set(id, t);
      }
      return t;
    },
    [client, rerender],
  );

  // Mount and attach the active tab; detach the others (saves bandwidth).
  useEffect(() => {
    if (!active || status !== 'online' || !paneRef.current) return;
    const info = sessions.get(active);
    if (!info) return;
    const t = getTerm(active);
    for (const [id, other] of terms.current) {
      if (id !== active) {
        other.detach();
        other.unmount();
      }
    }
    t.mount(paneRef.current);
    const go = async () => {
      if (info.status === 'stopped' && interactiveDevice) {
        try {
          await client.request('session.start', { id: active, cols: 100, rows: 30 });
        } catch {
          /* shown by attach error */
        }
      }
      await t.attach(true);
      if (!touch) t.focus();
    };
    go();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, status, getTerm, treeLoaded]);

  const aiAvailable = !!aiStatus && aiStatus.enabled && (aiStatus.access ?? 'none') !== 'none';
  const aiOpen = !!active && aiSessions.includes(active);
  useEffect(() => store.set('tv.aiSessions', aiSessions), [aiSessions]);
  useEffect(() => store.set('tv.aiCollapsed', aiCollapsed), [aiCollapsed]);
  const toggleAI = useCallback(() => {
    if (!active) return;
    setAISessions((l) => (l.includes(active) ? l.filter((x) => x !== active) : [...l, active]));
    setAICollapsed((l) => l.filter((x) => x !== active));
  }, [active]);
  const closeAI = () => {
    if (!active) return;
    setAISessions((l) => l.filter((x) => x !== active));
    if (!touch) term?.focus();
  };
  const collapseAI = (c: boolean) => {
    if (!active) return;
    setAICollapsed((l) => (c ? (l.includes(active) ? l : [...l, active]) : l.filter((x) => x !== active)));
  };
  // ⌘I (Ctrl+Alt+I elsewhere) shows or hides the assistant, as on the Mac.
  // Captured before the terminal sees it; plain Ctrl+I is Tab in a shell.
  useEffect(() => {
    if (!aiAvailable) return;
    const h = (e: globalThis.KeyboardEvent) => {
      const mac = /Mac|iPhone|iPad/.test(navigator.platform);
      const hit = e.key.toLowerCase() === 'i' && (mac ? e.metaKey && !e.ctrlKey && !e.altKey : e.ctrlKey && e.altKey && !e.metaKey);
      if (!hit) return;
      e.preventDefault();
      e.stopPropagation();
      toggleAI();
    };
    window.addEventListener('keydown', h, true);
    return () => window.removeEventListener('keydown', h, true);
  }, [aiAvailable, toggleAI]);

  // ⌘K clears the terminal, as in the Mac app. Mac keyboards only: Ctrl+K
  // elsewhere is the shell's kill-line.
  useEffect(() => {
    if (!active || !/Mac|iPhone|iPad/.test(navigator.platform)) return;
    const h = (e: globalThis.KeyboardEvent) => {
      if (e.key.toLowerCase() !== 'k' || !e.metaKey || e.ctrlKey || e.altKey || e.shiftKey) return;
      const t = terms.current.get(active);
      if (!t) return;
      e.preventDefault();
      e.stopPropagation();
      t.clear().catch(() => {});
    };
    window.addEventListener('keydown', h, true);
    return () => window.removeEventListener('keydown', h, true);
  }, [active]);

  useEffect(() => {
    store.set('tv.screenReader', screenReader);
    terms.current.forEach((t) => t.setScreenReader(screenReader));
  }, [screenReader]);

  useEffect(() => {
    store.set('tv.fontSize', fontSize);
    store.set('tv.fitWidth', fitWidth);
    terms.current.forEach((t) => t.setFont(fontSize, fitWidth));
  }, [fontSize, fitWidth]);
  useEffect(() => terms.current.forEach((t) => t.setDark(dark)), [dark]);

  // Track the visual viewport so the toolbar sits above the soft keyboard.
  useEffect(() => {
    const vv = window.visualViewport;
    if (!vv) return;
    const apply = () => {
      document.documentElement.style.setProperty('--app-height', `${vv.height}px`);
      window.scrollTo(0, 0);
    };
    apply();
    vv.addEventListener('resize', apply);
    vv.addEventListener('scroll', apply);
    return () => {
      vv.removeEventListener('resize', apply);
      vv.removeEventListener('scroll', apply);
    };
  }, []);

  useEffect(() => {
    if (!notice) return;
    const t = setTimeout(() => setNotice(null), 5000);
    return () => clearTimeout(t);
  }, [notice]);

  // Escape closes whatever is layered over the terminal.
  useEffect(() => {
    if (!drawer && !menu) return;
    const h = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      setDrawer(false);
      setMenu(false);
    };
    window.addEventListener('keydown', h);
    return () => window.removeEventListener('keydown', h);
  }, [drawer, menu]);

  const open = (id: string) => {
    setTabs((ts) => (ts.includes(id) ? ts : [...ts, id]));
    setActive(id);
    setDrawer(false);
  };

  const closeTab = (id: string) => {
    terms.current.get(id)?.dispose();
    terms.current.delete(id);
    setTabs((ts) => ts.filter((x) => x !== id));
  };

  const create = async (groupId?: string) => {
    try {
      const s = await client.request<SessionInfo>('session.create', { groupId, start: true, ephemeral: true, cols: 100, rows: 30 });
      setTree((t) => (t.sessions.some((x) => x.id === s.id) ? t : { ...t, sessions: [...t.sessions, s] }));
      open(s.id);
    } catch (e) {
      setNotice(`Could not open a terminal: ${(e as Error).message}`);
    }
  };

  const term = active ? terms.current.get(active) : undefined;
  const info = active ? sessions.get(active) : undefined;
  const st = term?.state;
  const readOnly = !!st && st.attached && !st.interactive;

  const sendKey = (seq: string) => {
    term?.input(seq);
    setCtrl(consumeLatch);
    setAlt(consumeLatch);
  };

  const paste = async () => {
    try {
      const text = await navigator.clipboard.readText();
      if (text) term?.paste(text);
    } catch {
      setCompose(true); // clipboard API unavailable: offer the compose box
    }
  };

  const logout = async () => {
    await fetch('/api/logout', { method: 'POST', credentials: 'same-origin', headers: { 'X-CSRF-Token': me.csrf } }).catch(() => {});
    onSignedOut();
  };

  const canCreate = me.device.canCreate && interactiveDevice;
  const exited = info?.status === 'exited';
  // A list beside the terminal on a computer; on a phone the list is the
  // home screen, and a drawer once a session is open.
  const pinned = wide && !touch;
  const home = !pinned && !active;
  const banner = statusBanner[status];
  const panel = (onClose?: () => void) => (
    <SessionsPanel me={me} tree={tree} active={active} tabs={tabs} canCreate={canCreate} onOpen={open} onCreate={(g) => create(g)} onLogout={logout} onClose={onClose} attachedId={st?.attached ? active : null} />
  );
  const connection = (
    <>
      <span className="sr-only" role="status" data-testid="conn-status">{statusText[status]}</span>
      {banner && (
        <div className={`banner ${status}`}>
          {status === 'offline' ? <Icon name="offline" size={16} /> : <span className="spinner" aria-hidden="true" />}
          <span className="banner-text">{banner}</span>
        </div>
      )}
    </>
  );
  const toast = notice && (
    <div className="toast" role="alert" onClick={() => setNotice(null)}>
      {notice}
    </div>
  );

  if (home) {
    return (
      <div className="app home">
        <section className="home-panel">
          {connection}
          {panel()}
        </section>
        {toast}
      </div>
    );
  }

  return (
    <div className={`app${pinned ? ' wide' : ''}`}>
      {pinned && <aside className="drawer pinned">{panel()}</aside>}
      {!pinned && drawer && (
        <>
          <div className="scrim" onClick={() => setDrawer(false)} />
          <aside className="drawer">{panel(() => setDrawer(false))}</aside>
        </>
      )}
      <main className="main">
        <TabBar tabs={tabs} sessions={sessions} activeId={active} onSelect={setActive} onClose={closeTab} onMenu={pinned ? undefined : () => setDrawer(!drawer)}>
          {(readOnly || !interactiveDevice) && (
            <span className="chip" data-testid="readonly" title="This device can watch but not type">
              <Icon name="eye" size={15} /> View only
            </span>
          )}
          {aiAvailable && active && (
            <button
              className={`icon-btn${aiOpen ? ' on' : ''}`}
              onClick={toggleAI}
              aria-pressed={aiOpen}
              aria-label="Assistant"
              title={`Assistant (${/Mac|iPhone|iPad/.test(navigator.platform) ? '⌘I' : 'Ctrl+Alt+I'})`}
              data-testid="ai-toggle"
            >
              <Icon name="sparkles" />
            </button>
          )}
          <button className="icon-btn" onClick={() => setMenu(!menu)} aria-expanded={menu} aria-haspopup="dialog" aria-label="Options" title="Options">
            <Icon name="more" />
          </button>
        </TabBar>
        {connection}
        {/* Only for devices that can do something about it: a viewer just sees the terminal scaled. */}
        {st?.attached && !st.controller && st.interactive && !exited && (
          <div className="banner info">
            <Icon name="fit" size={16} />
            <span className="banner-text">
              Sized for another screen <span className="muted dims">({st.cols}×{st.rows})</span>
            </span>
            <button className="small-btn" onClick={() => term?.takeControl()} title="Resize the terminal to this screen">
              Fit to this screen
            </button>
          </div>
        )}
        {menu && (
          <>
            <div className="popover-scrim" onClick={() => setMenu(false)} />
            <div className="popover" role="dialog" aria-label="Options">
              {canCreate && (
                <button
                  className="menu-item"
                  onClick={() => {
                    setMenu(false);
                    create();
                  }}
                >
                  <Icon name="plus" size={18} /> New terminal
                </button>
              )}
              <div className="row">
                <span>Text size</span>
                <span className="spacer" />
                <button className="step-btn" onClick={() => setFontSize(Math.max(7, fontSize - 1))} aria-label="Smaller text">−</button>
                <span className="mono" aria-live="polite">{fontSize}</span>
                <button className="step-btn" onClick={() => setFontSize(Math.min(28, fontSize + 1))} aria-label="Larger text">+</button>
              </div>
              <label className="row check">
                <input type="checkbox" checked={fitWidth} onChange={(e) => setFitWidth(e.target.checked)} />
                <span>
                  Shrink to fit
                  <small>When another screen sets the size</small>
                </span>
              </label>
              <label className="row check">
                <input type="checkbox" checked={screenReader} onChange={(e) => setScreenReader(e.target.checked)} />
                <span>
                  Screen reader support
                  <small>Lets VoiceOver or TalkBack read the terminal</small>
                </span>
              </label>
            </div>
          </>
        )}
        <div className="main-col">
        <div className="pane" ref={paneRef}>
          {!active && (
            <div className="empty">
              <p>{tree.sessions.length ? 'Choose a session from the list.' : 'No sessions are shared with this device.'}</p>
            </div>
          )}
          {exited && info && (
            <div className="overlay">
              <div className="overlay-card">
                <p>
                  <strong>{sessionLabel(info)}</strong> has exited{info.exitCode ? ` with code ${info.exitCode}` : ''}.
                </p>
                <div className="overlay-actions">
                  <button onClick={() => closeTab(info.id)}>Close Tab</button>
                  {interactiveDevice && (
                    <button className="primary" onClick={() => client.request('session.start', { id: info.id }).then(() => term?.attach(true))}>
                      Restart
                    </button>
                  )}
                </div>
              </div>
            </div>
          )}
          {st?.error && (
            <div className="overlay">
              <div className="overlay-card">
                <p className="error">{st.error}</p>
                <div className="overlay-actions">
                  <button onClick={() => active && closeTab(active)}>Close Tab</button>
                  <button className="primary" onClick={() => term?.attach(true)}>
                    Try Again
                  </button>
                </div>
              </div>
            </div>
          )}
        </div>
        {aiAvailable && aiOpen && active && aiStatus && (
          <AIDock
            key={active}
            client={client}
            session={active}
            status={aiStatus}
            collapsed={aiCollapsed.includes(active)}
            onCollapse={collapseAI}
            onClose={closeAI}
            onNotice={setNotice}
            onLeave={() => term?.focus()}
          />
        )}
        </div>
        {/* The key bar types into the terminal. While the conversation is open it
            takes that space; collapsing the assistant brings the keys back. It does
            not follow input focus, which would move the dock under a tap. */}
        {(touch || !wide) && active && interactiveDevice && !readOnly && !exited && !(aiOpen && aiAvailable && !aiCollapsed.includes(active)) && (
          <KeyToolbar
            ctrl={ctrl}
            alt={alt}
            onCtrl={setCtrl}
            onAlt={setAlt}
            onKey={sendKey}
            appCursor={() => term?.appCursor ?? false}
            onPaste={paste}
            onCompose={() => setCompose(true)}
            onKeyboard={() => term?.toggleKeyboard()}
            disabled={!st?.interactive}
          />
        )}
        {compose && (
          <ComposeSheet
            onClose={() => setCompose(false)}
            onSend={(text, enter) => {
              term?.paste(text);
              if (enter) term?.input('\r');
            }}
          />
        )}
        {toast}
      </main>
    </div>
  );
}
