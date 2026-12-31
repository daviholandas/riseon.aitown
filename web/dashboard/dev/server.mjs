#!/usr/bin/env node
// Local mock server for web/dashboard/ implementing BOARD-CONTRACT.md with strict CSP.
// Zero external dependencies (Node stdlib only). Not included in production image.

import http from 'node:http';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createScenarioState } from './fixtures.mjs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const WEB_ROOT = path.resolve(__dirname, '..');

const DEV_PASSWORD = process.env.FACTORY_DEV_PASSWORD || 'factory-dev';
const SESSION_TOKEN = 'dev-factory-session-token';
const contentVersion = (item) => createHash('sha256').update(`${item.title}\0${item.body_markdown || ''}`).digest('hex');

const STRICT_CSP = [
  "default-src 'none'",
  "script-src 'self'",
  "style-src 'self'",
  "style-src-attr 'none'",
  "img-src 'self' data:",
  "connect-src 'self'",
  "font-src 'self'",
  "base-uri 'none'",
  "form-action 'self'",
  "frame-ancestors 'none'",
  "object-src 'none'",
].join('; ');

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.json': 'application/json; charset=utf-8',
  '.png': 'image/png',
};

const NEXT_ALLOWED = {
  backlog: ['refining'],
  refining: ['backlog', 'ready'],
  ready: ['backlog', 'in-progress'],
  'in-progress': ['backlog', 'ready', 'review'],
  review: ['in-progress'],
  'pull-request': [],
  staging: ['backlog', 'done'],
  done: [],
};

