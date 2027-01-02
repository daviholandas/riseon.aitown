import { useEffect } from 'react';
import {
  NO_DATA,
  REVIEW_DECISION_LABELS,
  RUN_STATE_LABELS,
  STEP_KIND_LABELS,
  STEP_STATUS_LABELS,
  actions,
  agentText,
  explainFailure,
  formatDateTime,
  formatDurationBetween,
  formatDurationMs,
  formatInputTokensLine,
  formatInt,
  formatNullable,
  formatReviewFindings,
  formatTimeSec,
  isProblemStep,
  isRunActive,
  roleLabel,
  runAgentNotes,
  runCurrentActivity,
  sanitizeSingleLine,
  sanitizeText,
  shortenRunSummary,
  state,
  summarizeTrace,
  traceKey,
  type Run,
  type TaskDetail,
  type Trace,
  type TraceStep,
  type TraceSummary,
} from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Icon } from '../../ui/Icon';
import { Chip, type Tone } from '../../ui/parts';

interface CollectedRun {
  run: Run;
  partTitle: string | null;
  order: number;
}

const RUN_STATE_TONES: Record<string, Tone | undefined> = {
  succeeded: 'acid',
  failed: 'crit',
  running: 'plasma',
  queued: 'warn',
  stopped: 'warn',
};

const STEP_STATUS_TONES: Record<string, Tone | undefined> = {
  ok: 'acid',
  failed: 'crit',
  running: 'plasma',
};

const STEP_KIND_CLASSES: Record<string, string> = {
  phase: 'step-kind-phase',
  model: 'step-kind-model',
  tool: 'step-kind-tool',
  provider_switch: 'step-kind-switch',
  sandbox: 'step-kind-sandbox',
  message: 'step-kind-message',
  error: 'step-kind-error',
};

function safeDomId(raw: string): string {
  return raw.replace(/[^a-zA-Z0-9_-]/g, '_');
}

function stepIconName(step: TraceStep): string {
  if (step.kind === 'provider_switch') return 'swap';
  if (step.kind === 'error') return 'alert';
  if (step.kind === 'tool') return 'terminal';
  if (step.kind === 'message') return 'message';
  if (step.kind === 'model') return 'cpu';
  if (step.status === 'failed') return 'no';
  if (step.status === 'ok') return 'ok';
  if (step.status === 'running') return 'clock';
  return 'info';
}

function collectRuns(task: TaskDetail): CollectedRun[] {
  const byId = new Map<string, CollectedRun>();
  const anonymous: CollectedRun[] = [];
  let order = 0;

  const push = (run: Run | null | undefined, partTitle: string | null) => {
    if (!run || typeof run !== 'object') return;
    if (run.id) {
      const existing = byId.get(run.id);
      if (existing) {
        if (!existing.partTitle && partTitle) existing.partTitle = partTitle;
        return;
      }
      byId.set(run.id, { run, partTitle, order: order++ });
    } else {
      anonymous.push({ run, partTitle, order: order++ });
    }
  };

  for (const r of Array.isArray(task.runs) ? task.runs : []) push(r, null);
  const parts = Array.isArray(task.plan?.parts) ? task.plan.parts : [];
  for (const part of parts) {
    if (!part || !Array.isArray(part.runs)) continue;
    const title = sanitizeSingleLine(part.title || part.id || NO_DATA);
    for (const r of part.runs) push(r, title);
  }
  if (task.run) push(task.run, null);

  const list = [...byId.values(), ...anonymous];
  const traceFor = (run: Run): Trace | null => {
    if (!run.id) return null;
    return state.runTraces[traceKey(task.repo, task.number, run.id)]?.data ?? null;
  };

  return list.sort((a, b) => {
    const aLive = isRunActive(a.run, traceFor(a.run)) ? 1 : 0;
    const bLive = isRunActive(b.run, traceFor(b.run)) ? 1 : 0;
    if (aLive !== bLive) return bLive - aLive;
    const ta = Date.parse(a.run.started_at || '') || 0;
    const tb = Date.parse(b.run.started_at || '') || 0;
    if (ta !== tb) return tb - ta;
    const aa = a.run.attempt ?? 0;
    const ab = b.run.attempt ?? 0;
    if (aa !== ab) return ab - aa;
    return b.order - a.order;
  });
}

