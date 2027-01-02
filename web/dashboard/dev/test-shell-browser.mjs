#!/usr/bin/env node
// Headless Chrome tests of the React shell, sidebar, mobile drawer and login against the mock server.

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createMockServer, CSP, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

const ROUTES = ['overview', 'board', 'agents', 'projects', 'metrics', 'health', 'item/octo-org/example/102', 'factory'];
const TOP_ITEMS = ['Home', 'Board', 'Task', 'Agentes', 'Projetos', 'Métricas', 'Saúde'];

let mock;
let browser;
let baseUrl;
const requests = [];

const post = (path, body = {}) =>
  fetch(`${baseUrl}${path}`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });

async function openRoute(hash) {
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/${hash}`);
}

async function signIn(hash = '#overview') {
  await openRoute(hash);
  await browser.waitFor(`document.querySelector('#login-password, .topbar .sse-live')`);
  if (await browser.evalJs(`Boolean(document.querySelector('#login-password'))`)) {
    await browser.evalJs(`
      document.querySelector('#login-password').value = '${DEV_PASSWORD}';
      document.querySelector('form button[type="submit"]').click();
    `);
  }
  await browser.waitFor(`document.querySelector('.topbar .sse-live')`);
}

async function press(key, { code = key, keyCode, text } = {}) {
  const base = { key, code, windowsVirtualKeyCode: keyCode, nativeVirtualKeyCode: keyCode };
  await browser.send('Input.dispatchKeyEvent', { type: text ? 'keyDown' : 'rawKeyDown', ...base, ...(text ? { text } : {}) });
  await browser.send('Input.dispatchKeyEvent', { type: 'keyUp', ...base });
}
const enter = () => press('Enter', { keyCode: 13, text: '\r' });
const tab = () => press('Tab', { keyCode: 9 });
const escape = () => press('Escape', { keyCode: 27 });

const violations = () => browser.evalJs('window.__violations');

const smallTargets = (selector) =>
  browser.evalJs(`Array.from(document.querySelectorAll(${JSON.stringify(selector)}))
    .filter((el) => el.getClientRects().length)
    .map((el) => {
      const r = el.getBoundingClientRect();
      const before = getComputedStyle(el, '::before');
      let padX = 0, padY = 0;
      if (before.content && before.content !== 'none' && before.position === 'absolute') {
        padX = Math.max(0, -parseFloat(before.left || 0)) + Math.max(0, -parseFloat(before.right || 0));
        padY = Math.max(0, -parseFloat(before.top || 0)) + Math.max(0, -parseFloat(before.bottom || 0));
      }
      return { name: el.getAttribute('aria-label') || el.textContent.trim(), w: r.width + padX, h: r.height + padY };
    })
    .filter((box) => box.w < 44 || box.h < 44)`);

test.before(async () => {
  mock = createMockServer({ scenario: 'default' });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__violations = [];
      document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(e.violatedDirective + ' ' + e.blockedURI));`,
  });
  browser.on('Network.requestWillBeSent', (event) => requests.push(event.request.url));
  await browser.setViewport(1280, 800, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('the mock server sends the policy of the dispatcher', () => {
  const go = fs.readFileSync(new URL('../../../internal/dispatch/http.go', import.meta.url), 'utf8');
  assert.equal(go.includes(`w.Header().Set("Content-Security-Policy", "${CSP}")`), true);
});

test('login: locked, no theme button, wrong password, rate limit, and granted only after the server accepts', async () => {
  await post('/__dev/scenario', { scenario: 'default' });
  await openRoute('#overview');
  await browser.waitFor(`document.querySelector('#login-password')`);
  assert.equal(await browser.evalJs(`document.documentElement.dataset.theme`), 'dark');
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('button[aria-label*="tema"], .login-theme'))`), false);
  const text = () => browser.evalJs(`document.querySelector('main').innerText`);
  assert.match(await text(), /AI TOWN[\s\S]*SOFTWARE FACTORY[\s\S]*RESTRICTED ACCESS[\s\S]*SENHA DO PAINEL[\s\S]*created by Davi Holanda/);
  assert.equal(/V2|Cofre|restrito ao dono/i.test(await text()), false);

  const submit = (password) =>
    browser.evalJs(`
      document.querySelector('#login-password').value = ${JSON.stringify(password)};
      document.querySelector('form button[type="submit"]').click();
    `);
  await submit('');
  await browser.waitFor(`document.querySelector('.form-error:not([hidden])')?.textContent.includes('Informe a senha')`);

  await browser.evalJs(`document.querySelector('[aria-label="Mostrar a senha"]').click()`);
  await browser.waitFor(`document.querySelector('#login-password').type === 'text'`);
  await browser.evalJs(`document.querySelector('[aria-label="Ocultar a senha"]').click()`);
  await browser.waitFor(`document.querySelector('#login-password').type === 'password'`);

  for (let i = 0; i < 5; i++) {
    await submit('wrong');
    await browser.waitFor(`document.querySelector('.form-error:not([hidden])')?.textContent.includes('incorreta')
      && !document.querySelector('form button[type="submit"]').disabled`);
    assert.equal(await browser.evalJs(`document.querySelector('.scanner').classList.contains('unlocked')`), false);
  }
  await submit(DEV_PASSWORD);
  await browser.waitFor(`document.querySelector('.form-error').textContent.includes('Muitas tentativas')`);
  assert.match(await text(), /RESTRICTED ACCESS/);

  await post('/__dev/scenario', { scenario: 'default' });
  await submit(DEV_PASSWORD);
  await browser.waitFor(`document.querySelector('.scanner.unlocked')?.innerText.includes('ACCESS GRANTED')`);
  await browser.waitFor(`document.querySelector('#owner-turn-heading')`);
  assert.deepEqual(await violations(), []);
});

// Distance in px from the center of each icon to the center of its button.
const offCenter = (selector) =>
  browser.evalJs(`Array.from(document.querySelectorAll(${JSON.stringify(selector)})).flatMap((button) => {
    const b = button.getBoundingClientRect();
    const i = button.querySelector('svg').getBoundingClientRect();
    const x = i.x + i.width / 2 - (b.x + b.width / 2);
    const y = i.y + i.height / 2 - (b.y + b.height / 2);
    return Math.abs(x) > 0.5 || Math.abs(y) > 0.5 ? [[button.dataset.focusKey, x, y]] : [];
  })`);

test('the icons of the hamburger, of the close button and of the closed menu are centered', async () => {
  await browser.setViewport(1440, 900, false);
  await signIn('#overview');
  await browser.evalJs(`localStorage.removeItem('factory_dashboard_sidebar_open')`);
  await browser.waitFor(`document.querySelector('.menu-toggle')`);
  for (const width of [1440, 390]) {
    await browser.setViewport(width, 844, width === 390);
    await browser.waitFor(`document.querySelector('.menu-toggle').getAttribute('aria-expanded') === 'false'`);
    assert.deepEqual(await offCenter('.menu-toggle, .sidebar.is-rail button'), [], `closed at ${width}`);
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
    await browser.waitFor(`document.querySelector('.menu-toggle').getAttribute('aria-expanded') === 'true'`);
    assert.deepEqual(await offCenter('.menu-toggle'), [], `open at ${width}`);
    await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
  }
});

test('desktop shell: header, sidebar rail, persistence, tooltips, Task and moved actions', async () => {
  await browser.setViewport(1440, 900, false);
  await signIn('#board');

  // Header holds hamburger at the left of brand, brand, and live pill only.
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.dock, .primary-nav, .nav-count'))`), false);
  const headerOrder = await browser.evalJs(`Array.from(document.querySelectorAll('.topbar-left button')).map((b) => b.className)`);
  assert.deepEqual(headerOrder, ['menu-toggle', 'brand']);

  // Sidebar starts closed (rail), expands with hamburger, remembers after reload.
  assert.equal(await browser.evalJs(`document.querySelector('#sidebar-nav').classList.contains('is-closed')`), true);
  assert.equal(await browser.evalJs(`document.querySelector('.menu-toggle').getAttribute('aria-expanded')`), 'false');
  assert.equal(await browser.evalJs(`document.querySelector('.menu-toggle').getAttribute('aria-controls')`), 'sidebar-nav');

  // Closed rail has tooltip via CSS ::after on keyboard focus, and exact top/bottom groups.
  const navLabels = await browser.evalJs(`Array.from(document.querySelectorAll('#sidebar-nav nav button')).map((b) => b.getAttribute('aria-label'))`);
  assert.deepEqual(navLabels, TOP_ITEMS);
  for (const key of ['sidebar-new-item', 'sidebar-refresh', 'sidebar-theme', 'sidebar-logout']) {
    assert.equal(await browser.evalJs(`Boolean(document.querySelector('[data-focus-key="${key}"]'))`), true, key);
  }
  await browser.waitFor(`document.querySelector('#notify-status-pill').getAttribute('aria-label').includes('Alertas')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-overview"]').focus()`);
  await tab(); // Real keyboard Tab triggers :focus-visible
  const closedW = await browser.evalJs(`document.querySelector('#sidebar-nav').getBoundingClientRect().width`);
  const mainLeftClosed = await browser.evalJs(`document.querySelector('main').getBoundingClientRect().left`);
  assert.ok(mainLeftClosed >= closedW, `content (${mainLeftClosed}) must not be covered by rail (${closedW})`);
  const tooltip = await browser.evalJs(`getComputedStyle(document.querySelector('[data-focus-key="sidebar-board"]'), '::after').content`);
  assert.equal(tooltip, '"Board"');
  assert.equal(await browser.evalJs(`document.querySelectorAll('#sidebar-nav button[title]').length`), 0, 'one tooltip, not two');

  // Open sidebar: content shifts right, never covered, and state persists across reload.
  await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
  await browser.waitFor(`document.querySelector('#sidebar-nav').classList.contains('is-open') && document.querySelector('.menu-toggle').getAttribute('aria-expanded') === 'true'`);
  await new Promise((r) => setTimeout(r, 260));
  const openW = await browser.evalJs(`document.querySelector('#sidebar-nav').getBoundingClientRect().width`);
  const mainLeftOpen = await browser.evalJs(`document.querySelector('main').getBoundingClientRect().left`);
  assert.ok(openW > closedW + 100);
  assert.ok(mainLeftOpen >= openW, `content (${mainLeftOpen}) must shift right of open sidebar (${openW})`);

  await openRoute('#board');
  await browser.waitFor(`document.querySelector('#sidebar-nav').classList.contains('is-open')`);

  // Close again so subsequent tests start cleanly.
  await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
  await browser.waitFor(`document.querySelector('#sidebar-nav').classList.contains('is-closed')`);

  // Task opens a task page and marks it active.
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-factory"]').click()`);
  await browser.waitFor(`location.hash.startsWith('#item/') && document.querySelector('[data-focus-key="sidebar-factory"]')?.getAttribute('aria-current') === 'page'`);

  // Empty scenario: Task shows empty state.
  await post('/__dev/scenario', { scenario: 'empty' });
  await signIn('#overview');
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-factory"]').click()`);
  await browser.waitFor(`document.querySelector('#factory-empty-heading')`);
  assert.equal(await browser.evalJs(`location.hash`), '#factory');
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-factory"]').getAttribute('aria-current')`), 'page');
  await post('/__dev/scenario', { scenario: 'default' });
});

