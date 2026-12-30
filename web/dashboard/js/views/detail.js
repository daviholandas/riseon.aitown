// Item Detail screen: agent claim vs verified GitHub proof, safe Markdown body, runs, events, actions.

import { icon } from '../icons.js';
import {
  CHECK_LABELS,
  EVENT_KIND_LABELS,
  NO_DATA,
  REVIEW_LABELS,
  RUN_STATE_LABELS,
  eventText,
  formatDateTime,
  formatInt,
  formatNullable,
  isRemoved,
  roleLabel,
  safeHttpsUrl,
  stageLabel,
} from '../format.js';
import { renderSafeMarkdown } from '../markdown.js';
import {
  el,
  emptyCard,
  errorCard,
  externalLink,
  hasClaimConflict,
  itemBadges,
  loadingCard,
  stageStepper,
} from '../ui.js';

export function renderDetailView(state, actions) {
  const wrap = el('div', { class: 'view-stack' });

  const backBar = el(
    'div',
    { class: 'detail-top-row' },
    el(
      'button',
      {
        type: 'button',
        class: 'btn btn-secondary btn-sm',
        onClick: () => actions.navigate('board'),
      },
      icon('back', 'icon icon-sm'),
      'Voltar ao quadro',
    ),
  );
  wrap.appendChild(backBar);

  if (state.detail.loading && !state.detail.data) {
    wrap.appendChild(loadingCard('Carregando detalhes do item…'));
    return wrap;
  }

  if (state.detail.error && !state.detail.data) {
    wrap.appendChild(
      errorCard(state.detail.error, () => actions.openItem(state.route.repo, state.route.number, true)),
    );
    return wrap;
  }

  const item = state.detail.data;
  if (!item) {
    wrap.appendChild(emptyCard('Item não encontrado', 'Selecione um item no quadro ou na visão geral.'));
    return wrap;
  }

  // Header card
  const allowed = Array.isArray(item.allowed_moves) ? item.allowed_moves : [];
  const latestRun =
    item.run || (Array.isArray(item.runs) && item.runs.length > 0 ? item.runs[item.runs.length - 1] : null);
  const needsHistory = item.owner_action === 'accept_history';
  const removed = isRemoved(item);
  const canRetry =
    !removed &&
    !needsHistory &&
    Boolean(item.blocked || (latestRun && (latestRun.state === 'failed' || latestRun.state === 'stopped')));
  const canStop =
    !removed && Boolean(latestRun && (latestRun.state === 'running' || latestRun.state === 'queued'));

  const actionBar = el('div', { class: 'action-bar' });
  for (const targetStage of allowed) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: targetStage === 'ready' ? 'btn btn-primary btn-sm' : 'btn btn-secondary btn-sm',
          onClick: () => actions.moveItem(item, targetStage),
        },
        icon('move', 'icon icon-xs'),
        `Mover para ${stageLabel(targetStage)}`,
      ),
    );
  }
  if (needsHistory) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          onClick: () => actions.acceptHistory(item),
        },
        icon('ok', 'icon icon-xs'),
        'Aceitar histórico',
      ),
    );
  }
  if (canRetry) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-primary btn-sm',
          onClick: () => actions.retryItem(item),
        },
        icon('refresh', 'icon icon-xs'),
        'Tentar novamente',
      ),
    );
  }
  if (canStop) {
    actionBar.appendChild(
      el(
        'button',
        {
          type: 'button',
          class: 'btn btn-danger btn-sm',
          onClick: () => actions.stopItem(item),
        },
        icon('stop', 'icon icon-xs'),
        'Parar execução',
      ),
    );
  }
  const safeProdPr = safeHttpsUrl(item.production_pr_url);
  if (safeProdPr) {
    actionBar.appendChild(
      el(
        'a',
        {
          href: safeProdPr,
          target: '_blank',
          rel: 'noopener noreferrer',
          class: 'btn btn-primary btn-sm',
        },
        'Abrir PR de produção',
        icon('external', 'icon icon-xs'),
      ),
    );
  }

  wrap.appendChild(
    el(
      'section',
      { class: 'card detail-header', 'aria-labelledby': 'detail-title' },
      el(
        'div',
        { class: 'detail-top-row' },
        el('span', { class: 'badge badge-accent', text: stageLabel(item.stage) }),
        removed ? null : externalLink(item.url, `${item.repo} #${item.number} no GitHub`),
      ),
      el('h1', { id: 'detail-title', class: 'detail-title', text: item.title }),
      itemBadges(item),
      el(
        'div',
        { class: 'kv-row' },
        el('span', { text: `Autor: ${formatNullable(item.author)}` }),
        el('span', { text: `Criado: ${formatDateTime(item.created_at)}` }),
        el('span', { text: `Atualizado: ${formatDateTime(item.updated_at)}` }),
        el('span', { text: `Na etapa desde: ${formatDateTime(item.stage_since)}` }),
      ),
      stageStepper(item),
      item.blocked && item.blocked_reason
        ? el(
            'div',
            { class: 'inline-note inline-note-warn' },
            icon('alert', 'icon icon-sm'),
            el('span', { text: `Bloqueado: ${item.blocked_reason}` }),
          )
        : null,
      removed
        ? el(
            'div',
            { class: 'inline-note inline-note-warn' },
            icon('alert', 'icon icon-sm'),
            el('span', {
              text: 'Issue removida: a issue saiu da lista monitorada do despachante. A execução foi parada e a vaga foi liberada.',
            }),
          )
        : null,
      removed ? null : actionBar,
    ),
  );

  // Critical: What the agent SAID vs what was PROVEN
  const claimText = latestRun && latestRun.summary ? latestRun.summary : NO_DATA;
  const claimMeta = latestRun
    ? `${roleLabel(latestRun.role)} · ${formatNullable(latestRun.provider)} / ${formatNullable(latestRun.model)}`
    : 'Nenhuma execução registrada';

  const pr = item.pr;
  const proofClass = !pr
    ? ''
    : pr.checks === 'passing'
      ? 'vs-card-proof-good'
      : pr.checks === 'failing'
        ? 'vs-card-proof-crit'
        : 'vs-card-proof-warn';
  const proofIcon = !pr
    ? 'pr'
    : pr.checks === 'passing'
      ? 'ok'
      : pr.checks === 'failing'
        ? 'no'
        : 'clock';
  const proofHeadline = pr
    ? `${CHECK_LABELS[pr.checks] || NO_DATA}`
    : 'Sem PR aberto no GitHub';
  const proofReview = pr
    ? `Revisão: ${REVIEW_LABELS[pr.review] || NO_DATA}`
    : 'Ainda não há verificação automática vinculada.';

  const vsSection = el(
    'section',
    { 'aria-labelledby': 'vs-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'vs-heading', class: 'section-title', text: 'O que o agente disse × O que foi provado' }),
      el('span', { class: 'muted-text', text: 'Vale sempre a verificação do GitHub' }),
    ),
    el(
      'div',
      { class: 'vs-grid' },
      el(
        'div',
        { class: 'card vs-card vs-card-claim' },
        el('span', { class: 'badge', text: 'Declaração do agente (não verificada)' }),
        el('div', { class: 'vs-big' }, el('span', { text: claimText })),
        el('p', { class: 'muted-text', text: claimMeta }),
      ),
      el(
        'div',
        { class: `card vs-card ${proofClass}`.trim() },
        el('span', { class: 'badge badge-accent', text: 'Prova verificada no GitHub' }),
        el(
          'div',
          { class: 'vs-big' },
          icon(proofIcon, 'icon icon-sm'),
          el('span', { text: proofHeadline }),
        ),
        el('p', { class: 'muted-text', text: proofReview }),
        pr ? externalLink(pr.url, `Abrir PR #${pr.number} no GitHub`) : null,
      ),
    ),
  );

  if (hasClaimConflict(item)) {
    vsSection.appendChild(
      el(
        'div',
        { class: 'inline-note' },
        icon('alert', 'icon icon-sm'),
        el('span', {
          text: 'Divergência detectada: o agente publicou um resumo, mas os testes do GitHub estão falhando. A tarefa só avança com os testes verdes.',
        }),
      ),
    );
  }
  wrap.appendChild(vsSection);

  // Description (safe Markdown)
  const mdContainer = el('div', { class: 'markdown-body' });
  if (item.body_markdown && item.body_markdown.trim()) {
    mdContainer.appendChild(renderSafeMarkdown(item.body_markdown));
  } else {
    mdContainer.appendChild(el('p', { class: 'muted-text', text: NO_DATA }));
  }

  wrap.appendChild(
    el(
      'section',
      { class: 'card', 'aria-labelledby': 'desc-heading' },
      el('div', { class: 'section-head' }, el('h2', { id: 'desc-heading', class: 'section-title', text: 'Descrição' })),
      mdContainer,
    ),
  );

  // Runs
  const runs = Array.isArray(item.runs) ? item.runs : [];
  const runsSection = el(
    'section',
    { class: 'card', 'aria-labelledby': 'runs-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'runs-heading', class: 'section-title', text: 'Execuções dos agentes' }),
      el('span', { class: 'muted-text', text: `${runs.length} registradas` }),
    ),
  );

  if (runs.length === 0) {
    runsSection.appendChild(el('p', { class: 'muted-text', text: 'Nenhuma execução registrada para este item.' }));
  } else {
    const runList = el('div', { class: 'run-list' });
    for (const run of runs) {
      const stateTone =
        run.state === 'succeeded'
          ? 'badge-good'
          : run.state === 'failed'
            ? 'badge-crit'
            : run.state === 'running'
              ? 'badge-accent'
              : 'badge-warn';
      runList.appendChild(
        el(
          'article',
          { class: 'run-card' },
          el(
            'div',
            { class: 'run-head' },
            el('strong', { text: `${roleLabel(run.role)} · tentativa #${formatNullable(run.attempt)}` }),
            el('span', { class: `badge ${stateTone}`, text: RUN_STATE_LABELS[run.state] || NO_DATA }),
          ),
          el(
            'div',
            { class: 'kv-row' },
            el('span', { text: `Provedor: ${formatNullable(run.provider)}` }),
            el('span', { text: `Modelo: ${formatNullable(run.model)}` }),
            el('span', { text: `Início: ${formatDateTime(run.started_at)}` }),
            el('span', { text: `Fim: ${formatDateTime(run.finished_at)}` }),
            el('span', { text: `Tokens entrada: ${formatInt(run.input_tokens)}` }),
            el('span', { text: `Tokens saída: ${formatInt(run.output_tokens)}` }),
          ),
          run.summary ? el('p', { text: `Resumo do agente: ${run.summary}` }) : null,
          run.error
            ? el('div', { class: 'inline-note' }, icon('alert', 'icon icon-xs'), el('span', { text: `Erro: ${run.error}` }))
            : null,
        ),
      );
    }
    runsSection.appendChild(runList);
  }
  wrap.appendChild(runsSection);

  // Events timeline
  const events = Array.isArray(item.events) ? item.events : [];
  const eventsSection = el(
    'section',
    { class: 'card', 'aria-labelledby': 'events-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'events-heading', class: 'section-title', text: 'Linha do tempo de eventos' }),
      el('span', { class: 'muted-text', text: `${events.length} eventos` }),
    ),
  );

  if (events.length === 0) {
    eventsSection.appendChild(el('p', { class: 'muted-text', text: 'Nenhum evento registrado.' }));
  } else {
    const tl = el('ol', { class: 'timeline' });
    for (const ev of events) {
      const kindLabel = EVENT_KIND_LABELS[ev.kind] || formatNullable(ev.kind);
      tl.appendChild(
        el(
          'li',
          { class: 'timeline-item' },
          el('time', { class: 'timeline-time', dateTime: ev.at || '', text: formatDateTime(ev.at) }),
          el(
            'div',
            null,
            el('div', { class: 'badge-row' }, el('span', { class: 'badge', text: kindLabel })),
            el('p', { text: eventText(ev) }),
            ev.url ? externalLink(ev.url, 'Ver referência') : null,
          ),
        ),
      );
    }
    eventsSection.appendChild(tl);
  }
  wrap.appendChild(eventsSection);

  return wrap;
}
