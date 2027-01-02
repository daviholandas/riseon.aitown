#!/usr/bin/env node
import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';
let mock, browser, base;
test.before(async () => {
  mock = createMockServer({ scenario: 'empty', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  base = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', { source: `window.__metricsCsp = []; document.addEventListener('securitypolicyviolation', e => window.__metricsCsp.push(e.violatedDirective));` });
  await browser.setViewport(1280, 900, false);
  await browser.goto(`${base}/#metrics`);
  await browser.waitFor(`document.querySelector('#login-password')`);
  await browser.evalJs(`document.querySelector('#login-password').value = '${DEV_PASSWORD}'; document.querySelector('form button[type="submit"]').click()`);
  await browser.waitFor(`!document.querySelector('#login-password')`);
  await browser.evalJs(`window.location.hash = '#metrics'`);
  await browser.waitFor(`document.querySelector('.metrics-gauge')`);
});
test.after(async () => { if (browser) await browser.close(); if (mock) await mock.close(); });
test('empty metrics, filters, stage details, live redraw, themes, widths and CSP', async () => {
  assert.match(await browser.evalJs(`document.querySelector('.metrics-gauge').textContent`), /sem dados/);
  assert.equal(await browser.evalJs(`document.querySelectorAll('.metrics-gauge-value').length`), 0);
  assert.equal(await browser.evalJs(`document.querySelectorAll('.seg-opt').length`), 3);
  assert.equal(await browser.evalJs(`document.querySelectorAll('.metrics-project select').length`), 1);
  await browser.evalJs(`document.querySelector('[data-focus-key="metrics-days-7"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="metrics-days-7"]').getAttribute('aria-pressed') === 'true'`);
  assert.match(await browser.evalJs(`document.querySelector('.metrics-screen').textContent`), /TEMPO MÉDIO POR ETAPA/);
  await browser.evalJs(`document.querySelector('.metrics-screen details').open = true; document.querySelector('[data-focus-key="metrics-refresh"]').click()`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="metrics-refresh"]').disabled`);
  assert.equal(await browser.evalJs(`document.querySelector('.metrics-screen details').open`), true);
  for (const width of [390, 768, 1024, 1440]) {
    await browser.setViewport(width, 900, false);
    assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= innerWidth`), true, `width ${width}: ${JSON.stringify(await browser.evalJs(`Array.from(document.querySelectorAll('*')).filter(e => e.getBoundingClientRect().right > innerWidth).map(e => [e.tagName,e.className.baseVal || e.className,e.getBoundingClientRect().right]).slice(0,20)`))}`);
  }
  await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-theme"]').click()`);
  assert.deepEqual(await browser.evalJs(`window.__metricsCsp`), []);
  assert.deepEqual(browser.pageErrors, []);
});

test('samples, task bars, project filters and node states', async () => {
  const db = mock.getState();
  db.projects = [{ repo: 'octo-org/example' }, { repo: 'octo-org/other' }];
  db.metrics = { operations: { done: 3, first_pass_checks_pct: 33.333, first_pass_checks_sample: 3, lead_time_sample: 3, median_lead_time_hours: 2.5 }, usage: {}, tasks: [{ repo: 'octo-org/example', number: 7, title: 'Tarefa', lead_time_hours: 2.5, breakdown: { agents_hours: 1, ci_hours: 0, owner_hours: 1.5, other_hours: 0 } }], nodes: [{name:'node-up',up:true},{name:'node-down',up:false},{name:'node-null',up:null},{name:'node-undef'}] };
  await browser.evalJs(`document.querySelector('[data-focus-key="metrics-refresh"]').click()`);
  await browser.waitFor(`document.querySelector('.metrics-task')`);
  const result = await browser.evalJs(`({text:document.querySelector('.metrics-screen').textContent, bars:document.querySelectorAll('.metrics-time-bar rect').length, nodes:Array.from(document.querySelectorAll('[aria-label="Máquinas (VPS)"] article')).map(x => x.textContent)})`);
  assert.match(result.text, /1 de 3 tarefas/);
  assert.match(result.text, /2 h 30 min/);
  assert.match(result.text, /#7 Tarefa/);
  assert.doesNotMatch(result.text, /primeira tarefa concluída/);
  assert.equal(result.bars, 2);
  assert.equal(result.nodes.length, 4);
  assert.match(result.nodes[0], /Online/);
  assert.match(result.nodes[1], /Fora do ar/);
  assert.match(result.nodes[2], /sem dados/);
  assert.match(result.nodes[3], /sem dados/);
});

test('former filter response cannot replace the current response', async () => {
  let releaseOld;
  let oldStarted;
  const oldReceived = new Promise((resolve) => { oldStarted = resolve; });
  const oldRelease = new Promise((resolve) => { releaseOld = resolve; });
  mock.setMetricsHandler(async (url) => {
    const days = url.searchParams.get('days');
    if (days === '7') {
      oldStarted();
      await oldRelease;
      return { operations: { done: 7 }, nodes: [] };
    }
    return { operations: { done: 90 }, nodes: [] };
  });
  try {
    await browser.evalJs(`(() => {
      const original = window.fetch;
      window.__metricsCompleted = [];
      window.fetch = (...args) => original(...args).then(response => {
        if (String(args[0]).includes('/api/v1/metrics?days=7')) {
          response.clone().text().then(() => setTimeout(() => window.__metricsCompleted.push('7'), 0));
        }
        return response;
      });
    })()`);
    await browser.evalJs(`document.querySelector('[data-focus-key="metrics-days-7"]').click()`);
    await oldReceived;
    await browser.evalJs(`document.querySelector('[data-focus-key="metrics-days-90"]').click()`);
    await browser.waitFor(`document.querySelector('.metrics-kpi .metrics-value')?.textContent === '90'`);
    releaseOld();
    await browser.waitFor(`window.__metricsCompleted.includes('7')`);
    assert.equal(await browser.evalJs(`document.querySelector('.metrics-kpi .metrics-value').textContent`), '90');
    assert.equal(await browser.evalJs(`window.__factoryState.metrics.appliedFilter.days`), 90);
  } finally {
    releaseOld();
    mock.setMetricsHandler(null);
  }
});

test('hostile names, null bars and open table survive a live update in both themes', async () => {
  const hostile = '<img src=x onerror=alert(1)>';
  const db = mock.getState();
  db.metrics = {
    operations: { done: 3, stage_hours: { backlog: null, ready: 2 } },
    usage: { runs: 1, total: 50, cached_pct: 98, by_agent: [{ cli: 'codex', model: hostile, total: null }] },
    tasks: [{ repo: hostile, number: 7, title: hostile, stage: 'ready' }],
    nodes: [{ name: hostile, up: false, cpu_pct: null }, { name: hostile, up: null }],
  };
  await browser.evalJs(`window.__factoryState.projects.data = { projects: [{ repo: ${JSON.stringify(hostile)} }] }`);
  await browser.evalJs(`document.querySelector('[data-focus-key="metrics-refresh"]').click()`);
  await browser.waitFor(`document.querySelector('.metrics-task')?.textContent.includes('<img')`);
  assert.equal(await browser.evalJs(`document.querySelectorAll('.metrics-screen img').length`), 0);
  assert.match(await browser.evalJs(`document.querySelector('.metrics-project').textContent`), /<img/);
  assert.equal(await browser.evalJs(`document.querySelector('[aria-label="Backlog: sem dados"] .metrics-fill')`), null);
  assert.equal(await browser.evalJs(`document.querySelector('[aria-label="Processador: sem dados"] .metrics-fill')`), null);
  assert.match(await browser.evalJs(`document.querySelector('[aria-label="Máquinas (VPS)"] article').textContent`), /Fora do ar/);
  assert.match(await browser.evalJs(`document.querySelectorAll('[aria-label="Máquinas (VPS)"] article')[1].textContent`), /sem dados/);
  assert.match(await browser.evalJs(`document.querySelector('.metrics-usage-total').textContent`), /98% em cache/);
  await browser.evalJs(`document.querySelector('.metrics-screen details').open = true`);
  db.metrics.operations.done = 17;
  await fetch(`${base}/__dev/trigger-sse`, { method: 'POST' });
  await browser.waitFor(`document.querySelector('.metrics-kpi .metrics-value')?.textContent === '17'`);
  assert.equal(await browser.evalJs(`document.querySelector('.metrics-screen details').open`), true);
  for (const theme of ['dark', 'light']) {
    if (await browser.evalJs(`document.documentElement.dataset.theme`) !== theme) {
      await browser.evalJs(`document.querySelector('[data-focus-key="sidebar-theme"]').click()`);
    }
    assert.equal(await browser.evalJs(`document.documentElement.dataset.theme`), theme);
    for (const width of [390, 768, 1024, 1440]) {
      await browser.setViewport(width, 900, false);
      assert.equal(await browser.evalJs(`document.documentElement.scrollWidth <= innerWidth`), true, `${theme} ${width}`);
    }
  }
  assert.deepEqual(await browser.evalJs(`window.__metricsCsp`), []);
  assert.deepEqual(browser.pageErrors, []);
});
