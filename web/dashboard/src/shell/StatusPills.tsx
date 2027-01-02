import { useSyncExternalStore } from 'react';
import { state, subscribeStatus, type SseStatus } from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';

const LIVE: Record<SseStatus, MessageKey> = {
  live: 'live.live',
  reconnecting: 'live.reconnecting',
  connecting: 'live.connecting',
  offline: 'live.offline',
};

// LivePill shows the real state of the event stream in the prototype shape.
export function LivePill() {
  const status = useSyncExternalStore(subscribeStatus, () => state.sseStatus);
  const label = LIVE[status] ?? LIVE.offline;
  return (
    <span id="sse-status-pill" className={`sse-pill sse-${status}`} role="status" aria-live="polite">
      <span className="live-dot" />
      <span className="sse-label">{t(label)}</span>
    </span>
  );
}
