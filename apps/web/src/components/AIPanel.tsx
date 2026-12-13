import { FormEvent, KeyboardEvent, PointerEvent, useCallback, useEffect, useRef, useState } from 'react';
import { CoreClient, RequestError } from '../client';
import { parseInline, parseMarkdown } from '../markdown';
import {
  AIApproval,
  AICommand,
  AIGrant,
  AIItem,
  AIQuestion,
  AISnapshot,
  AIStatus,
  aiNeedsUser,
  applyAIEvent,
  emptyAISnapshot,
} from '../protocol';
import { Icon } from './Icon';

/** The conversation of one session, kept in step with the core's events. */
export function useAIConversation(client: CoreClient, session: string | null, enabled: boolean) {
  const [snap, setSnap] = useState<AISnapshot | null>(null);
  const [error, setError] = useState<string | null>(null);
  const ref = useRef<AISnapshot | null>(null);
  ref.current = snap;

  const load = useCallback(async () => {
    if (!session || !enabled) return;
    try {
      const s = await client.request<AISnapshot>('ai.get', { session });
      setSnap(s);
      setError(null);
    } catch (e) {
      setError((e as Error).message);
    }
  }, [client, session, enabled]);

  useEffect(() => {
    setSnap(session ? emptyAISnapshot(session) : null);
    if (!session || !enabled) return;
    load();
    const offs = [
      client.on('*', (m) => {
        const { ev, data } = m as { ev: string; data: Record<string, unknown> };
        if (!ev.startsWith('agent.') && !ev.startsWith('command.')) return;
        const cur = ref.current;
        if (!cur || data?.session !== session) return;
        const r = applyAIEvent(cur, ev, data);
        if ('snapshot' in r) {
          ref.current = r.snapshot;
          setSnap(r.snapshot);
        } else if ('resync' in r) {
          load();
        }
      }),
      client.onReconnect(load),
    ];
    return () => offs.forEach((o) => o());
  }, [client, session, enabled, load]);

  return { snap, error, reload: load };
}

const approvalLabels: Record<string, string> = {
  ask: 'asks before every command',
  smart: 'asks before risky commands',
  auto: 'asks before high-risk commands',
};

const suggestions = ['Why did the last command fail?', 'What is using disk space here?', "Run this project's tests"];

/**
 * A command waiting for approval is shown by its approval card, and a settled
 * approval by its command: each command appears once.
 */
export function visibleItems(items: AIItem[]): AIItem[] {
  const open = new Set(items.filter((i) => i.approval?.status === 'open').map((i) => i.approval!.commandItem));
  const commands = new Set(items.filter((i) => i.command).map((i) => i.id));
  return items.filter((i) => {
    if (i.command) return !open.has(i.id);
    if (i.approval && i.approval.status !== 'open' && i.approval.commandItem && commands.has(i.approval.commandItem)) return false;
    return true;
  });
}

function lastOf(items: AIItem[] | undefined, match: (i: AIItem) => boolean): AIItem | undefined {
  for (let i = (items?.length ?? 0) - 1; i >= 0; i--) if (match(items![i])) return items![i];
  return undefined;
}

const stateLabels: Record<string, string> = {
  planning: 'Thinking',
  inspecting: 'Inspecting',
  awaiting_user_input: 'Waiting for you',
  awaiting_approval: 'Needs approval',
  executing: 'Running',
  analyzing: 'Reading output',
  verifying: 'Verifying',
};

interface Props {
  client: CoreClient;
  session: string;
  status: AIStatus;
  /** Collapsed to its one-line input. */
  collapsed: boolean;
  onCollapse: (collapsed: boolean) => void;
  onClose: () => void;
  onNotice: (text: string) => void;
  /** Escape in the input: back to the terminal. */
  onLeave: () => void;
}

const fractionKey = 'tv.aiDrawer';

/**
 * The assistant, docked at the bottom of the terminal pane like on the Mac:
 * the terminal shrinks above it, so no rows are hidden. Collapsed, it is a
 * single input line with a short status.
 */
