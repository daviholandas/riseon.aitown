#!/usr/bin/env node
// Fast unit tests for formatting, URL sanitization, and safe Markdown rendering.

import test from 'node:test';
import assert from 'node:assert/strict';
import { pickActiveTask } from '../js/app/active-task.js';
import {
  NO_DATA,
  agentText,
  OWNER_ACTION_LABELS,
  STEP_KIND_LABELS,
  awaitingOwnerMergeMessage,
  buildRunReportText,
  eventText,
  explainFailure,
  findFailingStep,
  formatDurationMs,
  formatHours,
  formatInputTokensLine,
  formatInt,
  formatNullable,
  formatPercent,
  formatReviewFindings,
  guidanceForProblem,
  PROJECT_PAUSED_CHIP,
  PROJECT_PAUSED_MESSAGE,
  PROJECT_PAUSED_RESUME_NOTE,
  canFinishWithoutStaging,
  isAwaitingOwnerMerge,
  isClosed,
  isProjectPaused,
  isRemoved,
  isStagingUnconfigured,
  problemMeta,
  workStatusMeta,
  needsMoveConfirmation,
  notifyMeta,
  runCurrentActivity,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  shortReason,
  shortenRunSummary,
  summarizeTrace,
} from '../js/format.js';
import { renderSafeMarkdown } from '../js/markdown.js';
import { stageStepper } from '../js/ui.js';
import { renderMetricsView } from '../js/views/metrics.js';
import { renderHealthView } from '../js/views/health.js';
import { renderDetailView } from '../js/views/detail.js';
import { renderBoardView } from '../js/views/board.js';
import { renderOverviewView } from '../js/views/overview.js';
import { validateDraftChain } from '../js/views/agents.js';
import {
  MESSAGE_MODE_LABELS,
  MESSAGE_STATE_LABELS,
  PART_STATE_META,
  agentLabel,
  availableMessageModes,
  availableMessageReceivers,
  layoutPlanParts,
  orderPlanParts,
  partWaitLines,
  renderLeadTurnsSection,
  renderPlanSection,
  sumPartBudgets,
  waitReasonLabel,
} from '../js/views/orchestration.js';

test('safeHttpsUrl allows only valid https URLs', () => {
  assert.equal(safeHttpsUrl('https://github.com/octo-org/example/pull/1'), 'https://github.com/octo-org/example/pull/1');
  assert.equal(safeHttpsUrl('  https://example.com/a?b=1  '), 'https://example.com/a?b=1');
  assert.equal(safeHttpsUrl('http://example.com'), null);
  assert.equal(safeHttpsUrl('javascript:alert(1)'), null);
  assert.equal(safeHttpsUrl('JAVASCRIPT:alert(1)'), null);
  assert.equal(safeHttpsUrl('data:text/html,<script>alert(1)</script>'), null);
  assert.equal(safeHttpsUrl('vbscript:msgbox(1)'), null);
  assert.equal(safeHttpsUrl('//example.com/proto-relative'), null);
  assert.equal(safeHttpsUrl(''), null);
  assert.equal(safeHttpsUrl(null), null);
});

test('null values always render as "sem dados", never as 0', () => {
  assert.equal(formatNullable(null), NO_DATA);
  assert.equal(formatNullable(undefined), NO_DATA);
  assert.equal(formatNullable(''), NO_DATA);
  assert.equal(formatPercent(null), NO_DATA);
  assert.equal(formatHours(null), NO_DATA);
  assert.equal(formatInt(null), NO_DATA);
  assert.equal(formatInt(0), '0');
  assert.match(formatPercent(78.6), /78,6%/);
});

test('blocked detail shows safe reason, answer box, save status and closed details', () => {
  const run = {
    id: 'r1',
    role: 'engineer',
    state: 'failed',
    error: 'O Engineer relatou um impedimento.',
    blocked_reason: '1. <img onerror=alert(1)>',
    work_saved: true,
    risks: ['CI pendente'],
    tests_run: [{ command: 'test', passed: true, details: 'ok' }],
  };
  const item = {
    repo: 'octo-org/example',
    number: 12,
    title: 'Item',
    stage: 'in-progress',
    blocked: true,
    blocked_reason: run.blocked_reason,
    allowed_moves: [],
    run,
    runs: [run],
  };
  const state = { detail: { loading: false, data: item }, route: { repo: item.repo, number: item.number } };
  const view = withFakeDoc(() => renderDetailView(state, { navigate() {}, retryItem() {}, answerItem() {} }));
  const text = nodeText(view);
  assert.match(text, /O que falta de você/);
  assert.match(text, /<img onerror=alert\(1\)>/);
  assert.match(text, /Responder e continuar/);
  assert.match(text, /Trabalho salvo para a próxima execução\./);
  assert.match(text, /Riscos e testes relatados/);
  assert.match(text, /CI pendente/);
  assert.match(text, /Teste: test — passou/);
  assert.equal(collectNodes(view).filter((node) => node.tagName === 'textarea').length, 1);
  assert.equal(collectNodes(view).filter((node) => node.tagName === 'img').length, 0);
  const details = collectNodes(view).filter((node) => node.tagName === 'details' && node.className === 'problem-extra');
  assert.equal(details.length, 1);
  assert.equal(!('open' in details[0].attrs), true);
  const reasonIdx = text.indexOf('O que falta de você');
  const answerIdx = text.indexOf('Responder e continuar');
  const savedIdx = text.indexOf('Trabalho salvo para a próxima execução.');
  const extraIdx = text.indexOf('Riscos e testes relatados');
  assert.ok(reasonIdx < answerIdx && answerIdx < savedIdx && savedIdx < extraIdx, 'unexpected blocked panel order');
});

test('blocked detail shows both question and refusal reason when work was not saved', () => {
  const refusal = 'O trabalho altera arquivos protegidos e não foi publicado.';
  const run = {
    id: 'r2',
    role: 'engineer',
    state: 'failed',
    error: refusal,
    blocked_reason: '1. Qual opção você prefere?',
    work_saved: false,
  };
  const item = {
    repo: 'octo-org/example',
    number: 12,
    title: 'Item',
    stage: 'in-progress',
    blocked: true,
    blocked_reason: refusal,
    allowed_moves: [],
    run,
    runs: [run],
  };
  const state = { detail: { loading: false, data: item }, route: { repo: item.repo, number: item.number } };
  const view = withFakeDoc(() => renderDetailView(state, { navigate() {}, retryItem() {}, answerItem() {} }));
  const text = nodeText(view);
  assert.match(text, /Qual opção você prefere\?/);
  assert.match(text, /Trabalho não salvo: O trabalho altera arquivos protegidos/);
  assert.equal(collectNodes(view).filter((node) => node.tagName === 'textarea').length, 1);
  assert.equal(collectNodes(view).filter((node) => node.tagName === 'details' && node.className === 'problem-extra').length, 0);
});

test('needsMoveConfirmation flags work-releasing and sensitive moves', () => {
  assert.equal(needsMoveConfirmation({ sensitive: false }, 'ready'), true);
  assert.equal(needsMoveConfirmation({ sensitive: false }, 'in-progress'), true);
  assert.equal(needsMoveConfirmation({ sensitive: false }, 'refining'), true);
  assert.equal(needsMoveConfirmation({ sensitive: true }, 'backlog'), true);
  assert.equal(needsMoveConfirmation({ sensitive: false }, 'backlog'), false);
});

test('accept_history has its own owner action label', () => {
  assert.equal(OWNER_ACTION_LABELS.accept_history, 'Aceitar histórico');
  assert.equal(OWNER_ACTION_LABELS.unblock, 'Desbloquear');
});

test('isRemoved only trusts an explicit removed flag', () => {
  assert.equal(isRemoved({ removed: true }), true);
  assert.equal(isRemoved({ removed: false }), false);
  assert.equal(isRemoved({}), false);
  assert.equal(isRemoved(null), false);
});

test('eventText renders the raw ids the dispatcher sends in pt-BR', () => {
  assert.equal(eventText({ kind: 'moved', text: 'in-progress' }), 'Movido para Em desenvolvimento.');
  assert.equal(eventText({ kind: 'moved', text: 'pull-request' }), 'Movido para Pull request.');
  assert.equal(eventText({ kind: 'run_started', text: 'engineer' }), 'Engineer iniciou a execução.');
  assert.equal(eventText({ kind: 'run_finished', text: 'engineer · failed' }), 'Engineer: Falhou.');
  assert.equal(eventText({ kind: 'comment', text: 'Item bloqueado.' }), 'Item bloqueado.');
  assert.equal(eventText({ kind: 'run_finished', text: 'unknown · weird' }), 'unknown · weird');
  assert.equal(eventText({ kind: 'comment', text: '' }), NO_DATA);
  assert.equal(eventText(null), NO_DATA);
});

// Minimal fake DOM to test renderSafeMarkdown in Node without external libs
function makeFakeDoc() {
  class FakeNode {
    constructor(tag) {
      this.tagName = tag;
      this.children = [];
      this.className = '';
      this.textContent = '';
      this.href = '';
      this.target = '';
      this.rel = '';
    }
    appendChild(child) {
      this.children.push(child);
      return child;
    }
    append(...children) {
      for (const ch of children) this.children.push(ch);
    }
  }
  return {
    createDocumentFragment: () => new FakeNode('#fragment'),
    createElement: (tag) => new FakeNode(tag),
    createTextNode: (text) => {
      const n = new FakeNode('#text');
      n.textContent = text;
      return n;
    },
  };
}

function collectNodes(node, out = []) {
  out.push(node);
  for (const ch of node.children) collectNodes(ch, out);
  return out;
}

test('renderSafeMarkdown blocks raw HTML and non-https links', () => {
  const doc = makeFakeDoc();
  const md = [
    '# Heading <script>alert(1)</script>',
    '- [bad js](javascript:alert(1))',
    '- [bad http](http://example.com)',
    '- [good https](https://example.com/ok)',
    '<img src=x onerror=alert(1)>',
  ].join('\n');

  const frag = renderSafeMarkdown(md, doc);
  const all = collectNodes(frag);

  assert.equal(all.some((n) => n.tagName === 'script' || n.tagName === 'img'), false);
  const anchors = all.filter((n) => n.tagName === 'a');
  assert.equal(anchors.length, 1);
  assert.equal(anchors[0].href, 'https://example.com/ok');
  assert.equal(anchors[0].rel, 'noopener noreferrer');
  assert.equal(anchors[0].target, '_blank');

  const blocked = all.filter((n) => n.className === 'md-blocked-link');
  assert.equal(blocked.length, 2);
});

function makeViewDoc() {
  class FakeNode {
    constructor(tag) {
      this.tagName = tag;
      this.children = [];
      this.className = '';
      this.textContent = '';
      this.attrs = {};
      this.dataset = {};
    }
    setAttribute(k, v) { this.attrs[k] = v; }
    addEventListener() {}
    appendChild(child) {
      this.children.push(child);
      return child;
    }
    append(...children) {
      for (const ch of children) this.children.push(ch);
    }
  }
  return {
    createDocumentFragment: () => new FakeNode('#fragment'),
    createElement: (tag) => new FakeNode(tag),
    createElementNS: (_ns, tag) => new FakeNode(tag),
    createTextNode: (text) => {
      const n = new FakeNode('#text');
      n.textContent = text;
      return n;
    },
  };
}

