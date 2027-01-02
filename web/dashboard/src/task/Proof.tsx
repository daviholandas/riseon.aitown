import {
  CHECK_LABELS,
  REVIEW_LABELS,
  agentText,
  hasClaimConflict,
  isRunActive,
  roleLabel,
  runCurrentActivity,
  safeHttpsUrl,
  sanitizeSingleLine,
  shortenRunSummary,
  state,
  traceKey,
  type TaskDetail,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { Chip } from '../ui/parts';

function latestRunOf(task: TaskDetail) {
  if (task.run) return task.run;
  if (Array.isArray(task.runs) && task.runs.length > 0) return task.runs[task.runs.length - 1];
  return null;
}

export function Proof({ task }: { task: TaskDetail }) {
  const latestRun = latestRunOf(task);
  const trace = latestRun?.id ? state.runTraces[traceKey(task.repo, task.number, latestRun.id)]?.data : null;
  const pr = task.pr || null;
  const conflict = hasClaimConflict(task);

  const railClass = conflict
    ? 'af-rail-crit'
    : !pr
      ? ''
      : pr.checks === 'passing'
        ? 'af-rail-acid'
        : pr.checks === 'failing'
          ? 'af-rail-crit'
          : 'af-rail-warn';

  const failing = pr?.checks === 'failing';
  const chipTone = conflict || failing ? 'crit' : pr ? 'plasma' : undefined;
  const chipLabel = conflict
    ? t('task.proof.conflict')
    : failing
      ? t('task.proof.failing')
      : pr
      ? t('task.proof.synced')
      : t('task.proof.none');

  const summary = latestRun?.summary ? shortenRunSummary(latestRun.summary) : null;
  const active = latestRun ? isRunActive(latestRun, trace) : false;
  const claimMain = summary?.text
    ? summary.text
    : active && latestRun
      ? runCurrentActivity(latestRun, trace)
      : '—';
  const claimMeta = latestRun
    ? `${roleLabel(latestRun.role)} · ${sanitizeSingleLine(agentText(latestRun))}`
    : t('task.proof.noRun');

  const prStateClass = !pr
    ? ''
    : conflict || pr.checks === 'failing'
      ? ' crit'
      : pr.checks === 'passing'
        ? ' ok'
        : '';
  const prUrl = pr ? safeHttpsUrl(pr.url) : null;
  const prHeading = pr
    ? t('task.proof.githubLabel', { number: String(pr.number) })
    : t('task.proof.githubLabelNone');
  const prMain = pr ? CHECK_LABELS[pr.checks || ''] || '—' : t('task.proof.noPr');
  const prSub = pr
    ? t('task.proof.review', { label: REVIEW_LABELS[pr.review || ''] || '—' })
    : t('task.proof.noCheckYet');

  const prContent = (
    <>
      <div className="af-mono cvp-label cvp-label-proof">{prHeading}</div>
      <div className="cvp-main">{prMain}</div>
      <div className="af-mono cvp-sub">{prSub}</div>
    </>
  );

  return (
    <section className={railClass ? `af-card ${railClass}` : 'af-card'} aria-labelledby="vs-heading">
      <div className="af-row task-proof-head">
        <span id="vs-heading" className="af-mono task-proof-title">
          <Icon name="shield" className="icon icon-xs" />
          <span>{t('task.proof.title')}</span>
        </span>
        <Chip tone={chipTone}>{chipLabel}</Chip>
      </div>

      <div className="cvp-grid">
        <div className="cvp-box cvp-box-claim">
          <div className="af-mono cvp-label">{t('task.proof.agentLabel')}</div>
          <div className="cvp-main">{claimMain}</div>
          <div className="af-mono cvp-sub">{claimMeta}</div>
        </div>

        {pr && prUrl ? (
          <a
            className={`cvp-box cvp-box-link${prStateClass}`}
            href={prUrl}
            target="_blank"
            rel="noopener noreferrer"
            aria-label={t('task.proof.openPrAria', { number: String(pr.number) })}
          >
            {prContent}
          </a>
        ) : (
          <div className={`cvp-box${prStateClass}`}>{prContent}</div>
        )}
      </div>
    </section>
  );
}
