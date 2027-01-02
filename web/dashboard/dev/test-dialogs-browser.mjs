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

test('specification preview treats hostile markdown as text and permits only HTTPS links', async () => {
  await open();
  await browser.evalJs(`(() => {
    const original = window.fetch;
    window.fetch = async (input, init) => {
      const response = await original(input, init);
      if (typeof input === 'string' && input.endsWith('/items/octo-org/example/101') && !init?.method?.includes('POST')) {
        const item = await response.clone().json();
        item.title = '<img src=x onerror=alert(1)>';
        item.body_markdown = 'Texto <script>window.__xss=1</script> [perigoso](javascript:alert) [seguro](https://example.com/safe)';
        return new Response(JSON.stringify(item), { status: 200, headers: { 'Content-Type': 'application/json' } });
      }
      return response;
    };
  })()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="home-action-octo-org/example#101"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="home-action-octo-org/example#101"]').click()`);
  await browser.waitFor(`document.querySelector('.approval-preview .markdown-body')?.textContent.includes('window.__xss')`);
  const result = await browser.evalJs(`(() => {
    const preview = document.querySelector('.approval-preview');
    return { text: preview.textContent, images: preview.querySelectorAll('img, script').length,
      links: Array.from(preview.querySelectorAll('a')).map(a => [a.getAttribute('href'), a.target, a.rel]), xss: window.__xss };
  })()`);
  assert.match(result.text, /<script>window\.__xss=1<\/script>/);
  assert.match(result.text, /<img src=x onerror=alert\(1\)>/);
  assert.equal(result.images, 0);
  assert.equal(result.xss, undefined);
  assert.deepEqual(result.links, [['https://example.com/safe', '_blank', 'noopener noreferrer']]);
  await pressEscape();
});

test('projects not loaded use board repositories, and loading or errors are not reported as empty', async () => {
  await open();
  await browser.evalJs(`(() => { window.__factoryState.projects.data = null; document.querySelector('[data-focus-key="sidebar-theme"]').click(); })()`);
  await create();
  assert.ok(await browser.evalJs(`document.querySelectorAll('#new-item-repo option').length > 0`));
  assert.doesNotMatch(await browser.evalJs(`document.querySelector('dialog').textContent`), /Nenhum projeto conectado/);
  await browser.evalJs(`document.querySelector('#new-item-title').focus()`);
  await browser.send('Input.insertText', { text: 'texto preservado' });
  await browser.evalJs(`(() => {
    window.__factoryState.projects.data = { projects: [{ repo: 'new/project' }] };
    document.querySelector('[data-focus-key="sidebar-theme"]').click();
  })()`);
  await browser.waitFor(`Array.from(document.querySelectorAll('#new-item-repo option')).some(o => o.value === 'new/project')`);
  assert.equal(await browser.evalJs(`document.querySelector('#new-item-title').value`), 'texto preservado');
  await pressEscape();
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  await browser.evalJs(`(() => {
    window.__factoryState.projects.data = null; window.__factoryState.projects.error = 'Projetos indisponíveis';
    window.__factoryState.board.data = null; document.querySelector('[data-focus-key="sidebar-theme"]').click();
  })()`);
  await create();
  assert.match(await browser.evalJs(`document.querySelector('dialog').textContent`), /Projetos indisponíveis/);
  assert.doesNotMatch(await browser.evalJs(`document.querySelector('dialog').textContent`), /Nenhum projeto conectado/);
  await browser.evalJs(`Array.from(document.querySelectorAll('dialog button')).find(b => b.textContent.includes('Tentar novamente')).click()`);
  await browser.waitFor(`document.querySelectorAll('#new-item-repo option').length > 0`);
  await pressEscape();
});

test('two toasts stay above a dialog, are announced, pause on focus, and respect reduced motion', async () => {
  await open('#health');
  await browser.waitFor(`document.querySelector('.health-ask')`);
  await browser.evalJs(`(() => {
    const original = window.fetch;
    window.fetch = (input, init) => typeof input === 'string' && input.endsWith('/health/factory/investigate')
      ? Promise.resolve(new Response(JSON.stringify({ error: 'Falha na investigação' }),
        { status: 500, headers: { 'Content-Type': 'application/json' } })) : original(input, init);
  })()`);
  await create();
  await browser.evalJs(`document.querySelector('.health-ask').click()`);
  await browser.waitFor(`document.querySelectorAll('.toast').length === 1`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="create"] [aria-live="polite"]')?.textContent.includes('Falha na investigação')`);
  await browser.waitFor(`document.querySelector('.health-ask:not([disabled])')`);
  await browser.evalJs(`document.querySelector('.health-ask').click()`);
  await browser.waitFor(`document.querySelectorAll('.toast').length === 2`);
  assert.equal(await browser.evalJs(`document.querySelector('#toast-region').closest('dialog')?.dataset.dialogKind`), 'create');
  const visible = await browser.evalJs(`(() => {
    const toast = document.querySelector('.toast'); const r = toast.getBoundingClientRect();
    return document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2)?.closest('.toast') === toast;
  })()`);
  assert.equal(visible, true, 'toast is above the modal');
  await browser.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-reduced-motion', value: 'reduce' }] });
  assert.equal(await browser.evalJs(`getComputedStyle(document.querySelector('.toast')).transitionDuration`), '0s');
  await browser.send('Emulation.setFocusEmulationEnabled', { enabled: true });
  await browser.evalJs(`document.querySelector('.toast').focus()`);
  assert.equal(await browser.evalJs(`document.activeElement.classList.contains('toast')`), true);
  await browser.evalJs(`new Promise(resolve => setTimeout(resolve, 800))`);
  assert.equal(await browser.evalJs(`document.activeElement.classList.contains('toast')`), true, 'toast retains focus');
  await browser.evalJs(`new Promise(resolve => setTimeout(resolve, 4100))`);
  assert.equal(await browser.evalJs(`document.querySelectorAll('.toast').length`), 1);
  await browser.evalJs(`document.activeElement.blur()`);
  await browser.waitFor(`!document.querySelector('.toast')`, 5500);
  await browser.send('Emulation.setEmulatedMedia', { features: [] });
  await pressEscape();
  assert.deepEqual(await browser.evalJs(`window.__violations`), []);
});
