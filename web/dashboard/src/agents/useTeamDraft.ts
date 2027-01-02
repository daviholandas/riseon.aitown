import { useReducer, useState } from 'react';
import { announce, ApiError, handleAuthError, type AgentTestResult, type CliOption, type RoleEntry, type RoleEntryView } from '../../js/app/shell.js';
import { t } from '../i18n';
import { addMember, cleanEntry, draftChanged, draftError, draftPayload, entryKey, goodAtError, moveMember, rankLabel, removeMember, type DraftMember } from './rules';

export interface TeamSource {
  id: string;
  runtime: boolean;
  name: string;
  version: number;
  entries: RoleEntryView[];
  options: CliOption[];
  customized: boolean;
  suggestions: Record<string, string[]>;
  slotBusy?: boolean;
  validate?(entries: RoleEntry[]): string;
  test(entry: RoleEntry): Promise<AgentTestResult>;
  save(entries: RoleEntry[], version: number): Promise<{ entries: RoleEntryView[]; version: number } | undefined>;
  reset(version: number): Promise<{ entries: RoleEntryView[]; version: number } | undefined>;
  reload(): Promise<number | undefined>;
}

interface Draft {
  entries: DraftMember[];
  original: RoleEntry[];
  version: number;
  busy: boolean;
  error: string;
  results: Map<string, AgentTestResult>;
  openMembers: Set<number>;
}

const drafts = new Map<string, Draft>();
let nextId = 0;

function createDraft(source: TeamSource): Draft {
  const original = source.entries.map(cleanEntry);
  return {
    entries: original.map(entry => ({
      ...entry, id: ++nextId, goodAtText: entry.good_at === undefined ? undefined : entry.good_at.join(', '),
    })),
    original, version: source.version, busy: false, error: '', results: new Map(), openMembers: new Set(),
  };
}

export function useTeamDraft(source: TeamSource) {
  const [, redraw] = useReducer(value => value + 1, 0);
  const [confirm, setConfirm] = useState<'save' | 'reset' | null>(null);
  const [unproven, setUnproven] = useState<RoleEntry[]>([]);
  const draftKey = `${source.runtime ? 'runtime' : 'models'}:${source.id}`;
  let draft = drafts.get(draftKey);
  const focused = typeof document !== 'undefined'
    && document.activeElement?.closest('[data-editor-role]')?.getAttribute('data-editor-role') === source.id;
  if (!draft || (!draft.busy && !draft.openMembers.size && !focused
    && !draftChanged(draft.entries, draft.original) && source.version > draft.version)) {
    draft = createDraft(source);
    drafts.set(draftKey, draft);
  }
  const current = draft;
  const changed = draftChanged(current.entries, current.original);
  const update = () => { current.error = ''; redraw(); };
  const move = (from: number, to: number) => {
    const result = moveMember(current.entries, from, to);
    if (result === current.entries) return;
    current.entries = result;
    announce(t('agents.moved', { rank: rankLabel(from), position: String(to + 1) }));
    update();
  };
  const check = (entries = draftPayload(current.entries)): RoleEntry[] | null => {
    current.error = source.validate ? source.validate(entries) : draftError(entries) || goodAtError(entries);
    if (current.error) { redraw(); return null; }
    return entries;
  };
  const testMembers = async (members: RoleEntry[]) => {
    current.busy = true;
    current.error = '';
    redraw();
    try {
      for (const member of members) {
        try {
          current.results.set(entryKey(member), await source.test(member));
        } catch (error) {
          if (handleAuthError(error)) return;
          current.results.set(entryKey(member), {
            status: 'failed', message: error instanceof Error ? error.message : t('agents.testError'),
          });
        }
        redraw();
      }
    } finally {
      current.busy = false;
      redraw();
    }
  };
  const write = async (kind: 'save' | 'reset') => {
    const entries = kind === 'save' ? check() : null;
    if (kind === 'save' && !entries) return;
    current.busy = true;
    current.error = '';
    setConfirm(null);
    redraw();
    try {
      const saved = kind === 'save' ? await source.save(entries!, current.version) : await source.reset(current.version);
      if (saved) drafts.set(draftKey, createDraft({ ...source, ...saved }));
      else drafts.delete(draftKey);
    } catch (error) {
      if (handleAuthError(error)) return;
      current.error = error instanceof Error ? error.message : t('agents.writeError');
      if (error instanceof ApiError && error.status === 409) {
        try {
          current.version = (await source.reload()) ?? current.version;
          current.error = t('agents.conflict');
        } catch { current.error = t('agents.writeError'); }
      }
    } finally { current.busy = false; redraw(); }
  };
  const requestSave = () => {
    const entries = check();
    if (!entries) return;
    const unknown = entries.filter(entry => {
      if (current.results.get(entryKey(entry))?.status === 'ok') return false;
      const stored = source.entries.find(item => entryKey(item) === entryKey(entry));
      return !stored || Boolean(stored.warning);
    });
    if (unknown.length) { setUnproven(unknown); setConfirm('save'); }
    else void write('save');
  };
  const add = () => {
    const option = source.options[0];
    const id = ++nextId;
    current.openMembers.add(id);
    current.entries = addMember(current.entries, {
      id, cli: option?.cli || '', provider: option?.providers[0] || '', model: '',
    });
    update();
  };
  const remove = (index: number) => {
    current.openMembers.delete(current.entries[index].id);
    current.entries = removeMember(current.entries, index);
    update();
  };
  const discard = () => { drafts.delete(draftKey); redraw(); };
  return { current, changed, confirm, setConfirm, unproven, redraw, update, move, check, testMembers, write, requestSave, add, remove, discard };
}
export type TeamDraft = ReturnType<typeof useTeamDraft>;
