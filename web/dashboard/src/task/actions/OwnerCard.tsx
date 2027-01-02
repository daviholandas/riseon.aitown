import { useRef, useState, type ReactNode } from 'react';
import {
  AWAITING_OWNER_MERGE_CHIP,
  FAILURE_KIND_LABELS,
  PROJECT_PAUSED_MESSAGE,
  STAGING_UNCONFIGURED_MESSAGE,
  actions,
  awaitingOwnerMergeMessage,
  canFinishWithoutStaging,
  closureOutcomeLabel,
  explainFailure,
  findFailingPhaseLabel,
  findFailingStep,
  formatDateTime,
  historicalRunNotice,
  isAwaitingOwnerMerge,
  isClosed,
  isHistoricalFailedRun,
  isProjectPaused,
  isRemoved,
  isStagingUnconfigured,
  itemKey,
  problemMeta,
  roleLabel,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  stageLabel,
  state,
  traceKey,
  type Run,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t, type MessageKey } from '../../i18n';
import { Chip } from '../../ui/parts';

const TOPIC_KEYS: Record<string, MessageKey> = {
  goal: 'taskActions.topic.goal',
  criteria: 'taskActions.topic.criteria',
  verification: 'taskActions.topic.verification',
  access_and_data: 'taskActions.topic.access_and_data',
  dependencies: 'taskActions.topic.dependencies',
  risks: 'taskActions.topic.risks',
  size: 'taskActions.topic.size',
  other: 'taskActions.topic.other',
};

const ACTOR_KEYS: Record<string, MessageKey> = {
  owner: 'taskActions.actor.owner',
  factory: 'taskActions.actor.factory',
  lead: 'taskActions.actor.lead',
};

const NA_VALUE = 'Não se aplica';

function topicLabel(topic: string): string {
  const key = TOPIC_KEYS[topic];
  return key ? t(key) : sanitizeSingleLine(topic);
}

function actorLabel(actor: string): string {
  const key = ACTOR_KEYS[actor.toLowerCase()];
  return key ? t(key) : sanitizeSingleLine(actor);
}

