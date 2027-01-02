// Factory health screen (GET /api/v1/health/factory): problems of the factory itself, not of the projects.
// An unknown state is never shown as healthy. Every text may come from a log, so it is only set as text.

import { icon } from '../icons.js';
import { NO_DATA, formatDateTime } from '../format.js';
import { el, emptyCard, errorCard, externalLink, loadingCard, makeBadge } from '../ui.js';

const INVESTIGATION = {
  queued: ['Na fila para investigar', 'neutral'],
  running: ['Investigando', 'accent'],
  diagnosed: ['Diagnóstico pronto', 'good'],
  failed: ['Investigação falhou', 'crit'],
};

const CONFIDENCE = { low: 'Confiança baixa', medium: 'Confiança média', high: 'Confiança alta' };

export function renderHealthView(state, actions) {
  const wrap = el('div', { class: 'view-stack health-view' });
  wrap.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h1', { class: 'section-title', text: 'Saúde da factory' }),
      el(
        'button',
        { type: 'button', class: 'btn btn-secondary btn-sm', dataset: { focusKey: 'health-refresh' }, onClick: () => actions.loadHealth() },
        icon('refresh', 'icon icon-xs'),
        'Atualizar',
      ),
    ),
  );

  const { data, loading, error } = state.health;
  if (loading && !data) {
    wrap.appendChild(loadingCard('Carregando a saúde da factory…'));
    return wrap;
  }
  if (error) wrap.appendChild(errorCard(error, () => actions.loadHealth()));
  if (!data) return wrap;

  if (!data.feed_known) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-warn', role: 'status' },
        icon('alert', 'icon icon-sm'),
        el('span', { text: 'Estado do servidor desconhecido: o watchdog não enviou dados recentes. Isso não quer dizer que está tudo bem.' }),
      ),
    );
  }

  const open = data.open || [];
  const waiting = data.waiting || [];
  const cases = data.cases || [];
  const repaired = data.repaired || [];
  wrap.appendChild(
    el(
      'div',
      { class: 'grid-3' },
      kpi('Abertos agora', data.feed_known ? String(open.length) : NO_DATA),
      kpi('Aguardam você', String(waiting.length)),
      kpi(
        'Resolvidos sem você (30 dias)',
        typeof data.solved_alone_30d === 'number' ? String(data.solved_alone_30d) : NO_DATA,
        data.solved_since ? `contando desde ${formatDateTime(data.solved_since)}` : '',
      ),
    ),
  );

  if (waiting.length) {
    wrap.appendChild(
      section(
        'health-waiting',
        'Aguardam você',
        waiting.map((row) =>
          el(
            'article',
            { class: 'card health-card' },
            el('h3', { class: 'health-title', text: row.title }),
            el('p', { text: row.action }),
            row.pull_url ? externalLink(row.pull_url, 'Abrir o pull request') : null,
          ),
        ),
      ),
    );
  }

  const pending = state.health.pending;
  wrap.appendChild(
    section(
      'health-open',
      'Abertos agora',
      open.length
        ? open.map((row) => openCard(row, pending, actions))
        : [
            data.feed_known
              ? emptyCard('Nenhum problema aberto', 'O watchdog não vê falhas e nenhuma tarefa parou por causa da factory.')
              : emptyCard('Estado desconhecido', 'Nenhuma tarefa parou por causa da factory, mas o servidor não pôde ser conferido.'),
          ],
    ),
  );

  const investigator = data.investigator || {};
  wrap.appendChild(
    section(
      'health-cases',
      'O que o Housekeeper encontrou',
      cases.length
        ? cases.map((row) => caseCard(row, pending, actions))
        : [emptyCard('Nenhuma investigação', 'Quando um problema não se resolver sozinho, o diagnóstico aparece aqui.')],
      investigator.available ? `Investigações hoje: ${investigator.used_today} de ${investigator.per_day}` : investigator.reason,
    ),
  );

  wrap.appendChild(
    section(
      'health-repaired',
      'Reparado sozinho',
      repaired.length
        ? [
            el(
              'ul',
              { class: 'card health-list' },
              ...repaired.map((row) =>
                el(
                  'li',
                  null,
                  el('span', { class: 'health-title', text: [row.code, row.target].filter(Boolean).join(' · ') }),
                  el('span', { class: 'muted-text', text: [row.repair || 'voltou sozinho', formatDateTime(row.at)].join(' · ') }),
                ),
              ),
            ),
          ]
        : [emptyCard(data.solved_since ? 'Nada nos últimos 30 dias' : NO_DATA, 'Os reparos automáticos aparecem aqui.')],
    ),
  );
  return wrap;
}