test('the live pill follows the stream', async () => {
  await browser.evalJs(`
    window.__pill = [];
    new MutationObserver(() => window.__pill.push(document.querySelector('#sse-status-pill')?.textContent))
      .observe(document.querySelector('.topbar'), { subtree: true, childList: true, characterData: true });
  `);
  await post('/__dev/drop-sse');
  await browser.waitFor(`window.__pill.some((label) => label !== 'Ao vivo') && document.querySelector('.sse-live')`, 10_000);
});

test('phone and tablet: dock, drawer focus, Escape, backdrop tap, scroll lock and SSE persistence', async () => {
  await browser.setViewport(390, 844, true);
  await browser.send('Network.clearBrowserCookies');
  await openRoute('#overview');
  await browser.waitFor(`document.querySelector('#login-password')`);
  assert.deepEqual(await smallTargets('.login-toggle, .login-submit'), []);
  await signIn('#overview');
  await browser.waitFor(`document.querySelector('.dock')`);
  assert.deepEqual(
    await browser.evalJs(`Array.from(document.querySelectorAll('.dock button')).map((b) => b.getAttribute('aria-label') || b.querySelector('span').textContent)`),
    ['Home', 'Board', 'Nova task', 'Agentes', 'Métricas'],
  );
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.nav-count'))`), false);
  assert.equal(await browser.evalJs(`document.querySelector('#sidebar-nav').hidden`), true);
  assert.deepEqual(await smallTargets('.dock button, .menu-toggle'), []);

  // Open drawer with keyboard: focus moves inside, body scroll locks.
  await browser.evalJs(`document.querySelector('.menu-toggle').focus()`);
  await enter();
  await browser.waitFor(`!document.querySelector('#sidebar-nav').hidden && document.querySelector('.sidebar-backdrop')`);
  assert.equal(await browser.evalJs(`getComputedStyle(document.body).overflow`), 'hidden');
  assert.equal(await browser.evalJs(`document.activeElement.dataset.focusKey`), 'sidebar-overview');

  // Nothing behind the drawer takes the focus.
  assert.equal(
    await browser.evalJs(`['.workspace button', '.dock button'].some((q) => { const b = document.querySelector(q); b.focus(); return document.activeElement === b; })`),
    false,
  );

  // An SSE update must NOT close the drawer or move focus out of it.
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-health"]').focus()`);
  await post('/__dev/drop-sse');
  await browser.waitFor(`document.querySelector('.sse-live')`, 10_000);
  await new Promise((r) => setTimeout(r, 200));
  assert.equal(await browser.evalJs(`document.querySelector('#sidebar-nav').hidden`), false);
  assert.equal(await browser.evalJs(`document.activeElement.dataset.focusKey`), 'sidebar-health');

  // Escape closes drawer and returns focus to the hamburger.
  await escape();
  await browser.waitFor(`document.querySelector('#sidebar-nav').hidden`);
  assert.equal(await browser.evalJs(`document.activeElement.dataset.focusKey`), 'header-menu');
  assert.notEqual(await browser.evalJs(`getComputedStyle(document.body).overflow`), 'hidden');

  // Backdrop click closes drawer.
  await enter();
  await browser.waitFor(`document.querySelector('.sidebar-backdrop')`);
  const at = await browser.evalJs(`(() => { const r = document.querySelector('.sidebar-backdrop').getBoundingClientRect(); return { x: r.right - 16, y: r.top + 40 }; })()`);
  for (const type of ['mousePressed', 'mouseReleased']) {
    await browser.send('Input.dispatchMouseEvent', { type, ...at, button: 'left', clickCount: 1 });
  }
  await browser.waitFor(`document.querySelector('#sidebar-nav').hidden`);

  // Choosing an item closes drawer and navigates.
  await enter();
  await browser.waitFor(`!document.querySelector('#sidebar-nav').hidden`);
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-health"]').click()`);
  await browser.waitFor(`location.hash === '#health' && document.querySelector('#sidebar-nav').hidden`);
  assert.equal(await browser.evalJs(`document.activeElement.dataset.focusKey`), 'header-menu');
});

