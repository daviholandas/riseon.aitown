import {
  CLI_LABELS, NO_DATA, formatInt, formatPercent, formatSpan, formatTokens, roleLabel, sanitizeSingleLine,
  type MetricsData, type MetricsGroup,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { CliLogo } from '../ui/CliLogo';
import { Bar, Table } from './charts';

function groupName(group: MetricsGroup) {
  const cli = group.cli ? CLI_LABELS[group.cli] || group.cli : '';
  return [cli, group.model || group.provider].filter((value): value is string => Boolean(value))
    .map((value) => sanitizeSingleLine(value)).join(' · ') || NO_DATA;
}

function groupCells(group: MetricsGroup) {
  return [
    formatInt(group.runs), formatInt(group.failed), formatSpan(group.hours), formatTokens(group.total),
    formatPercent(group.cached_pct == null ? null : Math.round(group.cached_pct)),
  ];
}

export function TokensByAgent({ usage }: { usage: NonNullable<MetricsData['usage']> }) {
  if (!usage.runs && !usage.daily?.length) return null;
  const agents = usage.by_agent || [];
  const agentMax = Math.max(1, ...agents.map((agent) => agent.total || 0));
  const today = usage.daily?.at(-1);
  const limits = usage.daily_limits || {};
  const headers = [t('metrics.runs'), t('metrics.failed'), t('metrics.time'), t('metrics.tokensLabel'), t('metrics.cached')];
  const total = usage.runs
    ? usage.cached_pct != null
      ? t('metrics.cache', { total: formatTokens(usage.total), percent: formatPercent(Math.round(usage.cached_pct)) })
      : t('metrics.total', { total: formatTokens(usage.total) })
    : t('metrics.noRuns');
  return (
    <section className="af-card">
      <div className="af-row">
        <strong className="af-mono metrics-heading">{t('metrics.tokens')}</strong>
        <span className="af-mono metrics-acid metrics-usage-total">{total}</span>
      </div>
      <div className="metrics-list">
        {agents.map((agent, index) => (
          <div key={index}>
            <div className="af-row">
              <span className="metrics-agent">
                <CliLogo cli={agent.cli} />
                <strong className="af-mono">{groupName(agent)}</strong>
              </span>
              <span className="af-mono metrics-plasma">{formatTokens(agent.total)}</span>
            </div>
            <Bar value={agent.total} max={agentMax} label={`${groupName(agent)}: ${formatTokens(agent.total)} tokens`} />
          </div>
        ))}
      </div>
      {today && limits.tokens ? (
        <div className="metrics-limits">
          <div className="af-mono metrics-warn metrics-heading">{t('metrics.limit')}</div>
          {([[t('metrics.tokensLabel'), today.tokens, limits.tokens], [t('metrics.runs'), today.runs, limits.runs]] as const)
            .filter((entry) => entry[2]).map(([label, value, max]) => (
              <div key={label}>
                <div className="af-row af-mono">
                  <span>{label}</span>
                  <span>{`${formatTokens(value)} de ${formatTokens(max)}`}</span>
                </div>
                <Bar tone="acid" value={value} max={max || 1}
                  label={`${label}: ${formatTokens(value)} de ${formatTokens(max)}`} />
              </div>
            ))}
        </div>
      ) : null}
      <details className="af-details">
        <summary>{t('metrics.usageTable')}</summary>
        <Table caption={t('metrics.byAgent')} headers={[t('metrics.agent'), ...headers]}
          rows={agents.map((agent) => [groupName(agent), ...groupCells(agent)])} />
        <Table caption={t('metrics.byRole')} headers={[t('metrics.role'), ...headers]}
          rows={(usage.by_role || []).map((group) => [sanitizeSingleLine(roleLabel(group.role)), ...groupCells(group)])} />
        <Table caption={t('metrics.byDay')} headers={[t('metrics.day'), t('metrics.runs'), t('metrics.tokensLabel')]}
          rows={(usage.daily || []).filter((day) => day.runs || day.tokens).map((day) => [
            sanitizeSingleLine(day.date).split('-').reverse().join('/'), formatInt(day.runs), formatTokens(day.tokens),
          ])} />
      </details>
    </section>
  );
}
