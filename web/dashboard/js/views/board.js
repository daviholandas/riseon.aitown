// 8-column Kanban board with project/type/priority filters,
// desktop drag-and-drop (allowed_moves only), mobile/keyboard move picker, and 409 handling.

import { icon } from '../icons.js';
import {
  AWAITING_OWNER_MERGE_CHIP,
  NO_DATA,
  PRIORITIES,
  PROJECT_PAUSED_CHIP,
  STAGES,
  STAGING_UNCONFIGURED_CHIP,
  TYPES,
  formatRelative,
  isAwaitingOwnerMerge,
  isClosed,
  isProjectPaused,
  isStagingUnconfigured,
  problemMeta,
  safeHttpsUrl,
  sanitizeSingleLine,
  shortReason,
  stageLabel,
  workStatusMeta,
} from '../format.js';
import { itemKey } from '../state.js';
import {
  el,
  emptyCard,
  errorCard,
  hasClaimConflict,
  itemBadges,
  loadingCard,
  movePickerDialog,
  pendingChip,
  prCheckChip,
  workStatusChip,
} from '../ui.js';

let draggedItem = null;
let openSelectId = null;

export function renderBoardView(state, actions) {
  const wrap = el('div', { class: 'view-stack' });

  if (state.board.loading && !state.board.data) {
    wrap.appendChild(loadingCard('Carregando quadro Kanban…'));
    return wrap;
  }

  if (state.board.error && !state.board.data) {
    wrap.appendChild(errorCard(state.board.error, () => actions.loadBoard()));
    return wrap;
  }

  const allItems = state.board.data?.items || [];
  const repos = Array.from(new Set([
    ...allItems.map((it) => it.repo),
    ...((state.projects.data?.projects || []).map((p) => p.repo)),
  ])).sort();

  // Filter bar
  const onSelectClose = () => {
    state.selectOpen = false;
    openSelectId = null;
    actions.flushPendingRender();
  };
  const onSelectOpen = (ev) => {
    const id = ev && ev.currentTarget ? ev.currentTarget.id : null;
    // Clicking the same open select closes the native popup without firing change or blur.
    if (state.selectOpen && id && openSelectId === id) {
      onSelectClose();
      return;
    }
    state.selectOpen = true;
    openSelectId = id;
  };
  const onSelectKeydown = (ev) => {
    if (ev.key === 'Escape' || ev.key === 'Tab') onSelectClose();
  };
  const onSelectKeyup = (ev) => {
    // Chromium emits keyup (not keydown) when closing a native <select> with Escape or Enter.
    if (ev.key === 'Escape' || ev.key === 'Enter' || ev.key === 'Tab') onSelectClose();
  };

  const repoSelect = el(
    'select',
    {
      id: 'filter-repo',
      class: 'select-input',
      onMousedown: onSelectOpen,
      onKeydown: onSelectKeydown,
      onKeyup: onSelectKeyup,
      onChange: (ev) => {
        onSelectClose();
        actions.setFilter('repo', ev.target.value);
      },
      onBlur: onSelectClose,
    },
    el('option', { value: 'all', text: 'Todos os projetos', selected: state.filters.repo === 'all' }),
    ...repos.map((r) => el('option', { value: r, text: r, selected: state.filters.repo === r })),
  );

  const typeSelect = el(
    'select',
    {
      id: 'filter-type',
      class: 'select-input',
      onMousedown: onSelectOpen,
      onKeydown: onSelectKeydown,
      onKeyup: onSelectKeyup,
      onChange: (ev) => {
        onSelectClose();
        actions.setFilter('type', ev.target.value);
      },
      onBlur: onSelectClose,
    },
    el('option', { value: 'all', text: 'Todos os tipos', selected: state.filters.type === 'all' }),
    ...TYPES.map((t) => el('option', { value: t.id, text: t.label, selected: state.filters.type === t.id })),
    el('option', { value: '__null__', text: 'Sem tipo', selected: state.filters.type === '__null__' }),
  );

  const prioSelect = el(
    'select',
    {
      id: 'filter-priority',
      class: 'select-input',
      onMousedown: onSelectOpen,
      onKeydown: onSelectKeydown,
      onKeyup: onSelectKeyup,
      onChange: (ev) => {
        onSelectClose();
        actions.setFilter('priority', ev.target.value);
      },
      onBlur: onSelectClose,
    },
    el('option', { value: 'all', text: 'Todas as prioridades', selected: state.filters.priority === 'all' }),
    ...PRIORITIES.map((p) => el('option', { value: p.id, text: p.label, selected: state.filters.priority === p.id })),
  );

  const hasActiveFilters =
    state.filters.repo !== 'all' || state.filters.type !== 'all' || state.filters.priority !== 'all';

  wrap.appendChild(
    el(
      'section',
      { class: 'filter-bar', 'aria-label': 'Filtros do quadro' },
      el('div', { class: 'filter-group' }, el('label', { for: 'filter-repo', text: 'Projeto' }), repoSelect),
      el('div', { class: 'filter-group' }, el('label', { for: 'filter-type', text: 'Tipo' }), typeSelect),
      el('div', { class: 'filter-group' }, el('label', { for: 'filter-priority', text: 'Prioridade' }), prioSelect),
      hasActiveFilters
        ? el(
            'button',
            {
              type: 'button',
              class: 'btn btn-ghost btn-sm',
              dataset: { focusKey: 'filter-reset' },
              onClick: () => actions.resetFilters(),
            },
            'Limpar filtros',
          )
        : null,
    ),
  );

  const filtered = allItems.filter((item) => {
    if (state.filters.repo !== 'all' && item.repo !== state.filters.repo) return false;
    if (state.filters.type === '__null__' && item.type !== null && item.type !== undefined) return false;
    if (state.filters.type !== 'all' && state.filters.type !== '__null__' && item.type !== state.filters.type) return false;
    if (state.filters.priority !== 'all' && item.priority !== state.filters.priority) return false;
    return true;
  });

  if (allItems.length === 0) {
    wrap.appendChild(
      emptyCard(
        'Quadro vazio',
        'Nenhuma feature ou tarefa aberta no momento. Crie o primeiro item para iniciar o fluxo da Factory.',
        el(
          'button',
          { type: 'button', class: 'btn btn-primary', onClick: () => actions.openCreateModal() },
          icon('plus', 'icon icon-sm'),
          'Criar primeiro item',
        ),
      ),
    );
    return wrap;
  }

  // Group items by stage
  const byStage = new Map(STAGES.map((s) => [s.id, []]));
  for (const item of filtered) {
    const bucket = byStage.get(item.stage) || byStage.get('backlog');
    bucket.push(item);
  }

  const boardEl = el('div', {
    class: 'kanban-board',
    role: 'region',
    'aria-label': 'Quadro Kanban com 8 colunas',
  });

  // Mobile quick jump pills
  const mobileBar = el('div', { class: 'mobile-stage-bar', 'aria-label': 'Ir para coluna' });
  const colNodes = new Map();

  for (const st of STAGES) {
    const colItems = byStage.get(st.id) || [];
    const pill = el('button', {
      type: 'button',
      class: 'stage-pill',
      dataset: { focusKey: `stage-pill-${st.id}` },
      'aria-pressed': String(state.activeMobileStage === st.id),
      text: `${st.label} (${colItems.length})`,
      onClick: () => {
        state.activeMobileStage = st.id;
        const targetCol = colNodes.get(st.id);
        if (targetCol) {
          targetCol.scrollIntoView({ behavior: 'smooth', inline: 'start', block: 'nearest' });
        }
        for (const btn of mobileBar.querySelectorAll('.stage-pill')) {
          btn.setAttribute('aria-pressed', String(btn === pill));
        }
      },
    });
    mobileBar.appendChild(pill);

    const col = renderColumn(st, colItems, boardEl, state, actions);
    colNodes.set(st.id, col);
    boardEl.appendChild(col);
  }

  wrap.appendChild(mobileBar);
  wrap.appendChild(boardEl);

  if (filtered.length === 0 && hasActiveFilters) {
    wrap.appendChild(
      emptyCard(
        'Nenhum item corresponde aos filtros',
        'Ajuste os filtros de projeto, tipo ou prioridade para ver mais itens.',
        el('button', { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => actions.resetFilters(), text: 'Limpar filtros' }),
      ),
    );
  }

  return wrap;
}

