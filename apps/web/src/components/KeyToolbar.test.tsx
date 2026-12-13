import { describe, expect, it, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { useState } from 'react';
import { KeyToolbar } from './KeyToolbar';
import { consumeLatch, LatchState } from '../keys';

afterEach(cleanup);

function Harness({ onSend }: { onSend: (s: string) => void }) {
  const [ctrl, setCtrl] = useState<LatchState>('off');
  const [alt, setAlt] = useState<LatchState>('off');
  return (
    <KeyToolbar
      ctrl={ctrl}
      alt={alt}
      onCtrl={setCtrl}
      onAlt={setAlt}
      onKey={(s) => {
        onSend(s);
        setCtrl(consumeLatch);
        setAlt(consumeLatch);
      }}
      appCursor={() => false}
      onPaste={() => {}}
      onCompose={() => {}}
      onKeyboard={() => {}}
    />
  );
}

describe('KeyToolbar', () => {
  it('sends escape and arrows', () => {
    const sent: string[] = [];
    render(<Harness onSend={(s) => sent.push(s)} />);
    fireEvent.click(screen.getByLabelText('Escape'));
    fireEvent.click(screen.getByLabelText('Up'));
    expect(sent).toEqual(['\x1b', '\x1b[A']);
  });

  it('latches ctrl for one key, then releases', () => {
    const sent: string[] = [];
    render(<Harness onSend={(s) => sent.push(s)} />);
    const ctrl = screen.getByLabelText('Control');
    fireEvent.click(ctrl);
    expect(ctrl.getAttribute('aria-pressed')).toBe('true');
    fireEvent.click(screen.getByLabelText('Left'));
    expect(sent).toEqual(['\x1b[1;5D']);
    expect(ctrl.getAttribute('aria-pressed')).toBe('false');
  });

  it('locks ctrl on double tap', () => {
    const send = vi.fn();
    render(<Harness onSend={send} />);
    const ctrl = screen.getByLabelText('Control');
    fireEvent.click(ctrl);
    fireEvent.click(ctrl);
    fireEvent.click(screen.getByLabelText('Up'));
    fireEvent.click(screen.getByLabelText('Up'));
    expect(send).toHaveBeenNthCalledWith(2, '\x1b[1;5A');
    expect(ctrl.className).toContain('locked');
  });

  it('reveals extra keys', () => {
    render(<Harness onSend={() => {}} />);
    expect(screen.queryByLabelText('Page Up')).toBeNull();
    fireEvent.click(screen.getByLabelText('More keys'));
    expect(screen.getByLabelText('Page Up')).toBeTruthy();
    expect(screen.getByLabelText('Alt')).toBeTruthy();
    expect(screen.getByLabelText('Paste')).toBeTruthy();
    expect(screen.getByLabelText('Compose command')).toBeTruthy();
  });

  it('sends symbols, with ctrl applied when latched', () => {
    const sent: string[] = [];
    render(<Harness onSend={(s) => sent.push(s)} />);
    fireEvent.click(screen.getByLabelText('More keys'));
    fireEvent.click(screen.getByLabelText('Pipe'));
    fireEvent.click(screen.getByLabelText('Control'));
    fireEvent.click(screen.getByLabelText('Backslash'));
    expect(sent).toEqual(['|', '\x1c']);
  });

  it('repeats an arrow while it is held, and not again on release', () => {
    vi.useFakeTimers();
    try {
      const sent: string[] = [];
      render(<Harness onSend={(s) => sent.push(s)} />);
      const up = screen.getByLabelText('Up');
      fireEvent.pointerDown(up);
      vi.advanceTimersByTime(380 + 70 * 3);
      fireEvent.pointerUp(up);
      fireEvent.click(up); // the click that follows a hold
      const held = sent.length;
      expect(held).toBe(4);
      vi.advanceTimersByTime(500);
      expect(sent.length).toBe(held);
      fireEvent.pointerDown(up);
      fireEvent.pointerUp(up);
      fireEvent.click(up); // a plain tap sends once
      expect(sent.length).toBe(held + 1);
    } finally {
      vi.useRealTimers();
    }
  });

  it('does not repeat keys that are not meant to', () => {
    vi.useFakeTimers();
    try {
      const sent: string[] = [];
      render(<Harness onSend={(s) => sent.push(s)} />);
      fireEvent.pointerDown(screen.getByLabelText('Tab'));
      vi.advanceTimersByTime(2000);
      expect(sent).toEqual([]);
    } finally {
      vi.useRealTimers();
    }
  });
});
