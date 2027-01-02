import { NO_DATA, formatInt, formatPercent, formatSpan, type MetricsData } from '../../js/app/shell.js';
import { t } from '../i18n';
import { sampledPercent, sampleText, tasksText } from './rules';

export function Kpis({ operations: ops, usage }: {
  operations: NonNullable<MetricsData['operations']>;
  usage: NonNullable<MetricsData['usage']>;
}) {
  const kpis = [
    [t('metrics.done'), formatInt(ops.done), '', ''],
    [t('metrics.tests'), formatPercent(sampledPercent(ops.first_pass_checks_pct, ops.first_pass_checks_sample)),
      sampleText(ops.first_pass_checks_pct, ops.first_pass_checks_sample), 'plasma'],
    [t('metrics.lead'), formatSpan(ops.median_lead_time_hours), tasksText(ops.lead_time_sample), ''],
    [t('metrics.wait'), formatSpan(ops.median_owner_wait_hours), tasksText(ops.lead_time_sample), 'warn'],
    [t('metrics.interventions'), formatInt(ops.owner_interventions), t('metrics.blockages'), 'warn'],
    [t('metrics.switches'), formatInt(ops.provider_switches), '', 'forge'],
    [t('metrics.agentTime'), formatSpan(usage.runs ? usage.agent_hours : null), '', 'plasma'],
    [t('metrics.failures'), formatInt(usage.runs ? usage.failed_runs : null),
      usage.runs ? t('metrics.of', { count: formatInt(usage.runs) }) : '', 'crit'],
    [t('metrics.deploys'), formatInt(ops.deploys_failed), ops.deploys_failed == null ? t('metrics.noDeploys') : '', 'acid'],
  ];
  return (
    <section className="metrics-kpis">
      {kpis.map(([label, value, note, tone]) => (
        <div className="metrics-kpi" key={label}>
          <span>{label}</span>
          <strong className={`af-display metrics-value metrics-${value === NO_DATA ? 'muted' : tone || 'normal'}`}>
            {value}
          </strong>
          {note && <small className="af-mono">{note}</small>}
        </div>
      ))}
    </section>
  );
}