function nodeText(node) {
  return (node.textContent || '') + node.children.map(nodeText).join('');
}

function withFakeDoc(fn) {
  const prev = globalThis.document;
  globalThis.document = makeViewDoc();
  try {
    return fn();
  } finally {
    if (prev === undefined) delete globalThis.document;
    else globalThis.document = prev;
  }
}

test('renderMetricsView distinguishes online, offline, and unknown node.up states', () => {
  const state = {
    metrics: {
      loading: false,
      error: null,
      data: {
        window_days: 30,
        operations: {},
        nodes: [
          { name: 'node-up', up: true },
          { name: 'node-down', up: false },
          { name: 'node-null', up: null },
          { name: 'node-undef' },
        ],
      },
    },
  };
  const root = withFakeDoc(() => renderMetricsView(state, { loadMetrics() {} }));
  const cards = collectNodes(root).filter((n) => n.tagName === 'article');
  assert.equal(cards.length, 4);

  const badgeOf = (card) => collectNodes(card).find((n) => n.className.startsWith('badge'));
  assert.equal(badgeOf(cards[0]).className, 'badge badge-good');
  assert.match(nodeText(badgeOf(cards[0])), /Online/);
  assert.equal(badgeOf(cards[1]).className, 'badge badge-crit');
  assert.match(nodeText(badgeOf(cards[1])), /Fora do ar/);
  assert.equal(badgeOf(cards[2]).className, 'badge');
  assert.equal(nodeText(badgeOf(cards[2])), NO_DATA);
  assert.equal(badgeOf(cards[3]).className, 'badge');
  assert.equal(nodeText(badgeOf(cards[3])), NO_DATA);
});

test('renderDetailView uses latest run fallback and enables retry on stopped and stop on queued', () => {
  const render = (item) =>
    withFakeDoc(() =>
      renderDetailView(
        { detail: { loading: false, error: null, data: item }, route: { repo: item.repo, number: item.number } },
        { navigate() {}, openItem() {}, moveItem() {}, acceptHistory() {}, retryItem() {}, stopItem() {} },
      ),
    );
  const buttons = (root) => collectNodes(root).filter((n) => n.tagName === 'button').map((b) => nodeText(b));
  const base = { repo: 'octo-org/example', number: 42, title: 'Fix', stage: 'in-progress', blocked: false, allowed_moves: [] };

  const stoppedRoot = render({
    ...base,
    runs: [
      { id: '1', role: 'engineer', attempt: 1, state: 'failed', summary: 'old summary' },
      { id: '2', role: 'engineer', attempt: 2, state: 'stopped', summary: 'latest summary' },
    ],
  });
  const claim = collectNodes(stoppedRoot).find((n) => n.className.includes('vs-card-claim'));
  assert.match(nodeText(claim), /latest summary/);
  assert.equal(buttons(stoppedRoot).some((t) => t.includes('Tentar novamente')), true);
  assert.equal(buttons(stoppedRoot).some((t) => t.includes('Parar execução')), false);

  const queuedRoot = render({
    ...base,
    runs: [
      { id: '1', role: 'engineer', attempt: 1, state: 'failed', summary: 'old' },
      { id: '2', role: 'engineer', attempt: 2, state: 'queued', summary: 'queued summary' },
    ],
  });
  assert.equal(buttons(queuedRoot).some((t) => t.includes('Parar execução')), true);
  assert.equal(buttons(queuedRoot).some((t) => t.includes('Tentar novamente')), false);

  const removedRoot = render({
    ...base,
    removed: true,
    runs: [{ id: '1', role: 'engineer', attempt: 1, state: 'stopped', summary: 'stopped' }],
  });
  assert.equal(buttons(removedRoot).some((t) => t.includes('Tentar novamente')), false);
  assert.equal(buttons(removedRoot).some((t) => t.includes('Parar execução')), false);
});

test('sanitizeText neutralizes ANSI escapes, OSC hyperlinks, bidi overrides, and control chars', () => {
  const hostile =
    'ok \x1b[31mred\x1b[0m \x1b]8;;javascript:alert(1)\x07link\x1b]8;;\x07 ' +
    '\u202eGNIRUOS\u2066 \u200e\u200f \x00\x07\x0b\x7f line1\r\nline2\tcol';
  const cleaned = sanitizeText(hostile);
  assert.equal(/\x1b|\x00|\x07|\x0b|\x7f/.test(cleaned), false);
  assert.equal(/[\u202a-\u202e\u2066-\u2069\u200e\u200f]/.test(cleaned), false);
  assert.match(cleaned, /ok red link/);
  assert.match(cleaned, /line1\nline2\tcol/);
  assert.equal(cleaned.includes('javascript:'), false);

  const single = sanitizeSingleLine('a\nb\tc   d\u202e', 10);
  assert.equal(single, 'a b c d');
  assert.equal(sanitizeSingleLine('1234567890abcdef', 8), '1234567…');
});

test('formatDurationMs formats ms, seconds, minutes, and hours in pt-BR', () => {
  assert.equal(formatDurationMs(null), NO_DATA);
  assert.equal(formatDurationMs(280), '280 ms');
  assert.equal(formatDurationMs(1840), '1,8 s');
  assert.equal(formatDurationMs(125000), '2 min 5 s');
  assert.equal(formatDurationMs(120000), '2 min');
  assert.equal(formatDurationMs(3720000), '1 h 2 min');
});

test('summarizeTrace and findFailingStep compute counts and failing step accurately', () => {
  const trace = {
    available: true,
    live: false,
    steps: [
      { seq: 1, kind: 'phase', status: 'ok', title: 'Enviado' },
      { seq: 2, kind: 'model', status: 'ok', provider: 'anthropic', model: 'claude-sonnet', input_tokens: 1000, output_tokens: 200 },
      { seq: 3, kind: 'provider_switch', status: 'info', provider: 'minimax', model: 'minimax-m2', output: 'HTTP 429' },
      { seq: 4, kind: 'tool', status: 'ok', command: 'ls', exit_code: 0 },
      { seq: 5, kind: 'tool', status: 'failed', command: 'npm test', exit_code: 2 },
      { seq: 6, kind: 'error', status: 'failed', title: 'Falhou', output: 'exit 2' },
    ],
  };
  const summary = summarizeTrace(trace, { provider: 'anthropic', model: 'claude-sonnet', input_tokens: 500, output_tokens: 100 });
  assert.equal(summary.commands, 2);
  assert.equal(summary.failedCommands, 1);
  assert.equal(summary.switches, 1);
  assert.equal(summary.errors, 1);
  assert.equal(summary.activeProvider, 'minimax');
  assert.equal(summary.activeModel, 'minimax-m2');
  assert.equal(summary.totalTokens, 1200);
  assert.equal(findFailingStep(trace).seq, 6);
});

test('buildRunReportText produces clean plain text with problems and failed steps', () => {
  const report = buildRunReportText({
    item: { repo: 'octo-org/example', number: 401, title: 'Filtro \x1b[31mCSV\x1b[0m', blocked_reason: 'Formato inválido.' },
    run: {
      id: 'run-401-1',
      role: 'lead',
      state: 'failed',
      provider: 'anthropic',
      model: 'claude-sonnet',
      started_at: '2026-12-29T20:00:00Z',
      finished_at: '2026-12-29T20:03:00Z',
      input_tokens: 100,
      output_tokens: 50,
      retry_at: '2026-12-29T22:00:00Z',
      problems: [{ field: 'acceptance_criteria[0]', problem: 'tem 535 caracteres; o máximo é 500' }],
    },
    trace: {
      available: true,
      steps: [
        { seq: 3, at: '2026-12-29T20:02:00Z', kind: 'tool', status: 'failed', title: 'Validar', command: 'check \u202e', exit_code: 2, output: 'erro\x1b[31m!' },
      ],
    },
  });
  assert.match(report, /run-401-1/);
  assert.match(report, /Lead/);
  assert.match(report, /anthropic \/ claude-sonnet/);
  assert.match(report, /acceptance_criteria\[0\]: tem 535 caracteres/);
  assert.match(report, /exit 2/);
  assert.equal(/\x1b|\u202e/.test(report), false);
});

test('renderDetailView problem panel shows problems, avoids duplicate error text, and handles old runs & endpoint errors', () => {
  const noop = { navigate() {}, openItem() {}, moveItem() {}, acceptHistory() {}, retryItem() {}, stopItem() {} };
  const reason = 'A resposta violou o contrato.';
  const item = {
    repo: 'octo-org/example',
    number: 401,
    title: 'Exportar CSV',
    stage: 'refining',
    blocked: true,
    blocked_reason: reason,
    allowed_moves: [],
    runs: [
      {
        id: 'run-401-1',
        role: 'lead',
        state: 'failed',
        provider: 'anthropic',
        model: 'claude-sonnet',
        attempt: 1,
        error: reason,
        retry_at: '2026-12-29T22:00:00Z',
        problems: [{ field: 'summary', problem: 'está vazio' }],
      },
    ],
  };

  // Old run (available: false)
  const oldRoot = withFakeDoc(() =>
    renderDetailView(
      {
        detail: { loading: false, error: null, data: item },
        route: { repo: item.repo, number: item.number },
        runTraces: { 'octo-org/example#401:run-401-1': { loading: false, error: null, data: { available: false, steps: [] } } },
        detailUi: { expandedRuns: new Set(['run-401-1']), expandedSteps: new Set(), runFilters: {}, diagnosticsOpen: new Set() },
      },
      noop,
    ),
  );
  const fullText = nodeText(oldRoot);
  assert.match(fullText, /summary/);
  assert.match(fullText, /está vazio/);
  assert.match(fullText, /Esta execução é anterior ao histórico detalhado\./);
  // Reason must appear once in the problem panel, not repeated in header and run card.
  const occurrences = fullText.split(reason).length - 1;
  assert.equal(occurrences, 1, `Expected reason once, found ${occurrences}`);

  // Endpoint error
  const errRoot = withFakeDoc(() =>
    renderDetailView(
      {
        detail: { loading: false, error: null, data: item },
        route: { repo: item.repo, number: item.number },
        runTraces: { 'octo-org/example#401:run-401-1': { loading: false, error: 'Erro 502 no histórico.', data: null } },
        detailUi: { expandedRuns: new Set(['run-401-1']), expandedSteps: new Set(), runFilters: {}, diagnosticsOpen: new Set() },
      },
      noop,
    ),
  );
  assert.match(nodeText(errRoot), /Erro 502 no histórico\./);
  assert.match(nodeText(errRoot), /Exportar CSV/);
});

