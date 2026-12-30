#!/usr/bin/env node
// Real-browser E2E tests against the local mock server using headless Chrome via CDP.
// Covers: strict CSP, login, overview ("Sua vez"), 7-column board + filters + move + 409 conflict,
// detail (agent claim vs proof), create item, XSS resistance, empty/error/stale states, SSE, theme.

import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer } from './server.mjs';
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

test('2. Kanban board: 7 columns, filters, move with confirmation, and 409 conflict', async () => {
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelectorAll('.kanban-col').length === 7`);

  const colTitles = await browser.evalJs(`
    Array.from(document.querySelectorAll('.kanban-col-title')).map((el) => el.textContent.trim())
  `);
  assert.deepEqual(colTitles, [
    'Backlog',
    'Refinamento',
    'Pronto',
    'Em desenvolvimento',
    'Code review',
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

  // Reset filters -> all 8 cards return
  await browser.evalJs(`
    Array.from(document.querySelectorAll('.filter-bar button')).find((b) => b.textContent.includes('Limpar')).click();
  `);
  await browser.waitFor(`document.querySelectorAll('.kanban-card').length === 8`, 2000);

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
  await browser.waitFor(`document.querySelectorAll('.kanban-col').length === 7`);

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
  await browser.waitFor(`document.querySelectorAll('.kanban-col').length === 7`);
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
  await browser.waitFor(`document.querySelectorAll('.kanban-col').length === 7`);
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

  // Verify in-memory state cleared via module import
  const cleared = await browser.evalJs(`(async () => {
    const { state } = await import('/js/state.js');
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

