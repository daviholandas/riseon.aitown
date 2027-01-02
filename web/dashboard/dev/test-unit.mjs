#!/usr/bin/env node
// Fast unit tests for formatting, URL sanitization, and safe Markdown rendering.

import test from 'node:test';
import assert from 'node:assert/strict';
import { pickActiveTask } from '../js/app/active-task.js';
import {
  NO_DATA,
  OWNER_ACTION_LABELS,
  STEP_KIND_LABELS,
  awaitingOwnerMergeMessage,
  buildRunReportText,
  eventText,
  explainFailure,
  findFailingStep,
  formatDurationMs,
  formatHours,
  formatInt,
  formatNullable,
  formatPercent,
  formatReviewFindings,
  guidanceForProblem,
  PROJECT_PAUSED_MESSAGE,
  PROJECT_PAUSED_RESUME_NOTE,
  isAwaitingOwnerMerge,
  isProjectPaused,
  isRemoved,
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
import { renderMetricsView } from '../js/views/metrics.js';
import { renderHealthView } from '../js/views/health.js';
import { addMember, draftChanged, draftPayload, goodAtError, moveMember, removeMember, validateDraftChain } from '../src/agents/rules.ts';
import { computeLayout } from '../src/task/floor/layout.ts';
import { agentLabel, layoutPlanParts, orderPlanParts, partWaitLines, waitReasonLabel } from '../src/task/plan.ts';
import { PART_STATE_ICONS, sumPartBudgets } from '../src/task/sections/TeamHelpers.ts';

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

test('shortReason falls back to run error when blocked_reason is missing', () => {
  assert.equal(shortReason({ blocked: false, blocked_reason: 'x' }), null);
  assert.equal(shortReason({ blocked: true, blocked_reason: '', run: { error: 'Timeout \x1b[31m60m\x1b[0m' } }), 'Timeout 60m');
  assert.equal(shortReason({ blocked: true, blocked_reason: null, run: null }), 'Motivo não informado');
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

test('formatReviewFindings, shortenRunSummary, runCurrentActivity', () => {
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
});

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

test('plan graph lays parts in dependency levels and each state has its own icon', () => {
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
  const iconNames = Object.values(PART_STATE_ICONS);
  assert.equal(new Set(iconNames).size, iconNames.length, 'every part state has its own icon');
  assert.equal(waitReasonLabel('no_room'), 'Sem memória livre no servidor agora');
  assert.equal(waitReasonLabel('429'), 'Limite de uso do provedor; tenta de novo depois');
  assert.equal(waitReasonLabel('outro motivo'), 'outro motivo');

  assert.equal(agentLabel(parts[2].agent), 'Agente da ordem configurada');
  assert.deepEqual(partWaitLines(parts[4], {}, parts), [
    'Aguarda: Criar a API, Criar o esquema',
    'Na fila: Sem memória livre no servidor agora',
  ]);
  // A cycle never comes from the factory, and it must not hang the page if it does.
  const loop = [basePart('a', 'A', { depends_on: ['b'] }), basePart('b', 'B', { depends_on: ['a'] })];
  assert.deepEqual(orderPlanParts(loop).map((p) => p.id).sort(), ['a', 'b']);
});

test('the isometric floor keeps the prototype numbers and never puts two stations on one cell', () => {
  const station = (id, level, dependsOn = []) => ({ id, level, dependsOn });
  const at = (layout) => Object.fromEntries(layout.placed.map((p) => [p.station.id, [p.cx, p.cy]]));

  const diamond = computeLayout([station('1', 0), station('2', 1, ['1']), station('3', 1, ['1']), station('4', 2, ['2', '3'])]);
  assert.deepEqual(at(diamond), { 1: [300, 96], 2: [162, 174], 3: [438, 174], 4: [300, 252] });

  // One more level continues on the axis of the floor: 138 px to a side and 78 px down.
  const five = at(computeLayout([station('1', 0), station('2', 1), station('3', 1), station('4', 2), station('qa', 3)]));
  assert.deepEqual([five.qa[0] - five[4][0], five.qa[1] - five[4][1]], [138, 78]);

  for (const perLevel of [[1], [1, 1], [1, 2], [3, 1], [4, 4, 4, 4, 4, 1], [20, 2]]) {
    const stations = perLevel.flatMap((n, level) => Array.from({ length: n }, (_, i) => station(`${level}-${i}`, level)));
    const layout = computeLayout(stations);
    assert.equal(layout.placed.length, stations.length);
    assert.equal(new Set(layout.placed.map((p) => `${p.cx},${p.cy}`)).size, stations.length, `stations overlap in ${perLevel}`);
    for (const { cx, cy } of layout.placed) {
      assert.ok(cx - 78 >= layout.x && cx + 78 <= layout.x + layout.width, `station outside in ${perLevel}`);
      assert.ok(cy - 104 >= layout.y && cy + 60 <= layout.y + layout.height, `station outside in ${perLevel}`);
    }
    for (const a of layout.placed) {
      for (const c of layout.placed) {
        if (c.station.level > a.station.level) assert.ok(c.cy > a.cy, 'a later level is always further down');
      }
    }
  }
});

test('failure mapping of the token and memory limits, and when the owner has to merge', () => {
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

  // 2. Owner merge UX.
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

test('team draft operations preserve order and explicit specialties', () => {
  const original = [{ cli: 'codex', provider: 'openai', model: 'gpt', good_at: ['APIs'] }];
  const entries = [{ ...original[0], id: 1, goodAtText: 'APIs' }];
  assert.equal(draftChanged(entries, original), false);
  const added = addMember(entries, { id: 2, cli: 'pi', provider: 'zai', model: 'glm', goodAtText: '' });
  assert.deepEqual(moveMember(added, 0, 1).map(entry => entry.id), [2, 1]);
  assert.deepEqual(removeMember(added, 0).map(entry => entry.id), [2]);
  assert.equal(removeMember(entries, 0), entries);
  assert.equal(addMember([...entries, ...entries, ...entries, ...entries], entries[0]).length, 4);
  assert.deepEqual(draftPayload(added)[1].good_at, []);
  assert.equal(draftChanged(added, original), true);
  assert.equal(goodAtError(draftPayload(added)), '');
  assert.match(goodAtError([{ ...original[0], good_at: ['api', 'API'] }]), /repita/);
  assert.match(goodAtError([{ ...original[0], good_at: ['<img>'] }]), /apenas letras/);
  assert.match(goodAtError([{ ...original[0], good_at: Array(6).fill('a') }]), /máximo/);
});
