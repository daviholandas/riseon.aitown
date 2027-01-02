// Item Detail screen: problem panel, agent claim vs verified GitHub proof,
// safe Markdown body, expandable run history with step timeline & live status, events, actions.

import { icon } from '../icons.js';
import {
  CHECK_LABELS,
  EVENT_KIND_LABELS,
  FAILURE_KIND_LABELS,
  agentText,
  runAgentNotes,
  NO_DATA,
  PROJECT_PAUSED_MESSAGE,
  REVIEW_DECISION_LABELS,
  REVIEW_LABELS,
  RUN_STATE_LABELS,
  STAGING_UNCONFIGURED_MESSAGE,
  STEP_KIND_LABELS,
  STEP_STATUS_LABELS,
  awaitingOwnerMergeMessage,
  canFinishWithoutStaging,
  closureOutcomeLabel,
  eventText,
  explainFailure,
  findFailingPhaseLabel,
  findFailingStep,
  formatDateTime,
  formatDurationBetween,
  formatDurationMs,
  formatInputTokensLine,
  formatInt,
  formatNullable,
  formatReviewFindings,
  formatTimeSec,
  historicalRunNotice,
  isAwaitingOwnerMerge,
  isClosed,
  isHistoricalFailedRun,
  isProblemStep,
  isProjectPaused,
  isRemoved,
  isRunActive,
  isStagingUnconfigured,
  problemMeta,
  roleLabel,
  runCurrentActivity,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  shortenRunSummary,
  stageLabel,
  summarizeTrace,
} from '../format.js';
import { renderSafeMarkdown } from '../markdown.js';
import { itemKey, traceKey } from '../state.js';
import {
  renderConversationSection,
  renderLeadTurnsSection,
  renderPlanSection,
} from './orchestration.js';
import { renderTaskMetrics } from './task-metrics.js';
import {
  el,
  emptyCard,
  errorCard,
  externalLink,
  hasClaimConflict,
  itemBadges,
  loadingCard,
  pendingChip,
  stageStepper,
  workStatusChip,
} from '../ui.js';

function getUiState(state) {
  const fallback = {
    expandedRuns: new Set(),
    expandedSteps: new Set(),
    runFilters: {},
    diagnosticsOpen: new Set(),
    selectedPart: null,
    messageDraft: null,
  };
  return state && state.detailUi ? state.detailUi : fallback;
}

function normalizeErrorText(value) {
  return sanitizeSingleLine(value || '').replace(/\.$/, '').toLowerCase();
}

function getTraceEntry(state, item, runId) {
  if (!state || !state.runTraces || !runId) return null;
  return state.runTraces[traceKey(item.repo, item.number, runId)] || null;
}

