#!/usr/bin/env node
// Real-browser E2E tests for the task page Console, Conversation, Runs, Rounds, Description, History and TaskMetrics.

import test from 'node:test';
import assert from 'node:assert/strict';
import { createMockServer, DEV_PASSWORD } from './server.mjs';
import { launchBrowser } from './cdp.mjs';
import { agentText, formatInputTokensLine } from '../js/format.js';

let mock;
let browser;
let baseUrl;

const post = (path, body = {}) =>
  fetch(`${baseUrl}${path}`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  });

const setScenario = (scenario) => post('/__dev/scenario', { scenario });

async function press(key, { code = key, keyCode, shiftKey = false } = {}) {
  const modifiers = shiftKey ? 8 : 0;
  const isEnter = key === 'Enter';
  await browser.send('Input.dispatchKeyEvent', {
    type: isEnter ? 'keyDown' : 'rawKeyDown',
    key,
    code,
    modifiers,
    windowsVirtualKeyCode: keyCode,
    nativeVirtualKeyCode: keyCode,
    ...(isEnter ? { text: '\r', unmodifiedText: '\r' } : {}),
  });
  await browser.send('Input.dispatchKeyEvent', {
    type: 'keyUp',
    key,
    code,
    modifiers,
    windowsVirtualKeyCode: keyCode,
    nativeVirtualKeyCode: keyCode,
  });
}

let signedIn = false;

async function openRoute(hash) {
  await browser.goto('about:blank');
  await browser.goto(`${baseUrl}/${hash}`);
  if (!signedIn) {
    await browser.waitFor(`document.querySelector('#login-password')`);
    await browser.evalJs(`
      document.querySelector('#login-password').value = '${DEV_PASSWORD}';
      document.querySelector('form button[type="submit"]').click();
    `);
    await browser.waitFor(`!document.querySelector('#login-password')`);
    signedIn = true;
  }
  await browser.waitFor(`document.querySelector('#main-content')`);
}

async function openSection(hash, section, readySelector) {
  await openRoute(`${hash}${section ? `/${section}` : ''}`);
  await browser.waitFor(`document.querySelector(${JSON.stringify(readySelector)})`);
}

test.before(async () => {
  mock = createMockServer({ scenario: 'task', autoAuth: false });
  await new Promise((resolve) => mock.server.listen(0, '127.0.0.1', resolve));
  baseUrl = `http://127.0.0.1:${mock.server.address().port}`;
  browser = await launchBrowser();
  await browser.send('Page.addScriptToEvaluateOnNewDocument', {
    source: `window.__taskRunsCsp = [];
      document.addEventListener('securitypolicyviolation', (e) => window.__taskRunsCsp.push(e.violatedDirective + ':' + e.blockedURI));`,
  });
  await browser.setViewport(1280, 900, false);
});

test.after(async () => {
  if (browser) await browser.close();
  if (mock) await mock.close();
});

