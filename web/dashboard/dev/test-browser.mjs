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

  // Verify "Sua vez" appears before "Em andamento"
  const headingOrder = await browser.evalJs(`
    Array.from(document.querySelectorAll('main h2')).map((h) => h.textContent.trim())
  `);
  assert.equal(headingOrder[0], 'Sua vez');
  assert.equal(headingOrder[1], 'Em andamento');

  // Verify terminology: never "ideia" or "ideias"
  const fullText = await browser.evalJs(`document.body.innerText.toLowerCase()`);
  assert.equal(/\bideias?\b/.test(fullText), false, 'UI must use "features", never "ideias"');

  // Production card only has an https:// external link
  const prodHref = await browser.evalJs(`
    document.querySelector('a[href*="octo-org/deploy/pull/52"]')?.getAttribute('href')
  `);
  assert.equal(prodHref, 'https://github.com/octo-org/deploy/pull/52');

  const cspViolations = await browser.evalJs(`window.__cspViolations`);
  assert.deepEqual(cspViolations, []);
});

test('2. Kanban board: 8 columns, filters, move with confirmation, and 409 conflict', async () => {
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelectorAll('.kanban-col').length === 8`);

  const colTitles = await browser.evalJs(`
    Array.from(document.querySelectorAll('.kanban-col-title')).map((el) => el.textContent.trim())
  `);
  assert.deepEqual(colTitles, [
    'Backlog',
    'Refinamento',
    'Pronto',
    'Em desenvolvimento',
    'Code review',
    'Pull request',
    'Homologação',
    'Concluído',
  ]);

  // Filter by repo WITH real focus -> must filter AND keep focus on select
  await browser.evalJs(`(() => {
    const sel = document.querySelector('#filter-repo');
    sel.focus();
    sel.value = 'octo-org/example';
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  await browser.waitFor(`document.querySelectorAll('.kanban-card').length === 6`, 2000);
  assert.equal(await browser.evalJs(`document.activeElement?.id`), 'filter-repo');

  // Filter by type WITH real focus -> 3 features in octo-org/example, focus preserved
  await browser.evalJs(`(() => {
    const sel = document.querySelector('#filter-type');
    sel.focus();
    sel.value = 'feature';
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  await browser.waitFor(`document.querySelectorAll('.kanban-card').length === 3`, 2000);
  assert.equal(await browser.evalJs(`document.activeElement?.id`), 'filter-type');

  // Filter by priority WITH real focus -> 1 high-priority feature (#101), focus preserved
  await browser.evalJs(`(() => {
    const sel = document.querySelector('#filter-priority');
    sel.focus();
    sel.value = 'high';
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  await browser.waitFor(`document.querySelectorAll('.kanban-card').length === 1`, 2000);
  assert.equal(await browser.evalJs(`document.activeElement?.id`), 'filter-priority');

  // Background SSE arriving while #filter-priority remains focused after choice must render immediately (not stall)
  const sseRes = await fetch(`${baseUrl}/__dev/trigger-sse`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mutateTitle: 'SSE com select focado' }),
  });
  assert.equal(sseRes.status, 200);
  await browser.waitFor(`document.body.innerText.includes('SSE com select focado')`, 2000);
  assert.equal(await browser.evalJs(`document.activeElement?.id`), 'filter-priority');

  // Reset filters -> all 9 cards return
  await browser.evalJs(`
    Array.from(document.querySelectorAll('.filter-bar button')).find((b) => b.textContent.includes('Limpar')).click();
  `);
  await browser.waitFor(`document.querySelectorAll('.kanban-card').length === 9`, 2000);

  // Move item #101 (refining -> ready) via keyboard/mobile Move button + confirmation dialog
  await browser.evalJs(`
    document.querySelector('.kanban-card[data-number="101"] button[aria-label*="Mover"]').click();
  `);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  await browser.evalJs(`
    Array.from(document.querySelectorAll('.move-option-btn')).find((b) => b.textContent.includes('Pronto')).click();
  `);
  // Confirmation modal must appear because moving to 'ready' releases work
  await browser.waitFor(`document.querySelector('#confirm-title')`);
  await browser.evalJs(`
    document.querySelector('.modal-actions .btn-primary').click();
  `);
  await browser.waitFor(`document.querySelector('.kanban-col[data-stage="ready"] .kanban-card[data-number="101"]')`);

  // 409 Conflict scenario: attempt move -> shows 409 toast and reloads board
  await setScenario('conflict');
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.kanban-col[data-stage="refining"] .kanban-card[data-number="101"]')`);
  await browser.evalJs(`
    document.querySelector('.kanban-card[data-number="101"] button[aria-label*="Mover"]').click();
  `);
  await browser.waitFor(`document.querySelector('.move-option-btn')`);
  await browser.evalJs(`
    Array.from(document.querySelectorAll('.move-option-btn')).find((b) => b.textContent.includes('Pronto')).click();
  `);
  await browser.waitFor(`document.querySelector('#confirm-title')`);
  await browser.evalJs(`document.querySelector('.modal-actions .btn-primary').click()`);
  await browser.waitFor(`document.querySelector('.toast-error')?.textContent.includes('já mudou de etapa')`);
  const toastText = await browser.evalJs(`document.querySelector('.toast-error').textContent`);
  assert.equal(toastText.includes('409'), false, 'Toast message should not expose raw HTTP 409 jargon');
  // Board reloaded with item #101 in 'in-progress' (from conflict server state)
  await browser.waitFor(`document.querySelector('.kanban-col[data-stage="in-progress"] .kanban-card[data-number="101"]')`);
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

  // Create item flow
  await browser.evalJs(`
    Array.from(document.querySelectorAll('header button')).find((b) => b.textContent.includes('Novo item')).click();
  `);
  await browser.waitFor(`document.querySelector('#new-item-title')`);
  await browser.evalJs(`
    document.querySelector('#new-item-title').value = 'Nova feature via teste E2E';
    document.querySelector('#new-item-body').value = 'Critério **obrigatório**';
    document.querySelector('dialog form button[type="submit"]').click();
  `);
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  await browser.evalJs(`window.location.hash = '#board'`);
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

  // Theme toggle
  const beforeTheme = await browser.evalJs(`document.documentElement.getAttribute('data-theme')`);
  await browser.evalJs(`document.querySelector('header button[aria-label*="tema"]').click()`);
  const afterTheme = await browser.evalJs(`document.documentElement.getAttribute('data-theme')`);
  assert.notEqual(beforeTheme, afterTheme);

  // Verify zero console/page errors and zero CSP violations across entire run
  const cspViolations = await browser.evalJs(`window.__cspViolations || []`);
  assert.deepEqual(cspViolations, [], 'Zero CSP violations expected');
  assert.deepEqual(browser.pageErrors, [], 'Zero uncaught page errors expected');
});

test('6. SSE during drag, button focus, and mobile board scroll preserves all three', async () => {
  await setScenario('default');
  await browser.setViewport(390, 844, true);
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelectorAll('.kanban-col').length === 8`);
  const mobilePills = await browser.evalJs(`
    Array.from(document.querySelectorAll('.stage-pill')).map((el) => el.textContent.trim())
  `);
  assert.equal(mobilePills.length, 8);
  assert.match(mobilePills[5], /^Pull request \(1\)$/);

  // Focus a specific Move button and scroll the mobile Kanban board horizontally
  const beforeScroll = await browser.evalJs(`(() => {
    const board = document.querySelector('.kanban-board');
    board.scrollLeft = 420;
    const btn = document.querySelector('.kanban-card[data-number="101"] button[aria-label*="Mover"]');
    btn.focus();
    return Math.round(board.scrollLeft);
  })()`);
  assert.ok(beforeScroll > 200, `Expected board to scroll > 200, got ${beforeScroll}`);

  // Trigger SSE update while focused & scrolled
  const r1 = await fetch(`${baseUrl}/__dev/trigger-sse`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mutateTitle: 'Feature atualizada via SSE' }),
  });
  assert.equal(r1.status, 200);
  await browser.waitFor(`document.body.innerText.includes('Feature atualizada via SSE')`);

  const preserved = await browser.evalJs(`(() => {
    const board = document.querySelector('.kanban-board');
    const active = document.activeElement;
    return {
      scrollLeft: Math.round(board.scrollLeft),
      focusedLabel: active ? active.getAttribute('aria-label') : null,
    };
  })()`);
  assert.equal(preserved.scrollLeft, beforeScroll, `Expected board scrollLeft ${beforeScroll}, got ${preserved.scrollLeft}`);
  assert.match(String(preserved.focusedLabel || ''), /Mover item #101/, 'Focus on Move button must be preserved');

  // Now simulate an active drag on card #101 and fire an SSE update mid-drag
  await browser.evalJs(`(() => {
    const card = document.querySelector('.kanban-card[data-number="101"]');
    window.__draggedCardRef = card;
    card.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true }));
  })()`);

  const r2 = await fetch(`${baseUrl}/__dev/trigger-sse`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mutateTitle: 'Titulo durante arraste' }),
  });
  assert.equal(r2.status, 200);
  await new Promise((r) => setTimeout(r, 350));

  const duringDrag = await browser.evalJs(`({
    stillConnected: window.__draggedCardRef.isConnected,
    hasNewTitleYet: document.body.innerText.includes('Titulo durante arraste'),
  })`);
  assert.equal(duringDrag.stillConnected, true, 'Dragged card must NOT be removed from DOM during SSE');
  assert.equal(duringDrag.hasNewTitleYet, false, 'Render must be deferred until drag ends');

  // End drag -> deferred render flushes
  await browser.evalJs(`window.__draggedCardRef.dispatchEvent(new DragEvent('dragend', { bubbles: true }))`);
  await browser.waitFor(`document.body.innerText.includes('Titulo durante arraste')`);
  await browser.setViewport(1440, 900, false);
});

test('7. SSE disconnect and reconnect reloads changes made while offline', async () => {
  await setScenario('default');
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelectorAll('.kanban-col').length === 8`);
  await browser.waitFor(`document.querySelector('.sse-pill')?.textContent.includes('Ao vivo')`);

  const res = await fetch(`${baseUrl}/__dev/drop-sse`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mutateTitle: 'Alterado durante queda do SSE' }),
  });
  assert.equal(res.status, 200);

  // Wait for SSE to reconnect (backoff starts at 1.5s) and reload board automatically
  await browser.waitFor(`document.body.innerText.includes('Alterado durante queda do SSE')`, 6000);
});

