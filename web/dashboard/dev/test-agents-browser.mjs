#!/usr/bin/env node
import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

let mock, browser, base;
async function open(scenario) {
  await fetch(`${base}/__dev/scenario`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ scenario }) });
  await browser.goto('about:blank');
  await browser.goto(`${base}/#agents`);
  await browser.waitFor(`document.querySelector('#agents-fallback-heading')`);
}
test.before(async () => {
  mock = createMockServer({ scenario: 'agents-read', autoAuth: true });
  await new Promise(resolve => mock.server.listen(0, '127.0.0.1', resolve));
  base = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', { source: `window.__agentsCsp=[]; document.addEventListener('securitypolicyviolation',e=>window.__agentsCsp.push(e.violatedDirective));` });
});
test.after(async () => { if (browser) await browser.close(); if (mock) await mock.close(); });

test('runtime: CLI details, ordered teams, warnings, activity and hostile text', async () => {
  await browser.setViewport(1280, 900, false);
  await open('agents-read');
  await browser.waitFor(`document.querySelectorAll('.agents-cli-card').length === 5`);
  const actual = await browser.evalJs(`(() => ({
    cards: [...document.querySelectorAll('.agents-team')].map(el => el.dataset.role),
    ready: document.querySelector('.agents-ready-count').textContent,
    content: document.querySelector('#main-content').textContent,
    links: document.querySelectorAll('.agents-task-link').length,
    scripts: document.querySelectorAll('#main-content img, #main-content script').length,
    inline: document.querySelectorAll('#main-content [style]').length,
    xss: window.__xss,
  }))()`);
  assert.deepEqual(actual.cards, ['engineer', 'lead', 'reviewer', 'housekeeper']);
  assert.equal(actual.ready, '3/5 PRONTAS');
  assert.match(actual.content, /Aviso do runtime/);
  assert.equal((actual.content.match(/Poucos revisores independentes de OpenAI/g) || []).length, 2);
  assert.match(actual.content, /testes/);
  assert.match(actual.content, /<img src=x onerror=alert\(1\)>/);
  assert.match(actual.content, /Este modelo ainda não foi testado/);
  assert.ok(actual.links >= 1);
  assert.equal(actual.scripts, 0);
  assert.equal(actual.inline, 0);
  assert.equal(actual.xss, undefined);
  await browser.evalJs(`document.querySelector('.agents-cli-details summary').click()`);
  const detail = await browser.evalJs(`document.querySelector('.agents-cli-details').innerText`);
  assert.match(detail, /Última verificação/);
  assert.match(detail, /Em execução \/ máximo/);
  assert.match(detail, /Modelos testados/);
  await browser.evalJs(`Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: async text => { window.__copied = text; } } }); document.querySelector('[data-focus-key="cli-copy-claude"]').click()`);
  await browser.waitFor(`window.__copied`);
  assert.equal(await browser.evalJs(`window.__copied`), 'aitown agent login claude');
  await browser.evalJs(`document.querySelector('.agents-cli-details summary').click()`);
  for (const width of [390, 1280]) {
    await browser.setViewport(width, 900, false);
    assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= innerWidth`), true);
  }
  await browser.evalJs(`document.querySelector('.agents-task-link').click()`);
  await browser.waitFor(`location.hash.includes('102')`);
});

test('without runtime: model chains and agent state stay visible', async () => {
  await open('default');
  const actual = await browser.evalJs(`({ clis: document.querySelectorAll('.agents-cli-card').length, text: document.querySelector('#main-content').textContent })`);
  assert.equal(actual.clis, 0);
  assert.match(actual.text, /Time de engenharia/);
  assert.match(actual.text, /MiniMax-M4/);
  assert.match(actual.text, /octo-org\/example #102/);
  assert.match(actual.text, /INDISPONÍVEL/);
});

test('empty and errors are visible; layouts fit both themes and CSP', async () => {
  await open('empty');
  assert.match(await browser.evalJs(`document.querySelector('#main-content').textContent`), /Nenhum agente reportado/);
  await open('error');
  assert.ok(await browser.evalJs(`document.querySelectorAll('#main-content [role="alert"]').length > 0`));
  await open('agents-read');
  for (const theme of ['dark', 'light']) {
    await browser.evalJs(`document.documentElement.setAttribute('data-theme', '${theme}')`);
    for (const width of [390, 768, 1024, 1440]) {
      await browser.setViewport(width, 900, width === 390);
      const scrollWidth = await browser.evalJs(`document.documentElement.scrollWidth`);
      assert.ok(scrollWidth <= width, `${theme} ${width}px overflow: ${scrollWidth}`);
    }
  }
  assert.deepEqual(await browser.evalJs(`window.__agentsCsp`), []);
  assert.deepEqual(browser.pageErrors, []);
});

test('runtime: login details, reordering, individual test, refresh and confirmed save', async () => {
  await browser.setViewport(1280, 900, false);
  await open('runtime');
  await browser.evalJs(`document.querySelector('[data-cli="claude"] summary').click()`);
  const cli = await browser.evalJs(`document.querySelector('[data-cli="claude"]').innerText`);
  assert.match(cli, /SEM LOGIN/);
  assert.match(cli, /Sem login válido/);
  assert.match(cli, /aitown agent login claude/);
  assert.match(cli, /estação de trabalho/);
  assert.equal(await browser.evalJs(`document.querySelectorAll('input[type="password"], [data-cli] input').length`), 0);
  const card = await browser.evalJs(`document.querySelector('[data-role="engineer"]').innerText`);
  assert.match(card, /Principal[\s\S]*Claude Code[\s\S]*Reserva 1[\s\S]*Codex/);
  assert.match(card, /ainda não foi testado/);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-down-engineer-0"]').click()`);
  await browser.waitFor(`document.querySelector('[data-editor-role="engineer"] .agents-edit-slot').innerText.includes('Codex')`);
  await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] [aria-expanded]').click()`);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-test-engineer-0"]').click()`);
  await browser.waitFor(`document.querySelector('[data-role="engineer"]').innerText.includes('codex respondeu.')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="agents-refresh"]').click()`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="agents-refresh"]').disabled`);
  assert.match(await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] .agents-edit-slot').innerText`), /Codex/);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-engineer"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  await browser.evalJs(`document.querySelector('dialog .af-btn-forge').click()`);
  await browser.waitFor(`!document.querySelector('dialog[open]') && !document.querySelector('[data-focus-key="agent-save-engineer"]') && document.querySelector('[data-role="engineer"] .agents-edit-slot')?.innerText.includes('Codex')`);
  const saved = await browser.evalJs(`document.querySelector('[data-role="engineer"] .agents-chain').innerText`);
  assert.match(saved, /Principal[\s\S]*Codex[\s\S]*Reserva 1[\s\S]*Claude Code/);
});

