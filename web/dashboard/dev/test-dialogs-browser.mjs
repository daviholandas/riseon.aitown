#!/usr/bin/env node
import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

let mock, browser, baseUrl;
const post = (path, body = {}) => fetch(`${baseUrl}${path}`, {
  method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body),
});
async function open(hash = '#overview', scenario = 'default') {
  assert.equal((await post('/__dev/scenario', { scenario })).status, 200);
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/${hash}`);
  await browser.waitFor(`window.__factoryState?.projects?.data`);
}
async function pressEscape() {
  await browser.send('Input.dispatchKeyEvent', { type: 'rawKeyDown', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
  await browser.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Escape', code: 'Escape', windowsVirtualKeyCode: 27 });
}
async function create() {
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-new-item"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="create"][open]')`);
}

test.before(async () => {
  mock = createMockServer({ scenario: 'default', autoAuth: true });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', { source: `
    window.__violations = [];
    document.addEventListener('securitypolicyviolation', e => window.__violations.push(e.violatedDirective));
  ` });
  await browser.setViewport(1280, 900, false);
});
test.after(async () => { await browser?.close(); await mock?.close(); });

test('create task preserves input after refusal and live updates, then creates it', async () => {
  await open();
  await create();
  await browser.evalJs(`document.querySelector('#new-item-title').focus()`);
  await browser.send('Input.insertText', { text: 'Nova feature via teste E2E' });
  await browser.evalJs(`document.querySelector('#new-item-body').focus()`);
  await browser.send('Input.insertText', { text: 'Critério **obrigatório**' });
  await browser.evalJs(`(() => {
    const original = window.fetch;
    let fail = true;
    window.fetch = (input, init) => {
      if (fail && input === '/api/v1/items' && init?.method === 'POST') {
        fail = false;
        return Promise.resolve(new Response(JSON.stringify({ error: 'Recusado <img src=x onerror=alert(1)>' }),
          { status: 409, headers: { 'Content-Type': 'application/json' } }));
      }
      return original(input, init);
    };
  })()`);
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="create"] button[type="submit"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="create"] [role="alert"]')`);
  assert.match(await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="create"] [role="alert"]').textContent`), /Recusado/);
  assert.equal(await browser.evalJs(`document.querySelector('#new-item-title').value`), 'Nova feature via teste E2E');
  assert.equal(await browser.evalJs(`document.querySelector('#new-item-body').value`), 'Critério **obrigatório**');
  assert.equal(await browser.evalJs(`document.querySelectorAll('dialog img').length`), 0);
  await browser.evalJs(`(() => { const input = document.querySelector('#new-item-body'); input.focus(); input.setSelectionRange(3, 3); })()`);
  await post('/__dev/trigger-sse');
  await browser.evalJs(`new Promise((resolve) => setTimeout(resolve, 300))`);
  assert.equal(await browser.evalJs(`document.activeElement.id`), 'new-item-body');
  assert.equal(await browser.evalJs(`document.querySelector('#new-item-body').selectionStart`), 3);
  assert.equal(await browser.evalJs(`document.querySelector('#new-item-body').value`), 'Critério **obrigatório**');
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="create"] button[type="submit"]').click()`);
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('[data-stage="backlog"]')`);
  await browser.evalJs(`document.querySelector('[data-stage="backlog"]').click()`);
  await browser.waitFor(`document.body.innerText.includes('Nova feature via teste E2E')`);
});

test('no connected project offers Projetos and never a fake repository', async () => {
  await open('#overview', 'empty');
  await create();
  assert.match(await browser.evalJs(`document.querySelector('dialog').textContent`), /Nenhum projeto conectado/);
  assert.equal(await browser.evalJs(`document.querySelectorAll('#new-item-repo option').length`), 0);
  assert.equal(await browser.evalJs(`document.querySelector('dialog a').getAttribute('href')`), '#projects');
  await pressEscape();
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
});

test('confirm preview, stacked dialogs, Escape and focus restoration', async () => {
  await open();
  await browser.waitFor(`document.querySelector('[data-focus-key="home-action-octo-org/example#101"]')`);
  await browser.evalJs(`(() => { const button = document.querySelector('[data-focus-key="home-action-octo-org/example#101"]'); button.focus(); button.click(); })()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"][open]')`);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('dialog[data-dialog-kind="confirm"] .approval-preview'))`), true);
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-new-item"]').click()`);
  await browser.waitFor(`document.querySelectorAll('dialog[open]').length === 2`);
  await browser.evalJs(`document.querySelector('#new-item-title').focus()`);
  await browser.send('Input.insertText', { text: 'rascunho' });
  await pressEscape();
  await browser.waitFor(`document.querySelectorAll('dialog[open]').length === 1`);
  assert.equal(await browser.evalJs(`document.activeElement.closest('dialog')?.dataset.dialogKind`), 'confirm');
  await pressEscape();
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  assert.equal(await browser.evalJs(`document.activeElement.dataset.focusKey`), 'home-action-octo-org/example#101');
});

test('create dialog responsive in both themes and backdrop cancels', async () => {
  await open();
  await create();
  for (const width of [390, 768, 1024, 1440]) {
    await browser.setViewport(width, 900, width === 390);
    for (const theme of ['light', 'dark']) {
      await browser.evalJs(`document.documentElement.dataset.theme = '${theme}'`);
      assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= innerWidth`), true);
    }
    if (width === 390) await browser.screenshot('/tmp/dialog-create-mobile.png');
  }
  await browser.setViewport(1280, 900, false);
  await browser.screenshot('/tmp/dialog-create-desktop.png');
  await browser.evalJs(`(() => {
    const dialog = document.querySelector('dialog[data-dialog-kind="create"]');
    dialog.dispatchEvent(new PointerEvent('pointerdown', { bubbles: true }));
    dialog.dispatchEvent(new MouseEvent('click', { bubbles: true }));
  })()`);
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  assert.deepEqual(await browser.evalJs(`window.__violations`), []);
  assert.deepEqual(browser.pageErrors, []);
});

test('close task warns, restores focus on cancellation and sends the chosen outcome and PR option', async () => {
  await open('#item/octo-org/example/105');
  await browser.waitFor(`window.__factoryState.detail.data?.number === 105`);
  if (await browser.evalJs(`document.querySelector('.menu-toggle')?.getAttribute('aria-expanded') === 'false'`)) {
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
  }
  await browser.waitFor(`document.querySelector('[data-focus-key="close-task"]')`);
  await browser.evalJs(`(() => { const button = document.querySelector('[data-focus-key="close-task"]'); button.focus(); button.click(); })()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="close"][open]')`);
  const text = await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="close"]').textContent`);
  assert.match(text, /trabalho que o agente ainda não entregou será perdido/);
  assert.match(text, /Nenhuma alteração será mesclada/);
  assert.equal(await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="close"] [data-dialog-confirm]').classList.contains('af-btn-crit')`), true);
  await pressEscape();
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  assert.equal(await browser.evalJs(`document.activeElement.dataset.focusKey`), 'close-task');
  await browser.evalJs(`document.querySelector('[data-focus-key="close-task"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="close"] #close-task-pr')`);
  await browser.evalJs(`document.querySelector('#close-task-pr').click(); document.querySelector('dialog[data-dialog-kind="close"] [data-dialog-confirm]').click()`);
  await browser.waitFor(`document.querySelector('.owner-note')?.textContent.includes('Task encerrada: Cancelada')`);
  assert.match(await browser.evalJs(`document.querySelector('.owner-note').textContent`), /O PR aberto foi fechado sem mesclar/);
});