export function AIDock({ client, session, status, collapsed, onCollapse, onClose, onNotice, onLeave }: Props) {
  const access: AIGrant = status.access ?? 'none';
  const canPrompt = access === 'prompt' || access === 'approve';
  const { snap, error } = useAIConversation(client, session, access !== 'none');
  const [draft, setDraft] = useState('');
  const [fraction, setFraction] = useState(() => {
    const v = Number(localStorage.getItem(fractionKey));
    // A phone needs more of its short screen to show a question or an approval.
    return v >= 0.15 && v <= 0.8 ? v : matchMedia('(max-width: 600px)').matches ? 0.6 : 0.45;
  });
  const dockRef = useRef<HTMLElement>(null);
  const endRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLTextAreaElement>(null);

  const bodyRef = useRef<HTMLDivElement>(null);
  // Follows new text while you are at the bottom; stays put once you scroll
  // up to read.
  const atBottom = useRef(true);
  const toEnd = () => {
    atBottom.current = true;
    endRef.current?.scrollIntoView({ block: 'end' });
  };
  useEffect(() => {
    if (atBottom.current) endRef.current?.scrollIntoView({ block: 'end' });
  }, [snap?.seq]);
  useEffect(toEnd, [collapsed]);
  // Your own message comes into view wherever you were reading.
  const lastUser = lastOf(snap?.items, (i) => i.kind === 'user')?.id;
  useEffect(toEnd, [lastUser]);
  // Opening the assistant on a computer puts the cursor in it; on a phone
  // that would pop up the keyboard uninvited.
  useEffect(() => {
    if (canPrompt && !matchMedia('(pointer: coarse)').matches) inputRef.current?.focus();
  }, [canPrompt, session]);

  const waiting = snap ? aiNeedsUser(snap) : undefined;
  // A question or an approval opens the conversation so it can be answered.
  useEffect(() => {
    if (!waiting) return;
    onCollapse(false);
    toEnd();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [waiting?.id]);

  const call = async (t: string, data: Record<string, unknown>) => {
    try {
      await client.request(t, { session, ...data });
    } catch (e) {
      onNotice(e instanceof RequestError ? e.message : 'The assistant could not be reached.');
    }
  };

  const submit = (e?: FormEvent) => {
    e?.preventDefault();
    const text = draft.trim();
    if (!text) return;
    call('ai.send', { text });
    setDraft('');
    onCollapse(false);
  };

  const onKey = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && !e.shiftKey && !e.altKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      submit();
    } else if (e.key === 'Escape') {
      e.preventDefault();
      onLeave();
    }
  };

  // Drag the top edge to share the pane between terminal and conversation.
  const startDrag = (e: PointerEvent<HTMLDivElement>) => {
    const pane = dockRef.current?.parentElement;
    if (collapsed || !pane) return;
    e.currentTarget.setPointerCapture(e.pointerId);
    const rect = pane.getBoundingClientRect();
    const move = (ev: globalThis.PointerEvent) => {
      const f = Math.min(0.8, Math.max(0.15, (rect.bottom - ev.clientY) / rect.height));
      setFraction(f);
    };
    const up = (ev: globalThis.PointerEvent) => {
      e.currentTarget.releasePointerCapture(ev.pointerId);
      window.removeEventListener('pointermove', move);
      window.removeEventListener('pointerup', up);
      setFraction((f) => {
        localStorage.setItem(fractionKey, String(f));
        return f;
      });
    };
    window.addEventListener('pointermove', move);
    window.addEventListener('pointerup', up);
  };

  const busy = !!snap?.busy;
  const label = busy ? stateLabels[snap!.state] ?? 'Working' : '';
  const provider = status.providers?.find((p) => p.id === (snap?.provider || status.provider));
  const subtitle = provider
    ? [provider.name, snap?.model || status.model, approvalLabels[snap?.mode || status.mode]].filter(Boolean).join(' · ')
    : 'Not connected on the Mac';
  const items = snap ? visibleItems(snap.items) : [];
  const empty = !!snap && snap.items.length === 0 && !error;
  // Nothing said yet (or still loading): the dock stays small.
  const fresh = !error && !snap?.items.length;
  // What it is doing, at the end of the conversation where the eye is.
  const last = snap?.items[snap.items.length - 1];
  const working = busy && !waiting && !last?.streaming && last?.command?.status !== 'running' ? `${label}…` : '';
  const retry = canPrompt && !busy && last?.kind === 'error' ? lastOf(snap?.items, (i) => i.kind === 'user')?.text : undefined;
  const disclosure = canPrompt
    ? `Sent to ${provider?.name ?? 'the provider'} from your Mac: messages, commands and their output (secrets masked). ${provider?.billing ?? ''}`
    : 'View only. Ask on the Mac to give this device more access.';

  const chip = label && (
    <span className={`ai-state${waiting ? ' wait' : ''}`} role="status">
      {!waiting && <span className="spinner" aria-hidden="true" />}
      {label}
    </span>
  );
  // Collapsed, the status is short so the input keeps its width.
  const shortChip = label && (
    <button type="button" className={`ai-state btn${waiting ? ' wait' : ''}`} onClick={() => onCollapse(false)} title={`${label}: show the conversation`} aria-label={label}>
      {waiting ? (waiting.approval ? 'Approve' : 'Answer') : <span className="spinner" aria-hidden="true" />}
    </button>
  );

  const compose = canPrompt ? (
    <form className="ai-compose" onSubmit={submit}>
      {collapsed && <Icon name="sparkles" size={16} />}
      <textarea
        ref={inputRef}
        dir="auto"
        rows={1}
        value={draft}
        placeholder={!status.provider ? 'No provider connected on the Mac' : waiting?.question ? 'Answer…' : 'Ask about this terminal…'}
        aria-label="Message to the assistant"
        title={disclosure}
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={onKey}
        enterKeyHint="send"
      />
      {collapsed && shortChip}
      {busy && !draft ? (
        <button type="button" className="ai-send stop" aria-label="Stop" title="Stop the assistant" onClick={() => call('ai.cancel', {})}>
          <Icon name="stop" size={16} />
        </button>
      ) : (
        <button type="submit" className="ai-send" aria-label="Send" title="Send (Enter)" disabled={!draft.trim() || !status.provider}>
          <Icon name="send" size={16} />
        </button>
      )}
      {collapsed && <DockButtons collapsed onCollapse={onCollapse} onClose={onClose} />}
    </form>
  ) : (
    collapsed && (
      <div className="ai-compose">
        <Icon name="sparkles" size={16} />
        <span className="ai-viewline muted small">Assistant · view only</span>
        {shortChip}
        <DockButtons collapsed onCollapse={onCollapse} onClose={onClose} />
      </div>
    )
  );

  return (
    <section
      ref={dockRef}
      className={`ai-dock${collapsed ? ' collapsed' : ''}${fresh ? ' fresh' : ''}`}
      style={collapsed || fresh ? undefined : { height: `${fraction * 100}%` }}
      aria-label="Assistant for this terminal"
      data-testid="ai-dock"
    >
      <div className={`ai-edge${collapsed ? '' : ' drag'}`} onPointerDown={startDrag} aria-hidden="true" />
      {!collapsed && (
        <>
          <div className="ai-head">
            <Icon name="sparkles" size={16} />
            <strong>Assistant</strong>
            <span className="ai-sub muted small">{subtitle}</span>
            {chip}
            <DockButtons collapsed={false} onCollapse={onCollapse} onClose={onClose} />
          </div>
          <div
            className="ai-body"
            ref={bodyRef}
            aria-live="polite"
            onScroll={(e) => {
              const el = e.currentTarget;
              atBottom.current = el.scrollHeight - el.scrollTop - el.clientHeight < 32;
            }}
          >
            {error && <p className="error small">{error}</p>}
            {empty && (
              <div className="ai-empty">
                <p className="muted small">
                  {canPrompt
                    ? 'Ask about this terminal or describe a task. Commands run in this terminal, where you can watch them, and risky ones need approval.'
                    : 'You can follow the assistant here. Ask on the Mac to give this device more access.'}
                </p>
                {canPrompt && status.provider && (
                  <div className="ai-suggest">
                    {suggestions.map((t) => (
                      <button
                        key={t}
                        type="button"
                        title="Put this in the message box"
                        onClick={() => {
                          setDraft(t);
                          inputRef.current?.focus();
                        }}
                      >
                        {t}
                      </button>
                    ))}
                  </div>
                )}
              </div>
            )}
            {snap &&
              items.map((it) => (
                <Item key={it.id} item={it} snap={snap} access={access} call={call} retry={it.id === last?.id ? retry : undefined} />
              ))}
            {working && (
              <p className="ai-working muted small">
                <span className="spinner" aria-hidden="true" />
                {working}
              </p>
            )}
            <div ref={endRef} />
          </div>
        </>
      )}
      {compose}
    </section>
  );
}