function ProblemCard({
  task,
  latestRun,
  pending,
  canRetry,
}: {
  task: TaskDetail;
  latestRun: Run | null;
  pending: boolean;
  canRetry: boolean;
}) {
  const key = itemKey(task.repo, task.number);
  const trace = latestRun?.id ? state.runTraces[traceKey(task.repo, task.number, latestRun.id)]?.data ?? null : null;
  const failure = explainFailure({ item: task, run: latestRun, trace });
  const prob = problemMeta(task, latestRun);
  const phaseLabel =
    findFailingPhaseLabel(trace) ||
    (latestRun?.failure_kind ? FAILURE_KIND_LABELS[latestRun.failure_kind] || null : null) ||
    (task.stage ? stageLabel(task.stage) : null);
  const roleText = latestRun ? roleLabel(latestRun.role) : null;
  const whereText = [roleText, phaseLabel].filter((p) => p && p !== 'sem dados').join(' · ') || t('taskActions.factory');
  const problems = Array.isArray(latestRun?.problems) ? latestRun.problems : [];
  const retryAt = latestRun?.retry_at || null;
  const failingStep = findFailingStep(trace);

  const hasBlockedQuestion = Boolean(latestRun?.blocked_reason);
  const blockedByLastRun = Boolean(
    task.blocked &&
      hasBlockedQuestion &&
      latestRun?.id &&
      latestRun.error &&
      (task.blocked_reason === latestRun.blocked_reason || task.blocked_reason === latestRun.error),
  );
  const saveStatusText =
    hasBlockedQuestion && latestRun?.work_saved === true
      ? t('taskActions.problemSavedOk')
      : hasBlockedQuestion && latestRun?.work_saved === false
        ? latestRun.error && latestRun.error !== 'O Engineer relatou um impedimento.'
          ? t('taskActions.problemSavedNoReason', { reason: sanitizeSingleLine(latestRun.error) })
          : t('taskActions.problemSavedNoEmpty')
        : null;
  const blockedRisks = hasBlockedQuestion && Array.isArray(latestRun?.risks) ? latestRun.risks : [];
  const blockedTests = hasBlockedQuestion && Array.isArray(latestRun?.tests_run) ? latestRun.tests_run : [];
  const hasBlockedExtras = blockedRisks.length > 0 || blockedTests.length > 0;
  const showFailureGrid =
    !hasBlockedQuestion ||
    Boolean(task.blocked_reason && task.blocked_reason !== latestRun?.blocked_reason && task.blocked_reason !== latestRun?.error);

  const answerKey = latestRun?.id ? `${key}:${latestRun.id}` : '';
  const storedAnswer = (answerKey && state.detailUi.answers?.[answerKey]) || '';
  const [answerDraft, setAnswerDraft] = useState(storedAnswer);
  const [answerError, setAnswerError] = useState<string | null>(null);
  const currentAnswer = state.detailUi.answers && answerKey ? state.detailUi.answers[answerKey] || '' : answerDraft;

  const chipLabel = prob
    ? t('taskActions.problemType', { type: prob.typeLabel })
    : latestRun?.failure_kind && FAILURE_KIND_LABELS[latestRun.failure_kind]
      ? FAILURE_KIND_LABELS[latestRun.failure_kind]
      : t('home.blockedChip');

  return (
    <section className="af-card af-rail-crit owner-card" role="alert" aria-labelledby="problem-panel-heading">
      <div className="af-row owner-card-head">
        <div>
          <h2 id="problem-panel-heading" className="owner-card-title af-display">
            {failure.what}
          </h2>
          <p className="owner-card-where af-mono">
            {t('taskActions.problemWhere', { where: sanitizeSingleLine(whereText) })}
          </p>
        </div>
        <Chip tone="crit">{chipLabel}</Chip>
      </div>

      {prob && (
        <div className="owner-card-meta">
          <span>{t('taskActions.problemActor', { actor: actorLabel(prob.actor) })}</span>
          <span className={prob.needsOwner ? 'owner-card-need' : undefined}>
            {prob.needsOwner
              ? t('taskActions.problemOwnerNeed', { action: prob.ownerAction })
              : prob.ownerAction || t('taskActions.problemNoAction')}
          </span>
        </div>
      )}

      {showFailureGrid && (
        <div className="owner-card-grid">
          <div className="owner-card-block">
            <div className="owner-card-label af-mono">{t('taskActions.problemReason')}</div>
            <p className="owner-card-text">{failure.why}</p>
            {retryAt && (
              <p className="owner-card-retry-at af-mono">
                {t('taskActions.problemRetryAt', { date: formatDateTime(retryAt) })}
              </p>
            )}
          </div>
          <div className="owner-card-block">
            <div className="owner-card-label af-mono">{t('taskActions.problemNext')}</div>
            <p className="owner-card-text">{failure.next}</p>
          </div>
        </div>
      )}

      {hasBlockedQuestion && latestRun?.blocked_reason && (
        <div className="owner-card-block">
          <div className="owner-card-label af-mono">{t('taskActions.problemMissing')}</div>
          <p className="owner-card-text">{sanitizeText(latestRun.blocked_reason)}</p>
        </div>
      )}

      {blockedByLastRun && canRetry && latestRun?.id && (
        <form
          className="owner-form"
          noValidate
          onSubmit={(ev) => {
            ev.preventDefault();
            if (!currentAnswer.trim()) {
              setAnswerError(t('taskActions.answerRequired'));
              return;
            }
            setAnswerError(null);
            void actions.answerItem(task, latestRun.id!, currentAnswer);
          }}
        >
          <div className="ta-field">
            <label htmlFor="blocked-owner-answer" className="ta-label">
              {t('taskActions.problemAnswerLabel')}
            </label>
            <textarea
              id="blocked-owner-answer"
              className="ta-textarea"
              rows={3}
              maxLength={4000}
              required
              disabled={pending}
              aria-invalid={answerError ? 'true' : undefined}
              aria-describedby={answerError ? 'blocked-owner-answer-err' : undefined}
              data-focus-key="blocked-owner-answer"
              value={currentAnswer}
              onChange={(ev) => {
                const value = ev.target.value;
                if (!state.detailUi.answers) state.detailUi.answers = {};
                state.detailUi.answers[answerKey] = value;
                setAnswerDraft(value);
                if (answerError && value.trim()) setAnswerError(null);
              }}
            />
            {answerError && (
              <p id="blocked-owner-answer-err" className="ta-field-error" role="alert">
                {answerError}
              </p>
            )}
          </div>
          <div className="owner-actions">
            <button type="submit" className="af-btn af-btn-forge" disabled={pending}>
              {t('taskActions.problemAnswerSubmit')}
            </button>
          </div>
        </form>
      )}

      {saveStatusText && (
        <p className={latestRun?.work_saved ? 'owner-saved owner-saved-ok' : 'owner-saved owner-saved-no'}>
          {saveStatusText}
        </p>
      )}

      {hasBlockedExtras && (
        <details className="owner-details">
          <summary className="owner-details-summary">{t('taskActions.problemExtras')}</summary>
          <div className="owner-details-body">
            {blockedRisks.map((risk, idx) => (
              <p key={`r-${idx}`} className="owner-details-item">
                {t('taskActions.problemRisk', { risk: sanitizeText(risk) })}
              </p>
            ))}
            {blockedTests.map((test, idx) => (
              <p key={`t-${idx}`} className="owner-details-item">
                {t('taskActions.problemTest', {
                  command: sanitizeText(test.command),
                  status: t(test.passed ? 'taskActions.problemTestPassed' : 'taskActions.problemTestFailed'),
                  details: test.details ? ` — ${sanitizeText(test.details)}` : '',
                })}
              </p>
            ))}
          </div>
        </details>
      )}

      {problems.length > 0 && (
        <div className="owner-card-block">
          <div className="owner-card-label af-mono">
            {t('taskActions.problemFields', { count: String(problems.length) })}
          </div>
          <ul className="owner-problems-list">
            {problems.map((p, idx) => (
              <li key={idx}>
                <code className="owner-problems-field">{sanitizeSingleLine(p?.field || 'sem dados')}</code>
                {`: ${sanitizeSingleLine(p?.problem || 'sem dados')}`}
              </li>
            ))}
          </ul>
        </div>
      )}

      <div className="owner-actions">
        {canRetry && (
          <button
            type="button"
            className="af-btn af-btn-forge"
            data-focus-key="problem-retry"
            disabled={pending}
            onClick={() => void actions.retryItem(task)}
          >
            {t('taskActions.problemRetry')}
          </button>
        )}
        {latestRun?.id && (
          <button
            type="button"
            className="af-btn"
            data-focus-key="problem-open-failing"
            onClick={() => {
              actions.openTaskSection('runs');
              actions.openFailingStep(task, latestRun.id!);
            }}
          >
            {t(failingStep ? 'taskActions.problemOpenFailing' : 'taskActions.problemOpenDetails')}
          </button>
        )}
        {latestRun?.id && (
          <button
            type="button"
            className="af-btn"
            data-focus-key={`problem-copy:${latestRun.id}`}
            onClick={() => void actions.copyRunReport(task, latestRun)}
          >
            {t('taskActions.problemCopyReport')}
          </button>
        )}
      </div>
    </section>
  );
}

