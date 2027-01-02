import { NO_DATA, formatDateTime, formatPercent, sanitizeSingleLine, type MetricsData } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Chip } from '../ui/parts';
import { Bar } from './charts';

export function Servers({ nodes }: { nodes: NonNullable<MetricsData['nodes']> }) {
  return (
    <section aria-label={t('metrics.servers')} className="af-grid-2">
      {nodes.length ? nodes.map((node, index) => (
        <article className="af-card af-rail-acid" key={index}>
          <div className="af-row">
            <strong className="af-display metrics-server-name">
              {node.name ? sanitizeSingleLine(node.name) : NO_DATA}
            </strong>
            <Chip tone={node.up === true ? 'acid' : node.up === false ? 'crit' : undefined}>
              {node.up === true ? `✓ ${t('metrics.online')}`
                : node.up === false ? `✕ ${t('metrics.offline')}` : NO_DATA}
            </Chip>
          </div>
          <div className="metrics-list">
            {([[t('metrics.cpu'), node.cpu_pct], [t('metrics.memory'), node.mem_pct], [t('metrics.disk'), node.disk_pct]] as const)
              .map(([label, value]) => (
                <div key={label}>
                  <div className="af-row af-mono">
                    <span>{label}</span>
                    <span>{formatPercent(value)}{value != null && value >= 85 ? ` · ${t('metrics.high')}` : ''}</span>
                  </div>
                  <Bar value={value} tone={value != null && value >= 85 ? 'crit' : value != null && value >= 70 ? 'warn' : 'acid'}
                    label={`${label}: ${formatPercent(value)}`} />
                </div>
              ))}
          </div>
          <div className="metrics-backup af-mono">
            <div>
              {t('metrics.backup')}: <strong>{formatDateTime(node.last_backup_at)}</strong>
            </div>
            <div>
              {t('metrics.restore')}: <strong
                className={formatDateTime(node.last_restore_test_at) !== NO_DATA ? 'metrics-acid' : undefined}>
                {formatDateTime(node.last_restore_test_at)}
              </strong>
            </div>
          </div>
        </article>
      )) : <div className="af-card">{t('metrics.none')}</div>}
    </section>
  );
}