function LiveBar({ run, summary }: { run: Run; summary: TraceSummary }) {
  const modelText = agentText(run, summary.activeProvider || run.provider, summary.activeModel || run.model);
  const currentTitle = summary.currentStep
    ? sanitizeSingleLine(summary.currentStep.title || STEP_KIND_LABELS[summary.currentStep.kind] || NO_DATA)
    : t('runs.liveStepWaiting');
  const elapsed = formatDurationBetween(run.started_at || '', null);
  const tokensText = summary.totalTokens !== null ? formatInt(summary.totalTokens) : NO_DATA;

  return (
    <div className="live-run-bar" role="status" aria-live="off">
      <div className="live-run-pill af-mono">
        <span className="status-dot status-dot-live live-pulse" aria-hidden="true" />
        <strong>{t('runs.liveBadge')}</strong>
      </div>
      <div className="live-run-stats af-mono">
        <span className="live-stat">
          <span className="run-muted">{t('runs.liveTime')}</span>
          <strong data-live-elapsed-value={run.id} data-started-at={run.started_at || ''}>
            {elapsed}
          </strong>
        </span>
        <span className="live-stat">
          <span className="run-muted">{t('runs.liveStep')}</span>
          <strong>{currentTitle}</strong>
        </span>
        <span className="live-stat">
          <span className="run-muted">{t('runs.liveModel')}</span>
          <strong>{sanitizeSingleLine(modelText)}</strong>
        </span>
        <span className="live-stat">
          <span className="run-muted">{t('runs.liveTokens')}</span>
          <strong>{tokensText}</strong>
        </span>
      </div>
    </div>
  );
}

