#!/usr/bin/env node
import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer } from './server.mjs';
import { launchBrowser } from './cdp.mjs';
let mock, browser, baseUrl;
async function setScenario(scenario) {
  const res = await fetch(`${baseUrl}/__dev/scenario`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ scenario }) });
  assert.equal(res.status, 200);
}
async function openRoute(hash) { await browser.goto('about:blank'); await browser.goto(`${baseUrl}/${hash}`); }
test.before(async () => {
  mock = createMockServer({ scenario: 'default', autoAuth: true });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
});
test.after(async () => { if (browser) await browser.close(); if (mock) await mock.close(); });
test('Factory health: sections, asking for an investigation, hostile text, and a phone width', async () => {
  await setScenario('default');
  await browser.setViewport(390, 844, true);
  await openRoute('#health');
  await browser.waitFor(`document.querySelector('#health-open-heading')`);
  await browser.screenshot('/tmp/health-mobile.png');
  await browser.setViewport(1280, 900, false);
  await browser.screenshot('/tmp/health-desktop.png');
  await browser.setViewport(390, 844, true);
  const titles = await browser.evalJs(`Array.from(document.querySelectorAll('main h2')).map((h) => h.textContent)`);
  assert.deepEqual(titles, ['Aguardam você', 'Abertos agora', 'O que o Housekeeper encontrou', 'Reparado sozinho']);
  const overflow = () => browser.evalJs(`document.documentElement.scrollWidth - window.innerWidth`);
  assert.ok((await overflow()) <= 0, 'no horizontal scroll on a phone');
  await browser.evalJs(`document.querySelector('.health-ask[data-fingerprint="aaaa000000000002"]').click()`);
  await browser.waitFor(`document.querySelector('article[data-fingerprint="aaaa000000000002"]')?.textContent.includes('Na fila')`);

  await setScenario('malicious');
  await openRoute('#health');
  await browser.waitFor(`document.querySelector('#health-cases-heading')`);
  const hostile = await browser.evalJs(
    `({ xss: Boolean(window.__xss), images: document.querySelectorAll('main img').length,
        links: Array.from(document.querySelectorAll('main a')).map((a) => a.getAttribute('href')) })`,
  );
  assert.equal(hostile.xss, false);
  assert.equal(hostile.images, 0);
  assert.ok(hostile.links.every((href) => href.startsWith('https://')), String(hostile.links));
  assert.deepEqual(browser.pageErrors, []);
  await browser.setViewport(1440, 900, false);
});

test('unknown feed and responsive themes', async () => {
  await setScenario('empty');
  await openRoute('#health');
  await browser.waitFor(`document.querySelector('#health-open-heading')`);
  assert.match(await browser.evalJs(`document.querySelector('.home-kpi-val').textContent`), /sem dados/i);
  assert.match(await browser.evalJs(`document.querySelector('main [role="status"]').textContent`), /desconhecido/i);
  for (const width of [390, 768, 1024, 1440]) {
    await browser.setViewport(width, 900, width === 390);
    for (const theme of ['light', 'dark']) {
      await browser.evalJs(`document.documentElement.dataset.theme = '${theme}'`);
      assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= window.innerWidth`), true);
    }
  }
});

test('unknown server feed never claims the factory is healthy', async () => {
  await setScenario('empty');
  await openRoute('#health');
  await browser.waitFor(`document.querySelector('#health-open-heading')`);
  await browser.evalJs(`(() => {
    window.__factoryState.health.data.investigator = { available: false, reason: 'O repositório da factory não está configurado.' };
    document.querySelector('[data-focus-key="sidebar-theme"]').click();
  })()`);
  await browser.waitFor(`document.querySelector('main').textContent.includes('não está configurado')`);
  const text = await browser.evalJs(`document.querySelector('main').textContent`);
  assert.match(text, /Estado do servidor desconhecido/);
  assert.match(text, /sem dados/);
  assert.match(text, /não está configurado/);
  assert.doesNotMatch(text, /Nenhum problema aberto/);
});

test('hostile health text remains text and dangerous links are omitted', async () => {
  await setScenario('default');
  await openRoute('#health');
  await browser.waitFor(`document.querySelector('#health-open-heading')`);
  await browser.evalJs(`(() => {
    const hostile = '<img src=x onerror=alert(1)>';
    window.__factoryState.health.data = {
      feed_known: true, repaired: [], waiting: [{ title: hostile, action: 'Revise.', pull_url: 'javascript:alert(1)' }],
      open: [{ fingerprint: 'a', title: hostile, detail: 'Falhou.', tasks: [], investigation: '', can_investigate: true }],
      cases: [{ fingerprint: 'b', title: 'x', status: 'diagnosed', open: false, can_investigate: false,
        pull_url: 'javascript:alert(2)', diagnosis: { cause: hostile, confidence: 'low', fix: 'none',
          fix_summary: '', owner_action: '', evidence: [{ where: hostile, detail: hostile }] } }],
      solved_alone_30d: 0, solved_since: null, investigator: { available: true, used_today: 1, per_day: 3 }
    };
    document.querySelector('[data-focus-key="sidebar-theme"]').click();
  })()`);
  await browser.waitFor(`document.querySelector('[data-fingerprint="a"]')`);
  assert.equal(await browser.evalJs(`document.querySelectorAll('main img, main a').length`), 0);
  assert.equal(await browser.evalJs(`document.querySelectorAll('main button[data-fingerprint="a"]').length`), 1);
});
