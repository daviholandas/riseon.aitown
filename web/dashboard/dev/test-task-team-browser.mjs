#!/usr/bin/env node
// Real-browser E2E tests for the Task Team (division, roster, part details, Lead turns) and Archive screens.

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

async function openHash(hash) {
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
  await browser.waitFor(`document.querySelector('#main-content') && document.querySelector('#main-content').children.length > 0`);
}

async function openSidebarIfCollapsed() {
  const expanded = await browser.evalJs(`document.querySelector('.menu-toggle')?.getAttribute('aria-expanded')`);
  if (expanded === 'false') {
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
    await browser.waitFor(`document.querySelector('.sidebar.is-open')`);
  }
}

async function closeSidebarIfOpen() {
  const expanded = await browser.evalJs(`document.querySelector('.menu-toggle')?.getAttribute('aria-expanded')`);
  if (expanded === 'true') {
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
  }
}

test.before(async () => {
  mock = createMockServer({ scenario: 'task', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__teamCsp = [];
      document.addEventListener('securitypolicyviolation', (e) => window.__teamCsp.push(e.violatedDirective + ':' + e.blockedURI));`,
  });
  await browser.setViewport(1280, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('team: warnings above all, read-only division, part details, Ver execuções, contract and Lead turns newest first', async () => {
  await setScenario('task');
  await openHash('#item/octo-org/example/601/team');
  await browser.waitFor(`document.querySelector('#team-division-heading') && document.querySelector('#team-turns-heading')`);

  const layout = await browser.evalJs(`(() => {
    const sections = Array.from(document.querySelectorAll('.team-root > section')).map((s) => s.getAttribute('aria-labelledby'));
    const warnText = document.querySelector('.team-warnings')?.innerText || '';
    const divText = document.querySelector('[aria-labelledby="team-division-heading"]')?.innerText || '';
    const hasSeg = Boolean(document.querySelector('.seg-group'));
    const hasChecks = document.querySelectorAll('.team-agent-check').length;
    const hasSave = Boolean(document.querySelector('[data-focus-key="division-save"]'));
    const hasSelects = document.querySelectorAll('.team-select').length;
    const turns = Array.from(document.querySelectorAll('.team-turn')).map((el) => el.innerText);
    const contractText = document.querySelector('.team-contract-text')?.textContent || '';
    const rowCodes = Array.from(document.querySelectorAll('.team-part-code')).map((c) => c.textContent.trim());
    return { sections, warnText, divText, hasSeg, hasChecks, hasSave, hasSelects, turns, contractText, rowCodes };
  })()`);

  // Warnings must be above everything else
  assert.deepEqual(layout.sections, [
    'team-warnings-heading',
    'team-division-heading',
    'team-roster-heading',
    'team-contract-heading',
    'team-turns-heading',
  ]);
  assert.match(layout.warnText, /As partes api e hook mudam o mesmo pacote\./);

  // Read-only after first work
  assert.match(layout.divText, /Somente leitura/);
  assert.match(layout.divText, /O esquema, a API e o webhook não mudam os mesmos arquivos\./);
  assert.match(layout.divText, /Lead decide/);
  assert.match(layout.divText, /Toda a equipe/);
  assert.equal(layout.hasSeg, false);
  assert.equal(layout.hasChecks, 0);
  assert.equal(layout.hasSave, false);
  assert.equal(layout.hasSelects, 0);
  assert.equal(layout.divText.includes('faz o Lead planejar de novo'), false);

  // Topological order of parts
  assert.deepEqual(layout.rowCodes, ['schema', 'api', 'hook', 'e2e']);
  assert.match(layout.contractText, /chave idempotente/);

  // Lead turns newest first with leadActionText and refusal reason
  assert.equal(layout.turns.length, 2);
  assert.match(layout.turns[0], /Aceitei o esquema e devolvi o webhook uma vez\./);
  assert.match(layout.turns[0], /Aceitar Schema & Migrations Pix/);
  assert.match(layout.turns[0], /Atribuir Webhook Assinado \(HMAC\) a pi · zai \/ zai\/glm-5\.4/);
  assert.match(layout.turns[0], /Recusada: O agente já é o desta parte\./);
  assert.match(layout.turns[1], /Dividi em quatro partes/);
  assert.match(layout.turns[1], /Adicionar parte: Schema & Migrations Pix/);

  // Open <details> on schema (accepted, has branch URL, decision, tokens) and hook (returns: 1, no branch)
  const details = await browser.evalJs(`(() => {
    const rows = Array.from(document.querySelectorAll('.team-list > li'));
    rows[0].querySelector('summary').click();
    rows[2].querySelector('summary').click();
    const schema = rows[0].querySelector('.team-part-detail-body');
    const hook = rows[2].querySelector('.team-part-detail-body');
    const prog = schema.querySelector('progress');
    const link = schema.querySelector('a.team-link');
    return {
      schemaText: schema.innerText,
      hookText: hook.innerText,
      progMax: prog?.getAttribute('max'),
      progVal: prog?.getAttribute('value'),
      branchHref: link?.getAttribute('href'),
      branchRel: link?.getAttribute('rel'),
    };
  })()`);
  assert.match(details.schemaText, /Criar as tabelas de cobrança/);
  assert.match(details.schemaText, /internal\/schema\/\*\*/);
  assert.match(details.schemaText, /Os testes da parte passam\./);
  assert.match(details.schemaText, /45\.100 de 60\.000 tokens/);
  assert.match(details.schemaText, /Aceita: as migrações são reversíveis\./);
  assert.equal(details.progMax, '60000');
  assert.equal(details.progVal, '45100');
  assert.equal(details.branchHref, 'https://github.com/octo-org/example/tree/factory/601-part-schema');
  assert.equal(details.branchRel, 'noopener noreferrer');
  assert.match(details.hookText, /1 devolução/);
  assert.match(details.hookText, /A branch ainda não foi criada\./);

  // "Ver execuções" switches to runs section with selected part and expanded last run
  await browser.evalJs(`document.querySelector('[data-focus-key="part-open-runs:schema"]').click()`);
  await browser.waitFor(`location.hash.endsWith('/runs')`);
  const afterNav = await browser.evalJs(`({
    selectedPart: window.__factoryState.detailUi.selectedPart,
    expanded: Array.from(window.__factoryState.detailUi.expandedRuns),
  })`);
  assert.equal(afterNav.selectedPart, 'schema');
  assert.ok(afterNav.expanded.includes('run-601-schema'));
});

test('team: approval summary, change mode and agents, change part agent, and refusal keeps choice', async () => {
  await setScenario('task');
  await openHash('#item/octo-org/example/606/team');
  await browser.waitFor(`document.querySelector('#team-approval-heading') && document.querySelector('[data-focus-key^="division-agent-codex"]')`);

  const initial = await browser.evalJs(`(() => {
    const approval = document.querySelector('.team-approval-banner')?.innerText || '';
    const div = document.querySelector('[aria-labelledby="team-division-heading"]')?.innerText || '';
    const claudeCheck = document.querySelector('[data-focus-key^="division-agent-claude"]');
    const codexCheck = document.querySelector('[data-focus-key^="division-agent-codex"]');
    const saveBtn = document.querySelector('[data-focus-key="division-save"]');
    const partIds = Array.from(document.querySelectorAll('.team-part-code')).map((c) => c.textContent.trim());
    const schedSelect = document.querySelector('[data-focus-key="part-agent:scheduler"]');
    const disabledOpts = Array.from(schedSelect.options).filter((o) => o.disabled).map((o) => o.textContent);
    return {
      approval,
      div,
      claudeDisabled: claudeCheck?.disabled,
      codexDisabled: codexCheck?.disabled,
      hasSave: Boolean(saveBtn),
      partIds,
      schedVal: schedSelect?.value,
      disabledOpts,
    };
  })()`);

  assert.match(initial.approval, /Plano para aprovar/);
  assert.match(initial.approval, /Orçamento total das partes: 120\.000 tokens/);
  assert.match(initial.div, /faz o Lead planejar de novo/);
  assert.match(initial.div, /Sem login válido\./);
  assert.equal(initial.claudeDisabled, true);
  assert.equal(initial.codexDisabled, false);
  assert.equal(initial.hasSave, false, 'Salvar only appears when something changed');
  assert.deepEqual(initial.partIds, ['charge', 'scheduler']);
  assert.equal(initial.schedVal, '');
  assert.equal(initial.disabledOpts.length, 1);
  assert.match(initial.disabledOpts[0], /Sem login válido\./);

  // Change mode to Dividir and pick Codex -> Salvar appears and saves
  await browser.evalJs(`
    document.querySelector('[data-focus-key="division-mode-divide"]').click();
    document.querySelector('[data-focus-key^="division-agent-codex"]').click();
  `);
  await browser.waitFor(`document.querySelector('[data-focus-key="division-save"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="division-save"]').click()`);
  await browser.waitFor(`document.querySelector('.toast-good')?.textContent.includes('Divisão atualizada')`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="division-save"]')`);
  await browser.waitFor(`window.__factoryState.detail.data.division?.agents?.length === 1`);
  const savedDiv = await browser.evalJs(`window.__factoryState.detail.data.division`);
  assert.equal(savedDiv.mode, 'divide');
  assert.equal(savedDiv.agents.length, 1);
  assert.equal(savedDiv.agents[0].cli, 'codex');

  // Change part agent of scheduler from null ("Ordem configurada") to pi, then back to null
  const piValue = await browser.evalJs(`
    Array.from(document.querySelector('[data-focus-key="part-agent:scheduler"]').options)
      .find((o) => o.textContent.trim().startsWith('pi'))?.value || ''
  `);
  assert.ok(piValue, 'pi option should exist');
  await browser.evalJs(`(() => {
    const sel = document.querySelector('[data-focus-key="part-agent:scheduler"]');
    sel.value = ${JSON.stringify(piValue)};
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  await browser.waitFor(`Array.from(document.querySelectorAll('.toast-good')).some((el) => el.textContent.includes('Agente da parte atualizado'))`);
  // The toast shows before the task is read again.
  await browser.waitFor(`window.__factoryState.detail.data.plan.parts.find((p) => p.id === 'scheduler').agent?.cli === 'pi'`);

  await browser.evalJs(`(() => {
    const sel = document.querySelector('[data-focus-key="part-agent:scheduler"]');
    sel.value = '';
    sel.dispatchEvent(new Event('change', { bubbles: true }));
  })()`);
  await browser.waitFor(`window.__factoryState.detail.data.plan.parts.find((p) => p.id === 'scheduler').agent === null`);

  // Refusal keeps the owner's draft choice
  await post('/__dev/action-control', { errorStatus: 409, errorMessage: 'Conflito simulado na divisão.' });
  await browser.evalJs(`
    document.querySelector('[data-focus-key="division-mode-single"]').click();
    document.querySelector('[data-focus-key^="division-agent-pi"]').click();
  `);
  await browser.waitFor(`document.querySelector('[data-focus-key="division-save"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="division-save"]').click()`);
  await browser.waitFor(`document.querySelector('.toast-error')?.textContent.includes('Conflito simulado na divisão.')`);
  const kept = await browser.evalJs(`({
    singleActive: document.querySelector('[data-focus-key="division-mode-single"]').getAttribute('aria-pressed'),
    piChecked: document.querySelector('[data-focus-key^="division-agent-pi"]').checked,
    saveVisible: Boolean(document.querySelector('[data-focus-key="division-save"]')),
  })`);
  assert.equal(kept.singleActive, 'true');
  assert.equal(kept.piChecked, true);
  assert.equal(kept.saveVisible, true);
  await post('/__dev/action-control', { reset: true });
});

test('team: two reviews that disagree, no plan, and 20 parts with wait reason', async () => {
  await setScenario('task');
  await openHash('#item/octo-org/example/608/team');
  await browser.waitFor(`document.querySelector('.team-review-disagree')`);
  const reviewState = await browser.evalJs(`({
    alertText: document.querySelector('.team-review-disagree')?.textContent.trim(),
    rosterText: document.querySelector('[aria-labelledby="team-roster-heading"]')?.innerText || '',
  })`);
  assert.match(reviewState.alertText, /revisores discordam/i);
  assert.match(reviewState.rosterText, /Comportamento/);
  assert.match(reviewState.rosterText, /Segurança/);
  assert.match(reviewState.rosterText, /APROVADA/);
  assert.match(reviewState.rosterText, /AJUSTES PEDIDOS/);
  assert.match(reviewState.rosterText, /21\.000 tokens/);
  assert.match(reviewState.rosterText, /34\.000 tokens/);

  // No plan (602)
  await openHash('#item/octo-org/example/602/team');
  await browser.waitFor(`document.querySelector('#team-roster-heading')`);
  const noPlan = await browser.evalJs(`({
    divText: document.querySelector('[aria-labelledby="team-division-heading"]')?.innerText || '',
    rosterText: document.querySelector('[aria-labelledby="team-roster-heading"]')?.innerText || '',
    rows: document.querySelectorAll('.team-part-details').length,
  })`);
  assert.match(noPlan.divText, /Sem motivo registrado\./);
  assert.match(noPlan.rosterText, /Sem plano/);
  assert.match(noPlan.rosterText, /Task inteira/);
  assert.equal(noPlan.rows, 0);

  // 20 parts (603) including queued no_room wait reason
  await openHash('#item/octo-org/example/603/team');
  await browser.waitFor(`document.querySelectorAll('.team-part-code').length === 20`);
  const twenty = await browser.evalJs(`document.querySelector('[aria-labelledby="team-roster-heading"]').innerText`);
  assert.match(twenty, /20 partes/);
  assert.match(twenty, /Na fila: Sem memória livre no servidor agora/);
});

test('archive: BoardFilters entry (collapsed & expanded), list, load more, restore, empty, error and hostile text', async () => {
  await setScenario('task');
  await openHash('#board');
  await browser.waitFor(`document.querySelector('[data-focus-key="sidebar-archive"]')`);

  // Collapsed sidebar still exposes Arquivadas button
  await closeSidebarIfOpen();
  await browser.waitFor(`document.querySelector('#sidebar-nav.is-closed [data-focus-key="sidebar-archive"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-archive"]').click()`);
  await browser.waitFor(`location.hash === '#archive' && document.querySelector('.archive-title')`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-archive"]').getAttribute('aria-current')`), 'page');

  // Expanded sidebar also shows Arquivadas marked as current
  await openSidebarIfCollapsed();
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-archive"]').getAttribute('aria-current')`), 'page');
  await closeSidebarIfOpen();

  // Archive list content
  await browser.waitFor(`document.querySelectorAll('.archive-card').length === 1`);
  const card = await browser.evalJs(`(() => {
    const el = document.querySelector('.archive-card');
    const a = el.querySelector('a');
    return {
      text: el.innerText,
      href: a?.getAttribute('href'),
      rel: a?.getAttribute('rel'),
    };
  })()`);
  assert.match(card.text, /octo-org\/example #590/);
  assert.match(card.text, /Tema escuro do site/);
  assert.match(card.text, /CONCLUÍDA/);
  assert.match(card.text, /Entregue\./);
  assert.equal(card.href, 'https://github.com/octo-org/example/issues/590');
  assert.equal(card.rel, 'noopener noreferrer');

  // Error state with retry
  await browser.evalJs(`(() => {
    window.__factoryState.archive = { data: null, loading: false, error: 'Falha simulada no arquivo.' };
  })()`);
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-theme"]').click()`);
  await browser.waitFor(`document.querySelector('.archive-error')`);
  assert.match(await browser.evalJs(`document.querySelector('.archive-error').innerText`), /Falha simulada no arquivo\./);
  await browser.evalJs(`document.querySelector('[data-focus-key="archive-retry"]').click()`);
  await browser.waitFor(`document.querySelectorAll('.archive-card').length === 1 && !document.querySelector('.archive-error')`);

  // Carregar mais appears when nextBefore is present
  await browser.evalJs(`(() => {
    window.__factoryState.archive.data.nextBefore = '2026-01-01T00:00:00Z';
  })()`);
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-theme"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="archive-more"]')`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="archive-more"]').textContent.trim()`), 'Carregar mais');

  // Restore #590 -> empty state
  await browser.evalJs(`document.querySelector('[data-focus-key="archive-restore:octo-org/example#590"]').click()`);
  await browser.waitFor(`document.querySelector('.toast-good')?.textContent.includes('de volta ao Board')`);
  await browser.waitFor(`document.querySelector('.archive-empty')`);
  assert.match(await browser.evalJs(`document.querySelector('.archive-empty').innerText`), /Nenhuma task arquivada\./);

  // Back link returns to Board
  await browser.evalJs(`document.querySelector('[data-focus-key="archive-back"]').click()`);
  await browser.waitFor(`location.hash === '#board'`);
});

test('team: hostile text is escaped, no XSS, responsive widths and themes have no overflow or CSP violations', async () => {
  await setScenario('task');
  await browser.evalJs(`window.__xss = undefined`);
  await openHash('#item/octo-org/example/611/team');
  await browser.waitFor(`document.querySelector('.team-warnings')`);
  await browser.evalJs(`document.querySelector('.team-part-details summary').click()`);
  const xss = await browser.evalJs(`({
    flag: window.__xss,
    scripts: document.querySelectorAll('#main-content script, #main-content img, #main-content iframe').length,
    text: document.querySelector('#main-content').textContent,
  })`);
  assert.equal(xss.flag, undefined);
  assert.equal(xss.scripts, 0);
  assert.match(xss.text, /<b>aviso<\/b>/);
  assert.match(xss.text, /<i>contrato<\/i>/);
  assert.match(xss.text, /<script>alert\(3\)<\/script>/);

  for (const theme of ['dark', 'light']) {
    await browser.evalJs(`
      localStorage.setItem('factory_dashboard_theme', '${theme}');
      document.documentElement.setAttribute('data-theme', '${theme}');
    `);
    for (const hash of ['#item/octo-org/example/601/team', '#item/octo-org/example/606/team', '#item/octo-org/example/608/team', '#archive']) {
      await openHash(hash);
      for (const [width, height, mobile] of [
        [390, 844, true],
        [768, 1024, false],
        [1024, 768, false],
        [1440, 900, false],
      ]) {
        await browser.setViewport(width, height, mobile);
        await new Promise((r) => setTimeout(r, 60));
        const metrics = await browser.evalJs(`({ innerW: window.innerWidth, scrollW: document.documentElement.scrollWidth })`);
        assert.ok(metrics.scrollW - width <= 0, `Overflow on ${hash} at ${width}px (${theme}): ${metrics.scrollW - width}px`);
      }
    }
  }

  assert.deepEqual(await browser.evalJs(`window.__teamCsp || []`), []);
  assert.deepEqual(browser.pageErrors, []);
});