function DockButtons({ collapsed, onCollapse, onClose }: { collapsed: boolean; onCollapse: (c: boolean) => void; onClose: () => void }) {
  return (
    <>
      <button
        type="button"
        className="icon-btn"
        aria-label={collapsed ? 'Expand assistant' : 'Collapse assistant'}
        title={collapsed ? 'Show the conversation' : 'Collapse to one line'}
        onClick={() => onCollapse(!collapsed)}
      >
        <Icon name={collapsed ? 'chevronUp' : 'chevronDown'} size={18} />
      </button>
      <button type="button" className="icon-btn" aria-label="Close assistant" title="Close assistant" onClick={onClose}>
        <Icon name="close" size={18} />
      </button>
    </>
  );
}

type Call = (t: string, data: Record<string, unknown>) => void;

function Item({ item, snap, access, call, retry }: { item: AIItem; snap: AISnapshot; access: AIGrant; call: Call; retry?: string }) {
  switch (item.kind) {
    case 'user':
      return (
        <div className="ai-user" dir="auto">
          {item.text}
        </div>
      );
    case 'assistant':
      return <Markdown text={item.text ?? ''} streaming={item.streaming} />;
    case 'command':
      return item.command ? (
        <CommandCard cmd={item.command} approval={lastOf(snap.items, (x) => x.approval?.commandItem === item.id)?.approval} />
      ) : null;
    case 'approval': {
      const a = item.approval!;
      const cmd = snap.items.find((x) => x.id === a.commandItem)?.command;
      const canApprove = access === 'approve' && !a.desktopOnly;
      return (
        <div className={`ai-card${a.status === 'open' ? ` attn ${a.risk}` : ''}`}>
          <div className="ai-card-head">
            <strong>{a.status === 'open' ? 'Run this command?' : 'Command approval'}</strong>
            <Risk risk={a.risk} />
          </div>
          <pre className="ai-cmd">{a.action}</pre>
          {(a.reason || cmd?.purpose) && <p dir="auto">{a.reason || cmd?.purpose}</p>}
          {!!cmd?.reasons?.length && (
            <div className="small muted">
              <p>Asks because it</p>
              {cmd.reasons.map((r) => (
                <p key={r}>• {r}</p>
              ))}
            </div>
          )}
          {cmd?.context.kind === 'nested' && <p className="small warn-text">Runs in {cmd.context.program}, not on the Mac.</p>}
          {a.status === 'open' ? (
            <div className="ai-actions">
              {canApprove ? (
                <button className="primary" onClick={() => call('ai.approve', { itemId: item.id, decision: 'once' })}>
                  Run once
                </button>
              ) : (
                <span className="small muted">{a.desktopOnly ? 'Only the Mac can approve this.' : 'Waiting for approval on the Mac.'}</span>
              )}
              <span className="spacer" />
              <button onClick={() => call('ai.approve', { itemId: item.id, decision: 'deny' })} disabled={access === 'view'}>
                Deny
              </button>
            </div>
          ) : (
            <p className="small muted">{approvalText(a.status, a.decision, a.by)}</p>
          )}
        </div>
      );
    }
    case 'question':
      return item.question ? <QuestionCard id={item.id} q={item.question} canAnswer={access !== 'view'} call={call} /> : null;
    case 'plan':
      return (
        <div className="ai-card">
          <span className="small muted">Plan</span>
          <ol className="ai-plan">
            {item.plan?.map((s, i) => (
              <li key={i} className={s.status}>
                <span className="mark" aria-hidden="true">{s.status === 'done' ? '✓' : s.status === 'in_progress' ? '•' : s.status === 'failed' ? '✕' : '○'}</span>
                <span dir="auto">{s.title}</span>
                <span className="sr-only">{s.status.replace('_', ' ')}</span>
              </li>
            ))}
          </ol>
        </div>
      );
    case 'result': {
      const r = item.result!;
      return (
        <div className={`ai-card ai-result ${r.outcome}`}>
          <strong>{outcomeText[r.outcome] ?? r.outcome}</strong>
          <Markdown text={r.summary ?? ''} />
          {r.downgraded && <p className="small warn-text">{r.downgraded}</p>}
          {r.checks?.map((c, i) => (
            <p key={i} className="small">
              {c.passed && c.valid ? '✓' : c.passed ? '?' : '✕'} {c.description}
              {!c.valid && <span className="muted"> (not backed by a command it ran)</span>}
            </p>
          ))}
        </div>
      );
    }
    case 'error':
      return (
        <div className="ai-card ai-error" role="alert">
          <Icon name="warning" size={16} />
          <p dir="auto">{item.text || 'Something went wrong.'}</p>
          {retry && (
            <button type="button" className="small-btn" title="Send your last message again" onClick={() => call('ai.send', { text: retry })}>
              Try again
            </button>
          )}
        </div>
      );
    default:
      return <p className="ai-notice muted small" dir="auto">{item.text}</p>;
  }
}

