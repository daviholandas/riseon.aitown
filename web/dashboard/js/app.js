// Main entry point: routing, session handling, SSE live updates, theme, and coalesced view rendering.

import { api, ApiError, createBoardStream } from './api.js';
import {
  formatTime,
  moveConfirmationText,
  needsMoveConfirmation,
  stageLabel,
} from './format.js';
import { icon } from './icons.js';
import { renderSafeMarkdown } from './markdown.js';
import {
  applyTheme,
  clearSessionData,
  notify,
  state,
  subscribe,
  toggleTheme,
} from './state.js';
import { clearNode, confirmDialog, el, showToast } from './ui.js';
import { renderAgentsView } from './views/agents.js';
import { renderBoardView } from './views/board.js';
import { openCreateItemDialog } from './views/create-modal.js';
import { renderDetailView } from './views/detail.js';
import { renderLoginView } from './views/login.js';
import { renderMetricsView } from './views/metrics.js';
import { renderOverviewView } from './views/overview.js';

// Monotonic request sequence counters to ignore stale out-of-order responses.
const reqSeq = {
  board: 0,
  projects: 0,
  agents: 0,
  metrics: 0,
  detail: 0,
};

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

function parseHash() {
  const hash = (window.location.hash || '').replace(/^#/, '');
  if (!hash || hash === 'overview') return { view: 'overview', repo: null, number: null };
  if (hash === 'board') return { view: 'board', repo: null, number: null };
  if (hash === 'agents') return { view: 'agents', repo: null, number: null };
  if (hash === 'metrics') return { view: 'metrics', repo: null, number: null };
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
  else if (route.view === 'metrics') next = '#metrics';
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
    state.auth = 'unauthenticated';
    stream.stop();
    clearSessionData();
    notify({ userAction: true });
    return true;
  }
  return false;
}

