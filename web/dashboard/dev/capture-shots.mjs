#!/usr/bin/env node
// Captures real-browser screenshots at 390px, 768px, and 1440px in both dark and light themes.
// Saves images outside the repository to the given path or a temporary directory.

import os from 'node:os';
import path from 'node:path';
import { createMockServer } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

const OUT_DIR =
  process.argv[2] ||
  path.join(os.tmpdir(), 'aitown-dashboard-shots');

const VIEWPORTS = [
  { name: '390', width: 390, height: 844, mobile: true },
  { name: '768', width: 768, height: 1024, mobile: false },
  { name: '1440', width: 1440, height: 900, mobile: false },
];

const THEMES = ['dark', 'light'];

const ORCH_VIEWPORTS = [
  { name: '390', width: 390, height: 844, mobile: true },
  { name: '1024', width: 1024, height: 768, mobile: false },
  { name: '1440', width: 1440, height: 900, mobile: false },
];

const ORCH_VIEWS = [
  { name: 'plan-one-part', number: 501, title: 'Exportar extrato', ready: `document.querySelector('#plan-approval-heading') && document.querySelector('.part-detail')` },
  { name: 'plan-five-parts', number: 502, title: 'Relatório mensal com filtros', ready: `document.querySelectorAll('.part-node').length === 5 && document.querySelector('#lead-turns-heading')` },
  { name: 'plan-twenty-parts', number: 503, title: 'Relatório mensal em vinte', ready: `document.querySelectorAll('.part-node').length === 20 && document.querySelector('.part-runs')` },
  { name: 'part-failed', number: 504, title: 'Migrar o relatório', select: 'migracao', ready: `document.querySelectorAll('.part-node').length === 2`, afterWait: `document.querySelector('.part-node.is-selected[data-part-id="migracao"]') && document.querySelector('.run-card-failed')` },
  { name: 'part-conflict', number: 505, title: 'Unir o relatório', select: 'web', ready: `document.querySelectorAll('.part-node').length === 3`, afterWait: `document.querySelector('.part-node.is-selected[data-part-id="web"]') && document.querySelector('.run-card-live')` },
  { name: 'part-waiting', number: 506, title: 'Fechar o mês', select: 'calculo', ready: `document.querySelectorAll('.part-node').length === 3`, afterWait: `document.querySelector('.part-node.is-selected[data-part-id="calculo"]') && document.querySelector('.part-detail')` },
  { name: 'long-texts', number: 507, title: 'Reescrever o motor', ready: `document.querySelectorAll('.part-node').length === 2 && document.querySelector('.message-list')` },
  { name: 'conversation', number: 508, title: 'Conferir o cabeçalho', ready: `document.querySelector('#conversation-heading') && document.querySelector('.conversation-composer')` },
];

const VIEWS = [
  { name: 'overview', hash: '#overview', ready: `document.querySelector('#owner-turn-heading')` },
  { name: 'board', hash: '#board', ready: `document.querySelectorAll('.board-stage-pill').length === 8` },
  { name: 'detail', hash: '#item/octo-org/example/102', ready: `document.querySelector('#vs-heading')` },
  { name: 'agents', hash: '#agents', ready: `document.querySelector('.agent-card')` },
  { name: 'metrics', hash: '#metrics', ready: `document.querySelector('.hero-metric-num')` },
  { name: 'health', hash: '#health', ready: `document.querySelector('#health-repaired-heading')` },
];

const TRACE_VIEWS = [
  {
    name: 'problem-panel',
    hash: '#item/octo-org/example/401',
    ready: `document.querySelector('#problem-panel-heading') && document.querySelector('[data-run-id="run-401-1"] .run-details-summary')`,
  },
  {
    name: 'open-history',
    hash: '#item/octo-org/example/403',
    ready: `document.querySelector('[data-run-id="run-403-1"] .run-details-summary')`,
    after: `document.querySelector('[data-run-id="run-403-1"] .run-details-summary')?.click();`,
    afterWait: `document.querySelector('[data-step-key="run-403-1:3"] .step-toggle-btn')`,
    after2: `document.querySelector('[data-step-key="run-403-1:3"] .step-toggle-btn')?.click()`,
  },
  {
    name: 'quota-switch',
    hash: '#item/octo-org/example/402',
    ready: `document.querySelector('[data-run-id="run-402-1"] .run-details-summary')`,
    after: `document.querySelector('[data-run-id="run-402-1"] .run-details-summary')?.click()`,
    afterWait: `document.querySelector('.step-row-switch')`,
  },
  {
    name: 'live-run',
    hash: '#item/octo-org/example/405',
    ready: `document.querySelector('[data-run-id="run-405-1"] .run-activity-line')`,
  },
  {
    name: 'reviewer-summary',
    hash: '#item/octo-org/example/408',
    ready: `document.querySelector('[data-run-id="run-408-1"] .run-review-line')`,
  },
];