test('shortReason and board card show blocked reason fallback when blocked_reason is missing', () => {
  assert.equal(shortReason({ blocked: false, blocked_reason: 'x' }), null);
  assert.equal(shortReason({ blocked: true, blocked_reason: '', run: { error: 'Timeout \x1b[31m60m\x1b[0m' } }), 'Timeout 60m');
  assert.equal(shortReason({ blocked: true, blocked_reason: null, run: null }), 'Motivo não informado');

  const boardRoot = withFakeDoc(() =>
    renderBoardView(
      {
        board: {
          loading: false,
          error: null,
          data: {
            items: [
              {
                repo: 'octo-org/example',
                number: 77,
                title: 'Item bloqueado',
                stage: 'in-progress',
                blocked: true,
                blocked_reason: null,
                run: { role: 'engineer', state: 'failed', error: 'Cota esgotada' },
                allowed_moves: [],
              },
            ],
          },
        },
        projects: { data: null },
        filters: { repo: 'all', type: 'all', priority: 'all' },
        activeMobileStage: 'backlog',
      },
      { resetFilters() {}, setFilter() {}, flushPendingRender() {}, openItem() {}, moveItem() {}, openCreateModal() {} },
    ),
  );
  assert.match(nodeText(boardRoot), /Bloqueio: Cota esgotada/);
});

test('summarizeTrace does not let Enviado ao Hermes hide the agent current step', () => {
  const withRunningTool = summarizeTrace(
    {
      available: true,
      steps: [
        { seq: 1, at: '2026-12-30T10:00:00Z', kind: 'phase', status: 'running', title: 'Enviado ao Hermes' },
        { seq: 2, at: '2026-12-30T09:59:59Z', kind: 'tool', status: 'running', title: 'Comando no terminal', tool: 'terminal', command: 'go test ./...' },
      ],
    },
    { id: 'r1', state: 'running' },
  );
  assert.equal(withRunningTool.currentStep.title, 'Comando no terminal');

  const withCompletedTool = summarizeTrace(
    {
      available: true,
      steps: [
        { seq: 1, at: '2026-12-30T10:00:00Z', kind: 'tool', status: 'ok', title: 'Comando no terminal', tool: 'terminal', command: 'git status' },
        { seq: 2, at: '2026-12-30T10:00:01Z', kind: 'phase', status: 'running', title: 'Enviado ao Hermes' },
      ],
    },
    { id: 'r2', state: 'running' },
  );
  assert.equal(withCompletedTool.currentStep.title, 'Comando no terminal');

  const onlySent = summarizeTrace(
    {
      available: true,
      steps: [
        { seq: 1, at: '2026-12-30T10:00:00Z', kind: 'phase', status: 'running', title: 'Enviado ao Hermes' },
      ],
    },
    { id: 'r3', state: 'running' },
  );
  assert.equal(onlySent.currentStep.title, 'Enviado ao Hermes');

  const validating = summarizeTrace(
    {
      available: true,
      steps: [
        { seq: 1, at: '2026-12-30T10:00:00Z', kind: 'tool', status: 'ok', title: 'Comando no terminal' },
        { seq: 2, at: '2026-12-30T10:00:05Z', kind: 'phase', status: 'running', title: 'Validando resposta' },
      ],
    },
    { id: 'r4', state: 'running' },
  );
  assert.equal(validating.currentStep.title, 'Validando resposta');
});

test('validateDraftChain enforces role policy, Kilo allowlist, Z.AI prefix, and duplicates', () => {
  const reviewer = {
    role: 'reviewer',
    label: 'Reviewer',
    allowed_providers: ['zai', 'kilo'],
  };
  const owners = ['xiaomi', 'qwen', 'moonshotai', 'google', 'deepseek'];
  assert.equal(validateDraftChain(reviewer, [
    { provider: 'zai', model: 'glm-5.4' },
    { provider: 'kilo', model: 'qwen/qwen3.8-flash' },
  ], owners), '');
  assert.match(validateDraftChain(reviewer, [{ provider: 'openai-codex', model: 'gpt-6.2-sol' }], owners), /não é permitido/);
  assert.match(validateDraftChain(reviewer, [{ provider: 'kilo', model: 'openai/gpt-5' }], owners), /xiaomi/);
  assert.match(validateDraftChain(reviewer, [{ provider: 'zai', model: 'other-1' }], owners), /glm-/);
  assert.match(validateDraftChain(reviewer, [
    { provider: 'zai', model: 'glm-5.4' },
    { provider: 'zai', model: 'GLM-5.4' },
  ], owners), /repetidos/);
  assert.match(validateDraftChain(reviewer, [], owners), /1 e 4/);
});

test('explainFailure maps every known dispatcher reason in pt-BR and falls back for unknown reasons', () => {
  const knownReasons = [
    'O dono precisa aprovar o conteúdo atual da issue.',
    'A branch ou o PR da fábrica mudou fora do despachante.',
    'A execução tentou devolver arquivos protegidos ou um repositório inseguro.',
    'A execução falhou no Hermes.',
    'A execução foi parada.',
    'O diff toca caminhos sensíveis. O dono precisa aprovar.',
    'Foram usadas as três voltas de CI ou revisão.',
    'O histórico de labels desta issue não pôde ser determinado; o dono precisa aceitar o histórico.',
    'O agente pediu entrada humana; o despachante só executa tarefas autônomas.',
    'A execução falhou na infraestrutura da factory ou foi recusada pelo launcher.',
    'A execução foi interrompida.',
    'O contexto da tarefa excede 120 KiB. Reduza o texto da issue para tentar novamente.',
    'A issue tem mais de 1.000 edições (limite de 10 páginas do histórico) e não pode ser verificada automaticamente. Abra uma nova issue para continuar.',
    'O checkout preservado do Engineer não pôde ser verificado para a correção automática.',
    'O PR foi fechado sem merge.',
    'O PR foi mesclado durante a revisão.',
    'A execução excedeu a reserva de tokens (limite run_token_reserve na configuração).',
    'O Hermes informou um provedor ou modelo inesperado.',
    'O Lead devolveu uma especificação inválida ou a issue mudou.',
    'A especificação excede o limite de tamanho.',
    'O Engineer relatou um impedimento.',
    'O Engineer devolveu uma árvore sem alterações.',
    'A política de caminhos sensíveis da branch padrão está indisponível ou inválida.',
    'A revisão não usou um provedor independente no head esperado.',
    'Limite de execuções deste item atingido.',
    'A resposta do Lead foi recusada: summary campo obrigatório ausente.',
    'Outro ator (bob) aliviou o controle desta issue. O dono precisa revisar.',
    'Claude atingiu a cota ou o limite de uso. Confira a assinatura e tente novamente após a renovação ou escolha outro provedor.',
    'Codex precisa de um login válido. Renove o login desse provedor no Hermes e tente novamente.',
    'MiniMax está indisponível. Aguarde o serviço voltar ou escolha outro provedor antes de tentar novamente.',
    'Z.AI não reconheceu o modelo. Confira o modelo configurado para o papel e tente novamente.',
    'O Hermes terminou sem confirmar o resultado ou o consumo. Tente novamente e, se persistir, peça ao operador para verificar os logs locais.',
    'A execução ultrapassou o limite de memória do ambiente de trabalho mesmo depois de recriá-lo duas vezes. Rode testes e builds com menos paralelismo e tente novamente.',
  ];
  for (const reason of knownReasons) {
    const out = explainFailure({ run: { role: 'engineer', state: 'failed', error: reason } });
    assert.equal(out.known, true, `Reason not mapped: ${reason}`);
    assert.ok(out.what.length > 0 && out.why.length > 0 && out.next.length > 0, `Incomplete mapping for: ${reason}`);
  }
  const unknown = explainFailure({ run: { role: 'engineer', state: 'failed', error: 'Erro completamente inédito 999' } });
  assert.equal(unknown.known, false);
  assert.equal(unknown.why, 'Erro completamente inédito 999');
  assert.match(unknown.next, /Ver detalhes técnicos/);
});

test('formatReviewFindings, shortenRunSummary, runCurrentActivity, and closed default details', () => {
  assert.equal(formatReviewFindings({ decision: 'approved', findings: {} }), '0 achados');
  assert.equal(
    formatReviewFindings({ decision: 'changes_requested', findings: { low: 2, critical: 1, high: 1, medium: 1 } }),
    '1 crítico · 1 alto · 1 médio · 2 baixos',
  );

  const long = 'A'.repeat(260);
  const short = shortenRunSummary(long);
  assert.equal(short.truncated, true);
  assert.ok(short.text.endsWith('…') && short.text.length <= 220);
  assert.equal(short.full, long);

  assert.equal(runCurrentActivity({ state: 'running', activity: 'Preparando checkout' }), 'Preparando checkout');
  assert.equal(runCurrentActivity({ state: 'queued' }), 'Na fila para execução');
  assert.equal(
    runCurrentActivity(
      { state: 'running', activity: 'Enviado ao Hermes' },
      { available: true, steps: [{ seq: 1, kind: 'tool', status: 'running', title: 'Rodando testes' }] },
    ),
    'Rodando testes',
  );

  const item = {
    repo: 'octo-org/example',
    number: 99,
    title: 'Teste resumo',
    stage: 'review',
    blocked: false,
    allowed_moves: [],
    runs: [
      {
        id: 'r-old-fail',
        role: 'engineer',
        state: 'failed',
        provider: 'minimax',
        model: 'minimax-m2',
        attempt: 1,
        started_at: '2026-12-30T09:50:00Z',
        finished_at: '2026-12-30T09:55:00Z',
        error: 'O Engineer devolveu uma árvore sem alterações.',
      },
      {
        id: 'r-rev',
        role: 'reviewer',
        state: 'succeeded',
        provider: 'zai',
        model: 'glm-4.7',
        attempt: 1,
        started_at: '2026-12-30T10:00:00Z',
        finished_at: '2026-12-30T10:02:00Z',
        summary: long,
        review: { decision: 'changes_requested', findings: { critical: 1, medium: 2 } },
      },
    ],
  };
  const root = withFakeDoc(() =>
    renderDetailView(
      { detail: { loading: false, error: null, data: item }, route: { repo: item.repo, number: item.number } },
      { navigate() {}, openItem() {}, moveItem() {}, acceptHistory() {}, retryItem() {}, stopItem() {} },
    ),
  );
  const details = collectNodes(root).filter((n) => n.tagName === 'details');
  assert.equal(details.length, 2);
  assert.equal(details.every((d) => !('open' in d.attrs)), true, 'All details must be closed by default');
  const txt = nodeText(root);
  assert.match(txt, /Ver detalhes técnicos/);
  assert.match(txt, /Ajustes pedidos/);
  assert.match(txt, /1 crítico · 2 médios/);
  assert.match(txt, /O Engineer devolveu uma árvore sem alterações\./);
  assert.match(txt, /especificação ficou vaga/);
  // Heavy step timeline must not be rendered while closed.
  assert.equal(collectNodes(root).some((n) => n.className === 'run-details-meta'), false);
});

