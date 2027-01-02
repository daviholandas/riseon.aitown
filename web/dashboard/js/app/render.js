// When to render: one frame per burst of changes, and never under a drag or an open select.

import { state } from '../state.js';
import { captureUiSnapshot, restoreUiSnapshot } from './snapshot.js';

let renderFrameId = null;
let pendingDeferredRender = false;
let forceNextRender = false;
let view = null;

// attachView connects the React tree: root is its container and commit renders it synchronously.
export function attachView(next) {
  view = next;
}

function shouldDeferRender() {
  if (state.auth === 'unauthenticated') return false;
  if (state.selectOpen) {
    const active = document.activeElement;
    if (!active || active.tagName !== 'SELECT' || !active.closest('.filter-bar')) {
      state.selectOpen = false;
    }
  }
  const editingSelect = Boolean(document.activeElement?.matches?.('.agent-editor select, .metrics-filters select'));
  return state.isDragging || state.selectOpen || editingSelect;
}

export function renderAppNow() {
  if (!view) return;

  const forced = forceNextRender;
  forceNextRender = false;

  if (!forced && shouldDeferRender()) {
    pendingDeferredRender = true;
    return;
  }

  const snap = captureUiSnapshot(view.root);
  view.commit();
  if (state.auth !== 'unauthenticated') restoreUiSnapshot(view.root, snap);
}

export function scheduleRender(_state, opts = null) {
  if (opts && opts.userAction) {
    forceNextRender = true;
  }
  if (renderFrameId !== null) return;
  renderFrameId = requestAnimationFrame(() => {
    renderFrameId = null;
    renderAppNow();
  });
}

export function flushPendingRender() {
  if (pendingDeferredRender) {
    pendingDeferredRender = false;
    scheduleRender();
  }
}
