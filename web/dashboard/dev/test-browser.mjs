#!/usr/bin/env node
// Real-browser E2E tests against the local mock server using headless Chrome via CDP.
// Covers: strict CSP, login, overview ("Sua vez"), 7-column board + filters + move + 409 conflict,
// detail (agent claim vs proof), create item, XSS resistance, empty/error/stale states, SSE, theme.

import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

let mock;
let browser;
let baseUrl;

async function setScenario(scenario) {
  const res = await fetch(`${baseUrl}/__dev/scenario`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ scenario }),
  });
  assert.equal(res.status, 200);
}

// openRoute loads the app again on a route. A change of only the hash fires no load event, so goto alone would wait
// forever.
async function openRoute(hash) {
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/${hash}`);
}

test.before(async () => {
  mock = createMockServer({ scenario: 'default', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  const addr = mock.server.address();
  baseUrl = `http://127.0.0.1:${addr.port}`;
  browser = await launchBrowser();
  await browser.setViewport(1440, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('1. Login flow, strict CSP compliance, and Overview ("Sua vez" first)', async () => {
  await browser.goto(`${baseUrl}/#overview`);
  await browser.waitFor(`document.querySelector('#login-password')`);

  // Record any CSP violations on the page
  await browser.evalJs(`
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__cspViolations.push(e.violatedDirective + ':' + e.blockedURI);
    });
  `);

  // Wrong password -> 401 message
  await browser.evalJs(`(() => {
    const inp = document.querySelector('#login-password');
    inp.value = 'wrong-pass';
    document.querySelector('form button[type="submit"]').click();
  })()`);
  await browser.waitFor(`document.querySelector('.form-error:not([hidden])')`);
  const errText = await browser.evalJs(`document.querySelector('.form-error').textContent`);
  assert.match(errText, /incorreta/i);

  // Correct password -> enters dashboard
  await browser.evalJs(`(() => {
    const inp = document.querySelector('#login-password');
    inp.value = 'factory-dev';
    document.querySelector('form button[type="submit"]').click();
  })()`);
  await browser.waitFor(`document.querySelector('#owner-turn-heading')`);

  const cspViolations = await browser.evalJs(`window.__cspViolations`);
  assert.deepEqual(cspViolations, []);
});

test('3. Item detail: agent claim vs verified proof & create item', async () => {
  await setScenario('default');
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/102'`);
  await browser.waitFor(`document.querySelector('#vs-heading')`);

  const detailCheck = await browser.evalJs(`({
    vsHeading: document.querySelector('#vs-heading')?.textContent,
    claimText: document.querySelector('.vs-card-claim')?.innerText,
    proofText: document.querySelector('.vs-card-proof-crit')?.innerText,
    runsCount: document.querySelectorAll('.run-card').length,
    eventsCount: document.querySelectorAll('.timeline-item').length,
  })`);

  assert.match(detailCheck.vsHeading, /agente disse.*provado/i);
  assert.match(detailCheck.claimText, /todos os testes estão passando/i);
  assert.match(detailCheck.proofText, /Testes falharam/i);
  assert.equal(detailCheck.runsCount, 2);
  assert.equal(detailCheck.eventsCount, 4);

  // Create item flow (via the sidebar)
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-new-item"]').click();`);
  await browser.waitFor(`document.querySelector('#new-item-title')`);
  await browser.evalJs(`
    document.querySelector('#new-item-title').value = 'Nova feature via teste E2E';
    document.querySelector('#new-item-body').value = 'Critério **obrigatório**';
    document.querySelector('dialog form button[type="submit"]').click();
  `);
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('[data-stage="backlog"]')`);
  await browser.evalJs(`document.querySelector('[data-stage="backlog"]').click()`);
  await browser.waitFor(`document.body.innerText.includes('Nova feature via teste E2E')`);
});

test('4. XSS resistance with malicious scenario', async () => {
  await setScenario('malicious');
  await browser.evalJs(`window.__xss = undefined; window.location.hash = '#item/octo-org/example/666'`);
  await browser.waitFor(`document.querySelector('#detail-title')`);

  const xssAudit = await browser.evalJs(`(() => {
    const main = document.querySelector('#main-content');
    const scripts = main.querySelectorAll('script, iframe, object, embed').length;
    const links = Array.from(main.querySelectorAll('a')).map((a) => a.getAttribute('href') || '');
    const unsafeLinks = links.filter((h) => !h.startsWith('https://'));
    return {
      xssFlag: window.__xss,
      scripts,
      links,
      unsafeLinks,
      hasEscapedPayload: main.innerText.includes('<script>window.__xss='),
    };
  })()`);

  assert.equal(xssAudit.xssFlag, undefined, 'No XSS payload may execute');
  assert.equal(xssAudit.scripts, 0, 'No script/iframe elements may be injected');
  assert.deepEqual(xssAudit.unsafeLinks, [], 'Only https:// links may exist in DOM');
  assert.equal(xssAudit.links.includes('https://example.com/seguro'), true);
  assert.equal(xssAudit.hasEscapedPayload, true);

  const hostilePlan = await browser.evalJs(`({
    text: document.querySelector('#main-content').textContent,
    parts: document.querySelectorAll('.part-node').length,
    conversation: Boolean(document.querySelector('#conversation-heading')),
    composer: Boolean(document.querySelector('.conversation-composer')),
  })`);
  assert.equal(hostilePlan.parts, 2, 'hostile plan parts are rendered as text buttons');
  assert.match(hostilePlan.text, /Contrato hostil/);
  assert.match(hostilePlan.text, /Parte A/);
  assert.match(hostilePlan.text, /Mensagem hostil/);
  assert.equal(hostilePlan.conversation, true);
  assert.equal(hostilePlan.composer, false, 'no new control without the runtime');
});

test('5. Empty state, null -> "sem dados", stale/error state, SSE, and theme toggle', async () => {
  // Empty scenario -> metrics show "sem dados"
  await setScenario('empty');
  await browser.evalJs(`window.location.hash = '#metrics'`);
  await browser.waitFor(`document.querySelector('.hero-metric-num')?.textContent === 'sem dados'`);

  // Error/stale scenario -> stale banner on board + error panel on agents
  await setScenario('error');
  await browser.evalJs(`window.location.hash = '#agents'`);
  await browser.waitFor(`document.querySelector('.alert-banner-crit') && document.querySelector('.state-error')`);

  // Theme toggle (via the sidebar)
  const beforeTheme = await browser.evalJs(`document.documentElement.getAttribute('data-theme')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-theme"]').click();`);
  const afterTheme = await browser.evalJs(`document.documentElement.getAttribute('data-theme')`);
  assert.notEqual(beforeTheme, afterTheme);

  // Verify zero console/page errors and zero CSP violations across entire run
  const cspViolations = await browser.evalJs(`window.__cspViolations || []`);
  assert.deepEqual(cspViolations, [], 'Zero CSP violations expected');
  assert.deepEqual(browser.pageErrors, [], 'Zero uncaught page errors expected');
});

test('9. a removed issue is shown as removed on the board and detail', async () => {
  await setScenario('history');
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('[data-stage="backlog"]')`);
  await browser.evalJs(`document.querySelector('[data-stage="backlog"]').click()`);
  await browser.waitFor(`document.querySelector('.board-card[data-number="202"]')`);
  const card = await browser.evalJs(`document.querySelector('.board-card[data-number="202"]').innerText`);
  assert.match(card, /ISSUE REMOVIDA/);

  await browser.evalJs(`window.location.hash = '#item/octo-org/example/202'`);
  await browser.waitFor(`document.querySelector('#detail-title')`);
  const detail = await browser.evalJs(`document.querySelector('.detail-header').innerText`);
  assert.match(detail, /Issue removida: a issue saiu da lista monitorada/);
  const actions = await browser.evalJs(`document.querySelectorAll('.detail-header .action-bar button').length`);
  assert.equal(actions, 0);
});

test('approval shows the exact issue text and rejects a change while the dialog is open', async () => {
  await setScenario('default');
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/101'`);
  const move = `Array.from(document.querySelectorAll('.action-bar button')).find((b) => b.textContent.includes('Pronto'))`;
  await browser.waitFor(move);
  await browser.evalJs(`${move}.click()`);
  await browser.waitFor(`document.querySelector('.approval-preview')?.textContent.includes('CSV UTF-8')`);
  const response = await fetch(`${baseUrl}/__dev/trigger-sse`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mutateTitle: 'Versão nova do extrato' }),
  });
  assert.equal(response.status, 200);
  await browser.evalJs(`document.querySelector('.modal-actions .btn-primary').click()`);
  await browser.waitFor(`document.body.innerText.includes('Leia a versão atual antes de aprovar')`);
  await browser.waitFor(`document.querySelector('#detail-title')?.textContent === 'Versão nova do extrato'`);
  assert.ok(await browser.evalJs(`Boolean(${move})`));
});

