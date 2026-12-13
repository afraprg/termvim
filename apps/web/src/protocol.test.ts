import { describe, expect, it } from 'vitest';
import { applyAIEvent, emptyAISnapshot, aiNeedsUser, type AIItem, type AISnapshot } from './protocol';

function apply(s: AISnapshot, ev: string, data: Record<string, unknown>): AISnapshot {
  const r = applyAIEvent(s, ev, { session: s.session, ...data });
  if (!('snapshot' in r)) throw new Error('not applied: ' + JSON.stringify(r));
  return r.snapshot;
}

describe('applyAIEvent', () => {
  it('applies events in order and streams text', () => {
    let s = emptyAISnapshot('s1');
    s = apply(s, 'agent.item', { seq: 1, item: { id: 'u', kind: 'user', ts: 1, run: 1, text: 'hi' } });
    s = apply(s, 'agent.started', { seq: 2, run: 1, provider: 'mock', model: 'm' });
    s = apply(s, 'agent.message.delta', { seq: 3, itemId: 'a', delta: 'Hel' });
    s = apply(s, 'agent.message.delta', { seq: 4, itemId: 'a', delta: 'lo' });
    expect(s.items.map((i) => i.text)).toEqual(['hi', 'Hello']);
    expect(s.busy).toBe(true);
    s = apply(s, 'agent.item', { seq: 5, item: { id: 'a', kind: 'assistant', ts: 2, run: 1, text: 'Hello.' } });
    expect(s.items[1].text).toBe('Hello.');
    expect(s.items[1].streaming).toBeUndefined();
    s = apply(s, 'agent.idle', { seq: 6, run: 1 });
    expect(s.busy).toBe(false);
    expect(s.seq).toBe(6);
  });

  it('ignores duplicates and asks for a resync on a gap', () => {
    const s = { ...emptyAISnapshot('s1'), seq: 5 };
    expect(applyAIEvent(s, 'agent.state', { session: 's1', seq: 5, state: 'planning' })).toEqual({ ignored: true });
    expect(applyAIEvent(s, 'agent.state', { session: 's1', seq: 3, state: 'planning' })).toEqual({ ignored: true });
    expect(applyAIEvent(s, 'agent.state', { session: 's1', seq: 7, state: 'planning' })).toEqual({ resync: true });
    expect(applyAIEvent(s, 'agent.state', { session: 'other', seq: 6, state: 'planning' })).toEqual({ ignored: true });
  });

  it('keeps a live command tail until the command completes', () => {
    const cmd: AIItem = { id: 'c', kind: 'command', ts: 1, run: 1, command: { command: 'make', phase: 'change', risk: 'medium', context: { kind: 'local' }, status: 'running' } };
    let s = apply(emptyAISnapshot('s'), 'command.started', { seq: 1, item: cmd });
    s = apply(s, 'command.output', { seq: 2, itemId: 'c', output: 'building…', bytes: 9 });
    expect(s.items[0].command?.liveOutput).toBe('building…');
    s = apply(s, 'agent.item', { seq: 3, item: { ...cmd, command: { ...cmd.command!, approvedBy: 'once' } } });
    expect(s.items[0].command?.liveOutput).toBe('building…');
    s = apply(s, 'command.completed', { seq: 4, item: { ...cmd, command: { ...cmd.command!, status: 'done', exitCode: 0, output: 'ok' } } });
    expect(s.items[0].command?.liveOutput).toBeUndefined();
    expect(s.items[0].command?.output).toBe('ok');
  });

  it('finds open questions and replaces state on reset', () => {
    let s = apply(emptyAISnapshot('s'), 'agent.question.requested', {
      seq: 1, item: { id: 'q', kind: 'question', ts: 1, run: 1, question: { question: 'Port?', mode: 'single', options: [{ id: 'a', label: '80' }], allowCustom: true, status: 'open' } },
    });
    expect(aiNeedsUser(s)?.id).toBe('q');
    s = apply(s, 'agent.reset', { seq: 2, snapshot: { ...emptyAISnapshot('s'), seq: 1 } });
    expect(s.items).toEqual([]);
    expect(s.seq).toBe(2);
    expect(aiNeedsUser(s)).toBeUndefined();
  });
});
