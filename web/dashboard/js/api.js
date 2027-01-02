// API client and SSE stream manager following BOARD-CONTRACT.md.

export class ApiError extends Error {
  constructor(status, message, data = null) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.data = data;
  }
}

async function request(method, path, body) {
  const opts = {
    method,
    credentials: 'same-origin',
    cache: 'no-store',
    headers: { Accept: 'application/json' },
  };
  if (body !== undefined) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(body);
  }

  let res;
  try {
    res = await fetch(path, opts);
  } catch {
    throw new ApiError(0, 'Sem conexão com o servidor da Factory.');
  }

  if (res.status === 204) {
    return null;
  }

  let payload = null;
  const contentType = res.headers.get('content-type') || '';
  if (contentType.includes('application/json')) {
    try {
      payload = await res.json();
    } catch {
      payload = null;
    }
  }

  if (!res.ok) {
    const fallback =
      res.status === 401
        ? 'Sessão expirada ou senha incorreta.'
        : res.status === 429
          ? 'Muitas tentativas. Aguarde alguns minutos.'
          : res.status === 409
            ? 'Conflito de estado: o item foi alterado por outro processo.'
            : `Erro no servidor (${res.status}).`;
    const msg = payload && typeof payload.error === 'string' && payload.error.trim()
      ? payload.error
      : fallback;
    throw new ApiError(res.status, msg, payload);
  }

  return payload;
}

function encodeItemPath(repo, number) {
  const idx = String(repo).indexOf('/');
  const owner = encodeURIComponent(repo.slice(0, idx));
  const name = encodeURIComponent(repo.slice(idx + 1));
  return `/api/v1/items/${owner}/${name}/${encodeURIComponent(String(number))}`;
}

function encodeRepoPath(repo) {
  const idx = String(repo).indexOf('/');
  const owner = encodeURIComponent(repo.slice(0, idx));
  const name = encodeURIComponent(repo.slice(idx + 1));
  return `/api/v1/projects/${owner}/${name}`;
}

function encodePreparePath(repo) {
  const idx = String(repo).indexOf('/');
  const owner = encodeURIComponent(repo.slice(0, idx));
  const name = encodeURIComponent(repo.slice(idx + 1));
  return `/api/v1/preparations/${owner}/${name}`;
}

