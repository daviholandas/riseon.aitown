#!/usr/bin/env node
// Local mock server for web/dashboard/ implementing BOARD-CONTRACT.md with strict CSP.
// Zero external dependencies (Node stdlib only). Not included in production image.

import http from 'node:http';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { createScenarioState } from './fixtures.mjs';
import { handleTaskRequest } from './server-task.mjs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
// The build (`npm run build`), as the production image serves it.
const WEB_ROOT = path.resolve(__dirname, '..', 'dist');

export const DEV_PASSWORD = process.env.FACTORY_DEV_PASSWORD || 'factory-dev';
const SESSION_TOKEN = 'dev-factory-session-token';
const contentVersion = (item) => createHash('sha256').update(`${item.title}\0${item.body_markdown || ''}`).digest('hex');

// The same policy as internal/dispatch/http.go (dev/test-shell-browser.mjs compares them).
export const CSP = "default-src 'self'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'";

const MIME_TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.json': 'application/json; charset=utf-8',
  '.png': 'image/png',
  '.woff2': 'font/woff2',
  '.webmanifest': 'application/manifest+json',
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
  const preparations = new Map();
  const prepDefaultCI = { repo: 'octo-org/factory-ci', sha: '1234567890abcdef1234567890abcdef12345678' };
  let prepMissingWorkflows = false;
  let generatedAt = new Date().toISOString();
  let failedLogins = 0;
  let nextIssueNumber = 900;
  let sessionRevoked = false;
  let boardDelayQueue = [];
  let metricsHandler = null;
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
    const { body_markdown, runs, events, plan, messages, rounds, related, metrics, ...summary } = item;
    // The board gets only the count of the questions; the page reads them from the task.
    if (summary.readiness) summary.readiness = { state: item.readiness.state, open_questions: (item.readiness.questions || []).length };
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

    if (req.method === 'POST' && pathname === '/__dev/projects-control') {
      const body = await readJsonBody(req);
      if (body.project) db.projects.push(body.project);
      if (body.repository) (db.availableRepos ??= []).push(body.repository);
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
        const target = body.mutateNumber
          ? db.items.find((it) => it.number === Number(body.mutateNumber))
          : db.items[0];
        if (target) {
          if (body.mutateTitle !== undefined) target.title = String(body.mutateTitle);
          if (body.mutateBody !== undefined) target.body_markdown = String(body.mutateBody);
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

    // Dev-only: control preparation simulation for browser tests
    if (req.method === 'POST' && pathname === '/__dev/prepare-control') {
      try {
        const body = await readJsonBody(req);
        if (typeof body.missingWorkflows === 'boolean') prepMissingWorkflows = body.missingWorkflows;
        if (body.advanceRepo) {
          const p = preparations.get(String(body.advanceRepo).toLowerCase());
          if (p) {
            if (body.state === 'unsupported') {
              p.state = 'failed';
              p.error_kind = 'unsupported';
              p.error = 'Ruby 3.3 não está no inventário do sandbox.';
              p.error_actions = ['Adicione ruby: 3.3.0 em bright_sandbox_tools no inventário Ansible.'];
              p.missing_toolchains = [{ name: 'ruby', requested_version: '3.3.0', available: false, suggested_override: 'ruby: 3.3.0' }];
            } else if (body.state === 'choices') {
              p.state = 'choices';
              p.error_kind = '';
              p.error = '';
              p.diagnosis = {
                summary: 'Serviço Go pronto para preparação com testes unitários.',
                supported: true,
                kind: 'service',
                delivery: 'none',
                languages: ['go'],
                tools: [{ name: 'go', version: '1.27.5', source: 'go.mod' }],
                commands: { restore: '', build: 'go build ./...', lint: 'go vet ./...', test: 'go test ./...', integration: '' },
                tests_need_docker: false,
                dockerfiles: [],
                sensitive_paths: [{ path: 'internal/auth', reason: 'autenticação' }],
                risks: ['Sem factory.yaml na branch padrão'],
                missing: ['factory.yaml', 'mise.toml'],
              };
              p.choices = {
                kind: 'service',
                delivery: 'none',
                commands: { restore: '', build: 'go build ./...', lint: 'go vet ./...', test: 'go test ./...', integration: '', bundle: '' },
                sensitive_paths: ['mise.toml', 'internal/auth'],
                codeowner: '@octo-org',
                factory_ci_repo: prepDefaultCI.repo,
                factory_ci_sha: prepDefaultCI.sha,
                conflict_resolutions: {},
              };
            } else if (body.state === 'merged' && p.pr) {
              p.state = 'merged';
              p.pr.state = 'merged';
              p.branch_rules_steps = [
                'Abra Settings → Rules → Rulesets no GitHub.',
                'Exija pull request e os checks verify / verify e security / security.',
              ];
            }
            if (body.hostile && p.diagnosis) p.diagnosis.summary = '<script>window.__hostile = true</script>';
            p.updated_at = new Date().toISOString();
          }
        }
        sendJson(res, 200, { ok: true });
      } catch {
        sendJson(res, 400, { error: 'Requisição inválida.' });
      }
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
        sendJson(res, 200, {
          owner: 'octo-org',
          installation_url: 'https://github.com/organizations/octo-org/settings/installations/4242',
          projects: db.projects.map((p) => ({
            active_runs: p.active_runs ?? 0,
            paused: Boolean(p.paused),
            paused_at: p.paused_at || null,
            checks: p.checks || ['verify / verify', 'security / security'],
            check_app: p.check_app || 'github-actions',
            default_branch: p.default_branch || 'main',
            source: p.source || 'yaml',
            ...p,
          })),
        });
        return;
      }

      const ensureAvailableReposState = () => {
        if (!db.availableRepos) {
          db.availableRepos = [
            {
              id: 101,
              repo: 'octo-org/example',
              owner: 'octo-org',
              name: 'example',
              private: true,
              archived: false,
              disabled: false,
              default_branch: 'main',
              description: 'Aplicação principal de exemplo.',
              installation_id: '4242',
            },
            {
              id: 102,
              repo: 'octo-org/billing-api',
              owner: 'octo-org',
              name: 'billing-api',
              private: true,
              archived: false,
              disabled: false,
              default_branch: 'main',
              description: 'API de cobrança.',
              installation_id: '4242',
            },
            {
              id: 103,
              repo: 'octo-org/new-service',
              owner: 'octo-org',
              name: 'new-service',
              private: true,
              archived: false,
              disabled: false,
              default_branch: 'main',
              description: 'Serviço Go pronto após criar labels.',
              installation_id: '4242',
            },
            {
              id: 104,
              repo: 'octo-org/unverified-rules',
              owner: 'octo-org',
              name: 'unverified-rules',
              private: true,
              archived: false,
              disabled: false,
              default_branch: 'main',
              description: 'Repositório sem permissão de rulesets.',
              installation_id: '4242',
            },
            {
              id: 105,
              repo: 'octo-org/legacy-archived',
              owner: 'octo-org',
              name: 'legacy-archived',
              private: true,
              archived: true,
              disabled: false,
              default_branch: 'main',
              description: 'Projeto arquivado.',
              installation_id: '4242',
            },
          ];
        }
        if (!db.repoLabelsCreated) db.repoLabelsCreated = {};
      };

      const buildReadiness = (repo) => {
        ensureAvailableReposState();
        const found = db.availableRepos.find((r) => r.repo === repo);
        if (!found) {
          return {
            repo,
            ready: false,
            checked_at: new Date().toISOString(),
            checks: [
              { id: 'repository', label: 'Repositório', status: 'missing', blocking: true, detail: 'Repositório não encontrado.', action: 'Conceda acesso nas configurações do GitHub App.' },
            ],
          };
        }
        const labelsOk = repo !== 'octo-org/new-service' || Boolean(db.repoLabelsCreated[repo]);
        const rulesUnverified = repo === 'octo-org/unverified-rules';
        const checks = [
          { id: 'repository', label: 'Repositório', status: found.archived ? 'missing' : 'ok', blocking: true, detail: found.archived ? 'O repositório está arquivado.' : `Acessível na branch padrão ${found.default_branch}.` },
          { id: 'factory_yaml', label: 'factory.yaml', status: 'ok', blocking: true, detail: 'Válido (service · delivery: compose).' },
          { id: 'agents_md', label: 'AGENTS.md', status: 'ok', blocking: true, detail: 'Encontrado na raiz do repositório.' },
          { id: 'mise_toml', label: 'mise.toml', status: 'ok', blocking: true, detail: 'tasks.verify definida.' },
          { id: 'workflow_project_yml', label: 'Workflow project.yml', status: 'ok', blocking: true, detail: 'Caller configurado com SHA fixo para verify e security.' },
          { id: 'codeowners', label: 'CODEOWNERS', status: 'ok', blocking: true, detail: 'Cobre os caminhos protegidos e sensíveis.' },
          labelsOk
            ? { id: 'labels', label: 'Labels do quadro', status: 'ok', blocking: true, detail: 'Todas as 18 labels estão criadas.' }
            : { id: 'labels', label: 'Labels do quadro', status: 'missing', blocking: true, detail: 'Faltam 2 labels obrigatórias.', action: 'Use o botão Criar labels faltantes.', items: ['stage:pull-request', 'sensitive'] },
          rulesUnverified
            ? { id: 'branch_rules', label: 'Regras da branch padrão', status: 'unverified', blocking: true, detail: 'Sem permissão (ou plano sem rulesets) para ler as regras da branch padrão.', action: 'Confirme as regras ou ajuste o plano do GitHub.' }
            : { id: 'branch_rules', label: 'Regras da branch padrão', status: 'ok', blocking: true, detail: 'Ruleset ativo exige pull request e checks (verify / verify, security / security).' },
          { id: 'specs_dir', label: 'Pasta specs/', status: 'missing', blocking: false, detail: 'Pasta specs/ não encontrada (recomendada pelo contrato).', action: 'Crie specs/ com um índice inicial.' },
        ];
        return {
          repo,
          repo_id: found.id,
          default_branch: found.default_branch,
          kind: 'service',
          delivery: 'compose',
          ready: checks.every((c) => !c.blocking || c.status === 'ok'),
          checked_at: new Date().toISOString(),
          checks,
        };
      };

      if (req.method === 'GET' && pathname === '/api/v1/projects/available') {
        if (db.forceEndpointError) {
          sendJson(res, 502, { error: 'Não foi possível consultar o GitHub App.' });
          return;
        }
        ensureAvailableReposState();
        const connected = new Map(db.projects.map((p) => [p.repo, p]));
        sendJson(res, 200, {
          owner: 'octo-org',
          fetched_at: new Date().toISOString(),
          cached: false,
          installation_url: 'https://github.com/organizations/octo-org/settings/installations/4242',
          installations: [{ id: 4242, account: 'octo-org', account_type: 'Organization', html_url: 'https://github.com/organizations/octo-org/settings/installations/4242', repository_selection: 'selected' }],
          repositories: db.availableRepos.map((r) => ({
            ...r,
            connected: connected.has(r.repo),
            paused: Boolean(connected.get(r.repo)?.paused),
          })),
        });
        return;
      }

      if (req.method === 'POST' && pathname === '/api/v1/projects/available/refresh') {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        ensureAvailableReposState();
        const connected = new Map(db.projects.map((p) => [p.repo, p]));
        sendJson(res, 200, {
          owner: 'octo-org',
          fetched_at: new Date().toISOString(),
          cached: false,
          installation_url: 'https://github.com/organizations/octo-org/settings/installations/4242',
          installations: [{ id: 4242, account: 'octo-org', account_type: 'Organization', html_url: 'https://github.com/organizations/octo-org/settings/installations/4242', repository_selection: 'selected' }],
          repositories: db.availableRepos.map((r) => ({
            ...r,
            connected: connected.has(r.repo),
            paused: Boolean(connected.get(r.repo)?.paused),
          })),
        });
        return;
      }

      if (req.method === 'GET' && pathname === '/api/v1/preparations') {
        const list = Array.from(preparations.values());
        const openCount = list.filter((p) => ['diagnosing', 'choices', 'pr_open', 'merged'].includes(p.state)).length;
        sendJson(res, 200, {
          preparations: list,
          open_count: openCount,
          open_limit: 8,
          factory_ci_repo: prepDefaultCI.repo,
          factory_ci_sha: prepDefaultCI.sha,
          toolchains: [{ name: 'go', versions: ['1.27.5'] }],
        });
        return;
      }

      if (req.method === 'POST' && pathname === '/api/v1/preparations') {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const body = await readJsonBody(req);
        const repo = String(body.repo || '').toLowerCase();
        const nowIso = new Date().toISOString();
        const prep = {
          id: `prep-${Date.now()}`,
          repo,
          default_branch: 'main',
          state: 'diagnosing',
          created_at: nowIso,
          updated_at: nowIso,
          owner_handle: 'octo-org',
          factory_ci_repo: prepDefaultCI.repo,
          factory_ci_sha: prepDefaultCI.sha,
        };
        preparations.set(repo, prep);
        sendJson(res, 202, prep);
        return;
      }

      const prepActionMatch = pathname.match(/^\/api\/v1\/preparations\/([^/]+)\/([^/]+)(?:\/(retry|preview|pr|refresh|connect|cancel))?$/);
      if (prepActionMatch) {
        const repo = `${decodeURIComponent(prepActionMatch[1])}/${decodeURIComponent(prepActionMatch[2])}`.toLowerCase();
        const action = prepActionMatch[3] || '';
        const prep = preparations.get(repo);
        if (!prep) {
          sendJson(res, 404, { error: 'Preparação não encontrada.' });
          return;
        }
        if (req.method === 'GET' && !action) {
          sendJson(res, 200, prep);
          return;
        }
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        if (action === 'preview') {
          const body = await readJsonBody(req);
          const resolved = body.conflict_resolutions || {};
          const hasConflict = resolved['.github/CODEOWNERS'] !== 'merge';
          prep.choices = body;
          prep.state = 'choices';
          prep.preview = {
            base_branch: 'main',
            base_sha: 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
            diff_hash: hasConflict ? 'hash-conflict' : 'hash-ready-123',
            generated_at: new Date().toISOString(),
            has_conflicts: hasConflict,
            self_check_ok: !hasConflict,
            self_check_errors: [],
            command_notice: 'Atenção: os comandos confirmados serão executados no sandbox (sem Docker) e no CI.',
            files: [
              { path: 'factory.yaml', action: 'create', needs_choice: false, diff: '--- /dev/null\n+++ b/factory.yaml\n@@ -0,0 +1,2 @@\n+kind: service\n+delivery: none\n' },
              {
                path: '.github/CODEOWNERS',
                action: hasConflict ? 'conflict' : 'merge',
                needs_choice: hasConflict,
                allowed_resolutions: ['merge', 'overwrite', 'keep'],
                conflict_reason: hasConflict ? 'O CODEOWNERS existente termina com @other-team, diferente de @octo-org.' : '',
                diff: '--- a/.github/CODEOWNERS\n+++ b/.github/CODEOWNERS\n@@ -1,1 +1,2 @@\n /docs/ @other-team\n+/.github/ @octo-org\n',
              },
            ],
          };
          prep.updated_at = new Date().toISOString();
          sendJson(res, 200, prep);
          return;
        }
        if (action === 'pr') {
          if (prepMissingWorkflows) {
            prep.state = 'failed';
            prep.failed_state = 'choices';
            prep.error_kind = 'workflows_permission';
            prep.error = 'O GitHub App não tem a permissão Workflows (Read and write) necessária para enviar .github/workflows/project.yml.';
            prep.error_actions = ['Abra as configurações do GitHub App.', 'Em Repository permissions → Workflows, conceda Read and write.'];
            prep.install_url = 'https://github.com/organizations/octo-org/settings/installations/4242';
            prep.updated_at = new Date().toISOString();
            sendJson(res, 403, { error: prep.error, error_kind: 'workflows_permission', installation_url: prep.install_url, preparation: prep });
            return;
          }
          prep.state = 'pr_open';
          prep.error_kind = '';
          prep.error = '';
          prep.pr = { number: 77, url: `https://github.com/${repo}/pull/77`, branch: 'factory/prepare', base: 'main', state: 'open' };
          prep.updated_at = new Date().toISOString();
          sendJson(res, 200, prep);
          return;
        }
        if (action === 'retry') {
          if (prep.error_kind === 'workflows_permission' || prep.error_kind === 'branch_conflict') {
            prep.state = 'choices';
            prep.error_kind = '';
            prep.error = '';
          } else {
            prep.state = 'diagnosing';
          }
          prep.updated_at = new Date().toISOString();
          sendJson(res, 202, prep);
          return;
        }
        if (action === 'refresh') {
          if (prep.state === 'pr_open' && prep.pr) {
            prep.state = 'merged';
            prep.pr.state = 'merged';
          }
          if (prep.state === 'merged') {
            prep.branch_rules_steps = [
              'Abra Settings → Rules → Rulesets no GitHub e clique em New branch ruleset.',
              'Marque Require a pull request before merging e os checks verify / verify e security / security.',
            ];
            prep.readiness = buildReadiness(repo);
          }
          prep.updated_at = new Date().toISOString();
          sendJson(res, 200, prep);
          return;
        }
        if (action === 'connect') {
          const readiness = buildReadiness(repo);
          if (!readiness.ready) {
            sendJson(res, 422, { error: 'O repositório ainda tem pendências obrigatórias.', readiness });
            return;
          }
          prep.state = 'connected';
          prep.updated_at = new Date().toISOString();
          db.projects.push({ repo, open: 0, in_progress: 0, active_runs: 0, production_url: null, deploy_configured: false, paused: false, default_branch: 'main', source: 'dashboard' });
          sendJson(res, 200, prep);
          return;
        }
        if (action === 'cancel') {
          prep.state = 'cancelled';
          prep.updated_at = new Date().toISOString();
          sendJson(res, 200, prep);
          return;
        }
      }

      if (req.method === 'POST' && pathname === '/api/v1/projects/check') {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const body = await readJsonBody(req);
        sendJson(res, 200, buildReadiness(String(body.repo || '').toLowerCase()));
        return;
      }

      if (req.method === 'POST' && pathname === '/api/v1/projects') {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const body = await readJsonBody(req);
        const repo = String(body.repo || '').toLowerCase();
        if (db.projects.some((p) => p.repo === repo)) {
          sendJson(res, 409, { error: 'Este repositório já está conectado.' });
          return;
        }
        const readiness = buildReadiness(repo);
        if (!readiness.ready) {
          sendJson(res, 422, { error: 'O repositório ainda tem pendências obrigatórias.', readiness });
          return;
        }
        const created = {
          repo,
          open: 0,
          in_progress: 0,
          active_runs: 0,
          production_url: body.production_url || null,
          deploy_configured: Boolean(body.deploy_actor),
          deploy_repo: body.deploy_repo || '',
          deploy_actor: body.deploy_actor || '',
          checks: body.checks || ['verify / verify', 'security / security'],
          check_app: body.check_app || 'github-actions',
          paused: false,
          paused_at: null,
          connected_at: new Date().toISOString(),
          default_branch: readiness.default_branch,
          source: 'dashboard',
        };
        db.projects.push(created);
        broadcastBoard();
        sendJson(res, 201, created);
        return;
      }

      const projLabelsMatch = pathname.match(/^\/api\/v1\/projects\/([^/]+)\/([^/]+)\/labels$/);
      if (req.method === 'POST' && projLabelsMatch) {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const repo = `${decodeURIComponent(projLabelsMatch[1])}/${decodeURIComponent(projLabelsMatch[2])}`.toLowerCase();
        const body = await readJsonBody(req);
        if (!body.confirm) {
          sendJson(res, 400, { error: 'Confirme a lista de labels antes de criá-las.' });
          return;
        }
        ensureAvailableReposState();
        db.repoLabelsCreated[repo] = true;
        sendJson(res, 200, {
          repo,
          created: Array.isArray(body.labels) ? body.labels : [],
          already_existed: [],
          failed: [],
          readiness: buildReadiness(repo),
        });
        return;
      }

      const projActionMatch = pathname.match(/^\/api\/v1\/projects\/([^/]+)\/([^/]+)\/(pause|resume|disconnect)$/);
      if (req.method === 'POST' && projActionMatch) {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const repo = `${decodeURIComponent(projActionMatch[1])}/${decodeURIComponent(projActionMatch[2])}`.toLowerCase();
        const action = projActionMatch[3];
        const body = await readJsonBody(req);
        const idx = db.projects.findIndex((p) => p.repo === repo);
        if (idx < 0) {
          sendJson(res, 404, { error: 'Projeto não encontrado.' });
          return;
        }
        if (action === 'pause') {
          db.projects[idx].paused = true;
          db.projects[idx].paused_at = new Date().toISOString();
          if (body.active_run_action === 'stop') db.projects[idx].active_runs = 0;
          broadcastBoard();
          sendJson(res, 200, db.projects[idx]);
          return;
        }
        if (action === 'resume') {
          db.projects[idx].paused = false;
          db.projects[idx].paused_at = null;
          broadcastBoard();
          sendJson(res, 200, db.projects[idx]);
          return;
        }
        if (!body.confirm) {
          sendJson(res, 400, { error: 'Confirme a desconexão do projeto.' });
          return;
        }
        if ((db.projects[idx].active_runs || 0) > 0) {
          sendJson(res, 409, { error: 'Há uma execução em andamento neste projeto.' });
          return;
        }
        db.projects.splice(idx, 1);
        broadcastBoard();
        sendJson(res, 200, { disconnected: true, repo });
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

      if (req.method === 'GET' && pathname === '/api/v1/clis') {
        sendJson(res, 200, db.clis || { enabled: false });
        return;
      }

      const roleMatch = pathname.match(/^\/api\/v1\/clis\/roles\/([a-z]+)(\/test)?$/);
      if (roleMatch && db.clis) {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const body = await readJsonBody(req);
        const role = db.clis.roles.find((r) => r.role === roleMatch[1]);
        if (!role) {
          sendJson(res, 404, { error: 'Papel não encontrado.' });
          return;
        }
        if (roleMatch[2] && req.method === 'POST') {
          if (!body.entry || Object.keys(body.entry).some((key) => !['cli', 'provider', 'model'].includes(key))) {
            sendJson(res, 400, { error: 'Entrada inválida.' });
            return;
          }
          const ok = body.entry?.cli !== 'claude';
          sendJson(res, 200, {
            status: ok ? 'ok' : 'login',
            message: ok ? `${body.entry.cli} respondeu.` : 'O login foi recusado.',
            tested_at: new Date().toISOString(),
          });
          return;
        }
        if (req.method === 'PUT' || req.method === 'DELETE') {
          if (body.version !== role.version) {
            sendJson(res, 409, { error: 'Os agentes deste papel foram alterados em outra aba ou sessão. Atualize a tela antes de salvar.' });
            return;
          }
          const entries = req.method === 'PUT' ? body.entries : role.default;
          if (!Array.isArray(entries) || entries.some((entry) => {
            if (entry.good_at === undefined) return false;
            if (!Array.isArray(entry.good_at) || entry.good_at.length > 5) return true;
            const labels = entry.good_at.map((label) => typeof label === 'string' ? label.trim() : '');
            return labels.some((label) => [...label].length < 1 || [...label].length > 24 || !/^[\p{L}\p{Nd} -]+$/u.test(label))
              || new Set(labels.map((label) => label.toLowerCase())).size !== labels.length;
          })) {
            sendJson(res, 400, { error: 'Especialidades inválidas.' });
            return;
          }
          role.entries = entries.map((entry) => {
            const previous = role.entries.find((old) => old.cli === entry.cli && old.provider === entry.provider
              && old.model.toLowerCase() === entry.model.toLowerCase());
            const good_at = req.method === 'DELETE' ? undefined
              : entry.good_at === undefined ? previous?.good_at : entry.good_at.map((label) => label.trim());
            return { ...entry, ...(good_at === undefined ? {} : { good_at }), label: entry.cli, eligible: entry.cli !== 'claude' };
          });
          role.version += 1;
          role.customized = req.method === 'PUT';
          role.changed_at = new Date().toISOString();
          sendJson(res, 200, db.clis);
          return;
        }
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

      if (req.method === 'GET' && pathname === '/api/v1/health/factory') {
        sendJson(res, 200, db.health);
        return;
      }

      if (req.method === 'POST' && pathname === '/api/v1/health/factory/investigate') {
        if (!checkWriteHeaders(req)) {
          sendJson(res, 403, { error: 'Cabeçalhos inválidos.' });
          return;
        }
        const { fingerprint } = await readJsonBody(req);
        const row = db.health.open.find((r) => r.fingerprint === fingerprint);
        if (!row) {
          sendJson(res, 404, { error: 'Este problema não está aberto agora.' });
          return;
        }
        if (db.health.investigator.used_today >= db.health.investigator.per_day) {
          sendJson(res, 409, { error: 'O limite de 3 investigações por dia foi atingido. Tente amanhã.' });
          return;
        }
        db.health.investigator.used_today += 1;
        row.investigation = 'queued';
        row.can_investigate = false;
        const known = db.health.cases.find((c) => c.fingerprint === fingerprint);
        if (known) Object.assign(known, { status: 'queued', can_investigate: false });
        sendJson(res, 202, db.health);
        return;
      }

      if (req.method === 'GET' && pathname === '/api/v1/metrics') {
        if (db.forceEndpointError) {
          sendJson(res, 503, { error: 'Falha ao consultar VictoriaMetrics.' });
          return;
        }
        const result = metricsHandler ? await metricsHandler(url, db.metrics) : db.metrics;
        sendJson(res, 200, result);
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
        let run =
          (Array.isArray(item.runs) && item.runs.find((r) => r.id === runId)) ||
          (item.run && item.run.id === runId ? item.run : null);
        if (!run) {
          const parts = item.plan && Array.isArray(item.plan.parts) ? item.plan.parts : [];
          for (const part of parts) {
            const found = Array.isArray(part.runs) ? part.runs.find((r) => r && r.id === runId) : null;
            if (found) {
              run = found;
              break;
            }
          }
        }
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

      // Conversation: GET and POST /api/v1/items/{owner}/{repo}/{number}/messages
      const messagesMatch = pathname.match(/^\/api\/v1\/items\/([^/]+)\/([^/]+)\/(\d+)\/messages$/);
      if (messagesMatch) {
        const repo = `${decodeURIComponent(messagesMatch[1])}/${decodeURIComponent(messagesMatch[2])}`;
        const number = Number(messagesMatch[3]);
        const item = db.items.find((it) => it.repo === repo && it.number === number);
        if (!item) {
          sendJson(res, 404, { error: 'Item não encontrado.' });
          return;
        }
        if (req.method === 'GET') {
          sendJson(res, 200, { messages: Array.isArray(item.messages) ? item.messages : [] });
          return;
        }
        if (req.method === 'POST') {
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
          let body;
          try {
            body = await readJsonBody(req);
          } catch {
            sendJson(res, 400, { error: 'JSON inválido.' });
            return;
          }
          const id = typeof body.id === 'string' ? body.id.trim() : '';
          if (!id) {
            sendJson(res, 400, { error: 'Informe o id da mensagem.' });
            return;
          }
          const existing = (Array.isArray(item.messages) ? item.messages : []).find((m) => m && m.id === id);
          if (existing) {
            sendJson(res, 202, existing);
            return;
          }
          const to = typeof body.to === 'string' ? body.to.trim() : '';
          const mode = typeof body.mode === 'string' ? body.mode : '';
          const text = typeof body.text === 'string' ? body.text.trim() : '';
          if (!to || !['guide', 'pause', 'adjust'].includes(mode) || !text) {
            sendJson(res, 400, { error: 'Quem recebe, o modo e o texto são obrigatórios.' });
            return;
          }
          if (text.length > 4000) {
            sendJson(res, 400, { error: 'A mensagem pode ter até 4000 caracteres.' });
            return;
          }
          const parts = item.plan && Array.isArray(item.plan.parts) ? item.plan.parts : [];
          let runningRunId = '';
          if (to === 'lead' || to === 'engineer') {
            const role = to === 'lead' ? 'lead' : 'engineer';
            const runs = [item.run, ...(Array.isArray(item.runs) ? item.runs : [])].filter(Boolean);
            const running = runs.find((r) => r.role === role && r.state === 'running');
            if (running) runningRunId = running.id || '';
          } else {
            const part = parts.find((p) => p && p.id === to);
            if (part) {
              const partRuns = Array.isArray(part.runs) ? part.runs : [];
              const running = partRuns.find((r) => r && r.state === 'running');
              if (running) runningRunId = running.id || '';
            }
          }
          const nowIso = new Date().toISOString();
          let state = 'next_run';
          if (mode === 'pause') state = 'sent';
          else if (mode === 'guide') state = runningRunId ? 'sent' : 'next_run';
          else if (mode === 'adjust') state = 'next_run';
          const message = { id, at: nowIso, from: 'owner', to, mode, text, state };
          if (runningRunId) message.run_id = runningRunId;
          item.messages = [...(Array.isArray(item.messages) ? item.messages : []), message];
          if (body.changes_scope === true) {
            item.stage = 'refining';
            item.stage_since = nowIso;
            item.updated_at = nowIso;
            item.needs_owner = true;
            item.owner_action = 'approve_spec';
            item.allowed_moves = NEXT_ALLOWED.refining;
            item.events = [
              { at: nowIso, kind: 'moved', text: 'Voltou para Refinamento porque a mensagem muda o escopo.', url: null },
              ...(item.events || []),
            ];
          }
          broadcastBoard();
          sendJson(res, 202, message);
          return;
        }
        sendJson(res, 405, { error: 'Método não permitido.' });
        return;
      }

      if (await handleTaskRequest({ req, res, pathname, db, sendJson, readJsonBody, checkWriteHeaders, actionControl, contentVersion, stripDetailFields, broadcastBoard })) return;

      // Item detail & actions: /api/v1/items/{owner}/{repo}/{number}[/move|/retry|/stop|/close]
      const itemMatch = pathname.match(/^\/api\/v1\/items\/([^/]+)\/([^/]+)\/(\d+)(?:\/(move|retry|stop|close))?$/);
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

          if (action === 'close') {
            try {
              const body = await readJsonBody(req);
              const nowIso = new Date().toISOString();
              if (item.run && (item.run.state === 'running' || item.run.state === 'queued')) {
                item.run.state = 'stopped';
                item.run.finished_at = nowIso;
              }
              item.closed = {
                outcome: body.outcome === 'completed' ? 'completed' : 'cancelled',
                without_staging: Boolean(body.without_staging),
                pr_closed: Boolean(body.close_pr && item.pr && !item.merged),
                at: nowIso,
                by_owner: true,
              };
              item.closing = null;
              item.blocked = false;
              item.blocked_reason = null;
              item.needs_owner = false;
              item.owner_action = null;
              item.allowed_moves = [];
              if (item.closed.outcome === 'completed') item.stage = 'done';
              item.work_status = {
                state: 'closed',
                label: item.closed.outcome === 'cancelled' ? 'Cancelada' : 'Concluída',
                since: nowIso,
              };
              db.lastCloseBody = body;
              broadcastBoard();
              sendJson(res, 200, stripDetailFields(item));
            } catch {
              sendJson(res, 400, { error: 'JSON inválido.' });
            }
            return;
          }
        }
      }

      sendJson(res, 404, { error: 'Rota não encontrada.' });
      return;
    }

    // Static files of the build (never dev/ or the sources)
    if (req.method !== 'GET' && req.method !== 'HEAD') {
      res.writeHead(405);
      res.end();
      return;
    }

    const relPath = pathname === '/' ? '/index.html' : pathname;
    const resolved = path.resolve(WEB_ROOT, `.${relPath}`);
    if (!resolved.startsWith(WEB_ROOT + path.sep) || !fs.existsSync(resolved) || fs.statSync(resolved).isDirectory()) {
      res.writeHead(404);
      res.end('Not found');
      return;
    }

    const ext = path.extname(resolved);
    const mime = MIME_TYPES[ext] || 'application/octet-stream';
    res.writeHead(200, {
      'Content-Type': mime,
      'Content-Security-Policy': CSP,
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
    getState() { return db; },
    setMetricsHandler(handler) { metricsHandler = handler; },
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