test('11. Agents model editor shows catalog, tests entries, confirms untested save, saves, and restores default', async () => {
  await setScenario('default');
  await browser.evalJs(`window.location.hash = '#agents'`);
  await browser.waitFor(`document.querySelector('[data-role="reviewer"] [data-focus-key="model-edit-reviewer"]')`);

  const bodyText = await browser.evalJs(`document.body.innerText`);
  assert.match(bodyText, /Catálogo de provedores/);
  assert.match(bodyText, /Personalizado/);
  assert.match(bodyText, /próxima execução/);

  // Enter edit mode for Reviewer
  await browser.evalJs(`document.querySelector('[data-focus-key="model-edit-reviewer"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="model-save-reviewer"]')`);

  // Reviewer only offers Z.AI and Kilo
  const options = await browser.evalJs(`Array.from(document.querySelectorAll('#model-provider-reviewer-0 option')).map((o) => o.value)`);
  assert.deepEqual(options, ['zai', 'kilo']);

  // Click Test and verify per-entry result chip
  await browser.evalJs(`document.querySelector('[data-focus-key="model-test-reviewer"]').click()`);
  await browser.waitFor(`document.querySelector('[data-role="reviewer"]').innerText.includes('respondeu')`);

  // Save directly since all tested entries succeeded
  await browser.evalJs(`document.querySelector('[data-focus-key="model-save-reviewer"]').click()`);
  await browser.waitFor(`document.querySelector('[data-role="reviewer"] [data-focus-key="model-edit-reviewer"]')`);

  // Restore default with confirmation
  await browser.evalJs(`document.querySelector('[data-focus-key="model-quick-reset-reviewer"]').click()`);
  await browser.waitFor(`document.querySelector('#confirm-title')`);
  await browser.evalJs(`document.querySelector('.modal-actions .btn-primary').click()`);
  await browser.waitFor(`document.querySelector('[data-role="reviewer"]').innerText.includes('Padrão')`);
});

