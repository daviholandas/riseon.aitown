import { actions, sanitizeSingleLine, state } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Autonomy } from './Autonomy';
import { Filters } from './Filters';
import { Kpis } from './Kpis';
import { RecentTasks } from './RecentTasks';
import { Servers } from './Servers';
import { StageTimes } from './StageTimes';
import { TokensByAgent } from './TokensByAgent';

export function Metrics() {
  const metrics = state.metrics;
  const data = metrics.data;
  const operations = data?.operations || {};
  const usage = data?.usage || {};
  return (
    <main id="main-content" className="af-main metrics-main" tabIndex={-1}>
      <div className="af-stack metrics-screen">
        <div className="af-row">
          <div>
            <div className="af-eyebrow">{t('metrics.eyebrow')}</div>
            <h1 className="af-title">{t('metrics.title')}</h1>
          </div>
          <button type="button" className="af-btn af-btn-xs" data-focus-key="metrics-refresh"
            onClick={() => void actions.loadMetrics()}>
            {t('metrics.refresh')}
          </button>
        </div>
        <Filters />
        {metrics.loading && !data && <div className="af-card" role="status">{t('metrics.loading')}</div>}
        {metrics.error && (
          <div className="af-card" role="alert">
            {sanitizeSingleLine(metrics.error)}
            <button type="button" className="af-btn af-btn-xs" onClick={() => void actions.loadMetrics()}>
              {t('metrics.retry')}
            </button>
          </div>
        )}
        {!metrics.loading && !metrics.error && !data && <div className="af-card">{t('metrics.empty')}</div>}
        {data && (
          <>
            {!operations.done && !operations.lead_time_sample && (
              <div className="af-card" role="status">{t('metrics.noDelivery')}</div>
            )}
            <Autonomy operations={operations} />
            <Kpis operations={operations} usage={usage} />
            <RecentTasks tasks={data.tasks || []} />
            <TokensByAgent usage={usage} />
            <StageTimes operations={operations} />
            <Servers nodes={data.nodes || []} />
          </>
        )}
      </div>
    </main>
  );
}