test('Console at 390 and 1280 px: layout, receiver picker, modes, scope, Shift+Enter, Enter, retry same id, live caret', async () => {
  await setScenario('task');
  await browser.setViewport(390, 844, true);
  await openSection('#item/octo-org/example/601', '', '.sticky-console');

  const mobile = await browser.evalJs(`(() => {
    const cs = document.querySelector('.sticky-console');
    const main = document.querySelector('.task-main');
    const style = getComputedStyle(cs);
    const mainStyle = getComputedStyle(main);
    return {
      position: style.position,
      bottom: style.bottom,
      receiverText: cs.querySelector('.console-receiver-btn')?.textContent.replace('▾', '').trim(),
      modes: Array.from(cs.querySelectorAll('.console-mode-btn')).map((b) => ({
        mode: b.dataset.mode,
        text: b.textContent.trim(),
        disabled: b.disabled,
      })),
      hasScope: Boolean(cs.querySelector('#console-changes-scope')),
      padBottom: parseFloat(mainStyle.paddingBottom),
      overflow: document.documentElement.scrollWidth - window.innerWidth,
      sendGlyph: cs.querySelector('.console-send-btn')?.textContent.trim(),
    };
  })()`);
  assert.equal(mobile.position, 'fixed');
  assert.equal(mobile.bottom, '0px');
  assert.equal(mobile.receiverText, 'LEAD:');
  assert.deepEqual(mobile.modes.map((m) => m.text), ['Orientar', 'Pausar e ajustar', 'Pedir ajuste']);
  assert.equal(mobile.modes[0].disabled, false);
  assert.equal(mobile.modes[1].disabled, true, 'lead is not running on #601');
  assert.equal(mobile.modes[2].disabled, false, 'item #601 has a PR/delivery');
  assert.equal(mobile.hasScope, false, 'scope checkbox stays hidden when input is empty');
  assert.ok(mobile.padBottom >= 140, `Expected room below content for fixed console, got ${mobile.padBottom}`);
  assert.ok(mobile.overflow <= 0, `Phone 390px overflow: ${mobile.overflow}px`);
  assert.equal(mobile.sendGlyph, '➤');

  // Switch receiver to running part "api" -> "Pausar e ajustar" becomes enabled.
  await browser.evalJs(`document.querySelector('.console-receiver-btn').click()`);
  await browser.waitFor(`document.querySelector('.console-receiver-menu')`);
  const options = await browser.evalJs(
    `Array.from(document.querySelectorAll('.console-receiver-opt')).map((b) => b.textContent.trim())`,
  );
  assert.ok(options.some((t) => t.includes('API Pix')));
  assert.ok(options.includes('Lead'));
  await browser.evalJs(
    `Array.from(document.querySelectorAll('.console-receiver-opt')).find((b) => b.textContent.includes('API Pix')).click()`,
  );
  await browser.waitFor(`!document.querySelector('.console-mode-btn[data-mode="pause"]').disabled`);

  // Typing text shows scope checkbox and auto-grows with Shift+Enter.
  await browser.evalJs(`(() => {
    const ta = document.querySelector('#console-message-text');
    ta.focus();
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
    setter.call(ta, 'Linha um');
    ta.dispatchEvent(new Event('input', { bubbles: true }));
    ta.setSelectionRange(5, 5);
  })()`);
  await browser.waitFor(`document.querySelector('#console-changes-scope')`);

  // Live SSE update must preserve draft text, focus and caret position.
  await post('/__dev/trigger-sse', { mutateTitle: 'Integração Pix Instantâneo' });
  await new Promise((r) => setTimeout(r, 300));
  const afterSse = await browser.evalJs(`(() => {
    const ta = document.querySelector('#console-message-text');
    return {
      value: ta.value,
      focused: document.activeElement?.id,
      selStart: ta.selectionStart,
      selEnd: ta.selectionEnd,
    };
  })()`);
  assert.equal(afterSse.value, 'Linha um');
  assert.equal(afterSse.focused, 'console-message-text');
  assert.equal(afterSse.selStart, 5);
  assert.equal(afterSse.selEnd, 5);

  // Shift+Enter breaks the line without sending.
  await browser.evalJs(`(() => {
    const ta = document.querySelector('#console-message-text');
    ta.focus();
    ta.setSelectionRange(ta.value.length, ta.value.length);
  })()`);
  await press('Enter', { keyCode: 13, shiftKey: true });
  await browser.waitFor(`document.querySelector('#console-message-text').value.includes('\\n')`);
  const rowsAfterBreak = await browser.evalJs(`Number(document.querySelector('#console-message-text').rows)`);
  assert.ok(rowsAfterBreak >= 2, `Expected textarea to grow after Shift+Enter, got rows=${rowsAfterBreak}`);

  // Desktop sticky console inside page.
  await browser.setViewport(1280, 900, false);
  await new Promise((r) => setTimeout(r, 100));
  const desktop = await browser.evalJs(`(() => {
    const cs = document.querySelector('.sticky-console');
    return {
      position: getComputedStyle(cs).position,
      overflow: document.documentElement.scrollWidth - window.innerWidth,
    };
  })()`);
  assert.equal(desktop.position, 'sticky');
  assert.ok(desktop.overflow <= 0, `Desktop 1280px overflow: ${desktop.overflow}px`);

  // Record outgoing POST /messages payloads to verify retry sends the exact same id.
  await browser.evalJs(`(() => {
    window.__msgIds = [];
    const orig = window.fetch;
    window.fetch = (url, opts) => {
      if (String(url).includes('/messages') && opts?.method === 'POST') {
        try { window.__msgIds.push(JSON.parse(opts.body).id); } catch {}
      }
      return orig(url, opts);
    };
  })()`);

  await post('/__dev/action-control', { errorStatus: 500, errorMessage: 'Falha simulada ao enviar.' });
  await browser.evalJs(`(() => {
    const ta = document.querySelector('#console-message-text');
    ta.focus();
    ta.setSelectionRange(ta.value.length, ta.value.length);
  })()`);
  await press('Enter', { keyCode: 13, shiftKey: false });
  await browser.waitFor(`document.querySelector('.console-error')`);
  const errCheck = await browser.evalJs(`({
    text: document.querySelector('.console-error').innerText,
    hasRetry: Boolean(document.querySelector('.console-error [data-focus-key="message-retry"]')),
  })`);
  assert.match(errCheck.text, /Falha simulada ao enviar\./);
  assert.equal(errCheck.hasRetry, true);

  await post('/__dev/action-control', { reset: true });
  await browser.evalJs(`document.querySelector('[data-focus-key="message-retry"]').click()`);
  await browser.waitFor(`!document.querySelector('.console-error') && document.querySelector('#console-message-text').value === ''`);
  const sentIds = await browser.evalJs(`window.__msgIds`);
  assert.equal(sentIds.length, 2);
  assert.equal(sentIds[0], sentIds[1], 'Retry must reuse the exact same message id');

  // Closed task (#609) hides console.
  await openRoute('#item/octo-org/example/609');
  await new Promise((r) => setTimeout(r, 150));
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.sticky-console'))`), false);
});

