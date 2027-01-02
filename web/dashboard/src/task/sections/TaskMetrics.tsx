import {
  formatCorrections,
  formatInt,
  formatPercent,
  formatSpan,
  formatTokens,
  stageLabel,
  type TaskDetail,
  type TaskMetrics as TaskMetricsData,
} from '../../../js/app/shell.js';
import { t, type MessageKey } from '../../i18n';

const TIME_PARTS: { key: keyof NonNullable<TaskMetricsData['breakdown']>; cls: string; label: MessageKey }[] = [
  { key: 'agents_hours', cls: 't-agents', label: 'taskMetrics.timeAgents' },
  { key: 'ci_hours', cls: 't-ci', label: 'taskMetrics.timeCi' },
  { key: 'owner_hours', cls: 't-owner', label: 'taskMetrics.timeOwner' },
  { key: 'other_hours', cls: 't-other', label: 'taskMetrics.timeOther' },
];

function TimeBar({ breakdown }: { breakdown: NonNullable<TaskMetricsData['breakdown']> }) {
  const total = TIME_PARTS.reduce((sum, p) => sum + Math.max(0, breakdown[p.key] || 0), 0);
  if (total <= 0) return null;

  let x = 0;
  const segments = TIME_PARTS.map((part) => {
    const width = (Math.max(0, breakdown[part.key] || 0) / total) * 1000;
    const seg = { key: part.key, cls: part.cls, x, width };
    x += width;
    return seg;
  }).filter((seg) => seg.width > 0);

  const label = TIME_PARTS.map((p) => `${t(p.label)}: ${formatSpan(breakdown[p.key])}`).join(', ');

  return (
    <div className="tm-time-block">
      <svg className="time-svg" viewBox="0 0 1000 10" preserveAspectRatio="none" role="img" aria-label={label}>
        {segments.map((seg) => (
          <rect
            key={seg.key}
            className={seg.cls}
            x={seg.x.toFixed(2)}
            y="0"
            width={seg.width.toFixed(2)}
            height="10"
          />
        ))}
      </svg>
      <ul className="time-legend" aria-label={t('taskMetrics.legendLabel')}>
        {TIME_PARTS.map((p) => (
          <li key={p.key} className="tm-legend-item">
            <span className={`legend-dot ${p.cls}`} aria-hidden="true" />
            <span>{t(p.label)}</span>
          </li>
        ))}
      </ul>
    </div>
  );
}

export function TaskMetrics({ task }: { task: TaskDetail }) {
  const m = task.metrics;
  if (!m || (!m.runs && !m.started_at)) {
    return (
      <section className="af-card" aria-labelledby="task-metrics-heading">
        <h2 id="task-metrics-heading" className="task-section-title af-display">
          {t('taskMetrics.title')}
        </h2>
        <p className="task-empty af-mono">{t('taskMetrics.empty')}</p>
      </section>
    );
  }

  const leadTime =
    m.lead_time_hours != null ? formatSpan(m.lead_time_hours) : m.merged_at ? formatSpan(null) : t('taskMetrics.noMergeYet');
  const firstPass =
    m.first_pass_checks == null ? formatSpan(null) : t(m.first_pass_checks ? 'taskMetrics.yes' : 'taskMetrics.no');
  const cached = m.tokens?.cached_pct;

  const tiles: { label: string; value: string }[] = [
    { label: t('taskMetrics.leadTime'), value: leadTime },
    { label: t('taskMetrics.agentHours'), value: formatSpan(m.agent_hours) },
    { label: t('taskMetrics.ownerWait'), value: formatSpan(m.owner_wait_hours) },
    { label: t('taskMetrics.tokens'), value: m.tokens ? formatTokens(m.tokens.total) : formatSpan(null) },
    { label: t('taskMetrics.cached'), value: cached == null ? formatSpan(null) : formatPercent(Math.round(cached)) },
    {
      label: t('taskMetrics.runs'),
      value: m.failed_runs
        ? t('taskMetrics.runsFailed', { total: formatInt(m.runs), failed: formatInt(m.failed_runs) })
        : formatInt(m.runs),
    },
    { label: t('taskMetrics.corrections'), value: formatCorrections(m.corrections) },
    { label: t('taskMetrics.firstPass'), value: firstPass },
    { label: t('taskMetrics.returns'), value: formatInt(m.returns) },
    { label: t('taskMetrics.readinessRounds'), value: formatInt(m.readiness_rounds) },
  ];

  const stages = Array.isArray(m.stages) ? m.stages : [];

  return (
    <section className="af-card task-metrics" aria-labelledby="task-metrics-heading">
      <div className="af-row task-section-head">
        <h2 id="task-metrics-heading" className="task-section-title af-display">
          {t('taskMetrics.title')}
        </h2>
      </div>

      <dl className="kpi-grid-9">
        {tiles.map((tile) => (
          <div key={tile.label} className="kpi-tile">
            <dt className="kpi-label af-mono">{tile.label}</dt>
            <dd className="kpi-val af-mono">{tile.value}</dd>
          </div>
        ))}
      </dl>

      {m.breakdown && <TimeBar breakdown={m.breakdown} />}

      {stages.length > 0 && (
        <ul className="stage-times af-mono" aria-label={t('taskMetrics.stagesLabel')}>
          {stages.map((s) => (
            <li key={s.stage} className="stage-time-row">
              <span className="stage-time-name">{stageLabel(s.stage)}</span>
              <strong className="stage-time-val">
                {s.entries > 1
                  ? t('taskMetrics.stageEntries', { span: formatSpan(s.hours), count: String(s.entries) })
                  : formatSpan(s.hours)}
              </strong>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