test('8. Out-of-order board responses do not overwrite newer data with older response', async () => {
  await setScenario('default');
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelectorAll('.kanban-col').length === 8`);
  await new Promise((r) => setTimeout(r, 200));

  const qRes = await fetch(`${baseUrl}/__dev/queue-board-responses`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      responses: [
        { delayMs: 500, titleOverride: 'RESPOSTA_ANTIGA_ATRASADA' },
        { delayMs: 10, titleOverride: 'RESPOSTA_NOVA_RAPIDA' },
      ],
    }),
  });
  assert.equal(qRes.status, 200);

  // Trigger two refreshes ~40ms apart (first resolves at ~500ms, second at ~50ms)
  await browser.evalJs(`(() => {
    document.querySelector('header button[aria-label="Atualizar dados"]').click();
    setTimeout(() => {
      document.querySelector('header button[aria-label="Atualizar dados"]').click();
    }, 40);
  })()`);

  await browser.waitFor(`document.body.innerText.includes('RESPOSTA_NOVA_RAPIDA')`);
  // Wait past the 500ms slow response to ensure it does NOT overwrite the newer one
  await new Promise((r) => setTimeout(r, 650));
  const stillNew = await browser.evalJs(`document.body.innerText.includes('RESPOSTA_NOVA_RAPIDA') && !document.body.innerText.includes('RESPOSTA_ANTIGA_ATRASADA')`);
  assert.equal(stillNew, true, 'Older delayed response must be ignored');
});

test('9. accept_history needs its own confirmation and a removed issue is shown as removed', async () => {
  await setScenario('history');
  await browser.evalJs(`window.location.hash = '#overview'`);
  await browser.waitFor(`document.body.innerText.includes('Rotina de conciliação bancária')`);

  // The owner card offers the history acceptance, never the generic retry (which the server answers with 409).
  const labels = await browser.evalJs(`Array.from(document.querySelectorAll('.owner-card button')).map((b) => b.textContent.trim())`);
  assert.equal(labels.includes('Aceitar histórico'), true);
  assert.equal(labels.includes('Tentar novamente'), false);
  const reason = await browser.evalJs(`document.querySelector('.owner-card .inline-note')?.textContent || ''`);
  assert.match(reason, /histórico de labels/i);

  await browser.evalJs(`Array.from(document.querySelectorAll('.owner-card button')).find((b) => b.textContent.includes('Aceitar histórico')).click()`);
  await browser.waitFor(`document.querySelector('#confirm-title')`);
  const dialog = await browser.evalJs(`document.querySelector('#confirm-desc').textContent`);
  assert.match(dialog, /histórico atual de labels desta issue está correto/);
  await browser.evalJs(`document.querySelector('.modal-actions .btn-primary').click()`);

  // The mock only clears the history block for {"accept_history":true}: the card leaves "Sua vez".
  await browser.waitFor(`document.querySelectorAll('.owner-card').length === 0`, 5000);

  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.kanban-card[data-number="202"]')`);
  const card = await browser.evalJs(`document.querySelector('.kanban-card[data-number="202"]').innerText`);
  assert.match(card, /Issue removida/);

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

test('11. Run traces: problem panel, rejected format, provider switch, failed command, timeout, old run, endpoint error', async () => {
  // Log back in after test 10 expired session (hash navigation only; same-origin goto won't fire loadEventFired).
  await setScenario('traces');
  await browser.waitFor(`document.querySelector('#login-password')`);
  await browser.evalJs(`
    window.location.hash = '#item/octo-org/example/401';
    document.querySelector('#login-password').value = 'factory-dev';
    document.querySelector('form button[type="submit"]').click();
  `);
  await browser.waitFor(`document.querySelector('#problem-panel-heading')`);

  // Record CSP violations on this fresh navigation
  await browser.evalJs(`
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__cspViolations.push(e.violatedDirective + ':' + e.blockedURI);
    });
  `);

  // 1. Rejected format (#401): details CLOSED by default (no trace fetch until opened), problem panel visible, no duplicate reason
  await browser.evalJs(`
    window.__traceFetches = [];
    const __origFetch = window.fetch;
    window.fetch = (...args) => {
      const u = String(args[0]);
      if (u.includes('/runs/')) window.__traceFetches.push(u);
      return __origFetch(...args);
    };
  `);
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/401';`);
  await browser.waitFor(`document.querySelector('#problem-panel-heading') && document.querySelector('.run-details')`);
  await new Promise((r) => setTimeout(r, 200));
  const initial401 = await browser.evalJs(`(() => {
    const det = document.querySelector('.run-details');
    const panel = document.querySelector('.problem-panel')?.innerText || '';
    const main = document.querySelector('#main-content')?.innerText || '';
    const reason = 'A resposta do Lead foi rejeitada porque dois campos violaram o contrato.';
    return {
      isOpen: Boolean(det && det.open),
      traceFetches: window.__traceFetches.length,
      panel,
      hasCopyBtn: Array.from(document.querySelectorAll('button')).some((b) => b.textContent.includes('Copiar relatório')),
      hasRetryBtn: Array.from(document.querySelectorAll('.problem-panel button')).some((b) => b.textContent.includes('Tentar novamente')),
      hasOpenBtn: Array.from(document.querySelectorAll('.problem-panel button')).some((b) => b.textContent.includes('Ver detalhes técnicos')),
      reasonOccurrences: main.split(reason).length - 1,
    };
  })()`);
  assert.equal(initial401.isOpen, false, 'Technical details must start closed by default');
  assert.equal(initial401.traceFetches, 0, 'Trace must not be fetched until details are opened');
  assert.match(initial401.panel, /Lead/);
  assert.match(initial401.panel, /acceptance_criteria\[0\]/);
  assert.match(initial401.panel, /535 caracteres/);
  assert.equal(initial401.hasCopyBtn, true);
  assert.equal(initial401.hasRetryBtn, true);
  assert.equal(initial401.hasOpenBtn, true);
  assert.equal(initial401.reasonOccurrences, 1, 'Reason must not repeat on the page');

  // Open technical details via keyboard Enter on <summary> -> fetches trace and shows full rejected answer
  await browser.evalJs(`(() => {
    const s = document.querySelector('.run-details-summary');
    s.focus();
    s.click();
  })()`);
  await browser.waitFor(`document.querySelector('.step-timeline')`);
  const rejected = await browser.evalJs(`(() => {
    const main = document.querySelector('#main-content')?.innerText || '';
    return {
      isOpen: Boolean(document.querySelector('.run-details')?.open),
      traceFetches: window.__traceFetches.length,
      hasMessageStep: main.includes('"acceptance_criteria"'),
      hasValidando: document.querySelector('.problem-panel')?.innerText.includes('Validando resposta') || false,
    };
  })()`);
  assert.equal(rejected.isOpen, true);
  assert.ok(rejected.traceFetches >= 1, 'Opening details must fetch the trace');
  assert.equal(rejected.hasMessageStep, true, 'Rejected final answer must be visible inside details');
  assert.equal(rejected.hasValidando, true);

  // Automatic SSE refresh keeps details open and preserves scroll position
  await browser.evalJs(`window.scrollTo(0, 260)`);
  const scrollBefore = await browser.evalJs(`window.scrollY`);
  await fetch(`${baseUrl}/__dev/trigger-sse`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({}),
  });
  await new Promise((r) => setTimeout(r, 350));
  const afterRefresh = await browser.evalJs(`({
    isOpen: Boolean(document.querySelector('.run-details')?.open),
    scrollY: window.scrollY,
  })`);
  assert.equal(afterRefresh.isOpen, true, 'Auto refresh must keep opened details open');
  assert.ok(Math.abs(afterRefresh.scrollY - scrollBefore) <= 5, `Scroll position must persist (before=${scrollBefore}, after=${afterRefresh.scrollY})`);

  // Filter "Só problemas" vs "Tudo"
  await browser.evalJs(`
    Array.from(document.querySelectorAll('.seg-btn')).find((b) => b.textContent.includes('Só problemas')).click();
  `);
  await browser.waitFor(`document.querySelectorAll('.step-row').length === 2`);
  await browser.evalJs(`
    Array.from(document.querySelectorAll('.seg-btn')).find((b) => b.textContent.includes('Tudo')).click();
  `);
  await browser.waitFor(`document.querySelectorAll('.step-row').length === 6`);

  // Click "Abrir passo que falhou" focuses failing step
  await browser.evalJs(`
    Array.from(document.querySelectorAll('.problem-panel button')).find((b) => b.textContent.includes('Abrir passo que falhou')).click();
  `);
  await new Promise((r) => setTimeout(r, 150));
  const focusedFailKey = await browser.evalJs(`document.activeElement?.dataset?.stepKey || document.activeElement?.closest('[data-step-key]')?.dataset?.stepKey`);
  assert.equal(focusedFailKey, 'run-401-1:6');

  // 2. Provider switch by quota (#402): retry_at shown, switch highlighted inside details
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/402'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-402-1"] .run-details-summary')`);
  await browser.evalJs(`document.querySelector('[data-run-id="run-402-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.step-row-switch')`);
  const quotaInfo = await browser.evalJs(`({
    retryAt: document.querySelector('.problem-retry-at')?.innerText || '',
    switchText: document.querySelector('.step-row-switch')?.innerText || '',
    summary: document.querySelector('.run-details-meta')?.innerText || '',
  })`);
  assert.match(quotaInfo.retryAt, /Nova tentativa liberada em/);
  assert.match(quotaInfo.switchText, /HTTP 429/);
  assert.match(quotaInfo.summary, /troca de modelo/);

  // 3. Failed command + truncated output (#403) + 390px phone no horizontal overflow
  await browser.setViewport(390, 844, true);
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/403'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-403-1"] .run-details-summary')`);
  await browser.evalJs(`document.querySelector('[data-run-id="run-403-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-403-1:3"] .step-toggle-btn')`);
  // Open tool step with failed command
  await browser.evalJs(`document.querySelector('[data-step-key="run-403-1:3"] .step-toggle-btn').click()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-403-1:3"] .step-output')`);
  const cmdCheck = await browser.evalJs(`({
    hasExit2: document.querySelector('[data-step-key="run-403-1:3"]').innerText.includes('exit 2'),
    hasCortado: document.querySelector('[data-step-key="run-403-1:3"]').innerText.includes('cortado'),
    hasTruncBanner: document.body.innerText.includes('Histórico cortado'),
    docOverflow: document.documentElement.scrollWidth - window.innerWidth,
  })`);
  assert.equal(cmdCheck.hasExit2, true);
  assert.equal(cmdCheck.hasCortado, true);
  assert.equal(cmdCheck.hasTruncBanner, true);
  assert.ok(cmdCheck.docOverflow <= 1, `Phone 390px must have no horizontal overflow, got ${cmdCheck.docOverflow}px`);

  // 3b. Reviewer run (#408) on 390px phone: closed by default, decision + severity counts, shortened summary, compact height
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/408'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-408-1"] .run-review-line')`);
  const revCheck = await browser.evalJs(`(() => {
    const card = document.querySelector('.run-card');
    const stepLabels = Array.from(document.querySelectorAll('.step-label'));
    const truncatedSteps = stepLabels.filter((el) => el.scrollWidth > el.clientWidth + 1).map((el) => el.textContent);
    return {
      text: card.innerText,
      isOpen: Boolean(card.querySelector('.run-details')?.open),
      height: Math.round(card.getBoundingClientRect().height),
      stepCount: stepLabels.length,
      truncatedSteps,
      docOverflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  })()`);
  assert.equal(revCheck.isOpen, false);
  assert.equal(revCheck.stepCount, 7, 'Stepper must show all 7 steps from Refinamento to Concluído');
  assert.deepEqual(revCheck.truncatedSteps, [], 'No stage label may be truncated on 390px phone');
  assert.match(revCheck.text, /Ajustes pedidos/);
  assert.match(revCheck.text, /1 crítico · 1 alto · 2 médios · 1 baixo/);
  assert.ok(revCheck.height <= 360, `Compact reviewer card should fit in a few lines on phone, got ${revCheck.height}px`);
  assert.ok(revCheck.docOverflow <= 1, `Phone 390px must have no horizontal overflow, got ${revCheck.docOverflow}px`);
  await browser.setViewport(1440, 900, false);

  // 4. Timeout (#404) + diagnostics toggle inside details
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/404'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-404-1"] .run-details-summary')`);
  await browser.evalJs(`document.querySelector('[data-run-id="run-404-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-404-1"] .diag-wrap button')`);
  await browser.evalJs(`document.querySelector('[data-run-id="run-404-1"] .diag-wrap button').click()`);
  await browser.waitFor(`document.querySelector('.diag-pre')`);
  assert.match(await browser.evalJs(`document.querySelector('.diag-pre').textContent`), /SIGTERM sent/);

  // 5. Old run (#406): available:false message inside details
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/406'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-406-1"] .run-details-summary')`);
  await browser.evalJs(`document.querySelector('[data-run-id="run-406-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.body.innerText.includes('Esta execução é anterior ao histórico detalhado.')`);

  // 6. Endpoint error (#407): inline error inside details + retry recovers when server clears error
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/407'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-407-1"] .run-details-summary')`);
  await browser.evalJs(`document.querySelector('[data-run-id="run-407-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-407-1"] .run-trace-body .state-error')`);
  assert.equal(await browser.evalJs(`document.querySelector('#detail-title')?.textContent`), 'Item com falha no endpoint de histórico');
  await fetch(`${baseUrl}/__dev/set-trace-error`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ key: 'octo-org/example#407:run-407-1', clear: true }),
  });
  await browser.evalJs(`document.querySelector('[data-run-id="run-407-1"] .run-trace-body .state-error button').click()`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-407-1"] .run-trace-body')?.innerText.includes('Esta execução é anterior ao histórico detalhado.')`);

  // 7. Wrong-item run trace returns 404
  const wrongRunStatus = await browser.evalJs(`(async () => {
    const res = await fetch('/api/v1/items/octo-org/example/401/runs/run-402-1', { credentials: 'same-origin' });
    return res.status;
  })()`);
  assert.equal(wrongRunStatus, 404);

  assert.deepEqual(await browser.evalJs(`window.__cspViolations || []`), []);
});

