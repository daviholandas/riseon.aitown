import { useState } from 'react';
import { actions, sanitizeSingleLine, type Project } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Dialog } from '../ui/Dialog';

export function PauseDialog({ project, onClose }: { project: Project; onClose: () => void }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const runs = project.active_runs;
  const hasRuns = runs == null || runs > 0;
  const pause = async (choice: 'finish' | 'stop') => {
    setBusy(true);
    setError(null);
    try { await actions.pauseProject(project.repo, choice); onClose(); }
    catch (err) { setError(err instanceof Error ? sanitizeSingleLine(err.message) : t('projects.error')); }
    finally { setBusy(false); }
  };
  return <Dialog title={t('projects.pauseTitle', { repo: sanitizeSingleLine(project.repo) })} onClose={onClose} busy={busy} error={error}
    footer={<><button type="button" className="af-btn" onClick={onClose} disabled={busy}>{t('projects.cancel')}</button>
      {hasRuns && <button type="button" className="af-btn af-btn-crit" disabled={busy} onClick={() => void pause('stop')}>{t('projects.stopRuns')}</button>}
      <button type="button" className="af-btn af-btn-forge" data-focus-key="project-pause-confirm" disabled={busy} onClick={() => void pause('finish')}>{t(hasRuns ? 'projects.finishRuns' : 'projects.pause')}</button></>}>
    <p>{hasRuns ? t('projects.pauseRuns', { count: runs == null ? t('projects.noData') : String(runs) }) : t('projects.pauseBody')}</p>
  </Dialog>;
}
