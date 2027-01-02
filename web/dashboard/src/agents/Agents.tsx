import { actions, formatInt, NO_DATA, sanitizeSingleLine, state } from '../../js/app/shell.js';
import { t } from '../i18n';
import { CliGrid } from './CliGrid';
import { TeamCard } from './TeamCard';

export function Agents() {
  const runtime = state.clis.data?.enabled === true;
  const models = state.models.data;
  const clis = state.clis.data;
  const activity = state.agents.data?.agents || [];
  const roles = ['engineer', 'lead', 'reviewer', 'housekeeper'];
  const allRoles = runtime ? clis?.roles : models?.roles;
  const limits = clis?.limits;
  const errors = [state.clis.error, state.agents.error, state.models.error].filter(Boolean);
  const loading = (!clis && state.clis.loading) || (!state.agents.data && state.agents.loading) || (!models && state.models.loading);
  return <main id="main-content" className="af-main" tabIndex={-1}><div className="af-stack agents-root">
    <div className="af-row"><div><div className="af-eyebrow">{t('agents.eyebrow')}</div><h1 className="af-title">{t('agents.title')}</h1></div><button type="button" className="af-btn af-btn-xs" data-focus-key="agents-refresh" disabled={state.models.refreshing || state.clis.loading || state.agents.loading} onClick={() => { void Promise.all([actions.refreshModelsCatalog(), actions.loadCLIs(), actions.loadAgents()]); }}>{t('agents.catalog')}</button></div>
    {errors.map((error, index) => <div className="af-card af-rail-crit agents-notice" role="alert" key={index}>{sanitizeSingleLine(error!)} <button type="button" className="af-btn af-btn-xs" onClick={() => { void Promise.all([actions.loadCLIs(), actions.loadAgents(), actions.loadModels()]); }}>{t('agents.retry')}</button></div>)}
    {clis?.warning && <div className="af-card af-rail-warn agents-notice" role="alert">{sanitizeSingleLine(clis.warning)}</div>}
    {models?.warning && <div className="af-card af-rail-warn agents-notice" role="alert">{sanitizeSingleLine(models.warning)}</div>}
    {models?.catalog?.providers?.filter(provider => !provider.ok && provider.error).map(provider => <div className="af-card af-rail-warn agents-notice" role="status" key={provider.provider}>{t('agents.catalogWarning', { message: `${sanitizeSingleLine(provider.label)} · ${sanitizeSingleLine(provider.error!)}` })}</div>)}
    {loading ? <p role="status">{t('agents.loading')}</p> : <>
      {runtime && <CliGrid clis={clis?.clis}/>}
      <section className="agents-teams" aria-labelledby="agents-fallback-heading"><h2 id="agents-fallback-heading" className="agents-label af-mono">{t('agents.fallback')}</h2>
        {!allRoles?.length && !activity.length ? <p className="af-card agents-empty af-mono">{t('agents.noAgents')}</p> : <>
          <TeamCard roleId="engineer" runtimeRole={clis?.roles?.find(role => role.role === 'engineer')} modelRole={models?.roles?.find(role => role.role === 'engineer')} activity={activity.filter(agent => agent.role === 'engineer')} runtime={runtime}/>
          <div className="agents-team-pair">{roles.slice(1, 3).map(role => <TeamCard key={role} roleId={role} runtimeRole={clis?.roles?.find(item => item.role === role)} modelRole={models?.roles?.find(item => item.role === role)} activity={activity.filter(agent => agent.role === role)} runtime={runtime}/>)}</div>
          <div className="agents-housekeeper"><TeamCard roleId="housekeeper" runtimeRole={clis?.roles?.find(role => role.role === 'housekeeper')} modelRole={models?.roles?.find(role => role.role === 'housekeeper')} activity={activity.filter(agent => agent.role === 'housekeeper')} runtime={runtime}/></div>
        </>}
      </section>
      {runtime && <div className="agents-limits af-mono">{t('agents.limits', { changes: limits?.agent_changes == null ? NO_DATA : formatInt(limits.agent_changes), tokens: limits?.task_tokens == null ? NO_DATA : formatInt(limits.task_tokens) })}</div>}
    </>}
  </div></main>;
}
