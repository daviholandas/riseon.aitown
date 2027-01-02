import { formatSpan } from '../../js/app/shell.js';
import { t } from '../i18n';

export const TIME_PARTS = [
  { key: 'agents_hours', id: 'agents', label: 'metrics.agents' },
  { key: 'ci_hours', id: 'ci', label: 'metrics.ci' },
  { key: 'owner_hours', id: 'owner', label: 'metrics.owner' },
  { key: 'other_hours', id: 'other', label: 'metrics.other' },
] as const;
export function describeTime(breakdown?: Record<string, number | null> | null) {
  return TIME_PARTS.map((p) => `${t(p.label)}: ${formatSpan(breakdown?.[p.key])}`).join(', ');
}
export function tasksText(n?: number | null) {
  return n ? `${n} ${t(n === 1 ? 'metrics.taskOne' : 'metrics.taskMany')}` : '';
}
export function sampleText(pct?: number | null, sample?: number | null) {
  return pct != null && sample ? `${Math.round(pct * sample / 100)} de ${tasksText(sample)}` : '';
}
export function sampledPercent(pct?: number | null, sample?: number | null) {
  return pct != null && sample ? Math.round(pct) : null;
}
