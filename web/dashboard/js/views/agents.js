// Agents screen (GET /api/v1/agents).

import { icon } from '../icons.js';
import {
  AGENT_STATE_LABELS,
  NO_DATA,
  formatDateTime,
  formatNullable,
  formatRelative,
  roleLabel,
} from '../format.js';
import { el, emptyCard, errorCard, loadingCard } from '../ui.js';

export function renderAgentsView(state, actions) {
  const wrap = el('div', { class: 'view-stack' });

  wrap.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h1', { class: 'section-title', text: 'Agentes da Factory' }),
      el(
        'button',
        { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => actions.loadAgents() },
        icon('refresh', 'icon icon-xs'),
        'Atualizar',
      ),
    ),
  );

  if (state.agents.loading && !state.agents.data) {
    wrap.appendChild(loadingCard('Carregando status dos agentes…'));
    return wrap;
  }

  if (state.agents.error) {
    wrap.appendChild(errorCard(state.agents.error, () => actions.loadAgents()));
    if (!state.agents.data || (state.agents.data.agents || []).length === 0) {
      return wrap;
    }
  }

  const agents = state.agents.data?.agents || [];
  if (agents.length === 0) {
    wrap.appendChild(emptyCard('Nenhum agente reportado', 'Os agentes conectados ao despachante aparecerão aqui.'));
    return wrap;
  }

  const grid = el('div', { class: 'grid-2' });
  for (const ag of agents) {
    const tone =
      ag.state === 'running' ? 'badge-good' : ag.state === 'unavailable' ? 'badge-crit' : '';
    const dotClass =
      ag.state === 'running' ? 'status-dot-live' : ag.state === 'unavailable' ? 'status-dot-crit' : 'status-dot-idle';

    let itemNode;
    if (ag.item && ag.item.repo && ag.item.number != null) {
      itemNode = el(
        'button',
        {
          type: 'button',
          class: 'btn btn-secondary btn-sm btn-wrap',
          onClick: () => actions.openItem(ag.item.repo, ag.item.number),
        },
        `${ag.item.repo} #${ag.item.number}${ag.item.title ? ` — ${ag.item.title}` : ''}`,
      );
    } else {
      itemNode = el('span', { class: 'muted-text', text: NO_DATA });
    }

    grid.appendChild(
      el(
        'article',
        { class: 'card agent-card' },
        el(
          'div',
          { class: 'agent-head' },
          el(
            'div',
            { class: 'agent-title-group' },
            el('div', { class: 'agent-avatar' }, icon('bot', 'icon')),
            el(
              'div',
              null,
              el('h2', { class: 'owner-card-title', text: roleLabel(ag.role) }),
              el('p', { class: 'muted-text', text: `Desde: ${formatDateTime(ag.since)} (${formatRelative(ag.since)})` }),
            ),
          ),
          el(
            'span',
            { class: `badge ${tone}` },
            el('span', { class: `status-dot ${dotClass}` }),
            AGENT_STATE_LABELS[ag.state] || NO_DATA,
          ),
        ),
        el(
          'div',
          { class: 'kv-row' },
          el('span', { text: `Provedor: ${formatNullable(ag.provider)}` }),
          el('span', { text: `Modelo: ${formatNullable(ag.model)}` }),
        ),
        el(
          'div',
          { class: 'form-field' },
          el('span', { class: 'muted-text', text: 'Item atual' }),
          itemNode,
        ),
      ),
    );
  }

  wrap.appendChild(grid);
  return wrap;
}
