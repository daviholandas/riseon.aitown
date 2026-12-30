import assert from 'node:assert/strict';
import { launchBrowser } from './cdp.mjs';

const [action, number] = process.argv.slice(2);
const itemPath = `/api/v1/items/octo-org/example/${number}`;
const browser = await launchBrowser();
try {
  await browser.send('Security.setIgnoreCertificateErrors', { ignore: true });
  await browser.goto(process.env.E2E_ORIGIN + (action === 'create' ? '/#board' : `/#item/octo-org/example/${number}`));
  await browser.waitFor(`document.querySelector('#login-password')`);
  assert.equal(await browser.evalJs(`fetch('/api/v1/board').then((r) => r.status)`), 401);
  await browser.evalJs(`
    document.querySelector('#login-password').value = ${JSON.stringify(process.env.E2E_PASSWORD)};
    document.querySelector('form button[type="submit"]').click();
  `);
  if (action === 'create') {
    const newItem = `Array.from(document.querySelectorAll('header button')).find((b) => b.textContent.includes('Novo item'))`;
    await browser.waitFor(newItem);
    await browser.evalJs(`${newItem}.click()`);
    await browser.waitFor(`document.querySelector('#new-item-title')`);
    await browser.evalJs(`
      document.querySelector('#new-item-title').value = 'Export the statement as CSV';
      document.querySelector('#new-item-body').value = 'The owner wants a CSV export.';
      document.querySelector('dialog form button[type="submit"]').click();
    `);
    const item = `fetch('/api/v1/board').then((r) => r.json()).then((b) => b.items?.find((i) => i.title === 'Export the statement as CSV'))`;
    await browser.waitFor(`!document.querySelector('dialog[open]')`);
    const created = await browser.evalJs(item);
    assert.ok(created, 'the created issue is visible on the board');
    assert.equal(created.type, 'feature');
    assert.equal(created.stage, 'backlog');
    console.log(created.number);
  } else {
    const approve = `Array.from(document.querySelectorAll('.action-bar button')).find((b) => b.textContent.includes('Pronto') || b.textContent.includes('Aprovar'))`;
    await browser.waitFor(approve);
    await browser.evalJs(`${approve}.click()`);
    const confirm = `document.querySelector('dialog[open] .modal-actions .btn-primary')`;
    await browser.waitFor(confirm);
    assert.match(await browser.evalJs(`document.querySelector('dialog[open] .markdown-body')?.textContent || ''`), /Deliver the change/);
    await browser.evalJs(`${confirm}.click()`);
    assert.equal(await browser.evalJs(`(async () => {
      for (let attempt = 0; attempt < 40; attempt++) {
        const response = await fetch('${itemPath}');
        if (response.ok && ['ready', 'in-progress'].includes((await response.json()).stage)) return true;
        await new Promise((resolve) => setTimeout(resolve, 250));
      }
      return false;
    })()`), true, 'the owner approval was confirmed by the dispatcher');
  }
  assert.deepEqual(browser.pageErrors, []);
} finally {
  await browser.close();
}
