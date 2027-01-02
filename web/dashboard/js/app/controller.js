// Start of the app and what the React shell uses of it.

import { applyTheme, notify, state, subscribe } from '../state.js';
import {
  loadAgents,
  loadArchive,
  loadAutonomy,
  loadAvailableProjects,
  loadBoard,
  loadCLIs,
  loadDetail,
  loadHealth,
  loadMetrics,
  loadModels,
  loadPreparations,
  loadProjects,
  refreshAll,
} from './loaders.js';
import { canPollTrace, stopAllLivePolling, syncLivePolling } from './polling.js';
import { renderAppNow, scheduleRender } from './render.js';
import { parseHash } from './route.js';
import { stream } from './session.js';
import { loadRunTrace } from './trace.js';

export async function boot() {
  applyTheme(state.theme);
  state.route = parseHash();

  window.addEventListener('hashchange', () => {
    const next = parseHash();
    // Another part of the same task needs no reload.
    const sameTask = next.view === 'detail' && state.detail.key === `${next.repo}#${next.number}`;
    state.route = next;
    if (next.view === 'detail' && next.repo && next.number != null) {
      if (!state.clis.data) loadCLIs(true);
      loadDetail(next.repo, next.number, sameTask);
    } else {
      stopAllLivePolling();
      if (next.view === 'archive') {
        loadArchive();
      } else if (next.view === 'overview') {
        loadAutonomy();
      } else if (next.view === 'metrics') {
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
    if (state.route.view === 'overview') extra.push(loadAutonomy());
    if (state.route.view === 'archive') extra.push(loadArchive());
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

export async function signedIn() {
  state.auth = 'authenticated';
  stream.start();
  await refreshAll(false);
}