test('10. Mid-session 401 redirects to Login instead of looping SSE and clears memory', async () => {
  await setScenario('default');
  await browser.evalJs(`window.location.hash = '#metrics'`);
  await browser.waitFor(`document.querySelector('.hero-metric-num')`);
  await browser.evalJs(`window.location.hash = '#agents'`);
  await browser.waitFor(`document.querySelector('.agent-card')`);

  // Expire session on server and drop SSE
  const res = await fetch(`${baseUrl}/__dev/expire-session`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({}),
  });
  assert.equal(res.status, 200);

  // Must automatically transition to login screen without user clicking anything
  await browser.waitFor(`document.querySelector('#login-password')`, 5000);

  // Verify in-memory state cleared. The state is inside the bundle; main.tsx exposes it for this check.
  const cleared = await browser.evalJs(`(() => {
    const state = window.__factoryState;
    return {
      board: state.board.data,
      agents: state.agents.data,
      metrics: state.metrics.data,
      projects: state.projects.data,
      detail: state.detail.data,
    };
  })()`);
  assert.deepEqual(cleared, {
    board: null,
    agents: null,
    metrics: null,
    projects: null,
    detail: null,
  });
});

test('16. Pull-request owner merge notice, pending keeps details open, and phone width', async () => {
  await setScenario('default');

  // Board card shows waiting-for-owner merge status
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('[data-stage="pull-request"]')`);
  await browser.evalJs(`document.querySelector('[data-stage="pull-request"]').click()`);
  await browser.waitFor(`document.querySelector('.board-card[data-number="53"]')`);
  assert.match(await browser.evalJs(`document.querySelector('.board-card[data-number="53"]').innerText`), /Aguardando você \(merge do PR\)/);

  // Item detail on 390px phone: merge notice visible
  await browser.setViewport(390, 844, true);
  await browser.evalJs(`window.location.hash = '#item/octo-org/billing-api/53'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-53-1"] .run-details-summary')`);
  const closedState = await browser.evalJs(`({
    notice: document.querySelector('.awaiting-merge-note')?.innerText || '',
    prHref: document.querySelector('.awaiting-merge-note a')?.getAttribute('href') || '',
    docOverflow: document.documentElement.scrollWidth - window.innerWidth,
  })`);
  assert.match(closedState.notice, /Aguardando você: revise e faça o merge do PR #207 no GitHub\./);
  assert.equal(closedState.prHref, 'https://github.com/octo-org/billing-api/pull/207');
  assert.ok(closedState.docOverflow <= 1, `Phone 390px overflow: ${closedState.docOverflow}px`);

  // Open details -> stays open on 390px phone
  await browser.evalJs(`document.querySelector('[data-run-id="run-53-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-53-1"] .run-details[open]')`);
  const openState = await browser.evalJs(`({
    isOpen: Boolean(document.querySelector('[data-run-id="run-53-1"] .run-details')?.open),
    docOverflow: document.documentElement.scrollWidth - window.innerWidth,
  })`);
  assert.equal(openState.isOpen, true);
  assert.ok(openState.docOverflow <= 1, `Phone 390px overflow with open details: ${openState.docOverflow}px`);

  // Pending move attempt / API error on #53 keeps opened <details> open
  await fetch(`${baseUrl}/__dev/action-control`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ delayMs: 250, errorStatus: 502, errorMessage: 'GitHub indisponível.' }),
  });
  await browser.evalJs(`Array.from(document.querySelectorAll('.action-bar button')).find((b) => b.textContent.includes('Backlog')).click()`);
  await browser.waitFor(`document.querySelector('.action-bar[aria-busy="true"]')`, 400);
  const openDuringPending = await browser.evalJs(`Boolean(document.querySelector('[data-run-id="run-53-1"] .run-details')?.open)`);
  assert.equal(openDuringPending, true, 'Opened details must stay open while action is pending');
  await browser.waitFor(`document.querySelector('.toast-error')?.textContent.includes('GitHub indisponível.')`, 2500);
  const openAfterError = await browser.evalJs(`Boolean(document.querySelector('[data-run-id="run-53-1"] .run-details')?.open)`);
  assert.equal(openAfterError, true, 'Opened details must stay open after action finishes');
  await fetch(`${baseUrl}/__dev/action-control`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ reset: true }),
  });
  await browser.setViewport(1440, 900, false);
});