async function setScenario(baseUrl, scenario) {
  await fetch(`${baseUrl}/__dev/scenario`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ scenario }),
  });
}

async function main() {
  const mode = process.argv[3] || 'all';
  const mock = createMockServer({ scenario: 'default', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  const { port } = mock.server.address();
  const baseUrl = `http://127.0.0.1:${port}`;
  const browser = await launchBrowser();

  try {
    await browser.goto(`${baseUrl}/#overview`);
    await browser.waitFor(`document.querySelector('#login-password')`);
    await browser.evalJs(`
      document.querySelector('#login-password').value = 'factory-dev';
      document.querySelector('form button[type="submit"]').click();
    `);
    await browser.waitFor(`document.querySelector('#owner-turn-heading')`);

    if (mode === 'all') {
      for (const theme of THEMES) {
        await browser.evalJs(`
          localStorage.setItem('factory_dashboard_theme', '${theme}');
          document.documentElement.setAttribute('data-theme', '${theme}');
        `);
        for (const vp of VIEWPORTS) {
          await browser.setViewport(vp.width, vp.height, vp.mobile);
          for (const v of VIEWS) {
            await browser.evalJs(`window.location.hash = '${v.hash}'`);
            await browser.waitFor(v.ready);
            await new Promise((r) => setTimeout(r, 150));
            await browser.screenshot(path.join(OUT_DIR, `${v.name}-${vp.name}-${theme}.png`), true);
          }
        }
      }
    }

    if (mode === 'final') {
      await browser.evalJs(`
        localStorage.setItem('factory_dashboard_theme', 'dark');
        document.documentElement.setAttribute('data-theme', 'dark');
      `);
      for (const vp of [VIEWPORTS[2], VIEWPORTS[0]]) {
        await browser.setViewport(vp.width, vp.height, vp.mobile);

        // 1. pull-request item (#53, closed)
        await browser.evalJs(`window.location.hash = '#item/octo-org/billing-api/53'`);
        await browser.waitFor(`document.querySelector('.awaiting-merge-note') && document.querySelectorAll('.step').length === 7`);
        await new Promise((r) => setTimeout(r, 180));
        await browser.screenshot(path.join(OUT_DIR, `pull-request-${vp.name}-dark.png`), true);

        // 2. same item with details open showing neutral warning and cache tokens
        await browser.evalJs(`document.querySelector('[data-run-id="run-53-1"] .run-details-summary').click()`);
        await browser.waitFor(`document.querySelector('.run-warning-note') && document.querySelector('.step-timeline')`);
        await new Promise((r) => setTimeout(r, 180));
        await browser.screenshot(path.join(OUT_DIR, `details-warning-cache-${vp.name}-dark.png`), true);

        // 3. board with pending card (#101 delayed move)
        await setScenario(baseUrl, 'default');
        await browser.evalJs(`window.location.hash = '#board'`);
        await browser.waitFor(`document.querySelector('[data-stage="refining"]')`);
        await browser.evalJs(`document.querySelector('[data-stage="refining"]').click()`);
        await browser.waitFor(`document.querySelector('.board-card[data-number="101"]')`);
        await new Promise((r) => setTimeout(r, 350));
        await fetch(`${baseUrl}/__dev/action-control`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ delayMs: 1200 }),
        });
        await browser.evalJs(`
          const card = document.querySelector('.board-card[data-number="101"]');
          const target = document.querySelector('[data-stage="ready"]');
          card.dispatchEvent(new DragEvent('dragstart', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() }));
          target.dispatchEvent(new DragEvent('drop', { bubbles: true, cancelable: true, dataTransfer: new DataTransfer() }));
        `);
        await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"] .ta-dialog-title')`);
        await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);
        await browser.waitFor(`document.querySelector('.board-card[data-number="101"].is-pending')`, 1000);
        await new Promise((r) => setTimeout(r, 150));
        await browser.screenshot(path.join(OUT_DIR, `board-pending-${vp.name}-dark.png`), true);
        await fetch(`${baseUrl}/__dev/action-control`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: JSON.stringify({ reset: true }),
        });
        await browser.waitFor(`!document.querySelector('.board-card.is-pending')`, 4000);
      }
      console.log(`Captured screenshots in ${OUT_DIR}`);
      return;
    }

    if (mode === 'pull-request') {
      for (const theme of THEMES) {
        await browser.evalJs(`
          localStorage.setItem('factory_dashboard_theme', '${theme}');
          document.documentElement.setAttribute('data-theme', '${theme}');
        `);
        for (const vp of [VIEWPORTS[0], VIEWPORTS[2]]) {
          await browser.setViewport(vp.width, vp.height, vp.mobile);
          await browser.evalJs(`window.location.hash = '#item/octo-org/billing-api/53'`);
          await browser.waitFor(`document.querySelector('#detail-title') && document.querySelectorAll('.step').length === 7`);
          await new Promise((r) => setTimeout(r, 180));
          await browser.screenshot(path.join(OUT_DIR, `pull-request-${vp.name}-${theme}.png`), true);
        }
      }
      console.log(`Captured screenshots in ${OUT_DIR}`);
      return;
    }

    if (mode === 'orchestration') {
      await setScenario(baseUrl, 'orchestration');
      for (const theme of THEMES) {
        await browser.evalJs(`
          localStorage.setItem('factory_dashboard_theme', '${theme}');
          document.documentElement.setAttribute('data-theme', '${theme}');
        `);
        for (const vp of ORCH_VIEWPORTS) {
          await browser.setViewport(vp.width, vp.height, vp.mobile);
          for (const v of ORCH_VIEWS) {
            if (theme === 'light' && ![501, 502, 503, 504, 505, 506, 507, 508].includes(v.number)) continue;
            await browser.evalJs(`window.location.hash = '#item/octo-org/example/${v.number}'`);
            await browser.waitFor(`document.querySelector('#detail-title')?.textContent.includes(${JSON.stringify(v.title)})`);
            await browser.waitFor(v.ready);
            if (v.select) {
              await browser.evalJs(`document.querySelector('[data-part-id="${v.select}"]')?.click()`);
              await browser.waitFor(v.afterWait || `document.querySelector('.part-node.is-selected[data-part-id="${v.select}"]')`);
            }
            await new Promise((r) => setTimeout(r, 180));
            await browser.screenshot(path.join(OUT_DIR, `${v.name}-${vp.name}-${theme}.png`), true);
          }
        }
      }
      console.log(`Captured screenshots in ${OUT_DIR}`);
      return;
    }

    // Trace views: desktop (1440) and phone (390), light and dark
    await setScenario(baseUrl, 'traces');
    for (const theme of THEMES) {
      await browser.evalJs(`
        localStorage.setItem('factory_dashboard_theme', '${theme}');
        document.documentElement.setAttribute('data-theme', '${theme}');
      `);
      for (const vp of [VIEWPORTS[0], VIEWPORTS[2]]) {
        await browser.setViewport(vp.width, vp.height, vp.mobile);
        for (const v of TRACE_VIEWS) {
          await browser.evalJs(`window.location.hash = '${v.hash}'`);
          await browser.waitFor(v.ready);
          if (v.after) {
            await browser.evalJs(v.after);
          }
          if (v.afterWait) {
            await browser.waitFor(v.afterWait);
          }
          if (v.after2) {
            await browser.evalJs(v.after2);
          }
          await new Promise((r) => setTimeout(r, 180));
          await browser.screenshot(path.join(OUT_DIR, `${v.name}-${vp.name}-${theme}.png`), true);
        }
      }
    }

    console.log(`Captured screenshots in ${OUT_DIR}`);
  } finally {
    await browser.close();
    await mock.close();
  }
}

main().catch((err) => {
  console.error(err);
  process.exit(1);
});