const outcomeText: Record<string, string> = {
  verified: 'Done and verified',
  success: 'Done',
  partial: 'Partly done',
  unverified: 'Done, not verified',
  failed: 'Could not finish',
  cancelled: 'Stopped',
};

function approvalText(status: string, decision?: string, by?: string) {
  const who = by ? (by === 'desktop' ? ' on the Mac' : ` by ${by}`) : '';
  if (status === 'approved') return (decision === 'conversation' ? 'Allowed for this conversation' : 'Approved once') + who;
  if (status === 'denied') return 'Denied' + who;
  if (status === 'expired') return 'The approval expired';
  return 'Cancelled';
}

function Risk({ risk }: { risk: string }) {
  if (risk === 'low') return null;
  return <span className={`risk ${risk}`}>{risk === 'high' ? 'High risk' : 'Changes things'}</span>;
}

/** Assistant text: headings, lists and code laid out. Links are shown, never made. */
function Markdown({ text, streaming }: { text: string; streaming?: boolean }) {
  const blocks = parseMarkdown(text);
  const caret = streaming ? <span className="caret" aria-hidden="true" /> : null;
  return (
    <div className="ai-text" dir="auto">
      {blocks.map((b, i) => {
        const tail = i === blocks.length - 1 ? caret : null;
        switch (b.kind) {
          case 'heading':
            return (
              <p key={i} className="md-h" role="heading" aria-level={Math.min(6, b.level + 2)}>
                <Inline text={b.text} />
                {tail}
              </p>
            );
          case 'item':
            return (
              <div key={i} className="md-li" style={{ paddingInlineStart: b.depth * 16 }}>
                <span className="md-mark">{b.marker}</span>
                <span>
                  <Inline text={b.text} />
                  {tail}
                </span>
              </div>
            );
          case 'code':
            return <CodeBlock key={i} text={b.text} />;
          case 'quote':
            return (
              <blockquote key={i} className="md-quote">
                <Inline text={b.text} />
                {tail}
              </blockquote>
            );
          default:
            return (
              <p key={i} className="md-p">
                <Inline text={b.text} />
                {tail}
              </p>
            );
        }
      })}
      {blocks.length === 0 && caret}
    </div>
  );
}