type ReadinessChoice = { mode: 'none' | 'option' | 'other' | 'na'; option: string; text: string };

function ReadinessCard({ task, pending }: { task: TaskDetail; pending: boolean }) {
  const questions = task.readiness?.questions || [];
  const previousAnswers = task.readiness?.answers || [];
  const [drafts, setDrafts] = useState<Record<string, ReadinessChoice>>({});
  const [fieldErrors, setFieldErrors] = useState<Record<string, string>>({});
  const [formError, setFormError] = useState<string | null>(null);
  const formRef = useRef<HTMLFormElement>(null);

  const emptyDraft = (hasOptions: boolean): ReadinessChoice => ({
    mode: hasOptions ? 'none' : 'other',
    option: '',
    text: '',
  });

  const getDraft = (qId: string, hasOptions: boolean): ReadinessChoice => drafts[qId] ?? emptyDraft(hasOptions);

  const resolveAnswer = (qId: string, hasOptions: boolean): string => {
    const d = getDraft(qId, hasOptions);
    if (d.mode === 'na') return NA_VALUE;
    if (d.mode === 'option' && d.option) return d.option;
    if (d.mode === 'other') return d.text.trim();
    return '';
  };

  const updateDraft = (qId: string, hasOptions: boolean, patch: Partial<ReadinessChoice>) => {
    setDrafts((prev) => ({
      ...prev,
      [qId]: { ...(prev[qId] ?? emptyDraft(hasOptions)), ...patch },
    }));
    setFieldErrors((prev) => {
      if (!prev[qId]) return prev;
      const next = { ...prev };
      delete next[qId];
      return next;
    });
    setFormError(null);
  };

  const onSubmit = async (ev: React.FormEvent) => {
    ev.preventDefault();
    const errs: Record<string, string> = {};
    const answers: { id: string; answer: string }[] = [];
    for (const q of questions) {
      const hasOptions = Boolean(q.options && q.options.length > 0);
      const val = resolveAnswer(q.id, hasOptions);
      if (!val) errs[q.id] = t('taskActions.readinessRequired');
      else answers.push({ id: q.id, answer: val });
    }
    if (Object.keys(errs).length > 0) {
      setFieldErrors(errs);
      setFormError(t('taskActions.readinessMissingAll'));
      const firstId = Object.keys(errs)[0];
      formRef.current?.querySelector<HTMLElement>(`[data-q-id="${CSS.escape(firstId)}"]`)?.focus();
      return;
    }
    setFieldErrors({});
    setFormError(null);
    await actions.answerReadiness(task, answers, setFormError);
  };

  return (
    <section className="af-card af-rail-forge owner-card" aria-labelledby="readiness-heading">
      <div className="af-row owner-card-head">
        <Chip tone="forge">{t('taskActions.readinessChip')}</Chip>
      </div>
      <h2 id="readiness-heading" className="owner-card-copy">
        {t('taskActions.readinessLead')}
      </h2>
      {formError && (
        <p className="ta-error-banner" role="alert">
          {formError}
        </p>
      )}
      <form ref={formRef} className="owner-form" noValidate onSubmit={(ev) => void onSubmit(ev)}>
        {questions.map((q) => {
          const options = q.options || [];
          const hasOptions = options.length > 0;
          const draft = getDraft(q.id, hasOptions);
          const err = fieldErrors[q.id];
          const textId = `rd-text-${q.id}`;
          const errId = `rd-err-${q.id}`;
          return (
            <fieldset key={q.id} className="owner-question" aria-describedby={err ? errId : undefined}>
              <legend className="owner-question-legend af-mono">{topicLabel(q.topic)}</legend>
              <p className="owner-question-text">{sanitizeText(q.question)}</p>
              {options.map((opt, idx) => (
                <label key={`${q.id}-opt-${idx}`} className="owner-radio-row">
                  <input
                    type="radio"
                    name={`rd-${q.id}`}
                    data-q-id={idx === 0 ? q.id : undefined}
                    checked={draft.mode === 'option' && draft.option === opt}
                    disabled={pending}
                    onChange={() => updateDraft(q.id, hasOptions, { mode: 'option', option: opt })}
                  />
                  <span>{sanitizeSingleLine(opt)}</span>
                </label>
              ))}
              {hasOptions && (
                <label className="owner-radio-row">
                  <input
                    type="radio"
                    name={`rd-${q.id}`}
                    checked={draft.mode === 'other'}
                    disabled={pending}
                    onChange={() => updateDraft(q.id, hasOptions, { mode: 'other' })}
                  />
                  <span>{t('taskActions.readinessOther')}</span>
                </label>
              )}
              {(!hasOptions || draft.mode === 'other') && (
                <div className="ta-field">
                  <label htmlFor={textId} className="sr-only">
                    {sanitizeText(q.question)}
                  </label>
                  <textarea
                    id={textId}
                    data-q-id={!hasOptions ? q.id : undefined}
                    className="ta-textarea"
                    rows={2}
                    maxLength={2000}
                    placeholder={t('taskActions.readinessOtherPlaceholder')}
                    disabled={pending}
                    aria-invalid={err ? 'true' : undefined}
                    value={draft.text}
                    onChange={(ev) => updateDraft(q.id, hasOptions, { mode: 'other', text: ev.target.value })}
                  />
                </div>
              )}
              <label className="owner-radio-row">
                <input
                  type="radio"
                  name={`rd-${q.id}`}
                  checked={draft.mode === 'na'}
                  disabled={pending}
                  onChange={() => updateDraft(q.id, hasOptions, { mode: 'na' })}
                />
                <span>{t('taskActions.readinessNotApplicable')}</span>
              </label>
              {err && (
                <p id={errId} className="ta-field-error" role="alert">
                  {err}
                </p>
              )}
            </fieldset>
          );
        })}
        <div className="owner-actions">
          <button type="submit" className="af-btn af-btn-forge" disabled={pending}>
            {t('taskActions.readinessSubmit')}
          </button>
        </div>
      </form>

      {previousAnswers.length > 0 && (
        <details className="owner-details">
          <summary className="owner-details-summary">
            {t('taskActions.readinessPrevious', { count: String(previousAnswers.length) })}
          </summary>
          <div className="owner-details-body">
            {previousAnswers.map((ans, idx) => (
              <p key={`${ans.id}-${idx}`} className="owner-details-item">
                {ans.topic ? `${topicLabel(ans.topic)}: ` : ''}
                {sanitizeText(ans.answer)}
              </p>
            ))}
          </div>
        </details>
      )}
    </section>
  );
}

