import { actions, formatInt, NO_DATA, sanitizeSingleLine, state } from '../../js/app/shell.js';
import { t } from '../i18n';
import { CliGrid } from './CliGrid';
import { Chip } from '../ui/parts';
import { TeamCard } from './TeamCard';

export function Agents() {
  const runtime = state.clis.data?.enabled === true;
  const models = state.models.data;
  const clis = state.clis.data;
  const activity = state.agents.data?.agents || [];
  const allRoles = runtime ? clis?.roles : models?.roles;
  const limits = clis?.limits;
  const errors = [state.clis.error, state.agents.error, state.models.error].filter(Boolean);
  const loading = (!clis && state.clis.loading) || (!state.agents.data && state.agents.loading)
    || (!models && state.models.loading);
  const team = (role: string) => (
    <TeamCard
      key={role}
      roleId={role}
      runtimeRole={clis?.roles?.find(item => item.role === role)}
      modelRole={models?.roles?.find(item => item.role === role)}
      activity={activity.filter(agent => agent.role === role)}
      runtime={runtime}
    />
  );
  return (
    <main id="main-content" className="af-main" tabIndex={-1}>
      <div className="af-stack agents-root">
        <div className="af-row">
          <div>
            <div className="af-eyebrow">{t('agents.eyebrow')}</div>
            <h1 className="af-title">{t('agents.title')}</h1>
          </div>
          <button
            type="button"
            className="af-btn af-btn-xs"
            data-focus-key="agents-refresh"
            disabled={state.models.refreshing || state.clis.loading || state.agents.loading}
            onClick={() => { void Promise.all([actions.refreshModelsCatalog(), actions.loadCLIs(), actions.loadAgents()]); }}
          >
            {t('agents.catalog')}
          </button>
        </div>
        {errors.map((error, index) => (
          <div className="af-card af-rail-crit agents-notice" role="alert" key={index}>
            {sanitizeSingleLine(error!)}{' '}
            <button
              type="button"
              className="af-btn af-btn-xs"
              onClick={() => { void Promise.all([actions.loadCLIs(), actions.loadAgents(), actions.loadModels()]); }}
            >
              {t('agents.retry')}
            </button>
          </div>
        ))}
        {clis?.warning && <div className="af-card af-rail-warn agents-notice" role="alert">{sanitizeSingleLine(clis.warning)}</div>}
        {models?.warning && <div className="af-card af-rail-warn agents-notice" role="alert">{sanitizeSingleLine(models.warning)}</div>}
        {models?.catalog?.providers?.filter(provider => !provider.ok && provider.error).map(provider => (
          <div className="af-card af-rail-warn agents-notice" role="status" key={provider.provider}>
            {t('agents.catalogWarning', { message: `${sanitizeSingleLine(provider.label)} · ${sanitizeSingleLine(provider.error!)}` })}
          </div>
        ))}
        {loading ? <p role="status">{t('agents.loading')}</p> : (
          <>
            {runtime && <CliGrid clis={clis?.clis} />}
            {!runtime && Boolean(models?.catalog?.providers?.length) && (
              <details className="af-card agents-catalog">
                <summary>{t('agents.catalogTitle')}</summary>
                <div className="agents-tags">
                  {models?.catalog?.providers?.map(provider => (
                    <Chip key={provider.provider} tone={provider.ok ? 'acid' : 'crit'}>
                      {sanitizeSingleLine(provider.label)} · {provider.ok ? formatInt(provider.models?.length) : t('agents.unavailable')}
                    </Chip>
                  ))}
                </div>
              </details>
            )}
            <section className="agents-teams" aria-labelledby="agents-fallback-heading">
              <div className="af-row">
                <h2 id="agents-fallback-heading" className="agents-label af-mono">{t('agents.fallback')}</h2>
                <span className="agents-fallback-note af-mono">{t('agents.reorderNote')}</span>
              </div>
              {!allRoles?.length && !activity.length ? (
                <p className="af-card agents-empty af-mono">{t('agents.noAgents')}</p>
              ) : (
                <>
                  {team('engineer')}
                  <div className="agents-team-pair">{['lead', 'reviewer'].map(team)}</div>
                  <div className="agents-housekeeper">{team('housekeeper')}</div>
                </>
              )}
            </section>
            {runtime && (
              <div className="agents-limits af-mono">
                {t('agents.limits', {
                  changes: limits?.agent_changes == null ? NO_DATA : formatInt(limits.agent_changes),
                  tokens: limits?.task_tokens == null ? NO_DATA : formatInt(limits.task_tokens),
                })}
              </div>
            )}
          </>
        )}
      </div>
    </main>
  );
}