function renderColumn(stage, items, boardEl, state, actions) {
  const col = el(
    'section',
    {
      class: 'kanban-col',
      dataset: { stage: stage.id },
      'aria-label': `Coluna ${stage.label}`,
    },
    el(
      'div',
      { class: 'kanban-col-head' },
      el('h2', { class: 'kanban-col-title', text: stage.label }),
      el('span', { class: 'kanban-col-count', text: String(items.length) }),
    ),
  );

  // Drag-and-drop dropzone handling (strictly honoring allowed_moves)
  col.addEventListener('dragover', (ev) => {
    if (!draggedItem) return;
    const allowed = Array.isArray(draggedItem.allowed_moves) ? draggedItem.allowed_moves : [];
    if (allowed.includes(stage.id)) {
      ev.preventDefault();
      if (ev.dataTransfer) ev.dataTransfer.dropEffect = 'move';
      col.classList.add('kanban-col-drop-over');
    }
  });

  col.addEventListener('dragleave', () => {
    col.classList.remove('kanban-col-drop-over');
  });

  col.addEventListener('drop', (ev) => {
    ev.preventDefault();
    col.classList.remove('kanban-col-drop-over');
    const item = draggedItem;
    clearDropHighlights(boardEl);
    draggedItem = null;
    state.isDragging = false;
    actions.flushPendingRender();
    if (!item) return;
    const allowed = Array.isArray(item.allowed_moves) ? item.allowed_moves : [];
    if (!allowed.includes(stage.id)) return;
    actions.moveItem(item, stage.id);
  });

  const cardsWrap = el('div', { class: 'kanban-cards' });
  if (items.length === 0) {
    cardsWrap.appendChild(el('div', { class: 'col-empty', text: 'Sem itens' }));
  } else {
    for (const item of items) {
      cardsWrap.appendChild(renderCard(item, boardEl, state, actions));
    }
  }
  col.appendChild(cardsWrap);
  return col;
}

