import { useState } from 'react';
import { sanitizeSingleLine } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Dialog } from '../ui/Dialog';
import { MemberRow, type DragState } from './MemberRow';
import { rankLabel } from './rules';
import { useTeamDraft, type TeamSource } from './useTeamDraft';

export function TeamEditor({ source }: { source: TeamSource }) {
  const draft = useTeamDraft(source);
  const [drag, setDrag] = useState<DragState | null>(null);
  return (
    <div className="agents-editor" data-editor-role={source.id} onBlurCapture={event => {
      if (!event.currentTarget.contains(event.relatedTarget)) draft.redraw();
    }}>
      <ol className="agents-chain">
        {draft.current.entries.map((member, index) => (
          <MemberRow key={member.id} source={source} draft={draft} member={member} index={index} drag={drag} setDrag={setDrag} />
        ))}
      </ol>
      {source.slotBusy && <p className="agents-warning" role="status">{t('agents.slotBusy')}</p>}
      {draft.current.error && <p className="agents-warning" role="alert">{sanitizeSingleLine(draft.current.error)}</p>}
      <div className="agents-editor-actions">
        <button type="button" className="af-btn af-btn-xs" data-focus-key={`agent-add-${source.id}`}
          disabled={draft.current.busy || draft.current.entries.length >= 4} onClick={draft.add}>{t('agents.add')}</button>
        <button type="button" className="af-btn af-btn-forge af-btn-xs agents-test-chain"
          data-focus-key={`agent-chain-${source.id}`} disabled={draft.current.busy || source.slotBusy}
          onClick={() => { const entries = draft.check(); if (entries) void draft.testMembers(entries); }}>
          {t(draft.current.busy ? 'agents.testing' : 'agents.testChain')}
        </button>
        {draft.changed && <button type="button" className="af-btn af-btn-xs" disabled={draft.current.busy}
          data-focus-key={`agent-save-${source.id}`} onClick={draft.requestSave}>{t('agents.save')}</button>}
        {draft.changed && <button type="button" className="af-btn af-btn-xs" disabled={draft.current.busy}
          onClick={draft.discard}>{t('agents.discard')}</button>}
        <button type="button" className="af-btn af-btn-xs" data-focus-key={`agent-reset-${source.id}`}
          disabled={draft.current.busy || !source.customized} onClick={() => draft.setConfirm('reset')}>{t('agents.reset')}</button>
      </div>
      {draft.confirm && <Dialog title={t(draft.confirm === 'save' ? 'agents.confirmSave' : 'agents.confirmReset')}
        onClose={() => draft.setConfirm(null)} footer={<>
          <button type="button" className="af-btn" onClick={() => draft.setConfirm(null)}>{t('agents.cancel')}</button>
          <button type="button" className="af-btn af-btn-forge" onClick={() => void draft.write(draft.confirm!)}>{t('agents.confirmProceed')}</button>
        </>}>
        <p>{t(draft.confirm === 'save' ? 'agents.confirmSaveDetail' : 'agents.confirmResetDetail')}</p>
        {draft.confirm === 'save' && <ul>{draft.unproven.map((entry, index) => <li key={index}>
          {rankLabel(draft.current.entries.findIndex(member => member.cli === entry.cli && member.provider === entry.provider && member.model.trim() === entry.model))}
          {' · '}{sanitizeSingleLine(entry.provider)} · {sanitizeSingleLine(entry.model)}
        </li>)}</ul>}
      </Dialog>}
    </div>
  );
}