test('Conversation: delivery states, authors, receivers, oldest-first, scope retry, runtime disabled', async () => {
  await setScenario('orchestration');
  await browser.setViewport(1280, 900, false);
  await openSection('#item/octo-org/example/508', 'conversation', '#conversation-heading');

  const conv = await browser.evalJs(`({
    count: document.querySelectorAll('.conv-item').length,
    text: document.querySelector('[aria-labelledby="conversation-heading"]').innerText,
    times: Array.from(document.querySelectorAll('.conv-time')).map((t) => Date.parse(t.dateTime)),
    hasLeadTurn: document.body.innerText.includes('Turno do Lead'),
    hasComposer: Boolean(document.querySelector('.conversation-composer')),
    hasConsole: Boolean(document.querySelector('.sticky-console')),
    modes: Array.from(document.querySelectorAll('.console-mode-btn')).map((b) => ({
      mode: b.dataset.mode,
      disabled: b.disabled,
    })),
  })`);
  assert.equal(conv.count, 8);
  assert.equal(conv.hasLeadTurn, false, 'Lead turn belongs to another section');
  assert.equal(conv.hasComposer, false);
  assert.equal(conv.hasConsole, true);
  for (const label of ['enviada', 'recebida', 'vai na próxima execução', 'não entregue']) {
    assert.ok(conv.text.includes(label), `Missing delivery state: ${label}`);
  }
  assert.match(conv.text, /Você/);
  assert.match(conv.text, /Lead/);
  assert.match(conv.text, /Agente/);
  for (let i = 1; i < conv.times.length; i++) {
    assert.ok(conv.times[i] >= conv.times[i - 1], 'Messages must be ordered oldest-first');
  }
  assert.equal(conv.modes.find((m) => m.mode === 'guide').disabled, false);
  assert.equal(conv.modes.find((m) => m.mode === 'adjust').disabled, false);

  // Scope checkbox + retry creates exactly one message and moves item to refining.
  await post('/__dev/action-control', { errorStatus: 500, errorMessage: 'Falha simulada ao enviar.' });
  const typed = 'Mensagem de teste repetida.';
  await browser.evalJs(`(() => {
    const ta = document.querySelector('#console-message-text');
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value').set;
    setter.call(ta, ${JSON.stringify(typed)});
    ta.dispatchEvent(new Event('input', { bubbles: true }));
  })()`);
  await browser.waitFor(`document.querySelector('#console-changes-scope')`);
  await browser.evalJs(`document.querySelector('#console-changes-scope').click()`);
  await browser.waitFor(`document.querySelector('.console-scope-warning')?.innerText.includes('precisará de uma nova aprovação')`);
  await browser.evalJs(`document.querySelector('[data-focus-key="message-send"]').click()`);
  await browser.waitFor(`document.querySelector('.console-error')`);
  assert.equal(await browser.evalJs(`document.querySelectorAll('.conv-item').length`), 8);

  await post('/__dev/action-control', { reset: true });
  await browser.evalJs(`document.querySelector('[data-focus-key="message-retry"]').click()`);
  await browser.waitFor(`!document.querySelector('.console-error')`);
  await browser.waitFor(
    `Array.from(document.querySelectorAll('.conv-item')).filter((m) => m.innerText.includes(${JSON.stringify(typed)})).length === 1`,
  );

  // Idempotent API check.
  const idempotent = await browser.evalJs(`(async () => {
    const before = await (await fetch('/api/v1/items/octo-org/example/508/messages')).json();
    const payload = { id: 'repeat-id-e2e', to: 'lead', mode: 'guide', text: 'Idempotente.', changes_scope: false };
    const opts = { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload) };
    const first = await fetch('/api/v1/items/octo-org/example/508/messages', opts);
    const second = await fetch('/api/v1/items/octo-org/example/508/messages', opts);
    const afterResp = await (await fetch('/api/v1/items/octo-org/example/508/messages')).json();
    const after = afterResp.messages || [];
    return {
      statuses: [first.status, second.status],
      added: after.length - (before.messages?.length || 0),
      sameId: after.filter((m) => m.id === 'repeat-id-e2e').length,
    };
  })()`);
  assert.deepEqual(idempotent.statuses, [202, 202]);
  assert.equal(idempotent.added, 1);
  assert.equal(idempotent.sameId, 1);

  // Runtime disabled hides console.
  await setScenario('default');
  await openSection('#item/octo-org/example/102', 'runs', '#runs-heading');
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.sticky-console'))`), false);
  assert.equal(await browser.evalJs(`document.querySelectorAll('.run-card').length`), 2);
});

