import { useEffect, useRef, useState } from 'react';
import { actions, ApiError, sanitizeSingleLine, sanitizeText, state, type ProjectOptions, type ReadinessReport } from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';
import { Chip } from '../ui/parts';
import { Dialog } from '../ui/Dialog';

const drafts: Record<string, { deployRepo: string; deployActor: string; productionUrl: string; checkApp: string; checks: string }> = {};

export function Readiness({ repo, onConnected }: { repo: string; onConnected: () => void }) {
  const [report, setReport] = useState<ReadinessReport | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [confirm, setConfirm] = useState(false);
  const [, redraw] = useState(0);
  const sequence = useRef(0);
  const draft = drafts[repo] ??= { deployRepo: '', deployActor: '', productionUrl: '', checkApp: '', checks: '' };
  const check = async () => {
    const seq = ++sequence.current;
    setBusy(true); setError(null); setReport(null);
    try { const result = await actions.checkProject(repo); if (seq === sequence.current) setReport(result); }
    catch (err) { if (seq === sequence.current) setError(err instanceof Error ? sanitizeSingleLine(err.message) : t('projects.error')); }
    finally { if (seq === sequence.current) setBusy(false); }
  };
  useEffect(() => { void check(); return () => { sequence.current++; }; }, [repo]);
  const missing = report?.checks?.find((c) => c.id === 'labels' && c.status === 'missing')?.items ?? [];
  const ready = Boolean(report?.ready && report.checks?.length && report.checks.every((c) => c.status !== 'unverified' && (!c.blocking || c.status === 'ok')));
  const connected = state.projects.data?.projects?.some((p) => p.repo === repo);
  const create = async () => {
    setBusy(true); setError(null);
    try { const result = await actions.createProjectLabels(repo, missing); setConfirm(false); if (result.readiness) setReport(result.readiness); else await check();
      if (result.failed?.length) setError(result.failed.map(sanitizeSingleLine).join(', ')); }
    catch (err) { setError(err instanceof Error ? sanitizeSingleLine(err.message) : t('projects.error')); }
    finally { setBusy(false); }
  };
  const connect = async () => {
    const payload: ProjectOptions = { repo };
    if (draft.deployRepo.trim()) payload.deploy_repo = draft.deployRepo.trim();
    if (draft.deployActor.trim()) payload.deploy_actor = draft.deployActor.trim();
    if (draft.productionUrl.trim()) payload.production_url = draft.productionUrl.trim();
    if (draft.checkApp.trim()) payload.check_app = draft.checkApp.trim();
    if (draft.checks.trim()) payload.checks = draft.checks.split(',').map((v) => v.trim()).filter(Boolean);
    setBusy(true); setError(null);
    try { await actions.connectProject(payload); delete drafts[repo]; onConnected(); }
    catch (err) { if (err instanceof ApiError && err.data?.readiness) setReport(err.data.readiness); setError(err instanceof Error ? sanitizeSingleLine(err.message) : t('projects.error')); }
    finally { setBusy(false); }
  };
  const fields: [keyof typeof draft, MessageKey][] = [['deployRepo', 'projects.deployRepo'], ['deployActor', 'projects.deployActor'], ['productionUrl', 'projects.productionUrl'], ['checkApp', 'projects.checkApp'], ['checks', 'projects.checks']];
  return <section id="project-readiness-panel" className="projects-readiness" aria-labelledby="readiness-heading">
    <div className="af-row"><h3 id="readiness-heading">{t('projects.readiness', { repo: sanitizeSingleLine(repo) })}</h3>
      <button type="button" className="af-btn" data-focus-key="project-recheck" disabled={busy} onClick={() => void check()}>{t('projects.recheck')}</button></div>
    {busy && !report && <p role="status">{t('projects.checking')}</p>}
    {error && <p role="alert" className="projects-error">{error}</p>}
    {report && <><p role="status">{t(ready ? 'projects.ready' : 'projects.notReady')}</p>
      <ul className="readiness-list projects-list">{report.checks?.map((c, i) => {
        const status = c.status === 'ok' ? 'ok' : c.status === 'unverified' ? 'unverified' : c.blocking ? 'missing' : 'recommended';
        const label = status === 'ok' ? 'projects.ok' : status === 'unverified' ? 'projects.unverified' : status === 'missing' ? 'projects.missing' : 'projects.recommended';
        return <li key={`${c.id}-${i}`} className={status === 'unverified' ? 'readiness-unverified chain-slot' : 'chain-slot'}><div className="af-row readiness-row-head"><div><strong>{sanitizeSingleLine(c.label)}</strong> <Chip>{t(c.blocking ? 'projects.required' : 'projects.recommended')}</Chip></div><Chip tone={status === 'ok' ? 'acid' : status === 'missing' ? 'crit' : 'warn'}>{t(label)}</Chip></div>
          {c.detail && <p>{sanitizeText(c.detail)}</p>}{c.action && <p>{sanitizeText(c.action)}</p>}{c.items?.length ? <ul>{c.items.map((item, n) => <li key={n}>{sanitizeSingleLine(item)}</li>)}</ul> : null}</li>;
      })}</ul>
      {missing.length > 0 && <button type="button" className="af-btn" data-focus-key="project-create-labels" disabled={busy} onClick={() => setConfirm(true)}>{t('projects.createLabels', { count: String(missing.length) })}</button>}
      {!connected && <><details className="af-details projects-options"><summary>{t('projects.options')}</summary><div className="projects-fields">{fields.map(([key, label]) => <label key={key}>{t(label)}<input className="af-input" value={draft[key]} onChange={(e) => { draft[key] = e.target.value; redraw((v) => v + 1); }} /></label>)}</div></details>
        <button type="button" className="af-btn af-btn-forge" data-focus-key="project-connect-confirm" disabled={!ready || busy} onClick={() => void connect()}>{t('projects.connect')}</button></>}
    </>}
    {confirm && <Dialog title={t('projects.createTitle')} onClose={() => setConfirm(false)} busy={busy} error={error} footer={<><button type="button" className="af-btn" disabled={busy} onClick={() => setConfirm(false)}>{t('projects.cancel')}</button><button type="button" className="af-btn af-btn-forge" data-focus-key="project-create-confirm" disabled={busy} onClick={() => void create()}>{t('projects.create')}</button></>}><p>{t('projects.createBody', { repo: sanitizeSingleLine(repo) })}</p><ul className="project-labels-preview">{missing.map((label, i) => <li key={i}>{sanitizeSingleLine(label)}</li>)}</ul></Dialog>}
  </section>;
}
