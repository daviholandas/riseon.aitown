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
  for (const width of [390, 1280]) {
    await browser.setViewport(width, 900, width === 390);
    await browser.screenshot(path.join(SHOT_DIR, name.replace('.png', `-${width}.png`)), true);
  }
  await browser.setViewport(1280, 900, false);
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
  await browser.setViewport(1280, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('1. Start preparation, verify numbered stepper and strict CSP', async () => {
  await browser.goto(`${baseUrl}/#projects`);
  await browser.waitFor(`document.querySelector('[data-focus-key="projects-prepare"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-prepare"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="avail-prepare-octo-org/new-service"]')`);

  await browser.evalJs(`
    window.__cspViolations = [];
    document.addEventListener('securitypolicyviolation', (e) => {
      window.__cspViolations.push(e.violatedDirective + ':' + e.blockedURI);
    });
  `);

  await browser.evalJs(`document.querySelector('[data-focus-key="avail-prepare-octo-org/new-service"]').click()`);
  await browser.waitFor(`document.querySelector('.preparation-card')`);
  await browser.waitFor(`document.querySelector('.prepare-stepper .prepare-step-current')`);

  const stepsCount = await browser.evalJs(`document.querySelectorAll('.prepare-stepper .prepare-step').length`);
  assert.equal(stepsCount, 5);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="prep-step-2"]').disabled`), true);
  assert.equal(await browser.evalJs(`document.activeElement === document.querySelector('.preparation-card')`), true);
  await shot('prepare-01-diagnosing.png');

  const cspViolations = await browser.evalJs(`window.__cspViolations`);
  assert.deepEqual(cspViolations, []);
});

test('2. Unsupported stack shows clear pt-BR explanation and inventory hint', async () => {
  await postDev('/__dev/prepare-control', { advanceRepo: 'octo-org/new-service', state: 'unsupported' });
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-refresh-diag"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-retry"]')`);

  const text = await browser.evalJs(`document.querySelector('.preparation-card').innerText`);
  assert.match(text, /Stack ainda não suportada/);
  assert.match(text, /bright_sandbox_tools/);
  await shot('prepare-02-unsupported.png');
});

test('3. Choices step, conflict resolution, full diff preview, and workflows permission warning', async () => {
  await postDev('/__dev/prepare-control', { advanceRepo: 'octo-org/new-service', state: 'choices' });
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-refresh"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-preview"]')`);

  await browser.evalJs(`document.querySelector('[data-focus-key="prep-step-1"]').click()`);
  assert.match(await browser.evalJs(`document.querySelector('.preparation-card').innerText`), /Resumo do diagnóstico/);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="prep-step-3"]').disabled`), true);
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-step-2"]').click()`);
  await browser.evalJs(`(() => {
    const input = document.querySelector('#prepare-cmd-lint');
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value').set.call(input, 'lint preservado');
    input.dispatchEvent(new Event('input', { bubbles: true })); input.focus();
  })()`);
  await postDev('/__dev/trigger-sse', {});
  await new Promise((resolve) => setTimeout(resolve, 300));
  assert.equal(await browser.evalJs(`document.querySelector('#prepare-cmd-lint').value`), 'lint preservado');
  assert.equal(await browser.evalJs(`document.activeElement === document.querySelector('#prepare-cmd-lint')`), true);
  await browser.evalJs(`window.location.hash = '#board'`);
  await browser.waitFor(`document.querySelector('.board-card')`);
  await browser.evalJs(`window.location.hash = '#projects'`);
  await browser.waitFor(`document.querySelector('#prepare-cmd-lint')`);
  assert.equal(await browser.evalJs(`document.querySelector('#prepare-cmd-lint').value`), 'lint preservado');
  const noticeText = await browser.evalJs(`document.querySelector('.preparation-card').innerText`);
  assert.match(noticeText, /sandbox \(sem Docker\) e no CI/);
  assert.equal(await browser.evalJs(`document.querySelector('#prepare-cmd-build').value`), 'go build ./...');
  assert.match(await browser.evalJs(`document.querySelector('#prepare-sensitive').value`), /mise\.toml/);

  // Preview shows conflict for CODEOWNERS and blocks opening PR until resolved.
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-preview"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-res-.github/CODEOWNERS-merge"]')`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-focus-key="prep-open-pr"]')`), null);
  assert.ok(await browser.evalJs(`Boolean(document.querySelector('[data-focus-key="prep-preview"]'))`));
  await shot('prepare-03-conflict-diff.png');

  // Resolve conflict by choosing Merge -> enables Open PR.
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-res-.github/CODEOWNERS-merge"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-open-pr"]')?.disabled === false`);
  await shot('prepare-04-ready-diff.png');

  // Missing workflows permission shows explicit pt-BR error and GitHub App settings link.
  await postDev('/__dev/prepare-control', { missingWorkflows: true });
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-open-pr"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-open-confirm"]').click()`);
  await browser.waitFor(`document.querySelector('.preparation-card').innerText.includes('Workflows (Read and write)')`);
  await shot('prepare-05-workflows-permission.png');
});

