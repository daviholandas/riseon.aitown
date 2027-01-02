#!/usr/bin/env node
// Real-browser E2E tests for the Projetos page (issue #118) using headless Chrome via CDP.

import test from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import fs from 'node:fs';
import { createMockServer } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

const SHOT_DIR = process.env.PROJECTS_SHOT_DIR || '';

let mock;
let browser;
let baseUrl;

async function shot(name) {
  if (!SHOT_DIR) return;
  fs.mkdirSync(SHOT_DIR, { recursive: true });
  await browser.screenshot(path.join(SHOT_DIR, name), true);
}

test.before(async () => {
  mock = createMockServer({ scenario: 'default', autoAuth: true });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  const addr = mock.server.address();
  baseUrl = `http://127.0.0.1:${addr.port}`;
  browser = await launchBrowser();
  await browser.setViewport(1280, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('1. Navigate to Projetos, verify strict CSP and installation link', async () => {
  await browser.goto(`${baseUrl}/#projects`);
  await browser.waitFor(`document.querySelector('#connected-projects-heading')`);
  await shot('projects-desktop-list.png');
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-prepare"]').click()`);
  await browser.waitFor(`document.querySelector('.available-repo-list')`);

  await browser.evalJs(`
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__cspViolations.push(e.violatedDirective + ':' + e.blockedURI);
    });
  `);

  const installHref = await browser.evalJs(
    `document.querySelector('.project-install-link')?.getAttribute('href')`,
  );
  assert.equal(installHref, 'https://github.com/organizations/octo-org/settings/installations/4242');

  const connectedCount = await browser.evalJs(`document.querySelectorAll('.project-card').length`);
  assert.equal(connectedCount, 2);

  const cspViolations = await browser.evalJs(`window.__cspViolations`);
  assert.deepEqual(cspViolations, []);
});

test('2. Unverified branch rules are NEVER shown as OK and block connect', async () => {
  await browser.evalJs(`
    document.querySelector('[data-focus-key="avail-check-octo-org/unverified-rules"]').click();
  `);
  await browser.waitFor(`document.querySelector('.readiness-unverified')`);

  const badgeText = await browser.evalJs(
    `document.querySelector('.readiness-unverified .readiness-row-head > .af-chip')?.textContent.trim()`,
  );
  assert.equal(badgeText, 'Não foi possível verificar');

  const connectDisabled = await browser.evalJs(
    `document.querySelector('[data-focus-key="project-connect-confirm"]')?.disabled`,
  );
  assert.equal(connectDisabled, true);

  await shot('projects-desktop-unverified.png');
});

test('3. Missing labels -> confirm dialog -> create labels -> connect project', async () => {
  await browser.evalJs(`
    document.querySelector('[data-focus-key="avail-check-octo-org/new-service"]').click();
  `);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-create-labels"]')`);

  // Connect must still be disabled before labels are created.
  assert.equal(
    await browser.evalJs(`document.querySelector('[data-focus-key="project-connect-confirm"]')?.disabled`),
    true,
  );

  // Open confirmation dialog listing exact missing labels.
  await browser.evalJs(`document.querySelector('[data-focus-key="project-create-labels"]').click()`);
  await browser.waitFor(`document.querySelectorAll('dialog.ta-dialog[open]').length === 2`);
  const previewLabels = await browser.evalJs(
    `Array.from(document.querySelectorAll('.project-labels-preview li')).map((n) => n.textContent.trim())`,
  );
  assert.deepEqual(previewLabels, ['stage:pull-request', 'sensitive']);

  // Confirm creation.
  await browser.evalJs(`document.querySelector('[data-focus-key="project-create-confirm"]').click()`);
  await browser.waitFor(`!document.querySelector('[data-focus-key="project-create-labels"]')`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-connect-confirm"]')?.disabled === false`);

  await shot('projects-desktop-ready.png');

  // Connect without restart.
  await browser.evalJs(`document.querySelector('[data-focus-key="project-connect-confirm"]').click()`);
  await browser.waitFor(`document.querySelectorAll('.project-card').length === 3`);
});

test('4. Pause, resume, and disconnect with confirmation', async () => {
  // Pause octo-org/new-service
  await browser.evalJs(`document.querySelector('[data-focus-key="project-pause-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="project-pause-confirm"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-resume-octo-org/new-service"]')`);

  // Resume
  await browser.evalJs(`document.querySelector('[data-focus-key="project-resume-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-pause-octo-org/new-service"]')`);

  // Disconnect with confirmation
  await browser.evalJs(`document.querySelector('[data-focus-key="project-more-octo-org/new-service"]').click()`);
  await browser.evalJs(`document.querySelector('[data-focus-key="project-disconnect-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="project-disconnect-confirm"]').click()`);
  await browser.waitFor(`document.querySelectorAll('.project-card').length === 2`);
});

test('4b. Paused project shows "Projeto pausado" on board card and item detail', async () => {
  await browser.evalJs(`document.querySelector('[data-focus-key="project-pause-octo-org/example"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="project-pause-confirm"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-resume-octo-org/example"]')`);

  // Check board card paused status
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.board-card[data-repo="octo-org/example"]')`);
  const cardText = await browser.evalJs(`document.querySelector('.board-card[data-repo="octo-org/example"]').innerText`);
  assert.match(cardText, /Aguardando retomada do projeto/);

  // Open item detail and check paused notice
  await browser.evalJs(`document.querySelector('.board-card[data-repo="octo-org/example"] .board-card-title').click()`);
  await browser.waitFor(`document.querySelector('#main-content .owner-note-alert')`);
  const detailText = await browser.evalJs(`document.querySelector('#main-content').innerText`);
  assert.match(detailText, /Projeto pausado/);

  // Resume back so phone layout test starts clean
  await browser.evalJs(`window.location.hash = '#projects'`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-resume-octo-org/example"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="project-resume-octo-org/example"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-pause-octo-org/example"]')`);
});

test('5. Phone width layout has no horizontal overflow', async () => {
  await browser.setViewport(390, 844, true);
  await shot('projects-mobile.png');
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-prepare"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="avail-check-octo-org/new-service"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="avail-check-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('#project-readiness-panel')`);
  await browser.waitFor(`document.querySelector('.readiness-list')`);

  const overflow = await browser.evalJs(`document.documentElement.scrollWidth - document.documentElement.clientWidth`);
  assert.ok(overflow <= 2, `unexpected horizontal overflow on phone width: ${overflow}px`);

  await shot('projects-mobile-readiness.png');

  assert.deepEqual(browser.pageErrors, []);
});

test('6. Draft survives live updates and navigation, and hostile repository text stays text', async () => {
  await browser.evalJs(`document.querySelector('[data-focus-key="avail-check-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-connect-confirm"]')`);
  await browser.evalJs(`(() => {
    const detail = document.querySelector('.projects-options'); detail.open = true;
    const input = detail.querySelector('input');
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set;
    setter.call(input, 'rascunho persistente'); input.dispatchEvent(new Event('input', { bubbles: true })); input.focus();
  })()`);
  await fetch(`${baseUrl}/__dev/trigger-sse`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
  await new Promise((resolve) => setTimeout(resolve, 300));
  assert.equal(await browser.evalJs(`document.querySelector('.projects-options input').value`), 'rascunho persistente');
  assert.equal(await browser.evalJs(`document.activeElement === document.querySelector('.projects-options input')`), true);
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.board-card')`);
  await browser.evalJs(`window.location.hash = '#projects'`);
  await browser.waitFor(`document.querySelector('[data-focus-key="projects-prepare"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-prepare"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="avail-check-octo-org/new-service"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="avail-check-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('.projects-options input')`);
  assert.equal(await browser.evalJs(`document.querySelector('.projects-options input').value`), 'rascunho persistente');
  await browser.evalJs(`document.querySelector('dialog.ta-dialog .ta-dialog-close').click()`);

  const hostile = '<img src=x onerror=alert(1)>';
  await fetch(`${baseUrl}/__dev/projects-control`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({
    project: { repo: hostile, paused: false, active_runs: 0 },
    repository: { repo: hostile, description: '<script>window.__hostile = true</script>', private: true },
  }) });
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.board-card')`);
  await browser.evalJs(`window.location.hash = '#projects'`);
  await browser.waitFor(`Array.from(document.querySelectorAll('.projects-name')).some(n => n.textContent.includes('<img'))`);
  assert.equal(await browser.evalJs(`document.querySelector('.project-card img')`), null);
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-prepare"]').click()`);
  await browser.waitFor(`document.querySelector('.available-repo-list')`);
  assert.equal(await browser.evalJs(`document.querySelector('.available-repo-list script')`), null);
  assert.equal(await browser.evalJs(`window.__hostile === true`), false);
});

test('7. Layout fits at 390, 768, 1024 and 1440 in both themes', async () => {
  for (const theme of ['dark', 'light']) {
    await browser.evalJs(`localStorage.setItem('factory_dashboard_theme', '${theme}')`);
    await browser.goto('about:blank');
    await browser.goto(`${baseUrl}/#projects`);
    await browser.waitFor(`document.querySelector('[data-focus-key="projects-prepare"]')`);
    for (const width of [390, 768, 1024, 1440]) {
      await browser.setViewport(width, 900, width === 390);
      assert.ok(await browser.evalJs(`document.documentElement.scrollWidth - document.documentElement.clientWidth`) <= 2, `${theme} ${width}`);
      await browser.evalJs(`document.querySelector('[data-focus-key="projects-prepare"]').click()`);
      await browser.waitFor(`document.querySelector('.available-repo-list')`);
      assert.ok(await browser.evalJs(`document.documentElement.scrollWidth - document.documentElement.clientWidth`) <= 2, `${theme} ${width} dialog`);
      await browser.evalJs(`document.querySelector('dialog.ta-dialog .ta-dialog-close').click()`);
    }
  }
  assert.deepEqual(browser.pageErrors, []);
});
