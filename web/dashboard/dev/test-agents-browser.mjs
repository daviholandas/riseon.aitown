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
  await browser.waitFor(`document.querySelectorAll('.agents-cli-card').length === 4`);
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
  assert.equal(actual.ready, '2/4 PRONTAS');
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
  for (const [width, height, mobile, name] of [[390, 844, false, 'mobile'], [1280, 900, false, 'desktop']]) {
    await browser.setViewport(width, height, mobile);
    await browser.screenshot(`/tmp/agents-step1-${name}-full.png`);
    await browser.screenshot(`/tmp/agents-step1-${name}.png`, false);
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
