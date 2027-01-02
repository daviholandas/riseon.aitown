// Reads of the API into the state. A newer request makes an older answer ignored.

import { ApiError, api } from '../api.js';
import { notify, resetDetailUi, state } from '../state.js';
import { showToast } from './notices.js';
import { applySeq, mergeFreshBoard, mergeFreshDetail } from './mutations.js';
import { stopAllLivePolling, syncLivePolling } from './polling.js';
import { handleAuthError } from './session.js';
import { emitStatus } from './status.js';

// Monotonic request sequence counters to ignore stale out-of-order responses.
export const reqSeq = {
  board: 0,
  projects: 0,
  availableProjects: 0,
  preparations: 0,
  agents: 0,
  models: 0,
  clis: 0,
  metrics: 0,
  autonomy: 0,
  health: 0,
  detail: 0,
  traces: {}, // traceKey -> seq
};

export async function loadBoard(silent = false) {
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
    emitStatus();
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

export async function loadProjects(silent = false) {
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

export async function loadPreparations(silent = false) {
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

export function upsertPreparationLocal(prep) {
  if (!prep || !prep.repo) return;
  const cur = state.preparations.data || { preparations: [], open_count: 0, open_limit: 8, toolchains: [] };
  const list = Array.isArray(cur.preparations) ? cur.preparations.slice() : [];
  const idx = list.findIndex((p) => p.repo === prep.repo);
  if (idx >= 0) list[idx] = prep;
  else list.unshift(prep);
  const openCount = list.filter((p) => ['diagnosing', 'choices', 'pr_open', 'merged'].includes(p.state)).length;
  state.preparations.data = { ...cur, preparations: list, open_count: openCount };
}

export async function loadAvailableProjects(silent = false) {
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

export async function refreshAvailableProjects() {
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

export async function loadAgents(silent = false) {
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

export async function loadModels(silent = false) {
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

export async function loadCLIs(silent = false) {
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
export function applyCLIs(data) {
  reqSeq.clis += 1;
  state.clis = { loading: false, error: null, data };
  notify({ userAction: true });
  return data;
}

export async function refreshModelsCatalog() {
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

export async function loadMetrics(silent = false) {
  const seq = ++reqSeq.metrics;
  const appliedFilter = { days: state.metrics.days, repo: state.metrics.repo };
  if (!silent) {
    state.metrics.loading = true;
    state.metrics.error = null;
    notify();
  }
  try {
    const data = await api.getMetrics(state.metrics);
    if (seq !== reqSeq.metrics) return;
    state.metrics.data = data;
    state.metrics.appliedFilter = appliedFilter;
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

// The metrics page has filters; Home always shows all projects. Without an answer it shows no number.
export async function loadAutonomy() {
  const seq = ++reqSeq.autonomy;
  let value = null;
  try {
    const data = await api.getMetrics({ days: 30, repo: '' });
    value = data.operations?.without_owner_fix_pct;
  } catch (err) {
    if (seq === reqSeq.autonomy) handleAuthError(err);
    return;
  }
  if (seq !== reqSeq.autonomy) return;
  state.autonomy = typeof value === 'number' ? Math.round(value) : null;
  notify();
}

export async function loadHealth(silent = false) {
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

export async function investigate(fingerprint) {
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

// loadArchive reads the first page, or adds the page that starts at before.
export async function loadArchive(before = '') {
  state.archive.loading = true;
  state.archive.error = null;
  notify();
  try {
    const page = await api.getArchive(before);
    const items = Array.isArray(page?.items) ? page.items : [];
    state.archive.data = {
      items: before ? [...(state.archive.data?.items || []), ...items] : items,
      nextBefore: page?.next_before || '',
    };
  } catch (err) {
    if (handleAuthError(err)) return;
    state.archive.error = err instanceof ApiError ? err.message : 'Não foi possível ler as tasks arquivadas.';
  } finally {
    state.archive.loading = false;
    notify();
  }
}

export async function loadDetail(repo, number, silent = false) {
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

export async function refreshAll(silent = false) {
  const tasks = [loadBoard(silent), loadProjects(silent), loadAgents(silent)];
  if (state.route.view === 'agents' || state.models.data) {
    tasks.push(loadModels(silent));
  }
  if (state.route.view === 'agents' || state.route.view === 'detail' || state.clis.data) {
    tasks.push(loadCLIs(silent));
  }
  if (state.route.view === 'overview') {
    tasks.push(loadAutonomy());
  }
  if (state.route.view === 'metrics' || state.metrics.data) {
    tasks.push(loadMetrics(silent));
  }
  if (state.route.view === 'health' || state.health.data) {
    tasks.push(loadHealth(silent));
  }
  if (state.route.view === 'archive') tasks.push(loadArchive());
  if (state.route.view === 'detail' && state.route.repo && state.route.number != null) {
    tasks.push(loadDetail(state.route.repo, state.route.number, silent));
  }
  await Promise.all(tasks);
}
