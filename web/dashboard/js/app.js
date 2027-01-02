// Main entry point: routing, session handling, SSE live updates, theme, and coalesced view rendering.

import { api, ApiError, createBoardStream } from './api.js';
import {
  PROJECT_PAUSED_RESUME_NOTE,
  buildRunReportText,
  findFailingStep,
  formatDurationBetween,
  formatTime,
  isAwaitingOwnerMerge,
  isProjectPaused,
  isRunActive,
  moveConfirmationText,
  needsMoveConfirmation,
  notifyMeta,
  sanitizeSingleLine,
  stageLabel,
} from './format.js';
import { icon } from './icons.js';
import { renderSafeMarkdown } from './markdown.js';
import {
  applyTheme,
  clearSessionData,
  createMessageDraft,
  itemKey,
  notify,
  resetDetailUi,
  state,
  subscribe,
  toggleTheme,
  traceKey,
} from './state.js';
import { announce, clearNode, closeTaskDialog, confirmDialog, copyPlainText, el, showToast } from './ui.js';
import { renderAgentsView } from './views/agents.js';
import { renderBoardView } from './views/board.js';
import { openCreateItemDialog } from './views/create-modal.js';
import { renderDetailView } from './views/detail.js';
import { renderLoginView } from './views/login.js';
import { renderMetricsView } from './views/metrics.js';
import { renderHealthView } from './views/health.js';
import { renderOverviewView } from './views/overview.js';
import { renderProjectsView } from './views/projects.js';

// Monotonic request sequence counters to ignore stale out-of-order responses.
const reqSeq = {
  board: 0,
  projects: 0,
  availableProjects: 0,
  preparations: 0,
  agents: 0,
  models: 0,
  clis: 0,
  metrics: 0,
  health: 0,
  detail: 0,
  traces: {}, // traceKey -> seq
};

// Monotonic counter for item updates returned by mutating endpoints, so older
// in-flight GET /board or GET /items responses never overwrite a newer mutation.
let applySeq = 0;
const latestItemApplySeq = new Map(); // itemKey -> { seq, item }
const confirmingItems = new Set(); // itemKey currently opening approval preview/dialog

function isItemObject(value) {
  return Boolean(value && typeof value === 'object' && typeof value.repo === 'string' && value.number != null);
}

function newMessageId() {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    try {
      return crypto.randomUUID();
    } catch {
      // fall through to the local id
    }
  }
  return `msg-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

function messageListFromResponse(res) {
  if (!res || typeof res !== 'object') return null;
  if (Array.isArray(res.messages)) return res.messages;
  if (res.item && typeof res.item === 'object' && Array.isArray(res.item.messages)) return res.item.messages;
  return null;
}

function messageFromResponse(res) {
  if (!res || typeof res !== 'object' || Array.isArray(res)) return null;
  if (res.message && typeof res.message === 'object' && typeof res.message.id === 'string') return res.message;
  if (typeof res.id === 'string' && typeof res.to === 'string' && typeof res.text === 'string') return res;
  return null;
}

function updateDetailMessages(key, updater) {
  if (state.detail.key !== key || !state.detail.data) return;
  const current = Array.isArray(state.detail.data.messages) ? state.detail.data.messages : [];
  state.detail.data = { ...state.detail.data, messages: updater(current) };
}

function applyItemUpdate(item) {
  if (!isItemObject(item)) return;
  const k = itemKey(item.repo, item.number);
  applySeq += 1;
  latestItemApplySeq.set(k, { seq: applySeq, item });

  if (state.board.data && Array.isArray(state.board.data.items)) {
    const items = state.board.data.items.slice();
    const idx = items.findIndex((it) => it.repo === item.repo && it.number === item.number);
    if (idx >= 0) items[idx] = item;
    else items.unshift(item);
    state.board.data = { ...state.board.data, items };
  }

  if (state.detail.key === k && state.detail.data) {
    state.detail.data = { ...state.detail.data, ...item };
  }
}

function mergeFreshBoard(data, startApplySeq) {
  if (!data || !Array.isArray(data.items) || latestItemApplySeq.size === 0) return data;
  let items = null;
  for (const [k, entry] of latestItemApplySeq.entries()) {
    if (entry.seq <= startApplySeq) continue;
    if (!items) items = data.items.slice();
    const idx = items.findIndex((it) => itemKey(it.repo, it.number) === k);
    if (idx >= 0) items[idx] = entry.item;
    else items.unshift(entry.item);
  }
  return items ? { ...data, items } : data;
}

function mergeFreshDetail(data, startApplySeq) {
  if (!isItemObject(data)) return data;
  const entry = latestItemApplySeq.get(itemKey(data.repo, data.number));
  if (entry && entry.seq > startApplySeq) {
    return { ...data, ...entry.item };
  }
  return data;
}

function resetMutationTracking() {
  latestItemApplySeq.clear();
  confirmingItems.clear();
}

const LIVE_POLL_INTERVAL_MS = 3000;
const livePollTimers = new Map(); // traceKey -> timeoutId
let liveElapsedTimer = null;
let pendingAutoScrollRunId = null;

let sseDebounceTimer = null;
let renderFrameId = null;
let pendingDeferredRender = false;
let forceNextRender = false;

function scheduleSseRefresh() {
  if (sseDebounceTimer) clearTimeout(sseDebounceTimer);
  sseDebounceTimer = setTimeout(() => {
    sseDebounceTimer = null;
    refreshAll(true);
  }, 120);
}

const stream = createBoardStream({
  onBoardEvent: () => {
    scheduleSseRefresh();
  },
  onReconnect: () => {
    // Reload everything that may have changed while disconnected.
    refreshAll(true);
  },
  onDisconnect: () => {
    // Probe auth: if the drop was due to an expired session (401), redirect to Login immediately.
    loadBoard(true);
  },
  onStatusChange: (status) => {
    state.sseStatus = status;
    updateSsePill();
  },
});

function sseMeta(status) {
  if (status === 'live') return { label: 'Ao vivo', dot: 'status-dot-live' };
  if (status === 'reconnecting') return { label: 'Reconectando…', dot: 'status-dot-warn' };
  if (status === 'connecting') return { label: 'Conectando…', dot: 'status-dot-warn' };
  return { label: 'Offline', dot: 'status-dot-crit' };
}

function updateSsePill() {
  const pill = document.getElementById('sse-status-pill');
  if (!pill) return;
  const { label, dot } = sseMeta(state.sseStatus);
  const dotEl = pill.querySelector('.status-dot');
  const textEl = pill.querySelector('.sse-label');
  if (dotEl) dotEl.className = `status-dot ${dot}`;
  if (textEl) textEl.textContent = label;
}

function updateNotifyPill() {
  const pill = document.getElementById('notify-status-pill');
  if (!pill) return;
  const { label, dot, title } = notifyMeta(state.board.data?.notifications);
  const dotEl = pill.querySelector('.status-dot');
  const textEl = pill.querySelector('.notify-label');
  if (dotEl) dotEl.className = `status-dot ${dot}`;
  if (textEl) textEl.textContent = label;
  pill.title = title;
}

function parseHash() {
  const hash = (window.location.hash || '').replace(/^#/, '');
  if (!hash || hash === 'overview') return { view: 'overview', repo: null, number: null };
  if (hash === 'board') return { view: 'board', repo: null, number: null };
  if (hash === 'agents') return { view: 'agents', repo: null, number: null };
  if (hash === 'projects') return { view: 'projects', repo: null, number: null };
  if (hash === 'metrics') return { view: 'metrics', repo: null, number: null };
  if (hash === 'health') return { view: 'health', repo: null, number: null };
  const itemMatch = hash.match(/^item\/([^/]+\/[^/]+)\/(\d+)$/);
  if (itemMatch) {
    return {
      view: 'detail',
      repo: decodeURIComponent(itemMatch[1]),
      number: Number(itemMatch[2]),
    };
  }
  return { view: 'overview', repo: null, number: null };
}

function setHash(route) {
  let next = '#overview';
  if (route.view === 'board') next = '#board';
  else if (route.view === 'agents') next = '#agents';
  else if (route.view === 'projects') next = '#projects';
  else if (route.view === 'metrics') next = '#metrics';
  else if (route.view === 'health') next = '#health';
  else if (route.view === 'detail' && route.repo && route.number != null) {
    const [owner, name] = route.repo.split('/');
    next = `#item/${encodeURIComponent(owner)}/${encodeURIComponent(name)}/${route.number}`;
  }
  if (window.location.hash !== next) {
    window.location.hash = next;
  }
}

