// Metrics screen: operations + nodes (GET /api/v1/metrics).
// Null values always display as "sem dados", never as 0. Strict CSP (native <progress>, zero inline styles).

import { icon } from '../icons.js';
import {
  NO_DATA,
  STAGES,
  formatDateTime,
  formatInt,
  formatPercent,
  formatSpan,
  formatTokens,
  roleLabel,
  stageLabel,
} from '../format.js';
import { el, emptyCard, errorCard, loadingCard } from '../ui.js';
import { describeTime, timeBar, timeLegend } from './time-bar.js';

export function renderMetricsView(state, actions) {
  const wrap = el('div', { class: 'view-stack' });

  const days = state.metrics.days || 30;
  wrap.appendChild(
    el(
      'div',
      { class: 'section-head' },
      el('h1', { class: 'section-title', text: 'Métricas da Factory' }),
      el(
        'button',
        { type: 'button', class: 'btn btn-secondary btn-sm', onClick: () => actions.loadMetrics() },
        icon('refresh', 'icon icon-xs'),
        'Atualizar',
      ),
    ),
  );
  wrap.appendChild(renderFilters(state, actions, days));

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
  if (!ops.done && !ops.lead_time_sample) {
    wrap.appendChild(
      el(
        'div',
        { class: 'inline-note inline-note-info', role: 'status' },
        icon('metrics', 'icon icon-sm'),
        el('span', { text: 'Os números de entrega aparecem depois da primeira tarefa concluída no período.' }),
      ),
    );
  }

  // Hero autonomy card
  wrap.appendChild(
    el(
      'section',
      { class: 'card hero-metric', 'aria-labelledby': 'autonomy-heading' },
      el('div', { class: 'hero-metric-num', text: formatPercent(roundPct(ops.without_owner_fix_pct)) }),
      el(
        'div',
        null,
        el('h2', { id: 'autonomy-heading', class: 'section-title', text: 'Autonomia operacional' }),
        el('p', {
          class: 'muted-text',
          text: `Tarefas mescladas sem você corrigir, orientar ou desbloquear. ${sampleText(ops.without_owner_fix_pct, ops.without_owner_fix_sample)}`,
        }),
      ),
    ),
  );

  // KPI grid
  const usage = data.usage || {};
  const kpis = [
    { label: 'Entregas concluídas', val: formatInt(ops.done) },
    { label: 'Testes de primeira', val: formatPercent(roundPct(ops.first_pass_checks_pct)), note: sampleText(ops.first_pass_checks_pct, ops.first_pass_checks_sample) },
    { label: 'Tempo mediano de entrega', val: formatSpan(ops.median_lead_time_hours), note: tasksText(ops.lead_time_sample) },
    { label: 'Esperando você (mediana)', val: formatSpan(ops.median_owner_wait_hours), note: tasksText(ops.lead_time_sample) },
    { label: 'Intervenções do dono', val: formatInt(ops.owner_interventions), note: 'bloqueios no período' },
    { label: 'Trocas de agente', val: formatInt(ops.provider_switches) },
    { label: 'Tempo de agentes', val: formatSpan(usage.runs ? usage.agent_hours : null) },
    { label: 'Execuções com falha', val: formatInt(usage.runs ? usage.failed_runs : null), note: usage.runs ? `de ${formatInt(usage.runs)}` : '' },
    { label: 'Deploys que falharam', val: formatInt(ops.deploys_failed), note: ops.deploys_failed == null ? 'a fábrica não registra deploys' : '' },
  ];
  const kpiGrid = el('div', { class: 'grid-3' });
  for (const k of kpis) {
    kpiGrid.appendChild(
      el(
        'div',
        { class: 'card kpi-card' },
        el('span', { class: 'muted-text', text: k.label }),
        el('span', { class: 'kpi-value', text: k.val }),
        k.note ? el('span', { class: 'muted-text', text: k.note }) : null,
      ),
    );
  }
  wrap.appendChild(kpiGrid);

  const tasks = renderTasks(data.tasks, actions);
  if (tasks) wrap.appendChild(tasks);
  const usageCard = renderUsage(usage);
  if (usageCard) wrap.appendChild(usageCard);

  // Stage hours breakdown
  const stageHours = ops.stage_hours || {};
  // Done is where a task ends: it has no duration.
  const stageKeys = (Object.keys(stageHours).length > 0 ? Object.keys(stageHours) : STAGES.map((s) => s.id))
    .filter((k) => k !== 'done');
  const numericHours = stageKeys
    .map((k) => stageHours[k])
    .filter((v) => typeof v === 'number' && !Number.isNaN(v) && v >= 0);
  const maxHours = numericHours.length > 0 ? Math.max(...numericHours, 1) : 1;

  const stageCard = el(
    'section',
    { class: 'card stage-hours', 'aria-labelledby': 'stage-hours-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'stage-hours-heading', class: 'section-title', text: 'Tempo médio por etapa' }),
      el('span', { class: 'muted-text', text: 'Média por tarefa entregue' }),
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
              'aria-label': `${label}: ${formatSpan(val)}`,
            })
          : el('span', { class: 'muted-text', text: NO_DATA }),
        el('span', { class: 'meter-val', text: formatSpan(val) }),
      ),
    );
    tableRows.push(el('tr', null, el('td', { text: label }), el('td', { text: formatSpan(val) })));
  }

  stageCard.appendChild(
    el(
      'details',
      { class: 'table-details' },
      el('summary', { text: 'Ver tabela de tempos por etapa' }),
      el(
        'table',
        { class: 'data-table' },
        el('thead', null, el('tr', null, el('th', { text: 'Etapa' }), el('th', { text: 'Tempo' }))),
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

const PERIODS = [7, 30, 90];

const roundPct = (v) => (typeof v === 'number' ? Math.round(v) : v);

const tasksText = (n) => (n ? `${n} ${n === 1 ? 'tarefa' : 'tarefas'}` : '');

// A percentage of one task is not a trend: the sample goes next to it.
const sampleText = (pct, sample) =>
  (sample ? `${Math.round((pct * sample) / 100)} de ${tasksText(sample)}` : '');

function renderFilters(state, actions, days) {
  const repos = (state.projects?.data?.projects || []).map((p) => p.repo);
  const repo = state.metrics.repo || '';
  const select = repos.length > 1
    ? el(
        'select',
        {
          id: 'metrics-repo',
          class: 'select-input',
          dataset: { focusKey: 'metrics-repo' },
          onChange: (ev) => actions.setMetricsFilter({ repo: ev.target.value }),
        },
        el('option', { value: '', text: 'Todos os projetos' }),
        ...repos.map((r) => el('option', { value: r, text: r })),
      )
    : null;
  if (select) select.value = repo;
  return el(
    'div',
    { class: 'metrics-filters' },
    el(
      'div',
      { class: 'filter-segmented', role: 'group', 'aria-label': 'Período' },
      ...PERIODS.map((n) =>
        el('button', {
          type: 'button',
          class: 'seg-btn',
          'aria-pressed': String(days === n),
          dataset: { focusKey: `metrics-days-${n}` },
          text: `${n} dias`,
          onClick: () => actions.setMetricsFilter({ days: n }),
        })),
    ),
    select
      ? el('div', { class: 'filter-group' }, el('label', { for: 'metrics-repo', text: 'Projeto' }), select)
      : null,
  );
}

function table(caption, headers, rows) {
  return el(
    'div',
    { class: 'table-scroll', tabindex: '0', role: 'region', 'aria-label': caption },
    el(
      'table',
      { class: 'data-table' },
      el('caption', { class: 'sr-only', text: caption }),
      el('thead', null, el('tr', null, ...headers.map((h) => el('th', { scope: 'col', text: h })))),
      el('tbody', null, ...rows.map((cells) => el('tr', null, ...cells.map((c) => el('td', { text: c }))))),
    ),
  );
}

function renderTasks(tasks, actions) {
  if (!Array.isArray(tasks) || tasks.length === 0) return null;
  const list = el('ul', { class: 'task-times' });
  for (const t of tasks) {
    const numbers = [
      t.lead_time_hours != null ? `Entrega ${formatSpan(t.lead_time_hours)}` : stageLabel(t.stage),
      `Agentes ${formatSpan(t.agent_hours)}`,
      t.owner_wait_hours != null ? `Você ${formatSpan(t.owner_wait_hours)}` : '',
      t.tokens ? `${formatTokens(t.tokens.total)} tokens` : '',
      t.corrections?.total ? `${t.corrections.total} ${t.corrections.total === 1 ? 'correção' : 'correções'}` : '',
    ].filter(Boolean);
    list.appendChild(
      el(
        'li',
        null,
        el('a', {
          href: `#item/${t.repo}/${t.number}`,
          class: 'task-link',
          text: `#${t.number} ${t.title}`,
          onClick: (ev) => {
            ev.preventDefault();
            actions.openItem(t.repo, t.number);
          },
        }),
        el('span', { class: 'muted-text', text: numbers.join(' · ') }),
        timeBar(t.breakdown),
      ),
    );
  }
  return el(
    'section',
    { class: 'card', 'aria-labelledby': 'tasks-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'tasks-heading', class: 'section-title', text: 'Tarefas recentes' }),
      el('span', { class: 'muted-text', text: 'Do início ao merge' }),
    ),
    timeLegend(),
    list,
    el(
      'details',
      { class: 'table-details' },
      el('summary', { text: 'Ver tabela das tarefas' }),
      table(
        'Tempos por tarefa',
        ['Tarefa', 'Entrega', 'Onde o tempo foi'],
        tasks.map((t) => [
          `${t.repo} #${t.number}`,
          formatSpan(t.lead_time_hours),
          t.breakdown ? describeTime(t.breakdown) : NO_DATA,
        ]),
      ),
    ),
  );
}

function renderUsage(usage) {
  if (!usage.runs && !usage.daily?.length) return null;
  const card = el(
    'section',
    { class: 'card', 'aria-labelledby': 'usage-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'usage-heading', class: 'section-title', text: 'Tokens por agente' }),
      el('span', {
        class: 'muted-text',
        text: usage.runs
          ? `${formatTokens(usage.total)} no período${usage.cached_pct != null ? `, ${Math.round(usage.cached_pct)}% da entrada em cache` : ''}`
          : 'Nenhuma execução no período',
      }),
    ),
  );
  const agents = usage.by_agent || [];
  const name = (a) => [a.cli, a.model || a.provider].filter(Boolean).join(' · ') || NO_DATA;
  const max = Math.max(1, ...agents.map((a) => a.total));
  for (const a of agents) {
    card.appendChild(
      el(
        'div',
        { class: 'meter-row agent-usage-row' },
        el('span', { text: name(a) }),
        el('progress', { class: 'meter-bar', value: a.total, max, 'aria-label': `${name(a)}: ${formatTokens(a.total)} tokens` }),
        el('span', { class: 'meter-val', text: formatTokens(a.total) }),
      ),
    );
  }
  const today = usage.daily?.[usage.daily.length - 1];
  const limits = usage.daily_limits || {};
  const limit = (label, used, max) =>
    el(
      'div',
      { class: 'meter-row agent-usage-row' },
      el('span', { text: label }),
      el('progress', { class: 'meter-bar', value: Math.min(used, max), max, 'aria-label': `${label}: ${formatTokens(used)} de ${formatTokens(max)}` }),
      el('span', { class: 'meter-val', text: `${formatTokens(used)} de ${formatTokens(max)}` }),
    );
  if (today && limits.tokens) {
    card.appendChild(el('h3', { class: 'usage-subtitle', text: 'Limite diário da fábrica (hoje, UTC)' }));
    card.appendChild(limit('Tokens', today.tokens, limits.tokens));
    if (limits.runs) card.appendChild(limit('Execuções', today.runs, limits.runs));
  }
  const cells = (g) => [
    formatInt(g.runs),
    formatInt(g.failed),
    formatSpan(g.hours),
    formatTokens(g.total),
    g.cached_pct != null ? formatPercent(Math.round(g.cached_pct)) : NO_DATA,
  ];
  const headers = ['Execuções', 'Falhas', 'Tempo', 'Tokens', 'Em cache'];
  card.appendChild(
    el(
      'details',
      { class: 'table-details' },
      el('summary', { text: 'Ver tabela de uso' }),
      table('Uso por agente', ['Agente', ...headers], agents.map((a) => [name(a), ...cells(a)])),
      table('Uso por papel', ['Papel', ...headers], (usage.by_role || []).map((r) => [roleLabel(r.role), ...cells(r)])),
      table('Uso por dia', ['Dia (UTC)', 'Execuções', 'Tokens'], (usage.daily || [])
        .filter((d) => d.runs || d.tokens)
        .map((d) => [d.date.split('-').reverse().join('/'), formatInt(d.runs), formatTokens(d.tokens)])),
    ),
  );
  return card;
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
