import { ptBR } from './pt-BR';

export type MessageKey = keyof typeof ptBR;

export function t(key: MessageKey, params: Record<string, string> = {}): string {
  return ptBR[key].replace(/\{(\w+)\}/g, (match: string, name: string) => params[name] ?? match);
}
