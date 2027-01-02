import { NO_DATA, roleLabel } from '../../js/app/shell.js';
import type { CliOption, ModelEntry, ModelRole, RoleEntry } from '../../js/app/shell.js';

const PROVIDER_LABELS: Record<string, string> = {
  'claude-subscription-directsdk-experimental': 'Claude', 'claude-subscription-directsdk': 'Claude',
  anthropic: 'Claude', 'openai-codex': 'Codex', minimax: 'MiniMax', zai: 'Z.AI', 'z-ai': 'Z.AI', kilo: 'Kilo',
};
const RUNTIME_PROVIDER_LABELS: Record<string, string> = {
  anthropic: 'Anthropic', openai: 'OpenAI', 'openai-codex': 'Codex', google: 'Google', zai: 'Z.AI', minimax: 'MiniMax', kilo: 'Kilo',
};
const MODEL_ID_RE = /^[A-Za-z0-9][A-Za-z0-9._:/-]{0,95}$/;
const RANK_LABELS = ['Principal', 'Reserva 1', 'Reserva 2', 'Reserva 3'];

export function providerDisplayName(provider: string | null | undefined): string {
  return provider ? PROVIDER_LABELS[provider] || String(provider) : NO_DATA;
}
export function providerName(provider: string | null | undefined): string {
  return provider ? RUNTIME_PROVIDER_LABELS[provider] || String(provider) : NO_DATA;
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
    if (!entry.model && (entry.cli === 'hermes' || entry.cli === 'pi')) return `${rankLabel(i)}: informe o modelo.`;
  }
  return '';
}
export function validateDraftChain(roleCfg: Pick<ModelRole, 'role' | 'label' | 'allowed_providers'>, entries: ModelEntry[], kiloOwners?: string[]): string {
  if (!Array.isArray(entries) || entries.length < 1 || entries.length > 4) return 'Escolha entre 1 e 4 modelos.';
  const allowed = roleCfg?.allowed_providers || [];
  const owners = Array.isArray(kiloOwners) && kiloOwners.length > 0 ? kiloOwners : ['xiaomi', 'qwen', 'moonshotai', 'google', 'deepseek'];
  const seen = new Set<string>();
  for (let i = 0; i < entries.length; i += 1) {
    const provider = String(entries[i]?.provider || '').trim();
    const model = String(entries[i]?.model || '').trim();
    if (!allowed.includes(provider)) return `${rankLabel(i)}: o provedor ${providerDisplayName(provider)} não é permitido para ${roleCfg?.label || roleLabel(roleCfg?.role)}.`;
    if (!model) return `${rankLabel(i)}: informe o identificador do modelo.`;
    if (!MODEL_ID_RE.test(model)) return `${rankLabel(i)}: identificador inválido. Use apenas letras, números e . _ : / - (máximo de 96 caracteres).`;
    if (provider === 'zai' && !model.toLowerCase().startsWith('glm-')) return `${rankLabel(i)}: para Z.AI, o modelo precisa começar com "glm-".`;
    if (provider === 'kilo') {
      const slash = model.indexOf('/');
      const owner = slash > 0 ? model.slice(0, slash).toLowerCase() : '';
      const name = slash > 0 ? model.slice(slash + 1) : '';
      if (!owner || !name || !owners.includes(owner)) return `${rankLabel(i)}: no Kilo, use dono/modelo com um dos donos permitidos pela fábrica: ${owners.join(', ')}.`;
    }
    const key = `${provider}\0${model.toLowerCase()}`;
    if (seen.has(key)) return `${rankLabel(i)}: provedor e modelo repetidos na lista.`;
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
    if (labels.length > 5) return 'Use no máximo 5 especialidades por agente.';
    const seen = new Set<string>();
    for (const raw of labels) {
      const label = raw.trim();
      if (Array.from(label).length < 1 || Array.from(label).length > 24) {
        return 'Cada especialidade deve ter entre 1 e 24 caracteres.';
      }
      if (!/^[\p{L}\p{Nd} -]+$/u.test(label)) return 'Use apenas letras, números, espaço e hífen nas especialidades.';
      const key = label.toLowerCase();
      if (seen.has(key)) return 'Não repita a mesma especialidade no mesmo agente.';
      seen.add(key);
    }
  }
  return '';
}
