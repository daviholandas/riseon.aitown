import { formatPercent, type MetricsData } from '../../js/app/shell.js';
import { t } from '../i18n';
import { sampledPercent, sampleText } from './rules';

export function Autonomy({ operations }: { operations: NonNullable<MetricsData['operations']> }) {
  const value = sampledPercent(operations.without_owner_fix_pct, operations.without_owner_fix_sample);
  const sample = sampleText(operations.without_owner_fix_pct, operations.without_owner_fix_sample);
  return (
    <section className="af-card af-rail-acid metrics-hero">
      <svg viewBox="0 0 100 100" className="metrics-gauge" role="img"
        aria-label={`${t('metrics.autonomy')}: ${formatPercent(value)}`}>
        <circle className="metrics-gauge-track" cx="50" cy="50" r="40" />
        {value !== null && (
          <circle className="metrics-gauge-value" cx="50" cy="50" r="40" strokeDasharray="251.2"
            strokeDashoffset={251.2 - 251.2 * Math.max(0, Math.min(100, value)) / 100}
            transform="rotate(-90 50 50)" />
        )}
        <text x="50" y="55" textAnchor="middle" className={value === null ? 'metrics-gauge-empty' : ''}>
          {formatPercent(value)}
        </text>
      </svg>
      <div>
        <div className="metrics-acid af-mono metrics-heading">{t('metrics.autonomy')}</div>
        <strong>{t('metrics.autonomyTitle')}</strong>
        {sample && <div className="metrics-autonomy-note">{t('metrics.autonomyNote', { sample })}</div>}
      </div>
    </section>
  );
}
