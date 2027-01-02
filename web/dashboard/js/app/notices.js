let snapshot = { toasts: [], announcements: [] };
let nextId = 0;
const listeners = new Set();
const clocks = new Map();

export function subscribeNotices(listener) {
  listeners.add(listener);
  return () => listeners.delete(listener);
}
export function getNotices() { return snapshot; }
function update(next) {
  snapshot = next;
  for (const listener of listeners) listener();
}
function updateToast(id, change) {
  update({ ...snapshot, toasts: snapshot.toasts.map((toast) => toast.id === id ? { ...toast, ...change } : toast) });
}
function startClock(id) {
  const clock = clocks.get(id);
  if (!clock || clock.pauses.size) return;
  clock.started = Date.now();
  clock.timer = setTimeout(() => {
    if (!clock.leaving) {
      clock.leaving = true;
      clock.remaining = 220;
      updateToast(id, { leaving: true });
      startClock(id);
    } else {
      clocks.delete(id);
      update({ ...snapshot, toasts: snapshot.toasts.filter((toast) => toast.id !== id) });
    }
  }, clock.remaining);
}
export function setToastPaused(id, source, paused) {
  const clock = clocks.get(id);
  if (!clock) return;
  const wasPaused = clock.pauses.size > 0;
  if (paused) clock.pauses.add(source);
  else clock.pauses.delete(source);
  const isPaused = clock.pauses.size > 0;
  if (!wasPaused && isPaused) {
    clearTimeout(clock.timer);
    clock.remaining = Math.max(0, clock.remaining - (Date.now() - clock.started));
  } else if (wasPaused && !isPaused) startClock(id);
}
export function showToast(message, tone = 'info') {
  const id = ++nextId;
  clocks.set(id, { remaining: 4500, started: 0, timer: null, leaving: false, pauses: new Set() });
  update({ toasts: [...snapshot.toasts, { id, message: String(message ?? ''), tone, leaving: false }],
    announcements: [...snapshot.announcements, { id, message: String(message ?? '') }] });
  startClock(id);
}
export function announce(message) {
  if (!message) return;
  update({ ...snapshot, announcements: [...snapshot.announcements, { id: ++nextId, message: String(message) }] });
}

export function acknowledgeNotice(id) {
  update({ ...snapshot, announcements: snapshot.announcements.filter((item) => item.id !== id) });
}