function Inline({ text }: { text: string }) {
  return (
    <>
      {parseInline(text).map((r, i) =>
        r.style === 'code' ? <code key={i}>{r.text}</code> : r.style === 'bold' ? <strong key={i}>{r.text}</strong> : r.style === 'italic' ? <em key={i}>{r.text}</em> : r.text,
      )}
    </>
  );
}

function CodeBlock({ text }: { text: string }) {
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      setTimeout(() => setCopied(false), 1400);
    } catch {
      // No clipboard on this page: the text can still be selected.
    }
  };
  return (
    <div className="md-code">
      <pre>{text}</pre>
      {!!navigator.clipboard && (
        <button type="button" className="md-copy" aria-label="Copy code" onClick={copy}>
          {copied ? 'Copied' : 'Copy'}
        </button>
      )}
    </div>
  );
}

const commandStatus: Record<string, string> = {
  pending: 'waiting',
  running: 'running',
  denied: 'denied',
  refused: 'not run',
  cancelled: 'stopped',
  timed_out: 'timed out',
};

/**
 * One command: what ran, why, and how it ended, on two lines. The output
 * opens underneath; the terminal above already showed it live.
 */
function CommandCard({ cmd, approval }: { cmd: AICommand; approval?: AIApproval }) {
  const [open, setOpen] = useState(false);
  const out = cmd.status === 'running' ? cmd.liveOutput : cmd.output;
  const failed = cmd.status === 'done' && (cmd.exitCode ?? 0) !== 0;
  const ok = cmd.status === 'done' && !failed;
  const bad = failed || cmd.status === 'timed_out';
  const status = cmd.status === 'done' ? (failed ? `exit ${cmd.exitCode}` : cmd.exitCode === undefined ? 'finished' : 'ok') : commandStatus[cmd.status] ?? cmd.status;

  // Why it ran, then anything worth knowing about how.
  const detail: string[] = [];
  if (cmd.purpose) detail.push(cmd.purpose);
  if (cmd.error && cmd.status !== 'done') detail.push(cmd.error);
  if (cmd.truncated) detail.push('output shortened');
  if (cmd.redactions) detail.push(`${cmd.redactions} secret${cmd.redactions === 1 ? '' : 's'} masked`);
  if (approval && approval.status !== 'open') {
    const who = approval.by ? (approval.by === 'desktop' ? ' on the Mac' : ` by ${approval.by}`) : '';
    if (approval.status === 'approved') detail.push((approval.decision === 'conversation' ? 'allowed for this conversation' : 'approved') + who);
    else if (approval.status === 'denied' && approval.by && approval.by !== 'desktop') detail.push(`denied by ${approval.by}`);
    else if (approval.status === 'expired') detail.push('the approval expired');
  } else if (cmd.approvedBy && cmd.approvedBy !== 'policy') {
    detail.push(cmd.approvedBy === 'conversation' ? 'allowed for this conversation' : 'approved');
  }

  const outcome = [cmd.status === 'pending' ? '' : status, cmd.durationMs && cmd.durationMs >= 100 ? (cmd.durationMs < 1000 ? `${cmd.durationMs} ms` : `${(cmd.durationMs / 1000).toFixed(1)} s`) : '']
    .filter(Boolean)
    .join(' · ');
  return (
    <div className={`ai-card cmd${cmd.status === 'running' ? ' running' : ''}`}>
      <div className="ai-card-head">
        <span className={`cmd-mark${ok ? ' ok' : bad ? ' bad' : ''}`} aria-hidden="true">
          {cmd.status === 'running' ? <span className="spinner" /> : <Icon name={ok ? 'check' : bad ? 'close' : 'terminal'} size={14} />}
        </span>
        <div className="cmd-main">
          <code className={`ai-cmdline${open ? '' : ' clamp'}`}>{cmd.command}</code>
          {detail.length > 0 && <p className="small muted" dir="auto">{detail.join(' · ')}</p>}
        </div>
        <Risk risk={cmd.risk} />
        {out ? (
          <button type="button" className={`cmd-outcome btn${failed ? ' bad' : ''}`} aria-expanded={open} aria-label={`${open ? 'Hide' : 'Show'} output (${outcome})`} onClick={() => setOpen(!open)}>
            {outcome}
            <Icon name={open ? 'chevronDown' : 'chevron'} size={12} />
          </button>
        ) : (
          outcome && <span className={`cmd-outcome${failed ? ' bad' : ''}`}>{outcome}</span>
        )}
      </div>
      {cmd.context.kind === 'nested' && <p className="small warn-text cmd-inset">In {cmd.context.program}, not on the Mac</p>}
      {open && out && <pre className="ai-out cmd-inset">{out}</pre>}
    </div>
  );
}

