#!/usr/bin/env node
// Real-browser E2E tests for the repository preparation wizard (issue #120).

import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { createMockServer } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

const SHOT_DIR = process.env.PREPARE_SHOT_DIR || '';

let mock;
let browser;
let baseUrl;

async function shot(name) {
  if (!SHOT_DIR) return;
  fs.mkdirSync(SHOT_DIR, { recursive: true });
  await browser.screenshot(path.join(SHOT_DIR, name), true);
}

async function postDev(pathname, body) {
  const res = await fetch(`${baseUrl}${pathname}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });
  assert.equal(res.ok, true);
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

test('1. Start preparation, verify numbered stepper and strict CSP', async () => {
  await browser.goto(`${baseUrl}/#projects`);
  await browser.waitFor(`document.querySelector('[data-focus-key="avail-prepare-octo-org/new-service"]')`);

  await browser.evalJs(`
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__cspViolations.push(e.violatedDirective + ':' + e.blockedURI);
    });
  `);

  await browser.evalJs(`document.querySelector('[data-focus-key="avail-prepare-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('#project-prepare-panel')`);
  await browser.waitFor(`document.querySelector('.prepare-stepper .prepare-step-current')`);

  const stepsCount = await browser.evalJs(`document.querySelectorAll('.prepare-stepper .prepare-step').length`);
  assert.equal(stepsCount, 5);
  await shot('prepare-01-diagnosing.png');

  const cspViolations = await browser.evalJs(`window.__cspViolations`);
  assert.deepEqual(cspViolations, []);
});

test('2. Unsupported stack shows clear pt-BR explanation and inventory hint', async () => {
  await postDev('/__dev/prepare-control', { advanceRepo: 'octo-org/new-service', state: 'unsupported' });
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-refresh-diag"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-retry"]')`);

  const text = await browser.evalJs(`document.querySelector('#project-prepare-panel').innerText`);
  assert.match(text, /Stack ainda não suportada/);
  assert.match(text, /bright_sandbox_tools/);
  await shot('prepare-02-unsupported.png');
});

test('3. Choices step, conflict resolution, full diff preview, and workflows permission warning', async () => {
  await postDev('/__dev/prepare-control', { advanceRepo: 'octo-org/new-service', state: 'choices' });
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-refresh"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-preview"]')`);

  const noticeText = await browser.evalJs(`document.querySelector('#project-prepare-panel').innerText`);
  assert.match(noticeText, /sandbox \(sem Docker\) e no CI/);
  assert.equal(await browser.evalJs(`document.querySelector('#prepare-cmd-build').value`), 'go build ./...');
  assert.match(await browser.evalJs(`document.querySelector('#prepare-sensitive').value`), /mise\.toml/);

  // Preview shows conflict for CODEOWNERS and blocks opening PR until resolved.
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-preview"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-res-.github/CODEOWNERS-merge"]')`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="prep-open-pr"]').disabled`), true);
  await shot('prepare-03-conflict-diff.png');

  // Resolve conflict by choosing Merge -> enables Open PR.
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-res-.github/CODEOWNERS-merge"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-open-pr"]')?.disabled === false`);
  await shot('prepare-04-ready-diff.png');

  // Missing workflows permission shows explicit pt-BR error and GitHub App settings link.
  await postDev('/__dev/prepare-control', { missingWorkflows: true });
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-open-pr"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"][open]')`);
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);
  await browser.waitFor(`document.querySelector('#project-prepare-panel').innerText.includes('Workflows (Read and write)')`);
  await shot('prepare-05-workflows-permission.png');
});

test('4. Open PR -> merge check -> branch rules guide -> phone width has no overflow', async () => {
  await postDev('/__dev/prepare-control', { missingWorkflows: false, advanceRepo: 'octo-org/new-service', state: 'choices' });
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-refresh"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-open-pr"]')?.disabled === false`);

  await browser.evalJs(`document.querySelector('[data-focus-key="prep-open-pr"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"][open]')`);
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-check-merge"]')`);
  await shot('prepare-06-pr-open.png');

  // Check merge -> shows merged step with branch rules guide and create labels button.
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-check-merge"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-create-labels"]')`);
  await shot('prepare-07-merged-guide.png');

  // Phone width layout must have no horizontal overflow.
  await browser.setViewport(390, 844, true);
  await new Promise((r) => setTimeout(r, 150));
  const overflow = await browser.evalJs(`document.documentElement.scrollWidth - document.documentElement.clientWidth`);
  assert.ok(overflow <= 2, `unexpected horizontal overflow on phone width: ${overflow}px`);
  await shot('prepare-08-mobile.png');

  assert.deepEqual(browser.pageErrors, []);
});
