#!/usr/bin/env node
// Headless Chrome tests of the React Home screen against the mock server.

import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';

let mock;
let browser;
let baseUrl;

const post = (path, body = {}) =>
  fetch(`${baseUrl}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });

async function setScenario(scenario) {
  const res = await post('/__dev/scenario', { scenario });
  assert.equal(res.status, 200);
}

async function openHome() {
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/#overview`);
  const ready = `Boolean(document.querySelector('#login-password')) || (Boolean(document.querySelector('#owner-turn-heading')) && document.querySelector('#owner-turn-heading').textContent.trim() !== 'Carregando…') || Boolean(document.querySelector('[role="alert"] .home-error'))`;
  await browser.waitFor(ready);
  if (await browser.evalJs(`Boolean(document.querySelector('#login-password'))`)) {
    await browser.evalJs(`
      document.querySelector('#login-password').value = ${JSON.stringify(DEV_PASSWORD)};
      document.querySelector('form button[type="submit"]').click();
    `);
    await browser.waitFor(`(Boolean(document.querySelector('#owner-turn-heading')) && document.querySelector('#owner-turn-heading').textContent.trim() !== 'Carregando…') || Boolean(document.querySelector('[role="alert"] .home-error'))`);
  }
}

test.before(async () => {
  mock = createMockServer({ scenario: 'default', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__violations = [];
      document.addEventListener('securitypolicyviolation', (e) => window.__violations.push(e.violatedDirective + ' ' + e.blockedURI));
      if (location.protocol.startsWith('http') && sessionStorage.getItem('__test_board_error') === '1') {
        sessionStorage.removeItem('__test_board_error');
        let failed = false;
        const orig = window.fetch.bind(window);
        window.fetch = (input, init) => {
          const url = typeof input === 'string' ? input : input?.url || '';
          if (!failed && url.includes('/api/v1/board')) {
            failed = true;
            return Promise.resolve(new Response(JSON.stringify({ error: 'Falha simulada ao carregar.' }), {
              status: 502,
              headers: { 'Content-Type': 'application/json' },
            }));
          }
          return orig(input, init);
        };
      }`,
  });
  await browser.setViewport(1280, 800, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('default Home shows hero KPIs, owner cards first, extra conflicts last, and no old sections', async () => {
  await setScenario('default');
  await openHome();
  await browser.waitFor(`document.querySelector('.home-kpi-acid')?.textContent.trim() === '79%'`);

  // A reload of the page has no login, which is another way to start.
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/#overview`);
  await browser.waitFor(`document.querySelector('.home-kpi-acid')?.textContent.trim() === '79%'`);

  const summary = await browser.evalJs(`({
    eyebrow: document.querySelector('.home-eyebrow')?.textContent.trim(),
    title: document.querySelector('#owner-turn-heading')?.textContent.trim(),
    kpis: Array.from(document.querySelectorAll('.home-kpi')).map((k) => ({
      val: k.querySelector('.home-kpi-val')?.textContent.trim(),
      label: k.querySelector('.home-kpi-label')?.textContent.trim(),
    })),
    cards: Array.from(document.querySelectorAll('main article[data-item-key]')).map((c) => ({
      key: c.dataset.itemKey,
      rail: c.classList.contains('af-rail-crit') ? 'crit' : 'forge',
      chip: c.querySelector('.af-chip')?.textContent.trim(),
      repo: c.querySelector('.home-repo')?.textContent.trim(),
      title: c.querySelector('.home-card-title')?.textContent.trim(),
      status: c.querySelector('.home-status')?.textContent.trim() || null,
      controls: Array.from(c.querySelectorAll('.home-actions button, .home-actions a')).map((el) => ({
        tag: el.tagName,
        text: el.textContent.trim(),
        href: el.getAttribute('href'),
        target: el.getAttribute('target'),
        rel: el.getAttribute('rel'),
      })),
    })),
    headings: Array.from(document.querySelectorAll('main h1, main h2, main h3')).map((h) => h.textContent.trim()),
    bodyLower: document.querySelector('main').innerText.toLowerCase(),
  })`);

  assert.equal(summary.eyebrow, 'AI TOWN FACTORY');
  assert.equal(summary.title, 'Decisões aguardam você');
  assert.deepEqual(summary.kpis, [
    { val: '4', label: 'SUA VEZ' },
    { val: '5', label: 'EM FORJA' },
    { val: '79%', label: 'AUTONOMIA' },
  ]);

  assert.deepEqual(
    summary.cards.map((c) => c.key),
    ['octo-org/example#101', 'octo-org/billing-api#44', 'octo-org/example#98', 'octo-org/billing-api#53', 'octo-org/example#102'],
  );

  // #101 approve_spec
  const c101 = summary.cards[0];
  assert.equal(c101.rail, 'forge');
  assert.equal(c101.chip, 'Aprovar feature');
  assert.equal(c101.repo, 'octo-org/example');
  assert.match(c101.title, /^#101 · /);
  assert.equal(c101.status, null);
  assert.deepEqual(c101.controls.map((b) => b.text), ['Ver task', 'Aprovar plano →']);

  // #44 blocked
  const c44 = summary.cards[1];
  assert.equal(c44.rail, 'crit');
  assert.equal(c44.chip, 'Desbloquear');
  assert.ok(c44.status && c44.status.length > 0, 'blocked card must show one reason line');
  assert.deepEqual(c44.controls.map((b) => b.text), ['Ver task', 'Tentar novamente →']);

  // #98 approve_production: external https PR link only, never approve button
  const c98 = summary.cards[2];
  assert.equal(c98.rail, 'forge');
  assert.equal(c98.chip, 'Revisar PR de produção');
  assert.deepEqual(c98.controls.map((b) => b.text), ['Ver task', 'Abrir PR de produção →']);
  assert.equal(c98.controls[1].tag, 'A');
  assert.equal(c98.controls[1].href, 'https://github.com/octo-org/deploy/pull/52');
  assert.equal(c98.controls[1].target, '_blank');
  assert.equal(c98.controls[1].rel, 'noopener noreferrer');

  // #53 awaiting owner merge appears once with PR link
  const c53 = summary.cards[3];
  assert.equal(c53.rail, 'forge');
  assert.equal(c53.chip, 'Aguardando seu merge');
  assert.deepEqual(c53.controls.map((b) => b.text), ['Ver task', 'Abrir PR #207 →']);
  assert.equal(c53.controls[1].href, 'https://github.com/octo-org/billing-api/pull/207');
  assert.equal(c53.controls[1].target, '_blank');
  assert.equal(c53.controls[1].rel, 'noopener noreferrer');

  // #102 conflict not already in owner items: single crit button
  const c102 = summary.cards[4];
  assert.equal(c102.rail, 'crit');
  assert.equal(c102.chip, 'Agente diz OK · CI falhou');
  assert.equal(c102.status, null);
  assert.deepEqual(c102.controls.map((b) => b.text), ['Inspecionar prova →']);

  // No old overview sections or banned terms
  assert.deepEqual(summary.headings, ['Decisões aguardam você']);
  assert.equal(/\bideias?\b/.test(summary.bodyLower), false);

  // Clicking "Inspecionar prova →" opens the item detail
  await browser.evalJs(`document.querySelector('[data-item-key="octo-org/example#102"] button').click()`);
  await browser.waitFor(`location.hash === '#item/octo-org/example/102'`);

  assert.deepEqual(await browser.evalJs('window.__violations'), []);
});

test('approve_spec shows pending status, aria-busy and disabled actions while moving', async () => {
  await setScenario('default');
  await openHome();
  await post('/__dev/action-control', { delayMs: 800 });

  await browser.evalJs(`document.querySelector('[data-focus-key="home-action-octo-org/example#101"]').click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"] .ta-dialog-title')`);
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);

  await browser.waitFor(`document.querySelector('[data-item-key="octo-org/example#101"][aria-busy="true"]')`, 2000);
  const pendingState = await browser.evalJs(`(() => {
    const card = document.querySelector('[data-item-key="octo-org/example#101"]');
    return {
      status: card.querySelector('[role="status"]')?.textContent.trim(),
      allDisabled: Array.from(card.querySelectorAll('button')).every((b) => b.disabled),
    };
  })()`);
  assert.match(pendingState.status, /Movendo para Pronto/);
  assert.equal(pendingState.allDisabled, true);

  await browser.waitFor(`!document.querySelector('[data-item-key="octo-org/example#101"]')`, 5000);
  await post('/__dev/action-control', { reset: true });
});

test('accept_history offers its own confirmation and clears the card without generic retry', async () => {
  await setScenario('history');
  await openHome();
  await browser.waitFor(`document.querySelector('main').innerText.includes('Rotina de conciliação bancária')`);

  const card = await browser.evalJs(`(() => {
    const c = document.querySelector('main article[data-item-key]');
    return {
      rail: c.classList.contains('af-rail-crit') ? 'crit' : 'forge',
      chip: c.querySelector('.af-chip')?.textContent.trim(),
      status: c.querySelector('.home-status')?.textContent.trim() || '',
      buttons: Array.from(c.querySelectorAll('button')).map((b) => b.textContent.trim()),
    };
  })()`);
  assert.equal(card.rail, 'crit');
  assert.equal(card.chip, 'Aceitar histórico');
  assert.match(card.status, /histórico de labels/i);
  assert.deepEqual(card.buttons, ['Ver task', 'Aceitar histórico →']);

  await browser.evalJs(`Array.from(document.querySelectorAll('main article button')).find((b) => b.textContent.includes('Aceitar histórico')).click()`);
  await browser.waitFor(`document.querySelector('dialog[data-dialog-kind="confirm"] .ta-dialog-title')`);
  const dialog = await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] .ta-dialog-body > p').textContent`);
  assert.match(dialog, /histórico atual de labels desta issue está correto/);
  await browser.evalJs(`document.querySelector('dialog[data-dialog-kind="confirm"] [data-dialog-confirm]').click()`);

  await browser.waitFor(`document.querySelectorAll('main article[data-item-key]').length === 0`, 5000);
});

