// Pure selection of the task opened by "Fábrica 2.5D".

import { isRunActive } from '../format.js';

function timeMs(value) {
  if (!value) return 0;
  const ms = Date.parse(value);
  return Number.isFinite(ms) ? ms : 0;
}

function runTimestamp(run) {
  return Math.max(timeMs(run?.finished_at), timeMs(run?.started_at));
}

// Returns the latest item with a run in progress (running or queued).
// When none is active, returns the last item that had a run.
// When no item has a run, returns null.
export function pickActiveTask(items) {
  if (!Array.isArray(items) || items.length === 0) return null;
  let bestActive = null;
  let bestActiveAt = -1;
  let bestPast = null;
  let bestPastAt = -1;
  for (const item of items) {
    if (!item || !item.repo || item.number == null || !item.run) continue;
    const updated = timeMs(item.updated_at);
    if (isRunActive(item.run)) {
      const at = timeMs(item.run.started_at) || updated;
      if (!bestActive || at > bestActiveAt || (at === bestActiveAt && updated > timeMs(bestActive.updated_at))) {
        bestActive = item;
        bestActiveAt = at;
      }
    } else {
      const at = runTimestamp(item.run) || updated;
      if (!bestPast || at > bestPastAt || (at === bestPastAt && updated > timeMs(bestPast.updated_at))) {
        bestPast = item;
        bestPastAt = at;
      }
    }
  }
  return bestActive || bestPast;
}
