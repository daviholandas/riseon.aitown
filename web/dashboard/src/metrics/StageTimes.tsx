import { STAGES, formatSpan, stageLabel, type MetricsData } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Bar, Table } from './charts';

export function StageTimes({ operations }: { operations: NonNullable<MetricsData['operations']> }) {
  const stages = operations.stage_hours || {};
  const keys = (Object.keys(stages).length ? Object.keys(stages) : STAGES.map((stage) => stage.id))
    .filter((key) => key !== 'done');
  const max = Math.max(1, ...Object.values(stages).filter(
    (value): value is number => typeof value === 'number' && Number.isFinite(value) && value >= 0,
  ));
  return (
    <section className="af-card">
      <div className="af-row">
        <strong className="af-mono metrics-heading">{t('metrics.stages')}</strong>
        <span className="af-mono metrics-muted">{t('metrics.average')}</span>
      </div>
      <div className="metrics-list">
        {keys.map((key) => (
          <div key={key}>
            <div className="af-row">
              <span>{stageLabel(key)}</span>
              <span className="af-mono metrics-plasma">{formatSpan(stages[key])}</span>
            </div>
            <Bar value={stages[key]} max={max} label={`${stageLabel(key)}: ${formatSpan(stages[key])}`} />
          </div>
        ))}
      </div>
      <details className="af-details">
        <summary>{t('metrics.stageTable')}</summary>
        <Table caption={t('metrics.stages')} headers={[t('metrics.stage'), t('metrics.time')]}
          rows={keys.map((key) => [stageLabel(key), formatSpan(stages[key])])} />
      </details>
    </section>
  );
}
