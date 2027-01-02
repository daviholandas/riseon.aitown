#!/usr/bin/env node
// Real-browser E2E tests for the React Board screen using headless Chrome via CDP.

import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

let mock;
let browser;
let baseUrl;

const post = (path, body = {}) =>
  fetch(`${baseUrl}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });

const setScenario = (scenario) => post('/__dev/scenario', { scenario });

async function press(key, { code = key, keyCode } = {}) {
  await browser.send('Input.dispatchKeyEvent', { type: 'rawKeyDown', key, code, windowsVirtualKeyCode: keyCode, nativeVirtualKeyCode: keyCode });
  await browser.send('Input.dispatchKeyEvent', { type: 'keyUp', key, code, windowsVirtualKeyCode: keyCode, nativeVirtualKeyCode: keyCode });
}

let signedIn = false;

async function openBoard(hash = '#board') {
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/${hash}`);
  // The shell of the board is on screen before the answer 401, so its title does not tell that there is a session.
  if (!signedIn) {
    await browser.waitFor(`document.querySelector('#login-password')`);
    await browser.evalJs(`
      document.querySelector('#login-password').value = '${DEV_PASSWORD}';
      document.querySelector('form button[type="submit"]').click();
    `);
    await browser.waitFor(`!document.querySelector('#login-password')`);
    signedIn = true;
  }
  await browser.waitFor(`document.querySelector('#main-content .board-title')`);
}

async function selectStage(stage) {
  await browser.waitFor(`document.querySelector('.board-stage-pill[data-stage="${stage}"]')`);
  await browser.evalJs(`document.querySelector('.board-stage-pill[data-stage="${stage}"]').click()`);
  await browser.waitFor(`document.querySelector('.board-stage-pill[data-stage="${stage}"]')?.getAttribute('aria-pressed') === 'true'`);
}

async function openSidebarIfCollapsed() {
  const expanded = await browser.evalJs(`document.querySelector('.menu-toggle')?.getAttribute('aria-expanded')`);
  if (expanded === 'false') {
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
    await browser.waitFor(`document.querySelector('#filter-repo')`);
  }
}

async function closeSidebarIfOpen() {
  const expanded = await browser.evalJs(`document.querySelector('.menu-toggle')?.getAttribute('aria-expanded')`);
  if (expanded === 'true') {
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
  }
}

const smallTargets = (selector) =>
  browser.evalJs(`Array.from(document.querySelectorAll(${JSON.stringify(selector)}))
    .filter((el) => el.getClientRects().length)
    .map((el) => {
      const r = el.getBoundingClientRect();
      const after = getComputedStyle(el, '::after');
      let padX = 0, padY = 0;
      if (after.content && after.content !== 'none' && after.position === 'absolute') {
        padX = Math.max(0, -parseFloat(after.left || 0)) + Math.max(0, -parseFloat(after.right || 0));
        padY = Math.max(0, -parseFloat(after.top || 0)) + Math.max(0, -parseFloat(after.bottom || 0));
      }
      return { name: el.getAttribute('aria-label') || el.textContent.trim(), w: r.width + padX, h: r.height + padY };
    })
    .filter((box) => box.w < 44 || box.h < 44)`);

