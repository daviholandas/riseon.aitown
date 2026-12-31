// Metrics screen: operations + nodes (GET /api/v1/metrics).
// Null values always display as "sem dados", never as 0. Strict CSP (native <progress>, zero inline styles).

import { icon } from '../icons.js';
import {
  NO_DATA,
  STAGES,
  formatDateTime,
  formatHours,
  formatInt,
  formatPercent,
  stageLabel,
} from '../format.js';
import { el, emptyCard, errorCard, loadingCard } from '../ui.js';

export function renderMetricsView(state, actions) {
  const wrap = el('div', { class: 'view-stack' });

  const windowDays = state.metrics.data?.window_days;
  wrap.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h1', { class: 'section-title', text: 'Métricas da Factory' }),
      el(
        'div',
        { class: 'action-bar' },
        el('span', {
          class: 'muted-text',
          text: windowDays != null ? `Janela de ${windowDays} dias` : `Janela: ${NO_DATA}`,
        }),
        el(
          'button',
          { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => actions.loadMetrics() },
          icon('refresh', 'icon icon-xs'),
          'Atualizar',
        ),
      ),
    ),
  );

  if (state.metrics.loading && !state.metrics.data) {
    wrap.appendChild(loadingCard('Carregando métricas de operação e máquinas…'));
    return wrap;
  }

  if (state.metrics.error) {
    wrap.appendChild(errorCard(state.metrics.error, () => actions.loadMetrics()));
    if (!state.metrics.data) {
      return wrap;
    }
  }

  const data = state.metrics.data;
  if (!data) {
    wrap.appendChild(emptyCard('Sem métricas disponíveis', 'Os indicadores aparecerão assim que o despachante coletar dados.'));
    return wrap;
  }

  const ops = data.operations || {};

  // Hero autonomy card
  wrap.appendChild(
    el(
      'section',
      { class: 'card hero-metric', 'aria-labelledby': 'autonomy-heading' },
      el('div', { class: 'hero-metric-num', text: formatPercent(ops.without_owner_fix_pct) }),
      el(
        'div',
        null,
        el('h2', { id: 'autonomy-heading', class: 'section-title', text: 'Autonomia operacional' }),
        el('p', {
          class: 'muted-text',
          text: 'Percentual de entregas concluídas sem necessidade de correção manual do dono.',
        }),
      ),
    ),
  );

  // KPI grid
  const kpis = [
    { label: 'Entregas concluídas', val: formatInt(ops.done) },
    { label: 'Testes de primeira', val: formatPercent(ops.first_pass_checks_pct) },
    { label: 'Tempo mediano de entrega', val: formatHours(ops.median_lead_time_hours) },
    { label: 'Deploys que falharam', val: formatInt(ops.deploys_failed) },
    { label: 'Intervenções do dono', val: formatInt(ops.owner_interventions) },
    { label: 'Trocas de provedor', val: formatInt(ops.provider_switches) },
  ];
  const kpiGrid = el('div', { class: 'grid-3' });
  for (const k of kpis) {
    kpiGrid.appendChild(
      el(
        'div',
        { class: 'card kpi-card' },
        el('span', { class: 'muted-text', text: k.label }),
        el('span', { class: 'kpi-value', text: k.val }),
      ),
    );
  }
  wrap.appendChild(kpiGrid);

  // Stage hours breakdown
  const stageHours = ops.stage_hours || {};
  const stageKeys = Object.keys(stageHours).length > 0
    ? Object.keys(stageHours)
    : STAGES.filter((s) => s.id !== 'done').map((s) => s.id);
  const numericHours = stageKeys
    .map((k) => stageHours[k])
    .filter((v) => typeof v === 'number' && !Number.isNaN(v) && v >= 0);
  const maxHours = numericHours.length > 0 ? Math.max(...numericHours, 1) : 1;

  const stageCard = el(
    'section',
    { class: 'card', 'aria-labelledby': 'stage-hours-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'stage-hours-heading', class: 'section-title', text: 'Tempo médio por etapa' }),
      el('span', { class: 'muted-text', text: 'Horas em cada coluna' }),
    ),
  );

  const tableRows = [];
  for (const key of stageKeys) {
    const val = stageHours[key];
    const label = stageLabel(key);
    const hasNum = typeof val === 'number' && !Number.isNaN(val);
    stageCard.appendChild(
      el(
        'div',
        { class: 'meter-row' },
        el('span', { text: label }),
        hasNum
          ? el('progress', {
              class: 'meter-bar',
              value: val,
              max: maxHours,
              'aria-label': `${label}: ${formatHours(val)}`,
            })
          : el('span', { class: 'muted-text', text: NO_DATA }),
        el('span', { class: 'meter-val', text: formatHours(val) }),
      ),
    );
    tableRows.push(el('tr', null, el('td', { text: label }), el('td', { text: formatHours(val) })));
  }

  stageCard.appendChild(
    el(
      'details',
      { class: 'table-details' },
      el('summary', { text: 'Ver tabela de tempos por etapa' }),
      el(
        'table',
        { class: 'data-table' },
        el('thead', null, el('tr', null, el('th', { text: 'Etapa' }), el('th', { text: 'Horas' }))),
        el('tbody', null, ...tableRows),
      ),
    ),
  );
  wrap.appendChild(stageCard);

  // Nodes (machines)
  const nodes = Array.isArray(data.nodes) ? data.nodes : [];
  const nodesSection = el(
    'section',
    { 'aria-labelledby': 'nodes-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'nodes-heading', class: 'section-title', text: 'Máquinas (VPS)' }),
      el('span', { class: 'muted-text', text: `${nodes.length} monitoradas` }),
    ),
  );

  if (nodes.length === 0) {
    nodesSection.appendChild(emptyCard('Nenhuma máquina reportada', 'Os dados de CPU, memória, disco e backup aparecerão aqui.'));
  } else {
    const nGrid = el('div', { class: 'grid-2' });
    for (const node of nodes) {
      const upBadge =
        node.up === true
          ? el('span', { class: 'badge badge-good' }, icon('ok', 'icon icon-xs'), 'Online')
          : node.up === false
            ? el('span', { class: 'badge badge-crit' }, icon('no', 'icon icon-xs'), 'Fora do ar')
            : el('span', { class: 'badge' }, NO_DATA);

      nGrid.appendChild(
        el(
          'article',
          { class: 'card view-stack' },
          el(
            'div',
            { class: 'agent-head' },
            el(
              'div',
              { class: 'agent-title-group' },
              el('div', { class: 'agent-avatar' }, icon('server', 'icon')),
              el('h3', { class: 'owner-card-title', text: node.name || NO_DATA }),
            ),
            upBadge,
          ),
          el(
            'div',
            null,
            nodeMeterRow('Processador', node.cpu_pct),
            nodeMeterRow('Memória', node.mem_pct),
            nodeMeterRow('Disco', node.disk_pct),
          ),
          el(
            'div',
            { class: 'kv-row' },
            el('span', { text: `Último backup: ${formatDateTime(node.last_backup_at)}` }),
            el('span', { text: `Último teste de restauração: ${formatDateTime(node.last_restore_test_at)}` }),
          ),
        ),
      );
    }
    nodesSection.appendChild(nGrid);
  }

  wrap.appendChild(nodesSection);
  return wrap;
}

function nodeMeterRow(label, pct) {
  const hasNum = typeof pct === 'number' && !Number.isNaN(pct);
  const clamped = hasNum ? Math.max(0, Math.min(100, pct)) : 0;
  const toneClass = !hasNum
    ? ''
    : clamped >= 85
      ? 'meter-crit'
      : clamped >= 70
        ? 'meter-warn'
        : 'meter-good';

  return el(
    'div',
    { class: 'meter-row' },
    el('span', { text: label }),
    hasNum
      ? el('progress', {
          class: `meter-bar ${toneClass}`.trim(),
          value: clamped,
          max: 100,
          'aria-label': `${label}: ${formatPercent(pct)}`,
        })
      : el('span', { class: 'muted-text', text: NO_DATA }),
    el('span', { class: 'meter-val', text: formatPercent(pct) }),
  );
}
