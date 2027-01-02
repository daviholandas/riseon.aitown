#!/usr/bin/env node
// Real-browser E2E tests for OwnerCard, Dialog, TaskDialogs, and TaskActionsMenu using headless Chrome via CDP.

import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';
import { splitTaskBody, stripGeneratedBlocks } from '../src/task/body.ts';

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
const setActionControl = (body) => post('/__dev/action-control', body);

async function press(key, { code = key, keyCode } = {}) {
  await browser.send('Input.dispatchKeyEvent', { type: 'rawKeyDown', key, code, windowsVirtualKeyCode: keyCode, nativeVirtualKeyCode: keyCode });
  await browser.send('Input.dispatchKeyEvent', { type: 'keyUp', key, code, windowsVirtualKeyCode: keyCode, nativeVirtualKeyCode: keyCode });
}

async function openTask(number, repo = 'octo-org/example') {
  const hash = `#item/${repo}/${number}`;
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
  await browser.waitFor(`document.querySelector('#main-content.task-main')`);
  await browser.waitFor(`window.__factoryState.detail.data?.number === ${number}`);
}

async function openSidebar() {
  const expanded = await browser.evalJs(`document.querySelector('.menu-toggle')?.getAttribute('aria-expanded')`);
  if (expanded === 'false') {
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
    await browser.waitFor(`document.querySelector('.sidebar-filters')`);
  }
}

async function closeSidebar() {
  const expanded = await browser.evalJs(`document.querySelector('.menu-toggle')?.getAttribute('aria-expanded')`);
  if (expanded === 'true') {
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
  }
}

async function openDialogViaState(name) {
  await browser.evalJs(`window.__factoryState.detailUi.dialog = ${JSON.stringify(name)}`);
  await post('/__dev/trigger-sse', {});
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open]')`);
}

