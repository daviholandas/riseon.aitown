// Plan graph, Lead decisions and the owner conversation of a task (docs/v2/orchestration.md).
// All text comes from plans, agents and repositories: render it as text nodes, never as HTML.

import { icon } from '../icons.js';
import { CLI_LABELS, NO_DATA, formatDateTime, formatInt, sanitizeSingleLine, sanitizeText } from '../format.js';
import { el, externalLink } from '../ui.js';

export const PART_STATE_META = {
  waiting: { label: 'Aguardando', icon: 'clock', tone: '' },
  queued: { label: 'Na fila', icon: 'pause', tone: '' },
  running: { label: 'Em execução', icon: 'play', tone: 'chip-accent' },
  delivered: { label: 'Entregue', icon: 'up', tone: 'chip-accent' },
  returned: { label: 'Devolvida', icon: 'back', tone: 'chip-warn' },
  accepted: { label: 'Aceita', icon: 'ok', tone: 'chip-good' },
  joining: { label: 'Unindo', icon: 'swap', tone: 'chip-warn' },
  joined: { label: 'Unida', icon: 'merge', tone: 'chip-good' },
  failed: { label: 'Falhou', icon: 'no', tone: 'chip-crit' },
  cancelled: { label: 'Cancelada', icon: 'close', tone: '' },
};

export const MESSAGE_STATE_LABELS = {
  sent: 'enviada',
  delivered: 'recebida',
  next_run: 'vai na próxima execução',
  not_delivered: 'não entregue',
};

const MESSAGE_STATE_META = {
  sent: { label: MESSAGE_STATE_LABELS.sent, icon: 'message', tone: '' },
  delivered: { label: MESSAGE_STATE_LABELS.delivered, icon: 'ok', tone: 'chip-good' },
  next_run: { label: MESSAGE_STATE_LABELS.next_run, icon: 'clock', tone: 'chip-warn' },
  not_delivered: { label: MESSAGE_STATE_LABELS.not_delivered, icon: 'no', tone: 'chip-crit' },
};

export const MESSAGE_MODE_LABELS = {
  guide: 'Orientar',
  pause: 'Pausar e ajustar',
  adjust: 'Pedir ajuste',
};

export const MESSAGE_MODE_HELP = {
  guide: 'Envia a orientação ao agente em execução; se não houver, fica para a próxima execução.',
  pause: 'Para a execução atual, guarda o trabalho e recomeça com a sua instrução.',
  adjust: 'Depois da entrega, devolve o item ao Engineer com o seu pedido, na mesma branch e PR.',
};

const MESSAGE_FROM_LABELS = {
  owner: 'Você',
  lead: 'Lead',
  agent: 'Agente',
  factory: 'Factory',
};

function safeToken(value, fallback = 'x') {
  const out = String(value == null ? '' : value).replace(/[^a-zA-Z0-9_-]/g, '_');
  return out || fallback;
}

export function agentLabel(agent) {
  if (!agent || typeof agent !== 'object') return 'Agente da ordem configurada';
  const cli = agent.cli ? CLI_LABELS[agent.cli] || sanitizeSingleLine(agent.cli) : '';
  const model = [agent.provider, agent.model].filter(Boolean).map((v) => sanitizeSingleLine(v)).join(' / ');
  if (cli && model) return `${cli} · ${model}`;
  return cli || model || 'Agente da ordem configurada';
}

export function partStateMeta(part) {
  const state = part && part.state ? String(part.state) : '';
  const found = PART_STATE_META[state];
  if (found) return found;
  return { label: state ? sanitizeSingleLine(state) : NO_DATA, icon: 'info', tone: '' };
}

function partStateChip(part) {
  const meta = partStateMeta(part);
  const state = part && part.state ? safeToken(part.state) : 'unknown';
  return el(
    'span',
    { class: `chip part-state-chip part-state-${state} ${meta.tone}`.trim() },
    icon(meta.icon, 'icon icon-xs'),
    el('span', { text: meta.label }),
  );
}

function partNameById(parts, id) {
  const part = (parts || []).find((p) => p && p.id === id);
  return part && part.title ? sanitizeSingleLine(part.title) : sanitizeSingleLine(id || NO_DATA);
}

export function waitReasonLabel(raw) {
  const text = sanitizeSingleLine(raw || '');
  if (!text) return '';
  if (text === 'no_room') return 'Sem memória livre no servidor agora';
  if (text === '429') return 'Limite de uso do provedor; tenta de novo depois';
  if (text === 'quota') return 'Cota do provedor esgotada';
  if (text === 'no_agent') return 'Nenhum agente disponível agora';
  return text;
}