test('12. Live run shows activity closed by default, polls every 3s when opened, preserves open step & focus, and stops when finished', async () => {
  await setScenario('traces');
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/405'`);
  await browser.waitFor(`document.querySelector('.run-activity-line')`);
  const closedLive = await browser.evalJs(`({
    activity: document.querySelector('.run-activity-line')?.innerText || '',
    isOpen: Boolean(document.querySelector('.run-details')?.open),
  })`);
  assert.match(closedLive.activity, /Enviado ao Hermes/);
  assert.equal(closedLive.isOpen, false);
  await browser.evalJs(`document.querySelector('.run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.live-run-bar')`);
  await browser.waitFor(`document.querySelectorAll('.step-row').length === 4`);

  // Open tool step #3 and keep focus on its toggle button
  await browser.evalJs(`(() => {
    const btn = document.querySelector('[data-step-key="run-405-1:3"] .step-toggle-btn');
    btn.click();
    btn.focus();
  })()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-405-1:3"] .step-output')`);

  // Append a new step on server; dashboard should pick it up on the 3s poll
  await fetch(`${baseUrl}/__dev/advance-live-trace`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      key: 'octo-org/example#405:run-405-1',
      step: {
        seq: 5,
        at: new Date().toISOString(),
        kind: 'tool',
        status: 'ok',
        tool: 'terminal',
        title: 'Executar novo teste ao vivo',
        command: 'npm test',
        output: 'All 12 tests passed',
        exit_code: 0,
        duration_ms: 910,
        input_tokens: 900,
        output_tokens: 300,
      },
    }),
  });
  await browser.waitFor(`document.querySelectorAll('.step-row').length === 5`, 5500);

  // Open step and focus MUST be preserved across live update
  const preserved = await browser.evalJs(`({
    step3Open: Boolean(document.querySelector('[data-step-key="run-405-1:3"] .step-output')),
    focusedStepKey: document.activeElement?.dataset?.focusKey || '',
  })`);
  assert.equal(preserved.step3Open, true, 'Open tool step must remain open across live poll');
  assert.equal(preserved.focusedStepKey, 'step-toggle:run-405-1:3', 'Focus must remain on toggle button');

  // Finish the run -> live bar disappears and polling stops
  await fetch(`${baseUrl}/__dev/advance-live-trace`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({
      key: 'octo-org/example#405:run-405-1',
      finish: true,
      finalState: 'succeeded',
    }),
  });
  await browser.waitFor(`!document.querySelector('.live-run-bar')`, 5500);

  // Verify no more trace fetches happen after finishing
  await browser.evalJs(`
    window.__tracePollCount = 0;
    const origFetch = window.fetch;
    window.fetch = (...args) => {
      if (String(args[0]).includes('/runs/run-405-1')) window.__tracePollCount += 1;
      return origFetch(...args);
    };
  `);
  await new Promise((r) => setTimeout(r, 3400));
  assert.equal(await browser.evalJs(`window.__tracePollCount`), 0, 'Polling must stop after run finishes');
});