function handleAuthError(err) {
  if (err instanceof ApiError && err.status === 401) {
    if (sseDebounceTimer) {
      clearTimeout(sseDebounceTimer);
      sseDebounceTimer = null;
    }
    stopAllLivePolling();
    resetMutationTracking();
    state.auth = 'unauthenticated';
    stream.stop();
    clearSessionData();
    notify({ userAction: true });
    return true;
  }
  return false;
}

function stopLivePoll(key) {
  const timer = livePollTimers.get(key);
  if (timer) {
    clearTimeout(timer);
    livePollTimers.delete(key);
  }
}

function stopAllLivePolling() {
  for (const timer of livePollTimers.values()) {
    clearTimeout(timer);
  }
  livePollTimers.clear();
  if (liveElapsedTimer) {
    clearInterval(liveElapsedTimer);
    liveElapsedTimer = null;
  }
}

function ensureLiveElapsedTicker() {
  const item = state.detail.data;
  const hasActiveRun =
    state.auth === 'authenticated' &&
    state.route.view === 'detail' &&
    document.visibilityState === 'visible' &&
    Boolean(item) &&
    (isRunActive(item.run) ||
      (Array.isArray(item.runs) && item.runs.some((r) => isRunActive(r))) ||
      Array.from(state.detailUi.expandedRuns).some((runId) => {
        const run = findRunById(item, runId);
        const entry = state.runTraces[traceKey(item.repo, item.number, runId)];
        return isRunActive(run, entry?.data);
      }));

  if (hasActiveRun && !liveElapsedTimer) {
    liveElapsedTimer = setInterval(() => {
      if (document.visibilityState !== 'visible') return;
      const now = Date.now();
      for (const node of document.querySelectorAll('[data-live-elapsed]')) {
        const started = node.dataset.startedAt;
        if (started) node.textContent = formatDurationBetween(started, null, now);
      }
      for (const node of document.querySelectorAll('[data-live-elapsed-value]')) {
        const started = node.dataset.startedAt;
        if (started) node.textContent = formatDurationBetween(started, null, now);
      }
    }, 1000);
  } else if (!hasActiveRun && liveElapsedTimer) {
    clearInterval(liveElapsedTimer);
    liveElapsedTimer = null;
  }
}

function findRunById(item, runId) {
  if (!item || !runId) return null;
  if (item.run && item.run.id === runId) return item.run;
  if (Array.isArray(item.runs)) {
    const found = item.runs.find((r) => r && r.id === runId);
    if (found) return found;
  }
  const parts = item.plan && Array.isArray(item.plan.parts) ? item.plan.parts : [];
  for (const part of parts) {
    if (!part || !Array.isArray(part.runs)) continue;
    const found = part.runs.find((r) => r && r.id === runId);
    if (found) return found;
  }
  return null;
}

function isNearBottom() {
  const docEl = document.documentElement;
  const scrollBottom = window.scrollY + window.innerHeight;
  return docEl.scrollHeight - scrollBottom <= 120;
}

function canPollTrace(repo, number, runId) {
  if (state.auth !== 'authenticated') return false;
  if (state.route.view !== 'detail') return false;
  if (state.route.repo !== repo || state.route.number !== number) return false;
  if (document.visibilityState !== 'visible') return false;
  if (!state.detailUi.expandedRuns.has(runId)) return false;
  const item = state.detail.data;
  if (!item || item.repo !== repo || item.number !== number) return false;
  const run = findRunById(item, runId);
  const entry = state.runTraces[traceKey(repo, number, runId)];
  return isRunActive(run, entry?.data);
}

function syncLivePolling() {
  const item = state.detail.data;
  if (
    state.auth !== 'authenticated' ||
    state.route.view !== 'detail' ||
    document.visibilityState !== 'visible' ||
    !item
  ) {
    stopAllLivePolling();
    return;
  }

  for (const key of Array.from(livePollTimers.keys())) {
    const colonIdx = key.lastIndexOf(':');
    const runId = colonIdx >= 0 ? key.slice(colonIdx + 1) : '';
    if (!canPollTrace(item.repo, item.number, runId)) {
      stopLivePoll(key);
    }
  }

  for (const runId of state.detailUi.expandedRuns) {
    const key = traceKey(item.repo, item.number, runId);
    if (canPollTrace(item.repo, item.number, runId) && !livePollTimers.has(key)) {
      scheduleLivePoll(item.repo, item.number, runId);
    }
  }

  ensureLiveElapsedTicker();
}

function scheduleLivePoll(repo, number, runId) {
  const key = traceKey(repo, number, runId);
  stopLivePoll(key);
  if (!canPollTrace(repo, number, runId)) {
    ensureLiveElapsedTicker();
    return;
  }
  const timer = setTimeout(async () => {
    livePollTimers.delete(key);
    if (!canPollTrace(repo, number, runId)) {
      ensureLiveElapsedTicker();
      return;
    }
    await loadRunTrace(repo, number, runId, true);
    if (canPollTrace(repo, number, runId)) {
      scheduleLivePoll(repo, number, runId);
    } else {
      ensureLiveElapsedTicker();
    }
  }, LIVE_POLL_INTERVAL_MS);
  livePollTimers.set(key, timer);
  ensureLiveElapsedTicker();
}

function announceTraceChanges(runId, prevData, nextData) {
  if (!nextData) return;
  const last = state.detailUi.lastAnnounced[runId] || {};
  const prevSteps = prevData && Array.isArray(prevData.steps) ? prevData.steps : [];
  const nextSteps = Array.isArray(nextData.steps) ? nextData.steps : [];
  const lastStep = nextSteps.length > 0 ? nextSteps[nextSteps.length - 1] : null;

  if (prevData && prevData.live === true && nextData.live === false) {
    const runState = nextData.run && nextData.run.state;
    const msg =
      runState === 'failed'
        ? 'Execução terminou com falha.'
        : runState === 'stopped'
          ? 'Execução interrompida.'
          : 'Execução concluída.';
    announce(msg);
    state.detailUi.lastAnnounced[runId] = { live: false, seq: lastStep?.seq || 0 };
    return;
  }

  if (lastStep && lastStep.seq !== last.seq) {
    const shouldAnnounce =
      lastStep.kind === 'provider_switch' ||
      lastStep.kind === 'error' ||
      lastStep.status === 'failed' ||
      (lastStep.kind === 'phase' && prevData && nextSteps.length > prevSteps.length);
    if (shouldAnnounce) {
      announce(sanitizeSingleLine(lastStep.title || 'Execução atualizada.'));
    }
    state.detailUi.lastAnnounced[runId] = { live: Boolean(nextData.live), seq: lastStep.seq };
  }
}

