// Requests are kept until the React host resolves them, including when another dialog is on top.
let requests = [];
let nextId = 0;
const listeners = new Set();

export function subscribeDialogs(listener) {
  listeners.add(listener);
  return () => listeners.delete(listener);
}
export function getDialogs() { return requests; }
function publish() { for (const listener of listeners) listener(); }
function open(kind, options) {
  return new Promise((resolve) => {
    requests = [...requests, { id: ++nextId, kind, options, resolve }];
    publish();
  });
}
export function resolveDialog(id, result) {
  const request = requests.find((entry) => entry.id === id);
  if (!request) return;
  requests = requests.filter((entry) => entry.id !== id);
  publish();
  request.resolve(result);
}
export function openCreateItemDialog(options) { return open('create', options); }
export function confirmDialog(options) { return open('confirm', options); }
export function closeTaskDialog(options) { return open('close', options); }