function kpi(label, value, note = '') {
  return el(
    'div',
    { class: 'card kpi-card' },
    el('span', { class: 'muted-text', text: label }),
    el('span', { class: 'kpi-value', text: value }),
    note ? el('span', { class: 'muted-text', text: note }) : null,
  );
}

function section(id, title, children, aside = '') {
  return el(
    'section',
    { 'aria-labelledby': `${id}-heading`, class: 'health-section' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: `${id}-heading`, class: 'section-title', text: title }),
      aside ? el('span', { class: 'muted-text', text: aside }) : null,
    ),
    ...children,
  );
}

function statusBadge(status) {
  const [text, variant] = INVESTIGATION[status] || [];
  return text ? makeBadge(text, variant) : null;
}

function investigateButton(fingerprint, pending, actions, again) {
  return el(
    'button',
    {
      type: 'button',
      class: 'btn btn-secondary btn-sm health-ask',
      dataset: { focusKey: `investigate-${fingerprint}`, fingerprint },
      disabled: pending !== null,
      onClick: () => actions.investigate(fingerprint),
    },
    pending === fingerprint ? 'Pedindo…' : again ? 'Investigar de novo' : 'Investigar',
  );
}

function openCard(row, pending, actions) {
  return el(
    'article',
    { class: 'card health-card', dataset: { fingerprint: row.fingerprint } },
    el('div', { class: 'health-card-head' }, el('h3', { class: 'health-title', text: row.title }), statusBadge(row.investigation)),
    el('p', { text: row.detail }),
    row.since ? el('p', { class: 'muted-text', text: `Desde ${formatDateTime(row.since)}` }) : null,
    row.tasks && row.tasks.length
      ? el(
          'div',
          { class: 'badge-row' },
          ...row.tasks.map((task) =>
            el('button', {
              type: 'button',
              class: 'btn btn-secondary btn-sm',
              text: `${task.repo}#${task.number}`,
              onClick: () => actions.openItem(task.repo, task.number),
            }),
          ),
        )
      : null,
    // A problem that was investigated offers it again next to its diagnosis.
    row.can_investigate && !row.investigation ? investigateButton(row.fingerprint, pending, actions, false) : null,
  );
}

function caseCard(row, pending, actions) {
  const d = row.diagnosis;
  const fact = (label, text) => (text ? el('div', null, el('dt', { text: label }), el('dd', { text })) : null);
  return el(
    'article',
    { class: 'card health-card', dataset: { fingerprint: row.fingerprint } },
    el('div', { class: 'health-card-head' }, el('h3', { class: 'health-title', text: row.title }), statusBadge(row.status)),
    el(
      'div',
      { class: 'badge-row' },
      makeBadge(row.open ? 'Problema aberto' : 'Problema encerrado', row.open ? 'warn' : 'neutral'),
      d ? makeBadge(CONFIDENCE[d.confidence] || NO_DATA, d.confidence === 'low' ? 'warn' : 'neutral') : null,
    ),
    row.failure ? el('p', { text: row.failure }) : null,
    d
      ? el(
          'dl',
          { class: 'health-facts' },
          fact('Causa', d.cause),
          fact('Correção proposta', d.fix_summary || (d.fix === 'owner_only' ? 'Só você pode resolver.' : 'Nenhuma mudança proposta.')),
          fact('O que fazer', d.owner_action),
        )
      : null,
    d && d.evidence && d.evidence.length
      ? el(
          'details',
          { class: 'table-details' },
          el('summary', { text: 'Ver evidências' }),
          el('ul', { class: 'health-list' }, ...d.evidence.map((e) => el('li', null, el('code', { text: e.where }), el('span', { text: e.detail })))),
        )
      : null,
    row.not_published ? el('p', { class: 'muted-text', text: `Sem pull request: ${row.not_published}` }) : null,
    row.pull_url ? externalLink(row.pull_url, row.pull_closed ? 'Pull request fechado' : 'Abrir o pull request') : null,
    row.can_investigate ? investigateButton(row.fingerprint, pending, actions, true) : null,
  );
}