async function loadRunTrace(repo, number, runId, silent = false) {
  const key = traceKey(repo, number, runId);
  const seq = (reqSeq.traces[key] || 0) + 1;
  reqSeq.traces[key] = seq;

  const existing = state.runTraces[key];
  const prevData = existing ? existing.data : null;
  const prevStepCount = prevData && Array.isArray(prevData.steps) ? prevData.steps.length : 0;
  const wasAtBottom = silent && isNearBottom();

  if (!silent || !existing) {
    state.runTraces[key] = {
      loading: true,
      error: null,
      data: prevData,
    };
    notify();
  }

  try {
    const data = await api.getRunTrace(repo, number, runId);
    if (reqSeq.traces[key] !== seq) return;
    if (state.detail.key !== `${repo}#${number}`) return;

    state.runTraces[key] = { loading: false, error: null, data };

    // Sync updated run metadata (state, tokens, problems, retry_at, error) into item detail if live run changed.
    if (data && data.run && state.detail.data && state.detail.data.repo === repo && state.detail.data.number === number) {
      const item = state.detail.data;
      if (item.run && item.run.id === runId) {
        item.run = { ...item.run, ...data.run };
      }
      if (Array.isArray(item.runs)) {
        const idx = item.runs.findIndex((r) => r.id === runId);
        if (idx >= 0) item.runs[idx] = { ...item.runs[idx], ...data.run };
      }
      const parts = item.plan && Array.isArray(item.plan.parts) ? item.plan.parts : [];
      for (const part of parts) {
        if (!part || !Array.isArray(part.runs)) continue;
        const idx = part.runs.findIndex((r) => r && r.id === runId);
        if (idx >= 0) part.runs[idx] = { ...part.runs[idx], ...data.run };
      }
    }

    // Auto-open failing step once per run trace load.
    if (data && data.available && !state.detailUi.autoOpenedSteps.has(key)) {
      const failing = findFailingStep(data);
      if (failing) {
        state.detailUi.expandedSteps.add(`${runId}:${failing.seq}`);
        state.detailUi.autoOpenedSteps.add(key);
      }
    }

    // If user clicked "Abrir passo que falhou" before trace finished loading, focus it now.
    if (state.detailUi.scrollToStep && state.detailUi.scrollToStep.runId === runId && state.detailUi.scrollToStep.seq === null) {
      const failing = findFailingStep(data);
      if (failing) {
        state.detailUi.expandedSteps.add(`${runId}:${failing.seq}`);
        state.detailUi.scrollToStep = { runId, seq: failing.seq };
      } else {
        state.detailUi.scrollToStep = null;
      }
    }

    const nextStepCount = data && Array.isArray(data.steps) ? data.steps.length : 0;
    if (silent && wasAtBottom && nextStepCount > prevStepCount && data && data.live) {
      pendingAutoScrollRunId = runId;
    }

    announceTraceChanges(runId, prevData, data);

    // Refresh board/detail once when a live run finishes so badges and problem panel reflect final state.
    if (prevData && prevData.live === true && data && data.live === false) {
      loadDetail(repo, number, true);
      loadBoard(true);
    }
  } catch (err) {
    if (reqSeq.traces[key] !== seq) return;
    if (handleAuthError(err)) return;
    state.runTraces[key] = {
      loading: false,
      error: err instanceof ApiError ? err.message : 'Erro ao carregar histórico da execução.',
      data: prevData,
    };
    if (!silent) {
      announce('Falha ao carregar histórico da execução.');
    }
  } finally {
    if (reqSeq.traces[key] === seq) {
      notify();
      syncLivePolling();
    }
  }
}

async function loadBoard(silent = false) {
  const seq = ++reqSeq.board;
  const startApplySeq = applySeq;
  if (!silent) {
    state.board.loading = true;
    state.board.error = null;
    notify();
  }
  try {
    const data = await api.getBoard();
    if (seq !== reqSeq.board) return;
    state.board.data = mergeFreshBoard(data, startApplySeq);
    state.board.error = null;
    state.auth = 'authenticated';
    updateNotifyPill();
  } catch (err) {
    if (seq !== reqSeq.board) return;
    if (handleAuthError(err)) return;
    state.board.error = err instanceof ApiError ? err.message : 'Erro ao carregar o quadro.';
  } finally {
    if (seq === reqSeq.board) {
      state.board.loading = false;
      notify();
    }
  }
}

async function loadProjects(silent = false) {
  const seq = ++reqSeq.projects;
  if (!silent) {
    state.projects.loading = true;
    state.projects.error = null;
  }
  try {
    const data = await api.getProjects();
    if (seq !== reqSeq.projects) return;
    state.projects.data = data;
    state.projects.error = null;
  } catch (err) {
    if (seq !== reqSeq.projects) return;
    if (handleAuthError(err)) return;
    state.projects.error = err instanceof ApiError ? err.message : 'Erro ao carregar projetos.';
  } finally {
    if (seq === reqSeq.projects) {
      state.projects.loading = false;
      notify();
    }
  }
}

async function loadPreparations(silent = false) {
  const seq = ++reqSeq.preparations;
  if (!silent) {
    state.preparations.loading = true;
    state.preparations.error = null;
  }
  try {
    const data = await api.listPreparations();
    if (seq !== reqSeq.preparations) return;
    state.preparations.data = data;
    state.preparations.error = null;
  } catch (err) {
    if (seq !== reqSeq.preparations) return;
    if (handleAuthError(err)) return;
    state.preparations.error = err instanceof ApiError ? err.message : 'Erro ao carregar preparações.';
  } finally {
    if (seq === reqSeq.preparations) {
      state.preparations.loading = false;
      notify();
    }
  }
}

function upsertPreparationLocal(prep) {
  if (!prep || !prep.repo) return;
  const cur = state.preparations.data || { preparations: [], open_count: 0, open_limit: 8, toolchains: [] };
  const list = Array.isArray(cur.preparations) ? cur.preparations.slice() : [];
  const idx = list.findIndex((p) => p.repo === prep.repo);
  if (idx >= 0) list[idx] = prep;
  else list.unshift(prep);
  const openCount = list.filter((p) => ['diagnosing', 'choices', 'pr_open', 'merged'].includes(p.state)).length;
  state.preparations.data = { ...cur, preparations: list, open_count: openCount };
}

async function loadAvailableProjects(silent = false) {
  const seq = ++reqSeq.availableProjects;
  if (!silent) {
    state.availableProjects.loading = true;
    state.availableProjects.error = null;
    notify();
  }
  try {
    const data = await api.getAvailableProjects();
    if (seq !== reqSeq.availableProjects) return;
    state.availableProjects.data = data;
    state.availableProjects.error = null;
  } catch (err) {
    if (seq !== reqSeq.availableProjects) return;
    if (handleAuthError(err)) return;
    state.availableProjects.error = err instanceof ApiError ? err.message : 'Erro ao listar repositórios disponíveis.';
  } finally {
    if (seq === reqSeq.availableProjects) {
      state.availableProjects.loading = false;
      notify();
    }
  }
}

async function refreshAvailableProjects() {
  state.availableProjects.refreshing = true;
  state.availableProjects.error = null;
  notify({ userAction: true });
  try {
    const data = await api.refreshAvailableProjects();
    state.availableProjects.data = data;
    state.availableProjects.error = null;
  } catch (err) {
    if (handleAuthError(err)) return;
    state.availableProjects.error = err instanceof ApiError ? err.message : 'Erro ao atualizar lista de repositórios.';
    showToast(state.availableProjects.error, 'error');
  } finally {
    state.availableProjects.refreshing = false;
    notify();
  }
}

async function loadAgents(silent = false) {
  const seq = ++reqSeq.agents;
  if (!silent) {
    state.agents.loading = true;
    state.agents.error = null;
    notify();
  }
  try {
    const data = await api.getAgents();
    if (seq !== reqSeq.agents) return;
    state.agents.data = data;
    state.agents.error = null;
  } catch (err) {
    if (seq !== reqSeq.agents) return;
    if (handleAuthError(err)) return;
    state.agents.error = err instanceof ApiError ? err.message : 'Erro ao carregar agentes.';
  } finally {
    if (seq === reqSeq.agents) {
      state.agents.loading = false;
      notify();
    }
  }
}

