import { useEffect, useState } from 'react';
import {
  actions,
  CLI_LABELS,
  formatDurationBetween,
  hasClaimConflict,
  isClosed,
  isRemoved,
  itemKey,
  priorityLabel,
  sanitizeSingleLine,
  shortReason,
  stageLabel,
  state,
  typeLabel,
  workStatusMeta,
  type BoardItem,
  type Stage,
  type WorkStatus,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { Chip, StageBar } from '../ui/parts';

const STAGE_BAR_STAGES = new Set<Stage>(['in-progress', 'review', 'pull-request', 'staging']);

function railClass(item: BoardItem, ws: WorkStatus, conflict: boolean): string {
  if (item.blocked || conflict) return ' af-rail-crit';
  if (item.type === 'security') return ' af-rail-sec';
  if (ws.isRunning) return ' af-rail-plasma';
  if (ws.state === 'waiting' && ws.waitKind === 'owner') return ' af-rail-forge';
  if (item.stage === 'done') return ' af-rail-acid';
  return '';
}

function RightChip({ item, conflict }: { item: BoardItem; conflict: boolean }) {
  if (conflict) return <Chip tone="crit">{t('board.conflict')}</Chip>;
  if (item.parts) {
    const { total, accepted } = item.parts;
    return (
      <Chip tone="plasma">
        {t('board.parts', {
          total: String(total),
          accepted: String(accepted),
          partsWord: t(total === 1 ? 'board.partOne' : 'board.partMany'),
          acceptedWord: t(accepted === 1 ? 'board.acceptedOne' : 'board.acceptedMany'),
        })}
      </Chip>
    );
  }
  const checks = item.pr?.checks;
  if (checks === 'passing') return <Chip tone="acid">{t('board.checksOk')}</Chip>;
  if (checks === 'failing') return <Chip tone="crit">{t('board.ciFailing')}</Chip>;
  if (checks === 'pending') return <Chip tone="warn">{t('board.ciPending')}</Chip>;
  return null;
}

// Local timer keeps the rest of the board from re-rendering every second.
function RunningStatus({ cli, label, since }: { cli?: string | null; label: string; since: string | null }) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!since) return undefined;
    const id = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(id);
  }, [since]);
  const program = cli ? CLI_LABELS[cli] || cli : '';
  const duration = since ? formatDurationBetween(since, null, now) : '';
  const parts = [program, label].filter(Boolean).join(' · ');
  return (
    <div className="af-mono board-card-status board-status-plasma">
      {`● ${sanitizeSingleLine(parts)}${duration ? ` ${duration}` : ''}`}
    </div>
  );
}

function StatusLine({ item, ws, pending }: { item: BoardItem; ws: WorkStatus; pending?: string }) {
  if (pending) {
    return (
      <div className="af-mono board-card-status board-status-plasma" role="status">
        {pending}
      </div>
    );
  }
  if (ws.isRunning) return <RunningStatus cli={item.run?.cli} label={ws.label} since={ws.since} />;
  if (ws.state === 'blocked') return <div className="af-mono board-card-status board-status-crit">{shortReason(item)}</div>;
  if (ws.state !== 'waiting') return null;
  return (
    <div className={`af-mono board-card-status ${ws.waitKind === 'owner' ? 'board-status-warn' : 'board-status-muted'}`}>
      {sanitizeSingleLine(ws.label)}
    </div>
  );
}

interface BoardCardProps {
  item: BoardItem;
  dragging: boolean;
  onDragStart: (item: BoardItem) => void;
  onDragEnd: () => void;
}

export function BoardCard({ item, dragging, onDragStart, onDragEnd }: BoardCardProps) {
  const key = itemKey(item.repo, item.number);
  const pending = state.pendingItems[key];
  const projects = state.projects.data?.projects;
  const ws = workStatusMeta(item, projects);
  const conflict = hasClaimConflict(item);
  const allowed = Array.isArray(item.allowed_moves) ? item.allowed_moves : [];
  const draggable = allowed.length > 0 && !isClosed(item) && !pending;
  const showSensitive = Boolean(item.sensitive && item.type !== 'security');

  const cls = `af-card board-card${railClass(item, ws, conflict)}${dragging ? ' is-dragging' : ''}${pending ? ' is-pending' : ''}`;

  return (
    <article
      className={cls}
      data-repo={item.repo}
      data-number={item.number}
      data-stage={item.stage}
      draggable={draggable}
      aria-busy={pending ? true : undefined}
      onDragStart={
        draggable
          ? (event) => {
              event.dataTransfer.effectAllowed = 'move';
              event.dataTransfer.setData('text/plain', key);
              onDragStart(item);
            }
          : undefined
      }
      onDragEnd={draggable ? onDragEnd : undefined}
    >
      <div className="af-row board-card-top">
        <div className="board-card-badges">
          {item.type && <Chip tone={item.type === 'security' ? 'sec' : undefined}>{typeLabel(item.type).toUpperCase()}</Chip>}
          {item.priority && <Chip tone={item.priority === 'high' ? 'forge' : undefined}>{priorityLabel(item.priority).toUpperCase()}</Chip>}
          {showSensitive && <Chip tone="sec">{t('board.sensitive')}</Chip>}
          {isRemoved(item) && <Chip tone="crit">{t('board.removed')}</Chip>}
        </div>
        <RightChip item={item} conflict={conflict} />
      </div>

      <button
        type="button"
        className="board-card-title"
        data-focus-key={`open:${key}`}
        onClick={() => actions.openItem(item.repo, item.number)}
      >
        {sanitizeSingleLine(`${item.repo} #${item.number} — ${item.title}`)}
      </button>

      <StatusLine item={item} ws={ws} pending={pending?.label} />
      {STAGE_BAR_STAGES.has(item.stage) && (
        <StageBar stage={item.stage} running={ws.isRunning} label={t('board.stageBarLabel', { stage: stageLabel(item.stage) })} />
      )}
    </article>
  );
}