function StepItem({ step, runId }: { step: TraceStep; runId: string }) {
  const stepKey = `${runId}:${step.seq}`;
  const isSwitch = step.kind === 'provider_switch';
  const isError = step.kind === 'error' || step.status === 'failed';
  const isTool = step.kind === 'tool';
  const isMessage = step.kind === 'message';
  const hasOutput = typeof step.output === 'string' && step.output.length > 0;
  const hasCommand = typeof step.command === 'string' && step.command.length > 0;
  const hasExitCode = typeof step.exit_code === 'number';
  const isCollapsible = isTool && (hasCommand || hasOutput || hasExitCode);
  const expanded = state.detailUi.expandedSteps.has(stepKey);
  const panelId = `step-panel-${safeDomId(runId)}-${step.seq}`;

  const rowClass = isSwitch
    ? 'step-row step-row-switch'
    : isError
      ? 'step-row step-row-error'
      : step.status === 'running'
        ? 'step-row step-row-running'
        : 'step-row';

  const metaParts: string[] = [];
  if (step.provider || step.model) {
    metaParts.push(`${formatNullable(step.provider)} / ${formatNullable(step.model)}`);
  }
  if (typeof step.duration_ms === 'number') {
    metaParts.push(formatDurationMs(step.duration_ms));
  }
  if (typeof step.input_tokens === 'number' || typeof step.output_tokens === 'number') {
    const inp = typeof step.input_tokens === 'number' ? formatInt(step.input_tokens) : NO_DATA;
    const out = typeof step.output_tokens === 'number' ? formatInt(step.output_tokens) : NO_DATA;
    metaParts.push(t('runs.stepTokens', { input: inp, output: out }));
  }

  const kindClass = STEP_KIND_CLASSES[step.kind] ?? '';
  const statusLabel = (step.status && STEP_STATUS_LABELS[step.status]) || NO_DATA;
  const statusTone = step.status ? STEP_STATUS_TONES[step.status] : undefined;
  const cmdPreview = hasCommand
    ? sanitizeSingleLine(step.command || '', 140)
    : step.tool
      ? sanitizeSingleLine(step.tool)
      : t('runs.viewDetails');

  return (
    <li className={rowClass} data-step-key={stepKey} data-step-kind={step.kind} data-step-status={step.status || ''}>
      <div className="step-time-col af-mono">
        <time className="step-time" dateTime={step.at || ''}>
          {formatTimeSec(step.at)}
        </time>
        <span className="step-seq">{`#${step.seq}`}</span>
      </div>

      <div className="step-body-col">
        <div className="step-head-top">
          <div className="step-title-wrap">
            <span className={kindClass ? `af-chip ${kindClass}` : 'af-chip'}>
              <Icon name={stepIconName(step)} className="icon icon-xs" />
              <span>{STEP_KIND_LABELS[step.kind] || sanitizeSingleLine(step.kind)}</span>
            </span>
            <strong className="step-title">
              {sanitizeSingleLine(step.title || STEP_KIND_LABELS[step.kind] || NO_DATA)}
            </strong>
          </div>
          <div className="step-badges">
            {step.truncated && <Chip tone="warn">{t('runs.cut')}</Chip>}
            {hasExitCode && (
              <Chip tone={step.exit_code === 0 ? 'acid' : 'crit'}>
                {t('runs.exit', { code: String(step.exit_code) })}
              </Chip>
            )}
            <Chip tone={statusTone}>{statusLabel}</Chip>
          </div>
        </div>

        {metaParts.length > 0 && <div className="step-meta af-mono">{sanitizeSingleLine(metaParts.join(' · '))}</div>}

        {isCollapsible ? (
          <>
            <button
              type="button"
              className="step-toggle-btn af-mono"
              data-focus-key={`step-toggle:${stepKey}`}
              aria-expanded={expanded}
              aria-controls={panelId}
              onClick={() => actions.toggleStep(runId, step.seq)}
            >
              <Icon name={expanded ? 'chevronDown' : 'chevronRight'} className="icon icon-xs" />
              <code className="step-cmd-preview">{cmdPreview}</code>
              <span className="step-toggle-label">{t(expanded ? 'runs.hideOutput' : 'runs.showOutput')}</span>
            </button>
            {expanded && (
              <div id={panelId} className="step-detail-panel">
                {hasCommand && (
                  <div className="step-detail-block">
                    <div className="step-detail-label af-mono">{t('runs.command')}</div>
                    <pre className="mini-log step-mono" tabIndex={0} data-scroll-key={`cmd:${stepKey}`}>
                      {sanitizeText(step.command || '')}
                    </pre>
                  </div>
                )}
                {hasExitCode && (
                  <div className="step-exit-line af-mono">
                    {t('runs.exitLine', { code: String(step.exit_code) })}
                  </div>
                )}
                {hasOutput ? (
                  <div className="step-detail-block">
                    <div className="step-detail-label af-mono">{t('runs.output')}</div>
                    <pre className="mini-log step-mono step-output" tabIndex={0} data-scroll-key={`out:${stepKey}`}>
                      {sanitizeText(step.output || '')}
                    </pre>
                  </div>
                ) : (
                  <p className="task-empty af-mono">{t('runs.noOutput')}</p>
                )}
              </div>
            )}
          </>
        ) : (
          <>
            {isSwitch && hasOutput && (
              <div className="step-switch-reason">
                <strong>{t('runs.switchReason')}</strong>
                <span>{sanitizeText(step.output || '')}</span>
              </div>
            )}
            {!isSwitch && isMessage && hasOutput && (
              <pre className="mini-log step-mono step-message" tabIndex={0} data-scroll-key={`msg:${stepKey}`}>
                {sanitizeText(step.output || '')}
              </pre>
            )}
            {!isSwitch && !isMessage && hasOutput && (
              <pre
                className={isError ? 'mini-log step-mono step-error-output' : 'mini-log step-mono step-output'}
                tabIndex={0}
                data-scroll-key={`out:${stepKey}`}
              >
                {sanitizeText(step.output || '')}
              </pre>
            )}
            {hasCommand && !isTool && (
              <pre className="mini-log step-mono" tabIndex={0} data-scroll-key={`cmd:${stepKey}`}>
                {sanitizeText(step.command || '')}
              </pre>
            )}
          </>
        )}
      </div>
    </li>
  );
}

