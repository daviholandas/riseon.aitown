// The header pills follow the stream and the alerts without waiting for a deferred render.

const listeners = new Set();

export function subscribeStatus(listener) {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function emitStatus() {
  for (const listener of listeners) listener();
}