test('stageStepper and detail view handle failed Reviewer in staging, failed Reviewer in review, and block without run', () => {
  const noop = { navigate() {}, openItem() {}, moveItem() {}, acceptHistory() {}, retryItem() {}, stopItem() {} };

  // 1. Failed Reviewer + item already in staging (merged): warning on Code review, normal now on Homologação, neutral notice, no retry/panel
  const mergedItem = {
    repo: 'octo-org/example',
    number: 501,
    title: 'Feature já mergeada',
    stage: 'staging',
    blocked: false,
    allowed_moves: [],
    run: { id: 'r-rev', role: 'reviewer', state: 'failed', attempt: 1, error: 'A execução excedeu a reserva de tokens.' },
    runs: [{ id: 'r-rev', role: 'reviewer', state: 'failed', attempt: 1, error: 'A execução excedeu a reserva de tokens.' }],
  };
  const mergedStepper = withFakeDoc(() => stageStepper(mergedItem));
  const mergedSteps = collectNodes(mergedStepper).filter((n) => n.attrs && n.attrs.role === 'listitem');
  const findStep = (steps, label) => steps.find((s) => (s.attrs['aria-label'] || '').startsWith(`${label}:`));
  assert.equal(findStep(mergedSteps, 'Code review').className, 'step step-warn');
  assert.match(findStep(mergedSteps, 'Code review').attrs['aria-label'], /falha na última execução/);
  assert.equal(findStep(mergedSteps, 'Homologação').className, 'step step-now');
  assert.match(findStep(mergedSteps, 'Homologação').attrs['aria-label'], /em andamento/);

  const mergedDetail = withFakeDoc(() =>
    renderDetailView({ detail: { loading: false, error: null, data: mergedItem }, route: { repo: mergedItem.repo, number: mergedItem.number } }, noop),
  );
  const mergedText = nodeText(mergedDetail);
  assert.match(mergedText, /A última revisão não foi concluída\. O PR já foi aprovado e mergeado\./);
  assert.equal(mergedText.includes('Execução do Reviewer falhou'), false);
  assert.equal(collectNodes(mergedDetail).some((n) => n.tagName === 'button' && nodeText(n).includes('Tentar novamente')), false);

  // 2. Failed Reviewer + item still in review: red mark on Code review, problem panel shown
  const reviewItem = { ...mergedItem, number: 502, stage: 'review' };
  const reviewStepper = withFakeDoc(() => stageStepper(reviewItem));
  const reviewSteps = collectNodes(reviewStepper).filter((n) => n.attrs && n.attrs.role === 'listitem');
  assert.equal(findStep(reviewSteps, 'Code review').className, 'step step-bad');
  assert.match(findStep(reviewSteps, 'Code review').attrs['aria-label'], /com falha/);
  const reviewDetail = withFakeDoc(() =>
    renderDetailView({ detail: { loading: false, error: null, data: reviewItem }, route: { repo: reviewItem.repo, number: reviewItem.number } }, noop),
  );
  assert.match(nodeText(reviewDetail), /Execução do Reviewer falhou/);

  // 3. Block without a run: red mark stays on the current stage
  const blockedNoRun = {
    repo: 'octo-org/example',
    number: 503,
    title: 'Bloqueio manual',
    stage: 'in-progress',
    blocked: true,
    blocked_reason: 'O dono precisa aprovar o conteúdo atual da issue.',
    allowed_moves: [],
    runs: [],
  };
  const blockedStepper = withFakeDoc(() => stageStepper(blockedNoRun));
  const blockedSteps = collectNodes(blockedStepper).filter((n) => n.attrs && n.attrs.role === 'listitem');
  assert.equal(findStep(blockedSteps, 'Em desenvolvimento').className, 'step step-bad');
});

test('guidanceForProblem gives token limit advice even when the trace contains a failed command', () => {
  const traceWithFailedCmd = {
    available: true,
    steps: [{ seq: 1, kind: 'tool', status: 'failed', command: 'npm test', exit_code: 1 }],
  };
  const advice = guidanceForProblem({
    item: { blocked: true },
    run: { role: 'reviewer', state: 'failed', error: 'A execução excedeu a reserva de tokens (limite run_token_reserve na configuração).' },
    trace: traceWithFailedCmd,
  });
  assert.match(advice, /tokens/i);
  assert.equal(/um comando falhou/i.test(advice), false);

  const unknownAdvice = guidanceForProblem({
    item: { blocked: true },
    run: { role: 'engineer', state: 'failed', error: 'Motivo desconhecido xyz.' },
    trace: traceWithFailedCmd,
  });
  assert.equal(/um comando falhou/i.test(unknownAdvice), false);

  const cmdAdvice = guidanceForProblem({
    item: { blocked: true },
    run: { role: 'engineer', state: 'failed', error: 'Os testes falharam com exit code 2.' },
    trace: traceWithFailedCmd,
  });
  assert.match(cmdAdvice, /um comando falhou/i);
});

test('stageStepper includes done and staging shows neutral waiting notice when deploy is unconfigured', () => {
  const noop = { navigate() {}, openItem() {}, moveItem() {}, acceptHistory() {}, retryItem() {}, stopItem() {} };
  const findStep = (steps, label) => steps.find((s) => (s.attrs['aria-label'] || '').startsWith(`${label}:`));

  // Stepper always includes Homologação and Concluído.
  const doneStepper = withFakeDoc(() => stageStepper({ repo: 'octo-org/example', number: 601, stage: 'done', blocked: false, runs: [] }));
  const doneSteps = collectNodes(doneStepper).filter((n) => n.attrs && n.attrs.role === 'listitem');
  assert.ok(findStep(doneSteps, 'Homologação'));
  assert.equal(findStep(doneSteps, 'Concluído').className, 'step step-done');

  const projects = [
    { repo: 'octo-org/example', deploy_configured: true },
    { repo: 'octo-org/billing-api', deploy_configured: false },
  ];
  const unconfItem = {
    repo: 'octo-org/billing-api',
    number: 602,
    title: 'Novo webhook',
    stage: 'staging',
    blocked: false,
    allowed_moves: [],
    runs: [],
  };
  const confItem = { ...unconfItem, repo: 'octo-org/example', number: 603 };

  assert.equal(isStagingUnconfigured(unconfItem, projects), true);
  assert.equal(isStagingUnconfigured(confItem, projects), false);
  assert.equal(isStagingUnconfigured({ ...unconfItem, stage: 'review' }, projects), false);

  const detailUnconf = withFakeDoc(() =>
    renderDetailView({ detail: { loading: false, error: null, data: unconfItem }, projects: { data: { projects } }, route: { repo: unconfItem.repo, number: unconfItem.number } }, noop),
  );
  assert.match(nodeText(detailUnconf), /ainda não tem ambiente de homologação configurado, e nada será publicado\./);
  assert.equal(collectNodes(detailUnconf).some((n) => n.className.includes('problem-panel')), false);

  const detailConf = withFakeDoc(() =>
    renderDetailView({ detail: { loading: false, error: null, data: confItem }, projects: { data: { projects } }, route: { repo: confItem.repo, number: confItem.number } }, noop),
  );
  assert.equal(nodeText(detailConf).includes('ainda não tem ambiente de homologação configurado'), false);

  const boardRoot = withFakeDoc(() =>
    renderBoardView(
      {
        board: { loading: false, error: null, data: { items: [unconfItem, confItem] } },
        projects: { data: { projects } },
        filters: { repo: 'all', type: 'all', priority: 'all' },
        activeMobileStage: 'staging',
      },
      { resetFilters() {}, setFilter() {}, flushPendingRender() {}, openItem() {}, moveItem() {}, openCreateModal() {} },
    ),
  );
  const cards = collectNodes(boardRoot).filter((n) => n.tagName === 'article');
  assert.equal(nodeText(cards[0]).includes('Homologação não configurada'), true);
  assert.equal(nodeText(cards[1]).includes('Homologação não configurada'), false);
});

test('renderBoardView shows Pull request column between Code review and Homologação', () => {
  const boardRoot = withFakeDoc(() =>
    renderBoardView(
      {
        board: {
          loading: false,
          error: null,
          data: {
            items: [
              {
                repo: 'octo-org/example',
                number: 88,
                title: 'PR aguardando dono',
                stage: 'pull-request',
                blocked: false,
                allowed_moves: [],
              },
            ],
          },
        },
        projects: { data: null },
        filters: { repo: 'all', type: 'all', priority: 'all' },
        activeMobileStage: 'backlog',
      },
      { resetFilters() {}, setFilter() {}, flushPendingRender() {}, openItem() {}, moveItem() {}, openCreateModal() {} },
    ),
  );
  const cols = collectNodes(boardRoot).filter((n) => n.className === 'kanban-col');
  const stageIds = cols.map((c) => c.dataset.stage);
  assert.deepEqual(stageIds, [
    'backlog',
    'refining',
    'ready',
    'in-progress',
    'review',
    'pull-request',
    'staging',
    'done',
  ]);
  const prCol = cols.find((c) => c.dataset.stage === 'pull-request');
  assert.match(nodeText(prCol), /Pull request/);
  assert.match(nodeText(prCol), /PR aguardando dono/);
});

test('seven-step stepper order and failed Reviewer in pull-request vs staging', () => {
  const noop = { navigate() {}, openItem() {}, moveItem() {}, acceptHistory() {}, retryItem() {}, stopItem() {} };
  const findStep = (steps, label) => steps.find((s) => (s.attrs['aria-label'] || '').startsWith(`${label}:`));

  const prItem = {
    repo: 'octo-org/billing-api',
    number: 53,
    title: 'PR aguardando merge',
    stage: 'pull-request',
    blocked: false,
    allowed_moves: [],
    run: { id: 'r-rev-pr', role: 'reviewer', state: 'failed', attempt: 1, error: 'A execução falhou no Hermes.' },
    runs: [{ id: 'r-rev-pr', role: 'reviewer', state: 'failed', attempt: 1, error: 'A execução falhou no Hermes.' }],
  };
  const prStepper = withFakeDoc(() => stageStepper(prItem));
  const prSteps = collectNodes(prStepper).filter((n) => n.attrs && n.attrs.role === 'listitem');
  const labels = prSteps.map((s) => s.attrs['aria-label'].split(':')[0]);
  assert.deepEqual(labels, [
    'Refinamento',
    'Pronto',
    'Em desenvolvimento',
    'Code review',
    'Pull request',
    'Homologação',
    'Concluído',
  ]);
  assert.equal(findStep(prSteps, 'Code review').className, 'step step-warn');
  assert.equal(findStep(prSteps, 'Pull request').className, 'step step-now');

  const prDetail = withFakeDoc(() =>
    renderDetailView({ detail: { loading: false, error: null, data: prItem }, route: { repo: prItem.repo, number: prItem.number } }, noop),
  );
  const prText = nodeText(prDetail);
  assert.match(prText, /A última revisão não foi concluída, mas o item já avançou para Pull request\./);
  assert.equal(/mergeado/i.test(prText), false, 'pull-request notice must not claim the PR was merged');
  assert.equal(prText.includes('Execução do Reviewer falhou'), false);
  assert.equal(collectNodes(prDetail).some((n) => n.tagName === 'button' && nodeText(n).includes('Tentar novamente')), false);

  const stagingItem = { ...prItem, number: 54, stage: 'staging' };
  const stagingDetail = withFakeDoc(() =>
    renderDetailView({ detail: { loading: false, error: null, data: stagingItem }, route: { repo: stagingItem.repo, number: stagingItem.number } }, noop),
  );
  assert.match(nodeText(stagingDetail), /A última revisão não foi concluída\. O PR já foi aprovado e mergeado\./);
  assert.match(nodeText(stagingDetail), /1 evento|0 eventos/);
});