function renderCard(item, boardEl, state, actions) {
  const pending = state.pendingItems ? state.pendingItems[itemKey(item.repo, item.number)] : null;
  const projects = state.projects?.data?.projects;
  const ws = workStatusMeta(item, projects);
  const allowed = Array.isArray(item.allowed_moves) ? item.allowed_moves : [];
  const canMove = allowed.length > 0 && !isClosed(item);
  const draggable = canMove && !pending;
  const classes = ['kanban-card'];
  if (item.needs_owner) classes.push('kanban-card-owner');
  if (item.blocked) classes.push('kanban-card-blocked');
  else if (ws.state === 'running') classes.push('kanban-card-running');
  else if (ws.state === 'waiting') classes.push('kanban-card-waiting');
  else if (ws.state === 'closed') classes.push('kanban-card-closed');
  if (pending) classes.push('is-pending');

  const card = el('article', {
    class: classes.join(' '),
    draggable: draggable ? 'true' : 'false',
    'aria-busy': pending ? 'true' : null,
    dataset: { repo: item.repo, number: item.number, stage: item.stage },
  });

  if (draggable) {
    card.addEventListener('dragstart', (ev) => {
      draggedItem = item;
      state.isDragging = true;
      card.classList.add('kanban-card-dragging');
      if (ev.dataTransfer) {
        ev.dataTransfer.effectAllowed = 'move';
        ev.dataTransfer.setData('text/plain', `${item.repo}#${item.number}`);
      }
      highlightAllowedColumns(boardEl, allowed);
    });
    card.addEventListener('dragend', () => {
      card.classList.remove('kanban-card-dragging');
      draggedItem = null;
      state.isDragging = false;
      clearDropHighlights(boardEl);
      actions.flushPendingRender();
    });
  }

  const footer = el('div', { class: 'kanban-card-footer' });

  // Production PR external link (never approves production inside dashboard)
  const safeProd = safeHttpsUrl(item.production_pr_url);
  if (safeProd) {
    footer.appendChild(
      el(
        'a',
        {
          href: safeProd,
          target: '_blank',
          rel: 'noopener noreferrer',
          class: 'btn btn-primary btn-sm',
        },
        'PR produção',
        icon('external', 'icon icon-xs'),
      ),
    );
  }

  if (canMove) {
    footer.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm',
          disabled: Boolean(pending),
          dataset: { focusKey: `move:${item.repo}#${item.number}` },
          'aria-label': `Mover item #${item.number} (${item.title})`,
          onClick: () => {
            if (pending) return;
            movePickerDialog({
              item,
              onSelect: (targetStage) => actions.moveItem(item, targetStage),
            });
          },
        },
        icon('move', 'icon icon-xs'),
        'Mover',
      ),
    );
  } else {
    footer.appendChild(el('span', { class: 'muted-text', text: stageLabel(item.stage) }));
  }

  const children = [
    el(
      'div',
      { class: 'kanban-card-meta' },
      el('span', { text: `${item.repo} #${item.number}` }),
      el('span', { text: formatRelative(item.stage_since) }),
    ),
    el('button', {
      type: 'button',
      class: 'kanban-card-title-btn',
      dataset: { focusKey: `open:${item.repo}#${item.number}` },
      text: sanitizeSingleLine(item.title),
      onClick: () => actions.openItem(item.repo, item.number),
    }),
    pending ? pendingChip(pending) : null,
    workStatusChip(item, projects),
    itemBadges(item),
    item.pr ? prCheckChip(item.pr) : null,
    isAwaitingOwnerMerge(item) && !isClosed(item)
      ? el(
          'span',
          { class: 'chip chip-accent' },
          icon('pr', 'icon icon-xs'),
          el('span', { text: AWAITING_OWNER_MERGE_CHIP }),
        )
      : null,
    isStagingUnconfigured(item, projects) && !isClosed(item)
      ? el(
          'span',
          { class: 'chip' },
          icon('clock', 'icon icon-xs'),
          el('span', { text: STAGING_UNCONFIGURED_CHIP }),
        )
      : null,
    isProjectPaused(item, projects) && !isClosed(item)
      ? el(
          'span',
          { class: 'chip chip-warn' },
          icon('clock', 'icon icon-xs'),
          el('span', { text: PROJECT_PAUSED_CHIP }),
        )
      : null,
    hasClaimConflict(item)
      ? el(
          'div',
          { class: 'inline-note' },
          icon('alert', 'icon icon-xs'),
          el('span', { text: 'Agente divergiu dos testes do GitHub' }),
        )
      : null,
    item.blocked
      ? (() => {
          const prob = problemMeta(item, item.run);
          return el(
            'div',
            { class: 'inline-note inline-note-warn board-blocked-reason' },
            icon('alert', 'icon icon-xs'),
            el(
              'span',
              { class: 'clamped-reason' },
              prob ? el('strong', { text: `${prob.typeLabel}: ` }) : 'Bloqueio: ',
              shortReason(item, 95),
            ),
          );
        })()
      : null,
    footer,
  ].filter(Boolean);

  card.append(...children);

  return card;
}

function highlightAllowedColumns(boardEl, allowed) {
  for (const col of boardEl.querySelectorAll('.kanban-col')) {
    const st = col.dataset.stage;
    if (allowed.includes(st)) {
      col.classList.add('kanban-col-drop-valid');
      col.classList.remove('kanban-col-drop-invalid');
    } else {
      col.classList.add('kanban-col-drop-invalid');
      col.classList.remove('kanban-col-drop-valid');
    }
  }
}

function clearDropHighlights(boardEl) {
  for (const col of boardEl.querySelectorAll('.kanban-col')) {
    col.classList.remove('kanban-col-drop-valid', 'kanban-col-drop-invalid', 'kanban-col-drop-over');
  }
}
