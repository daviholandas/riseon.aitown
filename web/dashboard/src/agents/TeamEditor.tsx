import { useReducer, useRef, useState } from 'react';
import {
  announce,
  ApiError,
  handleAuthError,
  NO_DATA,
  sanitizeSingleLine,
  type AgentTestResult,
  type CliOption,
  type RoleEntry,
  type RoleEntryView,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { CliLogo } from '../ui/CliLogo';
import { Dialog } from '../ui/Dialog';
import { Chip } from '../ui/parts';
import {
  addMember,
  cleanEntry,
  draftChanged,
  draftError,
  draftPayload,
  entryKey,
  goodAtError,
  moveMember,
  optionFor,
  providerName,
  rankLabel,
  removeMember,
  type DraftMember,
} from './rules';

export interface TeamSource {
  id: string;
  name: string;
  version: number;
  entries: RoleEntryView[];
  options: CliOption[];
  customized: boolean;
  suggestions: Record<string, string[]>;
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
      ...entry,
      id: ++nextId,
      goodAtText: entry.good_at === undefined ? undefined : entry.good_at.join(', '),
    })),
    original,
    version: source.version,
    busy: false,
    error: '',
    results: new Map(),
    openMembers: new Set(),
  };
}

export function TeamEditor({ source }: { source: TeamSource }) {
  const [, redraw] = useReducer(value => value + 1, 0);
  const [confirm, setConfirm] = useState<'save' | 'reset' | null>(null);
  const dragging = useRef<number | null>(null);
  let draft = drafts.get(source.id);
  const focused = typeof document !== 'undefined'
    && document.activeElement?.closest('[data-editor-role]')?.getAttribute('data-editor-role') === source.id;
  if (!draft || (!draft.busy && !draft.openMembers.size && !focused
    && !draftChanged(draft.entries, draft.original) && source.version > draft.version)) {
    draft = createDraft(source);
    drafts.set(source.id, draft);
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
  const check = (): RoleEntry[] | null => {
    const entries = draftPayload(current.entries);
    current.error = draftError(entries) || goodAtError(entries);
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
          current.results.set(entryKey(member), { status: 'failed', message: error instanceof Error ? error.message : t('agents.testError') });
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
      const saved = kind === 'save'
        ? await source.save(entries!, current.version)
        : await source.reset(current.version);
      if (saved) drafts.set(source.id, createDraft({ ...source, ...saved }));
      else drafts.delete(source.id);
    } catch (error) {
      if (handleAuthError(error)) return;
      current.error = error instanceof Error ? error.message : t('agents.writeError');
      if (error instanceof ApiError && error.status === 409) {
        try {
          current.version = (await source.reload()) ?? current.version;
          current.error = t('agents.conflict');
        } catch {
          current.error = t('agents.writeError');
        }
      }
    } finally {
      current.busy = false;
      redraw();
    }
  };
  const requestSave = () => {
    const entries = check();
    if (!entries) return;
    if (entries.some(entry => current.results.get(entryKey(entry))?.status !== 'ok')) setConfirm('save');
    else void write('save');
  };
  return (
    <div className="agents-editor" data-editor-role={source.id} onBlurCapture={event => {
      if (!event.currentTarget.contains(event.relatedTarget)) redraw();
    }}>
      <ol className="agents-chain">
        {current.entries.map((member, index) => {
          const id = `agent-${source.id}-${member.id}`;
          const original = source.entries.find(entry => entryKey(entry) === entryKey(member));
          const result = current.results.get(entryKey(member));
          const providers = optionFor(source, member.cli)?.providers || [];
          return (
            <li className="chain-slot agents-edit-slot" key={member.id} data-member-index={index}>
              <div className="agents-edit-summary">
                <button
                  type="button"
                  className="agents-grip"
                  aria-label={t('agents.grip', { rank: rankLabel(index) })}
                  data-focus-key={`agent-grip-${source.id}-${member.id}`}
                  disabled={current.busy}
                  onKeyDown={event => {
                    if (event.key === 'ArrowUp' || event.key === 'ArrowDown') {
                      event.preventDefault();
                      move(index, index + (event.key === 'ArrowUp' ? -1 : 1));
                    }
                  }}
                  onPointerDown={event => {
                    if (event.button !== 0) return;
                    dragging.current = member.id;
                    event.currentTarget.setPointerCapture(event.pointerId);
                  }}
                  onPointerUp={event => {
                    const target = document.elementFromPoint(event.clientX, event.clientY)?.closest<HTMLElement>('[data-member-index]');
                    const from = current.entries.findIndex(entry => entry.id === dragging.current);
                    const to = target ? Number(target.dataset.memberIndex) : -1;
                    dragging.current = null;
                    if (from >= 0) move(from, to);
                  }}
                  onPointerCancel={() => { dragging.current = null; }}
                >⋮⋮</button>
                <CliLogo cli={member.cli} />
                <div className="agents-entry-content">
                  <div className="agents-rank af-mono">{index + 1}. {rankLabel(index)}</div>
                  <div className="agents-entry-name">
                    {sanitizeSingleLine(optionFor(source, member.cli)?.label || member.cli)} ·{' '}
                    <span className="af-mono">{sanitizeSingleLine(member.model || t('agents.modelDefault'))}</span>
                  </div>
                  <div className="agents-entry-provider af-mono">{sanitizeSingleLine(providerName(member.provider))}</div>
                  {original && <div className={original.eligible ? 'agents-entry-ready af-mono' : 'agents-entry-unavailable af-mono'}>
                    {original.eligible ? t('agents.ready') : sanitizeSingleLine(original.reason || NO_DATA)}
                  </div>}
                  {!original && <div className="agents-entry-provider af-mono">{NO_DATA}</div>}
                  {original?.warning && <div className="agents-warning af-mono">{sanitizeSingleLine(original.warning)}</div>}
                  {member.goodAtText && <div className="agents-tags">{member.goodAtText.split(',').map((label, i) => (
                    <Chip key={i}>{sanitizeSingleLine(label.trim())}</Chip>
                  ))}</div>}
                  {result && <div className={result.status === 'ok' ? 'agents-entry-ready af-mono' : 'agents-entry-unavailable af-mono'} role="status">
                    {sanitizeSingleLine(result.message || result.label || t(result.status === 'ok' ? 'agents.testOk' : 'agents.testFailed'))}
                  </div>}
                </div>
                <div className="agents-order-buttons">
                  <button type="button" className="af-btn af-btn-xs" disabled={index === 0 || current.busy}
                    aria-label={t('agents.moveUp', { rank: rankLabel(index) })}
                    data-focus-key={`agent-up-${source.id}-${index}`} onClick={() => move(index, index - 1)}>↑</button>
                  <button type="button" className="af-btn af-btn-xs" disabled={index === current.entries.length - 1 || current.busy}
                    aria-label={t('agents.moveDown', { rank: rankLabel(index) })}
                    data-focus-key={`agent-down-${source.id}-${index}`} onClick={() => move(index, index + 1)}>↓</button>
                </div>
              </div>
              <details className="agents-member-details" onToggle={event => {
                if (event.currentTarget.open) current.openMembers.add(member.id);
                else current.openMembers.delete(member.id);
              }}>
                <summary>{t('agents.editMember')}</summary>
                <div className="agents-member-fields">
                  <label htmlFor={`${id}-cli`}>{t('agents.cli')}</label>
                  <select id={`${id}-cli`} data-focus-key={`${id}-cli`} className="af-select" value={member.cli} disabled={current.busy}
                    onChange={event => {
                      member.cli = event.target.value;
                      const options = optionFor(source, member.cli)?.providers || [];
                      if (!options.includes(member.provider)) { member.provider = options[0] || ''; member.model = ''; }
                      update();
                    }}>
                    {source.options.map(option => <option key={option.cli} value={option.cli}>{sanitizeSingleLine(option.label)}</option>)}
                  </select>
                  <label htmlFor={`${id}-provider`}>{t('agents.provider')}</label>
                  <select id={`${id}-provider`} data-focus-key={`${id}-provider`} className="af-select" value={member.provider} disabled={current.busy}
                    onChange={event => { member.provider = event.target.value; member.model = ''; update(); }}>
                    {providers.map(provider => <option key={provider} value={provider}>{sanitizeSingleLine(providerName(provider))}</option>)}
                  </select>
                  <label htmlFor={`${id}-model`}>{t('agents.model')}</label>
                  <input id={`${id}-model`} data-focus-key={`${id}-model`} className="af-input" value={member.model} maxLength={96}
                    list={`${id}-suggestions`} disabled={current.busy} onChange={event => { member.model = event.target.value; update(); }} />
                  <datalist id={`${id}-suggestions`}>
                    {(source.suggestions[member.provider] || []).map(model => <option key={model} value={sanitizeSingleLine(model)} />)}
                  </datalist>
                  <label htmlFor={`${id}-good-at`}>{t('agents.specialties')}</label>
                  <input id={`${id}-good-at`} data-focus-key={`${id}-good-at`} className="af-input" value={member.goodAtText || ''} disabled={current.busy}
                    onChange={event => { member.goodAtText = event.target.value; update(); }} />
                </div>
                <div className="agents-member-actions">
                  <button type="button" className="af-btn af-btn-xs" disabled={current.busy}
                    data-focus-key={`agent-test-${source.id}-${index}`} onClick={() => {
                      const memberPayload = draftPayload([member]);
                      current.error = draftError(memberPayload) || goodAtError(memberPayload);
                      if (current.error) redraw(); else void testMembers(memberPayload);
                    }}>{t('agents.testOne')}</button>
                  <button type="button" className="af-btn af-btn-xs" disabled={current.busy || current.entries.length <= 1}
                    onClick={() => { current.entries = removeMember(current.entries, index); update(); }}>{t('agents.remove')}</button>
                </div>
              </details>
            </li>
          );
        })}
      </ol>
      {current.error && <p className="agents-warning" role="alert">{sanitizeSingleLine(current.error)}</p>}
      <div className="agents-editor-actions">
        <button type="button" className="af-btn af-btn-xs" data-focus-key={`agent-add-${source.id}`} disabled={current.busy || current.entries.length >= 4}
          onClick={() => {
            const option = source.options[0];
            current.entries = addMember(current.entries, { id: ++nextId, cli: option?.cli || '', provider: option?.providers[0] || '', model: '' });
            update();
          }}>{t('agents.add')}</button>
        <button type="button" className="af-btn af-btn-forge af-btn-xs agents-test-chain" data-focus-key={`agent-chain-${source.id}`} disabled={current.busy}
          onClick={() => { const entries = check(); if (entries) void testMembers(entries); }}>
          {t(current.busy ? 'agents.testing' : 'agents.testChain')}
        </button>
        {changed && <button type="button" className="af-btn af-btn-xs" disabled={current.busy}
          data-focus-key={`agent-save-${source.id}`} onClick={requestSave}>{t('agents.save')}</button>}
        {changed && <button type="button" className="af-btn af-btn-xs" disabled={current.busy}
          onClick={() => { drafts.delete(source.id); redraw(); }}>{t('agents.discard')}</button>}
        <button type="button" className="af-btn af-btn-xs" data-focus-key={`agent-reset-${source.id}`} disabled={current.busy || !source.customized}
          onClick={() => setConfirm('reset')}>{t('agents.reset')}</button>
      </div>
      {confirm && <Dialog title={t(confirm === 'save' ? 'agents.confirmSave' : 'agents.confirmReset')}
        onClose={() => setConfirm(null)} footer={<>
          <button type="button" className="af-btn" onClick={() => setConfirm(null)}>{t('agents.cancel')}</button>
          <button type="button" className="af-btn af-btn-forge" onClick={() => void write(confirm)}>{t('agents.confirmProceed')}</button>
        </>}>
        <p>{t(confirm === 'save' ? 'agents.confirmSaveDetail' : 'agents.confirmResetDetail')}</p>
      </Dialog>}
    </div>
  );
}