test('renderBoardView shows pending state on card and disables move button', () => {
  const item = {
    repo: 'octo-org/example',
    number: 101,
    title: 'Filtro rápido',
    stage: 'refining',
    blocked: false,
    needs_owner: false,
    allowed_moves: ['backlog', 'ready'],
  };
  const state = {
    board: { loading: false, error: null, data: { items: [item] } },
    projects: { loading: false, error: null, data: { projects: [{ repo: 'octo-org/example' }] } },
    filters: { repo: 'all', type: 'all', priority: 'all' },
    activeMobileStage: 'backlog',
    isDragging: false,
    selectOpen: false,
    pendingItems: {
      'octo-org/example#101': { action: 'move', toStage: 'ready', label: 'Movendo para Pronto…' },
    },
  };
  const root = withFakeDoc(() =>
    renderBoardView(state, {
      loadBoard() {},
      openCreateModal() {},
      openItem() {},
      moveItem() {},
      setFilter() {},
      resetFilters() {},
      flushPendingRender() {},
    }),
  );
  const all = collectNodes(root);
  const card = all.find((n) => n.tagName === 'article' && n.dataset.number === '101');
  assert.ok(card);
  assert.match(card.className, /\bis-pending\b/);
  assert.equal(card.attrs['aria-busy'], 'true');
  assert.equal(card.attrs.draggable, 'false');
  assert.match(nodeText(card), /Movendo para Pronto…/);
  const moveBtn = collectNodes(card).find((n) => n.tagName === 'button' && nodeText(n).includes('Mover'));
  assert.ok(moveBtn);
  assert.equal(moveBtn.attrs.disabled, '');
});

