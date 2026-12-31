// Overview screen: "Sua vez" first (needs_owner), active items, projects, and team summary.

import { icon } from '../icons.js';
import {
  AGENT_STATE_LABELS,
  AWAITING_OWNER_MERGE_CHIP,
  NO_DATA,
  OWNER_ACTION_LABELS,
  formatNullable,
  formatRelative,
  isAwaitingOwnerMerge,
  isClosed,
  isRemoved,
  problemMeta,
  roleLabel,
  safeHttpsUrl,
  sanitizeSingleLine,
  shortReason,
  stageLabel,
} from '../format.js';
import { itemKey } from '../state.js';
import {
  el,
  emptyCard,
  errorCard,
  externalLink,
  hasClaimConflict,
  itemBadges,
  loadingCard,
  pendingChip,
  prCheckChip,
  stageStepper,
  workStatusChip,
} from '../ui.js';

export function renderOverviewView(state, actions) {
  const wrap = el('div', { class: 'view-stack' });

  if (state.board.loading && !state.board.data) {
    wrap.appendChild(loadingCard('Carregando visão geral da Factory…'));
    return wrap;
  }

  if (state.board.error && !state.board.data) {
    wrap.appendChild(errorCard(state.board.error, () => actions.refreshAll()));
    return wrap;
  }

  const items = state.board.data?.items || [];
  const projectsList = state.projects?.data?.projects;
  const ownerItems = items.filter((it) => !isClosed(it) && (it.needs_owner || isAwaitingOwnerMerge(it)));
  const activeItems = items.filter((it) => !isClosed(it) && !isRemoved(it) && ['in-progress', 'review', 'pull-request', 'staging'].includes(it.stage));
  const blockedItems = items.filter((it) => !isClosed(it) && it.blocked);
  const conflictItems = items.filter((it) => !isClosed(it) && hasClaimConflict(it));

  // Hero status banner
  const isStale = Boolean(state.board.data?.stale || state.board.data?.github_ok === false);
  const heroTone = blockedItems.length > 0 || conflictItems.length > 0
    ? 'hero-crit'
    : ownerItems.length > 0 || isStale
      ? 'hero-warn'
      : '';
  const heroIcon = heroTone === 'hero-crit' ? 'alert' : heroTone === 'hero-warn' ? 'clock' : 'ok';
  const heroTitle =
    items.length === 0
      ? 'Factory aguardando features'
      : heroTone === 'hero-crit'
        ? 'Atenção necessária na Factory'
        : ownerItems.length > 0
          ? 'Decisões aguardam você'
          : 'Factory operando normalmente';

  const summaryParts = [];
  if (ownerItems.length > 0) {
    summaryParts.push(`${ownerItems.length} ${ownerItems.length === 1 ? 'decisão espera' : 'decisões esperam'} você`);
  }
  if (activeItems.length > 0) {
    summaryParts.push(`${activeItems.length} em andamento`);
  }
  if (blockedItems.length > 0) {
    summaryParts.push(`${blockedItems.length} ${blockedItems.length === 1 ? 'bloqueado' : 'bloqueados'}`);
  }
  if (summaryParts.length === 0) {
    summaryParts.push('Nenhuma pendência no momento.');
  }

  wrap.appendChild(
    el(
      'section',
      { class: `hero ${heroTone}`.trim(), 'aria-label': 'Resumo da Factory' },
      el('div', { class: 'hero-orb', 'aria-hidden': 'true' }, icon(heroIcon, 'icon icon-lg')),
      el(
        'div',
        null,
        el('h1', { text: heroTitle }),
        el('p', { class: 'muted-text', text: summaryParts.join(' · ') }),
      ),
    ),
  );

  // 1. "Sua vez" FIRST
  const ownerSection = el(
    'section',
    { 'aria-labelledby': 'owner-turn-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'owner-turn-heading', class: 'section-title', text: 'Sua vez' }),
      el('span', { class: 'muted-text', text: `${ownerItems.length} ${ownerItems.length === 1 ? 'item' : 'itens'}` }),
    ),
  );

  if (ownerItems.length === 0) {
    ownerSection.appendChild(
      emptyCard(
        'Nada esperando por você',
        'Quando uma feature, item sensível, bloqueio ou PR de produção precisar da sua decisão, ele aparecerá aqui primeiro.',
        el(
          'button',
          { type: 'button', class: 'btn btn-primary btn-sm', onClick: () => actions.openCreateModal() },
          icon('plus', 'icon icon-sm'),
          'Criar nova feature',
        ),
      ),
    );
  } else {
    const grid = el('div', { class: 'grid-2' });
    for (const item of ownerItems) {
      grid.appendChild(renderOwnerCard(item, state, actions));
    }
    ownerSection.appendChild(grid);
  }
  wrap.appendChild(ownerSection);

  // 2. Active items ("Em andamento")
  const activeSection = el(
    'section',
    { 'aria-labelledby': 'active-items-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'active-items-heading', class: 'section-title', text: 'Em andamento' }),
      el(
        'button',
        { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => actions.navigate('board') },
        'Ver quadro completo',
      ),
    ),
  );

  if (activeItems.length === 0) {
    activeSection.appendChild(
      emptyCard('Nenhum item em desenvolvimento', 'Itens em desenvolvimento, code review, pull request ou homologação aparecerão aqui.'),
    );
  } else {
    const list = el('div', { class: 'task-list' });
    for (const item of activeItems) {
      const conflict = hasClaimConflict(item);
      const row = el(
        'button',
        {
          type: 'button',
          class: 'task-row',
          onClick: () => actions.openItem(item.repo, item.number),
        },
        el(
          'div',
          { class: 'task-row-head' },
          el('span', { class: 'task-row-title', text: `${item.title}` }),
          el('span', { class: 'muted-text', text: `${item.repo} #${item.number} · ${formatRelative(item.stage_since)}` }),
        ),
        workStatusChip(item, projectsList),
        stageStepper(item),
        conflict
          ? el(
              'div',
              { class: 'inline-note' },
              icon('alert', 'icon icon-sm'),
              el('span', { text: 'Conflito: o agente reportou resumo, mas os testes do GitHub falharam. Vale o GitHub.' }),
            )
          : item.blocked
            ? el(
                'div',
                { class: 'inline-note inline-note-warn' },
                icon('alert', 'icon icon-sm'),
                el('span', { class: 'clamped-reason', text: `Bloqueado: ${shortReason(item, 120)}` }),
              )
            : null,
      );
      list.appendChild(row);
    }
    activeSection.appendChild(list);
  }
  wrap.appendChild(activeSection);

  // 3. Projects & Team summary side-by-side / stacked
  const projects = state.projects.data?.projects || [];
  if (projects.length > 0 || state.projects.error) {
    const projSection = el(
      'section',
      { 'aria-labelledby': 'projects-heading' },
      el(
        'div',
        { class: 'section-head' },
        el('h2', { id: 'projects-heading', class: 'section-title', text: 'Projetos' }),
        el('span', { class: 'muted-text', text: `${projects.length} monitorados` }),
      ),
    );
    if (state.projects.error) {
      projSection.appendChild(errorCard(state.projects.error, () => actions.loadProjects()));
    } else {
      const pGrid = el('div', { class: 'grid-3' });
      for (const proj of projects) {
        pGrid.appendChild(
          el(
            'div',
            { class: 'card' },
            el('h3', { class: 'owner-card-title', text: proj.repo }),
            el('p', {
              class: 'muted-text',
              text: `${formatNullable(proj.open)} abertos · ${formatNullable(proj.in_progress)} em desenvolvimento`,
            }),
            proj.production_url
              ? el('div', { class: 'action-bar' }, externalLink(proj.production_url, 'Abrir produção'))
              : el('p', { class: 'muted-text', text: `Produção: ${NO_DATA}` }),
          ),
        );
      }
      projSection.appendChild(pGrid);
    }
    wrap.appendChild(projSection);
  }

  const agents = state.agents.data?.agents || [];
  if (agents.length > 0) {
    const teamSection = el(
      'section',
      { 'aria-labelledby': 'team-summary-heading' },
      el(
        'div',
        { class: 'section-head' },
        el('h2', { id: 'team-summary-heading', class: 'section-title', text: 'Agentes' }),
        el(
          'button',
          { type: 'button', class: 'btn btn-ghost btn-sm', onClick: () => actions.navigate('agents') },
          'Detalhes dos agentes',
        ),
      ),
    );
    const aGrid = el('div', { class: 'grid-4' });
    for (const ag of agents) {
      const dotClass =
        ag.state === 'running' ? 'status-dot-live' : ag.state === 'unavailable' ? 'status-dot-crit' : 'status-dot-idle';
      aGrid.appendChild(
        el(
          'div',
          { class: 'card agent-card' },
          el(
            'div',
            { class: 'agent-title-group' },
            el('div', { class: 'agent-avatar' }, icon('bot', 'icon icon-sm')),
            el(
              'div',
              null,
              el('h3', { class: 'owner-card-title', text: roleLabel(ag.role) }),
              el(
                'div',
                { class: 'badge-row' },
                el('span', { class: `status-dot ${dotClass}` }),
                el('span', { class: 'muted-text', text: AGENT_STATE_LABELS[ag.state] || NO_DATA }),
              ),
            ),
          ),
          el('p', {
            class: 'muted-text',
            text: `${formatNullable(ag.provider)} · ${formatNullable(ag.model)}`,
          }),
        ),
      );
    }
    teamSection.appendChild(aGrid);
    wrap.appendChild(teamSection);
  }

  return wrap;
}

