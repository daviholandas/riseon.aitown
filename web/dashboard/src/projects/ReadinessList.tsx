import { sanitizeSingleLine, sanitizeText, type ReadinessCheck } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Chip } from '../ui/parts';

export function ReadinessList({ checks }: { checks: ReadinessCheck[] }) {
  return (
    <ul className="readiness-list projects-list">
      {checks.map((check, index) => {
        const ok = check.status === 'ok';
        const unverified = check.status === 'unverified';
        return (
          <li
            key={`${check.id}-${index}`}
            className={unverified ? 'readiness-unverified chain-slot' : 'chain-slot'}
          >
            <div className="af-row readiness-row-head">
              <div>
                <strong>{sanitizeSingleLine(check.label)}</strong>{' '}
                <Chip>{t(check.blocking ? 'projects.required' : 'projects.recommended')}</Chip>
              </div>
              <Chip tone={ok ? 'acid' : !unverified && check.blocking ? 'crit' : 'warn'}>
                {t(ok ? 'projects.ok' : unverified ? 'projects.unverified' : 'projects.missing')}
              </Chip>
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