async function loadModels(silent = false) {
  const seq = ++reqSeq.models;
  if (!silent) {
    state.models.loading = true;
    state.models.error = null;
    notify();
  }
  try {
    const data = await api.getModels();
    if (seq !== reqSeq.models) return;
    state.models.data = data;
    state.models.error = null;
  } catch (err) {
    if (seq !== reqSeq.models) return;
    if (handleAuthError(err)) return;
    state.models.error = err instanceof ApiError ? err.message : 'Erro ao carregar modelos.';
  } finally {
    if (seq === reqSeq.models) {
      state.models.loading = false;
      notify();
    }
  }
}

async function loadCLIs(silent = false) {
  const seq = ++reqSeq.clis;
  if (!silent) {
    state.clis.loading = true;
    state.clis.error = null;
    notify();
  }
  try {
    const data = await api.getCLIs();
    if (seq !== reqSeq.clis) return;
    state.clis.data = data;
    state.clis.error = null;
  } catch (err) {
    if (seq !== reqSeq.clis) return;
    if (handleAuthError(err)) return;
    // A dispatcher without the route has no agent runtime.
    if (err instanceof ApiError && err.status === 404) {
      state.clis.data = { enabled: false };
      state.clis.error = null;
    } else {
      state.clis.error = err instanceof ApiError ? err.message : 'Erro ao carregar as CLIs.';
    }
  } finally {
    if (seq === reqSeq.clis) {
      state.clis.loading = false;
      notify();
    }
  }
}

// applyCLIs takes the screen a write answered with, and drops reads started before it.
function applyCLIs(data) {
  reqSeq.clis += 1;
  state.clis = { loading: false, error: null, data };
  notify({ userAction: true });
  return data;
}

async function refreshModelsCatalog() {
  state.models.refreshing = true;
  notify({ userAction: true });
  try {
    const data = await api.refreshModels();
    state.models.data = data;
    state.models.error = null;
    showToast('Lista de modelos atualizada.', 'good');
  } catch (err) {
    if (handleAuthError(err)) return;
    showToast(err instanceof ApiError ? err.message : 'Não foi possível atualizar a lista de modelos.', 'error');
  } finally {
    state.models.refreshing = false;
    notify({ userAction: true });
  }
}

async function loadMetrics(silent = false) {
  const seq = ++reqSeq.metrics;
  if (!silent) {
    state.metrics.loading = true;
    state.metrics.error = null;
    notify();
  }
  try {
    const data = await api.getMetrics(state.metrics);
    if (seq !== reqSeq.metrics) return;
    state.metrics.data = data;
    state.metrics.error = null;
  } catch (err) {
    if (seq !== reqSeq.metrics) return;
    if (handleAuthError(err)) return;
    state.metrics.error = err instanceof ApiError ? err.message : 'Erro ao carregar métricas.';
  } finally {
    if (seq === reqSeq.metrics) {
      state.metrics.loading = false;
      notify();
    }
  }
}

async function loadHealth(silent = false) {
  const seq = ++reqSeq.health;
  if (!silent) {
    state.health.loading = true;
    state.health.error = null;
    notify();
  }
  try {
    const data = await api.getFactoryHealth();
    if (seq !== reqSeq.health) return;
    state.health.data = data;
    state.health.error = null;
  } catch (err) {
    if (seq !== reqSeq.health) return;
    if (handleAuthError(err)) return;
    state.health.error = err instanceof ApiError ? err.message : 'Erro ao carregar a saúde da factory.';
  } finally {
    if (seq === reqSeq.health) {
      state.health.loading = false;
      notify();
    }
  }
}

async function investigate(fingerprint) {
  if (state.health.pending !== null) return;
  state.health.pending = fingerprint;
  notify({ userAction: true });
  try {
    const data = await api.investigate(fingerprint);
    // An older load must not replace this newer answer.
    reqSeq.health++;
    state.health.data = data;
    state.health.error = null;
    showToast('Investigação na fila.', 'good');
  } catch (err) {
    if (handleAuthError(err)) return;
    showToast(err instanceof ApiError ? err.message : 'Não foi possível pedir a investigação.', 'error');
    void loadHealth(true);
  } finally {
    state.health.pending = null;
    notify({ userAction: true });
  }
}

async function loadDetail(repo, number, silent = false) {
  const seq = ++reqSeq.detail;
  const startApplySeq = applySeq;
  const key = `${repo}#${number}`;
  const changed = state.detail.key !== key;
  state.detail.key = key;
  if (changed) {
    stopAllLivePolling();
    state.detail.data = null;
    resetDetailUi(key);
  }
  if (!silent) {
    state.detail.loading = true;
    state.detail.error = null;
    notify();
  }
  try {
    const data = await api.getItem(repo, number);
    if (seq !== reqSeq.detail) return;
    if (state.detail.key === key) {
      const merged = mergeFreshDetail(data, startApplySeq);
      state.detail.data = merged;
      state.detail.error = null;
    }
  } catch (err) {
    if (seq !== reqSeq.detail) return;
    if (handleAuthError(err)) return;
    if (state.detail.key === key) {
      state.detail.error = err instanceof ApiError ? err.message : 'Erro ao carregar item.';
    }
  } finally {
    if (seq === reqSeq.detail && state.detail.key === key) {
      state.detail.loading = false;
      notify();
      syncLivePolling();
    }
  }
}

async function refreshAll(silent = false) {
  const tasks = [loadBoard(silent), loadProjects(silent), loadAgents(silent)];
  if (state.route.view === 'agents' || state.models.data) {
    tasks.push(loadModels(silent));
  }
  if (state.route.view === 'agents' || state.route.view === 'detail' || state.clis.data) {
    tasks.push(loadCLIs(silent));
  }
  if (state.route.view === 'metrics' || state.metrics.data) {
    tasks.push(loadMetrics(silent));
  }
  if (state.route.view === 'health' || state.health.data) {
    tasks.push(loadHealth(silent));
  }
  if (state.route.view === 'detail' && state.route.repo && state.route.number != null) {
    tasks.push(loadDetail(state.route.repo, state.route.number, silent));
  }
  await Promise.all(tasks);
}