export const api = {
  login(password) {
    return request('POST', '/api/v1/login', { password });
  },
  logout() {
    return request('POST', '/api/v1/logout', {});
  },
  getBoard() {
    return request('GET', '/api/v1/board');
  },
  getItem(repo, number) {
    return request('GET', encodeItemPath(repo, number));
  },
  getRunTrace(repo, number, runId) {
    return request('GET', `${encodeItemPath(repo, number)}/runs/${encodeURIComponent(String(runId))}`);
  },
  createItem(payload) {
    return request('POST', '/api/v1/items', payload);
  },
  moveItem(repo, number, { from, to, contentVersion }) {
    return request('POST', `${encodeItemPath(repo, number)}/move`, { from, to, content_version: contentVersion });
  },
  retryItem(repo, number, { acceptHistory = false } = {}) {
    return request('POST', `${encodeItemPath(repo, number)}/retry`, { accept_history: acceptHistory });
  },
  answerItem(repo, number, runId, answer) {
    return request('POST', `${encodeItemPath(repo, number)}/answer`, { run_id: runId, answer });
  },
  getMessages(repo, number) {
    return request('GET', `${encodeItemPath(repo, number)}/messages`);
  },
  sendMessage(repo, number, payload) {
    return request('POST', `${encodeItemPath(repo, number)}/messages`, payload);
  },
  stopItem(repo, number) {
    return request('POST', `${encodeItemPath(repo, number)}/stop`, {});
  },
  closeItem(repo, number, { outcome, closePr = false, withoutStaging = false }) {
    return request('POST', `${encodeItemPath(repo, number)}/close`, {
      outcome,
      close_pr: Boolean(closePr),
      without_staging: Boolean(withoutStaging),
    });
  },
  returnItem(repo, number, { from, to, reason, keepCode }) {
    return request('POST', `${encodeItemPath(repo, number)}/return`, { from, to, reason, keep_code: keepCode });
  },
  refineItem(repo, number, note) {
    return request('POST', `${encodeItemPath(repo, number)}/refine`, { note });
  },
  editItem(repo, number, payload) {
    return request('PATCH', encodeItemPath(repo, number), payload);
  },
  deleteItem(repo, number, payload) {
    return request('DELETE', encodeItemPath(repo, number), payload);
  },
  archiveItem(repo, number, reason) {
    return request('POST', `${encodeItemPath(repo, number)}/archive`, { reason });
  },
  unarchiveItem(repo, number) {
    return request('POST', `${encodeItemPath(repo, number)}/unarchive`, {});
  },
  followUpItem(repo, number, payload) {
    return request('POST', `${encodeItemPath(repo, number)}/follow-up`, payload);
  },
  answerReadiness(repo, number, payload) {
    return request('POST', `${encodeItemPath(repo, number)}/readiness/answers`, payload);
  },
  setDivision(repo, number, choice) {
    return request('PUT', `${encodeItemPath(repo, number)}/division`, choice);
  },
  setPartAgent(repo, number, partId, agent) {
    return request('PUT', `${encodeItemPath(repo, number)}/parts/${encodeURIComponent(partId)}/agent`, agent);
  },
  getArchive(before = '') {
    return request('GET', `/api/v1/archive${before ? `?${new URLSearchParams({ before })}` : ''}`);
  },
  getAgents() {
    return request('GET', '/api/v1/agents');
  },
  getModels() {
    return request('GET', '/api/v1/models');
  },
  refreshModels() {
    return request('POST', '/api/v1/models/refresh', {});
  },
  testModels(role, models) {
    return request('POST', `/api/v1/models/${encodeURIComponent(role)}/test`, { models });
  },
  saveModels(role, models, version) {
    return request('PUT', `/api/v1/models/${encodeURIComponent(role)}`, { models, version });
  },
  resetModels(role, version) {
    return request('DELETE', `/api/v1/models/${encodeURIComponent(role)}`, { version });
  },
  getCLIs() {
    return request('GET', '/api/v1/clis');
  },
  saveRoleAgents(role, entries, version) {
    const payload = entries.map(({ cli, provider, model, good_at }) => ({
      cli, provider, model, ...(good_at === undefined ? {} : { good_at }),
    }));
    return request('PUT', `/api/v1/clis/roles/${encodeURIComponent(role)}`, { entries: payload, version });
  },
  resetRoleAgents(role, version) {
    return request('DELETE', `/api/v1/clis/roles/${encodeURIComponent(role)}`, { version });
  },
  testRoleAgent(role, entry) {
    const { cli, provider, model } = entry;
    return request('POST', `/api/v1/clis/roles/${encodeURIComponent(role)}/test`, { entry: { cli, provider, model } });
  },
  getMetrics({ days = 30, repo = '' } = {}) {
    const query = new URLSearchParams({ days: String(days) });
    if (repo) query.set('repo', repo);
    return request('GET', `/api/v1/metrics?${query}`);
  },
  getFactoryHealth() {
    return request('GET', '/api/v1/health/factory');
  },
  investigate(fingerprint) {
    return request('POST', '/api/v1/health/factory/investigate', { fingerprint });
  },
  getProjects() {
    return request('GET', '/api/v1/projects');
  },
  getAvailableProjects() {
    return request('GET', '/api/v1/projects/available');
  },
  refreshAvailableProjects() {
    return request('POST', '/api/v1/projects/available/refresh', {});
  },
  checkProject(repo, checks) {
    const body = { repo };
    if (Array.isArray(checks) && checks.length > 0) body.checks = checks;
    return request('POST', '/api/v1/projects/check', body);
  },
  connectProject(payload) {
    return request('POST', '/api/v1/projects', payload);
  },
  createProjectLabels(repo, labels) {
    return request('POST', `${encodeRepoPath(repo)}/labels`, { labels, confirm: true });
  },
  pauseProject(repo, activeRunAction = 'finish') {
    return request('POST', `${encodeRepoPath(repo)}/pause`, { active_run_action: activeRunAction });
  },
  resumeProject(repo) {
    return request('POST', `${encodeRepoPath(repo)}/resume`, {});
  },
  disconnectProject(repo) {
    return request('POST', `${encodeRepoPath(repo)}/disconnect`, { confirm: true });
  },
  listPreparations() {
    return request('GET', '/api/v1/preparations');
  },
  getPreparation(repo) {
    return request('GET', encodePreparePath(repo));
  },
  startPreparation(repo) {
    return request('POST', '/api/v1/preparations', { repo });
  },
  retryPreparation(repo) {
    return request('POST', `${encodePreparePath(repo)}/retry`, {});
  },
  previewPreparation(repo, choices) {
    return request('POST', `${encodePreparePath(repo)}/preview`, choices);
  },
  openPreparationPR(repo, diffHash) {
    return request('POST', `${encodePreparePath(repo)}/pr`, { confirm: true, diff_hash: diffHash });
  },
  refreshPreparation(repo) {
    return request('POST', `${encodePreparePath(repo)}/refresh`, {});
  },
  connectPreparedProject(repo, payload = {}) {
    return request('POST', `${encodePreparePath(repo)}/connect`, payload);
  },
  cancelPreparation(repo) {
    return request('POST', `${encodePreparePath(repo)}/cancel`, {});
  },
};