test('Runs: traces, filters, diagnostics, old run, endpoint error, retry, warning, cache tokens, takeover, omp', async () => {
  // Unit assertions moved from test-unit.mjs for runs formatting.
  assert.equal(formatInputTokensLine({ input_tokens: 6800 }, 6800), 'Entrada: 6.800 tokens');
  assert.equal(
    formatInputTokensLine({ input_tokens: 6800, fresh_input_tokens: 2400, cached_input_tokens: 4400 }, 6800),
    'Entrada: 6.800 tokens (4.400 em cache)',
  );
  assert.equal(agentText({ cli: 'omp', provider: 'zai', model: 'glm-5.3' }), 'omp · zai / glm-5.3');
  assert.equal(agentText({ cli: 'pi', provider: 'zai', model: 'glm-5.3' }), 'pi · zai / glm-5.3');

  // 1. Rejected format (#401): closed by default, no fetch until opened, filter problems/all, SSE keeps open.
  await setScenario('traces');
  await browser.setViewport(1280, 900, false);
  await openSection('#item/octo-org/example/401', 'runs', '.run-details');
  await browser.evalJs(`(() => {
    window.__traceFetches = [];
    const orig = window.fetch;
    window.fetch = (...args) => {
      if (String(args[0]).includes('/runs/')) window.__traceFetches.push(String(args[0]));
      return orig(...args);
    };
  })()`);
  await new Promise((r) => setTimeout(r, 150));
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.run-details')?.open)`), false);
  assert.equal(await browser.evalJs(`window.__traceFetches.length`), 0);

  await browser.evalJs(`document.querySelector('.run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.step-timeline')`);
  assert.ok((await browser.evalJs(`window.__traceFetches.length`)) >= 1);

  await post('/__dev/trigger-sse', {});
  await new Promise((r) => setTimeout(r, 250));
  assert.equal(await browser.evalJs(`Boolean(document.querySelector('.run-details')?.open)`), true);

  await browser.evalJs(`Array.from(document.querySelectorAll('.seg-opt')).find((b) => b.textContent.includes('Só problemas')).click()`);
  await browser.waitFor(`document.querySelectorAll('.step-row').length === 2`);
  await browser.evalJs(`Array.from(document.querySelectorAll('.seg-opt')).find((b) => b.textContent.includes('Tudo')).click()`);
  await browser.waitFor(`document.querySelectorAll('.step-row').length === 6`);

  // 2. Provider switch by quota (#402).
  await openSection('#item/octo-org/example/402', 'runs', '[data-run-id="run-402-1"] .run-details-summary');
  await browser.evalJs(`document.querySelector('[data-run-id="run-402-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.step-row-switch')`);
  const quotaText = await browser.evalJs(`document.querySelector('.run-details-inline').innerText`);
  assert.match(quotaText, /HTTP 429/);
  assert.match(quotaText, /troca de modelo/);

  // 3. Failed command + truncated (#403) at 390px phone.
  await browser.setViewport(390, 844, true);
  await openSection('#item/octo-org/example/403', 'runs', '[data-run-id="run-403-1"] .run-details-summary');
  await browser.evalJs(`document.querySelector('[data-run-id="run-403-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-403-1:3"] .step-toggle-btn')`);
  await browser.evalJs(`document.querySelector('[data-step-key="run-403-1:3"] .step-toggle-btn').click()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-403-1:3"] .step-output')`);
  const cmdCheck = await browser.evalJs(`({
    exit2: document.querySelector('[data-step-key="run-403-1:3"]').innerText.includes('exit 2'),
    cortado: document.querySelector('[data-step-key="run-403-1:3"]').innerText.includes('cortado'),
    trunc: document.body.innerText.includes('Histórico cortado'),
    overflow: document.documentElement.scrollWidth - window.innerWidth,
  })`);
  assert.equal(cmdCheck.exit2, true);
  assert.equal(cmdCheck.cortado, true);
  assert.equal(cmdCheck.trunc, true);
  assert.ok(cmdCheck.overflow <= 1, `Phone 390px overflow: ${cmdCheck.overflow}px`);

  // 4. Reviewer run (#408).
  await openSection('#item/octo-org/example/408', 'runs', '[data-run-id="run-408-1"] .run-review-line');
  const revText = await browser.evalJs(`document.querySelector('.run-card').innerText`);
  assert.match(revText, /Ajustes pedidos/);
  assert.match(revText, /1 crítico · 1 alto · 2 médios · 1 baixo/);

  // 5. Timeout + diagnostics (#404).
  await browser.setViewport(1280, 900, false);
  await openSection('#item/octo-org/example/404', 'runs', '[data-run-id="run-404-1"] .run-details-summary');
  await browser.evalJs(`document.querySelector('[data-run-id="run-404-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.diag-wrap button')`);
  await browser.evalJs(`document.querySelector('.diag-wrap button').click()`);
  await browser.waitFor(`document.querySelector('.diag-pre')`);
  assert.match(await browser.evalJs(`document.querySelector('.diag-pre').textContent`), /SIGTERM sent/);

  // 6. Old run (#406).
  await openSection('#item/octo-org/example/406', 'runs', '[data-run-id="run-406-1"] .run-details-summary');
  await browser.evalJs(`document.querySelector('[data-run-id="run-406-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.body.innerText.includes('Esta execução é anterior ao histórico detalhado.')`);

  // 7. Endpoint error + retry (#407).
  await openSection('#item/octo-org/example/407', 'runs', '[data-run-id="run-407-1"] .run-details-summary');
  await browser.evalJs(`document.querySelector('[data-run-id="run-407-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.run-trace-body .run-note-crit')`);
  await post('/__dev/set-trace-error', { key: 'octo-org/example#407:run-407-1', clear: true });
  await browser.evalJs(`document.querySelector('.run-trace-body .run-note-crit button').click()`);
  await browser.waitFor(`document.querySelector('.run-trace-body')?.innerText.includes('Esta execução é anterior ao histórico detalhado.')`);

  // 8. Pull-request warning & cache token split ONLY inside details (#53).
  await setScenario('default');
  await openSection('#item/octo-org/billing-api/53', 'runs', '[data-run-id="run-53-1"] .run-details-summary');
  assert.equal(await browser.evalJs(`document.body.innerText.includes('excedeu a reserva de tokens')`), false);
  await browser.evalJs(`document.querySelector('[data-run-id="run-53-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('.run-warning-note')`);
  const prMeta = await browser.evalJs(`document.querySelector('.run-details-meta').innerText`);
  assert.match(prMeta, /Entrada: 6\.800 tokens \(4\.400 em cache\)/);
  assert.match(prMeta, /excedeu a reserva de tokens/);

  // 9. Runtime takeover notes.
  await setScenario('runtime');
  await openSection('#item/octo-org/example/101', 'runs', '.run-agent-note');
  const takeoverText = await browser.evalJs(`document.querySelector('[aria-labelledby="runs-heading"]').innerText`);
  assert.match(takeoverText, /Claude Code · anthropic/);
  assert.match(takeoverText, /Codex · openai/);
  assert.match(takeoverText, /Assumiu o trabalho de Claude Code[\s\S]*Motivo: O login foi recusado\./);
  assert.match(takeoverText, /guardado na branch/);
});