test('13. Hostile trace text (HTML, ANSI, OSC, bidi, control chars) is neutralized with zero step links', async () => {
  await setScenario('malicious');
  await browser.evalJs(`window.__xss = undefined; window.location.hash = '#item/octo-org/example/666'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-xss-1"] .run-details-summary')`);
  await browser.evalJs(`document.querySelector('[data-run-id="run-xss-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-xss-1:2"] .step-toggle-btn')`);
  await browser.evalJs(`document.querySelector('[data-step-key="run-xss-1:2"] .step-toggle-btn').click()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-xss-1:2"] .step-output')`);

  const audit = await browser.evalJs(`(() => {
    const timeline = document.querySelector('[data-timeline-run="run-xss-1"]');
    const linksInSteps = timeline.querySelectorAll('a').length;
    const dangerous = timeline.querySelectorAll('script, iframe, img, svg[onload], object').length;
    const text = timeline.innerText;
    return {
      xssFlag: window.__xss,
      linksInSteps,
      dangerous,
      hasAnsi: /\\x1b/.test(text),
      hasBidi: /[\\u202a-\\u202e\\u2066-\\u2069]/.test(text),
      hasCtrl: /[\\x00-\\x08\\x0b\\x0c\\x0e-\\x1f\\x7f]/.test(text),
      hasPlainUrl: text.includes('https://example.com/nao-deve-virar-link'),
    };
  })()`);
  assert.equal(audit.xssFlag, undefined);
  assert.equal(audit.linksInSteps, 0, 'No links may ever be built from step text');
  assert.equal(audit.dangerous, 0);
  assert.equal(audit.hasAnsi, false, 'ANSI escapes must be stripped');
  assert.equal(audit.hasBidi, false, 'Bidi overrides must be stripped');
  assert.equal(audit.hasCtrl, false, 'Control characters must be stripped');
  assert.equal(audit.hasPlainUrl, true);
  assert.deepEqual(browser.pageErrors, []);
});