test('17. Running vs waiting board cards and close task dialog (open, cancel, confirm, PR option)', async () => {
  await setScenario('default');

  // Board distinguishes running (#105 in review) from waiting (#53 in pull-request).
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('[data-stage="pull-request"]')`);
  await browser.evalJs(`document.querySelector('[data-stage="pull-request"]').click()`);
  await browser.waitFor(`document.querySelector('.board-card[data-number="53"]')`);
  const waitingCheck = await browser.evalJs(`({
    waitingHasLive: Boolean(document.querySelector('.board-card[data-number="53"] .af-seg-live')),
    waitingText: document.querySelector('.board-card[data-number="53"] .board-card-status')?.innerText || '',
  })`);
  assert.equal(waitingCheck.waitingHasLive, false, 'waiting card #53 must not glow');
  assert.match(waitingCheck.waitingText, /Aguardando você/);

  await browser.evalJs(`document.querySelector('[data-stage="review"]').click()`);
  await browser.waitFor(`document.querySelector('.board-card[data-number="105"]')`);
  const runningCheck = await browser.evalJs(`({
    runningHasLive: Boolean(document.querySelector('.board-card[data-number="105"] .af-seg-live')),
    runningRepo: document.querySelector('.board-card[data-number="105"]')?.dataset?.repo || '',
  })`);
  assert.equal(runningCheck.runningHasLive, true, 'running card #105 must glow');

  // Open detail of #105 (running with open PR #206).
  await browser.evalJs(`document.querySelector('.board-card[data-number="105"] .board-card-title').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="close-task"]')`);

  // Open close dialog, check honest warning and absence of GitHub jargon.
  await browser.evalJs(`document.querySelector('[data-focus-key="close-task"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open] #close-task-title')`);
  const dialogText = await browser.evalJs(`document.querySelector('dialog[open]').innerText`);
  assert.match(dialogText, /trabalho que o agente ainda não entregou será perdido/);
  for (const jargon of ['stage:done', 'not_planned', 'label sensitive', 'completed']) {
    assert.equal(dialogText.includes(jargon), false, `close dialog must not contain jargon "${jargon}"`);
  }

  // Cancel keeps dialog closed and item open.
  await browser.evalJs(`Array.from(document.querySelectorAll('dialog[open] .modal-actions button')).find((b) => b.textContent.trim() === 'Cancelar').click()`);
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  assert.ok(await browser.evalJs(`Boolean(document.querySelector('[data-focus-key="close-task"]'))`), 'item must stay open after cancel');

  // Reopen, check optional PR close checkbox, confirm.
  await browser.evalJs(`document.querySelector('[data-focus-key="close-task"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open] #close-task-pr')`);
  await browser.evalJs(`
    document.querySelector('dialog[open] #close-task-pr').click();
    Array.from(document.querySelectorAll('dialog[open] .modal-actions button')).find((b) => b.textContent.includes('Encerrar task')).click();
  `);
  await browser.waitFor(`document.querySelector('.closed-banner')`);
  const closedBannerText = await browser.evalJs(`document.querySelector('.closed-banner').innerText`);
  assert.match(closedBannerText, /Tarefa encerrada: Cancelada/);
  assert.match(closedBannerText, /O PR aberto foi fechado sem mesclar/);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('[data-focus-key="close-task"]'))`), false, 'Encerrar task button must disappear after closing');
});

test('runtime: Agentes screen shows CLIs and logins, edits the order of a role and tests it', async () => {
  await setScenario('runtime');
  await openRoute('#agents');
  await browser.waitFor(`document.querySelector('#login-password') || document.querySelector('[data-cli="claude"]')`);
  if (await browser.evalJs(`Boolean(document.querySelector('#login-password'))`)) {
    await browser.evalJs(`(() => {
      document.querySelector('#login-password').value = '${DEV_PASSWORD}';
      document.querySelector('form button[type="submit"]').click();
    })()`);
  }
  await browser.waitFor(`document.querySelector('[data-cli="claude"] .cli-command code')`);
  const claude = await browser.evalJs(`document.querySelector('[data-cli="claude"]').innerText`);
  assert.match(claude, /Fora da escolha/);
  assert.match(claude, /Sem login válido/);
  assert.match(claude, /aitown agent login claude/);
  assert.match(claude, /estação de trabalho/);
  assert.equal(await browser.evalJs(`document.querySelectorAll('input[type="password"], [data-cli] input').length`), 0, 'the screen never asks for a credential');
  const engineer = await browser.evalJs(`document.querySelector('[data-role="engineer"]').innerText`);
  assert.match(engineer, /Principal[\s\S]*Claude Code[\s\S]*Reserva 1[\s\S]*Codex/);
  assert.match(engineer, /ainda não foi testado/);

  // Reorder with the keyboard-reachable buttons, test the first choice and save.
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-edit-engineer"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="agent-save-engineer"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-down-engineer-0"]').click()`);
  await browser.waitFor(`document.querySelector('#agent-cli-engineer-0').value === 'codex'`);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-test-engineer-0"]').click()`);
  await browser.waitFor(`document.querySelector('[data-role="engineer"]').innerText.includes('codex respondeu.')`);

  // A background update keeps the draft.
  await browser.evalJs(`document.querySelector('[data-focus-key="agents-refresh"]').click()`);
  await new Promise((resolve) => setTimeout(resolve, 300));
  assert.equal(await browser.evalJs(`document.querySelector('#agent-cli-engineer-0').value`), 'codex');

  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-engineer"]').click()`);
  await browser.waitFor(`document.querySelector('#confirm-title')`);
  await browser.evalJs(`document.querySelector('.modal-actions .btn-primary').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="agent-edit-engineer"]')`);
  const saved = await browser.evalJs(`document.querySelector('[data-role="engineer"] .model-chain-list').innerText`);
  assert.match(saved, /Principal[\s\S]*Codex[\s\S]*Reserva 1[\s\S]*Claude Code/);

  await browser.setViewport(360, 780, true);
  assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= window.innerWidth`), true, 'no horizontal scroll on a phone');
  await browser.setViewport(1440, 900, false);
});

test('orchestration: plan graph, approval summary, part selection, runs and responsive widths', async () => {
  await setScenario('orchestration');
  await browser.setViewport(1440, 900, false);
  await openRoute('#item/octo-org/example/502');
  await browser.waitFor(`document.querySelectorAll('.part-node').length === 5 && document.querySelector('#lead-turns-heading')`);
  await browser.evalJs(`
    window.__orchCsp = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__orchCsp.push(e.violatedDirective + ':' + e.blockedURI);
    });
  `);

  const summary = await browser.evalJs(`(() => {
    const approval = document.querySelector('.plan-approval');
    const levels = Array.from(document.querySelectorAll('.plan-level')).map((level) => {
      const r = level.getBoundingClientRect();
      return { left: r.left, right: r.right, top: r.top, bottom: r.bottom };
    });
    const nodes = Array.from(document.querySelectorAll('.part-node'));
    const chips = Array.from(document.querySelectorAll('.plan-graph .part-state-chip'));
    return {
      approvalText: approval?.innerText || '',
      levels,
      nodes: nodes.length,
      nodeIds: nodes.map((n) => n.dataset.partId),
      chipIcons: chips.filter((c) => c.querySelector('svg')).length,
      chipTexts: chips.map((c) => c.innerText.trim()),
      graphText: document.querySelector('.plan-graph')?.innerText || '',
      turnsText: document.querySelector('.lead-turns-card')?.innerText || '',
      warnings: document.querySelector('.plan-warnings')?.innerText || '',
      pageText: document.querySelector('#main-content').innerText,
    };
  })()`);
  assert.equal(summary.nodes, 5);
  assert.equal(summary.chipIcons, 5, 'each part state shows an icon and a text');
  assert.equal(summary.chipTexts.every((t) => t.length > 0), true);
  assert.deepEqual(summary.levels.length, 2);
  assert.ok(summary.levels[0].right < summary.levels[1].left, 'dependency levels are placed left to right');
  assert.match(summary.approvalText, /Criar a API de relatórios/);
  assert.match(summary.approvalText, /Claude Code · anthropic \/ claude-sonnet-5-6/);
  assert.match(summary.approvalText, /Orçamento total das partes: 145\.000 tokens/);
  assert.ok(summary.approvalText.indexOf('Criar a API de relatórios') < summary.approvalText.indexOf('Montar a tela do relatório'));
  assert.match(summary.graphText, /Aguarda: Criar a API de relatórios/);
  assert.match(summary.graphText, /Agente da ordem configurada/);
  assert.match(summary.warnings, /podem alterar os mesmos arquivos/);
  assert.match(summary.turnsText, /Decisões do Lead/);
  assert.match(summary.turnsText, /Coordenador/);
  assert.match(summary.turnsText, /Recusada: O agente escolhido não está disponível para o papel Engineer\./);
  assert.match(summary.turnsText, /Aguardar a API|Aguarde a API ficar pronta/);

  // Selecting a part shows its detail, keeps the aria-pressed state, and restores keyboard focus.
  await browser.evalJs(`(() => {
    const node = document.querySelector('[data-part-id="front"]');
    node.focus();
    node.click();
  })()`);
  await browser.waitFor(`document.querySelector('.part-node.is-selected[data-part-id="front"]')`);
  const selected = await browser.evalJs(`({
    pressed: document.querySelector('[data-part-id="front"]').getAttribute('aria-pressed'),
    focusedPart: document.activeElement?.dataset?.partId || '',
    detail: document.querySelector('.part-detail').innerText,
  })`);
  assert.equal(selected.focusedPart, 'front');
  assert.equal(selected.pressed, 'true');
  assert.match(selected.detail, /Montar a tela do relatório/);
  assert.match(selected.detail, /Tarefa/);
  assert.match(selected.detail, /Arquivos/);
  assert.match(selected.detail, /Critérios de aceite/);
  assert.match(selected.detail, /Última decisão do Lead/);
  assert.match(selected.detail, /7\.000|0 de 40\.000 tokens/);

  // 1024 and 390 widths: no horizontal page scroll; phone shows the graph as a vertical list.
  await browser.setViewport(1024, 768, false);
  assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= window.innerWidth + 1`), true, 'no page overflow at 1024');
  const at1024 = await browser.evalJs(`(() => {
    const levels = Array.from(document.querySelectorAll('.plan-level')).map((l) => l.getBoundingClientRect());
    return { direction: getComputedStyle(document.querySelector('.plan-graph')).flexDirection, firstRight: levels[0].right, secondLeft: levels[1].left };
  })()`);
  assert.equal(at1024.direction, 'row');

  await browser.setViewport(390, 844, true);
  const at390 = await browser.evalJs(`(() => {
    const levels = Array.from(document.querySelectorAll('.plan-level')).map((l) => l.getBoundingClientRect());
    return {
      direction: getComputedStyle(document.querySelector('.plan-graph')).flexDirection,
      firstBottom: levels[0].bottom,
      secondTop: levels[1].top,
      noOverflow: document.documentElement.scrollWidth <= window.innerWidth + 1,
    };
  })()`);
  assert.equal(at390.direction, 'column');
  assert.ok(at390.secondTop >= at390.firstBottom, 'phone lists levels in order, stacked');
  assert.equal(at390.noOverflow, true, 'no page overflow at 390');
  await browser.setViewport(1440, 900, false);
  assert.deepEqual(await browser.evalJs(`window.__orchCsp || []`), [], 'no CSP violations on the plan page');

  // One-part plan: no graph, but the part detail and approval summary are shown.
  await openRoute('#item/octo-org/example/501');
  await browser.waitFor(`document.querySelector('#plan-approval-heading') && document.querySelector('.part-detail')`);
  const onePart = await browser.evalJs(`({
    graph: Boolean(document.querySelector('.plan-graph')),
    approvalItems: document.querySelectorAll('.plan-approval-item').length,
    detail: document.querySelector('.part-detail').innerText,
  })`);
  assert.equal(onePart.graph, false);
  assert.equal(onePart.approvalItems, 1);
  assert.match(onePart.detail, /Exportar o extrato em CSV/);

  // Twenty parts: graph has all parts, selecting p04 reuses the run view.
  await openRoute('#item/octo-org/example/503');
  await browser.waitFor(`document.querySelectorAll('.part-node').length === 20 && document.querySelector('.part-runs')`);
  const twenty = await browser.evalJs(`({
    nodes: document.querySelectorAll('.part-node').length,
    levels: document.querySelectorAll('.plan-level').length,
    running: Array.from(document.querySelectorAll('.part-state-chip')).filter((c) => c.innerText.includes('Em execução')).length,
    queued: Array.from(document.querySelectorAll('.part-node-waits')).filter((c) => c.innerText.includes('Na fila')).length,
    graphOverflow: document.querySelector('.plan-graph').scrollWidth > document.querySelector('.plan-graph').clientWidth,
    pageOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
  })`);
  assert.equal(twenty.nodes, 20);
  assert.equal(twenty.levels, 4);
  assert.equal(twenty.running, 2);
  assert.equal(twenty.queued, 1);
  assert.equal(twenty.pageOverflow, false, 'wide graph scrolls inside its own box, not the page');
  await browser.evalJs(`document.querySelector('[data-part-id="p04"]').click()`);
  await browser.waitFor(`document.querySelector('.part-node.is-selected[data-part-id="p04"]')`);
  await browser.waitFor(`document.querySelector('.part-detail')?.innerText.includes('Relatório mensal pronto com testes passando.')`);
  await browser.evalJs(`document.querySelector('.part-detail .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.part-detail .step-timeline')`);
  const partRun = await browser.evalJs(`document.querySelector('.part-detail').innerText`);
  assert.match(partRun, /Execuções da parte \(1\)/);
  assert.match(partRun, /Relatório mensal pronto com testes passando\./);
  assert.match(partRun, /Ver detalhes técnicos/);

  // Failed part, conflict while joining, and a waiting part with its reason.
  await openRoute('#item/octo-org/example/504');
  await browser.waitFor(`document.querySelectorAll('.part-node').length === 2`);
  await browser.evalJs(`document.querySelector('[data-part-id="migracao"]').click()`);
  await browser.waitFor(`document.querySelector('.part-node.is-selected[data-part-id="migracao"]') && document.querySelector('.run-card-failed')`);
  const failedText = await browser.evalJs(`document.querySelector('.plan-section').innerText`);
  assert.match(failedText, /Falhou/);
  assert.match(failedText, /O agente não entregou a parte depois de três voltas\./);
  assert.match(failedText, /Devolvi a parte duas vezes/);
  assert.match(failedText, /3 devoluções/);
  await browser.evalJs(`document.querySelector('.part-detail .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.part-detail .step-timeline')?.innerText.includes('Rodar testes de fuso')`);

  await openRoute('#item/octo-org/example/505');
  await browser.waitFor(`document.querySelectorAll('.part-node').length === 3`);
  await browser.evalJs(`document.querySelector('[data-part-id="web"]').click()`);
  await browser.waitFor(`document.querySelector('.part-node.is-selected[data-part-id="web"]') && document.querySelector('.run-card-live')`);
  const conflictText = await browser.evalJs(`document.querySelector('#main-content').innerText`);
  assert.match(conflictText, /Unindo/);
  assert.match(conflictText, /Resolvendo conflito de merge em internal\/reports\/csv\.go/);
  assert.match(conflictText, /Conflito ao unir a parte "web"/);
  assert.match(conflictText, /A parte já foi unida e não pode ser parada\./);

  await openRoute('#item/octo-org/example/506');
  await browser.waitFor(`document.querySelectorAll('.part-node').length === 3`);
  const waitingText = await browser.evalJs(`document.querySelector('.plan-graph').innerText`);
  assert.match(waitingText, /Na fila: Sem memória livre no servidor agora/);
  await browser.evalJs(`document.querySelector('[data-part-id="calculo"]').click()`);
  await browser.waitFor(`document.querySelector('.part-node.is-selected[data-part-id="calculo"]')`);
  const waitingDetail = await browser.evalJs(`document.querySelector('.part-detail').innerText`);
  assert.match(waitingDetail, /Na fila: Sem memória livre no servidor agora/);

  // Long texts wrap inside the cards at desktop and phone widths.
  await openRoute('#item/octo-org/example/507');
  await browser.waitFor(`document.querySelectorAll('.part-node').length === 2`);
  assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= window.innerWidth + 1`), true);
  await browser.setViewport(390, 844, true);
  assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= window.innerWidth + 1`), true, 'long texts never widen the page on a phone');
  await browser.setViewport(1440, 900, false);
});

