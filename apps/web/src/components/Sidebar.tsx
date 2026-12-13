import { useMemo, useState } from 'react';
import { GroupInfo, SessionInfo, Tree } from '../protocol';
import { Icon } from './Icon';

interface Props {
  tree: Tree;
  activeId: string | null;
  /** Sessions open as tabs in this browser. */
  openIds: string[];
  /** The session this browser is connected to now, so it is not counted as "someone else". */
  attachedId?: string | null;
  canCreate: boolean;
  onOpen: (id: string) => void;
  onCreate: (groupId: string) => void;
}

interface Node {
  group: GroupInfo;
  children: Node[];
  sessions: SessionInfo[];
}

function buildTree(tree: Tree, filter: string): Node[] {
  const nodes = new Map<string, Node>();
  for (const g of tree.groups) nodes.set(g.id, { group: g, children: [], sessions: [] });
  const q = filter.trim().toLowerCase();
  for (const s of tree.sessions) {
    if (q && !`${s.name} ${s.title ?? ''} ${s.currentDir ?? ''} ${s.command ?? ''} ${s.program ?? ''}`.toLowerCase().includes(q)) continue;
    nodes.get(s.groupId)?.sessions.push(s);
  }
  const roots: Node[] = [];
  for (const n of nodes.values()) {
    const parent = n.group.parentId ? nodes.get(n.group.parentId) : undefined;
    if (parent) parent.children.push(n);
    else roots.push(n);
  }
  const sortRec = (ns: Node[]) => {
    ns.sort((a, b) => a.group.sortOrder - b.group.sortOrder || a.group.name.localeCompare(b.group.name));
    ns.forEach((n) => {
      n.sessions.sort((a, b) => a.sortOrder - b.sortOrder || a.createdAt - b.createdAt);
      sortRec(n.children);
    });
  };
  sortRec(roots);
  if (!q) return roots;
  const prune = (ns: Node[]): Node[] =>
    ns.map((n) => ({ ...n, children: prune(n.children) })).filter((n) => n.sessions.length > 0 || n.children.length > 0);
  return prune(roots);
}

type Look = 'busy' | 'idle' | 'failed' | 'stopped' | 'exited';

function look(s: SessionInfo): Look {
  if (s.status !== 'running') return s.status;
  if (s.activity !== 'idle') return 'busy'; // an older core does not say: running is all we know
  return s.command && s.lastExit ? 'failed' : 'idle';
}

const lookWord: Record<Look, string> = {
  busy: 'Running', idle: 'Idle', failed: 'Idle, the last command failed', stopped: 'Not running', exited: 'Exited',
};

/** State by shape as well as colour: filled (busy), ring (idle), ring with a mark (failed), dashed (not running), cross (exited). */
export function StatusDot({ s }: { s: SessionInfo }) {
  const l = look(s);
  return <span className={`dot ${l}`} role="img" aria-label={lookWord[l]} title={lookWord[l]} />;
}

/** The name the core gives a session nobody named. */
const defaultName = 'Terminal';

/** A title that tells sessions apart: the name someone gave it, else the folder it is in. */
export function sessionTitle(s: SessionInfo): string {
  if (s.name && s.name !== defaultName) return s.name;
  const dir = s.currentDir || s.cwd || '';
  if (/^\/(Users|home)\/[^/]+\/?$/.test(dir)) return 'Home';
  const last = dir.split('/').filter(Boolean).pop();
  return last || s.name || s.title || defaultName;
}

/** What to say under a session's title: what the terminal is doing. */
export function sessionDetail(s: SessionInfo): string {
  if (s.status === 'exited') return s.exitCode != null && s.exitCode !== 0 ? `Exited with code ${s.exitCode}` : 'Exited';
  if (s.status === 'stopped') return 'Not running: starts when opened';
  if (s.activity === 'busy') return `Running ${s.command || s.program || 'a command'}`;
  if (s.activity === 'idle' && s.command) return `Idle · ${s.lastExit ? 'failed' : 'last'}: ${s.command}`;
  if (s.activity === 'idle') return 'Idle';
  if (!s.name || !s.title || s.title === s.name) return '';
  // Shells title themselves "user@host: ~/dir"; only the directory tells sessions apart.
  const m = /^[^\s@:]+@[^\s:]+:\s*(\S.*)$/.exec(s.title);
  const detail = m ? m[1] : s.title;
  return detail === '~' ? '' : detail; // the home folder is the ordinary case
}

