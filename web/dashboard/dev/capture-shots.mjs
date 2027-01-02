#!/usr/bin/env node
// Takes a screenshot of each screen with the mock data, at 390, 768 and 1440 px and in both themes.
// Usage: node dev/capture-shots.mjs [directory] [name of one screen]

import os from 'node:os';
import path from 'node:path';
import { createMockServer } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

const OUT_DIR = process.argv[2] || path.join(os.tmpdir(), 'aitown-dashboard-shots');
const ONLY = process.argv[3] || '';

const WIDTHS = [
  { width: 390, height: 844 },
  { width: 768, height: 1024 },
  { width: 1440, height: 900 },
];

const SCREENS = [
  { name: 'home', hash: '#overview', ready: '#owner-turn-heading' },
  { name: 'board', hash: '#board', ready: '.board-stage-pill' },
  { name: 'metrics', hash: '#metrics', ready: '.metrics-gauge' },
  { name: 'health', hash: '#health', ready: '#health-repaired-heading' },
  { name: 'projects', hash: '#projects', ready: '.project-card' },
  { name: 'agents', scenario: 'runtime', hash: '#agents', ready: '.agents-team' },
  { name: 'runs', scenario: 'traces', hash: '#item/octo-org/example/403/runs', ready: '.run-card' },
  { name: 'task', scenario: 'task', hash: '#item/octo-org/example/601', ready: '#vs-heading' },
  { name: 'team', scenario: 'task', hash: '#item/octo-org/example/606/team', ready: '#team-approval-heading' },
];

const mock = createMockServer({ scenario: 'default', autoAuth: true });
await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
const baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
const browser = await launchBrowser();

try {
  await browser.goto(`${baseUrl}/#overview`);
  for (const screen of SCREENS.filter((item) => !ONLY || item.name === ONLY)) {
    await fetch(`${baseUrl}/__dev/scenario`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ scenario: screen.scenario || 'default' }),
    });
    for (const theme of ['dark', 'light']) {
      await browser.evalJs(`localStorage.setItem('factory_dashboard_theme', '${theme}')`);
      // The query makes a real navigation, so each screen starts with its own data.
      await browser.goto(`${baseUrl}/?shot=${screen.name}-${theme}${screen.hash}`);
      await browser.waitFor(`document.querySelector('${screen.ready}')`);
      for (const { width, height } of WIDTHS) {
        await browser.setViewport(width, height, false);
        await new Promise((resolve) => setTimeout(resolve, 200));
        await browser.screenshot(path.join(OUT_DIR, `${screen.name}-${width}-${theme}.png`), false);
      }
    }
  }
  console.log(OUT_DIR);
} finally {
  await browser.close();
  await new Promise((resolve) => mock.server.close(resolve));
}