export function partWaitLines(part, item, plan) {
  const parts = plan && Array.isArray(plan.parts) ? plan.parts : [];
  const deps = Array.isArray(part && part.depends_on) ? part.depends_on.filter(Boolean) : [];
  const waiting = part && (part.state === 'waiting' || part.state === 'queued');
  const reason = waitReasonLabel(part && part.wait_reason);
  const lines = [];
  if (deps.length > 0 && waiting) {
    lines.push(`Aguarda: ${deps.map((id) => partNameById(parts, id)).join(', ')}`);
  } else if (part && part.state === 'waiting') {
    if (item && item.owner_action === 'approve_spec') lines.push('Aguarda a aprovação do plano');
    else if (reason) lines.push(`Aguarda: ${reason}`);
  }
  if (part && part.state === 'queued' && reason && !lines.some((line) => line.includes(reason))) {
    lines.push(`Na fila: ${reason}`);
  } else if (reason && !waiting) {
    lines.push(reason);
  }
  return lines;
}

export function layoutPlanParts(parts) {
  const list = Array.isArray(parts) ? parts.filter((p) => p && typeof p === 'object') : [];
  const byId = new Map(list.map((p) => [p.id, p]));
  const levels = new Map();
  const visiting = new Set();
  const levelOf = (id) => {
    if (levels.has(id)) return levels.get(id);
    if (visiting.has(id)) return 0;
    const part = byId.get(id);
    if (!part) return 0;
    visiting.add(id);
    let max = 0;
    for (const dep of Array.isArray(part.depends_on) ? part.depends_on : []) {
      if (!byId.has(dep)) continue;
      max = Math.max(max, levelOf(dep) + 1);
    }
    visiting.delete(id);
    levels.set(id, max);
    return max;
  };
  for (const part of list) levelOf(part.id);
  const maxLevel = list.reduce((max, part) => Math.max(max, levels.get(part.id) || 0), 0);
  const columns = Array.from({ length: maxLevel + 1 }, () => []);
  for (const part of list) columns[levels.get(part.id) || 0].push(part);
  return columns;
}

export function orderPlanParts(parts) {
  return layoutPlanParts(parts).flat();
}

export function sumPartBudgets(parts) {
  return (Array.isArray(parts) ? parts : []).reduce((sum, part) => {
    const value = Number(part && part.token_budget);
    return sum + (Number.isFinite(value) && value > 0 ? value : 0);
  }, 0);
}

function renderWarnings(warnings) {
  const list = (Array.isArray(warnings) ? warnings : []).map((w) => sanitizeText(w)).filter(Boolean);
  if (list.length === 0) return null;
  return el(
    'div',
    { class: 'inline-note inline-note-warn plan-warnings', role: 'note' },
    icon('alert', 'icon icon-sm'),
    el(
      'div',
      { class: 'plan-warnings-body' },
      el('strong', { text: 'Avisos do plano' }),
      el('ul', { class: 'plan-warnings-list' }, ...list.map((text) => el('li', { text }))),
    ),
  );
}

function renderApprovalSummary({ parts, warnings }) {
  const ordered = orderPlanParts(parts);
  const total = sumPartBudgets(parts);
  return el(
    'div',
    { class: 'plan-approval', 'aria-labelledby': 'plan-approval-heading' },
    el(
      'div',
      { class: 'plan-approval-head' },
      icon('info', 'icon icon-sm'),
      el('h3', { id: 'plan-approval-heading', text: 'Plano para aprovar' }),
    ),
    el('p', {
      class: 'muted-text',
      text: 'Confira a ordem das partes, quem faz cada uma e o custo total antes de aprovar.',
    }),
    el(
      'ol',
      { class: 'plan-approval-order' },
      ...ordered.map((part) => {
        const waits = partWaitLines(part, {}, { parts });
        return el(
          'li',
          { class: 'plan-approval-item' },
          el('strong', { class: 'plan-approval-title', text: sanitizeSingleLine(part.title || part.id || NO_DATA) }),
          el(
            'div',
            { class: 'plan-approval-facts' },
            el('span', { text: `Agente: ${agentLabel(part.agent)}` }),
            el('span', { text: `Orçamento: ${formatInt(part.token_budget)} tokens` }),
            waits.length > 0 ? el('span', { text: waits.join(' · ') }) : null,
          ),
        );
      }),
    ),
    el('p', { class: 'plan-approval-total' }, el('strong', { text: `Orçamento total das partes: ${formatInt(total)} tokens` })),
    renderWarnings(warnings),
  );
}

