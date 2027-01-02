// Polling and the elapsed clock of runs that are still going.

import { formatDurationBetween, isRunActive } from '../format.js';
import { state, traceKey } from '../state.js';
import { loadRunTrace } from './trace.js';

const LIVE_POLL_INTERVAL_MS = 3000;
const livePollTimers = new Map(); // traceKey -> timeoutId
let liveElapsedTimer = null;

export function stopLivePoll(key) {
  const timer = livePollTimers.get(key);
  if (timer) {
    clearTimeout(timer);
    livePollTimers.delete(key);
  }
}

export function stopAllLivePolling() {
  for (const timer of livePollTimers.values()) {
    clearTimeout(timer);
  }
  livePollTimers.clear();
  if (liveElapsedTimer) {
    clearInterval(liveElapsedTimer);
    liveElapsedTimer = null;
  }
}

function trackedRuns() {
  const runs = new Set(state.detailUi.expandedRuns);
  if (state.detailUi.selectedRun) runs.add(state.detailUi.selectedRun);
  return runs;
}

export function ensureLiveElapsedTicker() {
  const item = state.detail.data;
  const hasActiveRun =
    state.auth === 'authenticated' &&
    state.route.view === 'detail' &&
    document.visibilityState === 'visible' &&
    Boolean(item) &&
    (isRunActive(item.run) ||
      (Array.isArray(item.runs) && item.runs.some((r) => isRunActive(r))) ||
      Array.from(trackedRuns()).some((runId) => {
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

export function findRunById(item, runId) {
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

export function isNearBottom() {
  const docEl = document.documentElement;
  const scrollBottom = window.scrollY + window.innerHeight;
  return docEl.scrollHeight - scrollBottom <= 120;
}

export function canPollTrace(repo, number, runId) {
  if (state.auth !== 'authenticated') return false;
  if (state.route.view !== 'detail') return false;
  if (state.route.repo !== repo || state.route.number !== number) return false;
  if (document.visibilityState !== 'visible') return false;
  if (!trackedRuns().has(runId)) return false;
  const item = state.detail.data;
  if (!item || item.repo !== repo || item.number !== number) return false;
  const run = findRunById(item, runId);
  const entry = state.runTraces[traceKey(repo, number, runId)];
  return isRunActive(run, entry?.data);
}

export function syncLivePolling() {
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

  for (const runId of trackedRuns()) {
    const key = traceKey(item.repo, item.number, runId);
    if (canPollTrace(item.repo, item.number, runId) && !livePollTimers.has(key)) {
      scheduleLivePoll(item.repo, item.number, runId);
    }
  }

  ensureLiveElapsedTicker();
}

export function scheduleLivePoll(repo, number, runId) {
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
