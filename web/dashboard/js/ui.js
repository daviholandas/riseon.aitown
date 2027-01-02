// Shared DOM builders, accessible dialogs, toasts, and reusable visual components.
// Strict CSP compliant: no innerHTML, no inline styles.

import { icon } from './icons.js';
import {
  NO_DATA,
  safeHttpsUrl,
} from './format.js';

export function el(tag, attrs = null, ...children) {
  const node = document.createElement(tag);
  if (attrs) {
    for (const [k, v] of Object.entries(attrs)) {
      if (v === null || v === undefined || v === false) continue;
      if (k === 'class') {
        node.className = v;
      } else if (k === 'text') {
        node.textContent = v;
      } else if (k.startsWith('on') && typeof v === 'function') {
        node.addEventListener(k.slice(2).toLowerCase(), v);
      } else if (k === 'dataset' && typeof v === 'object') {
        for (const [dk, dv] of Object.entries(v)) {
          if (dv !== null && dv !== undefined) node.dataset[dk] = String(dv);
        }
      } else if (v === true) {
        node.setAttribute(k, '');
      } else {
        node.setAttribute(k, String(v));
      }
    }
  }
  for (const child of children) {
    if (child === null || child === undefined || child === false) continue;
    if (typeof child === 'string' || typeof child === 'number') {
      node.appendChild(document.createTextNode(String(child)));
    } else {
      node.appendChild(child);
    }
  }
  return node;
}

export function showToast(message, tone = 'info') {
  const region = document.getElementById('toast-region');
  if (!region) return;
  const toast = el(
    'div',
    { class: `toast toast-${tone}` },
    icon(tone === 'error' ? 'no' : tone === 'warn' ? 'alert' : 'ok', 'icon icon-sm'),
    el('span', { text: message }),
  );
  region.appendChild(toast);
  setTimeout(() => {
    toast.classList.add('toast-leave');
    setTimeout(() => toast.remove(), 220);
  }, 4500);
}

let announceClearTimer = null;
export function announce(message) {
  const region = document.getElementById('live-announcer');
  if (!region || !message) return;
  region.textContent = '';
  if (announceClearTimer) clearTimeout(announceClearTimer);
  announceClearTimer = setTimeout(() => {
    region.textContent = String(message);
    announceClearTimer = null;
  }, 20);
}

export async function copyPlainText(text) {
  const value = String(text ?? '');
  if (typeof navigator !== 'undefined' && navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
    try {
      await navigator.clipboard.writeText(value);
      return true;
    } catch {
      // fall through to legacy textarea copy
    }
  }
  try {
    const ta = document.createElement('textarea');
    ta.value = value;
    ta.setAttribute('readonly', '');
    ta.className = 'sr-only';
    document.body.appendChild(ta);
    ta.select();
    const ok = typeof document.execCommand === 'function' ? document.execCommand('copy') : false;
    ta.remove();
    return Boolean(ok);
  } catch {
    return false;
  }
}

export function externalLink(rawUrl, label, className = 'ext-link') {
  const safe = safeHttpsUrl(rawUrl);
  if (!safe) {
    return el('span', { class: 'muted-text', text: `${label} (${NO_DATA})` });
  }
  return el(
    'a',
    {
      href: safe,
      target: '_blank',
      rel: 'noopener noreferrer',
      class: className,
    },
    el('span', { text: label }),
    icon('external', 'icon icon-xs'),
  );
}

export function makeBadge(text, variant = 'neutral') {
  return el('span', { class: `badge badge-${variant}`, text });
}

export function hasClaimConflict(item) {
  if (!item || !item.run || !item.run.summary) return false;
  if (!item.pr) return false;
  return item.pr.checks === 'failing';
}

export function loadingCard(message = 'Carregando dados…') {
  return el(
    'div',
    { class: 'state-panel', role: 'status', 'aria-live': 'polite' },
    el('div', { class: 'spinner', 'aria-hidden': 'true' }),
    el('p', { text: message }),
  );
}

export function emptyCard(title, description, actionNode = null) {
  return el(
    'div',
    { class: 'state-panel state-empty' },
    icon('spark', 'icon icon-lg'),
    el('h3', { text: title }),
    el('p', { class: 'muted-text', text: description }),
    actionNode,
  );
}

export function errorCard(message, onRetry) {
  return el(
    'div',
    { class: 'state-panel state-error', role: 'alert' },
    icon('alert', 'icon icon-lg'),
    el('h3', { text: 'Não foi possível carregar' }),
    el('p', { class: 'muted-text', text: message }),
    onRetry
      ? el('button', { type: 'button', class: 'btn btn-secondary', onClick: onRetry }, icon('refresh', 'icon icon-sm'), 'Tentar novamente')
      : null,
  );
}

export { confirmDialog, closeTaskDialog } from './app/dialogs.js';