function renderPartNode({ item, plan, part, selected, actions }) {
  const waits = partWaitLines(part, item, plan);
  const meta = partStateMeta(part);
  const partId = String(part.id || '');
  return el(
    'button',
    {
      type: 'button',
      class: `part-node part-node-${safeToken(part.state, 'unknown')}${selected ? ' is-selected' : ''}`,
      'aria-pressed': String(Boolean(selected)),
      dataset: { focusKey: `part-node:${partId}`, partId },
      onClick: () => {
        if (actions.selectPart) actions.selectPart(partId);
      },
    },
    el(
      'span',
      { class: 'part-node-head' },
      el('span', { class: 'part-node-title', text: sanitizeSingleLine(part.title || part.id || NO_DATA) }),
      partStateChip(part),
    ),
    el('span', { class: 'part-node-agent', text: agentLabel(part.agent) }),
    waits.length > 0 ? el('span', { class: 'part-node-waits', text: waits.join(' · ') }) : null,
    part.state === 'running' || meta.label === 'Em execução'
      ? el('span', { class: 'part-node-live', 'aria-hidden': 'true' }, el('span', { class: 'status-dot status-dot-live live-pulse' }))
      : null,
  );
}

function renderPartGraph({ item, plan, parts, selectedId, actions }) {
  const columns = layoutPlanParts(parts);
  const graph = el('div', { class: 'plan-graph', role: 'group', 'aria-label': 'Partes da tarefa e dependências' });
  columns.forEach((column, idx) => {
    if (idx > 0) {
      graph.appendChild(el('span', { class: 'plan-arrow', 'aria-hidden': 'true', text: '→' }));
    }
    const level = el('div', {
      class: 'plan-level',
      role: 'group',
      'aria-label': `Etapa ${idx + 1} de ${columns.length}`,
    });
    for (const part of column) {
      level.appendChild(
        renderPartNode({
          item,
          plan,
          part,
          selected: part.id === selectedId,
          actions,
        }),
      );
    }
    graph.appendChild(level);
  });
  return graph;
}

function sortedMessages(messages) {
  return (Array.isArray(messages) ? messages : [])
    .filter((m) => m && typeof m === 'object')
    .slice()
    .sort((a, b) => {
      const ta = Date.parse(a.at || '') || 0;
      const tb = Date.parse(b.at || '') || 0;
      return ta - tb;
    });
}

function messageFromLabel(from) {
  if (MESSAGE_FROM_LABELS[from]) return MESSAGE_FROM_LABELS[from];
  return from ? sanitizeSingleLine(from) : NO_DATA;
}

function messageToLabel(to, plan) {
  if (to === 'engineer') return 'Engineer';
  if (to === 'lead') return 'Lead';
  if (to === 'owner') return 'Você';
  if (!to) return NO_DATA;
  return partNameById(plan && plan.parts, to);
}

function messageStateMeta(state) {
  const found = MESSAGE_STATE_META[state];
  if (found) return found;
  return { label: state ? sanitizeSingleLine(state) : NO_DATA, icon: 'info', tone: '' };
}

function renderMessageItem(message, plan) {
  const meta = messageStateMeta(message.state);
  const modeLabel = MESSAGE_MODE_LABELS[message.mode];
  const fromClass = safeToken(message.from, 'unknown');
  return el(
    'li',
    { class: `message-item message-from-${fromClass}`, dataset: { messageId: String(message.id || '') } },
    el(
      'div',
      { class: 'message-head' },
      el('strong', { class: 'message-author', text: messageFromLabel(message.from) }),
      el('span', { class: 'message-route muted-text', text: `para ${messageToLabel(message.to, plan)}` }),
      modeLabel ? el('span', { class: 'badge message-mode', text: modeLabel }) : null,
      el('time', {
        class: 'message-time muted-text',
        dateTime: message.at || '',
        text: formatDateTime(message.at),
      }),
      el(
        'span',
        { class: `chip message-state message-state-${safeToken(message.state, 'unknown')} ${meta.tone}`.trim() },
        icon(meta.icon, 'icon icon-xs'),
        el('span', { text: meta.label }),
      ),
    ),
    el('p', { class: 'message-text', text: sanitizeText(message.text || '') }),
  );
}

