// Focus and scroll positions kept across a render.

import { state } from '../state.js';

let pendingAutoScrollRunId = null;

export function requestAutoScroll(runId) {
  pendingAutoScrollRunId = runId;
}

export function captureUiSnapshot(root) {
  const active = document.activeElement;
  let focusKey = null;
  let focusId = null;
  let selection = null;
  if (active && root.contains(active)) {
    if (active.dataset && active.dataset.focusKey) focusKey = active.dataset.focusKey;
    else if (active.id) focusId = active.id;
    if ((focusKey || focusId) && typeof active.selectionStart === 'number' && typeof active.selectionEnd === 'number') {
      selection = [active.selectionStart, active.selectionEnd];
    }
  }
  const boardEl = root.querySelector('.kanban-board');
  const mobileBarEl = root.querySelector('.mobile-stage-bar');
  const innerScrolls = [];
  for (const node of root.querySelectorAll('[data-scroll-key]')) {
    if (node.scrollTop > 0 || node.scrollLeft > 0) {
      innerScrolls.push({
        key: node.dataset.scrollKey,
        top: node.scrollTop,
        left: node.scrollLeft,
      });
    }
  }
  return {
    focusKey,
    focusId,
    selection,
    winX: window.scrollX,
    winY: window.scrollY,
    boardScrollLeft: boardEl ? boardEl.scrollLeft : null,
    mobileBarScrollLeft: mobileBarEl ? mobileBarEl.scrollLeft : null,
    innerScrolls,
  };
}

export function restoreUiSnapshot(root, snap) {
  if (!snap) return;
  if (snap.boardScrollLeft !== null) {
    const boardEl = root.querySelector('.kanban-board');
    if (boardEl) boardEl.scrollLeft = snap.boardScrollLeft;
  }
  if (snap.mobileBarScrollLeft !== null) {
    const mobileBarEl = root.querySelector('.mobile-stage-bar');
    if (mobileBarEl) mobileBarEl.scrollLeft = snap.mobileBarScrollLeft;
  }
  if (snap.innerScrolls && snap.innerScrolls.length > 0) {
    const map = new Map(snap.innerScrolls.map((s) => [s.key, s]));
    for (const node of root.querySelectorAll('[data-scroll-key]')) {
      const saved = map.get(node.dataset.scrollKey);
      if (saved) {
        node.scrollTop = saved.top;
        node.scrollLeft = saved.left;
      }
    }
  }
  if (state.detailUi && state.detailUi.scrollToStep && state.detailUi.scrollToStep.seq !== null) {
    const { runId, seq } = state.detailUi.scrollToStep;
    state.detailUi.scrollToStep = null;
    const targetRow = seq >= 0
      ? Array.from(root.querySelectorAll('[data-step-key]')).find((n) => n.dataset.stepKey === `${runId}:${seq}`)
      : Array.from(root.querySelectorAll('[data-run-id]')).find((n) => n.dataset.runId === runId);
    if (targetRow) {
      targetRow.scrollIntoView({ behavior: 'smooth', block: 'center' });
      const focusTarget = targetRow.querySelector('.step-toggle-btn') || targetRow.querySelector('button') || targetRow;
      if (focusTarget && typeof focusTarget.focus === 'function') {
        if (!focusTarget.hasAttribute('tabindex') && focusTarget.tagName !== 'BUTTON') {
          focusTarget.setAttribute('tabindex', '-1');
        }
        focusTarget.focus({ preventScroll: true });
      }
      return;
    }
  }
  if (pendingAutoScrollRunId) {
    pendingAutoScrollRunId = null;
    window.scrollTo(snap.winX, document.documentElement.scrollHeight);
  } else if (snap.winX || snap.winY) {
    window.scrollTo(snap.winX, snap.winY);
  }
  let target = null;
  if (snap.focusKey) {
    const all = root.querySelectorAll('[data-focus-key]');
    for (const node of all) {
      if (node.dataset.focusKey === snap.focusKey) {
        target = node;
        break;
      }
    }
  } else if (snap.focusId) {
    target = document.getElementById(snap.focusId);
  }
  if (target && typeof target.focus === 'function') {
    target.focus({ preventScroll: true });
    if (snap.selection && typeof target.setSelectionRange === 'function') {
      try {
        target.setSelectionRange(snap.selection[0], snap.selection[1]);
      } catch {
        // Input types such as email or number reject selection ranges.
      }
    }
  }
}
