import { actions, sanitizeSingleLine, state } from '../../js/app/shell.js';
import { t } from '../i18n';

export function Filters() {
  const metrics = state.metrics;
  const applied = metrics.appliedFilter;
  const showingPrevious = metrics.data && applied && (metrics.days !== applied.days || metrics.repo !== applied.repo);
  return (
    <>
      <div className="af-row metrics-filters">
        <div className="seg-group af-mono" role="group" aria-label={t('metrics.period')}>
          {[7, 30, 90].map((days) => (
            <button type="button" key={days} className={metrics.days === days ? 'seg-opt active' : 'seg-opt'}
              aria-pressed={metrics.days === days} data-focus-key={`metrics-days-${days}`}
              onClick={() => void actions.setMetricsFilter({ days })}>
              {t('metrics.days', { count: String(days) })}
            </button>
          ))}
        </div>
        <label className="metrics-project">
          <span className="sr-only">{t('metrics.project')}</span>
          <select className="af-select af-mono" value={metrics.repo} data-focus-key="metrics-repo"
            onChange={(event) => void actions.setMetricsFilter({ repo: event.target.value })}>
            <option value="">{t('metrics.all')}</option>
            {(state.projects.data?.projects || []).map((project) => (
              <option key={project.repo} value={project.repo}>{sanitizeSingleLine(project.repo)}</option>
            ))}
          </select>
        </label>
      </div>
      {showingPrevious && (
        <div className="af-mono metrics-muted" role="status">
          {t('metrics.showing', {
            days: String(applied.days),
            project: applied.repo ? sanitizeSingleLine(applied.repo) : t('metrics.all'),
          })}
        </div>
      )}
    </>
  );
}