async function pointerReorder(kind, from, to) {
  const points = await browser.evalJs(`(() => {
    const list = document.querySelector('[data-editor-role="engineer"]');
    list.querySelectorAll('.agents-edit-slot')[${from}].scrollIntoView({block:'center'});
    const grip = list.querySelectorAll('.agents-grip')[${from}].getBoundingClientRect();
    const target = list.querySelectorAll('.agents-edit-slot')[${to}].getBoundingClientRect();
    return { x: grip.x + grip.width / 2, y: grip.y + grip.height / 2, tx: target.x + target.width / 2, ty: target.y + target.height / 2 };
  })()`);
  if (kind === 'touch') {
    await browser.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x: points.x, y: points.y }] });
    await browser.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x: points.tx, y: points.ty }] });
    await browser.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] });
  } else {
    await browser.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: points.x, y: points.y, button: 'left', buttons: 1, clickCount: 1 });
    await browser.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: points.tx, y: points.ty, button: 'left', buttons: 1 });
    await browser.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: points.tx, y: points.ty, button: 'left', buttons: 0, clickCount: 1 });
  }
}

test('mouse, touch and keyboard reorder; drafts survive navigation and live refresh', async () => {
  await open('runtime');
  await browser.setViewport(1280, 900, false);
  const first = () => browser.evalJs(`document.querySelector('[data-editor-role="engineer"] .agents-edit-slot').innerText`);
  await pointerReorder('mouse', 0, 1);
  assert.match(await first(), /Codex/);
  await pointerReorder('touch', 1, 0);
  assert.match(await first(), /Claude Code/);
  await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] .agents-grip').dispatchEvent(new KeyboardEvent('keydown',{key:'ArrowDown',bubbles:true}))`);
  assert.match(await first(), /Codex/);
  await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] [aria-expanded]').click()`);
  await browser.evalJs(`(() => { const input = document.querySelector('[data-editor-role="engineer"] input[id$="-model"]'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value').set.call(input,'gpt-test'); input.dispatchEvent(new Event('input',{bubbles:true})); input.focus(); })()`);
  await fetch(`${base}/__dev/trigger-sse`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
  await new Promise(resolve => setTimeout(resolve, 350));
  assert.equal(await browser.evalJs(`document.activeElement?.value`), 'gpt-test');
  assert.equal(await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] input[id$="-model"]').value`), 'gpt-test');
  await browser.evalJs(`location.hash = '#board'`);
  await browser.waitFor(`!document.querySelector('[data-editor-role="engineer"]')`);
  await browser.evalJs(`location.hash = '#agents'`);
  await browser.waitFor(`document.querySelector('[data-editor-role="engineer"]')`);
  assert.match(await first(), /gpt-test/);
});