async function loadBoard(silent = false) {
  const seq = ++reqSeq.board;
  if (!silent) {
    state.board.loading = true;
    state.board.error = null;
    notify();
  }
  try {
    const data = await api.getBoard();
    if (seq !== reqSeq.board) return;
    state.board.data = data;
    state.board.error = null;
    state.auth = 'authenticated';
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

async function loadMetrics(silent = false) {
  const seq = ++reqSeq.metrics;
  if (!silent) {
    state.metrics.loading = true;
    state.metrics.error = null;
    notify();
  }
  try {
    const data = await api.getMetrics();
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

async function loadDetail(repo, number, silent = false) {
  const seq = ++reqSeq.detail;
  const key = `${repo}#${number}`;
  const changed = state.detail.key !== key;
  state.detail.key = key;
  if (changed) {
    state.detail.data = null;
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
      state.detail.data = data;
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
    }
  }
}

async function refreshAll(silent = false) {
  const tasks = [loadBoard(silent), loadProjects(silent), loadAgents(silent)];
  if (state.route.view === 'metrics' || state.metrics.data) {
    tasks.push(loadMetrics(silent));
  }
  if (state.route.view === 'detail' && state.route.repo && state.route.number != null) {
    tasks.push(loadDetail(state.route.repo, state.route.number, silent));
  }
  await Promise.all(tasks);
}

const actions = {
  navigate(view) {
    state.route = { view, repo: null, number: null };
    setHash(state.route);
    if (view === 'agents' && !state.agents.data) loadAgents();
    if (view === 'metrics' && !state.metrics.data) loadMetrics();
    notify({ userAction: true });
  },

  openItem(repo, number, forceReload = false) {
    state.route = { view: 'detail', repo, number };
    setHash(state.route);
    if (forceReload || state.detail.key !== `${repo}#${number}`) {
      state.detail.data = null;
    }
    loadDetail(repo, number);
    notify({ userAction: true });
  },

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
  loadAgents,
  loadMetrics,
  refreshAll,

  openCreateModal() {
    const repos = Array.from(new Set([
      ...((state.projects.data?.projects || []).map((p) => p.repo)),
      ...((state.board.data?.items || []).map((it) => it.repo)),
    ])).sort();
    openCreateItemDialog({
      repos,
      onCreated: async () => {
        await refreshAll(true);
      },
    });
  },

  async moveItem(item, toStage) {
    try {
      const approving = toStage === 'ready' && item.owner_action === 'approve_spec';
      if (approving && typeof item.body_markdown !== 'string') {
        item = await api.getItem(item.repo, item.number);
      }
      if (approving && (!item.content_version || typeof item.body_markdown !== 'string' ||
          item.owner_action !== 'approve_spec' || !item.allowed_moves?.includes('ready'))) {
        showToast('A aprovação mudou. Abra o item e leia a versão atual.', 'error');
        await refreshAll(true);
        return;
      }
      if (needsMoveConfirmation(item, toStage)) {
        const ok = await confirmDialog({
          title: approving ? 'Revisar e aprovar para Pronto' : `Mover para ${stageLabel(toStage)}`,
          body: moveConfirmationText(item, toStage),
          preview: approving
            ? el('div', { class: 'modal-body markdown-body approval-preview', tabIndex: 0, 'aria-label': 'Texto para aprovação' },
                el('h3', { text: item.title }), renderSafeMarkdown(item.body_markdown))
            : null,
          confirmLabel: approving ? 'Aprovar para Pronto' : `Mover para ${stageLabel(toStage)}`,
        });
        if (!ok) return;
      }
      await api.moveItem(item.repo, item.number, {
        from: item.stage, to: toStage, contentVersion: approving ? item.content_version : undefined,
      });
      showToast(`Item #${item.number} movido para ${stageLabel(toStage)}.`, 'good');
      await refreshAll(true);
    } catch (err) {
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        showToast(err.message, 'error');
        await refreshAll(true);
        return;
      }
      showToast(err instanceof ApiError ? err.message : 'Não foi possível mover o item.', 'error');
    }
  },

  async retryItem(item) {
    const ok = await confirmDialog({
      title: 'Tentar execução novamente',
      body: `Reexecutar o agente para "${item.title}" consome cota de modelo. Deseja confirmar?`,
      confirmLabel: 'Confirmar nova tentativa',
    });
    if (!ok) return;
    try {
      await api.retryItem(item.repo, item.number);
      showToast(`Nova tentativa solicitada para #${item.number}.`, 'good');
      await refreshAll(true);
    } catch (err) {
      if (handleAuthError(err)) return;
      showToast(err instanceof ApiError ? err.message : 'Falha ao solicitar nova tentativa.', 'error');
    }
  },

  async acceptHistory(item) {
    const ok = await confirmDialog({
      title: 'Aceitar o histórico de labels',
      body: `O despachante não conseguiu determinar quem aplicou ou removeu cada label de "${item.title}". Ao aceitar, você confirma que o histórico atual de labels desta issue está correto e que ela pode voltar a ser executada. Nenhuma outra decisão é tomada aqui.`,
      confirmLabel: 'Aceitar histórico',
    });
    if (!ok) return;
    try {
      await api.retryItem(item.repo, item.number, { acceptHistory: true });
      showToast(`Histórico de labels aceito para #${item.number}.`, 'good');
      await refreshAll(true);
    } catch (err) {
      if (handleAuthError(err)) return;
      showToast(err instanceof ApiError ? err.message : 'Não foi possível aceitar o histórico.', 'error');
    }
  },

  async stopItem(item) {
    const ok = await confirmDialog({
      title: 'Parar execução em curso',
      body: `Interromper a execução atual de "${item.title}"? O progresso não salvo do agente será descartado.`,
      confirmLabel: 'Parar execução',
      danger: true,
    });
    if (!ok) return;
    try {
      await api.stopItem(item.repo, item.number);
      showToast(`Parada solicitada para #${item.number}.`, 'warn');
      await refreshAll(true);
    } catch (err) {
      if (handleAuthError(err)) return;
      showToast(err instanceof ApiError ? err.message : 'Falha ao interromper execução.', 'error');
    }
  },

  async logout() {
    if (sseDebounceTimer) {
      clearTimeout(sseDebounceTimer);
      sseDebounceTimer = null;
    }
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
  const ownerCount = items.filter((it) => it.needs_owner).length;
  const activeView = state.route.view === 'detail' ? 'board' : state.route.view;

  const tabs = [
    { id: 'overview', label: 'Visão geral', icon: 'overview', count: ownerCount > 0 ? ownerCount : null },
    { id: 'board', label: 'Quadro', icon: 'board', count: items.length > 0 ? items.length : null },
    { id: 'agents', label: 'Agentes', icon: 'agents', count: null },
    { id: 'metrics', label: 'Métricas', icon: 'metrics', count: null },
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
  return state.isDragging || state.selectOpen;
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
  return {
    focusKey,
    focusId,
    winX: window.scrollX,
    winY: window.scrollY,
    boardScrollLeft: boardEl ? boardEl.scrollLeft : null,
    mobileBarScrollLeft: mobileBarEl ? mobileBarEl.scrollLeft : null,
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
  if (snap.winX || snap.winY) {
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
  } else if (state.route.view === 'metrics') {
    main.appendChild(renderMetricsView(state, actions));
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
      loadDetail(next.repo, next.number);
    } else if (next.view === 'metrics') {
      loadMetrics(Boolean(state.metrics.data));
    } else if (next.view === 'agents') {
      loadAgents(Boolean(state.agents.data));
    }
    notify({ userAction: true });
  });

  subscribe(scheduleRender);
  renderAppNow();

  await loadBoard(false);
  if (state.auth === 'authenticated') {
    stream.start();
    const extra = [loadProjects(true), loadAgents(true)];
    if (state.route.view === 'metrics') extra.push(loadMetrics(false));
    if (state.route.view === 'detail' && state.route.repo && state.route.number != null) {
      extra.push(loadDetail(state.route.repo, state.route.number, false));
    }
    await Promise.all(extra);
  }
}

boot();
