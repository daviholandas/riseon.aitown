// Accessible "Create Item" dialog (POST /api/v1/items).

import { api, ApiError } from '../api.js';
import { PRIORITIES, TYPES } from '../format.js';
import { icon } from '../icons.js';
import { el, showToast } from '../ui.js';

export function openCreateItemDialog({ repos, onCreated }) {
  const root = document.getElementById('modal-root');
  if (!root) return;
  const prevFocus = document.activeElement;

  const dialog = el('dialog', {
    class: 'modal-dialog',
    'aria-labelledby': 'create-item-title',
  });

  const close = () => {
    dialog.close();
    dialog.remove();
    if (prevFocus && typeof prevFocus.focus === 'function') prevFocus.focus();
  };

  dialog.addEventListener('cancel', (ev) => {
    ev.preventDefault();
    close();
  });
  dialog.addEventListener('click', (ev) => {
    if (ev.target === dialog) close();
  });

  const repoList = repos.length > 0 ? repos : ['octo-org/example'];
  const repoSelect = el(
    'select',
    { id: 'new-item-repo', name: 'repo', class: 'select-input', required: true },
    ...repoList.map((r) => el('option', { value: r, text: r })),
  );

  const titleInput = el('input', {
    id: 'new-item-title',
    name: 'title',
    type: 'text',
    class: 'text-input',
    required: true,
    maxlength: 200,
    placeholder: 'Ex.: Exportar relatório mensal em CSV',
  });

  const typeSelect = el(
    'select',
    { id: 'new-item-type', name: 'type', class: 'select-input' },
    ...TYPES.map((t) => el('option', { value: t.id, text: t.label, selected: t.id === 'feature' })),
  );

  const prioSelect = el(
    'select',
    { id: 'new-item-priority', name: 'priority', class: 'select-input' },
    ...PRIORITIES.map((p) => el('option', { value: p.id, text: p.label, selected: p.id === 'medium' })),
  );

  const bodyInput = el('textarea', {
    id: 'new-item-body',
    name: 'body',
    class: 'textarea-input',
    placeholder: 'Descreva o contexto e os critérios de aceite (suporta Markdown básico).',
  });

  const errBox = el('div', { class: 'form-error', role: 'alert', hidden: true });
  const submitBtn = el(
    'button',
    { type: 'submit', class: 'btn btn-primary' },
    icon('plus', 'icon icon-sm'),
    'Criar item',
  );

  const form = el(
    'form',
    {
      class: 'view-stack',
      onSubmit: async (ev) => {
        ev.preventDefault();
        const title = titleInput.value.trim();
        if (!title) {
          errBox.textContent = 'Informe um título para o item.';
          errBox.hidden = false;
          titleInput.focus();
          return;
        }
        errBox.hidden = true;
        submitBtn.disabled = true;
        try {
          const created = await api.createItem({
            repo: repoSelect.value,
            title,
            body: bodyInput.value,
            type: typeSelect.value,
            priority: prioSelect.value,
          });
          showToast(`Item #${created.number} criado com sucesso.`, 'good');
          close();
          if (onCreated) onCreated(created);
        } catch (err) {
          errBox.textContent = err instanceof ApiError ? err.message : 'Falha ao criar item.';
          errBox.hidden = false;
        } finally {
          submitBtn.disabled = false;
        }
      },
    },
    el('div', { class: 'form-field' }, el('label', { for: 'new-item-repo', text: 'Projeto' }), repoSelect),
    el('div', { class: 'form-field' }, el('label', { for: 'new-item-title', text: 'Título' }), titleInput),
    el(
      'div',
      { class: 'grid-2' },
      el('div', { class: 'form-field' }, el('label', { for: 'new-item-type', text: 'Tipo' }), typeSelect),
      el('div', { class: 'form-field' }, el('label', { for: 'new-item-priority', text: 'Prioridade' }), prioSelect),
    ),
    el('div', { class: 'form-field' }, el('label', { for: 'new-item-body', text: 'Descrição' }), bodyInput),
    errBox,
    el(
      'div',
      { class: 'modal-actions' },
      el('button', { type: 'button', class: 'btn btn-secondary', text: 'Cancelar', onClick: close }),
      submitBtn,
    ),
  );

  dialog.appendChild(
    el(
      'div',
      { class: 'modal-card' },
      el(
        'div',
        { class: 'modal-head' },
        el('h2', { id: 'create-item-title', text: 'Nova task na Factory' }),
        el(
          'button',
          { type: 'button', class: 'icon-btn', 'aria-label': 'Fechar', onClick: close },
          icon('close', 'icon icon-sm'),
        ),
      ),
      form,
    ),
  );

  root.appendChild(dialog);
  dialog.showModal();
  titleInput.focus();
}