test('PART 2: warning only inside details, cache token split, run_token_limit mapping, and pull-request owner merge UX', () => {
  const noop = { navigate() {}, openItem() {}, moveItem() {}, acceptHistory() {}, retryItem() {}, stopItem() {}, openCreateModal() {}, refreshAll() {} };

  // 1. run_token_limit has its own entry, distinct from budget_exceeded (run_token_reserve).
  const hardLimit = explainFailure({
    run: { role: 'engineer', state: 'failed', error: 'A execução foi interrompida por atingir o limite rígido de tokens (20000000 tokens; limite run_token_limit na configuração).' },
  });
  assert.equal(hardLimit.id, 'run_token_limit');
  assert.match(hardLimit.next, /run_token_limit/);
  assert.match(hardLimit.next, /Divida a tarefa/);

  const reserveOld = explainFailure({
    run: { role: 'engineer', state: 'failed', error: 'A execução excedeu a reserva de tokens (limite run_token_reserve na configuração).' },
  });
  assert.equal(reserveOld.id, 'budget_exceeded');

  // 1b. The sandbox memory limit has its own entry: the next step names less parallelism.
  const sandboxMemory = explainFailure({
    run: { role: 'engineer', state: 'failed', error: 'A execução ultrapassou o limite de memória do ambiente de trabalho mesmo depois de recriá-lo duas vezes. Rode testes e builds com menos paralelismo e tente novamente.' },
  });
  assert.equal(sandboxMemory.id, 'sandbox_memory');
  assert.match(sandboxMemory.next, /menos paralelismo/);
  assert.equal(STEP_KIND_LABELS.sandbox, 'Ambiente de trabalho');

  // 2. Token line shows cache split only when new fields exist.
  assert.equal(formatInputTokensLine({ input_tokens: 6800 }, 6800), 'Entrada: 6.800 tokens');
  assert.equal(
    formatInputTokensLine({ input_tokens: 6800, fresh_input_tokens: 2400, cached_input_tokens: 4400 }, 6800),
    'Entrada: 6.800 tokens (4.400 em cache)',
  );

  // 3. Warning hidden while closed, shown neutrally inside open details, with approved reviewer findings.
  const prItem = {
    repo: 'octo-org/billing-api',
    number: 53,
    title: 'Retentar webhook',
    stage: 'pull-request',
    blocked: false,
    needs_owner: false,
    allowed_moves: [],
    pr: { number: 207, url: 'https://github.com/octo-org/billing-api/pull/207', checks: 'passing', review: 'approved' },
    run: {
      id: 'r-53',
      role: 'reviewer',
      state: 'succeeded',
      provider: 'zai',
      model: 'glm-5.4',
      attempt: 1,
      input_tokens: 6800,
      fresh_input_tokens: 2400,
      cached_input_tokens: 4400,
      output_tokens: 520,
      summary: 'Aprovado.',
      warning: 'A execução excedeu a reserva de tokens (run_token_reserve: 5000; usados: 7320).',
      review: { decision: 'approved', findings: { low: 1 } },
    },
    runs: [],
  };
  prItem.runs = [prItem.run];

  assert.equal(isAwaitingOwnerMerge(prItem), true);
  assert.equal(awaitingOwnerMergeMessage(prItem), 'Aguardando você: revise e faça o merge do PR #207 no GitHub.');
  assert.equal(isAwaitingOwnerMerge({ ...prItem, blocked: true }), false);

  const closedRoot = withFakeDoc(() =>
    renderDetailView({ detail: { loading: false, error: null, data: prItem }, route: { repo: prItem.repo, number: prItem.number } }, noop),
  );
  const closedText = nodeText(closedRoot);
  assert.equal(closedText.includes('excedeu a reserva de tokens'), false, 'Warning must not show while details are closed');
  assert.match(closedText, /Aguardando você: revise e faça o merge do PR #207 no GitHub\./);
  assert.match(closedText, /Aprovado/);
  assert.match(closedText, /1 baixo/);
  const prLinks = collectNodes(closedRoot).filter((n) => n.tagName === 'a' && n.attrs?.href === 'https://github.com/octo-org/billing-api/pull/207');
  assert.ok(prLinks.length >= 1, 'Expected safe https link to PR #207');

  const openRoot = withFakeDoc(() =>
    renderDetailView(
      {
        detail: { loading: false, error: null, data: prItem },
        route: { repo: prItem.repo, number: prItem.number },
        detailUi: { expandedRuns: new Set(['r-53']), expandedSteps: new Set(), runFilters: {}, diagnosticsOpen: new Set() },
      },
      noop,
    ),
  );
  const openText = nodeText(openRoot);
  assert.match(openText, /excedeu a reserva de tokens/);
  assert.match(openText, /Entrada: 6\.800 tokens \(4\.400 em cache\)/);
  const warnNode = collectNodes(openRoot).find((n) => n.className && n.className.includes('run-warning-note'));
  assert.ok(warnNode);

  // 4. Board chip & overview "Sua vez" contains it exactly once (even if needs_owner is already true).
  const boardRoot = withFakeDoc(() =>
    renderBoardView(
      { board: { loading: false, error: null, data: { items: [prItem] } }, projects: { data: null }, filters: { repo: 'all', type: 'all', priority: 'all' }, activeMobileStage: 'pull-request' },
      { ...noop, resetFilters() {}, setFilter() {}, flushPendingRender() {} },
    ),
  );
  assert.match(nodeText(boardRoot), /Aguardando seu merge/);

  const overviewRoot = withFakeDoc(() =>
    renderOverviewView(
      {
        board: { loading: false, error: null, data: { items: [{ ...prItem, needs_owner: true }, { ...prItem, number: 54, needs_owner: false, pr: { number: 208, url: 'https://github.com/octo-org/billing-api/pull/208', checks: 'passing', review: 'approved' } }] } },
        projects: { data: null },
        agents: { data: null },
      },
      noop,
    ),
  );
  const ownerCards = collectNodes(overviewRoot).filter((n) => n.tagName === 'article' && n.className.includes('owner-card'));
  assert.equal(ownerCards.length, 2, 'Each pull-request item must appear in Sua vez exactly once');
});

test('notifyMeta renders off, on, and failing states in pt-BR', () => {
  assert.equal(notifyMeta(null).state, 'off');
  assert.equal(notifyMeta({ state: 'off' }).label, 'Alertas: desligados');
  assert.equal(notifyMeta({ state: 'on' }).state, 'on');
  assert.equal(notifyMeta({ state: 'on' }).dot, 'status-dot-live');
  const failing = notifyMeta({ state: 'failing', reason: 'auth_failed' });
  assert.equal(failing.state, 'failing');
  assert.equal(failing.dot, 'status-dot-crit');
  assert.match(failing.title, /autenticação/i);
  const unknown = notifyMeta({ state: 'failing', reason: 'something_else' });
  assert.equal(unknown.state, 'failing');
  assert.match(unknown.title, /Falha ao enviar/i);
});

test('isProjectPaused detects paused projects and exposes pt-BR notices', () => {
  const projects = [
    { repo: 'octo-org/paused', paused: true },
    { repo: 'octo-org/active', paused: false },
  ];
  assert.equal(isProjectPaused({ repo: 'octo-org/paused' }, projects), true);
  assert.equal(isProjectPaused({ repo: 'octo-org/active' }, projects), false);
  assert.equal(isProjectPaused({ repo: 'octo-org/other' }, projects), false);
  assert.equal(isProjectPaused(null, projects), false);
  assert.equal(isProjectPaused({ repo: 'octo-org/paused' }, null), false);
  assert.equal(PROJECT_PAUSED_CHIP, 'Projeto pausado');
  assert.match(PROJECT_PAUSED_MESSAGE, /Projeto pausado/i);
  assert.match(PROJECT_PAUSED_RESUME_NOTE, /retomado/i);
});

test('workStatusMeta distinguishes running, waiting, blocked, and closed without faking running', () => {
  const since = '2026-12-01T10:00:00Z';
  const projects = [{ repo: 'octo-org/example', deploy_configured: false }];
  assert.equal(workStatusMeta({ repo: 'octo-org/example', stage: 'in-progress', run: { state: 'running', started_at: since } }, projects).isRunning, true);
  assert.equal(workStatusMeta({ repo: 'octo-org/example', stage: 'in-progress', run: { state: 'queued', started_at: since } }, projects).isRunning, false);
  assert.equal(workStatusMeta({ repo: 'octo-org/example', stage: 'staging', merged: true, stage_since: since }, projects).waitKind, 'owner');
  assert.equal(workStatusMeta({ repo: 'octo-org/example', stage: 'staging', merged: true, stage_since: since }, [{ repo: 'octo-org/example', deploy_configured: true }]).waitKind, 'environment');
  assert.equal(workStatusMeta({ repo: 'octo-org/example', stage: 'review', pr: { number: 3, checks: 'pending' }, stage_since: since }, projects).waitKind, 'ci');
  assert.equal(workStatusMeta({ repo: 'octo-org/example', stage: 'pull-request', pr: { number: 3, checks: 'passing' }, stage_since: since }, projects).waitKind, 'owner');
  assert.equal(workStatusMeta({ repo: 'octo-org/example', stage: 'in-progress', blocked: true, stage_since: since }, projects).state, 'blocked');
  assert.equal(workStatusMeta({ repo: 'octo-org/example', stage: 'done', closed: { outcome: 'cancelled', at: since } }, projects).state, 'closed');

  // Board cards: waiting card has no live-pulse dot; running card does.
  const waitingItem = {
    repo: 'octo-org/example',
    number: 10,
    title: 'Aguardando homologação',
    stage: 'staging',
    stage_since: since,
    merged: true,
    allowed_moves: [],
    work_status: { state: 'waiting', wait_kind: 'owner', label: 'Aguardando você (homologação não configurada)', since },
  };
  const runningItem = {
    repo: 'octo-org/example',
    number: 11,
    title: 'Em execução real',
    stage: 'in-progress',
    stage_since: since,
    allowed_moves: [],
    run: { id: 'r1', role: 'engineer', state: 'running', started_at: since },
    work_status: { state: 'running', label: 'Agente trabalhando', since },
  };
  const noop = { navigate() {}, openItem() {}, moveItem() {}, retryItem() {}, acceptHistory() {}, stopItem() {}, openCreateModal() {} };
  const boardRoot = withFakeDoc(() =>
    renderBoardView(
      { board: { loading: false, error: null, data: { items: [waitingItem, runningItem] } }, projects: { data: { projects } }, filters: { repo: 'all', type: 'all', priority: 'all' }, activeMobileStage: 'staging' },
      { ...noop, resetFilters() {}, setFilter() {}, flushPendingRender() {} },
    ),
  );
  const cards = collectNodes(boardRoot).filter((n) => n.tagName === 'article' && n.className.includes('kanban-card'));
  const wCard = cards.find((c) => c.dataset.number === '10');
  const rCard = cards.find((c) => c.dataset.number === '11');
  assert.ok(wCard && rCard);
  assert.equal(collectNodes(wCard).some((n) => (n.className || '').includes('live-pulse')), false, 'waiting card must not show running pulse');
  assert.equal(collectNodes(rCard).some((n) => (n.className || '').includes('live-pulse')), true, 'running card must show running pulse');
  assert.match(nodeText(wCard), /homologação não configurada.*desde/);
});

test('detail view shows finish without staging, close task, unconfirmed stop, and closed banner', () => {
  const projects = [{ repo: 'octo-org/example', deploy_configured: false }];
  const staged = {
    repo: 'octo-org/example',
    number: 12,
    title: 'Merged without env',
    stage: 'staging',
    stage_since: '2026-12-01T10:00:00Z',
    merged: true,
    allowed_moves: [],
    runs: [],
  };
  assert.equal(canFinishWithoutStaging(staged, projects), true);
  assert.equal(canFinishWithoutStaging(staged, [{ repo: 'octo-org/example', deploy_configured: true }]), false);

  const noop = { navigate() {}, openItem() {}, moveItem() {}, retryItem() {}, acceptHistory() {}, stopItem() {}, openCreateModal() {} };
  const openRoot = withFakeDoc(() =>
    renderDetailView(
      { detail: { loading: false, error: null, data: staged }, projects: { data: { projects } }, route: { repo: staged.repo, number: 12 } },
      { ...noop, closeItem() {} },
    ),
  );
  assert.match(nodeText(openRoot), /Concluir sem homologação/);
  assert.match(nodeText(openRoot), /Encerrar task/);

  const unconfirmed = { ...staged, closing: { outcome: 'cancelled', stop_confirmed: false, error: 'A execução ainda não confirmou a parada. O item não foi encerrado.' } };
  const unconfRoot = withFakeDoc(() =>
    renderDetailView(
      { detail: { loading: false, error: null, data: unconfirmed }, projects: { data: { projects } }, route: { repo: staged.repo, number: 12 } },
      { ...noop, closeItem() {} },
    ),
  );
  assert.match(nodeText(unconfRoot), /não confirmou a parada/);

  const closedItem = {
    ...staged,
    merged: false,
    branch_url: 'https://github.com/octo-org/example/tree/factory/12',
    closed: { outcome: 'cancelled', pr_closed: false, at: '2026-12-01T11:00:00Z', by_owner: true },
  };
  assert.equal(isClosed(closedItem), true);
  const closedRoot = withFakeDoc(() =>
    renderDetailView(
      { detail: { loading: false, error: null, data: closedItem }, projects: { data: { projects } }, route: { repo: staged.repo, number: 12 } },
      { ...noop, closeItem() {} },
    ),
  );
  assert.match(nodeText(closedRoot), /Tarefa encerrada: Cancelada/);
  assert.match(nodeText(closedRoot), /Ver código preservado no GitHub/);
  assert.equal(nodeText(closedRoot).includes('Encerrar task'), false);
});

test('detail, board, and overview show problem type, honest actor, and owner action', () => {
  const infraItem = {
    repo: 'octo-org/example',
    number: 20,
    title: 'Infra stopped',
    stage: 'in-progress',
    stage_since: '2026-12-01T10:00:00Z',
    blocked: true,
    blocked_reason: 'A execução falhou na infraestrutura da factory ou foi recusada pelo launcher.',
    allowed_moves: [],
    needs_owner: true,
    owner_action: 'unblock',
    problem: {
      type: 'infrastructure',
      type_label: 'Infraestrutura',
      reason_id: 'factory',
      reason: 'A execução falhou na infraestrutura da factory ou foi recusada pelo launcher.',
      cause_key: 'infra:factory',
      actor: 'Operador / Dono',
      owner_action: 'Verifique runner, broker e Hermes no servidor e clique em Tentar novamente.',
      needs_owner: true,
    },
    run: { id: 'r20', role: 'engineer', state: 'failed', error: 'A execução falhou na infraestrutura da factory ou foi recusada pelo launcher.', problem_type: 'infrastructure' },
    runs: [],
  };
  infraItem.runs = [infraItem.run];

  const meta = problemMeta(infraItem, infraItem.run);
  assert.equal(meta.type, 'infrastructure');
  assert.equal(meta.typeLabel, 'Infraestrutura');
  assert.equal(meta.actor, 'Operador / Dono');
  assert.equal(meta.needsOwner, true);

  const noop = { navigate() {}, openItem() {}, moveItem() {}, retryItem() {}, acceptHistory() {}, stopItem() {}, openCreateModal() {} };
  const detailText = nodeText(withFakeDoc(() =>
    renderDetailView({ detail: { loading: false, error: null, data: infraItem }, projects: { data: null }, route: { repo: infraItem.repo, number: 20 } }, noop),
  ));
  assert.match(detailText, /Tipo: Infraestrutura/);
  assert.match(detailText, /Quem age agora: Operador \/ Dono/);
  assert.match(detailText, /Tentar novamente/);
  assert.equal(detailText.includes('Opinião do agente'), false);

  const boardText = nodeText(withFakeDoc(() =>
    renderBoardView(
      { board: { loading: false, error: null, data: { items: [infraItem] } }, projects: { data: null }, filters: { repo: 'all', type: 'all', priority: 'all' }, activeMobileStage: 'in-progress' },
      { ...noop, resetFilters() {}, setFilter() {}, flushPendingRender() {} },
    ),
  ));
  assert.match(boardText, /Infraestrutura:/);

  const overviewText = nodeText(withFakeDoc(() =>
    renderOverviewView(
      { board: { loading: false, error: null, data: { items: [infraItem] } }, projects: { data: null }, agents: { data: null } },
      noop,
    ),
  ));
  assert.match(overviewText, /Infraestrutura · Operador \/ Dono:/);
});

function makeDetailState(item, extra = {}) {
  return {
    detail: { loading: false, error: null, data: item },
    route: { repo: item.repo, number: item.number },
    projects: { data: null },
    clis: extra.clis,
    detailUi: {
      expandedRuns: new Set(),
      expandedSteps: new Set(),
      runFilters: {},
      diagnosticsOpen: new Set(),
      selectedPart: null,
      messageDraft: null,
      ...(extra.detailUi || {}),
    },
  };
}

const planAgent = (cli, provider, model) => ({ cli, provider, model });
const basePart = (id, title, extra = {}) => ({
  id,
  title,
  task: `Tarefa da parte ${id}`,
  files: [`internal/${id}.go`],
  acceptance: [`Aceite da parte ${id}`],
  depends_on: [],
  agent: planAgent('codex', 'openai', 'gpt-6.2-sol'),
  token_budget: 10000,
  state: 'waiting',
  wait_reason: '',
  returns: 0,
  tokens: 0,
  runs: [],
  branch_url: '',
  decision: '',
  updated_at: '2026-12-29T20:00:00Z',
  ...extra,
});

test('plan graph lays parts in dependency levels and states differ by text and icon', () => {
  const parts = [
    basePart('api', 'Criar a API'),
    basePart('schema', 'Criar o esquema'),
    basePart('textos', 'Revisar textos', { agent: null }),
    basePart('front', 'Montar a tela', { depends_on: ['api'], state: 'running' }),
    basePart('testes', 'Cobrir com testes', { depends_on: ['api', 'schema'], state: 'queued', wait_reason: 'no_room' }),
  ];
  const columns = layoutPlanParts(parts);
  assert.deepEqual(columns.map((c) => c.map((p) => p.id)), [
    ['api', 'schema', 'textos'],
    ['front', 'testes'],
  ]);
  assert.deepEqual(orderPlanParts(parts).map((p) => p.id), ['api', 'schema', 'textos', 'front', 'testes']);
  assert.equal(sumPartBudgets(parts), 50000);
  const iconNames = Object.values(PART_STATE_META).map((m) => m.icon);
  assert.equal(new Set(iconNames).size, iconNames.length, 'every part state has its own icon');
  assert.equal(PART_STATE_META.waiting.label, 'Aguardando');
  assert.equal(PART_STATE_META.failed.label, 'Falhou');
  assert.equal(waitReasonLabel('no_room'), 'Sem memória livre no servidor agora');
  assert.equal(waitReasonLabel('429'), 'Limite de uso do provedor; tenta de novo depois');
  assert.equal(waitReasonLabel('outro motivo'), 'outro motivo');

  const item = { repo: 'octo-org/example', number: 1, title: 'Item', stage: 'in-progress', allowed_moves: [], plan: { parts } };
  const view = withFakeDoc(() =>
    renderDetailView(makeDetailState(item, { clis: { data: { enabled: true } } }), { navigate() {}, selectPart() {} }),
  );
  const all = collectNodes(view);
  assert.equal(all.filter((n) => n.className.split(' ').includes('part-node')).length, 5);
  assert.equal(all.filter((n) => n.className === 'plan-level').length, 2);
  const text = nodeText(view);
  for (const expected of ['Criar a API', 'Aguardando', 'Codex · openai / gpt-6.2-sol', 'Agente da ordem configurada', 'Em execução', 'Na fila: Sem memória livre no servidor agora', 'Aguarda: Criar a API, Criar o esquema']) {
    assert.equal(text.includes(expected), true, `missing ${expected}`);
  }
  const firstNode = all.find((n) => n.dataset && n.dataset.partId === 'api');
  assert.equal(firstNode.attrs['aria-pressed'], 'true');
  const chip = all.find((n) => n.className && n.className.includes('part-state-chip'));
  assert.equal(chip.children.some((c) => c.tagName === 'svg'), true, 'state chip shows an icon');
  assert.equal(agentLabel(parts[2].agent), 'Agente da ordem configurada');
  assert.deepEqual(partWaitLines(parts[4], item, item.plan), [
    'Aguarda: Criar a API, Criar o esquema',
    'Na fila: Sem memória livre no servidor agora',
  ]);
});

test('approval view shows part order, agents, total budget and warnings; Lead turns explain actions and refusals', () => {
  const parts = [
    basePart('api', 'Criar a API', { token_budget: 30000 }),
    basePart('schema', 'Criar o esquema', { token_budget: 25000, agent: planAgent('pi', 'zai', 'glm-5.4') }),
    basePart('front', 'Montar a tela', { depends_on: ['api'], token_budget: 40000 }),
  ];
  const plan = {
    parts,
    warnings: ['As partes api e front usam o mesmo arquivo.'],
    lead_turns: [
      {
        at: '2026-12-29T20:00:00Z',
        source: 'coordinator',
        summary: 'Dividi a tarefa em três partes.',
        actions: [
          { action: 'assign', part: 'front', agent: planAgent('claude', 'anthropic', 'claude-sonnet-5-6') },
          { action: 'assign', part: 'schema', agent: planAgent('claude', 'anthropic', 'claude-sonnet-5-6'), refused: 'O agente escolhido não está disponível.' },
          { action: 'ask_owner', text: 'Confirme as partes.' },
        ],
      },
    ],
  };
  const item = {
    repo: 'octo-org/example',
    number: 2,
    title: 'Item',
    stage: 'refining',
    owner_action: 'approve_spec',
    allowed_moves: ['backlog', 'ready'],
    plan,
  };
  const view = withFakeDoc(() => renderDetailView(makeDetailState(item, { clis: { data: { enabled: true } } }), { navigate() {}, selectPart() {} }));
  const text = nodeText(view);
  assert.match(text, /Plano para aprovar/);
  assert.match(text, /Agente: Codex · openai \/ gpt-6\.2-sol/);
  assert.match(text, /Agente: pi · zai \/ glm-5\.4/);
  assert.match(text, /Orçamento total das partes: 95\.000 tokens/);
  assert.match(text, /As partes api e front usam o mesmo arquivo\./);
  const approval = collectNodes(view).find((n) => n.className === 'plan-approval');
  const orderText = nodeText(approval);
  assert.ok(orderText.indexOf('Criar a API') < orderText.indexOf('Criar o esquema'));
  assert.ok(orderText.indexOf('Criar o esquema') < orderText.indexOf('Montar a tela'));
  assert.equal(orderText.includes('Aguarda a aprovação do plano'), false);

  const turns = withFakeDoc(() => renderLeadTurnsSection({ plan }));
  const turnsText = nodeText(turns);
  assert.match(turnsText, /Decisões do Lead/);
  assert.match(turnsText, /Coordenador/);
  assert.match(turnsText, /Dividi a tarefa em três partes\./);
  assert.match(turnsText, /Atribuir Montar a tela a Claude Code · anthropic \/ claude-sonnet-5-6/);
  assert.match(turnsText, /Recusada: O agente escolhido não está disponível\./);
  assert.match(turnsText, /Perguntar ao dono/);
  assert.match(turnsText, /Confirme as partes\./);
});

test('part detail reuses the run view and shows task, files, acceptance, tokens, messages, decision and branch', () => {
  const run = {
    id: 'run-part-1',
    role: 'engineer',
    state: 'failed',
    provider: 'anthropic',
    model: 'claude-sonnet-5-6',
    attempt: 1,
    started_at: '2026-12-29T20:00:00Z',
    finished_at: '2026-12-29T20:10:00Z',
    input_tokens: 800,
    output_tokens: 200,
    summary: 'A parte não passou nos testes.',
    error: 'O agente não entregou a parte.',
  };
  const parts = [
    basePart('base', 'Preparar a base', { state: 'joined', decision: 'Parte unida.', tokens: 5000, branch_url: 'https://github.com/octo-org/example/tree/factory/7-part-base' }),
    basePart('alvo', 'Converter o alvo', {
      state: 'failed',
      depends_on: ['base'],
      task: 'Tarefa longa da parte alvo',
      files: ['internal/alvo.go', 'internal/alvo_test.go'],
      acceptance: ['Aceite detalhado da parte alvo'],
      tokens: 8000,
      token_budget: 10000,
      returns: 2,
      decision: 'Devolvi a parte para ajustes.',
      branch_url: 'https://github.com/octo-org/example/tree/factory/7-part-alvo',
      runs: [run],
    }),
  ];
  const messages = [
    { id: 'm1', at: '2026-12-29T20:01:00Z', from: 'owner', to: 'alvo', mode: 'guide', text: 'Mensagem da parte alvo.', state: 'next_run' },
  ];
  const item = {
    repo: 'octo-org/example',
    number: 7,
    title: 'Item',
    stage: 'in-progress',
    allowed_moves: [],
    messages,
    plan: { parts },
  };
  const view = withFakeDoc(() =>
    renderDetailView(makeDetailState(item, { clis: { data: { enabled: true } }, detailUi: { selectedPart: 'alvo' } }), {
      navigate() {},
      selectPart() {},
      toggleRun() {},
    }),
  );
  const all = collectNodes(view);
  const detail = all.find((n) => n.className === 'part-detail');
  const text = nodeText(detail);
  assert.match(text, /Converter o alvo/);
  assert.match(text, /Tarefa longa da parte alvo/);
  assert.match(text, /internal\/alvo\.go/);
  assert.match(text, /Aceite detalhado da parte alvo/);
  assert.match(text, /8\.000 de 10\.000 tokens/);
  assert.match(text, /2 devoluções/);
  assert.match(text, /Devolvi a parte para ajustes\./);
  assert.match(text, /Mensagem da parte alvo\./);
  assert.match(text, /O agente não entregou a parte\./);
  assert.match(text, /Ver detalhes técnicos/);
  assert.equal(collectNodes(detail).filter((n) => n.className && n.className.includes('run-card')).length, 1);
  const progress = collectNodes(detail).find((n) => n.tagName === 'progress');
  assert.equal(progress.attrs.max, '10000');
  assert.equal(progress.attrs.value, '8000');
  const links = collectNodes(detail).filter((n) => n.tagName === 'a').map((a) => a.attrs.href);
  assert.deepEqual(links, ['https://github.com/octo-org/example/tree/factory/7-part-alvo']);

  const single = { ...item, plan: { parts: [parts[0]] }, messages: [] };
  const singleView = withFakeDoc(() =>
    renderDetailView(makeDetailState(single, { clis: { data: { enabled: true } } }), { navigate() {}, selectPart() {} }),
  );
  assert.equal(collectNodes(singleView).some((n) => n.className === 'plan-graph'), false, 'one part has no graph');
  assert.equal(collectNodes(singleView).filter((n) => n.className === 'part-detail').length, 1);
});

test('conversation renders every delivery state, authors, receivers and only the modes that apply now', () => {
  assert.deepEqual(MESSAGE_STATE_LABELS, {
    sent: 'enviada',
    delivered: 'recebida',
    next_run: 'vai na próxima execução',
    not_delivered: 'não entregue',
  });
  assert.deepEqual(MESSAGE_MODE_LABELS, { guide: 'Orientar', pause: 'Pausar e ajustar', adjust: 'Pedir ajuste' });

  const messages = [
    { id: 'm1', at: '2026-12-29T20:01:00Z', from: 'owner', to: 'engineer', mode: 'guide', text: 'Orientação um.', state: 'sent' },
    { id: 'm2', at: '2026-12-29T20:02:00Z', from: 'lead', to: 'engineer', mode: 'guide', text: 'Orientação dois.', state: 'delivered' },
    { id: 'm3', at: '2026-12-29T20:03:00Z', from: 'agent', to: 'owner', mode: '', text: 'Resposta do agente.', state: 'next_run' },
    { id: 'm4', at: '2026-12-29T20:04:00Z', from: 'factory', to: 'lead', mode: 'pause', text: 'Aviso da Factory.', state: 'not_delivered' },
  ];
  const item = {
    repo: 'octo-org/example',
    number: 8,
    title: 'Item sem plano',
    stage: 'in-progress',
    allowed_moves: [],
    run: { id: 'r1', role: 'engineer', state: 'running', provider: 'openai', model: 'gpt-6.2-sol' },
    runs: [{ id: 'r1', role: 'engineer', state: 'running', provider: 'openai', model: 'gpt-6.2-sol' }],
    messages,
  };
  const ui = {
    messageDraft: { to: 'engineer', mode: 'guide', text: 'Rascunho salvo', changesScope: true, sending: false },
  };
  const view = withFakeDoc(() =>
    renderDetailView(makeDetailState(item, { clis: { data: { enabled: true } }, detailUi: ui }), {
      navigate() {},
      selectPart() {},
      sendMessage() {},
      notifyUserAction() {},
    }),
  );
  const all = collectNodes(view);
  assert.equal(all.some((n) => n.className === 'plan-section'), false, 'no plan section without a plan');
  const text = nodeText(view);
  for (const label of ['enviada', 'recebida', 'vai na próxima execução', 'não entregue']) {
    assert.equal(text.includes(label), true, `missing state ${label}`);
  }
  assert.match(text, /Você/);
  assert.match(text, /Lead/);
  assert.match(text, /Agente/);
  assert.match(text, /Factory/);
  assert.match(text, /para Engineer/);
  assert.match(text, /para Você/);
  assert.match(text, /Orientação um\./);
  assert.match(text, /Resposta do agente\./);

  const composer = all.find((n) => n.className === 'conversation-composer');
  assert.ok(composer, 'composer is rendered when the runtime is enabled');
  const composerText = nodeText(composer);
  assert.match(composerText, /Orientar/);
  assert.match(composerText, /Pausar e ajustar/);
  assert.equal(composerText.includes('Pedir ajuste'), false, 'no delivery yet, so no adjust mode');
  assert.match(composerText, /Isto muda o escopo/);
  assert.match(composerText, /o item volta para Refinamento e precisará de uma nova aprovação/);
  const radios = collectNodes(composer).filter((n) => n.tagName === 'input');
  assert.deepEqual(radios.filter((n) => n.attrs.name === 'message-to').map((n) => n.attrs.value), ['engineer', 'lead']);
  assert.equal(radios.filter((n) => n.attrs.name === 'message-mode').some((n) => n.attrs.value === 'guide'), true);
  assert.equal(radios.filter((n) => n.attrs.name === 'message-mode').some((n) => n.attrs.value === 'pause'), true);
  assert.equal(radios.filter((n) => n.attrs.name === 'message-mode').some((n) => n.attrs.value === 'adjust'), false);
  const textarea = collectNodes(composer).find((n) => n.tagName === 'textarea');
  assert.equal(textarea.value, 'Rascunho salvo');
  assert.equal(textarea.attrs.maxlength, '4000');
  const checkbox = radios.find((n) => n.attrs.type === 'checkbox');
  assert.equal(checkbox.attrs.checked, '');

  const delivered = {
    ...item,
    run: { id: 'r2', role: 'engineer', state: 'succeeded', provider: 'openai', model: 'gpt-6.2-sol' },
    runs: [{ id: 'r2', role: 'engineer', state: 'succeeded', provider: 'openai', model: 'gpt-6.2-sol' }],
  };
  const deliveredView = withFakeDoc(() =>
    renderDetailView(makeDetailState(delivered, { clis: { data: { enabled: true } } }), {
      navigate() {},
      selectPart() {},
      sendMessage() {},
      notifyUserAction() {},
    }),
  );
  const deliveredComposer = collectNodes(deliveredView).find((n) => n.className === 'conversation-composer');
  const deliveredText = nodeText(deliveredComposer);
  assert.match(deliveredText, /Pedir ajuste/);
  assert.equal(deliveredText.includes('Pausar e ajustar'), false, 'no running run, so no pause mode');

  assert.deepEqual(availableMessageReceivers(item, null).map((r) => r.value), ['engineer', 'lead']);
  assert.deepEqual(availableMessageModes(item, 'engineer', null), ['guide', 'pause']);
  assert.deepEqual(availableMessageModes({ ...item, run: null, runs: [{ id: 'r2', role: 'engineer', state: 'succeeded' }] }, 'engineer', null), ['guide', 'adjust']);

  const planWithOpenPart = { parts: [basePart('a', 'A', { state: 'running' }), basePart('b', 'B', { state: 'joined' })] };
  assert.deepEqual(availableMessageReceivers(item, planWithOpenPart).map((r) => r.value), ['a', 'lead']);
  assert.deepEqual(availableMessageReceivers(item, { parts: [basePart('a', 'A', { state: 'joined' })] }).map((r) => r.value), ['engineer', 'lead']);
  assert.deepEqual(
    availableMessageModes(item, 'a', planWithOpenPart),
    ['guide', 'pause', 'adjust'],
  );
});

test('conversation hides controls without the runtime and keeps hostile text as text', () => {
  const base = {
    repo: 'octo-org/example',
    number: 9,
    title: 'Item sem runtime',
    stage: 'in-progress',
    allowed_moves: [],
    run: { id: 'r1', role: 'engineer', state: 'succeeded', summary: 'ok' },
    runs: [{ id: 'r1', role: 'engineer', state: 'succeeded', summary: 'ok' }],
  };
  const noRuntime = withFakeDoc(() =>
    renderDetailView(makeDetailState(base), { navigate() {}, selectPart() {}, sendMessage() {}, notifyUserAction() {} }),
  );
  assert.equal(collectNodes(noRuntime).some((n) => n.className === 'conversation-composer'), false);
  assert.equal(collectNodes(noRuntime).some((n) => n.attrs.id === 'conversation-heading'), false);

  const hostile = '<script>window.__xss=1</script><img src=x onerror="window.__xss=2">';
  const item = {
    ...base,
    plan: {
      contract: hostile,
      parts: [
        basePart('a', hostile, { task: hostile, files: [hostile], acceptance: [hostile], decision: hostile, branch_url: 'javascript:alert(1)', state: 'running' }),
        basePart('b', 'Parte B', { depends_on: ['a'], state: 'waiting', wait_reason: hostile }),
      ],
      warnings: [hostile],
      lead_turns: [
        { at: '2026-12-29T20:00:00Z', source: 'turn', summary: hostile, actions: [{ action: 'ask_owner', text: hostile, refused: hostile }] },
      ],
    },
    messages: [
      { id: 'm1', at: '2026-12-29T20:01:00Z', from: 'owner', to: 'a', mode: 'guide', text: hostile, state: 'delivered' },
      { id: 'm2', at: '2026-12-29T20:02:00Z', from: 'a'.repeat(0) + 'agent', to: 'owner', mode: '', text: hostile, state: 'sent' },
    ],
  };
  const view = withFakeDoc(() =>
    renderDetailView(makeDetailState(item, { clis: { data: { enabled: true } } }), {
      navigate() {},
      selectPart() {},
      sendMessage() {},
      notifyUserAction() {},
    }),
  );
  const all = collectNodes(view);
  assert.equal(all.some((n) => ['script', 'img', 'iframe'].includes(n.tagName)), false, 'hostile text creates no HTML elements');
  const text = nodeText(view);
  assert.equal(text.includes(hostile), true);
  const links = all.filter((n) => n.tagName === 'a').map((a) => a.attrs.href || '');
  assert.equal(links.every((href) => href.startsWith('https://')), true);

  const readOnly = {
    ...base,
    messages: [{ id: 'm1', at: '2026-12-29T20:01:00Z', from: 'lead', to: 'engineer', mode: 'guide', text: 'Oi', state: 'delivered' }],
  };
  const disabledView = withFakeDoc(() =>
    renderDetailView(makeDetailState(readOnly), { navigate() {}, selectPart() {}, sendMessage() {}, notifyUserAction() {} }),
  );
  assert.equal(collectNodes(disabledView).some((n) => n.attrs.id === 'conversation-heading'), true);
  assert.equal(collectNodes(disabledView).some((n) => n.className === 'conversation-composer'), false, 'no new control without the runtime');
});

// pi replaced omp: a run of the history still names the CLI that did it.
test('a run of the history that names omp is still shown', () => {
  assert.equal(agentText({ cli: 'omp', provider: 'zai', model: 'glm-5.3' }), 'omp · zai / glm-5.3');
  assert.equal(agentText({ cli: 'pi', provider: 'zai', model: 'glm-5.3' }), 'pi · zai / glm-5.3');
});

test('metrics screen shows samples, recent tasks with their time bar, and the period switch', () => {
  const chosen = [];
  const state = {
    projects: { data: { projects: [{ repo: 'octo-org/example' }, { repo: 'octo-org/other' }] } },
    metrics: {
      loading: false,
      error: null,
      days: 30,
      repo: '',
      data: {
        window_days: 30,
        operations: { done: 3, first_pass_checks_pct: 33.333, first_pass_checks_sample: 3, lead_time_sample: 3, median_lead_time_hours: 2.5 },
        usage: {},
        tasks: [{ repo: 'octo-org/example', number: 7, title: 'Tarefa', lead_time_hours: 2.5, breakdown: { agents_hours: 1, ci_hours: 0, owner_hours: 1.5, other_hours: 0 } }],
        nodes: [],
      },
    },
  };
  const root = withFakeDoc(() => renderMetricsView(state, { loadMetrics() {}, setMetricsFilter: (f) => chosen.push(f), openItem() {} }));
  const text = nodeText(root);
  assert.match(text, /1 de 3 tarefas/);
  assert.match(text, /2 h 30 min/);
  assert.match(text, /#7 Tarefa/);
  assert.doesNotMatch(text, /primeira tarefa concluída/);
  const nodes = collectNodes(root);
  assert.equal(nodes.filter((n) => n.tagName === 'rect').length, 2);
  assert.equal(nodes.filter((n) => n.tagName === 'button' && n.className === 'seg-btn').length, 3);
  assert.equal(nodes.filter((n) => n.tagName === 'select').length, 1);
});

test('factory health shows an unknown state as unknown, never as healthy', () => {
  const state = {
    health: {
      loading: false, error: null, pending: null,
      data: {
        feed_known: false, open: [], repaired: [], cases: [], waiting: [], solved_alone_30d: null, solved_since: null,
        investigator: { available: false, reason: 'O repositório da factory não está configurado.' },
      },
    },
  };
  const text = nodeText(withFakeDoc(() => renderHealthView(state, {})));
  assert.match(text, /Estado do servidor desconhecido/);
  assert.match(text, /sem dados/);
  assert.match(text, /não está configurado/);
  assert.doesNotMatch(text, /Nenhum problema aberto/);
});

test('factory health renders hostile text as text and links only https', () => {
  const hostile = '<img src=x onerror=alert(1)>';
  const state = {
    health: {
      loading: false, error: null, pending: null,
      data: {
        feed_known: true, repaired: [], waiting: [{ title: hostile, action: 'Revise.', pull_url: 'javascript:alert(1)' }],
        open: [{ fingerprint: 'a', title: hostile, detail: 'Falhou.', tasks: [], investigation: '', can_investigate: true }],
        cases: [{
          fingerprint: 'b', title: 'x', status: 'diagnosed', open: false, can_investigate: false, pull_url: 'javascript:alert(2)',
          diagnosis: { cause: hostile, confidence: 'low', fix: 'none', fix_summary: '', owner_action: '', evidence: [{ where: hostile, detail: hostile }] },
        }],
        solved_alone_30d: 0, solved_since: null, investigator: { available: true, used_today: 1, per_day: 3 },
      },
    },
  };
  const nodes = collectNodes(withFakeDoc(() => renderHealthView(state, { investigate() {} })));
  assert.equal(nodes.filter((n) => n.tagName === 'img' || n.tagName === 'a').length, 0);
  assert.equal(nodes.filter((n) => n.tagName === 'button' && n.dataset?.fingerprint === 'a').length, 1);
});

test('pickActiveTask picks latest running/queued task, else last task with a run, else null', () => {
  assert.equal(pickActiveTask(null), null);
  assert.equal(pickActiveTask([]), null);
  assert.equal(pickActiveTask([{ repo: 'octo/a', number: 1, run: null }]), null);

  const pastOld = { repo: 'octo/a', number: 1, updated_at: '2026-12-01T10:00:00Z', run: { state: 'succeeded', started_at: '2026-12-01T09:00:00Z', finished_at: '2026-12-01T10:00:00Z' } };
  const pastNew = { repo: 'octo/a', number: 2, updated_at: '2026-12-01T11:00:00Z', run: { state: 'failed', started_at: '2026-12-01T10:30:00Z', finished_at: '2026-12-01T11:00:00Z' } };
  const activeOld = { repo: 'octo/a', number: 3, updated_at: '2026-12-01T08:00:00Z', run: { state: 'running', started_at: '2026-12-01T08:00:00Z', finished_at: null } };
  const activeNew = { repo: 'octo/a', number: 4, updated_at: '2026-12-01T09:30:00Z', run: { state: 'queued', started_at: '2026-12-01T09:30:00Z', finished_at: null } };

  assert.equal(pickActiveTask([pastOld, pastNew]).number, 2);
  assert.equal(pickActiveTask([pastNew, activeOld]).number, 3);
  assert.equal(pickActiveTask([pastNew, activeOld, activeNew]).number, 4);
  assert.equal(pickActiveTask([{ repo: 'octo/a', number: 9, run: null }, pastOld]).number, 1);
});
