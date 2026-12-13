import { ReactNode, useEffect, useRef } from 'react';
import { SessionInfo, sessionLabel } from '../protocol';
import { Icon } from './Icon';
import { StatusDot } from './Sidebar';

interface Props {
  tabs: string[];
  sessions: Map<string, SessionInfo>;
  activeId: string | null;
  onSelect: (id: string) => void;
  onClose: (id: string) => void;
  /** Shown when the session list is not always visible. */
  onMenu?: () => void;
  /** Status and actions at the trailing edge. */
  children?: ReactNode;
}

/** The one bar above the terminal: sessions button, tabs, status and options. */
export function TabBar({ tabs, sessions, activeId, onSelect, onClose, onMenu, children }: Props) {
  const ref = useRef<HTMLDivElement>(null);
  useEffect(() => {
    ref.current?.querySelector('.tab.active')?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }, [activeId]);
  return (
    <header className="topbar">
      {onMenu && (
        <button className="icon-btn" aria-label="Sessions" title="Sessions" onClick={onMenu}>
          <Icon name="menu" />
        </button>
      )}
      <div className="tabs" role="tablist" aria-label="Open sessions" ref={ref}>
        {tabs.map((id) => {
          const s = sessions.get(id);
          const label = s ? sessionLabel(s) : 'Session';
          return (
            <div key={id} className={`tab${id === activeId ? ' active' : ''}`} role="presentation">
              <button className="tab-label" role="tab" aria-selected={id === activeId} onClick={() => onSelect(id)} title={label}>
                {s && <StatusDot s={s} />}
                <span>{label}</span>
              </button>
              <button className="tab-close" aria-label={`Close ${label}`} title="Close tab" onClick={() => onClose(id)}>
                <Icon name="close" size={14} />
              </button>
            </div>
          );
        })}
      </div>
      <div className="topbar-end">{children}</div>
    </header>
  );
}