async function setInputValue(selector, value) {
  await browser.evalJs(`(() => {
    const el = document.querySelector(${JSON.stringify(selector)});
    if (!el) throw new Error('missing ' + ${JSON.stringify(selector)});
    const proto = el.tagName === 'TEXTAREA' ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    const setter = Object.getOwnPropertyDescriptor(proto, 'value').set;
    setter.call(el, ${JSON.stringify(value)});
    el.dispatchEvent(new Event('input', { bubbles: true }));
    el.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
}

async function setInterceptedDetail(item, projects = null) {
  await browser.evalJs(`(() => {
    window.__taOrigFetch ||= window.fetch;
    window.__taCalls = [];
    window.__taOverrideItem = ${JSON.stringify(item)};
    window.__taOverrideProjects = ${JSON.stringify(projects)};
    window.fetch = async (input, init) => {
      const url = typeof input === 'string' ? input : input.url;
      const method = (init?.method || 'GET').toUpperCase();
      window.__taCalls.push({ url, method, body: init?.body || null });
      if (window.__taOverrideItem && method === 'GET' && /\\/api\\/v1\\/items\\/[^/]+\\/[^/]+\\/${item.number}$/.test(url)) {
        return new Response(JSON.stringify(window.__taOverrideItem), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (window.__taOverrideProjects && method === 'GET' && url.includes('/api/v1/projects')) {
        return new Response(JSON.stringify(window.__taOverrideProjects), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (method === 'POST' && url.endsWith('/answer')) {
        return new Response(JSON.stringify({ ...window.__taOverrideItem, blocked: false, blocked_reason: null }), {
          status: 202,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      return window.__taOrigFetch(input, init);
    };
  })()`);
}

async function clearIntercept() {
  await browser.evalJs(`(() => {
    if (window.__taOrigFetch) window.fetch = window.__taOrigFetch;
    window.__taOverrideItem = null;
    window.__taOverrideProjects = null;
  })()`);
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
  mock = createMockServer({ scenario: 'task', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__taCsp = [];
      document.addEventListener('securitypolicyviolation', (e) => window.__taCsp.push(e.violatedDirective + ':' + e.blockedURI));`,
  });
  await browser.setViewport(1280, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('body helpers: splitTaskBody and stripGeneratedBlocks drop only exact closed markers', () => {
  const withBlocks = [
    'Descrição da task.',
    '<!-- comentário do dono: não apagar -->',
    '',
    '<!-- aitown:lead-spec -->',
    '## Especificação',
    'Texto da spec.',
    '<!-- aitown:division -->',
    '## Division',
    'Duas partes.',
    '<!-- /aitown:division -->',
    '<!-- aitown:plan -->',
    '{"parts":[{"id":"a"}]}',
    '<!-- /aitown:plan -->',
    '<!-- nota final -->',
  ].join('\n');

  const split = splitTaskBody(withBlocks);
  assert.equal(split.hasSpec, true);
  assert.match(split.description, /<!-- comentário do dono: não apagar -->/);
  assert.equal(split.spec.includes('aitown:division'), false);
  assert.equal(split.spec.includes('aitown:plan'), false);

  const stripped = stripGeneratedBlocks(withBlocks);
  assert.equal(stripped.includes('aitown:lead-spec'), false);
  assert.equal(stripped.includes('aitown:division'), false);
  assert.equal(stripped.includes('aitown:plan'), false);
  assert.equal(stripped.includes('{"parts"'), false);
  assert.match(stripped, /Descrição da task\./);
  assert.match(stripped, /## Especificação/);
  assert.match(stripped, /Texto da spec\./);
  assert.match(stripped, /<!-- comentário do dono: não apagar -->/);
  assert.match(stripped, /<!-- nota final -->/);

  // Unclosed opening marker keeps the marker and everything after it visible.
  const unclosed = 'Intro\n<!-- aitown:plan -->\n{"parts":[]}\n<!-- instrução escondida -->';
  assert.equal(stripGeneratedBlocks(unclosed), unclosed);

  // Non-exact marker lines stay visible.
  const nonExact = 'Antes\n<!-- aitown:plan --> extra\n<!-- aitown:lead-spec extra -->';
  assert.equal(stripGeneratedBlocks(nonExact), nonExact);

  // CRLF line endings normalize cleanly.
  const crlf = 'Desc\r\n\r\n<!-- aitown:lead-spec -->\r\nSpec\r\n<!-- aitown:plan -->\r\n{}\r\n<!-- /aitown:plan -->\r\n';
  assert.equal(stripGeneratedBlocks(crlf), 'Desc\n\nSpec');
});

test('OwnerCard renders nothing when nothing waits for owner (#601, #602, #610)', async () => {
  await setScenario('task');
  for (const num of [601, 602, 610]) {
    await openTask(num);
    const hasCard = await browser.evalJs(`Boolean(document.querySelector('.owner-card, .owner-note'))`);
    assert.equal(hasCard, false, `task #${num} should have no OwnerCard or note`);
  }
});

test('Problem panel (#604 and traces #401): type, actor, reason, extras, actions, and no duplicate reason', async () => {
  await setScenario('task');
  await openTask(604);
  const info604 = await browser.evalJs(`(() => {
    const card = document.querySelector('.owner-card');
    const det = card?.querySelector('details.owner-details');
    return {
      text: card?.innerText || '',
      hasRailCrit: Boolean(card?.classList.contains('af-rail-crit')),
      detailsOpen: Boolean(det?.open),
      buttons: Array.from(card?.querySelectorAll('button') || []).map((b) => b.textContent.trim()),
    };
  })()`);
  assert.equal(info604.hasRailCrit, true);
  assert.match(info604.text, /Tipo: Task/);
  assert.match(info604.text, /Quem age agora: você/);
  assert.match(info604.text, /O teste de integração falhou\./);
  assert.equal(info604.detailsOpen, false, 'risks and tests details must start closed');
  assert.ok(info604.buttons.includes('Tentar novamente'));
  assert.ok(info604.buttons.some((b) => b.includes('Ver detalhes técnicos') || b.includes('Abrir passo que falhou')));
  assert.ok(info604.buttons.includes('Copiar relatório'));

  // Clicking "Ver detalhes técnicos" / "Abrir passo que falhou" switches to section "runs".
  await browser.evalJs(`document.querySelector('[data-focus-key="problem-open-failing"]').click()`);
  await browser.waitFor(`window.__factoryState.route.section === 'runs'`);

  // Traces scenario #401 (moved from test-browser.mjs "11. Run traces" problem panel)
  await setScenario('traces');
  await openTask(401);
  const info401 = await browser.evalJs(`(() => {
    const panel = document.querySelector('.owner-card')?.innerText || '';
    const main = document.querySelector('#main-content')?.innerText || '';
    const reason = 'A resposta do Lead foi rejeitada porque dois campos violaram o contrato.';
    return {
      panel,
      hasCopyBtn: Array.from(document.querySelectorAll('.owner-card button')).some((b) => b.textContent.includes('Copiar relatório')),
      hasRetryBtn: Array.from(document.querySelectorAll('.owner-card button')).some((b) => b.textContent.includes('Tentar novamente')),
      hasOpenBtn: Array.from(document.querySelectorAll('.owner-card button')).some((b) => b.textContent.includes('Ver detalhes técnicos') || b.textContent.includes('Abrir passo que falhou')),
      reasonOccurrences: main.split(reason).length - 1,
    };
  })()`);
  assert.match(info401.panel, /Lead/);
  assert.match(info401.panel, /acceptance_criteria\[0\]/);
  assert.match(info401.panel, /535 caracteres/);
  assert.equal(info401.hasCopyBtn, true);
  assert.equal(info401.hasRetryBtn, true);
  assert.equal(info401.hasOpenBtn, true);
  assert.equal(info401.reasonOccurrences, 1, 'Reason must not repeat on the page');
});

test('Blocked detail with agent question, saved/unsaved status, risks/tests, and infra problem type (moved from test-unit.mjs)', async () => {
  await setScenario('task');
  await openTask(601);

  const savedItem = {
    repo: 'octo-org/example',
    number: 991,
    title: 'Blocked saved',
    stage: 'in-progress',
    blocked: true,
    blocked_reason: '1. <img onerror=alert(1)>',
    allowed_moves: [],
    allowed_actions: ['archive'],
    run: {
      id: 'r1',
      role: 'engineer',
      state: 'failed',
      error: 'O Engineer relatou um impedimento.',
      blocked_reason: '1. <img onerror=alert(1)>',
      work_saved: true,
      risks: ['CI pendente'],
      tests_run: [{ command: 'test', passed: true, details: 'ok' }],
    },
    runs: [],
  };
  savedItem.runs = [savedItem.run];

  await setInterceptedDetail(savedItem);
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/991'`);
  await browser.waitFor(`window.__factoryState.detail.data?.number === 991 && document.querySelector('.owner-card')`);
  const saved = await browser.evalJs(`(() => {
    const card = document.querySelector('.owner-card');
    const text = card?.textContent || '';
    const det = card?.querySelector('details.owner-details');
    return {
      text,
      hasImg: card?.querySelectorAll('img').length || 0,
      hasTextarea: card?.querySelectorAll('textarea').length || 0,
      detailsOpen: Boolean(det?.open),
      orderOk: text.indexOf('O que falta de você') < text.indexOf('Responder e continuar') &&
        text.indexOf('Responder e continuar') < text.indexOf('Trabalho salvo para a próxima execução.') &&
        text.indexOf('Trabalho salvo para a próxima execução.') < text.indexOf('Riscos e testes relatados'),
    };
  })()`);
  assert.match(saved.text, /O que falta de você/);
  assert.match(saved.text, /<img onerror=alert\(1\)>/);
  assert.equal(saved.hasImg, 0);
  assert.equal(saved.hasTextarea, 1);
  assert.equal(saved.detailsOpen, false);
  assert.equal(saved.orderOk, true);

  // Answer draft persists through SSE refresh
  await setInputValue('#blocked-owner-answer', 'Use a opção A');
  await post('/__dev/trigger-sse', {});
  await new Promise((r) => setTimeout(r, 120));
  assert.equal(await browser.evalJs(`document.querySelector('#blocked-owner-answer')?.value`), 'Use a opção A');

  // Unsaved work with refusal reason
  const unsavedItem = {
    repo: 'octo-org/example',
    number: 992,
    title: 'Blocked unsaved',
    stage: 'in-progress',
    blocked: true,
    blocked_reason: 'O trabalho altera arquivos protegidos e não foi publicado.',
    allowed_moves: [],
    allowed_actions: ['archive'],
    run: {
      id: 'r2',
      role: 'engineer',
      state: 'failed',
      error: 'O trabalho altera arquivos protegidos e não foi publicado.',
      blocked_reason: '1. Qual opção você prefere?',
      work_saved: false,
    },
    runs: [],
  };
  unsavedItem.runs = [unsavedItem.run];
  await setInterceptedDetail(unsavedItem);
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/992'`);
  await browser.waitFor(`window.__factoryState.detail.data?.number === 992 && document.querySelector('.owner-card')?.textContent.includes('Qual opção')`);
  const unsaved = await browser.evalJs(`(() => {
    const card = document.querySelector('.owner-card');
    return {
      text: card?.textContent || '',
      hasTextarea: card?.querySelectorAll('textarea').length || 0,
      hasDetails: card?.querySelectorAll('details.owner-details').length || 0,
    };
  })()`);
  assert.match(unsaved.text, /Qual opção você prefere\?/);
  assert.match(unsaved.text, /Trabalho não salvo: O trabalho altera arquivos protegidos/);
  assert.equal(unsaved.hasTextarea, 1);
  assert.equal(unsaved.hasDetails, 0);

  // Infra problem type (detail part of test-unit.mjs)
  const infraItem = {
    repo: 'octo-org/example',
    number: 993,
    title: 'Infra stopped',
    stage: 'in-progress',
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
      actor: 'Operador / Dono',
      owner_action: 'Verifique runner, broker e Hermes no servidor e clique em Tentar novamente.',
      needs_owner: true,
    },
    run: { id: 'r20', role: 'engineer', state: 'failed', error: 'A execução falhou na infraestrutura da factory ou foi recusada pelo launcher.', problem_type: 'infrastructure' },
    runs: [],
  };
  infraItem.runs = [infraItem.run];
  await setInterceptedDetail(infraItem);
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/993'`);
  await browser.waitFor(`window.__factoryState.detail.data?.number === 993 && document.querySelector('.owner-card')?.textContent.includes('Infraestrutura')`);
  const infraText = await browser.evalJs(`document.querySelector('.owner-card')?.textContent || ''`);
  assert.match(infraText, /Tipo: Infraestrutura/);
  assert.match(infraText, /Quem age agora: Operador \/ Dono/);
  assert.match(infraText, /Tentar novamente/);
  assert.equal(infraText.includes('Opinião do agente'), false);

  await clearIntercept();
});

test('Readiness card (#605): validation, refusal keeps draft, live update keeps draft, submit succeeds', async () => {
  await setScenario('task');
  await openTask(605);

  const init = await browser.evalJs(`(() => {
    const card = document.querySelector('.owner-card');
    const det = card?.querySelector('details.owner-details');
    return {
      text: card?.textContent || '',
      radios: card?.querySelectorAll('input[type="radio"]').length || 0,
      checkedQ1: card?.querySelectorAll('input[type="radio"][name="rd-q1"]:checked').length || 0,
      hasQ1Text: Boolean(card?.querySelector('#rd-text-q1')),
      hasQ2Text: Boolean(card?.querySelector('#rd-text-q2')),
      detailsOpen: Boolean(det?.open),
    };
  })()`);
  assert.match(init.text, /O Lead precisa de respostas/);
  assert.match(init.text, /De qual sistema vêm os dados do relatório\?/);
  assert.match(init.text, /Como você confere que o relatório está certo\?/);
  assert.match(init.text, /Respostas anteriores \(1\)/);
  assert.equal(init.detailsOpen, false);
  assert.equal(init.checkedQ1, 0, 'with options nothing starts selected');
  assert.equal(init.hasQ1Text, false, 'text box hidden until "Outra resposta" is chosen');
  assert.equal(init.hasQ2Text, true, 'without options text box is always visible');
  assert.ok(init.radios >= 4);

  // Choosing "Outra resposta" reveals the free text box for q1
  await browser.evalJs(`Array.from(document.querySelectorAll('.owner-radio-row')).find((l) => l.textContent.includes('Outra resposta'))?.querySelector('input').click()`);
  await browser.waitFor(`document.querySelector('#rd-text-q1')`);

  // Submit empty shows inline errors near unanswered questions
  await browser.evalJs(`document.querySelector('.owner-card button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelectorAll('.owner-card .ta-field-error').length === 2`);

  // Answer q1 with radio, q2 with free text
  await browser.evalJs(`document.querySelector('input[type="radio"][name="rd-q1"]').click()`);
  await setInputValue('#rd-text-q2', 'Comparando com o extrato do banco.');

  // Live SSE keeps typed answer
  await post('/__dev/trigger-sse', {});
  await new Promise((r) => setTimeout(r, 120));
  assert.equal(await browser.evalJs(`document.querySelector('#rd-text-q2')?.value`), 'Comparando com o extrato do banco.');

  // Refusal keeps the form and text open with error
  await setActionControl({ errorStatus: 502, errorMessage: 'Erro ao gravar respostas.' });
  await browser.evalJs(`document.querySelector('.owner-card button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('.owner-card .ta-error-banner')?.textContent.includes('Erro ao gravar respostas.')`);
  assert.equal(await browser.evalJs(`document.querySelector('#rd-text-q2')?.value`), 'Comparando com o extrato do banco.');
  await setActionControl({ reset: true });

  // Success clears the readiness card
  await browser.evalJs(`document.querySelector('.owner-card button[type="submit"]').click()`);
  await browser.waitFor(`!document.querySelector('#readiness-heading')`);
});

test('Owner turn (#607) and approve spec (#606) cards, plus edit and approval dialogs', async () => {
  await setScenario('task');
  await openTask(607);
  const turnText = await browser.evalJs(`document.querySelector('.owner-card')?.textContent || ''`);
  assert.match(turnText, /Faltou o filtro por categoria\./);

  // Refusal keeps note
  await setInputValue('#owner-turn-note', 'Foque nos filtros');
  await setActionControl({ errorStatus: 502, errorMessage: 'Lead ocupado.' });
  await browser.evalJs(`document.querySelector('[data-focus-key="owner-turn-refine"]').click()`);
  await browser.waitFor(`document.querySelector('.owner-card .ta-error-banner')?.textContent.includes('Lead ocupado.')`);
  assert.equal(await browser.evalJs(`document.querySelector('#owner-turn-note')?.value`), 'Foque nos filtros');
  await setActionControl({ reset: true });

  // Edit button opens edit dialog with title, description, specification (no generated blocks)
  await browser.evalJs(`(() => {
    const btn = document.querySelector('[data-focus-key="owner-turn-edit"]');
    btn.focus();
    btn.click();
  })()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open] #ta-edit-title')`);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('#ta-edit-spec'))`), true);

  // Escape closes and restores focus to Edit button
  await press('Escape', { keyCode: 27 });
  await browser.waitFor(`!document.querySelector('dialog.ta-dialog[open]')`);
  assert.equal(await browser.evalJs(`document.activeElement?.dataset?.focusKey`), 'owner-turn-edit');

  // Call Lead succeeds
  await browser.evalJs(`document.querySelector('[data-focus-key="owner-turn-refine"]').click()`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="owner-turn-refine"]')`);

  // #606 Approve spec card + generated plan block hidden in Edit + Approve version conflict
  await openTask(606);
  const approveCard = await browser.evalJs(`document.querySelector('.owner-card')?.textContent || ''`);
  assert.match(approveCard, /O agendador e a cobrança não mudam os mesmos arquivos\./);
  assert.match(approveCard, /2 partes/);

  // "Ver divisão" goes to team section
  await browser.evalJs(`document.querySelector('[data-focus-key="approve-view-division"]').click()`);
  await browser.waitFor(`window.__factoryState.route.section === 'team'`);

  // Edit dialog on #606 hides <!-- aitown:plan --> and sends only changed fields
  await openSidebar();
  await browser.evalJs(`document.querySelector('[data-focus-key="task-action-edit"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open] #ta-edit-spec')`);
  const specVal = await browser.evalJs(`document.querySelector('#ta-edit-spec').value`);
  assert.equal(specVal.includes('aitown:plan'), false, 'generated plan block must not be shown');

  // Field validation near title (empty & reserved marker)
  await setInputValue('#ta-edit-title', '   ');
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-edit-title-err')`);
  await setInputValue('#ta-edit-title', 'Novo título 606');
  await setInputValue('#ta-edit-spec', specVal + '\n<!-- aitown:plan -->');
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-edit-spec-err')`);
  await setInputValue('#ta-edit-spec', specVal);

  // Live SSE changes content_version while editing -> draft kept + notice shown
  await post('/__dev/trigger-sse', { mutateNumber: 606, mutateTitle: 'Título externo 606' });
  await browser.waitFor(`document.querySelector('dialog.ta-dialog .ta-inline-notice')?.textContent.includes('rascunho foi mantido')`);
  assert.equal(await browser.evalJs(`document.querySelector('#ta-edit-title').value`), 'Novo título 606');

  // Dragging from inside a field and releasing on backdrop must NOT close the dialog
  const dragBox = await browser.evalJs(`(() => {
    const r = document.querySelector('#ta-edit-title').getBoundingClientRect();
    return { x: r.left + 20, y: r.top + r.height / 2 };
  })()`);
  await browser.send('Input.dispatchMouseEvent', { type: 'mousePressed', button: 'left', x: dragBox.x, y: dragBox.y, clickCount: 1 });
  await browser.send('Input.dispatchMouseEvent', { type: 'mouseMoved', button: 'left', x: 4, y: 4 });
  await browser.send('Input.dispatchMouseEvent', { type: 'mouseReleased', button: 'left', x: 4, y: 4, clickCount: 1 });
  await new Promise((r) => setTimeout(r, 80));
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('dialog.ta-dialog[open]'))`), true, 'drag release on backdrop must not close dialog');
  assert.equal(await browser.evalJs(`document.querySelector('#ta-edit-title').value`), 'Novo título 606');

  // Submit stale edit -> server refuses 409, dialog stays open with error text
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog .ta-error-banner')?.textContent.includes('mudou no GitHub')`);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('dialog.ta-dialog[open]'))`), true);
  await press('Escape', { keyCode: 27 });
  await browser.waitFor(`!document.querySelector('dialog.ta-dialog[open]')`);

  // Approve dialog on #606 strips generated markers & JSON, and shows paused note when project is paused
  await setInterceptedDetail(
    {
      repo: 'octo-org/example',
      number: 606,
      title: 'Cobrança recorrente',
      stage: 'refining',
      owner_action: 'approve_spec',
      allowed_moves: ['ready'],
      content_version: 'v-606',
      body_markdown: 'Texto visível.\n<!-- comentário do autor -->\n\n<!-- aitown:lead-spec -->\n## Especificação\nCriar cobrança.\n<!-- aitown:plan -->\n{"parts":[]}\n<!-- /aitown:plan -->\n',
      plan: { parts: [] },
    },
    { projects: [{ repo: 'octo-org/example', paused: true }] },
  );
  await post('/__dev/trigger-sse', {});
  await browser.waitFor(`window.__factoryState.detail.data?.content_version === 'v-606' && window.__factoryState.projects.data?.projects?.[0]?.paused === true`);
  await browser.evalJs(`document.querySelector('[data-focus-key="approve-open-dialog"]').click()`);
  await browser.waitFor(`document.querySelector('.ta-approve-preview')`);
  const approvePreview = await browser.evalJs(`({
    preview: document.querySelector('.ta-approve-preview').textContent,
    dialog: document.querySelector('dialog.ta-dialog').textContent,
  })`);
  assert.equal(approvePreview.preview.includes('aitown:lead-spec'), false);
  assert.equal(approvePreview.preview.includes('aitown:plan'), false);
  assert.equal(approvePreview.preview.includes('{"parts"'), false);
  assert.match(approvePreview.preview, /<!-- comentário do autor -->/);
  assert.match(approvePreview.dialog, /O projeto está pausado: a execução só começa quando o projeto for retomado\./);
  await press('Escape', { keyCode: 27 });
  await browser.waitFor(`!document.querySelector('dialog.ta-dialog[open]')`);
  await clearIntercept();

  // Clean #606 approve dialog test on default #101 (moved from test-browser.mjs)
  await setScenario('default');
  await openTask(101);
  await browser.evalJs(`document.querySelector('[data-focus-key="approve-open-dialog"]').click()`);
  await browser.waitFor(`document.querySelector('.ta-approve-preview')?.textContent.includes('CSV UTF-8')`);
  await post('/__dev/trigger-sse', { mutateTitle: 'Versão nova do extrato' });
  await browser.waitFor(`document.querySelector('dialog.ta-dialog .ta-inline-notice')?.textContent.includes('mudou')`);
  assert.match(await browser.evalJs(`document.querySelector('.ta-approve-preview h3').textContent`), /Versão nova do extrato/);
  // Acknowledge new version and approve
  await browser.evalJs(`document.querySelector('dialog.ta-dialog .af-btn-forge').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog .af-btn-forge')?.textContent.includes('Aprovar para Pronto')`);
  await browser.evalJs(`document.querySelector('dialog.ta-dialog .af-btn-forge').click()`);
  await browser.waitFor(`!document.querySelector('dialog.ta-dialog[open]')`);
  assert.equal(await browser.evalJs(`window.__factoryState.detail.data.stage`), 'ready');
});

test('Move/Return, Archive, Delete, Follow-up dialogs and TaskActionsMenu visibility', async () => {
  await setScenario('task');
  // #601: has allowed_returns ['refining', 'ready'] and has code (PR + engineer runs)
  await openTask(601);
  await openSidebar();
  const menu601 = await browser.evalJs(`Array.from(document.querySelectorAll('.ta-menu-group button')).map((b) => b.textContent.trim())`);
  assert.deepEqual(menu601, ['Encerrar task', 'Arquivar']);
  await closeSidebar();

  await openDialogViaState('move');
  await browser.evalJs(`document.querySelector('[data-return-target="refining"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-return-reason')`);
  assert.equal(await browser.evalJs(`document.querySelectorAll('input[name="ta-keep-code"]').length`), 2);
  assert.equal(await browser.evalJs(`document.querySelector('input[name="ta-keep-code"]').checked`), true);
  // Empty reason inline error
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-return-reason-err')`);
  // Refusal keeps open
  await setInputValue('#ta-return-reason', 'Refinar critérios.');
  await setActionControl({ errorStatus: 502, errorMessage: 'Falha ao devolver.' });
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog .ta-error-banner')?.textContent.includes('Falha ao devolver.')`);
  await setActionControl({ reset: true });
  // Success returns task
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`!document.querySelector('dialog.ta-dialog[open]')`);
  assert.equal(await browser.evalJs(`window.__factoryState.detail.data.stage`), 'refining');

  // #610: backlog task with edit, archive, delete (and close-task since open)
  await openTask(610);
  await openSidebar();
  const menu610 = await browser.evalJs(`Array.from(document.querySelectorAll('.ta-menu-group button')).map((b) => b.textContent.trim())`);
  assert.deepEqual(menu610, ['Editar', 'Encerrar task', 'Arquivar', 'Excluir']);

  // Edit only title (sends only changed field)
  await browser.evalJs(`document.querySelector('[data-focus-key="task-action-edit"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-edit-title')`);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('#ta-edit-spec'))`), false);
  await setInputValue('#ta-edit-title', 'Comprovante por e-mail v2');
  await setActionControl({ errorStatus: 502, errorMessage: 'Edição recusada.' });
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog .ta-error-banner')?.textContent.includes('Edição recusada.')`);
  await setActionControl({ reset: true });
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`!document.querySelector('dialog.ta-dialog[open]')`);
  assert.equal(await browser.evalJs(`window.__factoryState.detail.data.title`), 'Comprovante por e-mail v2');

  // Delete requires exact number
  await openSidebar();
  await browser.evalJs(`document.querySelector('[data-focus-key="task-action-delete"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-delete-confirm')`);
  await setInputValue('#ta-delete-confirm', '999');
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-delete-confirm-err')`);
  await setInputValue('#ta-delete-confirm', '610');
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`window.__factoryState.route.view === 'board'`);

  // #609: done task has only follow_up and archive
  await openTask(609);
  const note609 = await browser.evalJs(`document.querySelector('.owner-note')?.textContent || ''`);
  assert.match(note609, /Task encerrada: Concluída/);
  await openSidebar();
  const menu609 = await browser.evalJs(`Array.from(document.querySelectorAll('.ta-menu-group button')).map((b) => b.textContent.trim())`);
  assert.deepEqual(menu609, ['Continuar em nova task', 'Arquivar']);

  // Follow-up dialog validation + success
  await browser.evalJs(`document.querySelector('[data-focus-key="task-action-follow-up"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-fu-title')`);
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-fu-title-err')`);
  await setInputValue('#ta-fu-title', 'Acompanhamento 609');
  await setInputValue('#ta-fu-body', 'Detalhes do acompanhamento.');
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`window.__factoryState.detail.data?.title === 'Acompanhamento 609'`);

  // Archive dialog on open task warns about cancellation
  await openSidebar();
  await browser.evalJs(`document.querySelector('[data-focus-key="task-action-archive"]').click()`);
  await browser.waitFor(`document.querySelector('#ta-archive-reason')`);
  assert.match(await browser.evalJs(`document.querySelector('dialog.ta-dialog').textContent`), /será cancelada/);
  await setInputValue('#ta-archive-reason', 'Teste de arquivo');
  await browser.evalJs(`document.querySelector('dialog.ta-dialog button[type="submit"]').click()`);
  await browser.waitFor(`window.__factoryState.route.view === 'board'`);
});

