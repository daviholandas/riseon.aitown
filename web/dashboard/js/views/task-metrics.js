// "Métricas da tarefa" on the item page.

import {
  formatCorrections,
  formatInt,
  formatPercent,
  formatSpan,
  formatTokens,
  stageLabel,
} from '../format.js';
import { el } from '../ui.js';
import { timeBar, timeLegend } from './time-bar.js';

export function renderTaskMetrics(m) {
  if (!m || (!m.runs && !m.started_at)) return null;
  const leadTime = m.lead_time_hours != null ? formatSpan(m.lead_time_hours) : m.merged_at ? formatSpan(null) : 'ainda sem merge';
  const firstPass = m.first_pass_checks == null ? formatSpan(null) : m.first_pass_checks ? 'Sim' : 'Não';
  const cached = m.tokens?.cached_pct;
  const facts = [
    ['Entrega', leadTime],
    ['Tempo de agentes', formatSpan(m.agent_hours)],
    ['Esperando você', formatSpan(m.owner_wait_hours)],
    ['Tokens', m.tokens ? formatTokens(m.tokens.total) : formatSpan(null)],
    ['Em cache', cached == null ? formatSpan(null) : formatPercent(Math.round(cached))],
    ['Execuções', m.failed_runs ? `${formatInt(m.runs)} (${formatInt(m.failed_runs)} com falha)` : formatInt(m.runs)],
    ['Correções', formatCorrections(m.corrections)],
    ['Testes de primeira', firstPass],
  ];
  const stages = Array.isArray(m.stages) ? m.stages : [];
  const bar = timeBar(m.breakdown);
  return el(
    'section',
    { class: 'card task-metrics', 'aria-labelledby': 'task-metrics-heading' },
    el('h2', { id: 'task-metrics-heading', class: 'section-title', text: 'Métricas da tarefa' }),
    el(
      'dl',
      { class: 'fact-grid' },
      ...facts.map(([label, value]) => el('div', null, el('dt', { text: label }), el('dd', { text: value }))),
    ),
    bar ? el('div', { class: 'view-stack time-block' }, bar, timeLegend()) : null,
    stages.length
      ? el(
          'ul',
          { class: 'stage-times', 'aria-label': 'Tempo em cada etapa' },
          ...stages.map((s) =>
            el('li', null, el('span', { class: 'muted-text', text: stageLabel(s.stage) }),
              el('strong', { text: `${formatSpan(s.hours)}${s.entries > 1 ? ` · ${s.entries} vezes` : ''}` }))),
        )
      : null,
  );
}
