import { useSyncExternalStore } from 'react';
import { notifyMeta, state, subscribeStatus, type SseStatus } from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';

const LIVE: Record<SseStatus, { label: MessageKey; dot: string }> = {
  live: { label: 'live.live', dot: 'status-dot-live' },
  reconnecting: { label: 'live.reconnecting', dot: 'status-dot-warn' },
  connecting: { label: 'live.connecting', dot: 'status-dot-warn' },
  offline: { label: 'live.offline', dot: 'status-dot-crit' },
};

// LivePill shows the real state of the event stream.
export function LivePill() {
  const status = useSyncExternalStore(subscribeStatus, () => state.sseStatus);
  const { label, dot } = LIVE[status] ?? LIVE.offline;
  return (
    <span id="sse-status-pill" className={`sse-pill sse-${status}`} role="status" aria-live="polite">
      <span className={`status-dot ${dot}`} />
      <span className="sse-label">{t(label)}</span>
    </span>
  );
}

export function AlertsPill() {
  const notifications = useSyncExternalStore(subscribeStatus, () => state.board.data?.notifications);
  const { label, dot, title } = notifyMeta(notifications);
  return (
    <span id="notify-status-pill" className="sse-pill" role="status" aria-live="polite" title={title}>
      <span className={`status-dot ${dot}`} />
      <span className="notify-label">{label}</span>
    </span>
  );
}