function renderMessageList({ messages, plan, emptyText }) {
  const list = sortedMessages(messages);
  if (list.length === 0) return el('p', { class: 'muted-text', text: emptyText });
  return el('ol', { class: 'message-list' }, ...list.map((message) => renderMessageItem(message, plan)));
}

function partMessages(messages, part) {
  const runIds = new Set((Array.isArray(part.runs) ? part.runs : []).map((r) => r && r.id).filter(Boolean));
  return sortedMessages(messages).filter(
    (message) => message.to === part.id || (message.run_id && runIds.has(message.run_id)),
  );
}

function renderPartDetail({ item, plan, part, parts, messages, renderPartRun }) {
  const waits = partWaitLines(part, item, plan);
  const runs = Array.isArray(part.runs) ? part.runs : [];
  const files = Array.isArray(part.files) ? part.files.filter((f) => typeof f === 'string' && f) : [];
  const acceptance = Array.isArray(part.acceptance) ? part.acceptance.filter((a) => typeof a === 'string' && a) : [];
  const budget = Number(part.token_budget);
  const spent = Number(part.tokens);
  const hasBudget = Number.isFinite(budget) && budget > 0;
  const progressValue = Number.isFinite(spent) && spent >= 0 ? Math.min(spent, hasBudget ? budget : spent) : 0;
  const partName = part.title || part.id || NO_DATA;
  const msgs = partMessages(messages, part);

  const facts = el(
    'dl',
    { class: 'part-facts' },
    el('dt', { text: 'Agente' }),
    el('dd', { text: agentLabel(part.agent) }),
    el('dt', { text: 'Tokens' }),
    el(
      'dd',
      { class: 'part-tokens' },
      el('span', {
        text: `${formatInt(Number.isFinite(spent) && spent >= 0 ? spent : null)} de ${formatInt(Number.isFinite(budget) && budget >= 0 ? budget : null)} tokens`,
      }),
      hasBudget
        ? el('progress', {
            class: `meter-bar part-budget-meter${spent > budget ? ' meter-crit' : ''}`.trim(),
            max: String(budget),
            value: String(progressValue),
            'aria-label': `Orçamento da parte ${partName}`,
          })
        : null,
      part.returns > 0
        ? el('span', { class: 'muted-text', text: `${part.returns} ${part.returns === 1 ? 'devolução' : 'devoluções'}` })
        : null,
    ),
  );
  if (waits.length > 0) {
    facts.appendChild(el('dt', { text: 'Aguardando' }));
    facts.appendChild(el('dd', { text: waits.join(' · ') }));
  }
  if (part.updated_at) {
    facts.appendChild(el('dt', { text: 'Atualizada em' }));
    facts.appendChild(el('dd', { text: formatDateTime(part.updated_at) }));
  }

  const branchUrl = externalLink(part.branch_url, 'Abrir branch no GitHub');
  const branchMissing = !part.branch_url || part.branch_url === '' ? el('span', { class: 'muted-text', text: 'A branch ainda não foi criada.' }) : null;

  return el(
    'div',
    { class: 'part-detail', 'aria-labelledby': 'part-detail-heading' },
    el(
      'div',
      { class: 'part-detail-head' },
      el(
        'div',
        { class: 'part-detail-title-row' },
        el('h3', { id: 'part-detail-heading', class: 'part-detail-title', text: sanitizeSingleLine(partName) }),
        partStateChip(part),
      ),
      branchMissing || branchUrl,
    ),
    facts,
    el(
      'div',
      { class: 'part-block' },
      el('h4', { class: 'part-block-title', text: 'Tarefa' }),
      el('p', { class: 'part-text', text: sanitizeText(part.task || '') || NO_DATA }),
    ),
    el(
      'div',
      { class: 'part-block' },
      el('h4', { class: 'part-block-title', text: 'Arquivos' }),
      files.length > 0
        ? el('ul', { class: 'part-list part-files' }, ...files.map((file) => el('li', null, el('code', { text: sanitizeSingleLine(file) }))))
        : el('p', { class: 'muted-text', text: 'Nenhum arquivo informado.' }),
    ),
    el(
      'div',
      { class: 'part-block' },
      el('h4', { class: 'part-block-title', text: 'Critérios de aceite' }),
      acceptance.length > 0
        ? el('ul', { class: 'part-list' }, ...acceptance.map((line) => el('li', { text: sanitizeText(line) })))
        : el('p', { class: 'muted-text', text: 'Nenhum critério de aceite informado.' }),
    ),
    el(
      'div',
      { class: 'part-block' },
      el('h4', { class: 'part-block-title', text: 'Última decisão do Lead' }),
      el('p', {
        class: part.decision ? 'part-decision' : 'muted-text',
        text: part.decision ? sanitizeText(part.decision) : 'Nenhuma decisão do Lead ainda.',
      }),
    ),
    el(
      'div',
      { class: 'part-block' },
      el(
        'h4',
        { class: 'part-block-title' },
        `Execuções da parte (${runs.length})`,
      ),
      runs.length > 0
        ? el(
            'div',
            { class: 'run-list part-runs' },
            ...runs.map((run) =>
              renderPartRun
                ? renderPartRun(run, part)
                : el('article', { class: 'run-card' }, el('p', { class: 'muted-text', text: 'Execução indisponível.' })),
            ),
          )
        : el('p', { class: 'muted-text', text: 'Nenhuma execução registrada para esta parte.' }),
    ),
    el(
      'div',
      { class: 'part-block' },
      el('h4', { class: 'part-block-title', text: `Mensagens da parte (${msgs.length})` }),
      renderMessageList({ messages: msgs, plan, emptyText: 'Nenhuma mensagem para esta parte.' }),
    ),
  );
}

