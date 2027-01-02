#!/usr/bin/env node
// Real-browser E2E tests for the React Task page (header, proof, and 2.5D factory floor).

import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

let mock;
let browser;
let baseUrl;
let signedIn = false;

const post = (path, body = {}) =>
  fetch(`${baseUrl}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });

const setScenario = (scenario) => post('/__dev/scenario', { scenario });

async function openTask(hash) {
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/${hash}`);
  if (!signedIn) {
    await browser.waitFor(`document.querySelector('#login-password')`);
    await browser.evalJs(`
      document.querySelector('#login-password').value = '${DEV_PASSWORD}';
      document.querySelector('form button[type="submit"]').click();
    `);
    await browser.waitFor(`!document.querySelector('#login-password')`);
    signedIn = true;
  }
  await browser.waitFor(`document.querySelector('#detail-title')`);
}

async function waitForTask(number) {
  await browser.waitFor(
    `document.querySelector('.task-header')?.textContent.includes('#${number}') && document.querySelector('.iso-svg')`,
  );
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

function rectsOverlap(a, b) {
  return !(a.right <= b.left + 1 || a.left >= b.right - 1 || a.bottom <= b.top + 1 || a.top >= b.bottom - 1);
}

async function checkNoHudTagOverlap() {
  const tags = await browser.evalJs(`Array.from(document.querySelectorAll('.iso-tags rect')).map((r) => {
    const b = r.getBoundingClientRect();
    return { left: b.left, right: b.right, top: b.top, bottom: b.bottom };
  })`);
  for (let i = 0; i < tags.length; i += 1) {
    for (let j = i + 1; j < tags.length; j += 1) {
      assert.equal(rectsOverlap(tags[i], tags[j]), false, `SVG HUD tags ${i} and ${j} overlap: ${JSON.stringify(tags[i])} vs ${JSON.stringify(tags[j])}`);
    }
  }
}

test.before(async () => {
  mock = createMockServer({ scenario: 'task', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__taskCsp = [];
      document.addEventListener('securitypolicyviolation', (e) => window.__taskCsp.push(e.violatedDirective + ':' + e.blockedURI));`,
  });
  await browser.setViewport(1280, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('1. Header, proof and 4-part floor (601): controls, live elapsed, mini-log, selection and Ver execução', async () => {
  await setScenario('task');
  await openTask('#item/octo-org/example/601');
  await waitForTask(601);
  await browser.waitFor(`document.querySelector('.mini-log')?.textContent.includes('Editar o endpoint')`);

  const info = await browser.evalJs(`(() => {
    const chip = document.querySelector('.task-issue-chip');
    const stopBtn = document.querySelector('[data-focus-key="task-stop"]');
    const moveBtn = document.querySelector('[data-focus-key="task-move"]');
    const proof = document.querySelector('[aria-labelledby="vs-heading"]');
    const prLink = proof?.querySelector('a.cvp-box-link');
    const live = document.querySelector('.task-header-status [data-live-elapsed]');
    const svg = document.querySelector('.iso-svg');
    const selected = document.querySelector('.part-row.selected');
    const rows = Array.from(document.querySelectorAll('.part-row'));
    return {
      chipText: chip?.textContent.trim(),
      chipHref: chip?.getAttribute('href'),
      stopText: stopBtn?.textContent.trim(),
      moveText: moveBtn?.textContent.trim(),
      title: document.querySelector('#detail-title')?.textContent.trim(),
      stageLine: document.querySelector('.task-header-stage-line')?.textContent.trim(),
      segs: document.querySelectorAll('.af-seg').length,
      liveText1: live?.textContent.trim(),
      proofChip: proof?.querySelector('.af-chip')?.textContent.trim(),
      proofClaim: proof?.querySelector('.cvp-box-claim')?.innerText || '',
      proofPrHref: prLink?.getAttribute('href'),
      proofPrText: prLink?.innerText || '',
      svgRole: svg?.getAttribute('role'),
      svgLabel: svg?.getAttribute('aria-label'),
      svgFocusable: document.querySelectorAll('.iso-svg [tabindex]').length,
      stationCount: document.querySelectorAll('.iso-station[data-iso]').length,
      selectedId: selected?.dataset.partId,
      rowIds: rows.map((r) => r.dataset.partId),
      rowChips: rows.map((r) => r.querySelector('.af-chip')?.textContent.trim()),
      hasProgressBar: Boolean(document.querySelector('.parts-list progress, .parts-list .forge-bar')),
      hasPctInTag: /%/.test(document.querySelector('.iso-tags')?.textContent || ''),
      miniLog: document.querySelector('.mini-log')?.textContent || '',
      expandedCount: window.__factoryState.detailUi.expandedRuns.size,
      selectedRun: window.__factoryState.detailUi.selectedRun,
      hasSimButtons: /Simular|Falha|↺/.test(document.querySelector('.iso-panel')?.querySelector('button')?.textContent || ''),
    };
  })()`);

  assert.equal(info.chipText, 'octo-org/example #601');
  assert.equal(info.chipHref, 'https://github.com/octo-org/example/issues/601');
  assert.equal(info.stopText, '■ Parar');
  assert.equal(info.moveText, '⇄ Mover');
  assert.equal(info.title, 'Integração Pix Instantâneo');
  assert.match(info.stageLine, /ETAPA 4\/8 · EM DESENVOLVIMENTO/);
  assert.equal(info.segs, 8);
  assert.ok(info.liveText1);
  assert.equal(info.proofChip, 'SINCRONIZADO');
  assert.match(info.proofClaim, /Editar o endpoint/);
  assert.match(info.proofClaim, /Engineer · Codex/);
  assert.equal(info.proofPrHref, 'https://github.com/octo-org/example/pull/88');
  assert.match(info.proofPrText, /PROVA GITHUB PR #88/);
  assert.match(info.proofPrText, /Testes passaram/);
  assert.equal(info.svgRole, 'img');
  assert.ok(info.svgLabel && info.svgLabel.length > 5);
  assert.equal(info.svgFocusable, 0, 'SVG stations must stay out of keyboard tab order');
  assert.equal(info.stationCount, 5);
  assert.equal(info.selectedId, 'api', 'running part is selected by default');
  assert.deepEqual(info.rowIds, ['schema', 'api', 'hook', 'e2e', 'qa']);
  assert.deepEqual(info.rowChips, ['ACEITA', 'FORJANDO', 'UNINDO', 'AGUARDANDO', 'AGUARDANDO']);
  assert.equal(info.hasProgressBar, false, 'no progress bars or invented percentages');
  assert.equal(info.hasPctInTag, false, 'no percentages in SVG tags');
  assert.match(info.miniLog, /Sandbox pronto/);
  assert.match(info.miniLog, /Rodar os testes/);
  assert.match(info.miniLog, /Editar o endpoint/);
  assert.equal(info.expandedCount, 0, 'selecting a floor part must not open it in Execuções');
  assert.equal(info.selectedRun, 'run-601-api');
  assert.equal(info.hasSimButtons, false);

  await checkNoHudTagOverlap();

  // Touch target size >= 44px
  assert.deepEqual(await smallTargets('[data-focus-key="task-stop"], [data-focus-key="task-move"], .cvp-box-link, .part-row-btn, .task-meta-link'), []);

  // Live elapsed timer ticks
  await browser.waitFor(`document.querySelector('.task-header-status [data-live-elapsed]')?.textContent.trim() !== ${JSON.stringify(info.liveText1)}`, 5000);

  // Selecting via SVG click updates selected card & keeps aria-pressed in sync
  await browser.evalJs(`document.querySelector('.iso-station[data-iso="schema"]').dispatchEvent(new MouseEvent('click', { bubbles: true }))`);
  await browser.waitFor(`document.querySelector('.part-row.selected')?.dataset.partId === 'schema'`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="part-node:schema"]').getAttribute('aria-pressed')`), 'true');

  // Selecting via keyboard-focused list button keeps focus
  await browser.evalJs(`(() => {
    const btn = document.querySelector('[data-focus-key="part-node:api"]');
    btn.focus();
    btn.click();
  })()`);
  await browser.waitFor(`document.querySelector('.part-row.selected')?.dataset.partId === 'api'`);
  assert.equal(await browser.evalJs(`document.activeElement?.dataset?.focusKey`), 'part-node:api');

  // Live polling updates the selected mini-log without opening it in Execuções
  await post('/__dev/advance-live-trace', {
    key: 'octo-org/example#601:run-601-api',
    step: { seq: 4, at: new Date().toISOString(), kind: 'tool', status: 'running', title: 'Validar assinatura HMAC', tool: 'terminal', command: 'pytest -k hmac' },
  });
  await browser.waitFor(`document.querySelector('.mini-log')?.textContent.includes('Validar assinatura HMAC')`, 5500);
  const logLines = await browser.evalJs(`document.querySelector('.mini-log').textContent.trim().split('\\n')`);
  assert.equal(logLines.length, 3, 'mini-log shows only the last 3 steps');
  assert.equal(await browser.evalJs(`window.__factoryState.detailUi.expandedRuns.size`), 0);

  // "Ver execução" opens runs section with that run expanded
  await browser.evalJs(`document.querySelector('[data-focus-key="part-run:run-601-api"]').click()`);
  await browser.waitFor(`window.location.hash.endsWith('/runs')`);
  assert.equal(await browser.evalJs(`window.__factoryState.detailUi.expandedRuns.has('run-601-api')`), true);
});

test('2. Live update (/api/v1/stream) keeps the same SVG DOM nodes and animation.currentTime', async () => {
  await setScenario('task');
  await openTask('#item/octo-org/example/601');
  await waitForTask(601);
  await new Promise((r) => setTimeout(r, 200));

  const before = await browser.evalJs(`(() => {
    const svg = document.querySelector('.iso-svg');
    const p2 = document.querySelector('.iso-station[data-iso="api"]');
    const prism = document.querySelector('.prism-float');
    window.__savedSvg = svg;
    window.__savedP2 = p2;
    const anim = prism ? prism.getAnimations()[0] : null;
    window.__savedAnim = anim;
    return { t0: anim ? anim.currentTime : null };
  })()`);
  assert.notEqual(before.t0, null, 'floating prism should have a running animation');

  await post('/__dev/trigger-sse', { mutateTitle: 'Integração Pix Atualizada SSE' });
  await browser.waitFor(`document.querySelector('#detail-title')?.textContent.includes('Atualizada SSE')`);

  const after = await browser.evalJs(`(() => {
    const svg = document.querySelector('.iso-svg');
    const p2 = document.querySelector('.iso-station[data-iso="api"]');
    const prism = document.querySelector('.prism-float');
    const anim = prism ? prism.getAnimations()[0] : null;
    return {
      sameSvg: svg === window.__savedSvg,
      sameP2: p2 === window.__savedP2,
      sameAnim: anim === window.__savedAnim,
      t1: anim ? anim.currentTime : null,
    };
  })()`);

  assert.equal(after.sameSvg, true, 'SSE update must reuse the same SVG element');
  assert.equal(after.sameP2, true, 'SSE update must reuse unchanged station elements');
  assert.equal(after.sameAnim, true, 'SSE update must keep the same animation instance');
  assert.ok(after.t1 >= before.t0, `animation.currentTime must not reset (${before.t0} -> ${after.t1})`);
});

test('3. Exact prototype diamond coordinates when 3 parts + 1 gate form a diamond', async () => {
  await setScenario('task');
  await openTask('#item/octo-org/example/601');
  await waitForTask(601);

  await browser.evalJs(`(() => {
    const st = window.__factoryState;
    st.detail.data = {
      ...st.detail.data,
      plan: {
        contract: '',
        warnings: [],
        parts: [
          { id: 'p1', title: 'Schema', task: 'Schema', state: 'accepted', depends_on: [] },
          { id: 'p2', title: 'API', task: 'API', state: 'running', depends_on: ['p1'] },
          { id: 'p3', title: 'Webhook', task: 'Webhook', state: 'joining', depends_on: ['p1'] },
        ],
      },
      reviews: [],
      runs: [],
      run: null,
    };
    window.dispatchEvent(new Event('resize'));
    document.querySelector('[data-focus-key="part-node:p2"]')?.click();
  })()`);
  await browser.waitFor(`document.querySelectorAll('.iso-station[data-iso]').length === 4`);
  const geom = await browser.evalJs(`({
    viewBox: document.querySelector('.iso-svg')?.getAttribute('viewBox'),
    p1: document.querySelector('.iso-station[data-iso="p1"]')?.getAttribute('transform'),
    p2: document.querySelector('.iso-station[data-iso="p2"]')?.getAttribute('transform'),
    p3: document.querySelector('.iso-station[data-iso="p3"]')?.getAttribute('transform'),
    qa: document.querySelector('.iso-station[data-iso="qa"]')?.getAttribute('transform'),
  })`);
  assert.equal(geom.viewBox, '0 0 600 356');
  assert.equal(geom.p1, 'translate(300,96)');
  assert.equal(geom.p2, 'translate(162,174)');
  assert.equal(geom.p3, 'translate(438,174)');
  assert.equal(geom.qa, 'translate(300,252)');
});

test('4. Shapes: no plan (602), 20 parts (603), failed (604), round 2 (607), sensitive disagree (608), closed (609), waiting (610), hostile (611)', async () => {
  await setScenario('task');

  // 602: no plan -> 1 task station + 1 QA gate, SEM PROVA
  await openTask('#item/octo-org/example/602');
  await waitForTask(602);
  const s602 = await browser.evalJs(`({
    stations: document.querySelectorAll('.iso-station[data-iso]').length,
    proofChip: document.querySelector('[aria-labelledby="vs-heading"] .af-chip')?.textContent.trim(),
    hasNoPr: /Sem PR aberto/.test(document.querySelector('[aria-labelledby="vs-heading"]')?.innerText || ''),
  })`);
  assert.equal(s602.stations, 2);
  assert.equal(s602.proofChip, 'SEM PROVA');
  assert.equal(s602.hasNoPr, true);

  // 603: 20 parts + QA gate, readable on phone without page overflow
  await browser.setViewport(390, 844, true);
  await openTask('#item/octo-org/example/603');
  await waitForTask(603);
  await new Promise((r) => setTimeout(r, 150));
  const s603 = await browser.evalJs(`({
    stations: document.querySelectorAll('.iso-station[data-iso]').length,
    boxScrolls: document.querySelector('.iso-stage-box').scrollWidth > document.querySelector('.iso-stage-box').clientWidth,
    pageOverflow: document.documentElement.scrollWidth > window.innerWidth + 1,
    queuedWait: document.querySelector('[data-part-id="p10"]')?.innerText || '',
  })`);
  assert.equal(s603.stations, 21);
  assert.equal(s603.boxScrolls, true, '20-part scene scrolls inside its own box on phone');
  assert.equal(s603.pageOverflow, false, 'page must not overflow horizontally on phone');
  assert.match(s603.queuedWait, /Sem memória livre no servidor agora/);
  await checkNoHudTagOverlap();
  await browser.setViewport(1280, 900, false);

  // 604: failed part + broken belt marker + wait reason
  await openTask('#item/octo-org/example/604');
  await waitForTask(604);
  const s604 = await browser.evalJs(`({
    hasAlarm: Boolean(document.querySelector('.alarm-flash')),
    hasBrokenMark: /✕/.test(document.querySelector('.iso-svg')?.textContent || ''),
    stopBtn: Boolean(document.querySelector('[data-focus-key="task-stop"]')),
    uiWait: document.querySelector('[data-part-id="ui"]')?.innerText || '',
  })`);
  assert.equal(s604.hasAlarm, true);
  assert.equal(s604.hasBrokenMark, true);
  assert.equal(s604.stopBtn, false);
  assert.match(s604.uiWait, /Aguarda: Ler o arquivo OFX/);

  // 607: round 2 flag in header
  await openTask('#item/octo-org/example/607');
  await waitForTask(607);
  assert.match(await browser.evalJs(`document.querySelector('.task-header-flags')?.innerText || ''`), /Rodada 2/);

  // 608: sensitive task -> 2 review gates that disagree
  await openTask('#item/octo-org/example/608');
  await waitForTask(608);
  const s608 = await browser.evalJs(`({
    flags: document.querySelector('.task-header-flags')?.innerText || '',
    rows: Array.from(document.querySelectorAll('.part-row')).map((r) => ({ id: r.dataset.partId, text: r.innerText })),
    tags: document.querySelector('.iso-tags')?.textContent || '',
  })`);
  assert.match(s608.flags, /SENSÍVEL/);
  assert.equal(s608.rows.length, 3);
  assert.match(s608.rows[1].text, /Comportamento/);
  assert.match(s608.rows[1].text, /As revisões divergem/);
  assert.match(s608.rows[2].text, /Segurança/);
  assert.match(s608.rows[2].text, /As revisões divergem/);
  assert.match(s608.tags, /QA1 · DIVERGE/);
  assert.match(s608.tags, /QA2 · DIVERGE/);

  // 609: closed outcome in header, no stop/move buttons
  await openTask('#item/octo-org/example/609');
  await waitForTask(609);
  assert.match(await browser.evalJs(`document.querySelector('.task-header-flags')?.innerText || ''`), /Concluída/);
  assert.equal(await browser.evalJs(`document.querySelectorAll('.task-header-actions button').length`), 0);

  // 610: never ran -> gate waits
  await openTask('#item/octo-org/example/610');
  await waitForTask(610);
  const s610 = await browser.evalJs(`Array.from(document.querySelectorAll('.part-row')).map((r) => r.querySelector('.af-chip')?.textContent.trim())`);
  assert.deepEqual(s610, ['AGUARDANDO', 'AGUARDANDO']);

  // 611: hostile title & part id rendered strictly as text
  await browser.evalJs(`window.__xss = undefined`);
  await openTask('#item/octo-org/example/611');
  await waitForTask(611);
  const s611 = await browser.evalJs(`({
    xss: window.__xss,
    imgs: document.querySelectorAll('#main-content img').length,
    scripts: document.querySelectorAll('#main-content script').length,
    title: document.querySelector('#detail-title')?.textContent || '',
  })`);
  assert.equal(s611.xss, undefined);
  assert.equal(s611.imgs, 0);
  assert.equal(s611.scripts, 0);
  assert.match(s611.title, /<img src=x onerror=alert\(1\)>/);
});

test('5. Conflict proof (CONFLITO ATIVO), queued stop button, removed issue, pending/closing/returning flags', async () => {
  // Moved from test-browser.mjs "3. Item detail" (claim vs proof conflict) and test-unit.mjs stop on queued
  await setScenario('default');
  await openTask('#item/octo-org/example/102');
  await waitForTask(102);
  const c102 = await browser.evalJs(`({
    chip: document.querySelector('[aria-labelledby="vs-heading"] .af-chip')?.textContent.trim(),
    claim: document.querySelector('.cvp-box-claim')?.innerText || '',
    pr: document.querySelector('.cvp-box-link')?.innerText || '',
    prCls: document.querySelector('.cvp-box-link')?.className || '',
  })`);
  assert.equal(c102.chip, 'CONFLITO ATIVO');
  assert.match(c102.claim, /todos os testes estão passando/i);
  assert.match(c102.pr, /Testes falharam/i);
  assert.match(c102.prCls, /\bcrit\b/);

  // Moved from test-browser.mjs "9. a removed issue"
  await setScenario('history');
  await openTask('#item/octo-org/example/202');
  await waitForTask(202);
  const r202 = await browser.evalJs(`({
    flags: document.querySelector('.task-header-flags')?.innerText || '',
    chipTag: document.querySelector('.task-issue-chip')?.tagName,
    actions: document.querySelectorAll('.task-header-actions button').length,
  })`);
  assert.match(r202.flags, /Issue removida/);
  assert.equal(r202.chipTag, 'SPAN', 'removed issue chip is not a link');
  assert.equal(r202.actions, 0);

  // Stop enabled on queued run + closing.error + returning + pending label
  await setScenario('task');
  await openTask('#item/octo-org/example/602');
  await waitForTask(602);
  await browser.evalJs(`(() => {
    const st = window.__factoryState;
    const item = st.detail.data;
    item.run = { id: 'rq', role: 'engineer', state: 'queued', started_at: new Date().toISOString() };
    item.runs = [item.run];
    item.closing = { outcome: 'cancelled', error: 'Falha ao fechar PR.' };
    item.returning = { from: 'review', to: 'refining', reason: 'Ajustar', keep_code: true, at: new Date().toISOString() };
    st.pendingItems[item.repo + '#' + item.number] = { label: 'Parando execução…' };
    document.querySelector('[data-focus-key="sidebar-theme"]').click();
  })()`);
  await browser.waitFor(`document.querySelector('.task-header-flags')?.innerText.includes('Falha ao fechar PR.')`);
  const extra = await browser.evalJs(`({
    stopDisabled: document.querySelector('[data-focus-key="task-stop"]')?.disabled,
    flags: document.querySelector('.task-header-flags')?.innerText || '',
  })`);
  assert.equal(extra.stopDisabled, true, 'stop button shows on queued run and disables while pending');
  assert.match(extra.flags, /Parando execução…/);
  assert.match(extra.flags, /Falha ao fechar PR\./);
  assert.match(extra.flags, /Devolvida para Refinamento/);
  await browser.evalJs(`delete window.__factoryState.pendingItems['octo-org/example#602']`);
});

// Shows the page of task 602 with other data, as if the factory had sent it.
async function showTask(patch, projects) {
  await browser.evalJs(`(() => {
    const st = window.__factoryState;
    const p = ${JSON.stringify({ blocked: false, blocked_reason: '', owner_action: null, plan: null, reviews: [], pr: null, ...patch })};
    st.detail.data = { ...st.detail.data, ...p, run: p.run ?? (p.runs ? p.runs.at(-1) : null), runs: p.runs ?? [] };
    const projects = ${JSON.stringify(projects ?? null)};
    if (projects) st.projects.data = { ...st.projects.data, projects };
    document.querySelector('.part-row-btn[aria-pressed="false"]').click();
  })()`);
  await new Promise((r) => setTimeout(r, 120));
  return browser.evalJs(`({
    text: document.querySelector('#main-content').innerText,
    buttons: Array.from(document.querySelectorAll('#main-content button')).map((b) => b.innerText.trim()),
    claim: document.querySelector('.cvp-box-claim').innerText,
    stage: document.querySelector('.task-header-stage-line').innerText,
    retry: Boolean(document.querySelector('[data-focus-key="problem-retry"]')),
    stop: Boolean(document.querySelector('[data-focus-key="task-stop"]')),
  })`);
}

test('5b. The latest run decides what can be done, and an old failure does not ask for a retry', async () => {
  await setScenario('task');
  await openTask('#item/octo-org/example/602');
  await waitForTask(602);
  const run = (id, state, extra = {}) => ({ id, role: 'engineer', attempt: 1, state, summary: `resumo ${id}`, ...extra });

  const stopped = await showTask({ stage: 'in-progress', runs: [run('a', 'failed'), run('b', 'stopped')] });
  assert.match(stopped.claim, /resumo b/);
  assert.equal(stopped.stop, false);
  assert.equal(stopped.retry, true, 'a stopped run can be tried again');

  const queued = await showTask({ stage: 'in-progress', runs: [run('a', 'failed'), run('b', 'queued')] });
  assert.equal(queued.stop, true);
  assert.equal(queued.retry, false);

  const removed = await showTask({ stage: 'in-progress', removed: true, runs: [run('a', 'stopped')] });
  assert.equal(removed.stop, false);
  assert.equal(removed.retry, false);

  const review = { removed: false, runs: [run('r', 'failed', { role: 'reviewer', error: 'A execução falhou no Hermes.' })] };
  const inReview = await showTask({ ...review, stage: 'review' });
  assert.match(inReview.text, /Execução do Reviewer falhou/);
  assert.equal(inReview.retry, true);
  const inPr = await showTask({ ...review, stage: 'pull-request' });
  assert.match(inPr.stage, /PULL REQUEST/);
  assert.match(inPr.text, /A última revisão não foi concluída, mas o item já avançou para Pull request\./);
  assert.equal(inPr.retry, false);
  assert.doesNotMatch(inPr.text, /Execução do Reviewer falhou/);
  const inStaging = await showTask({ ...review, stage: 'staging' });
  assert.match(inStaging.text, /A última revisão não foi concluída\. O PR já foi aprovado e mergeado\./);
  assert.equal(inStaging.retry, false);

  const staging = { stage: 'staging', runs: [] };
  const without = await showTask(staging, [{ repo: 'octo-org/example', deploy_configured: false }]);
  assert.match(without.text, /ainda não tem ambiente de homologação configurado, e nada será publicado\./);
  const withDeploy = await showTask(staging, [{ repo: 'octo-org/example', deploy_configured: true }]);
  assert.doesNotMatch(withDeploy.text, /ainda não tem ambiente de homologação configurado/);
});

test('6. Reduced motion stops CSS animations and removes animateMotion; responsive widths, themes, and CSP', async () => {
  await setScenario('task');
  await browser.send('Emulation.setEmulatedMedia', {
    features: [{ name: 'prefers-reduced-motion', value: 'reduce' }],
  });
  await openTask('#item/octo-org/example/601');
  await waitForTask(601);
  await new Promise((r) => setTimeout(r, 150));

  const rm = await browser.evalJs(`({
    animateMotionCount: document.querySelectorAll('.iso-svg animateMotion').length,
    prismAnim: getComputedStyle(document.querySelector('.prism-float')).animationName,
    beltAnim: getComputedStyle(document.querySelector('.belt-tread')).animationName,
  })`);
  assert.equal(rm.animateMotionCount, 0, 'SMIL animateMotion must stop under prefers-reduced-motion');
  assert.equal(rm.prismAnim, 'none');
  assert.equal(rm.beltAnim, 'none');

  await browser.send('Emulation.setEmulatedMedia', {
    features: [{ name: 'prefers-reduced-motion', value: 'no-preference' }],
  });

  // Zero horizontal overflow at 390, 768, 1024, 1440 in both dark and light themes
  for (const theme of ['dark', 'light']) {
    await browser.evalJs(`document.documentElement.setAttribute('data-theme', '${theme}')`);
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

  assert.deepEqual(await browser.evalJs(`window.__taskCsp || []`), []);
  assert.deepEqual(browser.pageErrors, []);
});
