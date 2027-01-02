// Newer answers of writes win over older reads of the board and of an item.

import { itemKey, state } from '../state.js';

// Monotonic counter for item updates returned by mutating endpoints, so older
// in-flight GET /board or GET /items responses never overwrite a newer mutation.
export let applySeq = 0;
export const latestItemApplySeq = new Map(); // itemKey -> { seq, item }
export const confirmingItems = new Set(); // itemKey currently opening approval preview/dialog

export function isItemObject(value) {
  return Boolean(value && typeof value === 'object' && typeof value.repo === 'string' && value.number != null);
}

export function updateDetailMessages(key, updater) {
  if (state.detail.key !== key || !state.detail.data) return;
  const current = Array.isArray(state.detail.data.messages) ? state.detail.data.messages : [];
  state.detail.data = { ...state.detail.data, messages: updater(current) };
}

export function applyItemUpdate(item) {
  if (!isItemObject(item)) return;
  const k = itemKey(item.repo, item.number);
  applySeq += 1;
  latestItemApplySeq.set(k, { seq: applySeq, item });

  if (state.board.data && Array.isArray(state.board.data.items)) {
    const items = state.board.data.items.slice();
    const idx = items.findIndex((it) => it.repo === item.repo && it.number === item.number);
    if (idx >= 0) items[idx] = item;
    else items.unshift(item);
    state.board.data = { ...state.board.data, items };
  }

  if (state.detail.key === k && state.detail.data) {
    state.detail.data = { ...state.detail.data, ...item };
  }
}

export function mergeFreshBoard(data, startApplySeq) {
  if (!data || !Array.isArray(data.items) || latestItemApplySeq.size === 0) return data;
  let items = null;
  for (const [k, entry] of latestItemApplySeq.entries()) {
    if (entry.seq <= startApplySeq) continue;
    if (!items) items = data.items.slice();
    const idx = items.findIndex((it) => itemKey(it.repo, it.number) === k);
    if (idx >= 0) items[idx] = entry.item;
    else items.unshift(entry.item);
  }
  return items ? { ...data, items } : data;
}

export function mergeFreshDetail(data, startApplySeq) {
  if (!isItemObject(data)) return data;
  const entry = latestItemApplySeq.get(itemKey(data.repo, data.number));
  if (entry && entry.seq > startApplySeq) {
    return { ...data, ...entry.item };
  }
  return data;
}

export function resetMutationTracking() {
  latestItemApplySeq.clear();
  confirmingItems.clear();
}