function RunTraceBody({ task, run }: { task: TaskDetail; run: Run }) {
  const runId = run.id!;
  const traceEntry = state.runTraces[traceKey(task.repo, task.number, runId)];

  if (!traceEntry || (traceEntry.loading && !traceEntry.data)) {
    return (
      <div className="run-trace-body">
        <p className="task-empty af-mono" role="status">
          {t('runs.loadingTrace')}
        </p>
      </div>
    );
  }

  if (traceEntry.error && !traceEntry.data) {
    return (
      <div className="run-trace-body">
        <div className="run-inline-note run-note-crit state-error" role="alert">
          <span>{sanitizeText(traceEntry.error)}</span>
          <button
            type="button"
            className="af-btn af-btn-xs"
            onClick={() => void actions.loadRunTrace(task.repo, task.number, runId, false)}
          >
            {t('runs.retryTrace')}
          </button>
        </div>
      </div>
    );
  }

  const trace = traceEntry.data;
  if (!trace || trace.available === false) {
    return (
      <div className="run-trace-body">
        <div className="run-inline-note">
          <Icon name="info" className="icon icon-xs" />
          <span>{t('runs.oldRun')}</span>
        </div>
      </div>
    );
  }

  const summary = summarizeTrace(trace, run);
  const active = isRunActive(run, trace);
  const allSteps = Array.isArray(trace.steps) ? trace.steps : [];
  const filter = state.detailUi.runFilters[runId] || 'all';
  const problemSteps = allSteps.filter(isProblemStep);
  const visibleSteps = filter === 'problems' ? problemSteps : allSteps;
  const diagOpen = state.detailUi.diagnosticsOpen.has(runId);
  const diagId = `diag-${safeDomId(runId)}`;

  return (
    <div className="run-trace-body">
      {active && <LiveBar run={run} summary={summary} />}

      {traceEntry.error && (
        <div className="run-inline-note run-note-warn" role="alert">
          <Icon name="alert" className="icon icon-xs" />
          <span>{t('runs.refreshError', { error: sanitizeText(traceEntry.error) })}</span>
          <button
            type="button"
            className="af-btn af-btn-xs"
            onClick={() => void actions.loadRunTrace(task.repo, task.number, runId, false)}
          >
            {t('runs.retryTrace')}
          </button>
        </div>
      )}

      <div className="trace-toolbar">
        <div className="seg-group" role="group" aria-label={t('runs.filterGroup')}>
          <button
            type="button"
            className={filter === 'all' ? 'seg-opt seg-btn is-active' : 'seg-opt seg-btn'}
            data-focus-key={`filter-all:${runId}`}
            aria-pressed={filter === 'all'}
            onClick={() => actions.setRunFilter(runId, 'all')}
          >
            {t('runs.filterAll', { count: String(allSteps.length) })}
          </button>
          <button
            type="button"
            className={filter === 'problems' ? 'seg-opt seg-btn is-active' : 'seg-opt seg-btn'}
            data-focus-key={`filter-problems:${runId}`}
            aria-pressed={filter === 'problems'}
            onClick={() => actions.setRunFilter(runId, 'problems')}
          >
            {t('runs.filterProblems', { count: String(problemSteps.length) })}
          </button>
        </div>

        <button
          type="button"
          className="af-btn af-btn-xs"
          data-focus-key={`copy-report:${runId}`}
          onClick={() => void actions.copyRunReport(task, run)}
        >
          <Icon name="copy" className="icon icon-xs" />
          <span>{t('runs.copyReport')}</span>
        </button>
      </div>

      {trace.truncated && (
        <div className="run-inline-note run-note-warn" role="note">
          <Icon name="alert" className="icon icon-xs" />
          <span>{t('runs.truncated')}</span>
        </div>
      )}

      {visibleSteps.length === 0 ? (
        <p className="task-empty af-mono">
          {t(filter === 'problems' ? 'runs.emptyProblems' : 'runs.emptySteps')}
        </p>
      ) : (
        <ol
          className="step-timeline"
          data-timeline-run={runId}
          aria-label={t('runs.stepsAria', { id: runId })}
        >
          {visibleSteps.map((step) => (
            <StepItem key={`${runId}:${step.seq}`} step={step} runId={runId} />
          ))}
        </ol>
      )}

      {trace.diagnostics && trace.diagnostics.trim() && (
        <div className="diag-wrap">
          <button
            type="button"
            className="af-btn af-btn-xs"
            data-focus-key={`diag-toggle:${runId}`}
            aria-expanded={diagOpen}
            aria-controls={diagId}
            onClick={() => actions.toggleDiagnostics(runId)}
          >
            <Icon name={diagOpen ? 'chevronDown' : 'chevronRight'} className="icon icon-xs" />
            <span>{t(diagOpen ? 'runs.diagHide' : 'runs.diagShow')}</span>
          </button>
          {diagOpen && (
            <pre
              id={diagId}
              className="mini-log step-mono diag-pre"
              tabIndex={0}
              data-scroll-key={`diag:${runId}`}
            >
              {sanitizeText(trace.diagnostics)}
            </pre>
          )}
        </div>
      )}
    </div>
  );
}