test('14. Pending feedback (<200ms), double-click guard, error rollback, and stale board protection', async () => {
  await setScenario('default');
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.kanban-col[data-stage="refining"] .kanban-card[data-number="101"]')`);

  // Delay mutating action so pending state is observable while in flight
  await fetch(`${baseUrl}/__dev/action-control`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ delayMs: 450, errorStatus: 0 }),
  });

  // Open Move picker -> choose Pronto -> click confirm and measure feedback latency
  await browser.evalJs(`document.querySelector('.kanban-card[data-number="101"] button[aria-label*="Mover"]').click()`);
  await browser.waitFor(`document.querySelector('.move-option-btn')`);
  await browser.evalJs(`Array.from(document.querySelectorAll('.move-option-btn')).find((b) => b.textContent.includes('Pronto')).click()`);
  await browser.waitFor(`document.querySelector('#confirm-title')`);

  const feedback = await browser.evalJs(`(async () => {
    const t0 = performance.now();
    document.querySelector('.modal-actions .btn-primary').click();
    while (performance.now() - t0 < 500) {
      const card = document.querySelector('.kanban-card[data-number="101"]');
      const chip = card && card.querySelector('.pending-chip');
      const moveBtn = card && card.querySelector('button[aria-label*="Mover"]');
      if (card && card.classList.contains('is-pending') && chip && moveBtn && moveBtn.disabled) {
        return { elapsedMs: performance.now() - t0, text: chip.textContent.trim(), busy: card.getAttribute('aria-busy') };
      }
      await new Promise((r) => requestAnimationFrame(r));
    }
    return null;
  })()`);
  assert.ok(feedback, 'Pending state must appear on card immediately after confirmation');
  assert.ok(feedback.elapsedMs < 200, `Expected pending feedback <200ms, got ${feedback.elapsedMs.toFixed(1)}ms`);
  assert.match(feedback.text, /Movendo para Pronto/);
  assert.equal(feedback.busy, 'true');

  // Queue an older board snapshot (still refining) that arrives AFTER move finishes
  const staleSnap = await (await fetch(`${baseUrl}/api/v1/board`, {
    headers: { Cookie: 'factory_session=dev-factory-session-token' },
  })).json();
  staleSnap.items = staleSnap.items.map((it) =>
    it.number === 101 ? { ...it, stage: 'refining', title: 'STALE_PRE_MOVE_101' } : it,
  );
  await fetch(`${baseUrl}/__dev/queue-board-responses`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ responses: [{ delayMs: 650, body: staleSnap }] }),
  });

  // Start a slow board refresh before the move resolves
  await browser.evalJs(`document.querySelector('button[aria-label="Atualizar dados"]').click()`);

  // Attempt a second click on the disabled Mover button while pending
  await browser.evalJs(`document.querySelector('.kanban-card[data-number="101"] button[aria-label*="Mover"]').click()`);

  // Move finishes -> card moves immediately to ready column
  await browser.waitFor(`document.querySelector('.kanban-col[data-stage="ready"] .kanban-card[data-number="101"]')`, 2000);
  const ctrlAfterMove = await (await fetch(`${baseUrl}/__dev/action-control`)).json();
  assert.equal(ctrlAfterMove.count, 1, 'Double click while pending must not send a second request');

  // Wait long enough for the delayed older board response to arrive -> must NOT overwrite #101
  await new Promise((r) => setTimeout(r, 750));
  const stillReady = await browser.evalJs(`({
    inReady: Boolean(document.querySelector('.kanban-col[data-stage="ready"] .kanban-card[data-number="101"]')),
    hasStaleTitle: document.body.innerText.includes('STALE_PRE_MOVE_101'),
  })`);
  assert.equal(stillReady.inReady, true, 'Older board refresh must not revert the moved card');
  assert.equal(stillReady.hasStaleTitle, false, 'Older board refresh must not overwrite mutated item title');

  // Simulate API error on next move -> pending appears, then card restores to ready with toast message
  await fetch(`${baseUrl}/__dev/action-control`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ delayMs: 180, errorStatus: 502, errorMessage: 'GitHub indisponível.' }),
  });
  await browser.evalJs(`document.querySelector('.kanban-card[data-number="101"] button[aria-label*="Mover"]').click()`);
  await browser.waitFor(`document.querySelector('.move-option-btn')`);
  await browser.evalJs(`Array.from(document.querySelectorAll('.move-option-btn')).find((b) => b.textContent.includes('Backlog')).click()`);
  await browser.waitFor(`document.querySelector('.kanban-card[data-number="101"].is-pending')`, 200);
  await browser.waitFor(`document.querySelector('.toast-error')?.textContent.includes('GitHub indisponível.')`, 2000);
  const restored = await browser.evalJs(`({
    inReady: Boolean(document.querySelector('.kanban-col[data-stage="ready"] .kanban-card[data-number="101"]')),
    pending: Boolean(document.querySelector('.kanban-card[data-number="101"].is-pending')),
    btnDisabled: document.querySelector('.kanban-card[data-number="101"] button[aria-label*="Mover"]')?.disabled,
  })`);
  assert.equal(restored.inReady, true, 'Card must stay in previous stage on API error');
  assert.equal(restored.pending, false, 'Pending state must clear on API error');
  assert.equal(restored.btnDisabled, false, 'Move button must re-enable after API error');
  await fetch(`${baseUrl}/__dev/action-control`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ reset: true }),
  });
});

