import { useRef } from 'react';
import { NO_DATA, sanitizeSingleLine } from '../../js/app/shell.js';
import { t } from '../i18n';
import { CliLogo } from '../ui/CliLogo';
import { Chip } from '../ui/parts';
import { MemberFields } from './MemberFields';
import { entryKey, optionFor, providerName, rankLabel, type DraftMember } from './rules';
import type { TeamDraft, TeamSource } from './useTeamDraft';

export interface DragState { id: number; over: number | null }

export function MemberRow({ source, draft, member, index, drag, setDrag }: {
  source: TeamSource; draft: TeamDraft; member: DraftMember; index: number;
  drag: DragState | null; setDrag: (drag: DragState | null) => void;
}) {
  const pointer = useRef<{ x: number; y: number; moved: boolean } | null>(null);
  const stored = source.entries.find(entry => entryKey(entry) === entryKey(member));
  const result = draft.current.results.get(entryKey(member));
  const open = draft.current.openMembers.has(member.id);
  const moveArrow = (delta: number) => {
    const to = index + delta;
    draft.move(index, to);
    requestAnimationFrame(() => {
      const row = document.querySelector<HTMLElement>(`[data-member-id="${member.id}"]`);
      const direction = to === 0 ? 'down' : to === draft.current.entries.length - 1 ? 'up' : delta < 0 ? 'up' : 'down';
      row?.querySelector<HTMLButtonElement>(`[data-direction="${direction}"]`)?.focus();
    });
  };
  const targetAt = (x: number, y: number) => {
    const target = document.elementFromPoint(x, y)?.closest<HTMLElement>('[data-member-index]');
    return target?.closest('[data-editor-role]')?.getAttribute('data-editor-role') === source.id
      ? Number(target.dataset.memberIndex) : null;
  };
  return (
    <li className={`chain-slot agents-edit-slot${drag?.id === member.id ? ' dragging' : ''}${drag?.over === index && drag.id !== member.id ? ' drag-over' : ''}`}
      data-member-index={index} data-member-id={member.id}>
      <div className="agents-edit-summary">
        <button type="button" className="agents-grip" aria-label={t('agents.grip', { rank: rankLabel(index) })}
          data-focus-key={`agent-grip-${source.id}-${member.id}`} disabled={draft.current.busy}
          onKeyDown={event => {
            if (event.key === 'ArrowUp' || event.key === 'ArrowDown') {
              event.preventDefault();
              draft.move(index, index + (event.key === 'ArrowUp' ? -1 : 1));
            }
          }}
          onPointerDown={event => {
            if (event.button !== 0) return;
            pointer.current = { x: event.clientX, y: event.clientY, moved: false };
            event.currentTarget.setPointerCapture(event.pointerId);
          }}
          onPointerMove={event => {
            const start = pointer.current;
            if (!start) return;
            if (Math.hypot(event.clientX - start.x, event.clientY - start.y) >= 4) start.moved = true;
            if (start.moved) setDrag({ id: member.id, over: targetAt(event.clientX, event.clientY) });
          }}
          onPointerUp={event => {
            if (pointer.current?.moved) {
              const to = targetAt(event.clientX, event.clientY);
              if (to !== null) draft.move(index, to);
            }
            pointer.current = null;
            setDrag(null);
          }}
          onPointerCancel={() => { pointer.current = null; setDrag(null); }}>⋮⋮</button>
        {source.runtime && <CliLogo cli={member.cli} />}
        <div className="agents-entry-content">
          <div className="agents-rank af-mono">{index + 1}. {rankLabel(index)}</div>
          <div className="agents-entry-name">
            {sanitizeSingleLine(source.runtime ? optionFor(source, member.cli)?.label || member.cli : providerName(member.provider))} ·{' '}
            <span className="af-mono">{sanitizeSingleLine(member.model || t('agents.modelDefault'))}</span>
          </div>
          <div className="agents-entry-provider af-mono">{sanitizeSingleLine(providerName(member.provider))}</div>
          <div className={stored?.eligible ? 'agents-entry-ready af-mono' : 'agents-entry-unavailable af-mono'}>
            {stored ? (stored.eligible ? t('agents.ready') : sanitizeSingleLine(stored.reason || NO_DATA)) : t('agents.notTested')}
          </div>
          {stored?.warning && <div className="agents-warning af-mono">{sanitizeSingleLine(stored.warning)}</div>}
          {member.goodAtText && <div className="agents-tags">{member.goodAtText.split(',').map((label, i) => (
            <Chip key={i}>{sanitizeSingleLine(label.trim())}</Chip>
          ))}</div>}
          {result && <div className={result.status === 'ok' ? 'agents-entry-ready af-mono' : 'agents-entry-unavailable af-mono'} role="status">
            {sanitizeSingleLine(result.message || result.label || t(result.status === 'ok' ? 'agents.testOk' : 'agents.testFailed'))}
          </div>}
        </div>
        <div className="agents-order-buttons">
          <button type="button" className="af-btn af-btn-xs" aria-expanded={open}
            aria-label={t('agents.editRank', { rank: rankLabel(index) })}
            data-focus-key={`agent-edit-${source.id}-${member.id}`} disabled={draft.current.busy}
            onClick={() => { if (open) draft.current.openMembers.delete(member.id); else draft.current.openMembers.add(member.id); draft.redraw(); }}>✎</button>
          {index > 0 && <button type="button" className="af-btn af-btn-xs" data-direction="up"
            disabled={draft.current.busy} aria-label={t('agents.moveUp', { rank: rankLabel(index) })}
            data-focus-key={`agent-up-${source.id}-${index}`} onClick={() => moveArrow(-1)}>↑</button>}
          {index < draft.current.entries.length - 1 && <button type="button" className="af-btn af-btn-xs" data-direction="down"
            disabled={draft.current.busy} aria-label={t('agents.moveDown', { rank: rankLabel(index) })}
            data-focus-key={`agent-down-${source.id}-${index}`} onClick={() => moveArrow(1)}>↓</button>}
        </div>
      </div>
      {open && <MemberFields source={source} member={member} index={index} draft={draft} />}
    </li>
  );
}