function renderOwnerCard(item, state, actions) {
  const pending = state.pendingItems ? state.pendingItems[itemKey(item.repo, item.number)] : null;
  const isBlocked = item.owner_action === 'unblock' || item.blocked;
  const awaitingMerge = isAwaitingOwnerMerge(item);
  const actionLabel = OWNER_ACTION_LABELS[item.owner_action] || (awaitingMerge ? AWAITING_OWNER_MERGE_CHIP : 'Decisão necessária');
  const buttons = el('div', { class: 'owner-card-actions' });

  if (item.owner_action === 'approve_production') {
    // Production is NEVER approved in the dashboard; only open the deploy PR link.
    const safeProd = safeHttpsUrl(item.production_pr_url);
    if (safeProd) {
      buttons.appendChild(
        el(
          'a',
          {
            href: safeProd,
            target: '_blank',
            rel: 'noopener noreferrer',
            class: 'btn btn-primary btn-sm',
          },
          el('span', { text: 'Abrir PR de produção' }),
          icon('external', 'icon icon-xs'),
        ),
      );
    } else {
      buttons.appendChild(el('span', { class: 'muted-text', text: `Link do PR de produção: ${NO_DATA}` }));
    }
  } else if (item.owner_action === 'approve_spec' && Array.isArray(item.allowed_moves) && item.allowed_moves.includes('ready')) {
    buttons.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: Boolean(pending),
          onClick: () => actions.moveItem(item, 'ready'),
        },
        icon('ok', 'icon icon-xs'),
        'Aprovar para Pronto',
      ),
    );
  } else if (item.owner_action === 'accept_history') {
    buttons.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: Boolean(pending),
          onClick: () => actions.acceptHistory(item),
        },
        icon('ok', 'icon icon-xs'),
        'Aceitar histórico',
      ),
    );
  } else if (awaitingMerge && !isBlocked) {
    const safePr = safeHttpsUrl(item.pr.url);
    if (safePr) {
      buttons.appendChild(
        el(
          'a',
          {
            href: safePr,
            target: '_blank',
            rel: 'noopener noreferrer',
            class: 'btn btn-primary btn-sm',
          },
          el('span', { text: `Abrir PR #${item.pr.number}` }),
          icon('external', 'icon icon-xs'),
        ),
      );
    }
  } else if (isBlocked) {
    buttons.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          disabled: Boolean(pending),
          onClick: () => actions.retryItem(item),
        },
        icon('refresh', 'icon icon-xs'),
        'Tentar novamente',
      ),
    );
  }

  buttons.appendChild(
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: () => actions.openItem(item.repo, item.number),
      },
      'Ver detalhes',
    ),
  );

  return el(
    'article',
    {
      class: `card owner-card ${isBlocked ? 'owner-card-crit' : ''} ${pending ? 'is-pending' : ''}`.trim(),
      'aria-busy': pending ? 'true' : null,
    },
    el(
      'div',
      { class: 'view-stack' },
      el(
        'div',
        { class: 'owner-card-head' },
        el('span', { class: `badge ${isBlocked ? 'badge-crit' : 'badge-accent'}`, text: actionLabel }),
        el('span', { class: 'muted-text', text: `${item.repo} #${item.number}` }),
      ),
      el('h3', { class: 'owner-card-title', text: sanitizeSingleLine(item.title) }),
      pending ? pendingChip(pending) : null,
      workStatusChip(item, state.projects?.data?.projects),
      itemBadges(item),
      item.blocked
        ? (() => {
            const prob = problemMeta(item, item.run);
            return el(
              'div',
              { class: 'inline-note inline-note-warn' },
              icon('alert', 'icon icon-sm'),
              el(
                'span',
                { class: 'clamped-reason' },
                prob ? el('strong', { text: `${prob.typeLabel} · ${prob.actor}: ` }) : null,
                shortReason(item, 140),
              ),
            );
          })()
        : el('p', { class: 'muted-text', text: `Etapa atual: ${stageLabel(item.stage)} · ${formatRelative(item.stage_since)}` }),
      item.pr ? prCheckChip(item.pr) : null,
    ),
    buttons,
  );
}