test('empty scenario shows waiting title and em-dash autonomy with sem dados aria-label', async () => {
  await setScenario('empty');
  await openHome();

  const state = await browser.evalJs(`({
    title: document.querySelector('#owner-turn-heading')?.textContent.trim(),
    kpis: Array.from(document.querySelectorAll('.home-kpi')).map((k) => ({
      val: k.querySelector('.home-kpi-val')?.textContent.trim(),
      ariaLabel: k.querySelector('.home-kpi-val')?.getAttribute('aria-label'),
      label: k.querySelector('.home-kpi-label')?.textContent.trim(),
    })),
    cards: document.querySelectorAll('main article[data-item-key]').length,
  })`);
  assert.equal(state.title, 'Factory aguardando features');
  assert.deepEqual(state.kpis, [
    { val: '0', ariaLabel: null, label: 'SUA VEZ' },
    { val: '0', ariaLabel: null, label: 'EM FORJA' },
    { val: '—', ariaLabel: 'sem dados', label: 'AUTONOMIA' },
  ]);
  assert.equal(state.cards, 0);
});

test('error without data shows crit card and retries with refreshAll(false)', async () => {
  await setScenario('default');
  await openHome();
  await browser.evalJs(`sessionStorage.setItem('__test_board_error', '1')`);
  await openHome();
  await browser.waitFor(`document.querySelector('main section.af-rail-crit[role="alert"]')`);

  const errInfo = await browser.evalJs(`({
    text: document.querySelector('main .home-error')?.textContent.trim(),
    btn: document.querySelector('main [role="alert"] button')?.textContent.trim(),
  })`);
  assert.equal(errInfo.text, 'Falha simulada ao carregar.');
  assert.equal(errInfo.btn, 'Tentar novamente');

  await browser.evalJs(`document.querySelector('main [role="alert"] button').click()`);
  await browser.waitFor(`document.querySelector('#owner-turn-heading')?.textContent.includes('Decisões aguardam você')`);
});