function RunCard({ task, run, partTitle }: { task: TaskDetail; run: Run; partTitle: string | null }) {
  const traceEntry = run.id ? state.runTraces[traceKey(task.repo, task.number, run.id)] : undefined;
  const trace = traceEntry?.data ?? null;
  const summary = summarizeTrace(trace, run);
  const active = isRunActive(run, trace);
  const expanded = Boolean(run.id && state.detailUi.expandedRuns.has(run.id));
  const modelText = agentText(run, summary.activeProvider || run.provider, summary.activeModel || run.model);
  const durationText = formatDurationBetween(run.started_at || '', run.finished_at);
  const summaryInfo = run.summary ? shortenRunSummary(run.summary) : null;
  const notes = runAgentNotes(run);
  const reviewDecision = run.role === 'reviewer' && run.review ? REVIEW_DECISION_LABELS[run.review.decision] : undefined;
  const failure = run.state === 'failed' ? explainFailure({ run, trace }) : null;

  const rail =
    run.state === 'failed'
      ? 'af-rail-crit'
      : active
        ? 'af-rail-plasma'
        : run.state === 'succeeded'
          ? 'af-rail-acid'
          : 'af-rail-warn';

  const tokensText =
    summary.totalTokens !== null
      ? t('runs.tokens', { count: formatInt(summary.totalTokens) })
      : t('runs.tokensUnknown', { fallback: NO_DATA });

  return (
    <article className={`af-card run-card ${rail}`} data-run-id={run.id || ''}>
      <div className="af-row run-head">
        <div className="run-head-left">
          <strong className="run-role">{roleLabel(run.role)}</strong>
          {partTitle && <Chip>{partTitle}</Chip>}
          <Chip tone={run.state ? RUN_STATE_TONES[run.state] : undefined}>
            {(run.state && RUN_STATE_LABELS[run.state]) || NO_DATA}
          </Chip>
        </div>
        <span
          className="af-mono run-duration"
          data-live-elapsed={active && run.id ? run.id : undefined}
          data-started-at={active ? run.started_at || '' : undefined}
        >
          {durationText}
        </span>
      </div>

      <div className="run-model-line af-mono">{sanitizeSingleLine(modelText)}</div>

      {notes.map((note, idx) => (
        <p key={idx} className="run-agent-note">
          {note}
        </p>
      ))}

      {reviewDecision && run.review && (
        <div className="run-review-line">
          <Chip tone={run.review.decision === 'approved' ? 'acid' : 'warn'}>{reviewDecision}</Chip>
          <span className="run-findings-text af-mono">{formatReviewFindings(run.review)}</span>
        </div>
      )}

      {active && (
        <div className="run-activity-line af-mono" role="status" aria-live="off">
          <span className="status-dot status-dot-live live-pulse" aria-hidden="true" />
          <span>{runCurrentActivity(run, trace)}</span>
        </div>
      )}

      {summaryInfo && <p className="run-summary-text">{summaryInfo.text}</p>}

      {failure && (
        <div className="run-failure-box" role="alert">
          <div className="run-failure-head">
            <Icon name="alert" className="icon icon-xs" />
            <strong>{failure.what}</strong>
          </div>
          <p className="run-failure-why">{failure.why}</p>
          <p className="run-failure-next">{failure.next}</p>
        </div>
      )}

      {run.id && (
        <details
          className="af-details run-details"
          open={expanded}
          data-run-details={run.id}
          onToggle={(event) => {
            const nextOpen = Boolean(event.currentTarget.open);
            if (nextOpen !== state.detailUi.expandedRuns.has(run.id!)) {
              actions.toggleRun(task, run.id!, nextOpen);
            }
          }}
        >
          <summary className="run-details-summary" data-focus-key={`run-details-summary:${run.id}`}>
            <Icon name={expanded ? 'chevronDown' : 'chevronRight'} className="icon icon-xs" />
            <span>{t('runs.detailsSummary')}</span>
          </summary>

          {expanded && (
            <div className="run-details-inline">
              <div className="run-details-meta af-mono">
                <div className="run-summary-line">
                  <Chip>{t('runs.attempt', { attempt: formatNullable(run.attempt) })}</Chip>
                  <Chip>{tokensText}</Chip>
                  {summary.available && (
                    <Chip>
                      {t(summary.commands === 1 ? 'runs.commandOne' : 'runs.commandMany', {
                        count: String(summary.commands),
                      })}
                    </Chip>
                  )}
                  {summary.available && summary.failedCommands > 0 && (
                    <Chip tone="crit">
                      {t(summary.failedCommands === 1 ? 'runs.failOne' : 'runs.failMany', {
                        count: String(summary.failedCommands),
                      })}
                    </Chip>
                  )}
                  {summary.available && summary.switches > 0 && (
                    <Chip tone="warn">
                      {t(summary.switches === 1 ? 'runs.switchOne' : 'runs.switchMany', {
                        count: String(summary.switches),
                      })}
                    </Chip>
                  )}
                </div>

                <div className="run-kv-row">
                  <span>{t('runs.started', { value: formatDateTime(run.started_at) })}</span>
                  <span>{t('runs.finished', { value: formatDateTime(run.finished_at) })}</span>
                  <span>{formatInputTokensLine(run, summary.inputTokens)}</span>
                  <span>{t('runs.outputTokens', { count: formatInt(summary.outputTokens) })}</span>
                </div>

                {run.warning && (
                  <div className="run-inline-note run-warning-note" role="note">
                    <Icon name="info" className="icon icon-xs" />
                    <span>{sanitizeText(run.warning)}</span>
                  </div>
                )}
              </div>

              {summaryInfo?.truncated && (
                <div className="run-full-summary">
                  <div className="step-detail-label af-mono">{t('runs.fullSummary')}</div>
                  <p className="run-summary-text">{summaryInfo.full}</p>
                </div>
              )}

              <RunTraceBody task={task} run={run} />
            </div>
          )}
        </details>
      )}
    </article>
  );
}

