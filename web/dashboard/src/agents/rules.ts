import { NO_DATA, roleLabel } from '../../js/app/shell.js';
import { agents } from '../i18n/pt-BR-agents.ts';
import type { CliOption, ModelEntry, ModelRole, RoleEntry } from '../../js/app/shell.js';

const PROVIDER_LABELS: Record<string, string> = {
  'claude-subscription-directsdk-experimental': 'Claude', 'claude-subscription-directsdk': 'Claude',
  anthropic: 'Anthropic', openai: 'OpenAI', 'openai-codex': 'Codex', google: 'Google',
  minimax: 'MiniMax', zai: 'Z.AI', 'z-ai': 'Z.AI', kilo: 'Kilo',
};
function t(key: keyof typeof agents, values: Record<string, string> = {}): string {
  return agents[key].replace(/\{(\w+)\}/g, (match, name: string) => values[name] ?? match);
}
const MODEL_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,95}$/;
const RANK_LABELS = ['Principal', 'Reserva 1', 'Reserva 2', 'Reserva 3'];

export function providerDisplayName(provider: string | null | undefined): string {
  return provider ? PROVIDER_LABELS[provider] || String(provider) : NO_DATA;
}
export function providerName(provider: string | null | undefined): string {
  return providerDisplayName(provider);
}
export function rankLabel(index: number): string { return RANK_LABELS[index] || `Reserva ${index}`; }
export function entryKey(entry: { cli?: string; provider: string; model: string }): string {
  return `${entry.cli ? `${entry.cli}\0` : ''}${entry.provider}\0${entry.model.trim()}`;
}
export function cleanEntry(entry: RoleEntry): RoleEntry {
  return { cli: entry.cli, provider: entry.provider, model: String(entry.model || '').trim(), ...(entry.good_at !== undefined ? { good_at: [...entry.good_at] } : {}) };
}
export function optionFor(role: { options?: CliOption[] }, cli: string): CliOption | null {
  return role.options?.find(option => option.cli === cli) || null;
}
export function draftError(entries: RoleEntry[]): string {
  for (let i = 0; i < entries.length; i += 1) {
    const entry = entries[i];
    if (!entry.model && (entry.cli === 'hermes' || entry.cli === 'pi')) return t('agents.validation.modelRequired', { rank: rankLabel(i) });
  }
  return '';
}
export function validateDraftChain(roleCfg: Pick<ModelRole, 'role' | 'label' | 'allowed_providers'>, entries: ModelEntry[], kiloOwners?: string[]): string {
  if (!Array.isArray(entries) || entries.length < 1 || entries.length > 4) return t('agents.validation.count');
  const allowed = roleCfg?.allowed_providers || [];
  const owners = Array.isArray(kiloOwners) && kiloOwners.length > 0 ? kiloOwners : ['xiaomi', 'qwen', 'moonshotai', 'google', 'deepseek'];
  const seen = new Set<string>();
  for (let i = 0; i < entries.length; i += 1) {
    const provider = String(entries[i]?.provider || '').trim();
    const model = String(entries[i]?.model || '').trim();
    if (!allowed.includes(provider)) return t('agents.validation.provider', { rank: rankLabel(i), provider: providerDisplayName(provider), role: roleCfg?.label || roleLabel(roleCfg?.role) });
    if (!model) return t('agents.validation.modelIdRequired', { rank: rankLabel(i) });
    if (!MODEL_ID_RE.test(model)) return t('agents.validation.modelId', { rank: rankLabel(i) });
    if (provider === 'zai' && !model.toLowerCase().startsWith('glm-')) return t('agents.validation.zai', { rank: rankLabel(i) });
    if (provider === 'kilo') {
      const slash = model.indexOf('/');
      const owner = slash > 0 ? model.slice(0, slash).toLowerCase() : '';
      const name = slash > 0 ? model.slice(slash + 1) : '';
      if (!owner || !name || !owners.includes(owner)) return t('agents.validation.kilo', { rank: rankLabel(i), owners: owners.join(', ') });
    }
    const key = `${provider}\0${model.toLowerCase()}`;
    if (seen.has(key)) return t('agents.validation.duplicate', { rank: rankLabel(i) });
    seen.add(key);
  }
  return '';
}

export interface DraftMember extends RoleEntry {
  id: number;
  goodAtText?: string;
}

export function moveMember<T>(entries: T[], from: number, to: number): T[] {
  if (from < 0 || to < 0 || from >= entries.length || to >= entries.length || from === to) return entries;
  const copy = entries.slice();
  const [entry] = copy.splice(from, 1);
  copy.splice(to, 0, entry);
  return copy;
}

export function addMember<T>(entries: T[], entry: T): T[] {
  return entries.length >= 4 ? entries : [...entries, entry];
}

export function removeMember<T>(entries: T[], index: number): T[] {
  return entries.length <= 1 || index < 0 || index >= entries.length ? entries : entries.filter((_, i) => i !== index);
}

export function draftPayload(entries: DraftMember[]): RoleEntry[] {
  return entries.map(entry => ({
    cli: entry.cli,
    provider: entry.provider,
    model: entry.model.trim(),
    ...(entry.goodAtText === undefined ? {} : {
      good_at: entry.goodAtText.trim() ? entry.goodAtText.split(',').map(label => label.trim()) : [],
    }),
  }));
}

export function draftChanged(entries: DraftMember[], original: RoleEntry[]): boolean {
  return JSON.stringify(draftPayload(entries)) !== JSON.stringify(original.map(cleanEntry));
}

export function goodAtError(entries: RoleEntry[]): string {
  for (const entry of entries) {
    const labels = entry.good_at;
    if (!labels) continue;
    if (labels.length > 5) return t('agents.validation.labelsCount');
    const seen = new Set<string>();
    for (const raw of labels) {
      const label = raw.trim();
      if (Array.from(label).length < 1 || Array.from(label).length > 24) {
        return t('agents.validation.labelsLength');
      }
      if (!/^[\p{L}\p{Nd} -]+$/u.test(label)) return t('agents.validation.labelsChars');
      const key = label.toLowerCase();
      if (seen.has(key)) return t('agents.validation.labelsDuplicate');
      seen.add(key);
    }
  }
  return '';
}