test('Owner merge (#53 at 390px), close task dialog (#105), and finish without staging / prod PR / accept history / notes', async () => {
  await setScenario('default');
  await browser.setViewport(390, 844, true);
  await openTask(53, 'octo-org/billing-api');
  const mergeCheck = await browser.evalJs(`({
    text: document.querySelector('.owner-card')?.innerText || '',
    href: document.querySelector('.owner-card a')?.getAttribute('href') || '',
    overflow: document.documentElement.scrollWidth - window.innerWidth,
  })`);
  assert.match(mergeCheck.text, /Aguardando você: revise e faça o merge do PR #207 no GitHub\./);
  assert.equal(mergeCheck.href, 'https://github.com/octo-org/billing-api/pull/207');
  assert.ok(mergeCheck.overflow <= 1, `390px overflow: ${mergeCheck.overflow}`);

  // Mobile dialog is full width at bottom & background scroll locked
  await setScenario('task');
  await openTask(601);
  await openSidebar();
  await browser.evalJs(`document.querySelector('[data-focus-key="task-action-archive"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open]')`);
  const mobileDialog = await browser.evalJs(`(() => {
    const r = document.querySelector('dialog.ta-dialog').getBoundingClientRect();
    return {
      width: r.width,
      bottomGap: Math.abs(window.innerHeight - r.bottom),
      bodyOverflow: getComputedStyle(document.body).overflow,
    };
  })()`);
  assert.ok(mobileDialog.width >= 388, `dialog width on 390px: ${mobileDialog.width}`);
  assert.ok(mobileDialog.bottomGap <= 2, `dialog bottom gap: ${mobileDialog.bottomGap}`);
  assert.equal(mobileDialog.bodyOverflow, 'hidden');
  await press('Escape', { keyCode: 27 });
  await browser.waitFor(`!document.querySelector('dialog.ta-dialog[open]')`);
  await browser.setViewport(1280, 900, false);
  await setScenario('default');

  // Close task dialog (#105, moved from test-browser.mjs "17.")
  await openTask(105);
  await openSidebar();
  await browser.evalJs(`document.querySelector('[data-focus-key="close-task"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="close"][open] .ta-dialog-title')`);
  const dialogText = await browser.evalJs(`document.querySelector('dialog[open]').innerText`);
  assert.match(dialogText, /trabalho que o agente ainda não entregou será perdido/);
  for (const jargon of ['stage:done', 'not_planned', 'label sensitive', 'completed']) {
    assert.equal(dialogText.includes(jargon), false, `jargon "${jargon}"`);
  }
  await browser.evalJs(`Array.from(document.querySelectorAll('dialog[data-dialog-kind="close"][open] .ta-dialog-foot button')).find((b) => b.textContent.trim() === 'Cancelar').click()`);
  await browser.waitFor(`!document.querySelector('dialog[open]')`);

  await openSidebar();
  await browser.evalJs(`document.querySelector('[data-focus-key="close-task"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open] #close-task-pr')`);
  await browser.evalJs(`
    document.querySelector('dialog[open] #close-task-pr').click();
    Array.from(document.querySelectorAll('dialog[data-dialog-kind="close"][open] .ta-dialog-foot button')).find((b) => b.textContent.includes('Encerrar task')).click();
  `);
  await browser.waitFor(`document.querySelector('.owner-note')?.textContent.includes('Task encerrada: Cancelada')`);
  const closedText = await browser.evalJs(`document.querySelector('.owner-note').textContent`);
  assert.match(closedText, /O PR aberto foi fechado sem mesclar/);
  await openSidebar();
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('[data-focus-key="close-task"]'))`), false);
  await closeSidebar();

  // Finish without staging + closing error + closed branch link (moved from test-unit.mjs)
  const staged = {
    repo: 'octo-org/example',
    number: 994,
    title: 'Merged without env',
    stage: 'staging',
    merged: true,
    allowed_moves: [],
    allowed_actions: ['archive'],
    runs: [],
  };
  await setInterceptedDetail(staged, { projects: [{ repo: 'octo-org/example', deploy_configured: false }] });
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/994'`);
  await browser.waitFor(`window.__factoryState.detail.data?.number === 994 && document.querySelector('.owner-card')`);
  assert.match(await browser.evalJs(`document.querySelector('.owner-card')?.textContent || ''`), /Concluir sem homologação/);
  await browser.evalJs(`document.querySelector('[data-focus-key="finish-without-staging"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="close"][open]')`);
  assert.match(await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="close"]').textContent`), /sem passar por homologação/);
  assert.equal(await browser.evalJs(`document.querySelectorAll('dialog[data-dialog-kind="close"] input[type="radio"]').length`), 0);
  await press('Escape', { keyCode: 27 });
  await browser.waitFor(`!document.querySelector('dialog[open]')`);

  await setInterceptedDetail({ ...staged, closing: { outcome: 'cancelled', error: 'A execução ainda não confirmou a parada.' } }, { projects: [{ repo: 'octo-org/example', deploy_configured: false }] });
  await post('/__dev/trigger-sse', {});
  await browser.waitFor(`document.querySelector('.owner-note-alert')?.textContent.includes('não confirmou a parada')`);

  await setInterceptedDetail({
    ...staged,
    merged: false,
    branch_url: 'https://github.com/octo-org/example/tree/factory/994',
    closed: { outcome: 'cancelled', pr_closed: false, at: '2026-12-01T11:00:00Z', by_owner: true },
  });
  await post('/__dev/trigger-sse', {});
  await browser.waitFor(`document.querySelector('.owner-note')?.textContent.includes('Ver código preservado no GitHub')`);

  // Accept history priority + production PR (link only)
  await setInterceptedDetail({
    repo: 'octo-org/example',
    number: 995,
    title: 'History block',
    stage: 'in-progress',
    blocked: true,
    blocked_reason: 'Histórico indeterminado',
    owner_action: 'accept_history',
    run: { id: 'r995', role: 'engineer', state: 'failed', error: 'x' },
    runs: [],
  });
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/995'`);
  await browser.waitFor(`window.__factoryState.detail.data?.number === 995 && document.querySelector('.owner-card')?.textContent.includes('Aceitar histórico')`);
  assert.match(await browser.evalJs(`document.querySelector('.owner-card')?.textContent || ''`), /Aceitar histórico/);
  assert.match(await browser.evalJs(`document.querySelector('.owner-card')?.textContent || ''`), /A factory não conseguiu/);

  await setInterceptedDetail({
    repo: 'octo-org/example',
    number: 996,
    title: 'Prod PR',
    stage: 'staging',
    production_pr_url: 'https://github.com/octo-org/example/pull/500',
    allowed_moves: [],
    runs: [],
  });
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/996'`);
  await browser.waitFor(`window.__factoryState.detail.data?.number === 996 && document.querySelector('.owner-card')?.textContent.includes('PR de produção')`);
  const prod = await browser.evalJs(`({
    text: document.querySelector('.owner-card')?.textContent || '',
    href: document.querySelector('.owner-card a')?.getAttribute('href') || '',
    btnCount: document.querySelectorAll('.owner-card button').length,
  })`);
  assert.equal(prod.href, 'https://github.com/octo-org/example/pull/500');
  assert.equal(prod.btnCount, 0, 'production PR card must never have an approve button');

  await clearIntercept();
});