const actions = {
  loadHealth,
  investigate,
  navigate(view) {
    stopAllLivePolling();
    state.route = { view, repo: null, number: null };
    setHash(state.route);
    if (view === 'agents' && !state.agents.data) loadAgents();
    if (view === 'agents' && !state.models.data) loadModels();
    if (view === 'agents') loadCLIs(Boolean(state.clis.data));
    if (view === 'projects' && !state.availableProjects.data) loadAvailableProjects();
    if (view === 'projects' && !state.preparations.data) loadPreparations();
    if (view === 'metrics' && !state.metrics.data) loadMetrics();
    if (view === 'health') loadHealth(Boolean(state.health.data));
    notify({ userAction: true });
  },

  openItem(repo, number, forceReload = false) {
    state.route = { view: 'detail', repo, number };
    setHash(state.route);
    if (forceReload || state.detail.key !== `${repo}#${number}`) {
      state.detail.data = null;
    }
    if (!state.clis.data) void loadCLIs(true);
    loadDetail(repo, number);
    notify({ userAction: true });
  },

  selectPart(partId) {
    if (!partId) return;
    if (state.detailUi.selectedPart === partId) return;
    state.detailUi.selectedPart = partId;
    notify({ userAction: true });
  },

  toggleRun(item, runId, forceOpen) {
    if (!item || !runId) return;
    const key = traceKey(item.repo, item.number, runId);
    const currentlyOpen = state.detailUi.expandedRuns.has(runId);
    const nextOpen = typeof forceOpen === 'boolean' ? forceOpen : !currentlyOpen;
    if (nextOpen === currentlyOpen) return;
    if (!nextOpen) {
      state.detailUi.expandedRuns.delete(runId);
      stopLivePoll(key);
      ensureLiveElapsedTicker();
    } else {
      state.detailUi.expandedRuns.add(runId);
      const existing = state.runTraces[key];
      if (!existing || existing.error || !existing.data || isRunActive(findRunById(item, runId), existing.data)) {
        loadRunTrace(item.repo, item.number, runId, false);
      }
      syncLivePolling();
    }
    notify({ userAction: true });
  },

  toggleStep(runId, seq) {
    const sk = `${runId}:${seq}`;
    if (state.detailUi.expandedSteps.has(sk)) {
      state.detailUi.expandedSteps.delete(sk);
    } else {
      state.detailUi.expandedSteps.add(sk);
    }
    notify({ userAction: true });
  },

  setRunFilter(runId, filter) {
    state.detailUi.runFilters[runId] = filter === 'problems' ? 'problems' : 'all';
    const item = state.detail.data;
    const entry = item ? state.runTraces[traceKey(item.repo, item.number, runId)] : null;
    const steps = entry?.data && Array.isArray(entry.data.steps) ? entry.data.steps : [];
    const count =
      filter === 'problems'
        ? steps.filter((s) => s.status === 'failed' || s.kind === 'error' || s.kind === 'provider_switch').length
        : steps.length;
    announce(
      filter === 'problems'
        ? `Mostrando só problemas: ${count} ${count === 1 ? 'passo' : 'passos'}.`
        : `Mostrando todos os passos: ${count}.`,
    );
    notify({ userAction: true });
  },

  toggleDiagnostics(runId) {
    if (state.detailUi.diagnosticsOpen.has(runId)) {
      state.detailUi.diagnosticsOpen.delete(runId);
    } else {
      state.detailUi.diagnosticsOpen.add(runId);
    }
    notify({ userAction: true });
  },

  openFailingStep(item, runId) {
    if (!item || !runId) return;
    const key = traceKey(item.repo, item.number, runId);
    state.detailUi.expandedRuns.add(runId);
    state.detailUi.runFilters[runId] = 'all';
    const entry = state.runTraces[key];
    if (entry && entry.data && entry.data.available) {
      const failing = findFailingStep(entry.data);
      if (failing) {
        state.detailUi.expandedSteps.add(`${runId}:${failing.seq}`);
        state.detailUi.scrollToStep = { runId, seq: failing.seq };
      } else {
        state.detailUi.scrollToStep = { runId, seq: -1 };
      }
      notify({ userAction: true });
      syncLivePolling();
    } else {
      state.detailUi.scrollToStep = { runId, seq: null };
      loadRunTrace(item.repo, item.number, runId, false);
      notify({ userAction: true });
    }
  },

  async copyRunReport(item, run) {
    if (!item || !run) return;
    const key = traceKey(item.repo, item.number, run.id);
    const trace = state.runTraces[key]?.data || null;
    const report = buildRunReportText({ item, run, trace });
    const ok = await copyPlainText(report);
    if (ok) {
      showToast('Relatório copiado para a área de transferência.', 'good');
      announce('Relatório copiado.');
    } else {
      showToast('Não foi possível copiar o relatório.', 'error');
      announce('Não foi possível copiar o relatório.');
    }
  },

  loadRunTrace,

  setFilter(key, value) {
    state.filters[key] = value;
    notify({ userAction: true });
  },

  resetFilters() {
    state.filters = { repo: 'all', type: 'all', priority: 'all' };
    notify({ userAction: true });
  },

  flushPendingRender() {
    if (pendingDeferredRender) {
      pendingDeferredRender = false;
      scheduleRender();
    }
  },

  loadBoard,
  loadProjects,
  loadAvailableProjects,
  refreshAvailableProjects,
  loadPreparations,
  async startPreparation(repo) {
    const prep = await api.startPreparation(repo);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  async retryPreparation(repo) {
    const prep = await api.retryPreparation(repo);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  async previewPreparation(repo, choices) {
    const prep = await api.previewPreparation(repo, choices);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  async openPreparationPR(repo, diffHash) {
    try {
      const prep = await api.openPreparationPR(repo, diffHash);
      upsertPreparationLocal(prep);
      notify({ userAction: true });
      return prep;
    } catch (err) {
      if (err instanceof ApiError && err.data?.preparation) {
        upsertPreparationLocal(err.data.preparation);
        notify({ userAction: true });
      }
      throw err;
    }
  },
  async refreshPreparation(repo) {
    const prep = await api.refreshPreparation(repo);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  async connectPreparedProject(repo, payload) {
    const prep = await api.connectPreparedProject(repo, payload);
    upsertPreparationLocal(prep);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    notify({ userAction: true });
    return prep;
  },
  async cancelPreparation(repo) {
    const prep = await api.cancelPreparation(repo);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  checkProject: (repo, checks) => api.checkProject(repo, checks),
  async createProjectLabels(repo, labels) {
    return api.createProjectLabels(repo, labels);
  },
  async connectProject(payload) {
    const created = await api.connectProject(payload);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    return created;
  },
  async pauseProject(repo, activeRunAction) {
    const updated = await api.pauseProject(repo, activeRunAction);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    return updated;
  },
  async resumeProject(repo) {
    const updated = await api.resumeProject(repo);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    return updated;
  },
  async disconnectProject(repo) {
    const res = await api.disconnectProject(repo);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    return res;
  },
  loadAgents,
  loadModels,
  refreshModelsCatalog,
  loadCLIs,
  roleAgents(role) {
    return (state.clis.data?.roles || []).find((r) => r.role === role) || null;
  },
  async saveRoleAgents(role, entries, version) {
    return applyCLIs(await api.saveRoleAgents(role, entries, version));
  },
  async resetRoleAgents(role, version) {
    return applyCLIs(await api.resetRoleAgents(role, version));
  },
  async testRoleAgent(role, entry) {
    const result = await api.testRoleAgent(role, entry);
    // A test can change which CLIs and models are ready.
    await loadCLIs(true);
    return result;
  },
  async testRoleModels(role, models) {
    return api.testModels(role, models);
  },
  async saveRoleModels(role, models, version) {
    const data = await api.saveModels(role, models, version);
    state.models.data = data;
    state.models.error = null;
    notify({ userAction: true });
    return data;
  },
  async resetRoleModels(role, version) {
    const data = await api.resetModels(role, version);
    state.models.data = data;
    state.models.error = null;
    notify({ userAction: true });
    return data;
  },
  notifyUserAction() {
    notify({ userAction: true });
  },
  handleAuthError,
  loadMetrics,
  // The select keeps the focus after a change, so this render cannot wait for it.
  async setMetricsFilter(filter) {
    Object.assign(state.metrics, filter);
    notify({ userAction: true });
    await loadMetrics();
    notify({ userAction: true });
  },
  refreshAll,

  openCreateModal() {
    const repos = Array.from(new Set([
      ...((state.projects.data?.projects || []).map((p) => p.repo)),
      ...((state.board.data?.items || []).map((it) => it.repo)),
    ])).sort();
    openCreateItemDialog({
      repos,
      onCreated: (created) => {
        if (isItemObject(created)) {
          applyItemUpdate(created);
          notify({ userAction: true });
        }
        if (state.sseStatus !== 'live') {
          void refreshAll(true);
        }
      },
    });
  },

  async moveItem(item, toStage) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let approving = false;
    try {
      approving = toStage === 'ready' && item.owner_action === 'approve_spec';
      if (approving && typeof item.body_markdown !== 'string') {
        item = await api.getItem(item.repo, item.number);
      }
      if (approving && (!item.content_version || typeof item.body_markdown !== 'string' ||
          item.owner_action !== 'approve_spec' || !item.allowed_moves?.includes('ready'))) {
        showToast('A aprovação mudou. Abra o item e leia a versão atual.', 'error');
        void refreshAll(true);
        return;
      }
      if (needsMoveConfirmation(item, toStage)) {
        const paused = toStage === 'ready' && isProjectPaused(item, state.projects?.data?.projects);
        const baseBody = moveConfirmationText(item, toStage);
        const ok = await confirmDialog({
          title: approving ? 'Revisar e aprovar para Pronto' : `Mover para ${stageLabel(toStage)}`,
          body: paused ? `${baseBody} ${PROJECT_PAUSED_RESUME_NOTE}` : baseBody,
          preview: approving
            ? el('div', { class: 'modal-body markdown-body approval-preview', tabIndex: 0, 'aria-label': 'Texto para aprovação' },
                el('h3', { text: item.title }), renderSafeMarkdown(item.body_markdown))
            : null,
          confirmLabel: approving ? 'Aprovar para Pronto' : `Mover para ${stageLabel(toStage)}`,
        });
        if (!ok) return;
      }
    } catch (err) {
      if (handleAuthError(err)) return;
      showToast(err instanceof ApiError ? err.message : 'Não foi possível mover o item.', 'error');
      return;
    } finally {
      confirmingItems.delete(key);
    }

    if (state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'move', toStage, label: `Movendo para ${stageLabel(toStage)}…` };
    notify({ userAction: true });
    try {
      const updated = await api.moveItem(item.repo, item.number, {
        from: item.stage, to: toStage, contentVersion: approving ? item.content_version : undefined,
      });
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      const pausedToast = toStage === 'ready' && isProjectPaused(item, state.projects?.data?.projects);
      showToast(
        pausedToast
          ? `Item #${item.number} movido para ${stageLabel(toStage)}. ${PROJECT_PAUSED_RESUME_NOTE}`
          : `Item #${item.number} movido para ${stageLabel(toStage)}.`,
        'good',
      );
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
        showToast(err.message, 'error');
        notify({ userAction: true });
        return;
      }
      showToast(err instanceof ApiError ? err.message : 'Não foi possível mover o item.', 'error');
      notify({ userAction: true });
    }
  },

  async retryItem(item) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let ok = false;
    const paused = isProjectPaused(item, state.projects?.data?.projects);
    try {
      ok = await confirmDialog({
        title: 'Tentar execução novamente',
        body: [
          item.run?.blocked_reason
            ? `O agente pediu uma decisão. Sem responder, a execução pode parar pelo mesmo motivo. Reexecutar "${item.title}" consome cota de modelo.`
            : `Reexecutar o agente para "${item.title}" consome cota de modelo.`,
          paused ? PROJECT_PAUSED_RESUME_NOTE : '',
          'Deseja confirmar?',
        ].filter(Boolean).join(' '),
        confirmLabel: 'Confirmar nova tentativa',
      });
    } finally {
      confirmingItems.delete(key);
    }
    if (!ok || state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'retry', label: 'Solicitando nova tentativa…' };
    notify({ userAction: true });
    try {
      const updated = await api.retryItem(item.repo, item.number);
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast(
        paused
          ? `Nova tentativa registrada para #${item.number}. ${PROJECT_PAUSED_RESUME_NOTE}`
          : `Nova tentativa solicitada para #${item.number}.`,
        'good',
      );
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Falha ao solicitar nova tentativa.', 'error');
      notify({ userAction: true });
    }
  },

  async sendMessage(item, input = {}) {
    if (!item || !item.repo || item.number == null) return;
    if (!state.detailUi.messageDraft) state.detailUi.messageDraft = createMessageDraft();
    const draft = state.detailUi.messageDraft;
    if (draft.sending) return;
    const key = itemKey(item.repo, item.number);
    const to = String(input.to ?? draft.to ?? '').trim();
    const mode = String(input.mode ?? draft.mode ?? 'guide').trim() || 'guide';
    const text = String(input.text ?? draft.text ?? '');
    const changesScope = Boolean(input.changesScope ?? draft.changesScope);
    const trimmed = text.trim();
    if (!to) {
      draft.error = 'Escolha quem recebe a mensagem.';
      notify({ userAction: true });
      return;
    }
    if (!trimmed) {
      draft.error = 'Escreva a mensagem antes de enviar.';
      notify({ userAction: true });
      return;
    }
    if (trimmed.length > 4000) {
      draft.error = 'A mensagem pode ter até 4000 caracteres.';
      notify({ userAction: true });
      return;
    }
    const signature = JSON.stringify([to, mode, trimmed, changesScope]);
    const id = draft.pendingId && draft.pendingSignature === signature ? draft.pendingId : newMessageId();
    const payload = { id, to, mode, text: trimmed, changes_scope: changesScope };
    draft.sending = true;
    draft.error = null;
    notify({ userAction: true });
    try {
      const res = await api.sendMessage(item.repo, item.number, payload);
      draft.sending = false;
      draft.error = null;
      draft.pendingId = null;
      draft.pendingSignature = null;
      draft.pendingPayload = null;
      const draftStillSame = JSON.stringify([draft.to, draft.mode, String(draft.text || '').trim(), Boolean(draft.changesScope)]) === signature;
      if (draftStillSame) {
        draft.text = '';
        draft.changesScope = false;
      }
      let applied = false;
      if (isItemObject(res)) {
        applyItemUpdate(res);
        applied = true;
      }
      const list = messageListFromResponse(res);
      if (list) {
        updateDetailMessages(key, () => list.slice());
        applied = true;
      } else {
        const sent = messageFromResponse(res);
        if (sent) {
          updateDetailMessages(key, (cur) => {
            if (cur.some((m) => m && m.id === sent.id)) return cur.map((m) => (m && m.id === sent.id ? sent : m));
            return cur.concat(sent);
          });
          applied = true;
        }
      }
      if (!applied) {
        try {
          const data = await api.getMessages(item.repo, item.number);
          const fetched = Array.isArray(data) ? data : messageListFromResponse(data);
          if (fetched) updateDetailMessages(key, () => fetched.slice());
        } catch (err) {
          if (handleAuthError(err)) return;
        }
      }
      showToast(
        changesScope
          ? 'Mensagem enviada. O item volta para Refinamento e precisa de uma nova aprovação.'
          : 'Mensagem enviada.',
        'good',
      );
      announce('Mensagem enviada.');
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') void refreshAll(true);
    } catch (err) {
      draft.sending = false;
      if (handleAuthError(err)) return;
      draft.pendingId = id;
      draft.pendingSignature = signature;
      draft.pendingPayload = { to: payload.to, mode: payload.mode, text: payload.text, changesScope: payload.changes_scope };
      draft.error = err instanceof ApiError ? err.message : 'Não foi possível enviar a mensagem.';
      showToast(draft.error, 'error');
      announce('Não foi possível enviar a mensagem. Tente novamente.');
      notify({ userAction: true });
    }
  },

  async answerItem(item, runId, answer) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'answer', label: 'Enviando resposta…' };
    notify({ userAction: true });
    try {
      const updated = await api.answerItem(item.repo, item.number, runId, answer);
      delete state.pendingItems[key];
      if (state.detailUi?.answers) delete state.detailUi.answers[`${key}:${runId}`];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast('Resposta enviada.', 'good');
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) void loadDetail(item.repo, item.number, true);
      if (state.sseStatus !== 'live') void refreshAll(true);
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Não foi possível enviar a resposta.', 'error');
      notify({ userAction: true });
    }
  },

  async acceptHistory(item) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let ok = false;
    try {
      ok = await confirmDialog({
        title: 'Aceitar o histórico de labels',
        body: `O despachante não conseguiu determinar quem aplicou ou removeu cada label de "${item.title}". Ao aceitar, você confirma que o histórico atual de labels desta issue está correto e que ela pode voltar a ser executada. Nenhuma outra decisão é tomada aqui.`,
        confirmLabel: 'Aceitar histórico',
      });
    } finally {
      confirmingItems.delete(key);
    }
    if (!ok || state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'accept_history', label: 'Aceitando histórico…' };
    notify({ userAction: true });
    try {
      const updated = await api.retryItem(item.repo, item.number, { acceptHistory: true });
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast(`Histórico de labels aceito para #${item.number}.`, 'good');
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Não foi possível aceitar o histórico.', 'error');
      notify({ userAction: true });
    }
  },

  async closeItem(item, { withoutStaging = false } = {}) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let choice = null;
    try {
      choice = await closeTaskDialog({ item, withoutStaging });
    } finally {
      confirmingItems.delete(key);
    }
    if (!choice || state.pendingItems[key]) return;
    state.pendingItems[key] = {
      action: 'close',
      label: choice.withoutStaging ? 'Concluindo sem homologação…' : 'Encerrando task…',
    };
    notify({ userAction: true });
    try {
      const updated = await api.closeItem(item.repo, item.number, choice);
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast(
        choice.outcome === 'cancelled'
          ? `Task #${item.number} cancelada.`
          : choice.withoutStaging
            ? `Task #${item.number} concluída sem homologação.`
            : `Task #${item.number} concluída.`,
        'good',
      );
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Não foi possível encerrar a task.', 'error');
      notify({ userAction: true });
    }
  },

  async stopItem(item) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let ok = false;
    try {
      ok = await confirmDialog({
        title: 'Parar execução em curso',
        body: `Interromper a execução atual de "${item.title}"? O progresso não salvo do agente será descartado.`,
        confirmLabel: 'Parar execução',
        danger: true,
      });
    } finally {
      confirmingItems.delete(key);
    }
    if (!ok || state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'stop', label: 'Parando execução…' };
    notify({ userAction: true });
    try {
      const updated = await api.stopItem(item.repo, item.number);
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast(`Parada solicitada para #${item.number}.`, 'warn');
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Falha ao interromper execução.', 'error');
      notify({ userAction: true });
    }
  },

  async logout() {
    if (sseDebounceTimer) {
      clearTimeout(sseDebounceTimer);
      sseDebounceTimer = null;
    }
    stopAllLivePolling();
    resetMutationTracking();
    stream.stop();
    try {
      await api.logout();
    } catch {
      // ignore
    }
    state.auth = 'unauthenticated';
    clearSessionData();
    notify({ userAction: true });
  },
};