export function renderPlanSection({ item, plan, state, actions, ui, renderPartRun }) {
  if (!plan || typeof plan !== 'object') return null;
  const parts = Array.isArray(plan.parts) ? plan.parts.filter((p) => p && typeof p === 'object') : [];
  const warnings = Array.isArray(plan.warnings) ? plan.warnings : [];
  const contract = typeof plan.contract === 'string' ? plan.contract.trim() : '';
  if (parts.length === 0 && warnings.length === 0 && !contract) return null;

  const awaitingApproval = Boolean(item && item.owner_action === 'approve_spec');
  const section = el(
    'section',
    { class: 'card plan-section', 'aria-labelledby': 'plan-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'plan-heading', class: 'section-title', text: 'Plano da tarefa' }),
      el('span', {
        class: 'muted-text',
        text: `${parts.length} ${parts.length === 1 ? 'parte' : 'partes'} · ${formatInt(sumPartBudgets(parts))} tokens`,
      }),
    ),
  );

  if (awaitingApproval && parts.length > 0) {
    section.appendChild(renderApprovalSummary({ parts, warnings }));
  } else {
    const warningNode = renderWarnings(warnings);
    if (warningNode) section.appendChild(warningNode);
  }

  if (parts.length >= 2) {
    let selectedId = ui.selectedPart;
    if (!parts.some((p) => p.id === selectedId)) {
      selectedId = parts[0].id;
      ui.selectedPart = selectedId;
    }
    section.appendChild(renderPartGraph({ item, plan, parts, selectedId, actions }));
    const selected = parts.find((p) => p.id === selectedId) || parts[0];
    section.appendChild(
      renderPartDetail({
        item,
        plan,
        part: selected,
        parts,
        messages: Array.isArray(item.messages) ? item.messages : [],
        renderPartRun,
      }),
    );
  } else if (parts.length === 1) {
    section.appendChild(
      el(
        'div',
        { class: 'plan-single' },
        renderPartDetail({
          item,
          plan,
          part: parts[0],
          parts,
          messages: Array.isArray(item.messages) ? item.messages : [],
          renderPartRun,
        }),
      ),
    );
  }

  if (contract) {
    section.appendChild(
      el(
        'details',
        { class: 'plan-contract' },
        el('summary', { class: 'plan-contract-summary', text: 'Contrato entre as partes' }),
        el('p', { class: 'part-text plan-contract-text', text: sanitizeText(contract) }),
      ),
    );
  }
  return section;
}