function OwnerTurnCard({ task, pending }: { task: TaskDetail; pending: boolean }) {
  const [note, setNote] = useState('');
  const [error, setError] = useState<string | null>(null);
  const rounds = task.rounds || [];
  const lastRound = rounds.length > 0 ? rounds[rounds.length - 1] : null;
  const reason = lastRound?.origin?.reason ? sanitizeText(lastRound.origin.reason) : t('taskActions.ownerTurnDefault');
  const canEdit = task.allowed_actions ? task.allowed_actions.includes('edit') : task.stage === 'refining';

  return (
    <section className="af-card af-rail-forge owner-card" aria-labelledby="owner-turn-card-heading">
      <div className="af-row owner-card-head">
        <Chip tone="forge">{t('taskActions.ownerTurnChip')}</Chip>
      </div>
      <p id="owner-turn-card-heading" className="owner-card-copy">
        {reason}
      </p>
      {error && (
        <p className="ta-error-banner" role="alert">
          {error}
        </p>
      )}
      <div className="ta-field">
        <label htmlFor="owner-turn-note" className="ta-label">
          {t('taskActions.ownerTurnNoteLabel')}
        </label>
        <input
          id="owner-turn-note"
          type="text"
          className="ta-input"
          maxLength={2000}
          placeholder={t('taskActions.ownerTurnNotePlaceholder')}
          disabled={pending}
          value={note}
          onChange={(ev) => setNote(ev.target.value)}
        />
      </div>
      <div className="owner-actions">
        {canEdit && (
          <button
            type="button"
            className="af-btn"
            data-focus-key="owner-turn-edit"
            disabled={pending}
            onClick={() => actions.openDialog('edit')}
          >
            {t('taskActions.edit')}
          </button>
        )}
        <button
          type="button"
          className="af-btn af-btn-forge"
          data-focus-key="owner-turn-refine"
          disabled={pending}
          onClick={async () => {
            setError(null);
            const ok = await actions.refineItem(task, note.trim(), setError);
            if (ok) setNote('');
          }}
        >
          {t('taskActions.callLead')}
        </button>
      </div>
    </section>
  );
}