function stepIconName(step) {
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

function statusBadge(status) {
  const label = STEP_STATUS_LABELS[status] || NO_DATA;
  const tone =
    status === 'ok'
      ? 'badge-good'
      : status === 'failed'
        ? 'badge-crit'
        : status === 'running'
          ? 'badge-accent'
          : '';
  const ic =
    status === 'ok'
      ? 'ok'
      : status === 'failed'
        ? 'no'
        : status === 'running'
          ? 'clock'
          : 'info';
  return el('span', { class: `badge ${tone}`.trim() }, icon(ic, 'icon icon-xs'), label);
}

function runStateBadge(runState) {
  const tone =
    runState === 'succeeded'
      ? 'badge-good'
      : runState === 'failed'
        ? 'badge-crit'
        : runState === 'running'
          ? 'badge-accent'
          : 'badge-warn';
  const ic =
    runState === 'succeeded'
      ? 'ok'
      : runState === 'failed'
        ? 'no'
        : runState === 'running'
          ? 'clock'
          : 'alert';
  return el(
    'span',
    { class: `badge ${tone}` },
    icon(ic, 'icon icon-xs'),
    RUN_STATE_LABELS[runState] || NO_DATA,
  );
}

function renderProblemPanel({ item, latestRun, trace, removed, needsHistory, canRetry, pending, actions, ui }) {
  const failure = explainFailure({ item, run: latestRun, trace });
  const prob = problemMeta(item, latestRun);
  const phaseLabel =
    findFailingPhaseLabel(trace) ||
    (latestRun && latestRun.failure_kind ? FAILURE_KIND_LABELS[latestRun.failure_kind] || null : null) ||
    (item.stage ? stageLabel(item.stage) : null);
  const roleText = latestRun ? roleLabel(latestRun.role) : null;
  const whereParts = [roleText, phaseLabel].filter((p) => p && p !== NO_DATA);
  const whereText = whereParts.join(' · ') || 'Factory';
  const problems = latestRun && Array.isArray(latestRun.problems) ? latestRun.problems : [];
  const retryAt = latestRun && latestRun.retry_at ? latestRun.retry_at : null;
  const failingStep = findFailingStep(trace);
  const headingText = failure.what;

  const hasBlockedQuestion = Boolean(latestRun && latestRun.blocked_reason);
  const blockedByLastRun = Boolean(
    item.blocked &&
      hasBlockedQuestion &&
      latestRun.error &&
      (item.blocked_reason === latestRun.blocked_reason || item.blocked_reason === latestRun.error),
  );
  const saveStatusText =
    hasBlockedQuestion && latestRun.work_saved === true
      ? 'Trabalho salvo para a próxima execução.'
      : hasBlockedQuestion && latestRun.work_saved === false
        ? latestRun.error && latestRun.error !== 'O Engineer relatou um impedimento.'
          ? `Trabalho não salvo: ${sanitizeSingleLine(latestRun.error)}`
          : 'Trabalho não salvo: não havia alterações novas para salvar.'
        : null;
  const blockedRisks = hasBlockedQuestion && Array.isArray(latestRun.risks) ? latestRun.risks : [];
  const blockedTests = hasBlockedQuestion && Array.isArray(latestRun.tests_run) ? latestRun.tests_run : [];
  const hasBlockedExtras = blockedRisks.length > 0 || blockedTests.length > 0;
  const showFailureGrid = !hasBlockedQuestion || (item.blocked_reason && item.blocked_reason !== latestRun.blocked_reason && item.blocked_reason !== latestRun.error);

  let answerForm = null;
  if (blockedByLastRun && canRetry && actions.answerItem) {
    if (!ui.answers) ui.answers = {};
    const answerKey = `${itemKey(item.repo, item.number)}:${latestRun.id}`;
    const input = el('textarea', {
      id: 'blocked-owner-answer',
      class: 'problem-answer-input',
      rows: '4',
      maxlength: '4000',
      required: true,
      disabled: Boolean(pending),
      dataset: { focusKey: 'blocked-owner-answer' },
      onInput: (event) => {
        ui.answers[answerKey] = event.target.value;
      },
    });
    input.value = ui.answers[answerKey] || '';
    answerForm = el(
      'form',
      {
        class: 'problem-answer-form',
        onSubmit: (event) => {
          event.preventDefault();
          if (input.value.trim()) actions.answerItem(item, latestRun.id, input.value);
        },
      },
      el('label', { for: 'blocked-owner-answer', class: 'problem-label', text: 'Sua resposta' }),
      input,
      el('button', { type: 'submit', class: 'btn btn-primary btn-sm', disabled: Boolean(pending) }, 'Responder e continuar'),
    );
  }

  const btnBar = el('div', { class: 'problem-actions' });
  if (needsHistory && !removed) {
    btnBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: Boolean(pending),
          dataset: { focusKey: 'problem-accept-history' },
          onClick: () => actions.acceptHistory(item),
        },
        icon('ok', 'icon icon-xs'),
        'Aceitar histórico',
      ),
    );
  } else if (canRetry) {
    btnBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: Boolean(pending),
          dataset: { focusKey: 'problem-retry' },
          onClick: () => actions.retryItem(item),
        },
        icon('refresh', 'icon icon-xs'),
        'Tentar novamente',
      ),
    );
  }
  if (latestRun && latestRun.id) {
    const linkLabel = failingStep ? 'Abrir passo que falhou' : 'Ver detalhes técnicos';
    btnBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          dataset: { focusKey: 'problem-open-failing' },
          onClick: () => {
            if (actions.openFailingStep) actions.openFailingStep(item, latestRun.id);
          },
        },
        icon('terminal', 'icon icon-xs'),
        linkLabel,
      ),
    );
    btnBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-ghost btn-sm',
          dataset: { focusKey: `problem-copy:${latestRun.id}` },
          onClick: () => {
            if (actions.copyRunReport) actions.copyRunReport(item, latestRun);
          },
        },
        icon('copy', 'icon icon-xs'),
        'Copiar relatório',
      ),
    );
  }

  return el(
    'section',
    {
      class: 'card problem-panel',
      role: 'alert',
      'aria-labelledby': 'problem-panel-heading',
    },
    el(
      'div',
      { class: 'problem-head' },
      el(
        'div',
        { class: 'problem-title-row' },
        el('span', { class: 'problem-icon-orb', 'aria-hidden': 'true' }, icon('alert', 'icon icon-sm')),
        el(
          'div',
          { class: 'problem-heading-group' },
          el('h2', { id: 'problem-panel-heading', class: 'problem-title', text: headingText }),
          el('p', { class: 'problem-where', text: `Onde falhou: ${sanitizeSingleLine(whereText)}` }),
        ),
      ),
      prob
        ? el('span', { class: `badge problem-type-badge problem-type-${prob.type}`, text: `Tipo: ${prob.typeLabel}` })
        : latestRun && latestRun.failure_kind && FAILURE_KIND_LABELS[latestRun.failure_kind]
          ? el('span', { class: 'badge badge-crit', text: FAILURE_KIND_LABELS[latestRun.failure_kind] })
          : null,
    ),
    prob
      ? el(
          'div',
          { class: 'problem-type-meta' },
          el('span', { text: `Quem age agora: ${prob.actor}` }),
          el('span', {
            class: prob.needsOwner ? 'problem-owner-needed' : 'muted-text',
            text: prob.needsOwner
              ? `Você precisa agir: ${prob.ownerAction}`
              : (prob.ownerAction || 'Nenhuma ação necessária agora.'),
          }),
        )
      : null,
    showFailureGrid
      ? el(
          'div',
          { class: 'problem-grid' },
          el(
            'div',
            { class: 'problem-block' },
            el('div', { class: 'problem-label', text: 'Motivo' }),
            el('p', { class: 'problem-reason', text: failure.why }),
            retryAt
              ? el(
                  'p',
                  { class: 'problem-retry-at' },
                  icon('clock', 'icon icon-xs'),
                  el('span', { text: `Nova tentativa liberada em: ${formatDateTime(retryAt)}` }),
                )
              : null,
          ),
          el(
            'div',
            { class: 'problem-block' },
            el('div', { class: 'problem-label', text: 'O que fazer agora' }),
            el('p', { class: 'problem-guidance', text: failure.next }),
          ),
        )
      : null,
    hasBlockedQuestion
      ? el(
          'div',
          { class: 'problem-block' },
          el('div', { class: 'problem-label', text: 'O que falta de você' }),
          el('p', { class: 'problem-blocked-reason', text: sanitizeText(latestRun.blocked_reason) }),
        )
      : null,
    answerForm,
    saveStatusText
      ? el('p', {
          class: latestRun.work_saved ? 'problem-saved-status problem-saved-ok' : 'problem-saved-status problem-saved-no',
          text: saveStatusText,
        })
      : null,
    hasBlockedExtras
      ? el(
          'details',
          { class: 'problem-extra' },
          el('summary', { class: 'problem-extra-summary', text: 'Riscos e testes relatados' }),
          el(
            'div',
            { class: 'problem-extra-body' },
            ...blockedRisks.map((risk) => el('p', { class: 'problem-extra-item', text: `Risco: ${sanitizeText(risk)}` })),
            ...blockedTests.map((test) =>
              el('p', {
                class: 'problem-extra-item',
                text: `Teste: ${sanitizeText(test.command)} — ${test.passed ? 'passou' : 'não passou'}${test.details ? ` — ${sanitizeText(test.details)}` : ''}`,
              }),
            ),
          ),
        )
      : null,
    problems.length > 0
      ? el(
          'div',
          { class: 'problem-fields-wrap' },
          el('div', { class: 'problem-label', text: `Problemas encontrados (${problems.length})` }),
          el(
            'ul',
            { class: 'problem-fields-list' },
            ...problems.map((p) =>
              el(
                'li',
                { class: 'problem-field-item' },
                el('code', { class: 'problem-field-name', text: sanitizeSingleLine(p && p.field ? p.field : NO_DATA) }),
                el('span', { text: `: ${sanitizeSingleLine(p && p.problem ? p.problem : NO_DATA)}` }),
              ),
            ),
          ),
        )
      : null,
    btnBar,
  );
}