test('Hostile text (#611), responsive widths, 44px touch targets, and strict CSP', async () => {
  await setScenario('task');
  await openTask(611);
  const hostile = await browser.evalJs(`({
    imgs: document.querySelectorAll('#main-content img, dialog img').length,
    scripts: document.querySelectorAll('#main-content script').length,
    csp: window.__taCsp,
  })`);
  assert.equal(hostile.imgs, 0);
  assert.equal(hostile.scripts, 0);
  assert.deepEqual(hostile.csp, []);

  // Hostile text in approve dialog markdown + unsafe javascript: link stripped
  await setInterceptedDetail({
    repo: 'octo-org/example',
    number: 997,
    title: '<img src=x onerror=alert(9)> Título',
    stage: 'refining',
    owner_action: 'approve_spec',
    allowed_moves: ['ready'],
    content_version: 'v-hostile',
    body_markdown: '<script>alert(1)</script>\n\n[clique](javascript:alert(1))\n\n[ok](https://example.com)',
    production_pr_url: 'javascript:alert(2)',
  });
  await browser.evalJs(`window.location.hash = '#item/octo-org/example/997'`);
  await browser.waitFor(`window.__factoryState.detail.data?.number === 997 && document.querySelector('[data-focus-key="approve-open-dialog"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="approve-open-dialog"]').click()`);
  await browser.waitFor(`document.querySelector('.ta-approve-preview')`);
  const previewCheck = await browser.evalJs(`({
    imgs: document.querySelectorAll('.ta-approve-preview img').length,
    scripts: document.querySelectorAll('.ta-approve-preview script').length,
    jsLinks: document.querySelectorAll('.ta-approve-preview a[href^="javascript:"]').length,
    httpsLinks: document.querySelectorAll('.ta-approve-preview a[href^="https://example.com"]').length,
    text: document.querySelector('.ta-approve-preview').textContent,
  })`);
  assert.equal(previewCheck.imgs, 0);
  assert.equal(previewCheck.scripts, 0);
  assert.equal(previewCheck.jsLinks, 0);
  assert.equal(previewCheck.httpsLinks, 1);
  assert.match(previewCheck.text, /<script>alert\(1\)<\/script>/);
  await press('Escape', { keyCode: 27 });
  await clearIntercept();

  // No horizontal overflow across 390, 768, 1024, 1440 px on #604 and #605
  for (const [w, h, mobile] of [[390, 844, true], [768, 1024, false], [1024, 768, false], [1440, 900, false]]) {
    await browser.setViewport(w, h, mobile);
    await openTask(605);
    const overflow = await browser.evalJs(`document.documentElement.scrollWidth - window.innerWidth`);
    assert.ok(overflow <= 1, `overflow at ${w}px: ${overflow}`);
    if (w === 390) {
      const small = await smallTargets('.owner-card button, .owner-card a');
      assert.deepEqual(small, [], `touch targets < 44px on 390px: ${JSON.stringify(small)}`);
    }
  }
  assert.deepEqual(await browser.evalJs(`window.__taCsp`), []);
});