test('good_at is saved, and a 409 reload preserves the draft before retry', async () => {
  await open('runtime');
  await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] [aria-expanded]').click()`);
  await browser.evalJs(`(() => { const input = document.querySelector('[data-editor-role="engineer"] input[id$="-good-at"]'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value').set.call(input,'API, api'); input.dispatchEvent(new Event('input',{bubbles:true})); })()`);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-engineer"]').click()`);
  await browser.waitFor(`document.querySelector('[data-editor-role="engineer"] [role="alert"]')`);
  assert.match(await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] [role="alert"]').textContent`), /repita/);
  assert.equal(await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] input[id$="-good-at"]').value`), 'API, api');
  await browser.evalJs(`(() => { const input = document.querySelector('[data-editor-role="engineer"] input[id$="-good-at"]'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value').set.call(input,'APIs, testes'); input.dispatchEvent(new Event('input',{bubbles:true})); })()`);
  const data = await (await fetch(`${base}/api/v1/clis`)).json();
  const role = data.roles.find(role => role.role === 'engineer');
  const response = await fetch(`${base}/api/v1/clis/roles/engineer`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ entries: role.entries, version: role.version }) });
  assert.equal(response.status, 200);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-engineer"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  await browser.evalJs(`document.querySelector('dialog .af-btn-forge').click()`);
  await browser.waitFor(`document.querySelector('[data-editor-role="engineer"] [role="alert"]')?.textContent.includes('rascunho foi mantido')`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] input[id$="-good-at"]').value`), 'APIs, testes');
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-engineer"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  await browser.evalJs(`document.querySelector('dialog .af-btn-forge').click()`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="agent-save-engineer"]')`);
  const after = await (await fetch(`${base}/api/v1/clis`)).json();
  const savedRole = after.roles.find(role => role.role === 'engineer');
  assert.deepEqual(savedRole.entries[0].good_at, ['APIs', 'testes']);
  const omitted = savedRole.entries.map(({ cli, provider, model }) => ({ cli, provider, model }));
  const preserved = await fetch(`${base}/api/v1/clis/roles/engineer`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ entries: omitted, version: savedRole.version }) });
  assert.deepEqual((await preserved.json()).roles.find(role => role.role === 'engineer').entries[0].good_at, ['APIs', 'testes']);
});