function renderRunDetailsMeta(run, summary) {
  const tokensText = summary.totalTokens !== null ? `${formatInt(summary.totalTokens)} tokens` : `Tokens: ${NO_DATA}`;
  const chips = [
    el('span', { class: 'run-summary-item', text: `Tentativa #${formatNullable(run.attempt)}` }),
    el('span', { class: 'run-summary-item', text: tokensText }),
  ];

  if (summary.available) {
    chips.push(
      el('span', {
        class: 'run-summary-item',
        text: `${summary.commands} ${summary.commands === 1 ? 'comando' : 'comandos'}`,
      }),
    );
    if (summary.failedCommands > 0) {
      chips.push(
        el(
          'span',
          { class: 'run-summary-item run-summary-bad' },
          icon('no', 'icon icon-xs'),
          `${summary.failedCommands} ${summary.failedCommands === 1 ? 'falha' : 'falhas'}`,
        ),
      );
    }
    if (summary.switches > 0) {
      chips.push(
        el(
          'span',
          { class: 'run-summary-item run-summary-warn' },
          icon('swap', 'icon icon-xs'),
          `${summary.switches} ${summary.switches === 1 ? 'troca de modelo' : 'trocas de modelo'}`,
        ),
      );
    }
  }

  return el(
    'div',
    { class: 'run-details-meta' },
    el('div', { class: 'run-summary-line' }, ...chips),
    el(
      'div',
      { class: 'kv-row' },
      el('span', { text: `Início: ${formatDateTime(run.started_at)}` }),
      el('span', { text: `Fim: ${formatDateTime(run.finished_at)}` }),
      el('span', { text: formatInputTokensLine(run, summary.inputTokens) }),
      el('span', { text: `Saída: ${formatInt(summary.outputTokens)} tokens` }),
    ),
    run.warning
      ? el(
          'div',
          { class: 'inline-note run-warning-note', role: 'note' },
          icon('info', 'icon icon-xs'),
          el('span', { text: sanitizeText(run.warning) }),
        )
      : null,
  );
}

function renderRunReviewLine(run) {
  if (!run || run.role !== 'reviewer' || !run.review) return null;
  const decision = run.review.decision;
  const label = REVIEW_DECISION_LABELS[decision];
  if (!label) return null;
  const tone = decision === 'approved' ? 'badge-good' : 'badge-warn';
  const ic = decision === 'approved' ? 'ok' : 'alert';
  const findingsText = formatReviewFindings(run.review);
  return el(
    'div',
    { class: 'run-review-line' },
    el('span', { class: `badge ${tone}` }, icon(ic, 'icon icon-xs'), label),
    el('span', { class: 'run-findings-text', text: findingsText }),
  );
}

function renderRunFailureBox(run, trace) {
  const failure = explainFailure({ run, trace });
  return el(
    'div',
    { class: 'run-failure-box', role: 'alert' },
    el(
      'div',
      { class: 'run-failure-head' },
      icon('alert', 'icon icon-xs'),
      el('strong', { text: failure.what }),
    ),
    el('p', { class: 'run-failure-why', text: failure.why }),
    el('p', { class: 'run-failure-next', text: failure.next }),
  );
}

function renderLiveBar(run, summary) {
  const modelText =
    agentText(run, summary.activeProvider || run.provider, summary.activeModel || run.model);
  const currentTitle = summary.currentStep
    ? sanitizeSingleLine(summary.currentStep.title || STEP_KIND_LABELS[summary.currentStep.kind] || NO_DATA)
    : 'Aguardando próximo passo…';
  const elapsed = formatDurationBetween(run.started_at, null);
  const tokensText = summary.totalTokens !== null ? formatInt(summary.totalTokens) : NO_DATA;

  return el(
    'div',
    { class: 'live-run-bar', role: 'status', 'aria-live': 'off' },
    el(
      'div',
      { class: 'live-run-pill' },
      el('span', { class: 'status-dot status-dot-live live-pulse', 'aria-hidden': 'true' }),
      el('strong', { text: 'Ao vivo (atualiza a cada 3 s)' }),
    ),
    el(
      'div',
      { class: 'live-run-stats' },
      el(
        'span',
        { class: 'live-stat' },
        el('span', { class: 'muted-text', text: 'Tempo: ' }),
        el('strong', {
          dataset: { liveElapsedValue: run.id, startedAt: run.started_at || '' },
          text: elapsed,
        }),
      ),
      el(
        'span',
        { class: 'live-stat' },
        el('span', { class: 'muted-text', text: 'Passo atual: ' }),
        el('strong', { text: currentTitle }),
      ),
      el(
        'span',
        { class: 'live-stat' },
        el('span', { class: 'muted-text', text: 'Modelo: ' }),
        el('strong', { text: sanitizeSingleLine(modelText) }),
      ),
      el(
        'span',
        { class: 'live-stat' },
        el('span', { class: 'muted-text', text: 'Tokens até agora: ' }),
        el('strong', { text: tokensText }),
      ),
    ),
  );
}

