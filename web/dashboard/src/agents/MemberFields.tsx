import { sanitizeSingleLine } from '../../js/app/shell.js';
import { t } from '../i18n';
import { draftPayload, optionFor, providerName, type DraftMember } from './rules';
import type { TeamDraft, TeamSource } from './useTeamDraft';

export function MemberFields({ source, member, index, draft }: {
  source: TeamSource; member: DraftMember; index: number; draft: TeamDraft;
}) {
  const id = `agent-${source.id}-${member.id}`;
  const providers = optionFor(source, member.cli)?.providers || [];
  return (
    <div className="agents-member-details">
      <div className="agents-member-fields">
        {source.runtime && <label>
          <span>{t('agents.cli')}</span>
          <select id={`${id}-cli`} data-focus-key={`${id}-cli`} className="af-select" value={member.cli}
            disabled={draft.current.busy} onChange={event => {
              member.cli = event.target.value;
              const options = optionFor(source, member.cli)?.providers || [];
              if (!options.includes(member.provider)) { member.provider = options[0] || ''; member.model = ''; }
              draft.update();
            }}>
            {source.options.map(option => <option key={option.cli} value={option.cli}>{sanitizeSingleLine(option.label)}</option>)}
          </select>
        </label>}
        <label>
          <span>{t('agents.provider')}</span>
          <select id={`${id}-provider`} data-focus-key={`${id}-provider`} className="af-select" value={member.provider}
            disabled={draft.current.busy} onChange={event => { member.provider = event.target.value; member.model = ''; draft.update(); }}>
            {providers.map(provider => <option key={provider} value={provider}>{sanitizeSingleLine(providerName(provider))}</option>)}
          </select>
        </label>
        <label>
          <span>{t('agents.model')}</span>
          <input id={`${id}-model`} data-focus-key={`${id}-model`} className="af-input" value={member.model} maxLength={96}
            list={`${id}-suggestions`} disabled={draft.current.busy}
            onChange={event => { member.model = event.target.value; draft.update(); }} />
          <datalist id={`${id}-suggestions`}>
            {(source.suggestions[member.provider] || []).map(model => <option key={model} value={sanitizeSingleLine(model)} />)}
          </datalist>
        </label>
        {source.runtime && <label className="agents-specialties">
          <span>{t('agents.specialties')}</span>
          <input id={`${id}-good-at`} data-focus-key={`${id}-good-at`} className="af-input" value={member.goodAtText || ''}
            disabled={draft.current.busy} onChange={event => { member.goodAtText = event.target.value; draft.update(); }} />
        </label>}
      </div>
      <div className="agents-member-actions">
        <button type="button" className="af-btn af-btn-xs" disabled={draft.current.busy || source.slotBusy}
          data-focus-key={`agent-test-${source.id}-${index}`} onClick={() => {
            const entries = draft.check(draftPayload([member]));
            if (entries) void draft.testMembers(entries);
          }}>{t('agents.testOne')}</button>
        <button type="button" className="af-btn af-btn-xs" disabled={draft.current.busy || draft.current.entries.length <= 1}
          onClick={() => draft.remove(index)}>{t('agents.remove')}</button>
      </div>
    </div>
  );
}