test.before(async () => {
  mock = createMockServer({ scenario: 'default', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__boardCsp = [];
      document.addEventListener('securitypolicyviolation', (e) => window.__boardCsp.push(e.violatedDirective + ':' + e.blockedURI));`,
  });
  await browser.setViewport(1280, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('1. Header, stage bar labels, aria-labels, ArrowLeft/ArrowRight focus, and active stage filtering', async () => {
  await setScenario('default');
  await openBoard();
  await browser.waitFor(`document.querySelectorAll('.board-stage-pill').length === 8`);

  const top = await browser.evalJs(`({
    title: document.querySelector('.board-title')?.textContent.trim(),
    count: document.querySelector('.board-count')?.textContent.trim(),
    pills: Array.from(document.querySelectorAll('.board-stage-pill')).map((b) => ({
      stage: b.dataset.stage,
      text: b.textContent.trim(),
      aria: b.getAttribute('aria-label'),
      pressed: b.getAttribute('aria-pressed'),
    })),
    cardNumbers: Array.from(document.querySelectorAll('.board-card')).map((c) => Number(c.dataset.number)),
    moveButtons: document.querySelectorAll('.board-card button[aria-label*="Mover"]').length,
  })`);

  assert.equal(top.title, 'Board da Factory');
  assert.equal(top.count, '8 ESTÁGIOS');
  assert.deepEqual(
    top.pills.map((p) => p.text),
    ['01 Backlog', '02 Refin.', '03 Pronto', '04 Em dev', '05 Review', '06 PR', '07 Homolog.', '08 Concluído'],
  );
  assert.equal(top.pills[3].pressed, 'true');
  assert.equal(top.pills[3].aria, 'Em desenvolvimento: 2 tasks');
  assert.equal(top.pills[0].aria, 'Backlog: 1 task');
  // Only cards of in-progress in default order (#102 then #44)
  assert.deepEqual(top.cardNumbers, [102, 44]);
  assert.equal(top.moveButtons, 0, 'Cards must not render a Mover button');

  // ArrowLeft/ArrowRight move focus without changing the active stage
  await browser.evalJs(`document.querySelector('.board-stage-pill[data-stage="in-progress"]').focus()`);
  await press('ArrowRight', { keyCode: 39 });
  assert.equal(await browser.evalJs(`document.activeElement?.dataset?.stage`), 'review');
  assert.equal(await browser.evalJs(`document.querySelector('.board-stage-pill[data-stage="in-progress"]').getAttribute('aria-pressed')`), 'true');

  await press('ArrowLeft', { keyCode: 37 });
  await press('ArrowLeft', { keyCode: 37 });
  assert.equal(await browser.evalJs(`document.activeElement?.dataset?.stage`), 'ready');

  // Wrap around from backlog to done
  await browser.evalJs(`document.querySelector('.board-stage-pill[data-stage="backlog"]').focus()`);
  await press('ArrowLeft', { keyCode: 37 });
  assert.equal(await browser.evalJs(`document.activeElement?.dataset?.stage`), 'done');
  await press('ArrowRight', { keyCode: 39 });
  assert.equal(await browser.evalJs(`document.activeElement?.dataset?.stage`), 'backlog');

  // Same single-stage behavior on phone width (390px) and active pill scrolls horizontally without page vertical scroll
  await browser.setViewport(390, 844, true);
  await browser.evalJs(`window.scrollTo(0, 0)`);
  await selectStage('done');
  const afterScroll = await browser.evalJs(`(() => {
    const rail = document.querySelector('.board-stage-rail');
    const pill = document.querySelector('.board-stage-pill[data-stage="done"]');
    const rr = rail.getBoundingClientRect();
    const pr = pill.getBoundingClientRect();
    return {
      winY: window.scrollY,
      railScrollLeft: rail.scrollLeft,
      pillVisible: pr.left >= rr.left - 1 && pr.right <= rr.right + 1,
      cards: Array.from(document.querySelectorAll('.board-card')).map((c) => Number(c.dataset.number)),
    };
  })()`);
  assert.equal(afterScroll.winY, 0, 'Scrolling stage bar must never scroll the page vertically');
  assert.equal(afterScroll.pillVisible, true, 'Active pill must be inside the visible rail area');
  assert.deepEqual(afterScroll.cards, [91]);

  // Touch target size >= 44px on stage pills and card title buttons
  assert.deepEqual(await smallTargets('.board-stage-pill, .board-card-title'), []);

  await browser.setViewport(1280, 900, false);
});

test('2. Card anatomy: chips, rails, conflict, parts, PR checks, StageBar, and ticking CLI timer', async () => {
  await setScenario('default');
  await openBoard();
  await selectStage('in-progress');

  // #102 has conflict (run summary + failing PR checks), bug (no tone), high (forge), StageBar (not glowing), crit rail
  const c102 = await browser.evalJs(`(() => {
    const el = document.querySelector('.board-card[data-number="102"]');
    const chips = Array.from(el.querySelectorAll('.af-chip')).map((c) => ({ text: c.textContent.trim(), cls: c.className }));
    return {
      cls: el.className,
      chips,
      title: el.querySelector('.board-card-title')?.textContent.trim(),
      hasSegBar: Boolean(el.querySelector('.af-seg-bar')),
      hasLiveSeg: Boolean(el.querySelector('.af-seg-live')),
    };
  })()`);
  assert.match(c102.cls, /af-rail-crit/);
  assert.equal(c102.title, 'octo-org/example #102 — Corrigir filtro de datas no relatório mensal');
  assert.deepEqual(c102.chips, [
    { text: 'BUG', cls: 'af-chip' },
    { text: 'ALTA', cls: 'af-chip af-chip-forge' },
    { text: 'Agente diz OK · CI falhou', cls: 'af-chip af-chip-crit' },
  ]);
  assert.equal(c102.hasSegBar, true);
  assert.equal(c102.hasLiveSeg, false);

  // #44 is security + sensitive (must NOT duplicate SENSÍVEL), blocked (crit rail), PR passing
  const c44 = await browser.evalJs(`(() => {
    const el = document.querySelector('.board-card[data-number="44"]');
    const chips = Array.from(el.querySelectorAll('.af-chip')).map((c) => ({ text: c.textContent.trim(), cls: c.className }));
    return {
      cls: el.className,
      chips,
      status: el.querySelector('.board-card-status')?.textContent.trim(),
      statusCls: el.querySelector('.board-card-status')?.className,
    };
  })()`);
  assert.match(c44.cls, /af-rail-crit/);
  assert.deepEqual(c44.chips, [
    { text: 'SEGURANÇA', cls: 'af-chip af-chip-sec' },
    { text: 'ALTA', cls: 'af-chip af-chip-forge' },
    { text: '✓ Checks OK', cls: 'af-chip af-chip-acid' },
  ]);
  assert.match(c44.status, /segredo HMAC/);
  assert.match(c44.statusCls, /board-status-crit/);

  // #53 in pull-request waits for owner -> forge rail, warn status, StageBar not glowing
  await selectStage('pull-request');
  const c53 = await browser.evalJs(`(() => {
    const el = document.querySelector('.board-card[data-number="53"]');
    return {
      cls: el.className,
      status: el.querySelector('.board-card-status')?.textContent.trim(),
      statusCls: el.querySelector('.board-card-status')?.className,
      hasSegBar: Boolean(el.querySelector('.af-seg-bar')),
      hasLiveSeg: Boolean(el.querySelector('.af-seg-live')),
    };
  })()`);
  assert.match(c53.cls, /af-rail-forge/);
  assert.match(c53.status, /Aguardando você \(merge do PR\)/);
  assert.match(c53.statusCls, /board-status-warn/);
  assert.equal(c53.hasSegBar, true);
  assert.equal(c53.hasLiveSeg, false);

  // #91 in done -> acid rail, no StageBar, no status line
  await selectStage('done');
  const c91 = await browser.evalJs(`(() => {
    const el = document.querySelector('.board-card[data-number="91"]');
    return {
      cls: el.className,
      hasSegBar: Boolean(el.querySelector('.af-seg-bar')),
      hasStatus: Boolean(el.querySelector('.board-card-status')),
      draggable: el.getAttribute('draggable'),
    };
  })()`);
  assert.match(c91.cls, /af-rail-acid/);
  assert.equal(c91.hasSegBar, false);
  assert.equal(c91.hasStatus, false);
  assert.equal(c91.draggable, 'false');

  // Inject a running card with cli=codex, parts, and a sensitive non-security card + pending PR checks to verify ticking timer and chips
  await browser.evalJs(`(() => {
    const st = window.__factoryState;
    const nowIso = new Date(Date.now() - 198_000).toISOString();
    st.board.data.items.push(
      {
        repo: 'octo-org/core',
        number: 701,
        title: 'Dividir em partes',
        stage: 'review',
        type: 'feature',
        priority: 'medium',
        sensitive: true,
        blocked: false,
        needs_owner: false,
        allowed_moves: [],
        parts: { total: 5, accepted: 3 },
        pr: { number: 301, url: 'https://github.com/octo-org/core/pull/301', checks: 'failing' },
        run: { state: 'running', cli: 'codex', role: 'engineer', started_at: nowIso },
      },
      {
        repo: 'octo-org/core',
        number: 702,
        title: 'CI pendente e falhando',
        stage: 'review',
        type: 'bug',
        priority: 'low',
        blocked: false,
        allowed_moves: [],
        pr: { number: 302, url: 'https://github.com/octo-org/core/pull/302', checks: 'pending' },
      },
      {
        repo: 'octo-org/core',
        number: 703,
        title: 'CI falhou sem conflito',
        stage: 'review',
        type: 'security',
        priority: 'low',
        blocked: false,
        allowed_moves: [],
        pr: { number: 303, url: 'https://github.com/octo-org/core/pull/303', checks: 'failing' },
      },
    );
  })()`);
  await selectStage('review');
  const injected = await browser.evalJs(`({
    c701Chips: Array.from(document.querySelectorAll('.board-card[data-number="701"] .af-chip')).map((c) => ({ text: c.textContent.trim(), cls: c.className })),
    c701Rail: document.querySelector('.board-card[data-number="701"]').className,
    c701LiveSeg: Boolean(document.querySelector('.board-card[data-number="701"] .af-seg-live')),
    c701Status1: document.querySelector('.board-card[data-number="701"] .board-card-status')?.textContent.trim(),
    c702Chip: document.querySelector('.board-card[data-number="702"] .board-card-top > .af-chip')?.textContent.trim(),
    c703Chip: document.querySelector('.board-card[data-number="703"] .board-card-top > .af-chip')?.textContent.trim(),
    c703Rail: document.querySelector('.board-card[data-number="703"]').className,
  })`);
  assert.match(injected.c701Rail, /af-rail-plasma/);
  assert.equal(injected.c701LiveSeg, true);
  assert.deepEqual(injected.c701Chips, [
    { text: 'FEATURE', cls: 'af-chip' },
    { text: 'MÉDIA', cls: 'af-chip' },
    { text: 'SENSÍVEL', cls: 'af-chip af-chip-sec' },
    { text: '5 partes · 3 aceitas', cls: 'af-chip af-chip-plasma' },
  ]);
  assert.match(injected.c701Status1, /^● Codex · Agente trabalhando 3 min \d+ s$/);
  assert.equal(injected.c702Chip, 'CI rodando');
  assert.equal(injected.c703Chip, '✕ CI falhou');
  assert.match(injected.c703Rail, /af-rail-sec/);

  // Timer ticks after 1.15s
  await new Promise((r) => setTimeout(r, 1150));
  const status2 = await browser.evalJs(`document.querySelector('.board-card[data-number="701"] .board-card-status')?.textContent.trim()`);
  assert.notEqual(status2, injected.c701Status1, 'Running timer must advance every second');
});

test('3. Sidebar filters update N DE M TASKS, preserve focus, and survive SSE', async () => {
  await setScenario('default');
  await openBoard();
  await openSidebarIfCollapsed();

  await browser.evalJs(`(() => {
    const sel = document.querySelector('#filter-repo');
    sel.focus();
    sel.value = 'octo-org/example';
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  await browser.waitFor(`document.querySelector('.board-count')?.textContent.trim() === '6 DE 9 TASKS'`);
  assert.equal(await browser.evalJs(`document.activeElement?.id`), 'filter-repo');

  await browser.evalJs(`(() => {
    const sel = document.querySelector('#filter-type');
    sel.focus();
    sel.value = 'feature';
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  await browser.waitFor(`document.querySelector('.board-count')?.textContent.trim() === '3 DE 9 TASKS'`);
  assert.equal(await browser.evalJs(`document.activeElement?.id`), 'filter-type');

  await browser.evalJs(`(() => {
    const sel = document.querySelector('#filter-priority');
    sel.focus();
    sel.value = 'high';
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  await browser.waitFor(`document.querySelector('.board-count')?.textContent.trim() === '1 DE 9 TASKS'`);
  assert.equal(await browser.evalJs(`document.activeElement?.id`), 'filter-priority');

  // Empty stage under active filter shows mono empty line
  assert.equal(await browser.evalJs(`document.querySelector('.board-empty')?.textContent.trim()`), 'Nenhuma task neste estágio.');

  // Select refining -> #101 appears
  await selectStage('refining');
  await browser.waitFor(`document.querySelectorAll('.board-card').length === 1 && document.querySelector('.board-card[data-number="101"]')`);

  // SSE update preserves filter and updated title
  const sseRes = await post('/__dev/trigger-sse', { mutateTitle: 'SSE com filtro ativo' });
  assert.equal(sseRes.status, 200);
  await browser.waitFor(`document.body.innerText.includes('SSE com filtro ativo')`);
  assert.equal(await browser.evalJs(`document.querySelector('.board-count')?.textContent.trim()`), '1 DE 9 TASKS');

  // Reset filters
  await browser.evalJs(`document.querySelector('[data-focus-key="filter-reset"]').click()`);
  await browser.waitFor(`document.querySelector('.board-count')?.textContent.trim() === '8 ESTÁGIOS'`);
  await closeSidebarIfOpen();
});

async function approveFromTask() {
  await browser.waitFor(`document.querySelector('[data-focus-key="task-move"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="task-move"]').click()`);
  await browser.waitFor(`document.querySelector('.ta-dialog [data-move-target="ready"]')`);
  await browser.evalJs(`document.querySelector('.ta-dialog [data-move-target="ready"]').click()`);
  // A task that waits for approval shows its text before it moves.
  await browser.waitFor(`document.querySelector('.ta-approve-preview')`);
  await browser.evalJs(`document.querySelector('.ta-dialog-foot .af-btn-forge').click()`);
}

test('4. Move with confirmation from task page and 409 recovery', async () => {
  await setScenario('default');
  await openBoard();
  await selectStage('refining');
  await browser.waitFor(`document.querySelector('.board-card[data-number="101"] .board-card-title')`);
  await browser.evalJs(`document.querySelector('.board-card[data-number="101"] .board-card-title').click()`);
  await approveFromTask();
  await browser.waitFor(`document.querySelector('.toast-good')`);

  await openBoard();
  await selectStage('ready');
  await browser.waitFor(`document.querySelector('.board-card[data-number="101"]')`);

  // 409 Conflict scenario from task page
  await setScenario('conflict');
  await openBoard();
  await selectStage('refining');
  await browser.waitFor(`document.querySelector('.board-card[data-number="101"] .board-card-title')`);
  await browser.evalJs(`document.querySelector('.board-card[data-number="101"] .board-card-title').click()`);
  await approveFromTask();
  await browser.waitFor(`document.querySelector('.toast-error')?.textContent.includes('já mudou de etapa')`);
  const toastText = await browser.evalJs(`document.querySelector('.toast-error').textContent`);
  assert.equal(toastText.includes('409'), false, 'Toast message must not expose raw HTTP 409 jargon');

  await openBoard();
  await selectStage('in-progress');
  await browser.waitFor(`document.querySelector('.board-card[data-number="101"]')`);
});

test('5. Drag to allowed and refused stages, pending state, double-drop guard, error rollback, and SSE deferral', async () => {
  await setScenario('default');
  await openBoard();
  await selectStage('refining');
  await browser.waitFor(`document.querySelector('.board-card[data-number="101"]')`);
  await new Promise((r) => setTimeout(r, 200));

  // Start drag on #101 (allowed_moves: ['backlog', 'ready'])
  await browser.evalJs(`(() => {
    const card = document.querySelector('.board-card[data-number="101"]');
    window.__draggedCard = card;
    card.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() }));
  })()`);
  await browser.waitFor(`document.querySelector('.board-stage-pill[data-stage="ready"].is-drop-valid')`);
  const dragState = await browser.evalJs(`({
    validReady: document.querySelector('.board-stage-pill[data-stage="ready"]').classList.contains('is-drop-valid'),
    validBacklog: document.querySelector('.board-stage-pill[data-stage="backlog"]').classList.contains('is-drop-valid'),
    invalidDone: document.querySelector('.board-stage-pill[data-stage="done"]').classList.contains('is-drop-invalid'),
    isDragging: window.__factoryState.isDragging,
  })`);
  assert.equal(dragState.validReady, true);
  assert.equal(dragState.validBacklog, true);
  assert.equal(dragState.invalidDone, true);
  assert.equal(dragState.isDragging, true);

  // SSE mid-drag must be deferred
  await post('/__dev/trigger-sse', { mutateTitle: 'Titulo durante arraste' });
  await new Promise((r) => setTimeout(r, 350));
  const duringDrag = await browser.evalJs(`({
    stillConnected: window.__draggedCard.isConnected,
    hasNewTitleYet: document.body.innerText.includes('Titulo durante arraste'),
  })`);
  assert.equal(duringDrag.stillConnected, true);
  assert.equal(duringDrag.hasNewTitleYet, false);

  // Dropping on a refused stage (done) ends drag, flushes SSE, and sends NO move
  await post('/__dev/action-control', { reset: true });
  await browser.evalJs(`
    document.querySelector('.board-stage-pill[data-stage="done"]').dispatchEvent(
      new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() })
    );
  `);
  await browser.waitFor(`document.body.innerText.includes('Titulo durante arraste')`);
  assert.equal(await browser.evalJs(`window.__factoryState.isDragging`), false);
  const ctrlAfterRefused = await (await fetch(`${baseUrl}/__dev/action-control`)).json();
  assert.equal(ctrlAfterRefused.count, 0, 'Dropping on a refused stage must not move the item');

  // Drag to allowed stage (ready) with delayed response to observe pending state (<200ms) and non-draggable
  await post('/__dev/action-control', { delayMs: 450, errorStatus: 0 });
  await browser.evalJs(`(() => {
    const card = document.querySelector('.board-card[data-number="101"]');
    const target = document.querySelector('.board-stage-pill[data-stage="ready"]');
    card.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() }));
    target.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() }));
  })()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"] .ta-dialog-title')`);
  const feedback = await browser.evalJs(`(async () => {
    const t0 = performance.now();
    document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click();
    while (performance.now() - t0 < 500) {
      const card = document.querySelector('.board-card[data-number="101"]');
      const status = card && card.querySelector('[role="status"]');
      if (card && card.getAttribute('aria-busy') === 'true' && card.getAttribute('draggable') === 'false' && status) {
        return { elapsedMs: performance.now() - t0, text: status.textContent.trim() };
      }
      await new Promise((r) => requestAnimationFrame(r));
    }
    return null;
  })()`);
  assert.ok(feedback, 'Pending state must appear on card while move is in flight');
  assert.ok(feedback.elapsedMs < 200, `Expected pending feedback <200ms, got ${feedback.elapsedMs.toFixed(1)}ms`);
  assert.match(feedback.text, /Movendo para Pronto/);

  // Wait for move to finish -> #101 is now in ready
  await selectStage('ready');
  await browser.waitFor(`document.querySelector('.board-card[data-number="101"]')`, 2000);

  // API error on drag back to backlog -> restores card and clears pending
  await post('/__dev/action-control', { delayMs: 180, errorStatus: 502, errorMessage: 'GitHub indisponível.' });
  await browser.evalJs(`(() => {
    const card = document.querySelector('.board-card[data-number="101"]');
    const target = document.querySelector('.board-stage-pill[data-stage="backlog"]');
    card.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() }));
    target.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() }));
  })()`);
  await browser.waitFor(`document.querySelector('.board-card[data-number="101"].is-pending')`, 200);
  await browser.waitFor(`document.querySelector('.toast-error')?.textContent.includes('GitHub indisponível.')`, 2000);
  const restored = await browser.evalJs(`({
    inReady: Boolean(document.querySelector('.board-card[data-number="101"]')),
    pending: Boolean(document.querySelector('.board-card[data-number="101"].is-pending')),
    draggable: document.querySelector('.board-card[data-number="101"]')?.getAttribute('draggable'),
  })`);
  assert.equal(restored.inReady, true);
  assert.equal(restored.pending, false);
  assert.equal(restored.draggable, 'true');
  await post('/__dev/action-control', { reset: true });
});

test('6. Paused project, removed task, history, and hostile titles', async () => {
  await setScenario('history');
  await openBoard();
  await selectStage('refining');
  await browser.waitFor(`document.querySelector('.board-card[data-number="201"]')`);
  assert.match(await browser.evalJs(`document.querySelector('.board-card[data-number="201"]').className`), /af-rail-crit/);

  await selectStage('backlog');
  await browser.waitFor(`document.querySelector('.board-card[data-number="202"]')`);
  const c202 = await browser.evalJs(`({
    text: document.querySelector('.board-card[data-number="202"]').innerText,
    draggable: document.querySelector('.board-card[data-number="202"]').getAttribute('draggable'),
  })`);
  assert.match(c202.text, /ISSUE REMOVIDA/);
  assert.equal(c202.draggable, 'false');

  // Hostile titles in malicious scenario
  await setScenario('malicious');
  await browser.evalJs(`window.__xss = undefined`);
  await openBoard();
  await selectStage('refining');
  await browser.waitFor(`document.querySelector('.board-card[data-number="666"]')`);
  const xss = await browser.evalJs(`({
    flag: window.__xss,
    scripts: document.querySelectorAll('#main-content script, #main-content iframe').length,
    title: document.querySelector('.board-card[data-number="666"] .board-card-title')?.textContent || '',
  })`);
  assert.equal(xss.flag, undefined);
  assert.equal(xss.scripts, 0);
  assert.match(xss.title, /<script>window\.__xss=/);

  // Paused project status appears on board card
  await setScenario('default');
  await openBoard();
  await browser.evalJs(`(() => {
    window.__factoryState.projects.data = { projects: [{ repo: 'octo-org/example', paused: true }] };
    window.__factoryState.board.data.items.push({
      repo: 'octo-org/example',
      number: 801,
      title: 'Item de projeto pausado',
      stage: 'ready',
      allowed_moves: [],
    });
  })()`);
  await selectStage('ready');
  await browser.waitFor(`document.querySelector('.board-card[data-number="801"]')`);
  assert.match(
    await browser.evalJs(`document.querySelector('.board-card[data-number="801"]').innerText`),
    /Aguardando retomada do projeto/,
  );
});

test('7. SSE preserves rail scroll and focus; reconnect and out-of-order responses', async () => {
  await setScenario('default');
  await browser.setViewport(390, 844, true);
  await openBoard();
  await browser.waitFor(`document.querySelector('.board-stage-rail')`);
  await new Promise((r) => setTimeout(r, 150));

  const before = await browser.evalJs(`(() => {
    const rail = document.querySelector('.board-stage-rail');
    rail.scrollLeft = 180;
    const pill = document.querySelector('.board-stage-pill[data-stage="pull-request"]');
    pill.focus({ preventScroll: true });
    return { scrollLeft: Math.round(rail.scrollLeft), scrollWidth: rail.scrollWidth, clientWidth: rail.clientWidth };
  })()`);
  assert.ok(before.scrollLeft > 50, `Expected stage rail scroll > 50, got ${JSON.stringify(before)}`);

  await post('/__dev/trigger-sse', { mutateTitle: 'Feature atualizada via SSE' });
  await new Promise((r) => setTimeout(r, 250));
  const preserved = await browser.evalJs(`({
    scrollLeft: Math.round(document.querySelector('.board-stage-rail').scrollLeft),
    focusedStage: document.activeElement?.dataset?.stage || '',
  })`);
  assert.equal(preserved.scrollLeft, before.scrollLeft);
  assert.equal(preserved.focusedStage, 'pull-request');

  // Reconnect reloads changes made while offline
  await browser.setViewport(1280, 900, false);
  await selectStage('refining');
  await browser.waitFor(`document.querySelector('.sse-pill')?.textContent.includes('Ao vivo')`);
  await post('/__dev/drop-sse', { mutateTitle: 'Alterado durante queda do SSE' });
  await browser.waitFor(`document.body.innerText.includes('Alterado durante queda do SSE')`, 6000);

  // Out-of-order board responses do not overwrite newer data
  await post('/__dev/queue-board-responses', {
    responses: [
      { delayMs: 500, titleOverride: 'RESPOSTA_ANTIGA_ATRASADA' },
      { delayMs: 10, titleOverride: 'RESPOSTA_NOVA_RAPIDA' },
    ],
  });
  await browser.evalJs(`(() => {
    document.querySelector('[data-focus-key="sidebar-refresh"]').click();
    setTimeout(() => document.querySelector('[data-focus-key="sidebar-refresh"]').click(), 40);
  })()`);
  await browser.waitFor(`document.body.innerText.includes('RESPOSTA_NOVA_RAPIDA')`);
  await new Promise((r) => setTimeout(r, 650));
  const stillNew = await browser.evalJs(
    `document.body.innerText.includes('RESPOSTA_NOVA_RAPIDA') && !document.body.innerText.includes('RESPOSTA_ANTIGA_ATRASADA')`,
  );
  assert.equal(stillNew, true);
});

test('8. Empty factory, loading, error with retry, responsive widths, themes, and CSP', async () => {
  await setScenario('empty');
  await openBoard();
  await browser.waitFor(`document.querySelector('.board-empty')?.textContent.trim() === 'Nenhuma task na Factory.'`);

  // Loading state without data
  await browser.evalJs(`(() => {
    window.__factoryState.board = { loading: true, error: null, data: null };
  })()`);
  // Trigger a view commit via theme toggle twice (or navigation)
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-theme"]').click()`);
  await browser.waitFor(`document.querySelector('.board-empty')?.textContent.trim() === 'Carregando…'`);

  // Error state without data -> crit card + Tentar novamente calls loadBoard()
  await browser.evalJs(`(() => {
    window.__factoryState.board = { loading: false, error: 'Falha simulada no board.', data: null };
  })()`);
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-theme"]').click()`);
  await browser.waitFor(`document.querySelector('.board-error.af-rail-crit')`);
  assert.match(await browser.evalJs(`document.querySelector('.board-error').innerText`), /Falha simulada no board\./);
  await setScenario('default');
  await browser.evalJs(`document.querySelector('.board-error button').click()`);
  await browser.waitFor(`document.querySelectorAll('.board-stage-pill').length === 8`);

  // No horizontal overflow at 390, 768, 1024, 1440 in both dark and light themes
  for (const theme of ['dark', 'light']) {
    await browser.evalJs(`
      localStorage.setItem('factory_dashboard_theme', '${theme}');
      document.documentElement.setAttribute('data-theme', '${theme}');
    `);
    for (const [width, height, mobile] of [
      [390, 844, true],
      [768, 1024, false],
      [1024, 768, false],
      [1440, 900, false],
    ]) {
      await browser.setViewport(width, height, mobile);
      await new Promise((r) => setTimeout(r, 80));
      const metrics = await browser.evalJs(`({ innerW: window.innerWidth, scrollW: document.documentElement.scrollWidth })`);
      assert.equal(metrics.innerW, width, `Viewport zoomed out at ${width}px (${theme}): innerWidth=${metrics.innerW}`);
      assert.ok(metrics.scrollW - width <= 0, `Horizontal overflow at ${width}px (${theme}): ${metrics.scrollW - width}px`);
    }
  }

  assert.deepEqual(await browser.evalJs(`window.__boardCsp || []`), []);
  assert.deepEqual(browser.pageErrors, []);
});
