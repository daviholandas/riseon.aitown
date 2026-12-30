// Formatting, pt-BR labels, null-safe display ("sem dados"), and strict HTTPS URL validation.

export const NO_DATA = 'sem dados';

export const STAGES = [
  { id: 'backlog', label: 'Backlog' },
  { id: 'refining', label: 'Refinamento' },
  { id: 'ready', label: 'Pronto' },
  { id: 'in-progress', label: 'Em desenvolvimento' },
  { id: 'review', label: 'Code review' },
  { id: 'staging', label: 'Homologação' },
  { id: 'done', label: 'Concluído' },
];

export const STAGE_MAP = Object.fromEntries(STAGES.map((s) => [s.id, s.label]));

export const TYPES = [
  { id: 'feature', label: 'Feature' },
  { id: 'bug', label: 'Bug' },
  { id: 'improvement', label: 'Melhoria' },
  { id: 'tech-debt', label: 'Débito técnico' },
  { id: 'security', label: 'Segurança' },
];

export const TYPE_MAP = Object.fromEntries(TYPES.map((t) => [t.id, t.label]));

export const PRIORITIES = [
  { id: 'high', label: 'Alta' },
  { id: 'medium', label: 'Média' },
  { id: 'low', label: 'Baixa' },
];

export const PRIORITY_MAP = Object.fromEntries(PRIORITIES.map((p) => [p.id, p.label]));

export const OWNER_ACTION_LABELS = {
  approve_spec: 'Aprovar feature',
  unblock: 'Desbloquear',
  accept_history: 'Aceitar histórico',
  approve_production: 'Revisar PR de produção',
};

export const RUN_STATE_LABELS = {
  queued: 'Na fila',
  running: 'Em execução',
  succeeded: 'Concluída',
  failed: 'Falhou',
  stopped: 'Interrompida',
};

export const AGENT_STATE_LABELS = {
  idle: 'Disponível',
  running: 'Trabalhando',
  unavailable: 'Indisponível',
};

export const ROLE_LABELS = {
  lead: 'Lead',
  engineer: 'Engineer',
  reviewer: 'Reviewer',
  housekeeper: 'Housekeeper',
};

export const CHECK_LABELS = {
  passing: 'Testes passaram',
  failing: 'Testes falharam',
  pending: 'Testes pendentes',
};

export const REVIEW_LABELS = {
  approved: 'Revisão aprovada',
  changes_requested: 'Ajustes pedidos',
  pending: 'Revisão pendente',
};

export const EVENT_KIND_LABELS = {
  moved: 'Movido',
  run_started: 'Execução iniciada',
  run_finished: 'Execução encerrada',
  pr_opened: 'PR aberto',
  blocked: 'Bloqueado',
  comment: 'Comentário',
};

export function stageLabel(stage) {
  return STAGE_MAP[stage] || NO_DATA;
}

export function typeLabel(type) {
  if (type == null || type === '') return NO_DATA;
  return TYPE_MAP[type] || String(type);
}

export function priorityLabel(priority) {
  if (priority == null || priority === '') return NO_DATA;
  return PRIORITY_MAP[priority] || String(priority);
}

export function roleLabel(role) {
  if (role == null || role === '') return NO_DATA;
  return ROLE_LABELS[role] || String(role);
}

export function isRemoved(item) {
  return Boolean(item && item.removed === true);
}

// The dispatcher sends raw ids in event texts (stage, role, run state): render them in pt-BR.
export function eventText(ev) {
  const text = ev && typeof ev.text === 'string' ? ev.text.trim() : '';
  if (!text) return NO_DATA;
  if (ev.kind === 'moved' && STAGE_MAP[text]) return `Movido para ${STAGE_MAP[text]}.`;
  if (ev.kind === 'run_started' && ROLE_LABELS[text]) return `${ROLE_LABELS[text]} iniciou a execução.`;
  if (ev.kind === 'run_finished') {
    const [role, state] = text.split('·').map((part) => part.trim());
    if (ROLE_LABELS[role] && RUN_STATE_LABELS[state]) return `${ROLE_LABELS[role]}: ${RUN_STATE_LABELS[state]}.`;
  }
  return text;
}

export function formatNullable(val, formatter) {
  if (val === null || val === undefined || val === '') return NO_DATA;
  if (typeof val === 'number' && Number.isNaN(val)) return NO_DATA;
  return formatter ? formatter(val) : String(val);
}

export function formatPercent(val) {
  return formatNullable(val, (n) => `${Number(n).toLocaleString('pt-BR', { maximumFractionDigits: 1 })}%`);
}

export function formatHours(val) {
  return formatNullable(val, (n) => `${Number(n).toLocaleString('pt-BR', { maximumFractionDigits: 1 })} h`);
}

export function formatInt(val) {
  return formatNullable(val, (n) => Math.round(Number(n)).toLocaleString('pt-BR'));
}

export function formatDateTime(iso) {
  if (!iso) return NO_DATA;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return NO_DATA;
  return d.toLocaleString('pt-BR', {
    day: '2-digit',
    month: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
  });
}

export function formatTime(iso) {
  if (!iso) return NO_DATA;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return NO_DATA;
  return d.toLocaleTimeString('pt-BR', { hour: '2-digit', minute: '2-digit' });
}

export function formatRelative(iso, nowMs = Date.now()) {
  if (!iso) return NO_DATA;
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return NO_DATA;
  const diffSec = Math.round((nowMs - d.getTime()) / 1000);
  if (diffSec < 0) return formatDateTime(iso);
  if (diffSec < 60) return 'agora';
  const mins = Math.floor(diffSec / 60);
  if (mins < 60) return `há ${mins} min`;
  const hrs = Math.floor(mins / 60);
  if (hrs < 24) return `há ${hrs} h`;
  const days = Math.floor(hrs / 24);
  return `há ${days} d`;
}

/**
 * Validates that a URL is strictly https:// and returns the normalized href, or null.
 * Rejects javascript:, data:, http:, vbscript:, file:, protocol-relative, and malformed URLs.
 */
export function safeHttpsUrl(raw) {
  if (typeof raw !== 'string') return null;
  const trimmed = raw.trim();
  if (!trimmed || !trimmed.toLowerCase().startsWith('https://')) return null;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol !== 'https:') return null;
    if (!parsed.hostname) return null;
    return parsed.href;
  } catch {
    return null;
  }
}

export function itemKey(item) {
  return `${item.repo}#${item.number}`;
}

export function splitRepo(repo) {
  const idx = String(repo || '').indexOf('/');
  if (idx <= 0) return { owner: '', name: String(repo || '') };
  return { owner: repo.slice(0, idx), name: repo.slice(idx + 1) };
}

export function needsMoveConfirmation(item, toStage) {
  if (toStage === 'ready' || toStage === 'in-progress' || toStage === 'refining') return true;
  if (item && item.sensitive) return true;
  return false;
}

export function moveConfirmationText(item, toStage) {
  const target = stageLabel(toStage);
  if (toStage === 'ready') {
    return `Mover "${item.title}" para ${target} libera o item para a fila de execução dos agentes (consome cota). Deseja confirmar?`;
  }
  if (toStage === 'in-progress' || toStage === 'refining') {
    return `Mover "${item.title}" para ${target} aciona agentes e consome cota. Deseja confirmar?`;
  }
  if (item.sensitive) {
    return `Este item é sensível (banco, login ou pagamento). Confirmar movimentação para ${target}?`;
  }
  return `Confirmar movimentação de "${item.title}" para ${target}?`;
}
