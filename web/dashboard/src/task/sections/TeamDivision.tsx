import { useState } from 'react';
import {
  actions,
  itemKey,
  sanitizeSingleLine,
  sanitizeText,
  state,
  type AgentSpec,
  type DivisionMode,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t, type MessageKey } from '../../i18n';
import { Icon } from '../../ui/Icon';
import { Chip } from '../../ui/parts';
import { CliLogo } from '../../ui/CliLogo';
import { agentLabel } from '../plan';
import { agentSpecKey, engineerEntries } from './TeamHelpers';

const MODES: { id: DivisionMode; label: MessageKey }[] = [
  { id: 'lead', label: 'team.division.modeLead' },
  { id: 'divide', label: 'team.division.modeDivide' },
  { id: 'single', label: 'team.division.modeSingle' },
];

function modeLabel(mode: DivisionMode): string {
  const found = MODES.find((m) => m.id === mode);
  return t(found ? found.label : 'team.division.modeLead');
}

function sameAgentSelection(a: string[], b: string[]): boolean {
  if (a.length !== b.length) return false;
  const setB = new Set(b);
  return a.every((k) => setB.has(k));
}

export function TeamDivision({ task }: { task: TaskDetail }) {
  const savedMode: DivisionMode = task.division?.mode ?? 'lead';
  const savedAgents = task.division?.agents ?? [];
  const savedKeys = savedAgents.map((a) => agentSpecKey(a)).filter(Boolean);
  const editable = Boolean(task.division?.editable);
  const pending = Boolean(state.pendingItems[itemKey(task.repo, task.number)]);
  const entries = engineerEntries(state.clis.data);

  // Draft holds only local edits so live updates and refused writes never erase what the owner picked.
  const [draft, setDraft] = useState<{ mode: DivisionMode; keys: string[] } | null>(null);
  const activeMode = draft ? draft.mode : savedMode;
  const activeKeys = draft ? draft.keys : savedKeys;
  const changed = activeMode !== savedMode || !sameAgentSelection(activeKeys, savedKeys);

  const toggleAgent = (key: string) => {
    setDraft((prev) => {
      const mode = prev ? prev.mode : savedMode;
      const keys = prev ? prev.keys : savedKeys;
      const next = keys.includes(key) ? keys.filter((k) => k !== key) : [...keys, key];
      return { mode, keys: next };
    });
  };

  const setMode = (mode: DivisionMode) => {
    setDraft((prev) => ({ mode, keys: prev ? prev.keys : savedKeys }));
  };

  const onSave = async () => {
    if (!changed || pending) return;
    const byKey = new Map<string, AgentSpec>();
    for (const a of savedAgents) {
      const k = agentSpecKey(a);
      if (k) byKey.set(k, { cli: a.cli, provider: a.provider, model: a.model });
    }
    for (const e of entries) {
      const k = agentSpecKey(e);
      if (k) byKey.set(k, { cli: e.cli, provider: e.provider, model: e.model });
    }
    const ordered: AgentSpec[] = [];
    for (const k of activeKeys) {
      const spec = byKey.get(k);
      if (spec) ordered.push(spec);
    }
    const result = await actions.setDivision(task, { mode: activeMode, agents: ordered });
    if (result !== null) {
      setDraft(null);
    }
  };

  const reason = task.division?.reason ? sanitizeText(task.division.reason) : '';

  return (
    <section className="af-card af-rail-plasma team-card" aria-labelledby="team-division-heading">
      <div className="af-row team-card-head">
        <h2 id="team-division-heading" className="af-display team-card-title">
          {t('team.division.title')}
        </h2>
        {!editable && <Chip>{t('team.division.readOnly')}</Chip>}
      </div>

      <div className="team-division-reason">
        <div className="af-mono team-sublabel">{t('team.division.reasonLabel')}</div>
        <p className={reason ? 'team-text' : 'team-muted'}>{reason || t('team.division.noReason')}</p>
      </div>

      {editable ? (
        <div className="team-division-editor">
          <div className="team-warn-note" role="note">
            <Icon name="alert" className="icon icon-xs" />
            <span>{t('team.division.replanWarn')}</span>
          </div>

          <div className="team-field">
            <span className="af-mono team-sublabel">{t('team.division.modeLabel')}</span>
            <div className="seg-group af-mono" role="group" aria-label={t('team.division.modeLabel')}>
              {MODES.map((m) => {
                const active = activeMode === m.id;
                return (
                  <button
                    key={m.id}
                    type="button"
                    className={active ? 'seg-opt active' : 'seg-opt'}
                    data-focus-key={`division-mode-${m.id}`}
                    aria-pressed={active}
                    disabled={pending}
                    onClick={() => setMode(m.id)}
                  >
                    {t(m.label)}
                  </button>
                );
              })}
            </div>
          </div>

          <div className="team-field">
            <div className="af-row team-agents-head">
              <span className="af-mono team-sublabel">{t('team.division.agentsLabel')}</span>
              {activeKeys.length === 0 && <span className="af-mono team-muted-xs">{t('team.division.agentsAllHint')}</span>}
            </div>
            {entries.length === 0 ? (
              <p className="team-muted">{t(state.clis.data ? 'team.division.agentsEmpty' : 'team.division.agentsUnknown')}</p>
            ) : (
              <div className="team-agent-list" role="group" aria-label={t('team.division.agentsLabel')}>
                {entries.map((entry) => {
                  const key = agentSpecKey(entry);
                  const checked = activeKeys.includes(key);
                  const disabled = pending || !entry.eligible;
                  const meta = [entry.provider, entry.model].filter(Boolean).map((v) => sanitizeSingleLine(String(v))).join(' / ');
                  const focusSlug = key.replace(/[^a-zA-Z0-9_-]+/g, '-').replace(/^-|-$/g, '');
                  return (
                    <label
                      key={key}
                      className={`chain-slot team-agent-option${disabled && !entry.eligible ? ' is-disabled' : ''}${checked ? ' is-checked' : ''}`}
                    >
                      <span className="team-agent-main">
                        <input
                          type="checkbox"
                          className="team-agent-check"
                          checked={checked}
                          disabled={disabled}
                          data-focus-key={`division-agent-${focusSlug}`}
                          onChange={() => toggleAgent(key)}
                        />
                        <CliLogo cli={entry.cli} />
                        <span className="team-agent-info">
                          <span className="team-agent-name">{sanitizeSingleLine(entry.label || agentLabel(entry))}</span>
                          {meta && <span className="af-mono team-agent-meta">{meta}</span>}
                          {!entry.eligible && entry.reason && (
                            <span className="af-mono team-agent-reason">{sanitizeSingleLine(entry.reason)}</span>
                          )}
                        </span>
                      </span>
                      <Chip tone={entry.eligible ? 'acid' : 'crit'}>
                        {t(entry.eligible ? 'team.division.agentReady' : 'team.division.agentUnavailable')}
                      </Chip>
                    </label>
                  );
                })}
              </div>
            )}
          </div>

          {changed && (
            <div className="team-division-actions">
              <button
                type="button"
                className="af-btn af-btn-forge"
                data-focus-key="division-save"
                disabled={pending}
                onClick={() => void onSave()}
              >
                {t(pending ? 'team.division.saving' : 'team.division.save')}
              </button>
            </div>
          )}
        </div>
      ) : (
        <div className="team-division-readonly">
          <div className="team-readonly-row">
            <span className="af-mono team-sublabel">{t('team.division.modeLabel')}</span>
            <Chip tone="plasma">{modeLabel(savedMode)}</Chip>
          </div>
          <div className="team-readonly-row">
            <span className="af-mono team-sublabel">{t('team.division.agentsLabel')}</span>
            {savedAgents.length === 0 ? (
              <span className="team-text">{t('team.division.agentsAll')}</span>
            ) : (
              <div className="team-readonly-agents">
                {savedAgents.map((agent) => (
                  <span key={agentSpecKey(agent)} className="team-readonly-agent">
                    <CliLogo cli={agent.cli} />
                    <span className="af-mono">{agentLabel(agent)}</span>
                  </span>
                ))}
              </div>
            )}
          </div>
        </div>
      )}
    </section>
  );
}