function renderStepItem(step, runId, ui, actions) {
  const stepKey = `${runId}:${step.seq}`;
  const isSwitch = step.kind === 'provider_switch';
  const isError = step.kind === 'error' || step.status === 'failed';
  const isTool = step.kind === 'tool';
  const isMessage = step.kind === 'message';
  const hasOutput = typeof step.output === 'string' && step.output.length > 0;
  const hasCommand = typeof step.command === 'string' && step.command.length > 0;
  const hasExitCode = typeof step.exit_code === 'number';
  const isCollapsible = isTool && (hasCommand || hasOutput || hasExitCode);
  const expanded = ui.expandedSteps.has(stepKey);
  const panelId = `step-panel-${String(runId).replace(/[^a-zA-Z0-9_-]/g, '_')}-${step.seq}`;

  const rowClasses = ['step-row'];
  if (isSwitch) rowClasses.push('step-row-switch');
  else if (isError) rowClasses.push('step-row-error');
  else if (step.status === 'running') rowClasses.push('step-row-running');

  const metaParts = [];
  if (step.provider || step.model) {
    metaParts.push(`${formatNullable(step.provider)} / ${formatNullable(step.model)}`);
  }
  if (typeof step.duration_ms === 'number') {
    metaParts.push(formatDurationMs(step.duration_ms));
  }
  if (typeof step.input_tokens === 'number' || typeof step.output_tokens === 'number') {
    const inp = typeof step.input_tokens === 'number' ? formatInt(step.input_tokens) : NO_DATA;
    const out = typeof step.output_tokens === 'number' ? formatInt(step.output_tokens) : NO_DATA;
    metaParts.push(`Tokens: ${inp} entrada / ${out} saída`);
  }

  const headTop = el(
    'div',
    { class: 'step-head-top' },
    el(
      'div',
      { class: 'step-title-wrap' },
      el('span', { class: `step-kind-badge step-kind-${step.kind}` }, icon(stepIconName(step), 'icon icon-xs'), STEP_KIND_LABELS[step.kind] || step.kind),
      el('strong', { class: 'step-title', text: sanitizeSingleLine(step.title || STEP_KIND_LABELS[step.kind] || NO_DATA) }),
    ),
    el(
      'div',
      { class: 'step-badges' },
      step.truncated ? el('span', { class: 'badge badge-warn', text: 'cortado' }) : null,
      hasExitCode
        ? el('span', {
            class: `badge ${step.exit_code === 0 ? 'badge-good' : 'badge-crit'}`,
            text: `exit ${step.exit_code}`,
          })
        : null,
      statusBadge(step.status),
    ),
  );

  const headSub = metaParts.length > 0
    ? el('div', { class: 'step-meta', text: sanitizeSingleLine(metaParts.join(' · ')) })
    : null;

  const content = el('div', { class: 'step-body-col' });
  content.appendChild(headTop);
  if (headSub) content.appendChild(headSub);

  if (isCollapsible) {
    const cmdPreview = hasCommand ? sanitizeSingleLine(step.command, 140) : (step.tool ? sanitizeSingleLine(step.tool) : 'Ver detalhes');
    content.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'step-toggle-btn',
          dataset: { focusKey: `step-toggle:${stepKey}` },
          'aria-expanded': String(expanded),
          'aria-controls': panelId,
          onClick: () => {
            if (actions.toggleStep) actions.toggleStep(runId, step.seq);
          },
        },
        icon(expanded ? 'chevronDown' : 'chevronRight', 'icon icon-xs'),
        el('code', { class: 'step-cmd-preview', text: cmdPreview }),
        el('span', { class: 'step-toggle-label', text: expanded ? 'Ocultar saída' : 'Ver saída' }),
      ),
    );
    if (expanded) {
      const panel = el('div', { id: panelId, class: 'step-detail-panel' });
      if (hasCommand) {
        panel.appendChild(
          el(
            'div',
            { class: 'step-detail-block' },
            el('div', { class: 'step-detail-label', text: 'Comando' }),
            el('pre', {
              class: 'step-mono',
              tabIndex: 0,
              dataset: { scrollKey: `cmd:${stepKey}` },
              text: sanitizeText(step.command),
            }),
          ),
        );
      }
      if (hasExitCode) {
        panel.appendChild(
          el('div', { class: 'kv-row' }, el('span', { text: `Código de saída: ${step.exit_code}` })),
        );
      }
      if (hasOutput) {
        panel.appendChild(
          el(
            'div',
            { class: 'step-detail-block' },
            el('div', { class: 'step-detail-label', text: 'Saída' }),
            el('pre', {
              class: 'step-mono step-output',
              tabIndex: 0,
              dataset: { scrollKey: `out:${stepKey}` },
              text: sanitizeText(step.output),
            }),
          ),
        );
      } else {
        panel.appendChild(el('p', { class: 'muted-text', text: 'Sem saída registrada para este comando.' }));
      }
      content.appendChild(panel);
    }
  } else {
    if (isSwitch && hasOutput) {
      content.appendChild(
        el(
          'div',
          { class: 'step-switch-reason' },
          el('strong', { text: 'Motivo da troca: ' }),
          el('span', { text: sanitizeText(step.output) }),
        ),
      );
    } else if (isMessage && hasOutput) {
      content.appendChild(
        el('pre', {
          class: 'step-mono step-message',
          tabIndex: 0,
          dataset: { scrollKey: `msg:${stepKey}` },
          text: sanitizeText(step.output),
        }),
      );
    } else if (hasOutput) {
      content.appendChild(
        el('pre', {
          class: `step-mono ${isError ? 'step-error-output' : 'step-output'}`.trim(),
          tabIndex: 0,
          dataset: { scrollKey: `out:${stepKey}` },
          text: sanitizeText(step.output),
        }),
      );
    }
    if (hasCommand && !isTool) {
      content.appendChild(
        el('pre', {
          class: 'step-mono',
          tabIndex: 0,
          dataset: { scrollKey: `cmd:${stepKey}` },
          text: sanitizeText(step.command),
        }),
      );
    }
  }

  return el(
    'li',
    {
      class: rowClasses.join(' '),
      dataset: { stepKey, stepKind: step.kind, stepStatus: step.status },
    },
    el(
      'div',
      { class: 'step-time-col' },
      el('time', { class: 'step-time', dateTime: step.at || '', text: formatTimeSec(step.at) }),
      el('span', { class: 'step-seq muted-text', text: `#${step.seq}` }),
    ),
    content,
  );
}

