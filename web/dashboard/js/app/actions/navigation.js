// Routes, filters and the global commands of the shell.

import { notify, state } from '../../state.js';
import { openCreateItemDialog } from '../../views/create-modal.js';
import {
  investigate,
  loadAgents,
  loadArchive,
  loadAutonomy,
  loadAvailableProjects,
  loadCLIs,
  loadDetail,
  loadHealth,
  loadMetrics,
  loadModels,
  loadPreparations,
  refreshAll,
} from '../loaders.js';
import { pickActiveTask } from '../active-task.js';
import { applyItemUpdate, isItemObject } from '../mutations.js';
import { stopAllLivePolling } from '../polling.js';
import { flushPendingRender } from '../render.js';
import { setHash } from '../route.js';
import { handleAuthError, logout } from '../session.js';

export const navigationActions = {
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
    if (view === 'overview') loadAutonomy();
    if (view === 'metrics' && !state.metrics.data) loadMetrics();
    if (view === 'health') loadHealth(Boolean(state.health.data));
    if (view === 'archive') loadArchive();
    notify({ userAction: true });
  },

  openFactory() {
    const task = pickActiveTask(state.board.data?.items);
    if (task) {
      navigationActions.openItem(task.repo, task.number);
      return;
    }
    navigationActions.navigate('factory');
  },
  openItem(repo, number, forceReload = false) {
    state.route = { view: 'detail', repo, number, section: null };
    setHash(state.route);
    if (forceReload || state.detail.key !== `${repo}#${number}`) {
      state.detail.data = null;
    }
    if (!state.clis.data) void loadCLIs(true);
    loadDetail(repo, number);
    notify({ userAction: true });
  },
  // null is the factory floor.
  openTaskSection(section) {
    state.route = { ...state.route, section };
    setHash(state.route);
    window.scrollTo(0, 0);
    notify({ userAction: true });
  },
  openDialog(name) {
    state.detailUi.dialog = name;
    notify({ userAction: true });
  },
  closeDialog() {
    state.detailUi.dialog = null;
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
  setBoardStage(stage) {
    state.boardStage = stage;
    notify({ userAction: true });
  },
  notifyUserAction() {
    notify({ userAction: true });
  },
  handleAuthError,
  loadMetrics,
  loadArchive,
  // The select keeps the focus after a change, so this render cannot wait for it.
  async setMetricsFilter(filter) {
    Object.assign(state.metrics, filter);
    notify({ userAction: true });
    await loadMetrics();
    notify({ userAction: true });
  },
  refreshAll,
  flushPendingRender,
  logout,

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
};