export function leadActionText(action, plan) {
  const parts = plan && Array.isArray(plan.parts) ? plan.parts : [];
  const part = action && action.part ? partNameById(parts, action.part) : '';
  const newNames = (Array.isArray(action && action.parts) ? action.parts : [])
    .map((p) => p && (p.title || p.id))
    .filter(Boolean)
    .map((v) => sanitizeSingleLine(v));
  switch (action && action.action) {
    case 'accept':
      return `Aceitar ${part || 'a parte'}`;
    case 'return':
      return `Devolver ${part || 'a parte'} para ajustes`;
    case 'split':
      return `Dividir ${part || 'a parte'} em ${newNames.join(', ') || 'novas partes'}`;
    case 'add':
      return `Adicionar ${newNames.length === 1 ? 'parte' : 'partes'}: ${newNames.join(', ') || NO_DATA}`;
    case 'assign':
      return `Atribuir ${part || 'a parte'} a ${agentLabel(action.agent)}`;
    case 'message':
      return `Enviar mensagem para ${part || 'a parte'}`;
    case 'stop':
      return `Parar ${part || 'a parte'}`;
    case 'cancel':
      return `Cancelar ${part || 'a parte'}`;
    case 'ask_owner':
      return 'Perguntar ao dono';
    case 'replan':
      return 'Refazer o plano';
    default:
      return sanitizeSingleLine((action && action.action) || 'Ação do Lead');
  }
}

function leadSourceLabel(source) {
  if (source === 'turn') return 'Turno do Lead';
  if (source === 'coordinator') return 'Coordenador';
  return source ? sanitizeSingleLine(source) : 'Lead';
}

export function renderLeadTurnsSection({ plan }) {
  const turns = plan && Array.isArray(plan.lead_turns) ? plan.lead_turns.filter((t) => t && typeof t === 'object') : [];
  if (turns.length === 0) return null;
  const section = el(
    'section',
    { class: 'card lead-turns-card', 'aria-labelledby': 'lead-turns-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'lead-turns-heading', class: 'section-title', text: 'Decisões do Lead' }),
      el('span', { class: 'muted-text', text: `${turns.length} ${turns.length === 1 ? 'decisão' : 'decisões'}` }),
    ),
  );
  const list = el('ol', { class: 'lead-turns' });
  const ordered = turns.slice().sort((a, b) => {
    const ta = Date.parse(a.at || '') || 0;
    const tb = Date.parse(b.at || '') || 0;
    return ta - tb;
  });
  for (const turn of ordered) {
    const actions = Array.isArray(turn.actions) ? turn.actions.filter((a) => a && typeof a === 'object') : [];
    const item = el(
      'li',
      { class: 'lead-turn' },
      el(
        'div',
        { class: 'lead-turn-head' },
        el('time', { class: 'lead-turn-time muted-text', dateTime: turn.at || '', text: formatDateTime(turn.at) }),
        el('span', { class: 'badge lead-turn-source', text: leadSourceLabel(turn.source) }),
      ),
      turn.summary ? el('p', { class: 'lead-turn-summary', text: sanitizeText(turn.summary) }) : null,
    );
    if (actions.length > 0) {
      const actionList = el('ul', { class: 'lead-action-list' });
      for (const action of actions) {
        const refused = Boolean(action.refused && String(action.refused).trim());
        const actionItem = el(
          'li',
          { class: `lead-action${refused ? ' lead-action-refused' : ''}` },
          el('div', { class: 'lead-action-head' }, el('strong', { text: leadActionText(action, plan) })),
        );
        if (action.text && String(action.text).trim()) {
          actionItem.appendChild(el('p', { class: 'lead-action-text', text: sanitizeText(action.text) }));
        }
        if (refused) {
          actionItem.appendChild(
            el(
              'p',
              { class: 'lead-action-refusal' },
              icon('alert', 'icon icon-xs'),
              el('span', { text: `Recusada: ${sanitizeText(action.refused)}` }),
            ),
          );
        }
        actionList.appendChild(actionItem);
      }
      item.appendChild(actionList);
    }
    list.appendChild(item);
  }
  section.appendChild(list);
  return section;
}

function isActiveRun(run) {
  return Boolean(run && (run.state === 'running' || run.state === 'queued'));
}

function targetIsRunning(item, to, plan) {
  const parts = plan && Array.isArray(plan.parts) ? plan.parts : [];
  if (to === 'lead') {
    const runs = [item && item.run, ...(Array.isArray(item && item.runs) ? item.runs : [])].filter(Boolean);
    return runs.some((run) => run.role === 'lead' && run.state === 'running');
  }
  if (to === 'engineer') {
    const runs = [item && item.run, ...(Array.isArray(item && item.runs) ? item.runs : [])].filter(Boolean);
    return runs.some((run) => run.role === 'engineer' && run.state === 'running');
  }
  const part = parts.find((p) => p && p.id === to);
  if (!part) return false;
  if (part.state === 'running') return true;
  return (Array.isArray(part.runs) ? part.runs : []).some((run) => run && run.state === 'running');
}