function renderRunTraceBody({ item, run, traceEntry, ui, actions, hasPanelCopy = false }) {
  const wrap = el('div', { class: 'run-trace-body' });

  if (!traceEntry || (traceEntry.loading && !traceEntry.data)) {
    wrap.appendChild(loadingCard('Carregando histórico detalhado da execução…'));
    return wrap;
  }

  if (traceEntry.error && !traceEntry.data) {
    wrap.appendChild(
      errorCard(traceEntry.error, () => {
        if (actions.loadRunTrace) actions.loadRunTrace(item.repo, item.number, run.id, false);
      }),
    );
    return wrap;
  }

  const trace = traceEntry.data;
  if (!trace || trace.available === false) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-info' },
        icon('info', 'icon icon-sm'),
        el('span', { text: 'Esta execução é anterior ao histórico detalhado.' }),
      ),
    );
    return wrap;
  }

  const summary = summarizeTrace(trace, run);
  const active = isRunActive(run, trace);
  const allSteps = Array.isArray(trace.steps) ? trace.steps : [];
  const filter = ui.runFilters[run.id] || 'all';
  const problemSteps = allSteps.filter(isProblemStep);
  const visibleSteps = filter === 'problems' ? problemSteps : allSteps;

  if (active) {
    wrap.appendChild(renderLiveBar(run, summary));
  }

  if (traceEntry.error) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn' },
        icon('alert', 'icon icon-xs'),
        el('span', { text: `Falha ao atualizar histórico: ${traceEntry.error}` }),
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-secondary btn-sm',
            onClick: () => {
              if (actions.loadRunTrace) actions.loadRunTrace(item.repo, item.number, run.id, false);
            },
          },
          'Tentar novamente',
        ),
      ),
    );
  }

  // Toolbar: filters + Copy Report
  wrap.appendChild(
    el(
      'div',
      { class: 'trace-toolbar' },
      el(
        'div',
        { class: 'filter-segmented', role: 'group', 'aria-label': 'Filtrar passos da execução' },
        el(
          'button',
          {
            type: 'button',
            class: 'seg-btn',
            dataset: { focusKey: `filter-all:${run.id}` },
            'aria-pressed': String(filter === 'all'),
            onClick: () => {
              if (actions.setRunFilter) actions.setRunFilter(run.id, 'all');
            },
          },
          `Tudo (${allSteps.length})`,
        ),
        el(
          'button',
          {
            type: 'button',
            class: 'seg-btn',
            dataset: { focusKey: `filter-problems:${run.id}` },
            'aria-pressed': String(filter === 'problems'),
            onClick: () => {
              if (actions.setRunFilter) actions.setRunFilter(run.id, 'problems');
            },
          },
          `Só problemas (${problemSteps.length})`,
        ),
      ),
      hasPanelCopy
        ? null
        : el(
            'button',
            {
              type: 'button',
              class: 'btn btn-secondary btn-sm',
              dataset: { focusKey: `copy-report:${run.id}` },
              onClick: () => {
                if (actions.copyRunReport) actions.copyRunReport(item, run);
              },
            },
            icon('copy', 'icon icon-xs'),
            'Copiar relatório',
          ),
    ),
  );

  if (trace.truncated) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn' },
        icon('alert', 'icon icon-xs'),
        el('span', { text: 'Histórico cortado: alguns passos intermediários foram omitidos para respeitar o limite.' }),
      ),
    );
  }

  if (visibleSteps.length === 0) {
    wrap.appendChild(
      el(
        'p',
        { class: 'muted-text trace-empty-msg' },
        filter === 'problems'
          ? 'Nenhum erro, falha ou troca de provedor registrado nesta execução.'
          : 'Nenhum passo registrado até o momento.',
      ),
    );
  } else {
    const timeline = el('ol', {
      class: 'step-timeline',
      dataset: { timelineRun: run.id },
      'aria-label': `Passos da execução ${run.id}`,
    });
    for (const step of visibleSteps) {
      timeline.appendChild(renderStepItem(step, run.id, ui, actions));
    }
    wrap.appendChild(timeline);
  }

  if (trace.diagnostics && String(trace.diagnostics).trim()) {
    const diagOpen = ui.diagnosticsOpen.has(run.id);
    const diagId = `diag-${String(run.id).replace(/[^a-zA-Z0-9_-]/g, '_')}`;
    wrap.appendChild(
      el(
        'div',
        { class: 'diag-wrap' },
        el(
          'button',
          {
            type: 'button',
            class: 'btn btn-ghost btn-sm',
            dataset: { focusKey: `diag-toggle:${run.id}` },
            'aria-expanded': String(diagOpen),
            'aria-controls': diagId,
            onClick: () => {
              if (actions.toggleDiagnostics) actions.toggleDiagnostics(run.id);
            },
          },
          icon(diagOpen ? 'chevronDown' : 'chevronRight', 'icon icon-xs'),
          diagOpen ? 'Ocultar diagnóstico técnico (stderr)' : 'Ver diagnóstico técnico (stderr)',
        ),
        diagOpen
          ? el('pre', {
              id: diagId,
              class: 'step-mono step-output diag-pre',
              tabIndex: 0,
              dataset: { scrollKey: `diag:${run.id}` },
              text: sanitizeText(trace.diagnostics),
            })
          : null,
      ),
    );
  }

  return wrap;
}