export function Sidebar({ tree, activeId, openIds, attachedId, canCreate, onOpen, onCreate }: Props) {
  const [filter, setFilter] = useState('');
  const [collapsed, setCollapsed] = useState<Record<string, boolean>>({});
  const roots = useMemo(() => buildTree(tree, filter), [tree, filter]);
  const searchable = tree.sessions.length > 5 || filter !== '';

  const renderNode = (n: Node, depth: number) => {
    const isCollapsed = collapsed[n.group.id] ?? n.group.collapsed;
    return (
      <li key={n.group.id} className={depth === 0 ? 'workspace' : 'group'}>
        <div className="group-row" style={{ paddingLeft: 4 + depth * 14 }}>
          <button
            className="disclosure"
            aria-expanded={!isCollapsed}
            aria-label={`${isCollapsed ? 'Expand' : 'Collapse'} ${n.group.name}`}
            onClick={() => setCollapsed({ ...collapsed, [n.group.id]: !isCollapsed })}
          >
            <Icon name="chevron" size={14} />
          </button>
          {n.group.color && <span className="swatch" style={{ background: n.group.color }} />}
          <span className="group-name">{n.group.name}</span>
          {canCreate && (
            <button className="icon-btn" aria-label={`New terminal in ${n.group.name}`} title="New terminal" onClick={() => onCreate(n.group.id)}>
              <Icon name="plus" size={18} />
            </button>
          )}
        </div>
        {!isCollapsed && (
          <ul>
            {n.children.map((c) => renderNode(c, depth + 1))}
            {n.sessions.map((s) => {
              const detail = sessionDetail(s);
              const others = Math.max(0, s.remoteClients - (s.id === attachedId ? 1 : 0));
              return (
                <li key={s.id}>
                  <button
                    className={`session-row${s.id === activeId ? ' active' : ''}`}
                    style={{ paddingLeft: 16 + depth * 14 }}
                    onClick={() => onOpen(s.id)}
                    aria-current={s.id === activeId ? 'true' : undefined}
                  >
                    <StatusDot s={s} />
                    <span className="session-text">
                      <span className="session-name">{sessionTitle(s)}</span>
                      {detail && <span className="session-sub">{detail}</span>}
                    </span>
                    {others > 0 && (
                      <span className="shared" title="Other remote devices are connected" aria-label={`${others} other remote ${others === 1 ? 'device' : 'devices'} connected`}>
                        <Icon name="shared" size={15} />
                        {others}
                      </span>
                    )}
                    {openIds.includes(s.id) && s.id !== activeId && <span className="open-mark">Open</span>}
                  </button>
                </li>
              );
            })}
          </ul>
        )}
      </li>
    );
  };

  return (
    <nav className="sidebar" aria-label="Sessions">
      {searchable && (
        <label className="search">
          <Icon name="search" size={16} />
          <input type="search" placeholder="Search sessions" value={filter} onChange={(e) => setFilter(e.target.value)} aria-label="Search sessions" />
        </label>
      )}
      <ul className="tree">{roots.map((r) => renderNode(r, 0))}</ul>
      {tree.sessions.length === 0 && (
        <div className="list-empty">
          <p>No sessions are shared with this device.</p>
          <p className="muted small">
            {canCreate ? 'Use + next to a group to open a terminal.' : 'On your Mac, open Remote Access and edit this device to share sessions with it.'}
          </p>
        </div>
      )}
      {tree.sessions.length > 0 && roots.length === 0 && <p className="muted pad">No sessions match “{filter}”.</p>}
    </nav>
  );
}