test('1024px breakpoint and zero horizontal scroll at 390, 768, 1024 and 1440', async () => {
  await signIn('#overview');
  for (const [width, height, mobile, wantDock] of [
    [390, 844, true, true],
    [768, 900, true, true],
    [1024, 768, false, false],
    [1440, 900, false, false],
  ]) {
    await browser.setViewport(width, height, mobile);
    await browser.waitFor(`Boolean(document.querySelector('.dock')) === ${wantDock}`);
    assert.equal(
      await browser.evalJs(`document.documentElement.scrollWidth <= window.innerWidth`),
      true,
      `horizontal overflow at ${width}px`,
    );
  }
  // Below 1024px switches to drawer, at 1024px rail is visible again.
  await browser.setViewport(1023, 768, false);
  await browser.waitFor(`Boolean(document.querySelector('.dock')) && document.querySelector('#sidebar-nav').classList.contains('is-drawer')`);
  await browser.setViewport(1024, 768, false);
  await browser.waitFor(`!document.querySelector('.dock') && document.querySelector('#sidebar-nav').classList.contains('is-rail')`);
});

test('every route in both themes, at both widths: no CSP violation, no error, nothing outside the origin', async () => {
  for (const [width, height, mobile] of [[390, 844, true], [1280, 800, false]]) {
    await browser.setViewport(width, height, mobile);
    for (const theme of ['dark', 'light']) {
      await browser.evalJs(`localStorage.setItem('factory_dashboard_theme', '${theme}')`);
      for (const route of ROUTES) {
        await signIn(`#${route}`);
        await browser.waitFor(`document.querySelector('#main-content').children.length && document.fonts.status === 'loaded'`);
        assert.equal(await browser.evalJs(`document.documentElement.dataset.theme`), theme);
        assert.deepEqual(await violations(), [], `${route} ${theme} ${width}`);
      }
    }
  }
  assert.deepEqual(browser.pageErrors, []);
  const outside = requests.filter((url) => !url.startsWith(baseUrl) && url !== 'about:blank');
  assert.deepEqual(outside, []);
  assert.equal(requests.some((url) => url.endsWith('.woff2')), true, 'fonts come from the origin');
});