function QuestionCard({ id, q, canAnswer, call }: { id: string; q: AIQuestion; canAnswer: boolean; call: Call }) {
  const [picked, setPicked] = useState<string[]>(() => (q.mode !== 'multiple' && q.recommended ? [q.recommended] : []));
  const [custom, setCustom] = useState('');
  const open = q.status === 'open';
  const ready = picked.length > 0 || custom.trim() !== '';
  const answer = () => {
    const text = custom.trim();
    call('ai.answer', { itemId: id, choices: text && q.mode !== 'multiple' ? [] : picked, text });
  };
  const toggle = (o: string) =>
    setPicked((p) => (q.mode === 'multiple' ? (p.includes(o) ? p.filter((x) => x !== o) : [...p, o]) : [o]));
  return (
    <div className={`ai-card${open ? ' attn ask' : ''}`}>
      <strong dir="auto">{q.question}</strong>
      {open && canAnswer ? (
        <>
          <div className="ai-options" role={q.mode === 'multiple' ? 'group' : 'radiogroup'}>
            {q.options?.map((o) => (
              <label key={o.id} className="ai-option">
                <input
                  type={q.mode === 'multiple' ? 'checkbox' : 'radio'}
                  name={`q-${id}`}
                  checked={picked.includes(o.id)}
                  onChange={() => {
                    toggle(o.id);
                    if (q.mode !== 'multiple') setCustom('');
                  }}
                />
                <span dir="auto">
                  {o.label}
                  {q.recommended === o.id && <em className="rec">Recommended</em>}
                  {o.description && <small className="muted">{o.description}</small>}
                </span>
              </label>
            ))}
          </div>
          {(q.mode === 'text' || q.allowCustom) && (
            <input dir="auto" value={custom} placeholder={q.mode === 'text' ? 'Your answer' : 'Something else…'} onChange={(e) => setCustom(e.target.value)} onKeyDown={(e) => e.key === 'Enter' && ready && answer()} />
          )}
          <div className="ai-actions">
            <button className="primary" disabled={!ready} onClick={answer}>
              Answer
            </button>
            <button title="Let the assistant decide" onClick={() => call('ai.answer', { itemId: id, dismiss: true })}>
              Skip
            </button>
          </div>
        </>
      ) : (
        <p className="small muted">
          {q.status === 'answered'
            ? `Answered: ${[...(q.answer?.choices ?? []).map((c) => q.options?.find((o) => o.id === c)?.label ?? c), q.answer?.text].filter(Boolean).join(', ')}`
            : q.status === 'open'
              ? 'Waiting for an answer.'
              : q.status === 'dismissed'
                ? 'Skipped'
                : 'No longer needed'}
        </p>
      )}
    </div>
  );
}