function renderHeader() {
  const { label: sseLabel, dot: sseDot } = sseMeta(state.sseStatus);
  const { label: notifyLabel, dot: notifyDot, title: notifyTitle } = notifyMeta(state.board.data?.notifications);

  return el(
    'header',
    { class: 'topbar' },
    el(
      'div',
      { class: 'brand' },
      el('div', { class: 'brand-mark' }, icon('spark', 'icon')),
      el(
        'div',
        null,
        el('div', { class: 'brand-title', text: 'AI Town Factory' }),
        el('div', { class: 'brand-sub', text: 'Painel de controle' }),
      ),
    ),
    el(
      'div',
      { class: 'topbar-actions' },
      el(
        'span',
        { id: 'sse-status-pill', class: 'sse-pill', role: 'status', 'aria-live': 'polite' },
        el('span', { class: `status-dot ${sseDot}` }),
        el('span', { class: 'sse-label', text: sseLabel }),
      ),
      el(
        'span',
        { id: 'notify-status-pill', class: 'sse-pill', role: 'status', 'aria-live': 'polite', title: notifyTitle },
        el('span', { class: `status-dot ${notifyDot}` }),
        el('span', { class: 'notify-label', text: notifyLabel }),
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          dataset: { focusKey: 'header-new-item' },
          onClick: () => actions.openCreateModal(),
        },
        icon('plus', 'icon icon-xs'),
        'Novo item',
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'icon-btn',
          'aria-label': 'Atualizar dados',
          title: 'Atualizar dados',
          dataset: { focusKey: 'header-refresh' },
          onClick: () => refreshAll(false),
        },
        icon('refresh', 'icon icon-sm'),
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'icon-btn',
          'aria-label': state.theme === 'dark' ? 'Ativar tema claro' : 'Ativar tema escuro',
          title: state.theme === 'dark' ? 'Tema claro' : 'Tema escuro',
          dataset: { focusKey: 'header-theme' },
          onClick: () => toggleTheme(),
        },
        icon(state.theme === 'dark' ? 'sun' : 'moon', 'icon icon-sm'),
      ),
      el(
        'button',
        {
          type: 'button',
          class: 'icon-btn',
          'aria-label': 'Sair',
          title: 'Sair',
          dataset: { focusKey: 'header-logout' },
          onClick: () => actions.logout(),
        },
        icon('logout', 'icon icon-sm'),
      ),
    ),
  );
}