export function hasDelivery(item, plan) {
  if (!item) return false;
  if (item.pr || item.merged) return true;
  if (['review', 'pull-request', 'staging', 'done'].includes(item.stage)) return true;
  const parts = plan && Array.isArray(plan.parts) ? plan.parts : [];
  if (parts.some((p) => p && ['delivered', 'accepted', 'joining', 'joined'].includes(p.state))) return true;
  const runs = [item.run, ...(Array.isArray(item.runs) ? item.runs : [])].filter(Boolean);
  return runs.some((run) => run.role === 'engineer' && run.state === 'succeeded');
}

export function availableMessageReceivers(item, plan) {
  const parts = plan && Array.isArray(plan.parts) ? plan.parts.filter((p) => p && typeof p === 'object') : [];
  const openParts = parts.filter((p) => p.state !== 'joined' && p.state !== 'cancelled');
  const receivers = openParts.map((part) => ({
    value: String(part.id || ''),
    label: `Parte: ${sanitizeSingleLine(part.title || part.id || NO_DATA)}`,
    kind: 'part',
  }));
  if (parts.length === 0 || openParts.length === 0) {
    receivers.push({ value: 'engineer', label: 'Engineer', kind: 'engineer' });
  }
  receivers.push({ value: 'lead', label: 'Lead', kind: 'lead' });
  return receivers.filter((r) => r.value);
}

export function availableMessageModes(item, to, plan) {
  const modes = ['guide'];
  if (targetIsRunning(item, to, plan)) modes.push('pause');
  if (hasDelivery(item, plan)) modes.push('adjust');
  return modes;
}

