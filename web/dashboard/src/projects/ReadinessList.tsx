import { sanitizeSingleLine, sanitizeText, type ReadinessCheck } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Chip } from '../ui/parts';

export function ReadinessList({ checks }: { checks: ReadinessCheck[] }) {
  return (
    <ul className="readiness-list projects-list">
      {checks.map((check, index) => {
        const status =
          check.status === 'ok'
            ? 'ok'
            : check.status === 'unverified'
              ? 'unverified'
              : check.blocking
                ? 'missing'
                : 'recommended';
        const label =
          status === 'ok'
            ? 'projects.ok'
            : status === 'unverified'
              ? 'projects.unverified'
              : status === 'missing'
                ? 'projects.missing'
                : 'projects.recommended';
        return (
          <li
            key={`${check.id}-${index}`}
            className={status === 'unverified' ? 'readiness-unverified chain-slot' : 'chain-slot'}
          >
            <div className="af-row readiness-row-head">
              <div>
                <strong>{sanitizeSingleLine(check.label)}</strong>{' '}
                <Chip>{t(check.blocking ? 'projects.required' : 'projects.recommended')}</Chip>
              </div>
              <Chip tone={status === 'ok' ? 'acid' : status === 'missing' ? 'crit' : 'warn'}>{t(label)}</Chip>
            </div>
            {check.detail && <p>{sanitizeText(check.detail)}</p>}
            {check.action && <p>{sanitizeText(check.action)}</p>}
            {!!check.items?.length && (
              <ul>
                {check.items.map((item, i) => (
                  <li key={i}>{sanitizeSingleLine(item)}</li>
                ))}
              </ul>
            )}
          </li>
        );
      })}
    </ul>
  );
}