function renderNav() {
  const items = state.board.data?.items || [];
  const ownerCount = items.filter((it) => it.needs_owner || isAwaitingOwnerMerge(it)).length;
  const activeView = state.route.view === 'detail' ? 'board' : state.route.view;

  const tabs = [
    { id: 'overview', label: 'Visão geral', icon: 'overview', count: ownerCount > 0 ? ownerCount : null },
    { id: 'board', label: 'Quadro', icon: 'board', count: items.length > 0 ? items.length : null },
    { id: 'agents', label: 'Agentes', icon: 'agents', count: null },
    { id: 'projects', label: 'Projetos', icon: 'server', count: null },
    { id: 'metrics', label: 'Métricas', icon: 'metrics', count: null },
    { id: 'health', label: 'Saúde', icon: 'shield', count: null },
  ];

  return el(
    'nav',
    { class: 'primary-nav', 'aria-label': 'Navegação principal' },
    ...tabs.map((t) =>
      el(
        'button',
        {
          type: 'button',
          class: 'nav-btn',
          dataset: { focusKey: `nav-${t.id}` },
          'aria-current': activeView === t.id ? 'page' : null,
          onClick: () => actions.navigate(t.id),
        },
        icon(t.icon, 'icon icon-sm'),
        el('span', { text: t.label }),
        t.count !== null ? el('span', { class: 'nav-count', text: String(t.count) }) : null,
      ),
    ),
  );
}

function renderStaleBanner() {
  const data = state.board.data;
  if (!data) return null;
  if (data.github_ok !== false && !data.stale) return null;

  const isGithubDown = data.github_ok === false;
  const msg = isGithubDown
    ? `Falha ao sincronizar com o GitHub. Exibindo últimos dados conhecidos (${formatTime(data.generated_at)}).`
    : `Os dados exibidos estão desatualizados (última atualização às ${formatTime(data.generated_at)}).`;

  return el(
    'div',
    { class: `alert-banner ${isGithubDown ? 'alert-banner-crit' : ''}`.trim(), role: 'alert' },
    el(
      'div',
      { class: 'alert-banner-main' },
      icon('alert', 'icon icon-sm'),
      el('span', { text: msg }),
    ),
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        dataset: { focusKey: 'stale-retry' },
        onClick: () => refreshAll(false),
      },
      'Tentar agora',
    ),
  );
}

function shouldDeferRender() {
  if (state.auth === 'unauthenticated') return false;
  if (state.selectOpen) {
    const active = document.activeElement;
    if (!active || active.tagName !== 'SELECT' || !active.closest('.filter-bar')) {
      state.selectOpen = false;
    }
  }
  const editingSelect = Boolean(document.activeElement?.matches?.('.agent-editor select, .metrics-filters select'));
  return state.isDragging || state.selectOpen || editingSelect;
}

