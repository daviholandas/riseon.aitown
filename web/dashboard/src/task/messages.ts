import { NO_DATA, sanitizeSingleLine, type Message, type Part, type Plan, type Run, type TaskDetail } from '../../js/app/shell.js';
import type { Tone } from '../ui/parts';

export type MessageMode = 'guide' | 'pause' | 'adjust';

export interface MessageReceiver {
  value: string;
  label: string;
  kind: 'part' | 'engineer' | 'lead';
}

export const MESSAGE_MODES: MessageMode[] = ['guide', 'pause', 'adjust'];

export const MESSAGE_STATE_LABELS: Record<string, string> = {
  sent: 'enviada',
  delivered: 'recebida',
  next_run: 'vai na próxima execução',
  not_delivered: 'não entregue',
};

export const MESSAGE_STATE_TONES: Record<string, Tone | undefined> = {
  sent: undefined,
  delivered: 'acid',
  next_run: 'warn',
  not_delivered: 'crit',
};

export const MESSAGE_MODE_LABELS: Record<string, string> = {
  guide: 'Orientar',
  pause: 'Pausar e ajustar',
  adjust: 'Pedir ajuste',
};

export const MESSAGE_FROM_LABELS: Record<string, string> = {
  owner: 'Você',
  lead: 'Lead',
  agent: 'Agente',
  factory: 'Factory',
};

function partNameById(parts: Part[] | undefined, id: string): string {
  const part = (parts ?? []).find((p) => p && p.id === id);
  return part?.title ? sanitizeSingleLine(part.title) : sanitizeSingleLine(id || NO_DATA);
}

export function messageFromLabel(from: string): string {
  return MESSAGE_FROM_LABELS[from] || (from ? sanitizeSingleLine(from) : NO_DATA);
}

export function messageToLabel(to: string, plan?: Plan | null): string {
  if (to === 'engineer') return 'Engineer';
  if (to === 'lead') return 'Lead';
  if (to === 'owner') return 'Você';
  if (!to) return NO_DATA;
  return partNameById(plan?.parts, to);
}

export function sortedMessages(messages: Message[] | undefined): Message[] {
  return (Array.isArray(messages) ? messages : [])
    .filter((m): m is Message => Boolean(m && typeof m === 'object'))
    .slice()
    .sort((a, b) => (Date.parse(a.at || '') || 0) - (Date.parse(b.at || '') || 0));
}

function targetIsRunning(item: TaskDetail | null | undefined, to: string, plan?: Plan | null): boolean {
  const parts = Array.isArray(plan?.parts) ? plan.parts : [];
  if (to === 'lead' || to === 'engineer') {
    const runs = [item?.run, ...(Array.isArray(item?.runs) ? item.runs : [])].filter((r): r is Run => Boolean(r));
    return runs.some((run) => run.role === to && run.state === 'running');
  }
  const part = parts.find((p) => p && p.id === to);
  if (!part) return false;
  if (part.state === 'running') return true;
  return (Array.isArray(part.runs) ? part.runs : []).some((run) => run?.state === 'running');
}

export function hasDelivery(item: TaskDetail | null | undefined, plan?: Plan | null): boolean {
  if (!item) return false;
  if (item.pr || item.merged) return true;
  if (['review', 'pull-request', 'staging', 'done'].includes(item.stage)) return true;
  const parts = Array.isArray(plan?.parts) ? plan.parts : [];
  if (parts.some((p) => p && ['delivered', 'accepted', 'joining', 'joined'].includes(p.state))) return true;
  const runs = [item.run, ...(Array.isArray(item.runs) ? item.runs : [])].filter((r): r is Run => Boolean(r));
  return runs.some((run) => run.role === 'engineer' && run.state === 'succeeded');
}

export function availableMessageReceivers(_item: TaskDetail | null | undefined, plan?: Plan | null): MessageReceiver[] {
  const parts = Array.isArray(plan?.parts) ? plan.parts.filter((p): p is Part => Boolean(p && typeof p === 'object')) : [];
  const openParts = parts.filter((p) => p.state !== 'joined' && p.state !== 'cancelled');
  const receivers: MessageReceiver[] = openParts.map((part) => ({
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

export function availableMessageModes(item: TaskDetail | null | undefined, to: string, plan?: Plan | null): MessageMode[] {
  const modes: MessageMode[] = ['guide'];
  if (targetIsRunning(item, to, plan)) modes.push('pause');
  if (hasDelivery(item, plan)) modes.push('adjust');
  return modes;
}
