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

const VIEWS = [
  { name: 'overview', hash: '#overview', ready: `document.querySelector('#owner-turn-heading')` },
  { name: 'board', hash: '#board', ready: `document.querySelectorAll('.kanban-col').length === 7` },
  { name: 'detail', hash: '#item/octo-org/example/102', ready: `document.querySelector('#vs-heading')` },
  { name: 'agents', hash: '#agents', ready: `document.querySelector('.agent-card')` },
  { name: 'metrics', hash: '#metrics', ready: `document.querySelector('.hero-metric-num')` },
];

async function main() {
  const mock = createMockServer({ scenario: 'default', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  const { port } = mock.server.address();
  const baseUrl = `http://127.0.0.1:${port}`;
  const browser = await launchBrowser();

  try {
    // 1. Capture Login screen in dark & light at 390 and 1440
    await browser.goto(`${baseUrl}/#overview`);
    await browser.waitFor(`document.querySelector('#login-password')`);
    for (const theme of THEMES) {
      await browser.evalJs(`document.documentElement.setAttribute('data-theme', '${theme}')`);
      for (const vp of [VIEWPORTS[0], VIEWPORTS[2]]) {
        await browser.setViewport(vp.width, vp.height, vp.mobile);
        await new Promise((r) => setTimeout(r, 120));
        await browser.screenshot(path.join(OUT_DIR, `login-${vp.name}-${theme}.png`), false);
      }
    }

    // 2. Log in
    await browser.evalJs(`
      document.querySelector('#login-password').value = 'factory-dev';
      document.querySelector('form button[type="submit"]').click();
    `);
    await browser.waitFor(`document.querySelector('#owner-turn-heading')`);

    // 3. Capture all main views across 390, 768, 1440 in dark & light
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
          const shotPath = path.join(OUT_DIR, `${v.name}-${vp.name}-${theme}.png`);
          await browser.screenshot(shotPath, true);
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
