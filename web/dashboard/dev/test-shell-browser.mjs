#!/usr/bin/env node
// Headless Chrome tests of the React shell and login, against the build served by the mock server.

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import { createMockServer, CSP, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

const ROUTES = ['overview', 'board', 'agents', 'projects', 'metrics', 'health', 'item/octo-org/example/102'];
const DESTINATIONS = ['Visão', 'Quadro', 'Agentes', 'Projetos', 'Métricas', 'Saúde'];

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

// signIn opens a route and enters the password when the login is shown.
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

// Every element of the selector that is shown must be at least 44 x 44.
const smallTargets = (selector) =>
  browser.evalJs(`Array.from(document.querySelectorAll(${JSON.stringify(selector)}))
    .filter((el) => el.getClientRects().length)
    .map((el) => ({ name: el.getAttribute('aria-label') || el.textContent.trim(), w: el.offsetWidth, h: el.offsetHeight }))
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

test('login: locked, wrong password, rate limit, and granted only after the server accepts', async () => {
  await post('/__dev/scenario', { scenario: 'default' });
  await openRoute('#overview');
  await browser.waitFor(`document.querySelector('#login-password')`);
  const text = () => browser.evalJs(`document.querySelector('main').innerText`);
  assert.match(await text(), /AI TOWN[\s\S]*SOFTWARE FACTORY[\s\S]*RESTRICTED ACCESS[\s\S]*created by Davi Holanda/);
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

  await post('/__dev/scenario', { scenario: 'default' }); // clears the rate limit
  await submit(DEV_PASSWORD);
  await browser.waitFor(`document.querySelector('.scanner.unlocked')?.innerText.includes('ACCESS GRANTED')`);
  await browser.waitFor(`document.querySelector('#owner-turn-heading')`);
  assert.deepEqual(await violations(), []);
});

test('desktop shell: six destinations with counts, the current one, and the controls', async () => {
  await browser.setViewport(1280, 800, false);
  await signIn('#board');
  const nav = await browser.evalJs(`Array.from(document.querySelectorAll('.primary-nav button')).map((b) => b.querySelector('span').textContent)`);
  assert.deepEqual(nav, DESTINATIONS);
  assert.equal(await browser.evalJs(`document.querySelector('[aria-current="page"] span').textContent`), 'Quadro');
  assert.equal(await browser.evalJs(`document.querySelectorAll('[aria-current="page"]').length`), 1);
  await browser.waitFor(`document.querySelector('[data-focus-key="nav-board"] .nav-count')?.textContent === '9'`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="nav-overview"] .nav-count').textContent`), '4');
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.dock, .menu-toggle'))`), false);
  for (const key of ['header-new-item', 'header-refresh', 'header-theme', 'header-logout']) {
    assert.equal(await browser.evalJs(`Boolean(document.querySelector('[data-focus-key="${key}"]'))`), true, key);
  }
  await browser.waitFor(`document.querySelector('#notify-status-pill').textContent.includes('Alertas')`);

  // The skip link moves the focus and keeps the route.
  await browser.evalJs(`document.querySelector('.skip-link').click()`);
  assert.deepEqual(await browser.evalJs(`[location.hash, document.activeElement.id]`), ['#board', 'main-content']);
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

test('phone shell: dock, menu and 44px targets', async () => {
  await browser.setViewport(390, 844, true);
  await browser.send('Network.clearBrowserCookies');
  await openRoute('#overview');
  await browser.waitFor(`document.querySelector('#login-password')`);
  assert.deepEqual(await smallTargets('main button, main input'), []);
  await signIn('#overview');
  await browser.waitFor(`document.querySelector('.dock .nav-count')`);
  assert.deepEqual(
    await browser.evalJs(`Array.from(document.querySelectorAll('.dock button')).map((b) => b.getAttribute('aria-label') || b.querySelector('span').textContent)`),
    ['Visão', 'Quadro', 'Novo item', 'Agentes', 'Métricas'],
  );
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.primary-nav'))`), false);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="dock-board"] .nav-count').textContent`), '9');
  await browser.evalJs(`document.querySelector('.menu-toggle').click()`);
  await browser.waitFor(`!document.querySelector('.menu-panel').hidden`);
  assert.match(
    await browser.evalJs(`document.querySelector('.menu-panel').innerText`),
    /Projetos[\s\S]*Saúde[\s\S]*tema[\s\S]*Atualizar dados[\s\S]*ALERTAS[\s\S]*Sair/i,
  );
  assert.deepEqual(await smallTargets('.dock button, .topbar button'), []);
  assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= window.innerWidth`), true);

  // A tap outside closes the menu; the dock button opens the dialog to create an item.
  const at = await browser.evalJs(`(() => { const r = document.querySelector('.dock-fab').getBoundingClientRect(); return { x: r.x + r.width / 2, y: r.y + r.height / 2 }; })()`);
  for (const type of ['mousePressed', 'mouseReleased']) {
    await browser.send('Input.dispatchMouseEvent', { type, ...at, button: 'left', clickCount: 1 });
  }
  await browser.waitFor(`document.querySelector('#new-item-title')`);
  await browser.waitFor(`document.querySelector('.menu-panel').hidden`);
});

test('the header menu works with the keyboard', async () => {
  await signIn('#overview');
  await browser.evalJs(`document.querySelector('.menu-toggle').focus()`);
  const focused = () => browser.evalJs(`document.activeElement.dataset.focusKey`);
  const expanded = () => browser.evalJs(`document.querySelector('.menu-toggle').getAttribute('aria-expanded')`);

  await enter();
  await browser.waitFor(`!document.querySelector('.menu-panel').hidden`);
  assert.equal(await expanded(), 'true');
  await tab();
  assert.equal(await focused(), 'menu-projects');
  await tab();
  assert.equal(await focused(), 'menu-health');
  await escape();
  await browser.waitFor(`document.querySelector('.menu-panel').hidden`);
  assert.equal(await focused(), 'header-menu');
  assert.equal(await expanded(), 'false');

  await enter();
  await tab();
  await tab();
  await enter();
  await browser.waitFor(`location.hash === '#health' && document.querySelector('.menu-panel').hidden`);
  assert.equal(await focused(), 'header-menu');
  await enter();
  await browser.waitFor(`!document.querySelector('.menu-panel').hidden`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="menu-health"]').getAttribute('aria-current')`), 'page');

  // Leaving the menu with Tab closes it.
  for (let i = 0; i < 7; i++) await tab();
  await browser.waitFor(`document.querySelector('.menu-panel').hidden`);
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
      // The computed color of a probe, because the build may shorten the hex values of the tokens.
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
