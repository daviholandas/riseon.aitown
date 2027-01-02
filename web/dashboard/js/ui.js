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

/**
 * Accessible confirmation dialog rendered in #modal-root.
 * Returns a Promise<boolean>.
 */
export function confirmDialog({ title, body, preview = null, confirmLabel = 'Confirmar', danger = false }) {
  return new Promise((resolve) => {
    const root = document.getElementById('modal-root');
    if (!root) {
      resolve(false);
      return;
    }

    const prevFocus = document.activeElement;
    const dialog = el('dialog', {
      class: 'modal-dialog',
      'aria-labelledby': 'confirm-title',
      'aria-describedby': 'confirm-desc',
    });

    const close = (result) => {
      dialog.close();
      dialog.remove();
      if (prevFocus && typeof prevFocus.focus === 'function') prevFocus.focus();
      resolve(result);
    };

    dialog.addEventListener('cancel', (ev) => {
      ev.preventDefault();
      close(false);
    });

    dialog.addEventListener('click', (ev) => {
      if (ev.target === dialog) close(false);
    });

    const cancelBtn = el('button', {
      type: 'button',
      class: 'btn btn-secondary',
      text: 'Cancelar',
      onClick: () => close(false),
    });
    const okBtn = el('button', {
      type: 'button',
      class: danger ? 'btn btn-danger' : 'btn btn-primary',
      text: confirmLabel,
      onClick: () => close(true),
    });

    dialog.appendChild(
      el(
        'div',
        { class: 'modal-card' },
        el(
          'div',
          { class: 'modal-head' },
          el('h2', { id: 'confirm-title', text: title }),
          el(
            'button',
            {
              type: 'button',
              class: 'icon-btn',
              'aria-label': 'Fechar',
              onClick: () => close(false),
            },
            icon('close', 'icon icon-sm'),
          ),
        ),
        el('p', { id: 'confirm-desc', class: 'modal-body', text: body }),
        preview,
        el('div', { class: 'modal-actions' }, cancelBtn, okBtn),
      ),
    );

    root.appendChild(dialog);
    dialog.showModal();
    (preview ? cancelBtn : okBtn).focus();
  });
}

/**
 * Accessible move-stage picker dialog for mobile & keyboard users.
 */
/**
 * Confirmation dialog for "Encerrar task" and "Concluir sem homologação".
 * Returns a Promise<{ outcome, closePr, withoutStaging } | null>.
 */
export function closeTaskDialog({ item, withoutStaging = false }) {
  return new Promise((resolve) => {
    const root = document.getElementById('modal-root');
    if (!root) {
      resolve(null);
      return;
    }

    const prevFocus = document.activeElement;
    const dialog = el('dialog', {
      class: 'modal-dialog',
      'aria-labelledby': 'close-task-title',
      'aria-describedby': 'close-task-desc',
    });

    const close = (result) => {
      dialog.close();
      dialog.remove();
      if (prevFocus && typeof prevFocus.focus === 'function') prevFocus.focus();
      resolve(result);
    };

    dialog.addEventListener('cancel', (ev) => {
      ev.preventDefault();
      close(null);
    });
    dialog.addEventListener('click', (ev) => {
      if (ev.target === dialog) close(null);
    });

    let selectedOutcome = withoutStaging ? 'completed' : 'cancelled';
    const hasOpenUnmergedPR = Boolean(item.pr && item.pr.number && !item.merged);
    const hasActiveRun = Boolean(item.run && (item.run.state === 'running' || item.run.state === 'queued'));

    const outcomeCompleted = el('input', {
      type: 'radio',
      name: 'close-outcome',
      value: 'completed',
      checked: selectedOutcome === 'completed',
      onChange: () => { selectedOutcome = 'completed'; },
    });
    const outcomeCancelled = el('input', {
      type: 'radio',
      name: 'close-outcome',
      value: 'cancelled',
      checked: selectedOutcome === 'cancelled',
      disabled: withoutStaging,
      onChange: () => { selectedOutcome = 'cancelled'; },
    });
    const closePrCheckbox = hasOpenUnmergedPR
      ? el('input', { type: 'checkbox', id: 'close-task-pr' })
      : null;

    const consequences = [
      hasActiveRun
        ? 'A execução em curso será parada e o trabalho que o agente ainda não entregou será perdido.'
        : 'Não há execução ativa para parar.',
      withoutStaging
        ? 'A tarefa será encerrada como concluída, sem passar por homologação.'
        : 'A tarefa será fechada com o resultado escolhido (concluída ou cancelada).',
      'Nenhuma alteração será mesclada, publicada ou apagada.',
      item.sensitive
        ? 'Se a tarefa for sensível, ela continua marcada como sensível: encerrar não é uma aprovação.'
        : 'O trabalho já enviado continua preservado e vinculado à tarefa.',
    ];
    if (hasOpenUnmergedPR) {
      consequences.push(`O PR aberto #${item.pr.number} só será fechado se você marcar a opção abaixo.`);
    }

    const cancelBtn = el('button', {
      type: 'button',
      class: 'btn btn-secondary',
      text: 'Cancelar',
      onClick: () => close(null),
    });
    const confirmBtn = el('button', {
      type: 'button',
      class: withoutStaging ? 'btn btn-primary' : 'btn btn-danger',
      text: withoutStaging ? 'Concluir sem homologação' : 'Encerrar task',
      onClick: () =>
        close({
          outcome: withoutStaging ? 'completed' : selectedOutcome,
          closePr: Boolean(closePrCheckbox && closePrCheckbox.checked),
          withoutStaging: Boolean(withoutStaging),
        }),
    });

    dialog.appendChild(
      el(
        'div',
        { class: 'modal-card' },
        el(
          'div',
          { class: 'modal-head' },
          el('h2', {
            id: 'close-task-title',
            text: withoutStaging ? 'Concluir sem homologação' : 'Encerrar task',
          }),
          el(
            'button',
            { type: 'button', class: 'icon-btn', 'aria-label': 'Fechar', onClick: () => close(null) },
            icon('close', 'icon icon-sm'),
          ),
        ),
        el('p', {
          id: 'close-task-desc',
          class: 'modal-body',
          text: withoutStaging
            ? `Este projeto ainda não tem ambiente de homologação configurado. Concluir "${item.title}" agora?`
            : `Escolha como deseja encerrar "${item.title}":`,
        }),
        withoutStaging
          ? null
          : el(
              'fieldset',
              { class: 'close-task-options' },
              el('legend', { class: 'sr-only', text: 'Resultado do encerramento' }),
              el(
                'label',
                { class: 'close-task-option' },
                outcomeCompleted,
                el('span', { text: 'Concluída (marca a tarefa como concluída)' }),
              ),
              el(
                'label',
                { class: 'close-task-option' },
                outcomeCancelled,
                el('span', { text: 'Cancelada (mantém a etapa atual e marca como não planejada)' }),
              ),
            ),
        el(
          'ul',
          { class: 'close-task-summary' },
          ...consequences.map((line) => el('li', { text: line })),
        ),
        closePrCheckbox
          ? el(
              'label',
              { class: 'close-task-option close-task-pr-opt', for: 'close-task-pr' },
              closePrCheckbox,
              el('span', { text: `Fechar também o PR aberto #${item.pr.number} (sem mesclar e sem apagar o código)` }),
            )
          : null,
        el('div', { class: 'modal-actions' }, cancelBtn, confirmBtn),
      ),
    );

    root.appendChild(dialog);
    dialog.showModal();
    cancelBtn.focus();
  });
}