test('Live run opens at the top, polls every 3s, preserves step and focus, stops when finished', async () => {
  await setScenario('traces');
  await browser.setViewport(1280, 900, false);
  await openSection('#item/octo-org/example/405', 'runs', '.live-run-bar');
  await browser.waitFor(`document.querySelectorAll('.step-row').length === 4`);

  const firstRunId = await browser.evalJs(`document.querySelector('.run-card')?.dataset?.runId`);
  assert.equal(firstRunId, 'run-405-1', 'Running run must be first');

  await browser.evalJs(`(() => {
    const btn = document.querySelector('[data-step-key="run-405-1:3"] .step-toggle-btn');
    btn.click();
    btn.focus();
  })()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-405-1:3"] .step-output')`);

  await post('/__dev/advance-live-trace', {
    key: 'octo-org/example#405:run-405-1',
    step: {
      seq: 5,
      at: new Date().toISOString(),
      kind: 'tool',
      status: 'ok',
      tool: 'terminal',
      title: 'Executar novo teste ao vivo',
      command: 'npm test',
      output: 'All 12 tests passed',
      exit_code: 0,
      duration_ms: 910,
      input_tokens: 900,
      output_tokens: 300,
    },
  });
  await browser.waitFor(`document.querySelectorAll('.step-row').length === 5`, 5500);
  const preserved = await browser.evalJs(`({
    step3Open: Boolean(document.querySelector('[data-step-key="run-405-1:3"] .step-output')),
    focused: document.activeElement?.dataset?.focusKey || '',
  })`);
  assert.equal(preserved.step3Open, true);
  assert.equal(preserved.focused, 'step-toggle:run-405-1:3');

  await post('/__dev/advance-live-trace', {
    key: 'octo-org/example#405:run-405-1',
    finish: true,
    finalState: 'succeeded',
  });
  await browser.waitFor(`!document.querySelector('.live-run-bar')`, 5500);

  await browser.evalJs(`(() => {
    window.__tracePollCount = 0;
    const orig = window.fetch;
    window.fetch = (...args) => {
      if (String(args[0]).includes('/runs/run-405-1')) window.__tracePollCount += 1;
      return orig(...args);
    };
  })()`);
  await new Promise((r) => setTimeout(r, 3400));
  assert.equal(await browser.evalJs(`window.__tracePollCount`), 0);
});