test('loading without data shows first card with Carregando…', async () => {
  await setScenario('default');
  await browser.goto('about:blank');
  await post('/__dev/queue-board-responses', { responses: [{ delayMs: 900 }] });
  await browser.goto(`${baseUrl}/#overview`);
  await browser.waitFor(`document.querySelector('#owner-turn-heading')?.textContent.trim() === 'Carregando…'`, 2000);

  const loading = await browser.evalJs(`({
    rail: document.querySelector('main section')?.classList.contains('af-rail-forge'),
    eyebrow: document.querySelector('.home-eyebrow')?.textContent.trim(),
    title: document.querySelector('#owner-turn-heading')?.textContent.trim(),
    kpis: document.querySelectorAll('.home-kpi').length,
  })`);
  assert.deepEqual(loading, { rail: true, eyebrow: 'AI TOWN FACTORY', title: 'Carregando…', kpis: 0 });
  await browser.waitFor(`document.querySelector('#owner-turn-heading')?.textContent.trim() === 'Decisões aguardam você'`, 5000);
});

test('edge cases: title priority, blocked without owner_action, unsafe prod url, decision needed, conflict dedupe, hostile text', async () => {
  await setScenario('default');
  await openHome();

  const mockBoard = (items) =>
    browser.evalJs(`(() => {
      const orig = window.__origFetch || window.fetch.bind(window);
      window.__origFetch = orig;
      window.fetch = (input, init) => {
        const url = typeof input === 'string' ? input : input?.url || '';
        if (url.includes('/api/v1/board')) {
          return Promise.resolve(new Response(JSON.stringify({
            generated_at: new Date().toISOString(),
            github_ok: true,
            stale: false,
            items: ${JSON.stringify(items)},
          }), { status: 200, headers: { 'Content-Type': 'application/json' } }));
        }
        return orig(input, init);
      };
      document.querySelector('[data-focus-key="sidebar-refresh"]').click();
    })()`);

  // 1. No owner items + blocked item -> "Atenção necessária na Factory"
  await mockBoard([
    { repo: 'octo-org/a', number: 1, title: 'Blocked task', stage: 'in-progress', blocked: true, needs_owner: false, allowed_moves: [] },
  ]);
  await browser.waitFor(`document.querySelector('#owner-turn-heading')?.textContent.trim() === 'Atenção necessária na Factory'`);
  assert.equal(await browser.evalJs(`document.querySelectorAll('main article[data-item-key]').length`), 0);

  // 2. No owner items + non-blocked item -> "Factory operando normalmente"
  await mockBoard([
    { repo: 'octo-org/a', number: 2, title: 'Normal task', stage: 'in-progress', blocked: false, needs_owner: false, allowed_moves: [] },
  ]);
  await browser.waitFor(`document.querySelector('#owner-turn-heading')?.textContent.trim() === 'Factory operando normalmente'`);
  assert.equal(await browser.evalJs(`document.querySelector('.home-kpi-plasma')?.textContent.trim()`), '1');

  // 3. Owner edge cases: blocked w/o owner_action, unsafe approve_production, generic decision needed, conflict already in needs_owner, hostile text
  await mockBoard([
    {
      repo: 'octo-org/a',
      number: 10,
      title: 'Sem acao <img src=x onerror=alert(1)>',
      stage: 'in-progress',
      blocked: true,
      blocked_reason: 'Falhou \x1b[31mgeral\x1b[0m \u202e',
      needs_owner: true,
      owner_action: null,
      allowed_moves: [],
    },
    {
      repo: 'octo-org/a',
      number: 11,
      title: 'Deploy inseguro',
      stage: 'staging',
      blocked: false,
      needs_owner: true,
      owner_action: 'approve_production',
      production_pr_url: 'javascript:alert(1)',
      allowed_moves: [],
    },
    {
      repo: 'octo-org/a',
      number: 12,
      title: 'Generico',
      stage: 'refining',
      blocked: false,
      needs_owner: true,
      owner_action: null,
      allowed_moves: [],
    },
    {
      repo: 'octo-org/a',
      number: 13,
      title: 'Conflito duplicado',
      stage: 'in-progress',
      blocked: false,
      needs_owner: true,
      owner_action: 'unblock',
      run: { summary: 'Tudo certo' },
      pr: { number: 99, url: 'https://github.com/octo-org/a/pull/99', checks: 'failing' },
      allowed_moves: [],
    },
  ]);
  await browser.waitFor(`document.querySelectorAll('main article[data-item-key]').length === 4`);

  const info = await browser.evalJs(`({
    cards: Array.from(document.querySelectorAll('main article[data-item-key]')).map((c) => ({
      key: c.dataset.itemKey,
      rail: c.classList.contains('af-rail-crit') ? 'crit' : 'forge',
      chip: c.querySelector('.af-chip')?.textContent.trim(),
      title: c.querySelector('.home-card-title')?.textContent.trim(),
      status: c.querySelector('.home-status')?.textContent.trim() || null,
      controls: Array.from(c.querySelectorAll('.home-actions button, .home-actions a')).map((e) => e.textContent.trim()),
    })),
    imgs: document.querySelectorAll('main img').length,
    scripts: document.querySelectorAll('main script').length,
  })`);

  assert.equal(info.imgs, 0);
  assert.equal(info.scripts, 0);
  assert.deepEqual(info.cards[0], {
    key: 'octo-org/a#10',
    rail: 'crit',
    chip: 'Bloqueado',
    title: '#10 · Sem acao <img src=x onerror=alert(1)>',
    status: 'Falhou geral',
    controls: ['Ver task', 'Tentar novamente →'],
  });
  assert.deepEqual(info.cards[1], {
    key: 'octo-org/a#11',
    rail: 'forge',
    chip: 'Revisar PR de produção',
    title: '#11 · Deploy inseguro',
    status: null,
    controls: ['Ver task'],
  });
  assert.deepEqual(info.cards[2], {
    key: 'octo-org/a#12',
    rail: 'forge',
    chip: 'Decisão necessária',
    title: '#12 · Generico',
    status: null,
    controls: ['Ver task'],
  });
  assert.deepEqual(info.cards[3], {
    key: 'octo-org/a#13',
    rail: 'crit',
    chip: 'Agente diz OK · CI falhou',
    title: '#13 · Conflito duplicado',
    status: null,
    controls: ['Inspecionar prova →'],
  });

  // Restore fetch
  await browser.evalJs(`if (window.__origFetch) { window.fetch = window.__origFetch; delete window.__origFetch; }`);

  // Use malicious scenario for XSS/hostile text check
  await setScenario('malicious');
  await openHome();
  await browser.waitFor(`document.querySelector('#owner-turn-heading')`);
  const safety = await browser.evalJs(`({
    imgs: document.querySelectorAll('main img').length,
    scripts: document.querySelectorAll('main script').length,
    badLinks: Array.from(document.querySelectorAll('main a')).filter((a) => !a.getAttribute('href')?.startsWith('https://')).length,
    violations: window.__violations,
  })`);
  assert.equal(safety.imgs, 0);
  assert.equal(safety.scripts, 0);
  assert.equal(safety.badLinks, 0);
  assert.deepEqual(safety.violations, []);
});