/**
 * SSE stream controller with automatic exponential-backoff reconnection.
 */
export function createBoardStream({ onBoardEvent, onStatusChange, onReconnect, onDisconnect }) {
  let es = null;
  let stopped = false;
  let retryTimer = null;
  let attempt = 0;
  let hasConnectedOnce = false;

  function setStatus(status) {
    if (onStatusChange) onStatusChange(status);
  }

  function connect() {
    if (stopped) return;
    cleanupSource();
    setStatus(attempt === 0 ? 'connecting' : 'reconnecting');

    try {
      es = new EventSource('/api/v1/stream');
    } catch {
      scheduleReconnect();
      return;
    }

    es.onopen = () => {
      const isReconnect = hasConnectedOnce;
      hasConnectedOnce = true;
      attempt = 0;
      setStatus('live');
      if (isReconnect && onReconnect) {
        onReconnect();
      }
    };

    es.addEventListener('board', (ev) => {
      let data = null;
      try {
        data = ev.data ? JSON.parse(ev.data) : null;
      } catch {
        data = null;
      }
      if (onBoardEvent) onBoardEvent(data);
    });

    es.onerror = () => {
      cleanupSource();
      if (!stopped) {
        setStatus('reconnecting');
        if (onDisconnect) onDisconnect();
        if (!stopped) scheduleReconnect();
      }
    };
  }

  function scheduleReconnect() {
    if (stopped || retryTimer) return;
    const delay = Math.min(30000, 1500 * Math.pow(2, attempt));
    attempt += 1;
    retryTimer = setTimeout(() => {
      retryTimer = null;
      connect();
    }, delay);
  }

  function cleanupSource() {
    if (es) {
      es.close();
      es = null;
    }
  }

  return {
    start() {
      stopped = false;
      attempt = 0;
      hasConnectedOnce = false;
      connect();
    },
    stop() {
      stopped = true;
      hasConnectedOnce = false;
      if (retryTimer) {
        clearTimeout(retryTimer);
        retryTimer = null;
      }
      cleanupSource();
      setStatus('offline');
    },
  };
}