test('Rounds, Description, History, TaskMetrics and hostile text across sections', async () => {
  await setScenario('task');
  await browser.setViewport(1280, 900, false);

  // Rounds: newest first (#607 has 2 rounds).
  await openSection('#item/octo-org/example/607', 'rounds', '.round-card');
  const roundsInfo = await browser.evalJs(`({
    order: Array.from(document.querySelectorAll('.round-card')).map((c) => Number(c.dataset.round)),
    text: document.querySelector('[aria-labelledby="rounds-heading"]').innerText,
    prHref: document.querySelector('.round-card[data-round="1"] a')?.getAttribute('href'),
  })`);
  assert.deepEqual(roundsInfo.order, [2, 1]);
  assert.match(roundsInfo.text, /Code review → Refinamento/);
  assert.match(roundsInfo.text, /Faltou o filtro por categoria\./);
  assert.match(roundsInfo.text, /Código mantido/);
  assert.match(roundsInfo.text, /Devolvida/);
  assert.equal(roundsInfo.prHref, 'https://github.com/octo-org/example/pull/77');

  // Single-round task (#601) shows that one round.
  await openSection('#item/octo-org/example/601', 'rounds', '.round-card');
  assert.equal(await browser.evalJs(`document.querySelectorAll('.round-card').length`), 1);

  // TaskMetrics (#601): 10 tiles including returns and readiness rounds, SVG bar with no inline style.
  await openSection('#item/octo-org/example/601', 'metrics', '#task-metrics-heading');
  const metricsInfo = await browser.evalJs(`({
    tiles: Array.from(document.querySelectorAll('.kpi-tile')).map((t) => t.querySelector('.kpi-label')?.textContent.trim()),
    rects: document.querySelectorAll('.time-svg rect').length,
    inlineStyles: document.querySelectorAll('#main-content [style]').length,
    stages: document.querySelectorAll('.stage-time-row').length,
  })`);
  assert.equal(metricsInfo.tiles.length, 10);
  assert.ok(metricsInfo.tiles.includes('Devoluções'));
  assert.ok(metricsInfo.tiles.includes('Rodadas de prontidão'));
  assert.equal(metricsInfo.rects, 4);
  assert.equal(metricsInfo.inlineStyles, 0);
  assert.equal(metricsInfo.stages, 2);

  // Description (#606): strips plan block, renders markdown via ref.
  await openSection('#item/octo-org/example/606', 'description', '#desc-heading');
  const descText = await browser.evalJs(`document.querySelector('[aria-labelledby="desc-heading"]').innerText`);
  assert.match(descText, /Receber pagamentos por Pix/);
  assert.equal(descText.includes('aitown:plan'), false, 'Generated plan block must be stripped');
  assert.equal(descText.includes('{"parts":[]}'), false);

  // Related task on board (#609 -> #610) opens inside dashboard.
  await openSection('#item/octo-org/example/609', 'description', '[data-focus-key="related:octo-org/example#610"]');
  await browser.evalJs(`document.querySelector('[data-focus-key="related:octo-org/example#610"]').click()`);
  await browser.waitFor(`window.location.hash.includes('610')`);

  // History (#601).
  await openSection('#item/octo-org/example/601', 'history', '#history-heading');
  const histText = await browser.evalJs(`document.querySelector('[aria-labelledby="history-heading"]').innerText`);
  assert.match(histText, /Movido/);
  assert.match(histText, /Item em desenvolvimento\./);

  // Hostile text in task scenario (#611).
  await browser.evalJs(`window.__xss = undefined`);
  for (const section of ['conversation', 'runs', 'description', 'history']) {
    await openSection('#item/octo-org/example/611', section, '#main-content');
    const audit = await browser.evalJs(`({
      xss: window.__xss,
      dangerous: document.querySelectorAll('#main-content script, #main-content iframe').length,
      badLinks: Array.from(document.querySelectorAll('#main-content a')).filter((a) => !a.href.startsWith('https://')).length,
    })`);
    assert.equal(audit.xss, undefined, `XSS on #611 ${section}`);
    assert.equal(audit.dangerous, 0, `Dangerous node on #611 ${section}`);
    assert.equal(audit.badLinks, 0, `Unsafe link on #611 ${section}`);
  }

  // Hostile trace text in malicious scenario (#666).
  await setScenario('malicious');
  await browser.evalJs(`window.__xss = undefined`);
  await openSection('#item/octo-org/example/666', 'runs', '[data-run-id="run-xss-1"] .run-details-summary');
  await browser.evalJs(`document.querySelector('[data-run-id="run-xss-1"] .run-details-summary').click()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-xss-1:2"] .step-toggle-btn')`);
  await browser.evalJs(`document.querySelector('[data-step-key="run-xss-1:2"] .step-toggle-btn').click()`);
  await browser.waitFor(`document.querySelector('[data-step-key="run-xss-1:2"] .step-output')`);
  const traceAudit = await browser.evalJs(`(() => {
    const timeline = document.querySelector('[data-timeline-run="run-xss-1"]');
    const text = timeline.innerText;
    return {
      xss: window.__xss,
      links: timeline.querySelectorAll('a').length,
      dangerous: timeline.querySelectorAll('script, iframe, img, svg[onload], object').length,
      hasAnsi: /\\x1b/.test(text),
      hasBidi: /[\\u202a-\\u202e\\u2066-\\u2069]/.test(text),
      hasCtrl: /[\\x00-\\x08\\x0b\\x0c\\x0e-\\x1f\\x7f]/.test(text),
      hasPlainUrl: text.includes('https://example.com/nao-deve-virar-link'),
    };
  })()`);
  assert.equal(traceAudit.xss, undefined);
  assert.equal(traceAudit.links, 0);
  assert.equal(traceAudit.dangerous, 0);
  assert.equal(traceAudit.hasAnsi, false);
  assert.equal(traceAudit.hasBidi, false);
  assert.equal(traceAudit.hasCtrl, false);
  assert.equal(traceAudit.hasPlainUrl, true);

  assert.deepEqual(await browser.evalJs(`window.__taskRunsCsp || []`), []);
  assert.deepEqual(browser.pageErrors, []);
});