test('muted ink reaches 4.5:1 on every surface in both themes', async () => {
  for (const theme of ['dark', 'light']) {
    const ratios = await browser.evalJs(`(() => {
      document.documentElement.dataset.theme = '${theme}';
      const style = getComputedStyle(document.documentElement);
      const probe = document.body.appendChild(document.createElement('span'));
      const luminance = (name) => {
        probe.style.color = style.getPropertyValue(name);
        const [r, g, b] = getComputedStyle(probe).color.match(/\\d+/g).map((v) => v / 255)
          .map((c) => (c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4));
        return 0.2126 * r + 0.7152 * g + 0.0722 * b;
      };
      return ['--af-bg-void', '--af-bg-surface', '--af-bg-elevated'].map((bg) => {
        const [low, high] = [luminance(bg), luminance('--af-ink-muted')].sort((a, b) => a - b);
        return (high + 0.05) / (low + 0.05);
      });
    })()`);
    assert.equal(ratios.every((ratio) => ratio >= 4.5), true, `${theme} ${ratios}`);
  }
});

test('reduced motion stops the animations', async () => {
  const running = () =>
    browser.evalJs(`document.getAnimations().filter((a) => a.playState === 'running' && a.effect.getComputedTiming().activeDuration > 1).length`);
  await browser.send('Network.clearBrowserCookies');
  await openRoute('#overview');
  await browser.waitFor(`document.querySelector('.scanner')`);
  assert.ok((await running()) > 0, 'the login animates');
  await browser.send('Emulation.setEmulatedMedia', { features: [{ name: 'prefers-reduced-motion', value: 'reduce' }] });
  await browser.waitFor(`document.getAnimations().every((a) => a.playState !== 'running')`);
  await signIn('#overview');
  await browser.waitFor(`document.getAnimations().every((a) => a.playState !== 'running')`);
  await browser.send('Emulation.setEmulatedMedia', { features: [] });
});

test('manifest and icons are reachable', async () => {
  const manifest = await (await fetch(`${baseUrl}/manifest.webmanifest`)).json();
  assert.equal(manifest.name, 'AI Town — Software Factory');
  assert.equal(manifest.icons.some((icon) => icon.purpose === 'maskable'), true);
  for (const src of [...manifest.icons.map((icon) => icon.src), 'favicon.svg', 'icons/apple-touch-icon.png']) {
    const res = await fetch(`${baseUrl}/${src}`);
    assert.equal(res.status, 200, src);
    assert.ok((await res.arrayBuffer()).byteLength > 200, src);
  }
  await signIn('#overview');
  const { errors, data } = await browser.send('Page.getAppManifest');
  assert.deepEqual(errors, []);
  assert.match(data, /AI Town/);
});
