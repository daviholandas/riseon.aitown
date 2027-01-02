import { CLI_LABELS, sanitizeSingleLine, type AgentSpec, type Part, type TaskDetail } from '../../js/app/shell.js';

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

export function waitReasonLabel(raw: string | null | undefined): string {
  const text = sanitizeSingleLine(raw || '');
  if (!text) return '';
  if (text === 'no_room') return 'Sem memória livre no servidor agora';
  if (text === '429') return 'Limite de uso do provedor; tenta de novo depois';
  if (text === 'quota') return 'Cota do provedor esgotada';
  if (text === 'no_agent') return 'Nenhum agente disponível agora';
  return text;
}

export function partNameById(parts: Part[], id: string): string {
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
export function layoutPlanParts(parts: Part[]): Part[][] {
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
  return columns.filter((column) => column.length > 0);
}


export function orderPlanParts(parts: Part[]): Part[] {
  return layoutPlanParts(parts).flat();
}