function captureUiSnapshot(root) {
  const active = document.activeElement;
  let focusKey = null;
  let focusId = null;
  if (active && root.contains(active)) {
    if (active.dataset && active.dataset.focusKey) focusKey = active.dataset.focusKey;
    else if (active.id) focusId = active.id;
  }
  const boardEl = root.querySelector('.kanban-board');
  const mobileBarEl = root.querySelector('.mobile-stage-bar');
  const innerScrolls = [];
  for (const node of root.querySelectorAll('[data-scroll-key]')) {
    if (node.scrollTop > 0 || node.scrollLeft > 0) {
      innerScrolls.push({
        key: node.dataset.scrollKey,
        top: node.scrollTop,
        left: node.scrollLeft,
      });
    }
  }
  return {
    focusKey,
    focusId,
    winX: window.scrollX,
    winY: window.scrollY,
    boardScrollLeft: boardEl ? boardEl.scrollLeft : null,
    mobileBarScrollLeft: mobileBarEl ? mobileBarEl.scrollLeft : null,
    innerScrolls,
  };
}

function restoreUiSnapshot(root, snap) {
  if (!snap) return;
  if (snap.boardScrollLeft !== null) {
    const boardEl = root.querySelector('.kanban-board');
    if (boardEl) boardEl.scrollLeft = snap.boardScrollLeft;
  }
  if (snap.mobileBarScrollLeft !== null) {
    const mobileBarEl = root.querySelector('.mobile-stage-bar');
    if (mobileBarEl) mobileBarEl.scrollLeft = snap.mobileBarScrollLeft;
  }
  if (snap.innerScrolls && snap.innerScrolls.length > 0) {
    const map = new Map(snap.innerScrolls.map((s) => [s.key, s]));
    for (const node of root.querySelectorAll('[data-scroll-key]')) {
      const saved = map.get(node.dataset.scrollKey);
      if (saved) {
        node.scrollTop = saved.top;
        node.scrollLeft = saved.left;
      }
    }
  }
  if (state.detailUi && state.detailUi.scrollToStep && state.detailUi.scrollToStep.seq !== null) {
    const { runId, seq } = state.detailUi.scrollToStep;
    state.detailUi.scrollToStep = null;
    const targetRow = seq >= 0
      ? Array.from(root.querySelectorAll('[data-step-key]')).find((n) => n.dataset.stepKey === `${runId}:${seq}`)
      : Array.from(root.querySelectorAll('[data-run-id]')).find((n) => n.dataset.runId === runId);
    if (targetRow) {
      targetRow.scrollIntoView({ behavior: 'smooth', block: 'center' });
      const focusTarget = targetRow.querySelector('.step-toggle-btn') || targetRow.querySelector('button') || targetRow;
      if (focusTarget && typeof focusTarget.focus === 'function') {
        if (!focusTarget.hasAttribute('tabindex') && focusTarget.tagName !== 'BUTTON') {
          focusTarget.setAttribute('tabindex', '-1');
        }
        focusTarget.focus({ preventScroll: true });
      }
      return;
    }
  }
  if (pendingAutoScrollRunId) {
    pendingAutoScrollRunId = null;
    window.scrollTo(snap.winX, document.documentElement.scrollHeight);
  } else if (snap.winX || snap.winY) {
    window.scrollTo(snap.winX, snap.winY);
  }
  let target = null;
  if (snap.focusKey) {
    const all = root.querySelectorAll('[data-focus-key]');
    for (const node of all) {
      if (node.dataset.focusKey === snap.focusKey) {
        target = node;
        break;
      }
    }
  } else if (snap.focusId) {
    target = document.getElementById(snap.focusId);
  }
  if (target && typeof target.focus === 'function') {
    target.focus({ preventScroll: true });
  }
}

function renderAppNow() {
  const root = document.getElementById('app');
  if (!root) return;

  const forced = forceNextRender;
  forceNextRender = false;

  if (!forced && shouldDeferRender()) {
    pendingDeferredRender = true;
    return;
  }

  const snap = captureUiSnapshot(root);
  clearNode(root);

  if (state.auth === 'unauthenticated') {
    root.appendChild(
      renderLoginView({
        onSuccess: async () => {
          state.auth = 'authenticated';
          stream.start();
          await refreshAll(false);
        },
      }),
    );
    return;
  }

  root.appendChild(renderHeader());
  root.appendChild(renderNav());

  const staleBanner = renderStaleBanner();
  if (staleBanner) root.appendChild(staleBanner);

  const main = el('main', { id: 'main-content' });
  if (state.route.view === 'board') {
    main.appendChild(renderBoardView(state, actions));
  } else if (state.route.view === 'detail') {
    main.appendChild(renderDetailView(state, actions));
  } else if (state.route.view === 'agents') {
    main.appendChild(renderAgentsView(state, actions));
  } else if (state.route.view === 'projects') {
    main.appendChild(renderProjectsView(state, actions));
  } else if (state.route.view === 'metrics') {
    main.appendChild(renderMetricsView(state, actions));
  } else if (state.route.view === 'health') {
    main.appendChild(renderHealthView(state, actions));
  } else {
    main.appendChild(renderOverviewView(state, actions));
  }
  root.appendChild(main);
  restoreUiSnapshot(root, snap);
}

function scheduleRender(_state, opts = null) {
  if (opts && opts.userAction) {
    forceNextRender = true;
  }
  if (renderFrameId !== null) return;
  renderFrameId = requestAnimationFrame(() => {
    renderFrameId = null;
    renderAppNow();
  });
}

async function boot() {
  applyTheme(state.theme);
  state.route = parseHash();

  window.addEventListener('hashchange', () => {
    const next = parseHash();
    state.route = next;
    if (next.view === 'detail' && next.repo && next.number != null) {
      if (!state.clis.data) loadCLIs(true);
      loadDetail(next.repo, next.number);
    } else {
      stopAllLivePolling();
      if (next.view === 'metrics') {
        loadMetrics(Boolean(state.metrics.data));
      } else if (next.view === 'health') {
        loadHealth(Boolean(state.health.data));
      } else if (next.view === 'agents') {
        loadAgents(Boolean(state.agents.data));
        loadModels(Boolean(state.models.data));
        loadCLIs(Boolean(state.clis.data));
      } else if (next.view === 'projects') {
        loadProjects(Boolean(state.projects.data));
        loadAvailableProjects(Boolean(state.availableProjects.data));
        loadPreparations(Boolean(state.preparations.data));
      }
    }
    notify({ userAction: true });
  });

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      syncLivePolling();
      // Immediately refresh active expanded runs when tab returns to foreground.
      const item = state.detail.data;
      if (state.auth === 'authenticated' && state.route.view === 'detail' && item) {
        for (const runId of state.detailUi.expandedRuns) {
          if (canPollTrace(item.repo, item.number, runId)) {
            loadRunTrace(item.repo, item.number, runId, true);
          }
        }
      }
    } else {
      stopAllLivePolling();
    }
  });

  subscribe(scheduleRender);
  renderAppNow();

  await loadBoard(false);
  if (state.auth === 'authenticated') {
    stream.start();
    const extra = [loadProjects(true), loadAgents(true)];
    if (state.route.view === 'agents') extra.push(loadModels(false), loadCLIs(false));
    if (state.route.view === 'projects') {
      extra.push(loadAvailableProjects(false));
      extra.push(loadPreparations(false));
    }
    if (state.route.view === 'metrics') extra.push(loadMetrics(false));
    if (state.route.view === 'health') extra.push(loadHealth(false));
    if (state.route.view === 'detail' && state.route.repo && state.route.number != null) {
      extra.push(loadCLIs(Boolean(state.clis.data)));
      extra.push(loadDetail(state.route.repo, state.route.number, false));
    }
    await Promise.all(extra);
  }
}

boot();