function renderRunCard({
  item,
  run,
  latestRun,
  state,
  ui,
  actions,
  showProblemPanel,
  historicalFailure,
  panelReasonNorm,
}) {
  const traceEntry = run.id ? getTraceEntry(state, item, run.id) : null;
  const trace = traceEntry ? traceEntry.data : null;
  const summary = summarizeTrace(trace, run);
  const active = isRunActive(run, trace);
  const expanded = run.id ? ui.expandedRuns.has(run.id) : false;
  const detailsId = `run-details-${String(run.id || run.attempt || 0).replace(/[^a-zA-Z0-9_-]/g, '_')}`;
  const isLatestRun = Boolean(latestRun && run.id && latestRun.id === run.id);
  const runErrorNorm = run.error ? normalizeErrorText(run.error) : '';
  const hideDupError = isLatestRun && showProblemPanel && (!runErrorNorm || runErrorNorm === panelReasonNorm);
  const showRunFailure = run.state === 'failed' && !hideDupError && !(isLatestRun && historicalFailure);
  const modelText = agentText(run, summary.activeProvider || run.provider, summary.activeModel || run.model);
  const durationText = formatDurationBetween(run.started_at, run.finished_at);
  const summaryInfo = run.summary ? shortenRunSummary(run.summary) : null;

  const cardClasses = ['run-card'];
  if (run.state === 'failed') cardClasses.push('run-card-failed');
  else if (active) cardClasses.push('run-card-live');

  let detailsEl = null;
  if (run.id) {
    const bodyWrap = el('div', { id: detailsId, class: 'run-details-inline' });
    if (expanded) {
      bodyWrap.appendChild(renderRunDetailsMeta(run, summary));
      if (summaryInfo && summaryInfo.truncated) {
        bodyWrap.appendChild(
          el(
            'div',
            { class: 'run-full-summary' },
            el('div', { class: 'step-detail-label', text: 'Resumo completo do agente' }),
            el('p', { class: 'run-summary-text', text: summaryInfo.full }),
          ),
        );
      }
      bodyWrap.appendChild(
        renderRunTraceBody({
          item,
          run,
          traceEntry,
          ui,
          actions,
          hasPanelCopy: showProblemPanel && isLatestRun,
        }),
      );
    }
    detailsEl = el(
      'details',
      {
        class: 'run-details',
        open: expanded ? '' : null,
        dataset: { runDetails: run.id },
        onToggle: (e) => {
          const nextOpen = Boolean(e && e.currentTarget && e.currentTarget.open);
          if (nextOpen !== ui.expandedRuns.has(run.id) && actions.toggleRun) {
            actions.toggleRun(item, run.id, nextOpen);
          }
        },
      },
      el(
        'summary',
        {
          class: 'run-details-summary',
          dataset: { focusKey: `run-details-summary:${run.id}` },
        },
        icon(expanded ? 'chevronDown' : 'chevronRight', 'icon icon-xs run-details-chevron'),
        el('span', { text: 'Ver detalhes técnicos' }),
      ),
      bodyWrap,
    );
  }

  return el(
    'article',
    {
      class: cardClasses.join(' '),
      dataset: { runId: run.id || '' },
    },
    el(
      'div',
      { class: 'run-head' },
      el(
        'div',
        { class: 'run-head-left' },
        el('strong', { text: roleLabel(run.role) }),
        runStateBadge(run.state),
      ),
      el('span', {
        class: 'run-duration muted-text',
        dataset: active ? { liveElapsed: run.id, startedAt: run.started_at || '' } : null,
        text: durationText,
      }),
    ),
    el('div', { class: 'run-model-line muted-text', text: sanitizeSingleLine(modelText) }),
    ...runAgentNotes(run).map((note) => el('p', { class: 'run-agent-note', text: note })),
    renderRunReviewLine(run),
    active
      ? el(
          'div',
          { class: 'run-activity-line', role: 'status', 'aria-live': 'off' },
          el('span', { class: 'status-dot status-dot-live live-pulse', 'aria-hidden': 'true' }),
          el('span', { class: 'run-activity-text', text: runCurrentActivity(run, trace) }),
        )
      : null,
    summaryInfo ? el('p', { class: 'run-summary-text', text: summaryInfo.text }) : null,
    showRunFailure ? renderRunFailureBox(run, trace) : null,
    detailsEl,
  );
}