function renderComposer({ item, plan, state, actions, ui }) {
  const draft = ui.messageDraft || (ui.messageDraft = {});
  if (typeof draft.text !== 'string') draft.text = '';
  if (!draft.to) draft.to = '';
  if (!draft.mode) draft.mode = 'guide';
  draft.changesScope = Boolean(draft.changesScope);
  draft.sending = Boolean(draft.sending);

  const receivers = availableMessageReceivers(item, plan);
  if (receivers.length === 0) return null;
  if (!receivers.some((r) => r.value === draft.to)) draft.to = receivers[0].value;
  const modes = availableMessageModes(item, draft.to, plan);
  if (!modes.includes(draft.mode)) draft.mode = modes[0];

  const submit = (event) => {
    event.preventDefault();
    if (!actions.sendMessage || draft.sending) return;
    actions.sendMessage(item, {
      to: draft.to,
      mode: draft.mode,
      text: draft.text,
      changesScope: draft.changesScope,
    });
  };

  const countEl = el('span', { class: 'muted-text composer-count', text: `${draft.text.length} / 4000` });
  let submitButton = null;
  const textarea = el('textarea', {
    id: 'conversation-message-text',
    class: 'composer-text',
    rows: '4',
    maxlength: '4000',
    required: true,
    placeholder: 'Escreva a mensagem para quem vai receber…',
    disabled: draft.sending,
    dataset: { focusKey: 'message-text' },
    onInput: (event) => {
      draft.text = event.target.value;
      countEl.textContent = `${event.target.value.length} / 4000`;
      if (submitButton) submitButton.disabled = draft.sending || !event.target.value.trim();
    },
  });
  textarea.value = draft.text;

  const scopeCheckbox = el('input', {
    type: 'checkbox',
    id: 'conversation-changes-scope',
    checked: draft.changesScope,
    disabled: draft.sending,
    dataset: { focusKey: 'message-changes-scope' },
    onChange: (event) => {
      draft.changesScope = Boolean(event.target.checked);
      if (actions.notifyUserAction) actions.notifyUserAction();
    },
  });

  const form = el(
    'form',
    { class: 'conversation-composer', onSubmit: submit, 'aria-label': 'Escrever mensagem' },
    el('h3', { class: 'composer-title', text: 'Escrever mensagem' }),
    el(
      'fieldset',
      { class: 'composer-fieldset' },
      el('legend', { class: 'composer-legend', text: 'Quem recebe' }),
      el(
        'div',
        { class: 'composer-options' },
        ...receivers.map((receiver) => {
          const inputId = `message-to-${safeToken(receiver.value)}`;
          const radio = el('input', {
            type: 'radio',
            name: 'message-to',
            id: inputId,
            value: receiver.value,
            checked: draft.to === receiver.value,
            disabled: draft.sending,
            dataset: { focusKey: `message-to:${receiver.value}` },
            onChange: () => {
              if (draft.to === receiver.value) return;
              draft.to = receiver.value;
              if (actions.notifyUserAction) actions.notifyUserAction();
            },
          });
          return el(
            'label',
            { class: 'composer-option', for: inputId },
            radio,
            el('span', { text: receiver.label }),
          );
        }),
      ),
    ),
    el(
      'fieldset',
      { class: 'composer-fieldset' },
      el('legend', { class: 'composer-legend', text: 'Modo' }),
      el(
        'div',
        { class: 'composer-modes' },
        ...modes.map((mode) => {
          const inputId = `message-mode-${mode}`;
          const radio = el('input', {
            type: 'radio',
            name: 'message-mode',
            id: inputId,
            value: mode,
            checked: draft.mode === mode,
            disabled: draft.sending,
            dataset: { focusKey: `message-mode:${mode}` },
            onChange: () => {
              draft.mode = mode;
              if (actions.notifyUserAction) actions.notifyUserAction();
            },
          });
          return el(
            'label',
            { class: 'composer-option composer-mode-option', for: inputId },
            radio,
            el(
              'span',
              { class: 'composer-mode-text' },
              el('strong', { text: MESSAGE_MODE_LABELS[mode] }),
              el('span', { class: 'composer-mode-help', text: MESSAGE_MODE_HELP[mode] }),
            ),
          );
        }),
      ),
    ),
    el(
      'div',
      { class: 'composer-field' },
      el('label', { class: 'composer-label', for: 'conversation-message-text', text: 'Mensagem' }),
      textarea,
      countEl,
    ),
    el(
      'label',
      { class: 'composer-check', for: 'conversation-changes-scope' },
      scopeCheckbox,
      el('span', { text: 'Isto muda o escopo' }),
    ),
    draft.changesScope
      ? el(
          'p',
          { class: 'inline-note inline-note-warn composer-scope-warning', role: 'status' },
          icon('alert', 'icon icon-xs'),
          el('span', { text: 'Isto muda o escopo: o item volta para Refinamento e precisará de uma nova aprovação.' }),
        )
      : null,
    draft.error
      ? el(
          'div',
          { class: 'inline-note composer-error', role: 'alert' },
          icon('alert', 'icon icon-sm'),
          el('span', { class: 'composer-error-text', text: sanitizeText(draft.error) }),
          draft.pendingId
            ? el(
                'button',
                {
                  type: 'button',
                  class: 'btn btn-secondary btn-sm',
                  disabled: draft.sending,
                  dataset: { focusKey: 'message-retry' },
                  onClick: () => {
                    if (actions.sendMessage && draft.pendingPayload) {
                      actions.sendMessage(item, { ...draft.pendingPayload });
                    } else if (actions.sendMessage) {
                      actions.sendMessage(item, {
                        to: draft.to,
                        mode: draft.mode,
                        text: draft.text,
                        changesScope: draft.changesScope,
                      });
                    }
                  },
                },
                icon('refresh', 'icon icon-xs'),
                'Tentar novamente',
              )
            : null,
        )
      : null,
    el(
      'div',
      { class: 'composer-actions' },
      (() => {
        submitButton = el(
          'button',
          {
            type: 'submit',
            class: 'btn btn-primary btn-sm',
            disabled: draft.sending || !String(draft.text || '').trim(),
            dataset: { focusKey: 'message-send' },
          },
          icon('message', 'icon icon-xs'),
          draft.sending ? 'Enviando…' : 'Enviar',
        );
        return submitButton;
      })(),
    ),
  );
  return form;
}

export function renderConversationSection({ item, plan, messages, state, actions, runtimeEnabled, ui }) {
  const list = sortedMessages(messages);
  if (!runtimeEnabled && list.length === 0) return null;
  const section = el(
    'section',
    { class: 'card conversation-card', 'aria-labelledby': 'conversation-heading' },
    el(
      'div',
      { class: 'section-head' },
      el('h2', { id: 'conversation-heading', class: 'section-title', text: 'Conversa' }),
      el('span', {
        class: 'muted-text',
        text: `${list.length} ${list.length === 1 ? 'mensagem' : 'mensagens'}`,
      }),
    ),
  );
  section.appendChild(renderMessageList({ messages: list, plan, emptyText: 'Nenhuma mensagem ainda.' }));
  if (runtimeEnabled && item && !item.closed && !item.removed && actions.sendMessage) {
    const composer = renderComposer({ item, plan, state, actions, ui });
    if (composer) section.appendChild(composer);
  }
  return section;
}