export function createMockServer({ scenario = 'default', autoAuth = false } = {}) {
  let db = createScenarioState(scenario);
  let generatedAt = new Date().toISOString();
  let failedLogins = 0;
  let nextIssueNumber = 900;
  let sessionRevoked = false;
  let boardDelayQueue = [];
  let actionControl = { delayMs: 0, errorStatus: 0, errorMessage: '', count: 0 };
  const sseClients = new Set();

  function broadcastBoard() {
    generatedAt = new Date().toISOString();
    const payload = `event: board\ndata: ${JSON.stringify({ generated_at: generatedAt })}\n\n`;
    for (const res of sseClients) {
      try {
        res.write(payload);
      } catch {
        sseClients.delete(res);
      }
    }
  }

  const keepaliveTimer = setInterval(() => {
    for (const res of sseClients) {
      try {
        res.write(': keepalive\n\n');
      } catch {
        sseClients.delete(res);
      }
    }
  }, 25_000);
  keepaliveTimer.unref();

  function stripDetailFields(item) {
    const { body_markdown, runs, events, ...summary } = item;
    return { ...summary, content_version: contentVersion(item) };
  }

  function sendJson(res, status, data, extraHeaders = {}) {
    const body = data === null ? '' : JSON.stringify(data);
    res.writeHead(status, {
      'Content-Type': 'application/json; charset=utf-8',
      'Cache-Control': 'no-store',
      'X-Content-Type-Options': 'nosniff',
      ...extraHeaders,
    });
    res.end(body);
  }

  function readJsonBody(req) {
    return new Promise((resolve, reject) => {
      const chunks = [];
      let total = 0;
      req.on('data', (chunk) => {
        total += chunk.length;
        if (total > 1_000_000) {
          reject(new Error('payload too large'));
          req.destroy();
          return;
        }
        chunks.push(chunk);
      });
      req.on('end', () => {
        const raw = Buffer.concat(chunks).toString('utf8');
        if (!raw) {
          resolve({});
          return;
        }
        try {
          resolve(JSON.parse(raw));
        } catch {
          reject(new Error('invalid json'));
        }
      });
      req.on('error', reject);
    });
  }

  function isAuthenticated(req) {
    if (sessionRevoked) return false;
    if (autoAuth) return true;
    const cookie = req.headers.cookie || '';
    return cookie.split(';').some((part) => part.trim() === `factory_session=${SESSION_TOKEN}`);
  }

  function checkWriteHeaders(req) {
    const ct = (req.headers['content-type'] || '').toLowerCase();
    if (!ct.includes('application/json')) return false;
    const origin = req.headers.origin;
    if (origin) {
      try {
        const u = new URL(origin);
        if (u.host !== req.headers.host) return false;
      } catch {
        return false;
      }
    }
    return true;
  }

  const server = http.createServer(async (req, res) => {
    const url = new URL(req.url, `http://${req.headers.host || '127.0.0.1'}`);
    const pathname = url.pathname;

    // Health check (unauthenticated)
    if (req.method === 'GET' && pathname === '/healthz') {
      sendJson(res, 200, { ok: true });
      return;
    }

    // Dev-only scenario switcher
    if (req.method === 'POST' && pathname === '/__dev/scenario') {
      try {
        const body = await readJsonBody(req);
        db = createScenarioState(body.scenario || 'default');
        failedLogins = 0;
        sessionRevoked = false;
        boardDelayQueue = [];
        actionControl = { delayMs: 0, errorStatus: 0, errorMessage: '', count: 0 };
        broadcastBoard();
        sendJson(res, 200, { ok: true, scenario: body.scenario || 'default' });
      } catch {
        sendJson(res, 400, { error: 'Requisição inválida.' });
      }
      return;
    }

    if (req.method === 'POST' && pathname === '/__dev/trigger-sse') {
      try {
        const body = await readJsonBody(req);
        if (body.mutateTitle && db.items[0]) {
          db.items[0].title = String(body.mutateTitle);
        }
      } catch {
        // ignore optional body
      }
      broadcastBoard();
      sendJson(res, 200, { ok: true, generated_at: generatedAt });
      return;
    }

    // Dev-only: drop all active SSE connections and optionally mutate data while offline
    if (req.method === 'POST' && pathname === '/__dev/drop-sse') {
      try {
        const body = await readJsonBody(req);
        for (const client of sseClients) client.end();
        sseClients.clear();
        if (body.mutateTitle && db.items[0]) {
          db.items[0].title = String(body.mutateTitle);
          generatedAt = new Date().toISOString();
        }
      } catch {
        // ignore
      }
      sendJson(res, 200, { ok: true });
      return;
    }

    // Dev-only: revoke session mid-flight and drop SSE
    if (req.method === 'POST' && pathname === '/__dev/expire-session') {
      sessionRevoked = true;
      for (const client of sseClients) client.end();
      sseClients.clear();
      sendJson(res, 200, { ok: true });
      return;
    }

    // Dev-only: delay or fail mutating item actions to test pending UI and rollback
    if (req.method === 'POST' && pathname === '/__dev/action-control') {
      try {
        const body = await readJsonBody(req);
        if (body.reset) {
          actionControl = { delayMs: 0, errorStatus: 0, errorMessage: '', count: 0 };
        } else {
          if (typeof body.delayMs === 'number') actionControl.delayMs = body.delayMs;
          if (typeof body.errorStatus === 'number') actionControl.errorStatus = body.errorStatus;
          if (typeof body.errorMessage === 'string') actionControl.errorMessage = body.errorMessage;
        }
        sendJson(res, 200, { ok: true, ...actionControl });
      } catch {
        sendJson(res, 400, { error: 'Requisição inválida.' });
      }
      return;
    }

    if (req.method === 'GET' && pathname === '/__dev/action-control') {
      sendJson(res, 200, { ...actionControl });
      return;
    }

    // Dev-only: queue custom delays/snapshots for subsequent GET /api/v1/board calls
    if (req.method === 'POST' && pathname === '/__dev/queue-board-responses') {
      try {
        const body = await readJsonBody(req);
        boardDelayQueue = Array.isArray(body.responses) ? body.responses : [];
        sendJson(res, 200, { ok: true });
      } catch {
        sendJson(res, 400, { error: 'Requisição inválida.' });
      }
      return;
    }

    // Dev-only: append a step or finish a live run trace
    if (req.method === 'POST' && pathname === '/__dev/advance-live-trace') {
      try {
        const body = await readJsonBody(req);
        const key = String(body.key || '');
        const trace = db.traces && db.traces[key];
        if (!trace) {
          sendJson(res, 404, { error: 'Trace não encontrado.' });
          return;
        }
        const [itemRef, runId] = key.split(':');
        const [repo, numStr] = itemRef.split('#');
        const item = db.items.find((it) => it.repo === repo && it.number === Number(numStr));
        const run = item && Array.isArray(item.runs) ? item.runs.find((r) => r.id === runId) : null;
        if (body.step) {
          for (const st of trace.steps) {
            if (st.status === 'running') st.status = 'ok';
          }
          trace.steps.push(body.step);
          if (run && typeof body.step.input_tokens === 'number') {
            run.input_tokens = (run.input_tokens || 0) + body.step.input_tokens;
          }
          if (run && typeof body.step.output_tokens === 'number') {
            run.output_tokens = (run.output_tokens || 0) + body.step.output_tokens;
          }
        }
        if (body.finish === true) {
          trace.live = false;
          for (const st of trace.steps) {
            if (st.status === 'running') st.status = 'ok';
          }
          if (run) {
            run.state = body.finalState || 'succeeded';
            run.finished_at = new Date().toISOString();
          }
          if (item && item.run && item.run.id === runId && run) {
            item.run = { ...run };
          }
        }
        sendJson(res, 200, { ok: true, live: trace.live, steps: trace.steps.length });
      } catch {
        sendJson(res, 400, { error: 'Requisição inválida.' });
      }
      return;
    }

    // Dev-only: clear or set a simulated HTTP error on a run trace endpoint
    if (req.method === 'POST' && pathname === '/__dev/set-trace-error') {
      try {
        const body = await readJsonBody(req);
        const key = String(body.key || '');
        db.traceErrors = db.traceErrors || {};
        if (body.clear) {
          delete db.traceErrors[key];
        } else {
          db.traceErrors[key] = {
            status: Number(body.status) || 502,
            error: String(body.error || 'Erro temporário no histórico.'),
          };
        }
        sendJson(res, 200, { ok: true });
      } catch {
        sendJson(res, 400, { error: 'Requisição inválida.' });
      }
      return;
    }

    // Login (unauthenticated)
    if (req.method === 'POST' && pathname === '/api/v1/login') {
      if (!checkWriteHeaders(req)) {
        sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
        return;
      }
      if (failedLogins >= 5) {
        sendJson(res, 429, { error: 'Muitas tentativas inválidas. Aguarde antes de tentar novamente.' });
        return;
      }
      try {
        const body = await readJsonBody(req);
        if (body.password === DEV_PASSWORD) {
          failedLogins = 0;
          sessionRevoked = false;
          res.writeHead(204, {
            'Set-Cookie': `factory_session=${SESSION_TOKEN}; HttpOnly; SameSite=Strict; Path=/`,
            'Cache-Control': 'no-store',
          });
          res.end();
        } else {
          failedLogins += 1;
          sendJson(res, 401, { error: 'Senha incorreta.' });
        }
      } catch {
        sendJson(res, 400, { error: 'Corpo JSON inválido.' });
      }
      return;
    }

    // API routes require session
    if (pathname.startsWith('/api/v1/')) {
      if (!isAuthenticated(req)) {
        sendJson(res, 401, { error: 'Sessão necessária. Faça login novamente.' });
        return;
      }

      if (req.method === 'POST' && pathname === '/api/v1/logout') {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        res.writeHead(204, {
          'Set-Cookie': 'factory_session=; HttpOnly; SameSite=Strict; Path=/; Max-Age=0',
          'Cache-Control': 'no-store',
        });
        res.end();
        return;
      }

      if (req.method === 'GET' && pathname === '/api/v1/stream') {
        res.writeHead(200, {
          'Content-Type': 'text/event-stream; charset=utf-8',
          'Cache-Control': 'no-cache',
          Connection: 'keep-alive',
        });
        res.write(': connected\n\n');
        sseClients.add(res);
        req.on('close', () => sseClients.delete(res));
        return;
      }

      if (req.method === 'GET' && pathname === '/api/v1/board') {
        const queued = boardDelayQueue.shift();
        const payload = {
          generated_at: generatedAt,
          github_ok: db.github_ok,
          stale: db.stale,
          items: db.items.map(stripDetailFields),
        };
        if (queued && queued.titleOverride && payload.items[0]) {
          payload.items[0] = { ...payload.items[0], title: String(queued.titleOverride) };
        }
        const delayMs = queued && Number(queued.delayMs) > 0 ? Number(queued.delayMs) : 0;
        if (delayMs > 0) {
          res.writeHead(200, {
            'Content-Type': 'application/json; charset=utf-8',
            'Cache-Control': 'no-store',
            'X-Content-Type-Options': 'nosniff',
          });
          res.flushHeaders();
          setTimeout(() => res.end(JSON.stringify(payload)), delayMs);
        } else {
          sendJson(res, 200, payload);
        }
        return;
      }

      if (req.method === 'GET' && pathname === '/api/v1/projects') {
        sendJson(res, 200, { projects: db.projects });
        return;
      }

      if (req.method === 'GET' && pathname === '/api/v1/agents') {
        if (db.forceEndpointError) {
          sendJson(res, 502, { error: 'Despachante indisponível no momento.' });
          return;
        }
        sendJson(res, 200, { agents: db.agents });
        return;
      }

      if (req.method === 'GET' && pathname === '/api/v1/models') {
        sendJson(res, 200, db.models || { warning: '', slot_busy: false, kilo_allowed_owners: [], roles: [], catalog: { providers: [] } });
        return;
      }

      if (req.method === 'POST' && pathname === '/api/v1/models/refresh') {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        if (db.models?.catalog) {
          db.models.catalog.fetched_at = new Date().toISOString();
          db.models.catalog.cached = false;
        }
        sendJson(res, 200, db.models);
        return;
      }

      const modelTestMatch = pathname.match(/^\/api\/v1\/models\/([^/]+)\/test$/);
      if (req.method === 'POST' && modelTestMatch) {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const roleId = decodeURIComponent(modelTestMatch[1]);
        const roleCfg = db.models?.roles?.find((r) => r.role === roleId);
        if (!roleCfg) {
          sendJson(res, 404, { error: 'Papel não encontrado.' });
          return;
        }
        if (db.models.slot_busy) {
          sendJson(res, 409, { error: 'Há uma execução em andamento ocupando a única vaga. Aguarde ela terminar para testar os modelos.' });
          return;
        }
        const body = await readJsonBody(req);
        const entries = Array.isArray(body.models) ? body.models : [];
        if (entries.length < 1 || entries.length > 4) {
          sendJson(res, 400, { error: 'Escolha entre 1 e 4 modelos.' });
          return;
        }
        const nowMs = Date.now();
        const results = entries.map((entry, idx) => {
          if (entry.model.includes('quota')) {
            return { provider: entry.provider, model: entry.model, status: 'quota', label: 'cota esgotada', latency_ms: 410, retry_at: new Date(nowMs + 3600_000).toISOString() };
          }
          if (entry.model.includes('login')) {
            return { provider: entry.provider, model: entry.model, status: 'login', label: 'login vencido', latency_ms: 290, retry_at: null };
          }
          if (entry.model.includes('missing')) {
            return { provider: entry.provider, model: entry.model, status: 'unknown_model', label: 'modelo inexistente ou sem acesso', latency_ms: 330, retry_at: null };
          }
          if (entry.provider === 'minimax') {
            return { provider: entry.provider, model: entry.model, status: 'quota', label: 'cota esgotada', latency_ms: 460, retry_at: new Date(nowMs + 7200_000).toISOString() };
          }
          return { provider: entry.provider, model: entry.model, status: 'ok', label: 'respondeu', latency_ms: 380 + idx * 140, retry_at: null };
        });
        sendJson(res, 200, {
          role: roleId,
          tested_at: new Date().toISOString(),
          all_ok: results.every((r) => r.status === 'ok'),
          results,
        });
        return;
      }

      const modelRoleMatch = pathname.match(/^\/api\/v1\/models\/([^/]+)$/);
      if (modelRoleMatch && (req.method === 'PUT' || req.method === 'DELETE')) {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const roleId = decodeURIComponent(modelRoleMatch[1]);
        const roleCfg = db.models?.roles?.find((r) => r.role === roleId);
        if (!roleCfg) {
          sendJson(res, 404, { error: 'Papel não encontrado.' });
          return;
        }
        const body = await readJsonBody(req);
        if (req.method === 'DELETE') {
          if (body.version !== undefined && body.version !== roleCfg.version) {
            sendJson(res, 409, { error: 'Os modelos deste papel foram alterados em outra aba ou sessão. Atualize a tela antes de restaurar.' });
            return;
          }
          roleCfg.current = roleCfg.default.map((e) => ({ ...e }));
          roleCfg.customized = false;
          roleCfg.version += 1;
          roleCfg.changed_at = new Date().toISOString();
          sendJson(res, 200, db.models);
          return;
        }
        if (typeof body.version !== 'number') {
          sendJson(res, 400, { error: 'Informe a versão atual da configuração para salvar.' });
          return;
        }
        if (body.version !== roleCfg.version) {
          sendJson(res, 409, { error: 'Os modelos deste papel foram alterados em outra aba ou sessão. Atualize a tela antes de salvar.' });
          return;
        }
        const entries = Array.isArray(body.models) ? body.models : [];
        if (entries.length < 1 || entries.length > 4) {
          sendJson(res, 400, { error: 'Escolha entre 1 e 4 modelos.' });
          return;
        }
        for (const entry of entries) {
          if (!roleCfg.allowed_providers.includes(entry.provider)) {
            sendJson(res, 400, { error: roleId === 'reviewer' ? 'Para manter o Reviewer independente do Lead e do Engineer, apenas Z.AI e Kilo são permitidos.' : 'Provedor não permitido para este papel.' });
            return;
          }
          if (entry.provider === 'kilo') {
            const [owner, name] = String(entry.model).toLowerCase().split('/');
            if (!name || !db.models.kilo_allowed_owners.includes(owner)) {
              sendJson(res, 400, { error: `Modelo fora da lista permitida do Kilo (${db.models.kilo_allowed_owners.join(', ')}).` });
              return;
            }
          }
          if (entry.provider === 'zai' && !String(entry.model).toLowerCase().startsWith('glm-')) {
            sendJson(res, 400, { error: 'Para Z.AI, o modelo precisa começar com "glm-".' });
            return;
          }
        }
        roleCfg.current = entries.map((e) => ({ provider: e.provider, model: e.model }));
        roleCfg.customized = true;
        roleCfg.version += 1;
        roleCfg.changed_at = new Date().toISOString();
        sendJson(res, 200, db.models);
        return;
      }

      if (req.method === 'GET' && pathname === '/api/v1/metrics') {
        if (db.forceEndpointError) {
          sendJson(res, 503, { error: 'Falha ao consultar VictoriaMetrics.' });
          return;
        }
        sendJson(res, 200, db.metrics);
        return;
      }

      if (req.method === 'POST' && pathname === '/api/v1/items') {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        try {
          const body = await readJsonBody(req);
          if (!body.repo || !body.title || !String(body.title).trim()) {
            sendJson(res, 400, { error: 'Projeto e título são obrigatórios.' });
            return;
          }
          nextIssueNumber += 1;
          const nowIso = new Date().toISOString();
          const newItem = {
            repo: String(body.repo),
            number: nextIssueNumber,
            title: String(body.title).trim(),
            url: `https://github.com/${body.repo}/issues/${nextIssueNumber}`,
            type: body.type || 'feature',
            stage: 'backlog',
            priority: body.priority || 'medium',
            blocked: false,
            blocked_reason: null,
            sensitive: false,
            needs_owner: false,
            owner_action: null,
            removed: false,
            created_at: nowIso,
            updated_at: nowIso,
            stage_since: nowIso,
            author: 'owner',
            pr: null,
            production_pr_url: null,
            run: null,
            allowed_moves: NEXT_ALLOWED.backlog,
            body_markdown: String(body.body || ''),
            runs: [],
            events: [{ at: nowIso, kind: 'moved', text: 'Item criado pelo dono no painel.', url: null }],
          };
          db.items.unshift(newItem);
          broadcastBoard();
          sendJson(res, 201, stripDetailFields(newItem));
        } catch {
          sendJson(res, 400, { error: 'JSON inválido.' });
        }
        return;
      }

      // Run trace endpoint: GET /api/v1/items/{owner}/{repo}/{number}/runs/{run_id}
      const traceMatch = pathname.match(/^\/api\/v1\/items\/([^/]+)\/([^/]+)\/(\d+)\/runs\/([^/]+)$/);
      if (traceMatch && req.method === 'GET') {
        const repo = `${decodeURIComponent(traceMatch[1])}/${decodeURIComponent(traceMatch[2])}`;
        const number = Number(traceMatch[3]);
        const runId = decodeURIComponent(traceMatch[4]);
        const item = db.items.find((it) => it.repo === repo && it.number === number);
        if (!item) {
          sendJson(res, 404, { error: 'Item não encontrado.' });
          return;
        }
        const run =
          (Array.isArray(item.runs) && item.runs.find((r) => r.id === runId)) ||
          (item.run && item.run.id === runId ? item.run : null);
        if (!run) {
          sendJson(res, 404, { error: 'Execução não encontrada para este item.' });
          return;
        }
        const tKey = `${repo}#${number}:${runId}`;
        if (db.traceErrors && db.traceErrors[tKey]) {
          const simErr = db.traceErrors[tKey];
          sendJson(res, simErr.status || 502, { error: simErr.error || 'Erro ao carregar histórico.' });
          return;
        }
        const trace = db.traces && db.traces[tKey];
        if (!trace) {
          sendJson(res, 200, {
            run,
            live: false,
            available: false,
            truncated: false,
            steps: [],
            diagnostics: '',
          });
          return;
        }
        sendJson(res, 200, {
          run,
          live: Boolean(trace.live),
          available: trace.available !== false,
          truncated: Boolean(trace.truncated),
          steps: trace.available === false ? [] : (trace.steps || []),
          diagnostics: trace.diagnostics || '',
        });
        return;
      }

      // Item detail & actions: /api/v1/items/{owner}/{repo}/{number}[/move|/retry|/stop]
      const itemMatch = pathname.match(/^\/api\/v1\/items\/([^/]+)\/([^/]+)\/(\d+)(?:\/(move|retry|stop))?$/);
      if (itemMatch) {
        const repo = `${decodeURIComponent(itemMatch[1])}/${decodeURIComponent(itemMatch[2])}`;
        const number = Number(itemMatch[3]);
        const action = itemMatch[4] || null;
        const item = db.items.find((it) => it.repo === repo && it.number === number);

        if (!item) {
          sendJson(res, 404, { error: 'Item não encontrado.' });
          return;
        }

        if (req.method === 'GET' && !action) {
          sendJson(res, 200, { ...item, content_version: contentVersion(item) });
          return;
        }

        if (req.method === 'POST' && action) {
          if (!checkWriteHeaders(req)) {
            sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
            return;
          }
          actionControl.count += 1;
          if (actionControl.delayMs > 0) {
            await new Promise((r) => setTimeout(r, actionControl.delayMs));
          }
          if (actionControl.errorStatus > 0) {
            sendJson(res, actionControl.errorStatus, {
              error: actionControl.errorMessage || 'Erro simulado na ação.',
            });
            return;
          }
          if (action === 'move') {
            try {
              const body = await readJsonBody(req);
              if (body.to === 'ready' && item.owner_action === 'approve_spec' && body.content_version !== contentVersion(item)) {
                sendJson(res, 409, {
                  error: 'O texto do item mudou ou ainda precisa ser lido. Leia a versão atual antes de aprovar.',
                  item: stripDetailFields(item),
                });
                return;
              }
              if (db.forceConflictOnMove) {
                item.stage = 'in-progress';
                item.allowed_moves = NEXT_ALLOWED['in-progress'];
                sendJson(res, 409, {
                  error: 'O item já mudou de etapa no GitHub antes desta ação.',
                  item: stripDetailFields(item),
                });
                return;
              }
              if (body.from !== item.stage) {
                sendJson(res, 409, {
                  error: `Conflito: o item não está mais em "${body.from}".`,
                  item: stripDetailFields(item),
                });
                return;
              }
              if (!Array.isArray(item.allowed_moves) || !item.allowed_moves.includes(body.to)) {
                sendJson(res, 409, {
                  error: `Transição de "${item.stage}" para "${body.to}" não é permitida.`,
                  item: stripDetailFields(item),
                });
                return;
              }
              const nowIso = new Date().toISOString();
              item.stage = body.to;
              item.updated_at = nowIso;
              item.stage_since = nowIso;
              item.allowed_moves = NEXT_ALLOWED[body.to] || [];
              if (body.to === 'ready' && item.owner_action === 'approve_spec') {
                item.needs_owner = false;
                item.owner_action = null;
              }
              item.events = item.events || [];
              item.events.unshift({
                at: nowIso,
                kind: 'moved',
                text: `Movido de ${body.from} para ${body.to} pelo dono.`,
                url: null,
              });
              broadcastBoard();
              sendJson(res, 200, stripDetailFields(item));
            } catch {
              sendJson(res, 400, { error: 'JSON inválido.' });
            }
            return;
          }

          if (action === 'retry') {
            const latestRun = item.run;
            let body = {};
            try {
              body = (await readJsonBody(req)) || {};
            } catch {
              sendJson(res, 400, { error: 'JSON inválido.' });
              return;
            }
            if (item.owner_action === 'accept_history') {
              // Mirrors the dispatcher: an undeterminable label history is only cleared by an explicit acceptance.
              if (body.accept_history !== true) {
                sendJson(res, 409, {
                  error: 'O histórico de labels desta issue não pôde ser determinado. Confirme com accept_history.',
                });
                return;
              }
              const acceptedAt = new Date().toISOString();
              item.blocked = false;
              item.blocked_reason = null;
              item.needs_owner = false;
              item.owner_action = null;
              item.updated_at = acceptedAt;
              item.events = [
                { at: acceptedAt, kind: 'comment', text: 'Histórico de labels aceito pelo dono.', url: null },
                ...(item.events || []),
              ];
              broadcastBoard();
              sendJson(res, 202, stripDetailFields(item));
              return;
            }
            if (!item.blocked && (!latestRun || latestRun.state !== 'failed')) {
              sendJson(res, 409, { error: 'Só é possível tentar novamente itens bloqueados ou com falha.' });
              return;
            }
            const nowIso = new Date().toISOString();
            item.blocked = false;
            item.blocked_reason = null;
            if (item.owner_action === 'unblock') {
              item.needs_owner = false;
              item.owner_action = null;
            }
            item.run = {
              id: `run-${item.number}-retry`,
              role: 'engineer',
              state: 'queued',
              provider: 'anthropic',
              model: 'claude-sonnet',
              attempt: (latestRun?.attempt || 0) + 1,
              started_at: nowIso,
              finished_at: null,
              input_tokens: 0,
              output_tokens: 0,
              summary: null,
              error: null,
            };
            item.runs = [item.run, ...(item.runs || [])];
            item.events = [{ at: nowIso, kind: 'run_started', text: 'Nova tentativa enfileirada pelo dono.', url: null }, ...(item.events || [])];
            broadcastBoard();
            sendJson(res, 202, stripDetailFields(item));
            return;
          }

          if (action === 'stop') {
            if (!item.run || item.run.state !== 'running') {
              sendJson(res, 409, { error: 'Não há execução em curso para interromper.' });
              return;
            }
            const nowIso = new Date().toISOString();
            item.run.state = 'stopped';
            item.run.finished_at = nowIso;
            item.events = [{ at: nowIso, kind: 'run_finished', text: 'Execução interrompida pelo dono.', url: null }, ...(item.events || [])];
            broadcastBoard();
            sendJson(res, 202, stripDetailFields(item));
            return;
          }
        }
      }

      sendJson(res, 404, { error: 'Rota não encontrada.' });
      return;
    }

    // Static files from web/dashboard/ (never serve dev/ over HTTP)
    if (req.method !== 'GET' && req.method !== 'HEAD') {
      res.writeHead(405);
      res.end();
      return;
    }

    const relPath = pathname === '/' ? '/index.html' : pathname;
    if (relPath.startsWith('/dev/') || relPath === '/dev') {
      res.writeHead(404);
      res.end('Not found');
      return;
    }

    const resolved = path.resolve(WEB_ROOT, `.${relPath}`);
    if (!resolved.startsWith(WEB_ROOT) || !fs.existsSync(resolved) || fs.statSync(resolved).isDirectory()) {
      res.writeHead(404);
      res.end('Not found');
      return;
    }

    const ext = path.extname(resolved);
    const mime = MIME_TYPES[ext] || 'application/octet-stream';
    res.writeHead(200, {
      'Content-Type': mime,
      'Content-Security-Policy': STRICT_CSP,
      'X-Content-Type-Options': 'nosniff',
      'Referrer-Policy': 'no-referrer',
      'Cache-Control': 'no-store',
    });
    if (req.method === 'HEAD') {
      res.end();
      return;
    }
    fs.createReadStream(resolved).pipe(res);
  });

  return {
    server,
    close() {
      clearInterval(keepaliveTimer);
      for (const client of sseClients) client.end();
      sseClients.clear();
      return new Promise((resolve) => server.close(() => resolve()));
    },
  };
}

// CLI entry point
if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const args = process.argv.slice(2);
  let port = Number(process.env.PORT || 4173);
  let scenario = 'default';
  let autoAuth = false;

  for (const arg of args) {
    if (arg.startsWith('--port=')) port = Number(arg.slice(7));
    if (arg.startsWith('--scenario=')) scenario = arg.slice(11);
    if (arg === '--auto-auth') autoAuth = true;
  }

  const { server } = createMockServer({ scenario, autoAuth });
  server.listen(port, '127.0.0.1', () => {
    console.log(`Factory dashboard mock server listening on http://127.0.0.1:${port}`);
    console.log(`Scenario: ${scenario} | Dev password: ${DEV_PASSWORD} | Auto-auth: ${autoAuth}`);
  });
}