export function renderDetailView(state, actions) {
  const wrap = el('div', { class: 'view-stack' });

  const backBar = el(
    'div',
    { class: 'detail-top-row' },
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: () => actions.navigate('board'),
      },
      icon('back', 'icon icon-sm'),
      'Voltar ao quadro',
    ),
  );
  wrap.appendChild(backBar);

  if (state.detail.loading && !state.detail.data) {
    wrap.appendChild(loadingCard('Carregando detalhes do item…'));
    return wrap;
  }

  if (state.detail.error && !state.detail.data) {
    wrap.appendChild(
      errorCard(state.detail.error, () => actions.openItem(state.route.repo, state.route.number, true)),
    );
    return wrap;
  }

  const item = state.detail.data;
  if (!item) {
    wrap.appendChild(emptyCard('Item não encontrado', 'Selecione um item no quadro ou na visão geral.'));
    return wrap;
  }

  const ui = getUiState(state);
  const allowed = Array.isArray(item.allowed_moves) ? item.allowed_moves : [];
  const latestRun =
    item.run || (Array.isArray(item.runs) && item.runs.length > 0 ? item.runs[item.runs.length - 1] : null);
  const latestTraceEntry = latestRun && latestRun.id ? getTraceEntry(state, item, latestRun.id) : null;
  const latestTrace = latestTraceEntry ? latestTraceEntry.data : null;
  const needsHistory = item.owner_action === 'accept_history';
  const removed = isRemoved(item);
  const closed = isClosed(item);
  const projectsList = state.projects?.data?.projects;
  const finishNoStaging = canFinishWithoutStaging(item, projectsList);
  const historicalFailure = isHistoricalFailedRun(item, latestRun);
  const historicalNotice = historicalFailure ? historicalRunNotice(item, latestRun) : null;
  const awaitingMerge = !closed && isAwaitingOwnerMerge(item);
  const awaitingMergeMsg = awaitingMerge ? awaitingOwnerMergeMessage(item) : null;
  const stagingUnconfigured = !closed && isStagingUnconfigured(item, projectsList);
  const showProblemPanel = !closed && Boolean(item.blocked || (latestRun && latestRun.state === 'failed' && !historicalFailure));
  const canRetry =
    !removed &&
    !closed &&
    !item.closing &&
    !needsHistory &&
    !historicalFailure &&
    Boolean(item.blocked || (latestRun && (latestRun.state === 'failed' || latestRun.state === 'stopped')));
  const canStop =
    !removed && !closed && Boolean(latestRun && (latestRun.state === 'running' || latestRun.state === 'queued'));

  const pending = state.pendingItems ? state.pendingItems[itemKey(item.repo, item.number)] : null;
  const actionBar = el('div', { class: 'action-bar', 'aria-busy': pending ? 'true' : null });
  if (pending) {
    actionBar.appendChild(pendingChip(pending));
  }
  for (const targetStage of allowed) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: targetStage === 'ready' ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm',
          disabled: Boolean(pending),
          onClick: () => actions.moveItem(item, targetStage),
        },
        icon('move', 'icon icon-xs'),
        `Mover para ${stageLabel(targetStage)}`,
      ),
    );
  }
  // Avoid duplicating Retry / Accept history buttons when the problem panel already renders them.
  if (needsHistory && !showProblemPanel) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: Boolean(pending),
          onClick: () => actions.acceptHistory(item),
        },
        icon('ok', 'icon icon-xs'),
        'Aceitar histórico',
      ),
    );
  }
  if (canRetry && !showProblemPanel) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: Boolean(pending),
          onClick: () => actions.retryItem(item),
        },
        icon('refresh', 'icon icon-xs'),
        'Tentar novamente',
      ),
    );
  }
  if (canStop) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-danger btn-sm',
          disabled: Boolean(pending),
          onClick: () => actions.stopItem(item),
        },
        icon('stop', 'icon icon-xs'),
        'Parar execução',
      ),
    );
  }
  const safeProdPr = safeHttpsUrl(item.production_pr_url);
  if (safeProdPr) {
    actionBar.appendChild(
      el(
        'a',
        {
          href: safeProdPr,
          target: '_blank',
          rel: 'noopener noreferrer',
          class: 'btn btn-primary btn-sm',
        },
        'Abrir PR de produção',
        icon('external', 'icon icon-xs'),
      ),
    );
  }
  if (finishNoStaging && actions.closeItem) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: Boolean(pending),
          dataset: { focusKey: 'finish-without-staging' },
          onClick: () => actions.closeItem(item, { withoutStaging: true }),
        },
        icon('ok', 'icon icon-xs'),
        'Concluir sem homologação',
      ),
    );
  }
  if (!removed && !closed && actions.closeItem) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          disabled: Boolean(pending),
          dataset: { focusKey: 'close-task' },
          onClick: () => actions.closeItem(item, { withoutStaging: false }),
        },
        icon('close', 'icon icon-xs'),
        'Encerrar task',
      ),
    );
  }

  // Header card (compact; problem panel immediately follows so the owner sees it in 10 seconds)
  wrap.appendChild(
    el(
      'section',
      { class: 'card detail-header', 'aria-labelledby': 'detail-title' },
      el(
        'div',
        { class: 'detail-top-row' },
        el('div', { class: 'badge-row' },
          el('span', { class: 'badge badge-accent', text: stageLabel(item.stage) }),
          workStatusChip(item, projectsList),
        ),
        removed ? null : externalLink(item.url, `${item.repo} #${item.number} no GitHub`),
      ),
      el('h1', { id: 'detail-title', class: 'detail-title', text: sanitizeSingleLine(item.title) }),
      itemBadges(item),
      el(
        'div',
        { class: 'kv-row' },
        el('span', { text: `Autor: ${sanitizeSingleLine(formatNullable(item.author))}` }),
        el('span', { text: `Criado: ${formatDateTime(item.created_at)}` }),
        el('span', { text: `Atualizado: ${formatDateTime(item.updated_at)}` }),
        el('span', { text: `Na etapa desde: ${formatDateTime(item.stage_since)}` }),
      ),
      stageStepper(item),
      removed
        ? el(
            'div',
            { class: 'inline-note inline-note-warn' },
            icon('alert', 'icon icon-sm'),
            el('span', {
              text: 'Issue removida: a issue saiu da lista monitorada do despachante. A execução foi parada e a vaga foi liberada.',
            }),
          )
        : null,
      removed || closed ? null : actionBar,
    ),
  );

  if (item.closing && item.closing.error) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn', role: 'alert' },
        icon('alert', 'icon icon-sm'),
        el('span', { text: sanitizeSingleLine(item.closing.error) }),
      ),
    );
  }

  if (closed) {
    const unmergedPr = item.pr && !item.merged ? item.pr : null;
    const branchUrl = safeHttpsUrl(item.branch_url);
    wrap.appendChild(
      el(
        'section',
        { class: 'card closed-banner', role: 'status' },
        el(
          'div',
          { class: 'badge-row' },
          icon(item.closed.outcome === 'cancelled' ? 'close' : 'ok', 'icon icon-sm'),
          el('strong', { text: `Tarefa encerrada: ${closureOutcomeLabel(item) || 'Encerrada'}` }),
          item.closed.at ? el('span', { class: 'muted-text', text: formatDateTime(item.closed.at) }) : null,
        ),
        el('p', {
          class: 'muted-text',
          text: item.closed.pr_closed
            ? 'O PR aberto foi fechado sem mesclar. O código foi preservado.'
            : unmergedPr
              ? `O PR #${unmergedPr.number} permanece aberto (não foi fechado nem mesclado).`
              : 'Nenhuma alteração foi mesclada, publicada ou apagada.',
        }),
        unmergedPr ? externalLink(unmergedPr.url, `Abrir PR #${unmergedPr.number} no GitHub`) : null,
        !unmergedPr && branchUrl ? externalLink(branchUrl, 'Ver código preservado no GitHub') : null,
      ),
    );
  }

  // Clear owner merge notice when item is in pull-request, not blocked, and PR is open.
  if (awaitingMergeMsg) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-info awaiting-merge-note', role: 'status' },
        icon('pr', 'icon icon-sm'),
        el(
          'div',
          { class: 'awaiting-merge-body' },
          el('span', { text: awaitingMergeMsg }),
          externalLink(item.pr.url, `Abrir PR #${item.pr.number} no GitHub`),
        ),
      ),
    );
  }

  // Neutral notice when item is in staging and project has no deployment configured yet.
  if (stagingUnconfigured) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-info', role: 'status' },
        icon('info', 'icon icon-sm'),
        el('span', { text: STAGING_UNCONFIGURED_MESSAGE }),
      ),
    );
  }

  // Notice when the project is paused so the owner knows why no new run starts.
  if (isProjectPaused(item, state.projects?.data?.projects)) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn', role: 'status' },
        icon('clock', 'icon icon-sm'),
        el('span', { text: PROJECT_PAUSED_MESSAGE }),
      ),
    );
  }

  // 1. Problem panel right at the top when blocked or latest run failed (active failure only)
  if (showProblemPanel) {
    wrap.appendChild(
      renderProblemPanel({
        item,
        latestRun,
        trace: latestTrace,
        removed,
        needsHistory,
        canRetry,
        pending,
        actions,
        ui,
      }),
    );
  } else if (historicalNotice) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-info', role: 'status' },
        icon('info', 'icon icon-sm'),
        el('span', { text: historicalNotice }),
      ),
    );
  }

  const plan = item.plan && typeof item.plan === 'object' ? item.plan : null;
  const runtimeEnabled = Boolean(state.clis && state.clis.data && state.clis.data.enabled === true);
  const renderPartRun = (run) =>
    renderRunCard({
      item,
      run,
      latestRun: null,
      state,
      ui,
      actions,
      showProblemPanel: false,
      historicalFailure: false,
      panelReasonNorm: '',
    });

  if (plan) {
    const planNode = renderPlanSection({ item, plan, state, actions, ui, renderPartRun });
    if (planNode) wrap.appendChild(planNode);
    const turnsNode = renderLeadTurnsSection({ plan });
    if (turnsNode) wrap.appendChild(turnsNode);
  }

  const metricsNode = renderTaskMetrics(item.metrics);
  if (metricsNode) wrap.appendChild(metricsNode);

  // 2. Run history ("Execuções")
  const runs = Array.isArray(item.runs) ? item.runs : [];
  const panelReasonNorm = showProblemPanel ? normalizeErrorText(explainFailure({ item, run: latestRun }).why) : '';
  const runsSection = el(
    'section',
    { class: 'card', 'aria-labelledby': 'runs-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'runs-heading', class: 'section-title', text: 'Execuções' }),
      el('span', { class: 'muted-text', text: `${runs.length} ${runs.length === 1 ? 'registrada' : 'registradas'}` }),
    ),
  );

  if (runs.length === 0) {
    runsSection.appendChild(el('p', { class: 'muted-text', text: 'Nenhuma execução registrada para este item.' }));
  } else {
    const runList = el('div', { class: 'run-list' });
    for (const run of runs) {
      runList.appendChild(
        renderRunCard({
          item,
          run,
          latestRun,
          state,
          ui,
          actions,
          showProblemPanel,
          historicalFailure,
          panelReasonNorm,
        }),
      );
    }
    runsSection.appendChild(runList);
  }
  wrap.appendChild(runsSection);

  // 3. Critical: What the agent SAID vs what was PROVEN
  const claimSummary = latestRun && latestRun.summary ? shortenRunSummary(latestRun.summary) : null;
  const claimText = claimSummary && claimSummary.text ? claimSummary.text : NO_DATA;
  const claimMeta = latestRun
    ? `${roleLabel(latestRun.role)} · ${sanitizeSingleLine(agentText(latestRun))}`
    : 'Nenhuma execução registrada';

  const pr = item.pr;
  const proofClass = !pr
    ? ''
    : pr.checks === 'passing'
      ? 'vs-card-proof-good'
      : pr.checks === 'failing'
        ? 'vs-card-proof-crit'
        : 'vs-card-proof-warn';
  const proofIcon = !pr
    ? 'pr'
    : pr.checks === 'passing'
      ? 'ok'
      : pr.checks === 'failing'
        ? 'no'
        : 'clock';
  const proofHeadline = pr
    ? `${CHECK_LABELS[pr.checks] || NO_DATA}`
    : 'Sem PR aberto no GitHub';
  const proofReview = pr
    ? `Revisão: ${REVIEW_LABELS[pr.review] || NO_DATA}`
    : 'Ainda não há verificação automática vinculada.';

  const vsSection = el(
    'section',
    { 'aria-labelledby': 'vs-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'vs-heading', class: 'section-title', text: 'O que o agente disse × O que foi provado' }),
      el('span', { class: 'muted-text', text: 'Vale sempre a verificação do GitHub' }),
    ),
    el(
      'div',
      { class: 'vs-grid' },
      el(
        'div',
        { class: 'card vs-card vs-card-claim' },
        el('span', { class: 'badge', text: 'Declaração do agente (não verificada)' }),
        el('p', { class: 'vs-claim-text', text: claimText }),
        el('p', { class: 'muted-text', text: claimMeta }),
      ),
      el(
        'div',
        { class: `card vs-card ${proofClass}`.trim() },
        el('span', { class: 'badge badge-accent', text: 'Prova verificada no GitHub' }),
        el(
          'div',
          { class: 'vs-big' },
          icon(proofIcon, 'icon icon-sm'),
          el('span', { text: proofHeadline }),
        ),
        el('p', { class: 'muted-text', text: proofReview }),
        pr ? externalLink(pr.url, `Abrir PR #${pr.number} no GitHub`) : null,
      ),
    ),
  );

  if (hasClaimConflict(item)) {
    vsSection.appendChild(
      el(
        'div',
        { class: 'inline-note' },
        icon('alert', 'icon icon-sm'),
        el('span', {
          text: 'Divergência detectada: o agente publicou um resumo, mas os testes do GitHub estão falhando. A tarefa só avança com os testes verdes.',
        }),
      ),
    );
  }
  wrap.appendChild(vsSection);

  const conversationNode = renderConversationSection({
    item,
    plan,
    messages: Array.isArray(item.messages) ? item.messages : [],
    state,
    actions,
    runtimeEnabled,
    ui,
  });
  if (conversationNode) wrap.appendChild(conversationNode);

  // 4. Description (safe Markdown)
  const mdContainer = el('div', { class: 'markdown-body' });
  if (item.body_markdown && item.body_markdown.trim()) {
    mdContainer.appendChild(renderSafeMarkdown(sanitizeText(item.body_markdown)));
  } else {
    mdContainer.appendChild(el('p', { class: 'muted-text', text: NO_DATA }));
  }

  wrap.appendChild(
    el(
      'section',
      { class: 'card', 'aria-labelledby': 'desc-heading' },
      el('div', { class: 'section-head' }, el('h2', { id: 'desc-heading', class: 'section-title', text: 'Descrição' })),
      mdContainer,
    ),
  );

  // 5. Events timeline
  const events = Array.isArray(item.events) ? item.events : [];
  const eventsSection = el(
    'section',
    { class: 'card', 'aria-labelledby': 'events-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'events-heading', class: 'section-title', text: 'Linha do tempo de eventos' }),
      el('span', { class: 'muted-text', text: `${events.length} ${events.length === 1 ? 'evento' : 'eventos'}` }),
    ),
  );

  if (events.length === 0) {
    eventsSection.appendChild(el('p', { class: 'muted-text', text: 'Nenhum evento registrado.' }));
  } else {
    const tl = el('ol', { class: 'timeline' });
    for (const ev of events) {
      const kindLabel = EVENT_KIND_LABELS[ev.kind] || sanitizeSingleLine(formatNullable(ev.kind));
      tl.appendChild(
        el(
          'li',
          { class: 'timeline-item' },
          el('time', { class: 'timeline-time', dateTime: ev.at || '', text: formatDateTime(ev.at) }),
          el(
            'div',
            null,
            el('div', { class: 'badge-row' }, el('span', { class: 'badge', text: kindLabel })),
            el('p', { text: sanitizeText(eventText(ev)) }),
            ev.url ? externalLink(ev.url, 'Ver referência') : null,
          ),
        ),
      );
    }
    eventsSection.appendChild(tl);
  }
  wrap.appendChild(eventsSection);

  return wrap;
}