test('chain tests run all members, add and remove preserve limits, discard and reset work', async () => {
  await open('runtime');
  await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] [aria-expanded]').click()`);
  await browser.evalJs(`(() => { const input = document.querySelector('[data-editor-role="engineer"] input[id$="-good-at"]'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value').set.call(input,'APIs'); input.dispatchEvent(new Event('input',{bubbles:true})); })()`);
  await browser.evalJs(`Array.from(document.querySelectorAll('[data-editor-role="engineer"] button')).find(b => b.textContent.includes('Testar cadeia')).click()`);
  await browser.waitFor(`document.querySelectorAll('[data-editor-role="engineer"] .agents-edit-slot [role="status"]').length === 3`);
  const results = await browser.evalJs(`Array.from(document.querySelectorAll('[data-editor-role="engineer"] .agents-edit-slot [role="status"]')).map(el => el.textContent)`);
  assert.deepEqual(results, ['O login foi recusado.', 'codex respondeu.', 'pi respondeu.']);
  await browser.evalJs(`Array.from(document.querySelectorAll('[data-editor-role="engineer"] button')).find(b => b.textContent.includes('+ Membro')).click()`);
  assert.equal(await browser.evalJs(`document.querySelectorAll('[data-editor-role="engineer"] .agents-edit-slot').length`), 4);
  assert.equal(await browser.evalJs(`Array.from(document.querySelectorAll('[data-editor-role="engineer"] button')).find(b => b.textContent.includes('+ Membro')).disabled`), true);
  await browser.evalJs(`Array.from(document.querySelectorAll('[data-editor-role="engineer"] .agents-edit-slot')[3].querySelectorAll('button')).find(b => b.textContent.includes('Remover membro')).click()`);
  assert.equal(await browser.evalJs(`document.querySelectorAll('[data-editor-role="engineer"] .agents-edit-slot').length`), 3);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-down-engineer-0"]').click()`);
  await browser.evalJs(`Array.from(document.querySelectorAll('[data-editor-role="engineer"] button')).find(b => b.textContent.includes('Descartar')).click()`);
  assert.match(await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] .agents-edit-slot').innerText`), /Claude Code/);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-down-engineer-0"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="agent-save-engineer"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-engineer"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  await browser.evalJs(`document.querySelector('dialog .af-btn-forge').click()`);
  await browser.waitFor(`!document.querySelector('dialog[open]') && !document.querySelector('[data-focus-key="agent-save-engineer"]') && !Array.from(document.querySelectorAll('[data-editor-role="engineer"] button')).find(b => b.textContent.includes('Restaurar padrão')).disabled`);
  await browser.evalJs(`Array.from(document.querySelectorAll('[data-editor-role="engineer"] button')).find(b => b.textContent.includes('Restaurar padrão')).click()`);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  await browser.evalJs(`document.querySelector('dialog .af-btn-forge').click()`);
  await browser.waitFor(`!document.querySelector('dialog[open]') && document.querySelector('[data-editor-role="engineer"] .agents-edit-slot').innerText.includes('Claude Code')`);
  assert.deepEqual(await browser.evalJs(`window.__agentsCsp`), []);
});

test('model-only editor: catalog, provider choices, tests, save and restore', async () => {
  await open('default');
  const body = await browser.evalJs(`document.querySelector('#main-content').textContent`);
  assert.match(body, /Catálogo de provedores/);
  assert.match(body, /Personalizado/);
  assert.match(body, /próxima execução/);
  await browser.evalJs(`document.querySelector('[data-editor-role="reviewer"] [aria-expanded]').click()`);
  assert.deepEqual(await browser.evalJs(`Array.from(document.querySelector('[data-editor-role="reviewer"] select[id$="-provider"]').options).map(o => o.value)`), ['zai', 'kilo']);
  assert.equal(await browser.evalJs(`document.querySelectorAll('[data-editor-role="reviewer"] select[id$="-cli"], [data-editor-role="reviewer"] input[id$="-good-at"]').length`), 0);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-chain-reviewer"]').click()`);
  await browser.waitFor(`document.querySelectorAll('[data-editor-role="reviewer"] [role="status"]').length === 3`);
  assert.match(await browser.evalJs(`document.querySelector('[data-editor-role="reviewer"]').innerText`), /respondeu/);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-down-reviewer-0"]').click()`);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-reviewer"]').click()`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="agent-save-reviewer"]')`);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('dialog[open]'))`), false);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-reset-reviewer"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  await browser.evalJs(`document.querySelector('dialog .af-btn-forge').click()`);
  await browser.waitFor(`!document.querySelector('dialog[open]') && document.querySelector('[data-role="reviewer"]').innerText.includes('Padrão')`);
});

