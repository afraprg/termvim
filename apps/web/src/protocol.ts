// Wire protocol shared with the core (see docs/protocol.md).

export const Op = { Output: 0x01, Input: 0x02, Snapshot: 0x03, Resize: 0x04 } as const;

export interface Frame {
  op: number;
  ch: number;
  offset: number; // absolute stream offset (start of data)
  cols: number;
  rows: number;
  data: Uint8Array;
}

export function decodeFrame(buf: ArrayBuffer): Frame {
  const v = new DataView(buf);
  if (buf.byteLength < 5) throw new Error('short frame');
  const op = v.getUint8(0);
  const ch = v.getUint32(1);
  const f: Frame = { op, ch, offset: 0, cols: 0, rows: 0, data: new Uint8Array(0) };
  switch (op) {
    case Op.Output:
      if (buf.byteLength < 13) throw new Error('short output frame');
      f.offset = Number(v.getBigUint64(5));
      f.data = new Uint8Array(buf, 13);
      break;
    case Op.Snapshot:
      if (buf.byteLength < 17) throw new Error('short snapshot frame');
      f.offset = Number(v.getBigUint64(5));
      f.cols = v.getUint16(13);
      f.rows = v.getUint16(15);
      f.data = new Uint8Array(buf, 17);
      break;
    case Op.Resize:
      if (buf.byteLength < 9) throw new Error('short resize frame');
      f.cols = v.getUint16(5);
      f.rows = v.getUint16(7);
      break;
    default:
      throw new Error(`unknown opcode ${op}`);
  }
  return f;
}

export function encodeInput(ch: number, data: Uint8Array): Uint8Array<ArrayBuffer> {
  const out = new Uint8Array(new ArrayBuffer(5 + data.length));
  const v = new DataView(out.buffer);
  v.setUint8(0, Op.Input);
  v.setUint32(1, ch);
  out.set(data, 5);
  return out;
}

export const MAX_INPUT_CHUNK = 32 * 1024;

export type SessionStatus = 'stopped' | 'running' | 'exited';

export interface SessionInfo {
  id: string;
  groupId: string;
  name: string;
  title?: string;
  icon?: string;
  color?: string;
  ephemeral: boolean;
  sortOrder: number;
  status: SessionStatus;
  exitCode?: number;
  pid?: number;
  cols?: number;
  rows?: number;
  clients: number;
  remoteClients: number;
  createdAt: number;
  /** The folder the session starts in, and the one its shell is in now. */
  cwd?: string;
  currentDir?: string;
  /** What a running session is doing: a program has the terminal, or the shell is at its prompt. */
  activity?: 'busy' | 'idle';
  /** The foreground program while busy, e.g. "vim". */
  program?: string;
  /** The command line running now, or the last one run. Reported through terminal output: text to show, never to trust. */
  command?: string;
  /** Exit code of the last finished command, when idle and known. */
  lastExit?: number;
  /** Unix ms: when the session became busy or idle. */
  activitySince?: number;
}

export interface GroupInfo {
  id: string;
  parentId?: string;
  name: string;
  icon?: string;
  color?: string;
  sortOrder: number;
  collapsed: boolean;
}

export interface ProfileInfo {
  id: string;
  name: string;
}

export interface Tree {
  groups: GroupInfo[];
  sessions: SessionInfo[];
  profiles: ProfileInfo[];
}

export type AIGrant = 'none' | 'view' | 'prompt' | 'approve';

export interface DeviceGrant {
  id: string;
  name: string;
  mode: 'read' | 'interactive';
  canCreate: boolean;
  trusted?: boolean;
  expiresAt?: number;
  ai?: AIGrant;
}

export interface ProtocolError {
  code: string;
  message: string;
}

export function sessionLabel(s: SessionInfo): string {
  return s.name || s.title || 'Terminal';
}

// ---- AI assistant (docs/protocol.md §2.4) ----

export type AIState =
  | 'idle' | 'planning' | 'inspecting' | 'awaiting_user_input' | 'awaiting_approval'
  | 'executing' | 'analyzing' | 'verifying' | 'completed' | 'failed' | 'cancelled';

export type Risk = 'low' | 'medium' | 'high';

export interface AICommand {
  command: string;
  purpose?: string;
  phase: 'inspect' | 'change' | 'verify';
  risk: Risk;
  sensitive?: boolean;
  remote?: boolean;
  reasons?: string[];
  context: { kind: string; program?: string };
  cwd?: string;
  status: 'pending' | 'running' | 'done' | 'denied' | 'refused' | 'cancelled' | 'timed_out';
  approvedBy?: string;
  exitCode?: number;
  durationMs?: number;
  output?: string;
  truncated?: boolean;
  redactions?: number;
  interrupted?: boolean;
  cwdAfter?: string;
  error?: string;
  /** Live tail while running (from command.output). Not sent by the core in items. */
  liveOutput?: string;
}

export interface AIOption { id: string; label: string; description?: string }

export interface AIQuestion {
  question: string;
  mode: 'single' | 'multiple' | 'text';
  options?: AIOption[];
  recommended?: string;
  allowCustom: boolean;
  status: 'open' | 'answered' | 'dismissed' | 'cancelled';
  answer?: { choices?: string[]; text?: string; by?: string };
}

