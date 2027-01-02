import {
  STAGES,
  actions,
  closureOutcomeLabel,
  formatDateTime,
  formatDurationBetween,
  isClosed,
  isRemoved,
  itemKey,
  safeHttpsUrl,
  sanitizeSingleLine,
  stageLabel,
  state,
  workStatusMeta,
  type TaskDetail,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { StageBar } from '../ui/parts';

function latestRunOf(task: TaskDetail) {
  if (task.run) return task.run;
  if (Array.isArray(task.runs) && task.runs.length > 0) return task.runs[task.runs.length - 1];
  return null;
}

export function TaskHeader({ task }: { task: TaskDetail }) {
  const key = itemKey(task.repo, task.number);
  const pending = state.pendingItems[key];
  const removed = isRemoved(task);
  const closed = isClosed(task);
  const latestRun = latestRunOf(task);
  const canStop =
    !removed && !closed && Boolean(latestRun && (latestRun.state === 'running' || latestRun.state === 'queued'));
  const allowedMoves = Array.isArray(task.allowed_moves) ? task.allowed_moves : [];
  const allowedReturns = Array.isArray(task.allowed_returns) ? task.allowed_returns : [];
  const canMove = !removed && !closed && (allowedMoves.length > 0 || allowedReturns.length > 0);

  const stageIdx = STAGES.findIndex((s) => s.id === task.stage);
  const currentStage = stageIdx >= 0 ? stageIdx + 1 : 0;
  const stageText = stageLabel(task.stage);
  const issueUrl = removed ? null : safeHttpsUrl(task.url);
  const ws = workStatusMeta(task, state.projects.data?.projects);
  const refText = sanitizeSingleLine(`${task.repo} #${task.number}`);

  const stageLineTone =
    task.stage === 'done'
      ? 'task-stage-acid'
      : task.blocked
        ? 'task-stage-crit'
        : 'task-stage-plasma';
  const statusTone = ws.isRunning
    ? 'task-status-plasma'
    : ws.state === 'blocked'
      ? 'task-status-crit'
      : ws.state === 'waiting' && ws.waitKind === 'owner'
        ? 'task-status-warn'
        : 'task-status-muted';

  const statusTime = ws.since
    ? ws.state === 'closed'
      ? formatDateTime(task.closed?.at || ws.since)
      : formatDurationBetween(ws.since, null)
    : '';

  const flags: { text: string; tone?: string; role?: 'status' | 'alert' }[] = [];
  if (task.sensitive) flags.push({ text: t('task.header.sensitive'), tone: 'task-flag-sec' });
  if (typeof task.round === 'number' && task.round > 1) {
    flags.push({ text: t('task.header.round', { round: String(task.round) }) });
  }
  if (closed) {
    const outcome = closureOutcomeLabel(task);
    const at = task.closed?.at ? ` · ${formatDateTime(task.closed.at)}` : '';
    if (outcome) flags.push({ text: `${outcome}${at}`, tone: task.closed?.outcome === 'cancelled' ? 'task-flag-warn' : 'task-flag-acid' });
  }
  if (removed) flags.push({ text: t('task.header.removed'), tone: 'task-flag-crit' });
  if (pending?.label) flags.push({ text: pending.label, tone: 'task-flag-plasma', role: 'status' });
  if (task.closing?.error) {
    flags.push({ text: sanitizeSingleLine(task.closing.error), tone: 'task-flag-crit', role: 'alert' });
  }
  if (task.returning) {
    const retText = task.returning.error
      ? sanitizeSingleLine(task.returning.error)
      : t('task.header.returning', { stage: stageLabel(task.returning.to) });
    flags.push({ text: retText, tone: task.returning.error ? 'task-flag-crit' : 'task-flag-warn' });
  }

  return (
    <header className="task-header" aria-labelledby="detail-title">
      <div className="af-row task-header-top">
        {issueUrl ? (
          <a
            className="af-chip af-chip-plasma task-issue-chip"
            href={issueUrl}
            target="_blank"
            rel="noopener noreferrer"
          >
            {refText}
          </a>
        ) : (
          <span className="af-chip af-chip-plasma task-issue-chip">{refText}</span>
        )}
        {(canStop || canMove) && (
          <div className="task-header-actions">
            {canStop && (
              <button
                type="button"
                className="af-btn af-btn-crit af-btn-xs"
                data-focus-key="task-stop"
                aria-label={t('task.header.stopAria')}
                disabled={Boolean(pending)}
                onClick={() => void actions.stopItem(task)}
              >
                {t('task.header.stop')}
              </button>
            )}
            {canMove && (
              <button
                type="button"
                className="af-btn af-btn-xs"
                data-focus-key="task-move"
                aria-label={t('task.header.moveAria')}
                disabled={Boolean(pending)}
                onClick={() => actions.openDialog('move')}
              >
                {t('task.header.move')}
              </button>
            )}
          </div>
        )}
      </div>

      <h1 id="detail-title" className="af-display task-header-title">
        {sanitizeSingleLine(task.title)}
      </h1>

      <div className="af-row af-mono task-header-stage-line">
        <span className={stageLineTone}>
          {t('task.header.stage', {
            current: String(currentStage),
            total: String(STAGES.length),
            label: stageText.toUpperCase(),
          })}
        </span>
        <span className={`task-header-status ${statusTone}`}>
          {sanitizeSingleLine(ws.label)}
          {statusTime && (
            <>
              {' · '}
              {ws.isRunning && ws.since ? (
                <span data-live-elapsed={latestRun?.id || 'task'} data-started-at={ws.since}>
                  {statusTime}
                </span>
              ) : (
                <span>{statusTime}</span>
              )}
            </>
          )}
        </span>
      </div>

      <StageBar stage={task.stage} running={ws.isRunning} label={t('task.header.stageBarLabel', { stage: stageText })} />

      {flags.length > 0 && (
        <div className="af-mono task-header-flags">
          {flags.map((flag, i) => (
            <span
              key={`${flag.text}-${i}`}
              className={flag.tone ? `task-flag ${flag.tone}` : 'task-flag'}
              role={flag.role}
              aria-live={flag.role === 'status' ? 'polite' : undefined}
            >
              {flag.text}
            </span>
          ))}
        </div>
      )}
    </header>
  );
}
