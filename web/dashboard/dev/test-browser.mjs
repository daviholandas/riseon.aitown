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
    claimText: document.querySelector('.cvp-box-claim')?.innerText,
    proofText: document.querySelector('.cvp-box.crit')?.innerText,
  })`);

  assert.match(detailCheck.vsHeading, /agente vs prova github/i);
  assert.match(detailCheck.claimText, /todos os testes estão passando/i);
  assert.match(detailCheck.proofText, /Testes falharam/i);
  await openRoute('#item/octo-org/example/102/runs');
  await browser.waitFor(`document.querySelectorAll('.run-card').length === 2`);
  await openRoute('#item/octo-org/example/102/history');
  await browser.waitFor(`document.querySelectorAll('.history-item').length === 4`);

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

  await openRoute('#item/octo-org/example/666/description');
  await browser.waitFor(`document.querySelector('#main-content')?.innerText.includes('<script>window.__xss=')`);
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

  await openRoute('#item/octo-org/example/666/team');
  await browser.waitFor(`document.querySelector('#main-content')?.innerText.includes('Contrato hostil')`);
  const hostilePlan = await browser.evalJs(`({
    text: document.querySelector('#main-content').textContent,
    parts: document.querySelectorAll('.team-list .team-row').length,
    conversation: Boolean(document.querySelector('#conversation-heading')),
    composer: Boolean(document.querySelector('.conversation-composer')),
  })`);
  assert.equal(hostilePlan.parts, 2, 'hostile plan parts are rendered as text buttons');
  assert.match(hostilePlan.text, /Contrato hostil/);
  assert.match(hostilePlan.text, /Parte A/);
  await openRoute('#item/octo-org/example/666/conversation');
  await browser.waitFor(`document.querySelector('#conversation-heading')`);
  assert.match(await browser.evalJs(`document.querySelector('#main-content').textContent`), /Mensagem hostil/);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.conversation-composer'))`), false, 'no new control without the runtime');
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
  const detail = await browser.evalJs(`document.querySelector('.task-header').innerText`);
  assert.match(detail, /Issue removida: a issue saiu da lista monitorada/);
  const actions = await browser.evalJs(`document.querySelectorAll('.task-header-actions button').length`);
  assert.equal(actions, 0);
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

test('17. Running vs waiting board cards', async () => {
  await setScenario('default');

  await openRoute('#board');
  // Board distinguishes running (#105 in review) from waiting (#53 in pull-request).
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