test('15. Closing filter select without a change resumes deferred SSE rendering', async () => {
  await setScenario('default');
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('#filter-repo') && !document.querySelector('.kanban-col[data-stage="ready"] .kanban-card[data-number="101"]')`);
  // Let the scenario-switch SSE refresh settle before opening the filter menu.
  await new Promise((r) => setTimeout(r, 250));

  const clickSelect = async () => {
    const box = await browser.evalJs(`(() => {
      const el = document.querySelector('#filter-repo');
      el.scrollIntoView({ block: 'center' });
      const r = el.getBoundingClientRect();
      return { x: r.x + r.width / 2, y: r.y + r.height / 2 };
    })()`);
    await browser.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: box.x, y: box.y, button: 'left', clickCount: 1 });
    await browser.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: box.x, y: box.y, button: 'left', clickCount: 1 });
  };

  // Case A: Open select -> SSE arrives (deferred) -> Escape without change -> resumes immediately
  await clickSelect();
  await fetch(`${baseUrl}/__dev/trigger-sse`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mutateTitle: 'APOS_ESCAPE_FILTER' }),
  });
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(await browser.evalJs(`document.body.innerText.includes('APOS_ESCAPE_FILTER')`), false, 'Render should defer while select is open');

  await browser.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
  await browser.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
  await browser.waitFor(`document.body.innerText.includes('APOS_ESCAPE_FILTER')`, 1500);

  // Case B: Open select -> SSE arrives (deferred) -> 2nd click without change -> resumes immediately
  await clickSelect();
  await fetch(`${baseUrl}/__dev/trigger-sse`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ mutateTitle: 'APOS_SEGUNDO_CLIQUE' }),
  });
  await new Promise((r) => setTimeout(r, 300));
  assert.equal(await browser.evalJs(`document.body.innerText.includes('APOS_SEGUNDO_CLIQUE')`), false, 'Render should defer while select is open');

  await clickSelect();
  await browser.waitFor(`document.body.innerText.includes('APOS_SEGUNDO_CLIQUE')`, 1500);
});

test('16. Pull-request owner merge notice, warning & cache tokens inside details, pending keeps details open, and phone width', async () => {
  await setScenario('default');

  // Overview "Sua vez" contains #53 exactly once with "Aguardando seu merge"
  await browser.evalJs(`window.location.hash = '#overview'`);
  await browser.waitFor(`document.querySelector('#owner-turn-heading')`);
  const overviewCount = await browser.evalJs(`
    Array.from(document.querySelectorAll('.owner-card')).filter((c) => c.innerText.includes('octo-org/billing-api #53')).length
  `);
  assert.equal(overviewCount, 1, 'pull-request item #53 must appear in Sua vez exactly once');

  // Board card shows "Aguardando seu merge" chip
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.kanban-card[data-number="53"]')`);
  assert.match(await browser.evalJs(`document.querySelector('.kanban-card[data-number="53"]').innerText`), /Aguardando seu merge/);

  // Item detail on 390px phone: merge notice visible, warning hidden while closed, open shows neutral warning & cache tokens
  await browser.setViewport(390, 844, true);
  await browser.evalJs(`window.location.hash = '#item/octo-org/billing-api/53'`);
  await browser.waitFor(`document.querySelector('[data-run-id="run-53-1"] .run-details-summary')`);
  const closedState = await browser.evalJs(`({
    notice: document.querySelector('.awaiting-merge-note')?.innerText || '',
    prHref: document.querySelector('.awaiting-merge-note a')?.getAttribute('href') || '',
    hasWarningClosed: document.body.innerText.includes('excedeu a reserva de tokens'),
    docOverflow: document.documentElement.scrollWidth - window.innerWidth,
  })`);
  assert.match(closedState.notice, /Aguardando você: revise e faça o merge do PR #207 no GitHub\./);
  assert.equal(closedState.prHref, 'https://github.com/octo-org/billing-api/pull/207');
  assert.equal(closedState.hasWarningClosed, false, 'Warning must not appear while details are closed');
  assert.ok(closedState.docOverflow <= 1, `Phone 390px overflow: ${closedState.docOverflow}px`);

  // Open details -> shows neutral warning and cache token split
  await browser.evalJs(`document.querySelector('[data-run-id="run-53-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.run-warning-note')`);
  const openState = await browser.evalJs(`({
    metaText: document.querySelector('.run-details-meta')?.innerText || '',
    warningText: document.querySelector('.run-warning-note')?.innerText || '',
    isOpen: Boolean(document.querySelector('[data-run-id="run-53-1"] .run-details')?.open),
    docOverflow: document.documentElement.scrollWidth - window.innerWidth,
  })`);
  assert.equal(openState.isOpen, true);
  assert.match(openState.metaText, /Entrada: 6\.800 tokens \(4\.400 em cache\)/);
  assert.match(openState.warningText, /excedeu a reserva de tokens/);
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

  // Board distinguishes running (#105) from waiting (#53).
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.kanban-card[data-number="105"]') && document.querySelector('.kanban-card[data-number="53"]')`);
  const boardCheck = await browser.evalJs(`({
    runningHasPulse: Boolean(document.querySelector('.kanban-card[data-number="105"] .live-pulse')),
    waitingHasPulse: Boolean(document.querySelector('.kanban-card[data-number="53"] .live-pulse')),
    waitingText: document.querySelector('.kanban-card[data-number="53"] .work-status-chip')?.innerText || '',
    runningRepo: document.querySelector('.kanban-card[data-number="105"]')?.dataset?.repo || '',
  })`);
  assert.equal(boardCheck.runningHasPulse, true, 'running card #105 must show live-pulse');
  assert.equal(boardCheck.waitingHasPulse, false, 'waiting card #53 must not show live-pulse');
  assert.match(boardCheck.waitingText, /Aguardando.*desde/);

  // Open detail of #105 (running with open PR #206).
  await browser.evalJs(`document.querySelector('.kanban-card[data-number="105"] .kanban-card-title-btn').click()`);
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

test('orchestration: conversation, modes, changes scope, retry without duplicating, and runtime disabled', async () => {
  await setScenario('orchestration');
  await browser.setViewport(1440, 900, false);
  await openRoute('#item/octo-org/example/508');
  await browser.waitFor(`document.querySelector('#conversation-heading') && document.querySelector('.conversation-composer')`);
  await browser.evalJs(`
    window.__orchCsp = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__orchCsp.push(e.violatedDirective + ':' + e.blockedURI);
    });
  `);

  const conversation = await browser.evalJs(`({
    plan: Boolean(document.querySelector('.plan-section')),
    messages: document.querySelectorAll('.message-item').length,
    text: document.querySelector('#main-content').innerText,
    receivers: Array.from(document.querySelectorAll('input[name="message-to"]')).map((i) => i.value),
    modes: Array.from(document.querySelectorAll('input[name="message-mode"]')).map((i) => i.value),
    labels: {
      text: Boolean(document.querySelector('label[for="conversation-message-text"]')),
      scope: Boolean(document.querySelector('label[for="conversation-changes-scope"]')),
      legends: Array.from(document.querySelectorAll('.composer-legend')).map((l) => l.textContent),
    },
  })`);
  assert.equal(conversation.plan, false, 'item without a plan shows no plan section');
  assert.equal(conversation.messages, 8);
  for (const label of ['enviada', 'recebida', 'vai na próxima execução', 'não entregue']) {
    assert.equal(conversation.text.includes(label), true, `missing delivery state ${label}`);
  }
  assert.match(conversation.text, /Você/);
  assert.match(conversation.text, /Lead/);
  assert.match(conversation.text, /Agente/);
  assert.equal(JSON.stringify(conversation.receivers), JSON.stringify(['engineer', 'lead']));
  assert.equal(JSON.stringify(conversation.modes), JSON.stringify(['guide', 'adjust']));
  assert.equal(conversation.labels.text, true);
  assert.equal(conversation.labels.scope, true);
  assert.match(conversation.labels.legends.join(' '), /Quem recebe/);
  assert.match(conversation.labels.legends.join(' '), /Modo/);

  // Simulate a failed send, then repeat it without creating a duplicate.
  await fetch(`${baseUrl}/__dev/action-control`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ errorStatus: 500, errorMessage: 'Falha simulada ao enviar.' }),
  });
  const typed = 'Mensagem de teste repetida.';
  await browser.evalJs(`(() => {
    const ta = document.querySelector('#conversation-message-text');
    ta.focus();
    ta.value = ${JSON.stringify(typed)};
    ta.dispatchEvent(new Event('input', { bubbles: true }));
    const checkbox = document.querySelector('#conversation-changes-scope');
    checkbox.focus();
    checkbox.click();
  })()`);
  await browser.waitFor(`document.querySelector('.composer-scope-warning')?.innerText.includes('precisará de uma nova aprovação')`);
  const preserved = await browser.evalJs(`({
    text: document.querySelector('#conversation-message-text').value,
    count: document.querySelector('.message-item') ? document.querySelectorAll('.message-item').length : 0,
    focused: document.activeElement?.id || '',
  })`);
  assert.equal(preserved.text, typed, 'draft text survives a re-render');
  assert.equal(preserved.count, 8);
  assert.equal(preserved.focused, 'conversation-changes-scope', 'keyboard focus stays on the checkbox after a re-render');

  await browser.evalJs(`document.querySelector('.conversation-composer button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('.composer-error')`);
  const errorState = await browser.evalJs(`({
    text: document.querySelector('.composer-error').innerText,
    retry: Boolean(document.querySelector('.composer-error button')),
    messages: document.querySelectorAll('.message-item').length,
  })`);
  assert.match(errorState.text, /Falha simulada ao enviar\./);
  assert.equal(errorState.retry, true);
  assert.equal(errorState.messages, 8, 'a failed send does not add a message');

  await fetch(`${baseUrl}/__dev/action-control`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ reset: true }),
  });
  await browser.evalJs(`document.querySelector('.composer-error button').click()`);
  await browser.waitFor(`!document.querySelector('.composer-error')`);
  await browser.waitFor(`Array.from(document.querySelectorAll('.message-item')).some((m) => m.innerText.includes(${JSON.stringify(typed)}))`);
  await browser.waitFor(`document.querySelector('.detail-header .badge-accent')?.textContent.trim() === 'Refinamento'`);
  const afterSend = await browser.evalJs(`({
    matches: Array.from(document.querySelectorAll('.message-item')).filter((m) => m.innerText.includes(${JSON.stringify(typed)})).length,
    header: document.querySelector('#main-content').innerText,
  })`);
  assert.equal(afterSend.matches, 1, 'a repeated failed send creates one message');
  assert.match(afterSend.header, /Mover para Pronto/);

  // Repeating a client id on the API returns the same message.
  const idempotent = await browser.evalJs(`(async () => {
    const before = await (await fetch('/api/v1/items/octo-org/example/508/messages')).json();
    const payload = { id: 'repeat-id-e2e', to: 'lead', mode: 'guide', text: 'Idempotente.', changes_scope: false };
    const opts = { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) };
    const first = await fetch('/api/v1/items/octo-org/example/508/messages', opts);
    const second = await fetch('/api/v1/items/octo-org/example/508/messages', opts);
    const afterResp = await (await fetch('/api/v1/items/octo-org/example/508/messages')).json();
    const after = afterResp.messages || [];
    return {
      statuses: [first.status, second.status],
      added: after.length - (before.messages?.length || 0),
      sameId: after.filter((m) => m.id === 'repeat-id-e2e').length,
    };
  })()`);
  assert.deepEqual(idempotent.statuses, [202, 202]);
  assert.equal(idempotent.added, 1);
  assert.equal(idempotent.sameId, 1);
  assert.deepEqual(await browser.evalJs(`window.__orchCsp || []`), [], 'no CSP violations on the conversation page');

  // Without the runtime, the item page is the old one and shows no new control.
  await setScenario('default');
  await openRoute('#item/octo-org/example/102');
  await browser.waitFor(`document.querySelector('#vs-heading')`);
  const noRuntime = await browser.evalJs(`({
    plan: Boolean(document.querySelector('.plan-section')),
    conversation: Boolean(document.querySelector('#conversation-heading')),
    composer: Boolean(document.querySelector('.conversation-composer')),
    runs: document.querySelectorAll('.run-card').length,
  })`);
  assert.equal(noRuntime.plan, false);
  assert.equal(noRuntime.conversation, false);
  assert.equal(noRuntime.composer, false);
  assert.equal(noRuntime.runs, 2);
});

test('runtime: item page says who worked, who took over and why', async () => {
  await setScenario('runtime');
  await openRoute('#item/octo-org/example/101');
  await browser.waitFor(`document.querySelector('#runs-heading')`);
  await browser.waitFor(`document.querySelectorAll('.run-agent-note').length > 0`);
  const text = await browser.evalJs(`document.querySelector('[aria-labelledby="runs-heading"]').innerText`);
  assert.match(text, /Claude Code · anthropic/);
  assert.match(text, /Codex · openai/);
  assert.match(text, /Assumiu o trabalho de Claude Code[\s\S]*Motivo: O login foi recusado\./);
  assert.match(text, /guardado na branch/);
  await setScenario('default');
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
