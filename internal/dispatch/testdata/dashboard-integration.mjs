import assert from 'node:assert/strict';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

const [url, dashboard] = process.argv.slice(2);
const { launchBrowser } = await import(pathToFileURL(join(dashboard, 'dev', 'cdp.mjs')));
const browser = await launchBrowser();
const detail = '#item/octo-org/example/12';
try {
  await browser.send('Security.setIgnoreCertificateErrors', { ignore: true });
  await browser.setViewport(1440, 900, false); // the header has "Novo item" on a desktop width
  await browser.goto(url + detail);
  await browser.waitFor(`document.querySelector('#login-password')`);
  assert.equal(await browser.evalJs(`fetch('/api/v1/board').then((r) => r.status)`), 401);
  await browser.evalJs(`
    window.cspViolations = [];
    document.addEventListener('securitypolicyviolation', (event) => window.cspViolations.push(event.violatedDirective));
    document.querySelector('#login-password').value = 'test dashboard passphrase';
    document.querySelector('form button[type="submit"]').click();
  `);

  await browser.evalJs(`location.hash = '${detail}'`);
  await browser.waitFor(`document.querySelector('#detail-title')?.textContent.includes('Implement a feature')`);
  const move = async (target, stage, confirm) => {
    const button = `Array.from(document.querySelectorAll('.action-bar button')).find((b) => b.textContent.includes('${target}'))`;
    await browser.waitFor(button);
    await browser.evalJs(`${button}.click()`);
    if (confirm) {
      await browser.waitFor(`document.querySelector('dialog[open] .modal-actions .btn-primary')`);
      await browser.evalJs(`document.querySelector('dialog[open] .modal-actions .btn-primary').click()`);
    }
    await browser.waitFor(`fetch('/api/v1/board').then((r) => r.json()).then((board) => board.items.some((i) => i.number === 12 && i.stage === '${stage}'))`);
  };
  await move('Pronto', 'ready', true);
  await move('Backlog', 'backlog', false);

  await browser.evalJs(`Array.from(document.querySelectorAll('header button')).find((b) => b.textContent.includes('Novo item')).click()`);
  await browser.waitFor(`document.querySelector('#new-item-title')`);
  await browser.evalJs(`
    document.querySelector('#new-item-title').value = 'Dashboard integration item';
    document.querySelector('#new-item-body').value = 'Verify the confirmed write.';
    document.querySelector('dialog form button[type="submit"]').click();
  `);
  await browser.waitFor(`!document.querySelector('dialog[open]')`);
  const created = await browser.evalJs(`fetch('/api/v1/items/octo-org/example/99').then((r) => r.json())`);
  assert.equal(created.title, 'Dashboard integration item');
  assert.equal(created.body_markdown, 'Verify the confirmed write.');
  assert.deepEqual(await browser.evalJs(`window.cspViolations`), []);
  assert.deepEqual(browser.pageErrors, []);
  console.log('Unauthenticated read rejected; login, approval, return to Backlog, creation and immediate detail succeeded.');
} finally {
  await browser.close();
}