test('model-only 409 keeps changed model and allows retry after refresh', async () => {
  await open('default');
  await browser.evalJs(`document.querySelector('[data-editor-role="reviewer"] [aria-expanded]').click()`);
  await browser.evalJs(`(() => { const input = document.querySelector('[data-editor-role="reviewer"] input[id$="-model"]'); Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value').set.call(input,'glm-novo'); input.dispatchEvent(new Event('input',{bubbles:true})); })()`);
  const data = await (await fetch(`${base}/api/v1/models`)).json();
  const role = data.roles.find(role => role.role === 'reviewer');
  const response = await fetch(`${base}/api/v1/models/reviewer`, { method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ models: role.current, version: role.version }) });
  assert.equal(response.status, 200);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-reviewer"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  assert.match(await browser.evalJs(`document.querySelector('dialog').innerText`), /glm-novo/);
  await browser.evalJs(`document.querySelector('dialog .af-btn-forge').click()`);
  await browser.waitFor(`document.querySelector('[data-editor-role="reviewer"] [role="alert"]')?.textContent.includes('rascunho foi mantido')`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-editor-role="reviewer"] input[id$="-model"]').value`), 'glm-novo');
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-reviewer"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[open]')`);
  await browser.evalJs(`document.querySelector('dialog .af-btn-forge').click()`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="agent-save-reviewer"]')`);
  assert.equal((await (await fetch(`${base}/api/v1/models`)).json()).roles.find(role => role.role === 'reviewer').current[0].model, 'glm-novo');
});

test('stored proven reorder saves immediately; drag visuals and editing persist', async () => {
  await open('runtime');
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-down-reviewer-0"]').click()`);
  await browser.evalJs(`document.querySelector('[data-focus-key="agent-save-reviewer"]').click()`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="agent-save-reviewer"]')`);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('dialog[open]'))`), false);
  await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] [aria-expanded]').click()`);
  await browser.evalJs(`location.hash = '#board'`);
  await browser.waitFor(`!document.querySelector('[data-editor-role="engineer"]')`);
  await browser.evalJs(`location.hash = '#agents'`);
  await browser.waitFor(`document.querySelector('[data-editor-role="engineer"]')`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] [aria-expanded]').getAttribute('aria-expanded')`), 'true');
  await browser.evalJs(`document.querySelector('[data-editor-role="engineer"] [aria-expanded]').click()`);
  for (const width of [390, 1280]) {
    await browser.setViewport(width, 900, false);
    await browser.evalJs(`document.querySelector('[data-role="engineer"]').scrollIntoView({block:'start'}); window.scrollBy(0,-70)`);
    const point = await browser.evalJs(`(() => { const e=document.querySelector('[data-editor-role="engineer"]'); const g=e.querySelector('.agents-grip').getBoundingClientRect(); const r=e.querySelectorAll('.agents-edit-slot')[1].getBoundingClientRect(); return {x:g.x+g.width/2,y:g.y+g.height/2,tx:r.x+r.width/2,ty:r.y+r.height/2}; })()`);
    await browser.send('Input.dispatchMouseEvent', { type: 'mousePressed', x: point.x, y: point.y, button: 'left', buttons: 1, clickCount: 1 });
    assert.equal(await browser.evalJs(`document.querySelectorAll('.dragging,.drag-over').length`), 0);
    await browser.send('Input.dispatchMouseEvent', { type: 'mouseMoved', x: point.tx, y: point.ty, button: 'left', buttons: 1 });
    await browser.waitFor(`document.querySelector('.dragging') && document.querySelector('.drag-over')`);
    await browser.send('Input.dispatchMouseEvent', { type: 'mouseReleased', x: point.tx, y: point.ty, button: 'left', buttons: 0, clickCount: 1 });
  }
});