export function Runs({ task }: { task: TaskDetail }) {
  const runs = collectRuns(task);
  const activeRunIds = runs
    .filter(({ run }) => {
      if (!run.id) return false;
      const trace = state.runTraces[traceKey(task.repo, task.number, run.id)]?.data ?? null;
      return isRunActive(run, trace);
    })
    .map(({ run }) => run.id!);
  const activeKey = activeRunIds.join(',');

  // Open active runs once on entry so live trace polling starts without fighting user toggles.
  useEffect(() => {
    if (!activeKey) return;
    if (!state.detailUi.autoOpenedRuns) state.detailUi.autoOpenedRuns = new Set();
    const seen = state.detailUi.autoOpenedRuns;
    for (const runId of activeKey.split(',')) {
      if (!runId || seen.has(runId)) continue;
      seen.add(runId);
      actions.toggleRun(task, runId, true);
    }
  }, [activeKey, task]);

  const countLabel = t(runs.length === 1 ? 'runs.countOne' : 'runs.countMany', {
    count: String(runs.length),
  });

  return (
    <section className="af-stack" aria-labelledby="runs-heading">
      <div className="af-card af-row task-section-bar">
        <h2 id="runs-heading" className="task-section-title af-display">
          {t('runs.title')}
        </h2>
        <span className="task-section-count af-mono">{countLabel}</span>
      </div>

      {runs.length === 0 ? (
        <div className="af-card">
          <p className="task-empty af-mono">{t('runs.empty')}</p>
        </div>
      ) : (
        <div className="af-stack run-list">
          {runs.map((entry, idx) => (
            <RunCard
              key={entry.run.id || `anon-${idx}`}
              task={task}
              run={entry.run}
              partTitle={entry.partTitle}
            />
          ))}
        </div>
      )}
    </section>
  );
}
