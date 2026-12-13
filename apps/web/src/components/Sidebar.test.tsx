import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, screen } from '@testing-library/react';

afterEach(cleanup);
import { SessionInfo, Tree } from '../protocol';
import { sessionDetail, sessionTitle, Sidebar } from './Sidebar';
import { pairedUntil } from './Workspace';

function session(over: Partial<SessionInfo>): SessionInfo {
  return {
    id: 's1', groupId: 'g1', name: 'api', title: '', ephemeral: false, status: 'running',
    clients: 0, remoteClients: 0, sortOrder: 0, createdAt: 1, ...over,
  } as SessionInfo;
}

describe('sessionDetail', () => {
  it('shows the directory from a shell title, not user@host', () => {
    expect(sessionDetail(session({ title: 'me@my-mac: ~/src/api' }))).toBe('~/src/api');
  });
  it('keeps other titles as they are', () => {
    expect(sessionDetail(session({ title: 'vim main.go' }))).toBe('vim main.go');
  });
  it('says nothing when the title adds nothing', () => {
    expect(sessionDetail(session({ name: '', title: 'zsh' }))).toBe('');
    expect(sessionDetail(session({ title: 'api' }))).toBe('');
    expect(sessionDetail(session({ title: 'me@my-mac: ~' }))).toBe('');
  });
  it('explains sessions that are not running', () => {
    expect(sessionDetail(session({ status: 'exited', exitCode: 2 }))).toBe('Exited with code 2');
    expect(sessionDetail(session({ status: 'exited', exitCode: 0 }))).toBe('Exited');
    expect(sessionDetail(session({ status: 'stopped' }))).toMatch(/^Not running/);
  });
  it('says what a terminal is running, or ran last', () => {
    expect(sessionDetail(session({ activity: 'busy', program: 'node', command: 'npm run dev' }))).toBe('Running npm run dev');
    expect(sessionDetail(session({ activity: 'busy', program: 'vim' }))).toBe('Running vim');
    expect(sessionDetail(session({ activity: 'busy' }))).toBe('Running a command');
    expect(sessionDetail(session({ activity: 'idle', command: 'git status', lastExit: 0 }))).toBe('Idle · last: git status');
    expect(sessionDetail(session({ activity: 'idle', command: 'git push', lastExit: 128 }))).toBe('Idle · failed: git push');
    expect(sessionDetail(session({ activity: 'idle' }))).toBe('Idle');
  });
});

describe('sessionTitle', () => {
  it('uses the folder for a session nobody named', () => {
    expect(sessionTitle(session({ name: 'Terminal', currentDir: '/Users/me/src/api' }))).toBe('api');
    expect(sessionTitle(session({ name: 'Terminal', currentDir: '/Users/me' }))).toBe('Home');
    expect(sessionTitle(session({ name: 'Terminal', cwd: '/srv/www/' }))).toBe('www');
    expect(sessionTitle(session({ name: 'Terminal' }))).toBe('Terminal');
  });
  it('keeps a name someone chose', () => {
    expect(sessionTitle(session({ name: 'api', currentDir: '/Users/me/src/x' }))).toBe('api');
  });
});

describe('Sidebar', () => {
  const tree = (s: SessionInfo): Tree =>
    ({ groups: [{ id: 'g1', parentId: '', name: 'Personal', sortOrder: 0, collapsed: false }], sessions: [s] }) as unknown as Tree;
  const noop = () => {};

  it('does not count this browser as another remote device', () => {
    const s = session({ clients: 2, remoteClients: 1 });
    const { rerender } = render(<Sidebar tree={tree(s)} activeId="s1" openIds={['s1']} attachedId="s1" canCreate={false} onOpen={noop} onCreate={noop} />);
    expect(screen.queryByLabelText(/other remote/)).toBeNull();
    rerender(<Sidebar tree={tree(s)} activeId={null} openIds={[]} attachedId={null} canCreate={false} onOpen={noop} onCreate={noop} />);
    expect(screen.getByLabelText('1 other remote device connected')).toBeTruthy();
  });

  it('names the status of each session for screen readers', () => {
    const { rerender } = render(<Sidebar tree={tree(session({ status: 'exited' }))} activeId={null} openIds={[]} canCreate={false} onOpen={noop} onCreate={noop} />);
    expect(screen.getByLabelText('Exited')).toBeTruthy();
    rerender(<Sidebar tree={tree(session({ activity: 'idle', command: 'make', lastExit: 2 }))} activeId={null} openIds={[]} canCreate={false} onOpen={noop} onCreate={noop} />);
    expect(screen.getByLabelText('Idle, the last command failed')).toBeTruthy();
    expect(screen.getByText('Idle · failed: make')).toBeTruthy();
  });
});

describe('pairedUntil', () => {
  const now = new Date(2026, 11, 13, 14, 0);
  const at = (d: Date) => Math.floor(d.getTime() / 1000);
  it('uses the time today, then the day', () => {
    expect(pairedUntil(at(new Date(2026, 11, 13, 22, 5)), now)).toMatch(/^until .*22.05|^until .*10.05/);
    expect(pairedUntil(at(new Date(2026, 11, 14, 9, 0)), now)).toBe('until tomorrow');
    expect(pairedUntil(at(new Date(2027, 0, 12, 9, 0)), now)).toMatch(/^until .*12/);
    expect(pairedUntil(undefined, now)).toBe('');
  });
});
