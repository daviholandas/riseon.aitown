#!/usr/bin/env node
// Real-browser E2E tests for the Projetos page (issue #118) using headless Chrome via CDP.

import test from 'node:test';
import assert from 'node:assert/strict';
import path from 'node:path';
import { createMockServer } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

const SHOT_DIR = process.env.PROJECTS_SHOT_DIR || '';

let mock;
let browser;
let baseUrl;

async function shot(name) {
  if (!SHOT_DIR) return;
  await browser.screenshot(path.join(SHOT_DIR, name), true);
}

test.before(async () => {
  mock = createMockServer({ scenario: 'default', autoAuth: true });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  const addr = mock.server.address();
  baseUrl = `http://127.0.0.1:${addr.port}`;
  browser = await launchBrowser();
  await browser.setViewport(1440, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('1. Navigate to Projetos, verify strict CSP and installation link', async () => {
  await browser.goto(`${baseUrl}/#projects`);
  await browser.waitFor(`document.querySelector('#connected-projects-heading')`);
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

  await shot('projects-desktop-list.png');

  const cspViolations = await browser.evalJs(`window.__cspViolations`);
  assert.deepEqual(cspViolations, []);
});

test('2. Unverified branch rules are NEVER shown as OK and block connect', async () => {
  await browser.evalJs(`
    document.querySelector('[data-focus-key="avail-check-octo-org/unverified-rules"]').click();
  `);
  await browser.waitFor(`document.querySelector('.readiness-unverified')`);

  const badgeText = await browser.evalJs(
    `document.querySelector('.readiness-unverified .readiness-row-head > .badge')?.textContent.trim()`,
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
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"][open]')`);
  const previewLabels = await browser.evalJs(
    `Array.from(document.querySelectorAll('.project-labels-preview li')).map((n) => n.textContent.trim())`,
  );
  assert.deepEqual(previewLabels, ['stage:pull-request', 'sensitive']);

  // Confirm creation.
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);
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
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"][open]')`);
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-resume-octo-org/new-service"]')`);

  // Resume
  await browser.evalJs(`document.querySelector('[data-focus-key="project-resume-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="project-pause-octo-org/new-service"]')`);

  // Disconnect with confirmation
  await browser.evalJs(`document.querySelector('[data-focus-key="project-disconnect-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"][open]')`);
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);
  await browser.waitFor(`document.querySelectorAll('.project-card').length === 2`);
});

test('4b. Paused project shows "Projeto pausado" on board card and item detail', async () => {
  await browser.evalJs(`document.querySelector('[data-focus-key="project-pause-octo-org/example"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"][open]')`);
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);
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
  await browser.evalJs(`document.querySelector('[data-focus-key="avail-check-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('#project-readiness-panel')`);
  await browser.waitFor(`document.querySelector('.readiness-list')`);

  const overflow = await browser.evalJs(`document.documentElement.scrollWidth - document.documentElement.clientWidth`);
  assert.ok(overflow <= 2, `unexpected horizontal overflow on phone width: ${overflow}px`);

  await shot('projects-mobile.png');

  assert.deepEqual(browser.pageErrors, []);
});
