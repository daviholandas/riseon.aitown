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