test('responsive widths (390, 768, 1024, 1440) and both themes have no overflow and 44px touch targets', async () => {
  await setScenario('default');
  await openHome();
  for (const theme of ['dark', 'light']) {
    await browser.evalJs(`
      localStorage.setItem('factory_dashboard_theme', '${theme}');
      document.documentElement.dataset.theme = '${theme}';
    `);
    for (const [width, height, mobile] of [
      [390, 844, true],
      [768, 900, true],
      [1024, 768, false],
      [1440, 900, false],
    ]) {
      await browser.setViewport(width, height, mobile);
      await browser.waitFor(`document.querySelectorAll('main article[data-item-key]').length === 5`);
      const overflow = await browser.evalJs(`document.documentElement.scrollWidth <= window.innerWidth`);
      assert.equal(overflow, true, `overflow at ${width}px in ${theme}`);

      const small = await browser.evalJs(`Array.from(document.querySelectorAll('main .af-btn'))
        .map((el) => {
          const r = el.getBoundingClientRect();
          const after = getComputedStyle(el, '::after');
          let padY = 0;
          if (after.content && after.content !== 'none' && after.position === 'absolute') {
            padY = Math.max(0, -parseFloat(after.top || 0)) + Math.max(0, -parseFloat(after.bottom || 0));
          }
          return { text: el.textContent.trim(), w: r.width, h: r.height + padY };
        })
        .filter((b) => b.w < 44 || b.h < 44)`);
      assert.deepEqual(small, [], `small touch targets at ${width}px in ${theme}`);
    }
  }
  assert.deepEqual(browser.pageErrors, []);
});
