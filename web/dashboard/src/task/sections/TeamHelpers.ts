import {
  CLI_LABELS,
  sanitizeSingleLine,
  type AgentSpec,
  type ClisData,
  type LeadTurn,
  type Part,
  type PartState,
  type TaskDetail,
} from '../../../js/app/shell.js';

export type EngineerEntry = AgentSpec & { label: string; eligible: boolean; reason?: string };

export const PART_STATE_ICONS: Record<PartState, string> = {
  waiting: 'clock',
  queued: 'pause',
  running: 'play',
  delivered: 'up',
  returned: 'back',
  accepted: 'ok',
  joining: 'swap',
  joined: 'merge',
  failed: 'no',
  cancelled: 'close',
};

export function agentSpecKey(agent: AgentSpec | null | undefined): string {
  if (!agent || !agent.cli) return '';
  return JSON.stringify([agent.cli, agent.provider ?? '', (agent.model ?? '').toLowerCase()]);
}

export function sameAgentSpec(a: AgentSpec | null | undefined, b: AgentSpec | null | undefined): boolean {
  return agentSpecKey(a) === agentSpecKey(b);
}

export function agentLabel(agent: AgentSpec | null | undefined): string {
  if (!agent || typeof agent !== 'object') return 'Agente da ordem configurada';
  const cli = agent.cli ? CLI_LABELS[agent.cli] || sanitizeSingleLine(agent.cli) : '';
  const model = [agent.provider, agent.model]
    .filter(Boolean)
    .map((v) => sanitizeSingleLine(String(v)))
    .join(' / ');
  if (cli && model) return `${cli} · ${model}`;
  return cli || model || 'Agente da ordem configurada';
}

export function engineerEntries(clis: ClisData | null | undefined): EngineerEntry[] {
  const roles = clis?.roles;
  if (!Array.isArray(roles)) return [];
  const engineer = roles.find((r) => r.role === 'engineer');
  return Array.isArray(engineer?.entries) ? engineer.entries : [];
}

export function guessCliFromText(text: string | null | undefined): string | null {
  const value = String(text ?? '').trim().toLowerCase();
  if (!value) return null;
  if (value.startsWith('claude')) return 'claude';
  if (value.startsWith('codex')) return 'codex';
  if (value.startsWith('pi')) return 'pi';
  if (value.startsWith('agy')) return 'agy';
  return null;
}

export function waitReasonLabel(raw: string | null | undefined): string {
  const text = sanitizeSingleLine(raw || '');
  if (!text) return '';
  if (text === 'no_room') return 'Sem memória livre no servidor agora';
  if (text === '429') return 'Limite de uso do provedor; tenta de novo depois';
  if (text === 'quota') return 'Cota do provedor esgotada';
  if (text === 'no_agent') return 'Nenhum agente disponível agora';
  return text;
}

function partNameById(parts: Part[], id: string): string {
  const found = parts.find((p) => p.id === id);
  return found?.title ? sanitizeSingleLine(found.title) : sanitizeSingleLine(id || 'sem dados');
}

export function partWaitLines(part: Part, task: Pick<TaskDetail, 'owner_action'>, parts: Part[]): string[] {
  const deps = Array.isArray(part.depends_on) ? part.depends_on.filter(Boolean) : [];
  const waiting = part.state === 'waiting' || part.state === 'queued';
  const reason = waitReasonLabel(part.wait_reason);
  const lines: string[] = [];
  if (deps.length > 0 && waiting) {
    lines.push(`Aguarda: ${deps.map((id) => partNameById(parts, id)).join(', ')}`);
  } else if (part.state === 'waiting') {
    if (task.owner_action === 'approve_spec') lines.push('Aguarda a aprovação do plano');
    else if (reason) lines.push(`Aguarda: ${reason}`);
  }
  if (part.state === 'queued' && reason && !lines.some((line) => line.includes(reason))) {
    lines.push(`Na fila: ${reason}`);
  } else if (reason && !waiting) {
    lines.push(reason);
  }
  return lines;
}

// Topological level order matches the approval summary and dependency graph from the old view.
export function orderPlanParts(parts: Part[]): Part[] {
  const byId = new Map(parts.map((p) => [p.id, p]));
  const levels = new Map<string, number>();
  const visiting = new Set<string>();
  const levelOf = (id: string): number => {
    const cached = levels.get(id);
    if (cached !== undefined) return cached;
    if (visiting.has(id)) return 0;
    const part = byId.get(id);
    if (!part) return 0;
    visiting.add(id);
    let max = 0;
    for (const dep of part.depends_on ?? []) {
      if (!byId.has(dep)) continue;
      max = Math.max(max, levelOf(dep) + 1);
    }
    visiting.delete(id);
    levels.set(id, max);
    return max;
  };
  for (const part of parts) levelOf(part.id);
  const maxLevel = parts.reduce((max, part) => Math.max(max, levels.get(part.id) ?? 0), 0);
  const columns: Part[][] = Array.from({ length: maxLevel + 1 }, () => []);
  for (const part of parts) columns[levels.get(part.id) ?? 0].push(part);
  return columns.flat();
}

export function sumPartBudgets(parts: Part[]): number {
  return parts.reduce((sum, part) => {
    const value = Number(part.token_budget);
    return sum + (Number.isFinite(value) && value > 0 ? value : 0);
  }, 0);
}

type LeadAction = NonNullable<LeadTurn['actions']>[number];

export function leadActionText(action: LeadAction, parts: Part[]): string {
  const part = action.part ? partNameById(parts, action.part) : '';
  const newNames = (action.parts ?? [])
    .map((p) => p?.title || p?.id)
    .filter((v): v is string => Boolean(v))
    .map((v) => sanitizeSingleLine(v));
  switch (action.action) {
    case 'accept':
      return `Aceitar ${part || 'a parte'}`;
    case 'return':
      return `Devolver ${part || 'a parte'} para ajustes`;
    case 'split':
      return `Dividir ${part || 'a parte'} em ${newNames.join(', ') || 'novas partes'}`;
    case 'add':
      return `Adicionar ${newNames.length === 1 ? 'parte' : 'partes'}: ${newNames.join(', ') || 'sem dados'}`;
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
      return sanitizeSingleLine(action.action || 'Ação do Lead');
  }
}
