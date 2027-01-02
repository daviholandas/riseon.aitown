import { useState } from 'react';
import { actions, formatDateTime, NO_DATA, safeHttpsUrl, sanitizeSingleLine, state, type Project } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Chip } from '../ui/parts';
import { Dialog } from '../ui/Dialog';
import { PauseDialog } from './PauseDialog';
import { RepositoryPicker } from './RepositoryPicker';

export function Projects() {
  const [expanded, setExpanded] = useState<string | null>(null);
  const [picker, setPicker] = useState<string | null>(null);
  const [pausing, setPausing] = useState<Project | null>(null);
  const [disconnecting, setDisconnecting] = useState<Project | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const run = async (action: () => Promise<unknown>, done?: () => void) => {
    setBusy(true); setError(null);
    try { await action(); done?.(); }
    catch (err) { setError(err instanceof Error ? sanitizeSingleLine(err.message) : t('projects.error')); }
    finally { setBusy(false); }
  };
  const projects = state.projects.data?.projects ?? [];
  return <main id="main-content" className="af-main" tabIndex={-1}><div className="af-stack">
    <div className="af-row projects-head"><h1 id="connected-projects-heading" className="af-title">{t('projects.title')}</h1><button type="button" className="af-btn af-btn-forge af-btn-xs" data-focus-key="projects-prepare" onClick={() => setPicker('')}>{t('projects.prepare')}</button></div>
    {error && !disconnecting && <p role="alert" className="projects-error">{error}</p>}
    {state.projects.loading && !state.projects.data ? <p>{t('projects.loading')}</p> : state.projects.error && !state.projects.data ? <div className="af-card af-rail-crit"><p role="alert">{sanitizeSingleLine(state.projects.error)}</p><button type="button" className="af-btn" onClick={() => void actions.loadProjects(false)}>{t('projects.retry')}</button></div> : projects.length === 0 ? <div className="af-card">{t('projects.empty')}</div> :
      <div className="af-grid-2 projects-grid">{projects.map((p) => {
        const url = safeHttpsUrl(`https://github.com/${p.repo}`);
        const github = url && new URL(url).hostname === 'github.com' ? url : null;
        const metadata = p.deploy_configured == null ? NO_DATA : t(p.deploy_configured ? 'projects.deployReady' : 'projects.deployMissing');
        const details = [typeof p.open === 'number' ? t('projects.openCount', { count: String(p.open) }) : NO_DATA, typeof p.in_progress === 'number' ? t('projects.progressCount', { count: String(p.in_progress) }) : NO_DATA, typeof p.active_runs === 'number' ? t('projects.runCount', { count: String(p.active_runs) }) : NO_DATA, p.default_branch && t('projects.branch', { branch: sanitizeSingleLine(p.default_branch) }), p.source === 'yaml' ? t('projects.sourceYaml') : p.source === 'dashboard' ? t('projects.sourceDashboard') : null, p.paused_at && formatDateTime(p.paused_at)].filter(Boolean).join(' · ');
        return <article key={p.repo} className={p.paused == null ? 'af-card project-card' : p.paused ? 'af-card af-rail-warn project-card' : 'af-card af-rail-acid project-card'}><div className="af-row"><strong className="af-mono projects-name">{sanitizeSingleLine(p.repo)}</strong><Chip tone={p.paused == null ? undefined : p.paused ? 'warn' : 'acid'}>{p.paused == null ? NO_DATA : t(p.paused ? 'projects.paused' : 'projects.active')}</Chip></div>
          <p className="af-mono projects-meta">{metadata}</p><div className="projects-card-actions"><button type="button" className="af-btn af-btn-xs projects-primary" data-focus-key={`project-${p.paused ? 'resume' : 'pause'}-${p.repo}`} disabled={busy || p.paused == null} onClick={() => p.paused ? void run(() => actions.resumeProject(p.repo)) : setPausing(p)}>{p.paused ? '▶ ' : '⏸ '}{t(p.paused ? 'projects.resume' : 'projects.pause')}</button>
          <div className="projects-more"><button type="button" className="af-btn af-btn-xs" aria-expanded={expanded === p.repo} data-focus-key={`project-more-${p.repo}`} aria-label={`${t('projects.more')}: ${sanitizeSingleLine(p.repo)}`} onClick={() => setExpanded(expanded === p.repo ? null : p.repo)}>⋯</button>{expanded === p.repo && <div className="projects-more-actions"><p className="af-mono projects-meta">{details}</p>{github && <a className="af-btn" href={github} target="_blank" rel="noopener noreferrer">{t('projects.github')}</a>}<button type="button" className="af-btn" data-focus-key={`project-check-${p.repo}`} onClick={() => setPicker(p.repo)}>{t('projects.check')}</button><button type="button" className="af-btn af-btn-crit" title={p.active_runs && p.active_runs > 0 ? t('projects.disconnectBusy') : undefined} data-focus-key={`project-disconnect-${p.repo}`} disabled={busy || p.active_runs == null || p.active_runs > 0} onClick={() => { setError(null); setDisconnecting(p); }}>{t('projects.disconnect')}</button></div>}</div></div>
        </article>;
      })}</div>}
    {picker !== null && <RepositoryPicker initialRepo={picker} onClose={() => setPicker(null)} />}
    {pausing && <PauseDialog project={pausing} onClose={() => setPausing(null)} />}
    {disconnecting && <Dialog title={t('projects.disconnectTitle', { repo: sanitizeSingleLine(disconnecting.repo) })} onClose={() => setDisconnecting(null)} busy={busy} error={error} footer={<><button type="button" className="af-btn" disabled={busy} onClick={() => setDisconnecting(null)}>{t('projects.cancel')}</button><button type="button" className="af-btn af-btn-crit" data-focus-key="project-disconnect-confirm" disabled={busy} onClick={() => void run(() => actions.disconnectProject(disconnecting.repo), () => setDisconnecting(null))}>{t('projects.disconnect')}</button></>}><p>{t('projects.disconnectBody')}</p></Dialog>}
  </div></main>;
}