test('Responsive overflow check in dark and light themes at 390, 768, 1024 and 1440 px', async () => {
  await setScenario('task');
  for (const theme of ['dark', 'light']) {
    await browser.evalJs(`
      localStorage.setItem('factory_dashboard_theme', '${theme}');
      document.documentElement.setAttribute('data-theme', '${theme}');
    `);
    for (const section of ['', 'conversation', 'runs', 'rounds', 'description', 'history', 'metrics']) {
      await openRoute(`#item/octo-org/example/601${section ? `/${section}` : ''}`);
      await browser.waitFor(`document.querySelector('#main-content')`);
      for (const [w, h, mobile] of [
        [390, 844, true],
        [768, 1024, false],
        [1024, 768, false],
        [1440, 900, false],
      ]) {
        await browser.setViewport(w, h, mobile);
        await new Promise((r) => setTimeout(r, 60));
        const overflow = await browser.evalJs(`document.documentElement.scrollWidth - window.innerWidth`);
        assert.ok(overflow <= 0, `Overflow ${overflow}px on ${section || 'floor'} at ${w}px (${theme})`);
      }
    }
  }
  assert.deepEqual(await browser.evalJs(`window.__taskRunsCsp || []`), []);
  assert.deepEqual(browser.pageErrors, []);
});
