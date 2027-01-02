import {
  EVENT_KIND_LABELS,
  eventText,
  formatDateTime,
  formatNullable,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Chip } from '../../ui/parts';

export function History({ task }: { task: TaskDetail }) {
  const events = (Array.isArray(task.events) ? task.events : [])
    .slice()
    .sort((a, b) => (Date.parse(b.at || '') || 0) - (Date.parse(a.at || '') || 0));
  const countLabel = t(events.length === 1 ? 'history.countOne' : 'history.countMany', {
    count: String(events.length),
  });

  return (
    <section className="af-card" aria-labelledby="history-heading">
      <div className="af-row task-section-head">
        <h2 id="history-heading" className="task-section-title af-display">
          {t('history.title')}
        </h2>
        <span className="task-section-count af-mono">{countLabel}</span>
      </div>

      {events.length === 0 ? (
        <p className="task-empty af-mono">{t('history.empty')}</p>
      ) : (
        <ol className="history-list">
          {events.map((ev, index) => {
            const kindLabel = EVENT_KIND_LABELS[ev.kind] || sanitizeSingleLine(formatNullable(ev.kind));
            const safeUrl = safeHttpsUrl(ev.url);
            return (
              <li key={`${ev.at || 'no-time'}:${ev.kind}:${index}`} className="history-item">
                <div className="history-head">
                  <Chip>{kindLabel}</Chip>
                  <time className="history-time af-mono" dateTime={ev.at || ''}>
                    {formatDateTime(ev.at)}
                  </time>
                </div>
                <p className="history-text">{sanitizeText(eventText(ev))}</p>
                {safeUrl && (
                  <a className="task-link history-link" href={safeUrl} target="_blank" rel="noopener noreferrer">
                    {t('history.link')}
                  </a>
                )}
              </li>
            );
          })}
        </ol>
      )}
    </section>
  );
}