// OwnerCard renders at most one action card in strict priority order, or neutral status lines when nothing blocks the owner.
export function OwnerCard({ task }: { task: TaskDetail }) {
  const key = itemKey(task.repo, task.number);
  const pending = Boolean(state.pendingItems[key]);
  const closed = isClosed(task);
  const removed = isRemoved(task);
  const projects = state.projects.data?.projects;
  const latestRun =
    task.run || (Array.isArray(task.runs) && task.runs.length > 0 ? task.runs[task.runs.length - 1] : null);
  const needsHistory = task.owner_action === 'accept_history';
  const historicalFailure = isHistoricalFailedRun(task, latestRun);
  const historicalNotice = historicalFailure && latestRun ? historicalRunNotice(task, latestRun) : null;
  const showProblem = !closed && Boolean(task.blocked || (latestRun?.state === 'failed' && !historicalFailure));
  const canRetry =
    !removed &&
    !closed &&
    !task.closing &&
    !needsHistory &&
    !historicalFailure &&
    Boolean(task.blocked || (latestRun && (latestRun.state === 'failed' || latestRun.state === 'stopped')));
  const awaitingMerge = !closed && isAwaitingOwnerMerge(task);
  const safeProdPr = !closed ? safeHttpsUrl(task.production_pr_url) : null;
  const finishNoStaging = canFinishWithoutStaging(task, projects);
  const closingError = task.closing?.error ? sanitizeSingleLine(task.closing.error) : null;

  const closingAlert = closingError ? (
    <p className="af-mono owner-note owner-note-alert" role="alert">
      {closingError}
    </p>
  ) : null;

  if (!closed && !removed && needsHistory) {
    return (
      <>
        {closingAlert}
        <section className="af-card af-rail-forge owner-card" aria-labelledby="accept-history-heading">
          <div className="af-row owner-card-head">
            <Chip tone="forge">{t('taskActions.historyChip')}</Chip>
          </div>
          <p id="accept-history-heading" className="owner-card-copy">
            {t('taskActions.historyText')}
          </p>
          <div className="owner-actions">
            <button
              type="button"
              className="af-btn af-btn-forge"
              data-focus-key="problem-accept-history"
              disabled={pending}
              onClick={() => void actions.acceptHistory(task)}
            >
              {t('taskActions.acceptHistory')}
            </button>
          </div>
        </section>
      </>
    );
  }

  if (showProblem) {
    return (
      <>
        {closingAlert}
        <ProblemCard task={task} latestRun={latestRun} pending={pending} canRetry={canRetry} />
      </>
    );
  }

  if (!closed && task.owner_action === 'answer_readiness') {
    return (
      <>
        {closingAlert}
        <ReadinessCard task={task} pending={pending} />
      </>
    );
  }

  if (!closed && task.owner_turn) {
    return (
      <>
        {closingAlert}
        <OwnerTurnCard task={task} pending={pending} />
      </>
    );
  }

  if (!closed && task.owner_action === 'approve_spec') {
    const partCount = task.plan?.parts?.length ?? 0;
    const divisionReason = task.division?.reason ? sanitizeSingleLine(task.division.reason) : t('taskActions.approveNoDivision');
    const partsLabel =
      partCount > 0
        ? t(partCount === 1 ? 'taskActions.approvePartsOne' : 'taskActions.approvePartsMany', { count: String(partCount) })
        : null;
    return (
      <>
        {closingAlert}
        <section className="af-card af-rail-forge owner-card" aria-labelledby="approve-card-heading">
          <div className="af-row owner-card-head">
            <Chip tone="forge">{t('taskActions.approveChip')}</Chip>
            {partsLabel && <Chip tone="plasma">{partsLabel}</Chip>}
          </div>
          <p id="approve-card-heading" className="owner-card-copy">
            {divisionReason}
          </p>
          <div className="owner-actions">
            {partCount > 0 && (
              <button
                type="button"
                className="af-btn"
                data-focus-key="approve-view-division"
                onClick={() => actions.openTaskSection('team')}
              >
                {t('taskActions.viewDivision')}
              </button>
            )}
            <button
              type="button"
              className="af-btn af-btn-forge"
              data-focus-key="approve-open-dialog"
              disabled={pending}
              onClick={() => actions.openDialog('approve')}
            >
              {t('taskActions.reviewAndApprove')}
            </button>
          </div>
        </section>
      </>
    );
  }

  if (awaitingMerge || safeProdPr || finishNoStaging) {
    const mergeUrl = awaitingMerge && task.pr ? safeHttpsUrl(task.pr.url) : null;
    const chip = awaitingMerge
      ? AWAITING_OWNER_MERGE_CHIP
      : safeProdPr
        ? t('taskActions.prodChip')
        : t('taskActions.finishNoStagingChip');
    const text = awaitingMerge
      ? awaitingOwnerMergeMessage(task)
      : safeProdPr
        ? t('taskActions.prodText')
        : STAGING_UNCONFIGURED_MESSAGE;
    return (
      <>
        {closingAlert}
        <section className="af-card af-rail-forge owner-card" aria-labelledby="merge-card-heading">
          <div className="af-row owner-card-head">
            <Chip tone="forge">{chip}</Chip>
          </div>
          <p id="merge-card-heading" className="owner-card-copy">
            {text}
          </p>
          <div className="owner-actions">
            {mergeUrl && task.pr && (
              <a className="af-btn af-btn-forge" href={mergeUrl} target="_blank" rel="noopener noreferrer">
                {t('taskActions.mergeOpenPr', { number: String(task.pr.number) })}
              </a>
            )}
            {safeProdPr && (
              <a className="af-btn af-btn-forge" href={safeProdPr} target="_blank" rel="noopener noreferrer">
                {t('taskActions.openProductionPr')}
              </a>
            )}
            {finishNoStaging && (
              <button
                type="button"
                className="af-btn af-btn-forge"
                data-focus-key="finish-without-staging"
                disabled={pending}
                onClick={() => void actions.closeItem(task, { withoutStaging: true })}
              >
                {t('taskActions.finishNoStaging')}
              </button>
            )}
          </div>
        </section>
      </>
    );
  }

  if (canRetry) {
    return (
      <>
        {closingAlert}
        <section className="af-card af-rail-warn owner-card" aria-labelledby="stopped-card-heading">
          <div className="af-row owner-card-head">
            <Chip tone="warn">{t('taskActions.stoppedChip')}</Chip>
          </div>
          <p id="stopped-card-heading" className="owner-card-copy">
            {t('taskActions.stoppedText')}
          </p>
          <div className="owner-actions">
            <button
              type="button"
              className="af-btn af-btn-forge"
              data-focus-key="problem-retry"
              disabled={pending}
              onClick={() => void actions.retryItem(task)}
            >
              {t('taskActions.problemRetry')}
            </button>
          </div>
        </section>
      </>
    );
  }

  const notes: ReactNode[] = [];
  if (closingAlert) notes.push(<div key="closing">{closingAlert}</div>);
  if (removed) {
    notes.push(
      <p key="removed" className="af-mono owner-note owner-note-alert" role="status">
        {t('taskActions.removed')}
      </p>,
    );
  }
  if (closed && task.closed) {
    const unmergedPr = task.pr && !task.merged ? task.pr : null;
    const prUrl = unmergedPr ? safeHttpsUrl(unmergedPr.url) : null;
    const branchUrl = !unmergedPr ? safeHttpsUrl(task.branch_url) : null;
    const detailText = task.closed.pr_closed
      ? t('taskActions.closedPrClosed')
      : unmergedPr
        ? t('taskActions.closedPrOpen', { number: String(unmergedPr.number) })
        : t('taskActions.closedDefault');
    const canFollowUp = Boolean(task.allowed_actions?.includes('follow_up'));
    notes.push(
      <p key="closed" className="af-mono owner-note" role="status">
        <span>{t('taskActions.closedBanner', { outcome: closureOutcomeLabel(task) || '' })}</span>
        <span>{detailText}</span>
        {prUrl && unmergedPr && (
          <a className="owner-note-link" href={prUrl} target="_blank" rel="noopener noreferrer">
            {t('taskActions.openPrGithub', { number: String(unmergedPr.number) })}
          </a>
        )}
        {branchUrl && (
          <a className="owner-note-link" href={branchUrl} target="_blank" rel="noopener noreferrer">
            {t('taskActions.viewSavedBranch')}
          </a>
        )}
        {canFollowUp && (
          <button
            type="button"
            className="owner-note-btn"
            data-focus-key="owner-follow-up"
            onClick={() => actions.openDialog('follow_up')}
          >
            {t('taskActions.followUpSuggest')}
          </button>
        )}
      </p>,
    );
  } else {
    if (isProjectPaused(task, projects)) {
      notes.push(
        <p key="paused" className="af-mono owner-note owner-note-alert" role="status">
          {PROJECT_PAUSED_MESSAGE}
        </p>,
      );
    }
    if (isStagingUnconfigured(task, projects)) {
      notes.push(
        <p key="staging" className="af-mono owner-note" role="status">
          {STAGING_UNCONFIGURED_MESSAGE}
        </p>,
      );
    }
    if (historicalNotice) {
      notes.push(
        <p key="hist" className="af-mono owner-note" role="status">
          {historicalNotice}
        </p>,
      );
    }
    if (task.stage === 'done' && task.allowed_actions?.includes('follow_up')) {
      notes.push(
        <p key="followup" className="af-mono owner-note" role="status">
          <button
            type="button"
            className="owner-note-btn"
            data-focus-key="owner-follow-up"
            onClick={() => actions.openDialog('follow_up')}
          >
            {t('taskActions.followUpSuggest')}
          </button>
        </p>,
      );
    }
  }

  return notes.length > 0 ? <>{notes}</> : null;
}