export interface AIApproval {
  commandItem?: string;
  action: string;
  reason?: string;
  risk: Risk;
  sensitive?: boolean;
  allowConversation: boolean;
  desktopOnly: boolean;
  status: 'open' | 'approved' | 'denied' | 'expired' | 'cancelled';
  decision?: string;
  by?: string;
  expiresAt: number;
}

export interface AICheck { description: string; commandId?: string; passed: boolean; evidence?: string; valid: boolean }

export interface AIResult {
  outcome: 'success' | 'verified' | 'partial' | 'failed' | 'cancelled' | 'unverified';
  claimed?: string;
  summary: string;
  checks?: AICheck[];
  downgraded?: string;
}

export interface AIItem {
  id: string;
  kind: 'user' | 'assistant' | 'command' | 'question' | 'approval' | 'plan' | 'result' | 'notice' | 'error';
  ts: number;
  run: number;
  text?: string;
  streaming?: boolean;
  command?: AICommand;
  question?: AIQuestion;
  approval?: AIApproval;
  plan?: { title: string; status: string }[];
  result?: AIResult;
}

export interface AIUsage { inputTokens: number; outputTokens: number; cachedTokens?: number }

export interface AISnapshot {
  session: string;
  seq: number;
  state: AIState;
  busy: boolean;
  run: number;
  mode: string;
  provider: string;
  model: string;
  override?: { mode?: string; provider?: string; model?: string };
  items: AIItem[];
  usage: AIUsage;
}

export interface AIStatus {
  enabled: boolean;
  access?: AIGrant;
  provider: string;
  model: string;
  mode: string;
  providers?: { id: string; name: string; connected: boolean; billing: string }[];
}

/** Result of applying an event: the new snapshot, or "resync" on a gap. */
export type AIApply = { snapshot: AISnapshot } | { resync: true } | { ignored: true };

const itemEvents = new Set([
  'agent.item', 'agent.plan.updated', 'agent.question.requested', 'agent.approval.requested',
  'command.started', 'command.completed', 'agent.verification.updated',
]);

function upsert(items: AIItem[], item: AIItem): AIItem[] {
  const i = items.findIndex((x) => x.id === item.id);
  if (i < 0) return [...items, item];
  const prev = items[i];
  // A finished command drops its live tail; a running one keeps it.
  const next = item.command && prev.command?.liveOutput && item.command.status === 'running'
    ? { ...item, command: { ...item.command, liveOutput: prev.command.liveOutput } }
    : item;
  const out = items.slice();
  out[i] = next;
  return out;
}

/**
 * Applies one AI event to a snapshot. Events carry a per-conversation seq:
 * duplicates are ignored and a gap asks the caller to fetch ai.get again.
 */
export function applyAIEvent(s: AISnapshot, ev: string, data: Record<string, unknown>): AIApply {
  const seq = Number(data.seq);
  if (!Number.isFinite(seq) || data.session !== s.session) return { ignored: true };
  if (seq <= s.seq) return { ignored: true };
  if (seq !== s.seq + 1) return { resync: true };
  let n: AISnapshot = { ...s, seq };
  if (itemEvents.has(ev) && data.item) {
    n.items = upsert(s.items, data.item as AIItem);
  } else {
    switch (ev) {
      case 'agent.message.delta': {
        const id = String(data.itemId);
        const delta = String(data.delta ?? '');
        const i = s.items.findIndex((x) => x.id === id);
        if (i < 0) {
          n.items = [...s.items, { id, kind: 'assistant', ts: Date.now(), run: s.run, text: delta, streaming: true }];
        } else {
          n.items = s.items.slice();
          n.items[i] = { ...s.items[i], text: (s.items[i].text ?? '') + delta, streaming: true };
        }
        break;
      }
      case 'command.output': {
        const i = s.items.findIndex((x) => x.id === data.itemId);
        if (i >= 0 && s.items[i].command) {
          n.items = s.items.slice();
          n.items[i] = { ...s.items[i], command: { ...s.items[i].command!, liveOutput: String(data.output ?? '') } };
        }
        break;
      }
      case 'agent.state':
        n.state = data.state as AIState;
        break;
      case 'agent.started':
        n.busy = true;
        n.run = Number(data.run);
        if (typeof data.provider === 'string') n.provider = data.provider;
        if (typeof data.model === 'string') n.model = data.model;
        break;
      case 'agent.idle':
        n.busy = false;
        break;
      case 'agent.usage':
        n.usage = data.usage as AIUsage;
        break;
      case 'agent.configured':
        n.override = data.override as AISnapshot['override'];
        n.mode = String(data.mode ?? n.mode);
        n.provider = String(data.provider ?? n.provider);
        n.model = String(data.model ?? n.model);
        break;
      case 'agent.reset':
        n = { ...(data.snapshot as AISnapshot), seq };
        break;
    }
  }
  return { snapshot: n };
}

export function emptyAISnapshot(session: string): AISnapshot {
  return { session, seq: 0, state: 'idle', busy: false, run: 0, mode: 'smart', provider: '', model: '', items: [], usage: { inputTokens: 0, outputTokens: 0 } };
}

/** Whether the AI conversation needs the user (an open question or approval). */
export function aiNeedsUser(s: AISnapshot): AIItem | undefined {
  return s.items.find((i) => (i.question?.status === 'open') || (i.approval?.status === 'open'));
}
