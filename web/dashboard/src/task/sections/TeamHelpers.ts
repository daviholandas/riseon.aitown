import { agentLabel, partNameById } from '../plan.ts';
import {
  sanitizeSingleLine,
  type AgentSpec,
  type ClisData,
  type LeadTurn,
  type Part,
  type PartState,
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
      return 'Perguntar a você';
    case 'replan':
      return 'Refazer o plano';
    default:
      return sanitizeSingleLine(action.action || 'Ação do Lead');
  }
}