test('Factory health: sections, asking for an investigation, hostile text, and a phone width', async () => {
  await setScenario('default');
  await browser.setViewport(390, 844, true);
  await openRoute('#health');
  await browser.waitFor(`document.querySelector('#health-open-heading')`);
  const titles = await browser.evalJs(`Array.from(document.querySelectorAll('main h2')).map((h) => h.textContent)`);
  assert.deepEqual(titles, ['Aguardam você', 'Abertos agora', 'O que o Housekeeper encontrou', 'Reparado sozinho']);
  const overflow = () => browser.evalJs(`document.documentElement.scrollWidth - window.innerWidth`);
  assert.ok((await overflow()) <= 0, 'no horizontal scroll on a phone');
  await browser.evalJs(`document.querySelector('.health-ask[data-fingerprint="aaaa000000000002"]').click()`);
  await browser.waitFor(`document.querySelector('article[data-fingerprint="aaaa000000000002"]')?.textContent.includes('Na fila')`);

  await setScenario('malicious');
  await openRoute('#health');
  await browser.waitFor(`document.querySelector('#health-cases-heading')`);
  const hostile = await browser.evalJs(
    `({ xss: Boolean(window.__xss), images: document.querySelectorAll('main img').length,
        links: Array.from(document.querySelectorAll('main a')).map((a) => a.getAttribute('href')) })`,
  );
  assert.equal(hostile.xss, false);
  assert.equal(hostile.images, 0);
  assert.ok(hostile.links.every((href) => href.startsWith('https://')), String(hostile.links));
  assert.deepEqual(browser.pageErrors, []);
  await browser.setViewport(1440, 900, false);
});
