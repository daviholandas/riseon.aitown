// Minimal zero-dependency Chrome DevTools Protocol (CDP) driver for headless Chrome.
// Uses Node 22+ built-in WebSocket and fetch.

import { spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

function findChrome() {
  const candidates = [
    process.env.CHROME_BIN,
    '/usr/bin/google-chrome-stable',
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
    '/usr/bin/brave',
  ].filter(Boolean);
  for (const bin of candidates) {
    if (fs.existsSync(bin)) return bin;
  }
  throw new Error('No Chromium/Chrome binary found. Set CHROME_BIN.');
}

// Chrome picks a free port and writes it to this file, so parallel browsers never collide.
function readDebuggerPort(userDataDir) {
  try {
    const [port] = fs.readFileSync(path.join(userDataDir, 'DevToolsActivePort'), 'utf8').split('\n');
    return Number(port) || 0;
  } catch {
    return 0;
  }
}

async function waitForDebuggerUrl(proc, userDataDir, timeoutMs = 60_000) {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    if (proc.exitCode !== null || proc.signalCode !== null) {
      throw new Error(`Chrome stopped before it was ready (${proc.signalCode ?? proc.exitCode}).`);
    }
    const port = readDebuggerPort(userDataDir);
    try {
      const res = port ? await fetch(`http://127.0.0.1:${port}/json/list`) : null;
      if (res?.ok) {
        const targets = await res.json();
        const page = targets.find((t) => t.type === 'page' && t.webSocketDebuggerUrl);
        if (page) return page.webSocketDebuggerUrl;
      }
    } catch {
      // retry
    }
    await new Promise((r) => setTimeout(r, 150));
  }
  throw new Error('Timed out waiting for Chrome DevTools endpoint.');
}

export async function launchBrowser() {
  const chromeBin = findChrome();
  const userDataDir = fs.mkdtempSync(path.join(os.tmpdir(), 'factory-dash-chrome-'));

  const proc = spawn(
    chromeBin,
    [
      '--headless=new',
      '--no-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--disable-extensions',
      '--remote-debugging-port=0',
      `--user-data-dir=${userDataDir}`,
      'about:blank',
    ],
    { stdio: 'ignore' },
  );

  let ws;
  let nextId = 1;
  const pending = new Map();
  const eventListeners = new Map();

  try {
    const wsUrl = await waitForDebuggerUrl(proc, userDataDir);
    ws = new WebSocket(wsUrl);
    await new Promise((resolve, reject) => {
      ws.addEventListener('open', resolve, { once: true });
      ws.addEventListener('error', reject, { once: true });
    });

    ws.addEventListener('message', (ev) => {
      const msg = JSON.parse(String(ev.data));
      if (msg.id && pending.has(msg.id)) {
        const { resolve, reject } = pending.get(msg.id);
        pending.delete(msg.id);
        if (msg.error) reject(new Error(msg.error.message || JSON.stringify(msg.error)));
        else resolve(msg.result);
      } else if (msg.method && eventListeners.has(msg.method)) {
        for (const fn of eventListeners.get(msg.method)) fn(msg.params);
      }
    });
  } catch (err) {
    proc.kill('SIGKILL');
    fs.rmSync(userDataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 });
    throw err;
  }

  function send(method, params = {}) {
    const id = nextId++;
    return new Promise((resolve, reject) => {
      pending.set(id, { resolve, reject });
      ws.send(JSON.stringify({ id, method, params }));
    });
  }

  function on(method, fn) {
    if (!eventListeners.has(method)) eventListeners.set(method, new Set());
    eventListeners.get(method).add(fn);
  }

  await send('Page.enable');
  await send('Runtime.enable');
  await send('Console.enable');
  await send('Network.enable');

  const consoleErrors = [];
  const pageErrors = [];

  on('Runtime.exceptionThrown', (params) => {
    pageErrors.push(params.exceptionDetails?.text || 'Uncaught exception');
  });
  on('Runtime.consoleAPICalled', (params) => {
    if (params.type === 'error') {
      const text = (params.args || []).map((a) => a.value ?? a.description ?? '').join(' ');
      consoleErrors.push(text);
    }
  });

  return {
    consoleErrors,
    pageErrors,
    send,
    on,
    async setViewport(width, height, mobile = false) {
      await send('Emulation.setDeviceMetricsOverride', {
        width,
        height,
        deviceScaleFactor: mobile ? 2 : 1,
        mobile,
      });
      // The page learns of the new width at its next frame. A click before that acts on the former layout.
      await this.evalJs('new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(() => done(true))))');
    },
    async goto(url) {
      let handler;
      let timer;
      const loaded = new Promise((resolve, reject) => {
        handler = resolve;
        on('Page.loadEventFired', handler);
        timer = setTimeout(() => reject(new Error(`Navigation to ${url} timed out after 15 seconds`)), 15000);
      });
      try {
        await Promise.all([send('Page.navigate', { url }), loaded]);
      } finally {
        clearTimeout(timer);
        eventListeners.get('Page.loadEventFired')?.delete(handler);
      }
    },
    async evalJs(expression) {
      const res = await send('Runtime.evaluate', {
        expression,
        awaitPromise: true,
        returnByValue: true,
      });
      if (res.exceptionDetails) {
        throw new Error(res.exceptionDetails.exception?.description || res.exceptionDetails.text);
      }
      return res.result?.value;
    },
    async waitFor(predicateJs, timeoutMs = 8000) {
      const start = Date.now();
      while (Date.now() - start < timeoutMs) {
        const ok = await this.evalJs(`Boolean(${predicateJs})`);
        if (ok) return;
        await new Promise((r) => setTimeout(r, 80));
      }
      throw new Error(`Timed out waiting for: ${predicateJs}`);
    },
    async screenshot(filePath, fullPage = true) {
      let clip;
      if (fullPage) {
        const metrics = await send('Page.getLayoutMetrics');
        const contentSize = metrics.cssContentSize || metrics.contentSize;
        clip = {
          x: 0,
          y: 0,
          width: Math.ceil(contentSize.width),
          height: Math.min(Math.ceil(contentSize.height), 4500),
          scale: 1,
        };
      }
      const { data } = await send('Page.captureScreenshot', {
        format: 'png',
        captureBeyondViewport: fullPage,
        ...(clip ? { clip } : {}),
      });
      fs.mkdirSync(path.dirname(filePath), { recursive: true });
      fs.writeFileSync(filePath, Buffer.from(data, 'base64'));
    },
    async close() {
      try {
        ws.close();
      } catch {
        // ignore
      }
      proc.kill('SIGTERM');
      await new Promise((r) => setTimeout(r, 150));
      try {
        proc.kill('SIGKILL');
      } catch {
        // ignore
      }
      fs.rmSync(userDataDir, { recursive: true, force: true, maxRetries: 5, retryDelay: 100 });
    },
  };
}
