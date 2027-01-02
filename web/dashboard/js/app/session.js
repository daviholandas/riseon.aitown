// Live stream, expired sessions and logout.

import { ApiError, api, createBoardStream } from '../api.js';
import { clearSessionData, notify, state } from '../state.js';
import { loadBoard, refreshAll } from './loaders.js';
import { resetMutationTracking } from './mutations.js';
import { stopAllLivePolling } from './polling.js';
import { emitStatus } from './status.js';

let sseDebounceTimer = null;

export function clearSseDebounce() {
  if (sseDebounceTimer) {
    clearTimeout(sseDebounceTimer);
    sseDebounceTimer = null;
  }
}

function scheduleSseRefresh() {
  if (sseDebounceTimer) clearTimeout(sseDebounceTimer);
  sseDebounceTimer = setTimeout(() => {
    sseDebounceTimer = null;
    refreshAll(true);
  }, 120);
}

export const stream = createBoardStream({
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
    emitStatus();
  },
});

export function handleAuthError(err) {
  if (err instanceof ApiError && err.status === 401) {
    clearSseDebounce();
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

export async function logout() {
  clearSseDebounce();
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
}