test('4. Open PR -> merge check -> branch rules guide -> phone width has no overflow', async () => {
  await postDev('/__dev/prepare-control', { missingWorkflows: false, advanceRepo: 'octo-org/new-service', state: 'choices' });
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-refresh"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-open-pr"]')?.disabled === false`);

  await browser.evalJs(`document.querySelector('[data-focus-key="prep-open-pr"]').click()`);
  await browser.waitFor(`document.querySelector('dialog.ta-dialog[open]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-open-confirm"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-check-merge"]')`);
  await shot('prepare-06-pr-open.png');

  // Check merge -> shows merged step with branch rules guide and create labels button.
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-check-merge"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-create-labels"]')`);
  await shot('prepare-07-merged-guide.png');

  // Create labels and connect, preserving the post-merge checks.
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-create-labels"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-labels-confirm"]')`);
  assert.deepEqual(await browser.evalJs(`Array.from(document.querySelectorAll('.project-labels-preview li')).map(n => n.textContent.trim())`), ['stage:pull-request', 'sensitive']);
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-labels-confirm"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-connect"]')?.disabled === false`);
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-connect"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-board"]')`);
  await shot('prepare-09-connected.png');
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/#projects`);
  await browser.waitFor(`document.querySelector('[data-focus-key="projects-prepare"]')`);
  assert.equal(await browser.evalJs(`document.querySelector('[data-prepare-repo="octo-org/new-service"]')`), null);

  // Phone width layout must have no horizontal overflow.
  await browser.setViewport(390, 844, true);
  await new Promise((r) => setTimeout(r, 150));
  const overflow = await browser.evalJs(`document.documentElement.scrollWidth - document.documentElement.clientWidth`);
  assert.ok(overflow <= 2, `unexpected horizontal overflow on phone width: ${overflow}px`);
  await shot('prepare-08-mobile.png');

  assert.deepEqual(browser.pageErrors, []);
});


test('5. Hostile diagnosis is rendered as text and cancellation requires confirmation', async () => {
  await browser.evalJs(`document.querySelector('[data-focus-key="projects-prepare"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="avail-prepare-octo-org/unverified-rules"]')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="avail-prepare-octo-org/unverified-rules"]').click()`);
  await browser.waitFor(`document.querySelector('[data-prepare-repo="octo-org/unverified-rules"]')`);
  await postDev('/__dev/prepare-control', { advanceRepo: 'octo-org/unverified-rules', state: 'choices', hostile: true });
  await browser.evalJs(`document.querySelector('[data-prepare-repo="octo-org/unverified-rules"] [data-focus-key="prep-refresh-diag"]').click()`);
  await browser.waitFor(`document.querySelector('[data-prepare-repo="octo-org/unverified-rules"] .prepare-summary')`);
  assert.match(await browser.evalJs(`document.querySelector('[data-prepare-repo="octo-org/unverified-rules"] .prepare-summary').textContent`), /<script>/);
  assert.equal(await browser.evalJs(`document.querySelector('[data-prepare-repo="octo-org/unverified-rules"] script')`), null);
  assert.equal(await browser.evalJs(`window.__hostile === true`), false);
  await browser.evalJs(`document.querySelector('[data-prepare-repo="octo-org/unverified-rules"] [data-focus-key="prep-cancel"]').click()`);
  await browser.waitFor(`document.querySelector('[data-focus-key="prep-cancel-confirm"]')`);
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('[data-prepare-repo="octo-org/unverified-rules"]'))`), true);
  await browser.evalJs(`document.querySelector('[data-focus-key="prep-cancel-confirm"]').click()`);
  await browser.waitFor(`!document.querySelector('[data-prepare-repo="octo-org/unverified-rules"]')`);
  assert.deepEqual(browser.pageErrors, []);
});
