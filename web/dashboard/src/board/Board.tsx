import { useEffect, useRef, useState } from 'react';
import { actions, itemKey, sanitizeSingleLine, STAGES, state, type BoardItem, type Stage } from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';
import { BoardCard } from './BoardCard';
import { filtersActive, matchesFilters } from './filters';

const STAGE_LABEL_KEYS: Record<Stage, MessageKey> = {
  backlog: 'board.stage.backlog',
  refining: 'board.stage.refining',
  ready: 'board.stage.ready',
  'in-progress': 'board.stage.in-progress',
  review: 'board.stage.review',
  'pull-request': 'board.stage.pull-request',
  staging: 'board.stage.staging',
  done: 'board.stage.done',
};

export function Board() {
  const railRef = useRef<HTMLDivElement>(null);
  const pillRefs = useRef<Partial<Record<Stage, HTMLButtonElement | null>>>({});
  const draggedRef = useRef<BoardItem | null>(null);
  const [dragged, setDragged] = useState<BoardItem | null>(null);
  const [dropOver, setDropOver] = useState<Stage | null>(null);

  const activeStage: Stage = STAGES.some((s) => s.id === state.boardStage) ? state.boardStage : 'in-progress';
  const allItems = state.board.data?.items ?? [];
  const filtered = allItems.filter(matchesFilters);
  const stageItems = filtered.filter((item) => item.stage === activeStage);
  const filtering = filtersActive();
  const hasData = Boolean(state.board.data);

  // Scroll the active pill horizontally inside the rail without scrolling the page vertically.
  useEffect(() => {
    const rail = railRef.current;
    const pill = pillRefs.current[activeStage];
    if (!rail || !pill) return;
    const railRect = rail.getBoundingClientRect();
    const pillRect = pill.getBoundingClientRect();
    if (pillRect.left < railRect.left) {
      rail.scrollLeft += pillRect.left - railRect.left;
    } else if (pillRect.right > railRect.right) {
      rail.scrollLeft += pillRect.right - railRect.right;
    }
  }, [activeStage, hasData]);

  const counts = new Map<Stage, number>(STAGES.map((s) => [s.id, 0]));
  for (const item of filtered) {
    counts.set(item.stage, (counts.get(item.stage) ?? 0) + 1);
  }

  const endDrag = () => {
    draggedRef.current = null;
    setDragged(null);
    setDropOver(null);
    state.isDragging = false;
    actions.flushPendingRender();
  };

  const startDrag = (item: BoardItem) => {
    draggedRef.current = item;
    setDragged(item);
    state.isDragging = true;
  };

  const allowedMoves = dragged && Array.isArray(dragged.allowed_moves) ? dragged.allowed_moves : [];

  const onRailKeyDown = (index: number, event: React.KeyboardEvent<HTMLButtonElement>) => {
    if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return;
    event.preventDefault();
    const delta = event.key === 'ArrowRight' ? 1 : -1;
    const next = STAGES[(index + delta + STAGES.length) % STAGES.length];
    pillRefs.current[next.id]?.focus();
  };

  const renderContent = () => {
    if (state.board.loading && !state.board.data) {
      return (
        <p className="af-mono board-empty" role="status">
          {t('board.loading')}
        </p>
      );
    }
    if (state.board.error && !state.board.data) {
      return (
        <div className="af-card af-rail-crit board-error" role="alert">
          <p>{sanitizeSingleLine(state.board.error)}</p>
          <button type="button" className="af-btn af-btn-crit af-btn-xs" onClick={() => actions.loadBoard()}>
            {t('board.retry')}
          </button>
        </div>
      );
    }
    if (allItems.length === 0) {
      return <p className="af-mono board-empty">{t('board.emptyAll')}</p>;
    }
    return (
      <>
        <div
          ref={railRef}
          className="board-stage-rail"
          role="group"
          aria-label={t('board.stagesLabel')}
          data-scroll-key="board-stage-rail"
        >
          {STAGES.map((stage, index) => {
            const count = counts.get(stage.id) ?? 0;
            const active = stage.id === activeStage;
            const validDrop = Boolean(dragged && allowedMoves.includes(stage.id));
            const invalidDrop = Boolean(dragged && !validDrop);
            const cls = [
              'board-stage-pill',
              validDrop ? 'is-drop-valid' : '',
              invalidDrop ? 'is-drop-invalid' : '',
              dropOver === stage.id && validDrop ? 'is-drop-over' : '',
            ]
              .filter(Boolean)
              .join(' ');
            return (
              <button
                key={stage.id}
                ref={(node) => {
                  pillRefs.current[stage.id] = node;
                }}
                type="button"
                className={cls}
                data-stage={stage.id}
                data-focus-key={`stage-pill-${stage.id}`}
                aria-pressed={active}
                aria-label={t('board.stageAria', {
                  name: stage.label,
                  count: String(count),
                  unit: t(count === 1 ? 'board.taskOne' : 'board.taskMany'),
                })}
                onClick={() => actions.setBoardStage(stage.id)}
                onKeyDown={(event) => onRailKeyDown(index, event)}
                onDragOver={(event) => {
                  const activeItem = draggedRef.current;
                  const allowed = activeItem && Array.isArray(activeItem.allowed_moves) ? activeItem.allowed_moves : [];
                  if (!activeItem || !allowed.includes(stage.id)) return;
                  event.preventDefault();
                  event.dataTransfer.dropEffect = 'move';
                  if (dropOver !== stage.id) setDropOver(stage.id);
                }}
                onDragLeave={() => {
                  if (dropOver === stage.id) setDropOver(null);
                }}
                onDrop={(event) => {
                  const item = draggedRef.current;
                  if (!item) return;
                  event.preventDefault();
                  const allowed = Array.isArray(item.allowed_moves) && item.allowed_moves.includes(stage.id);
                  endDrag();
                  if (allowed) void actions.moveItem(item, stage.id);
                }}
              >
                {t(STAGE_LABEL_KEYS[stage.id])}
              </button>
            );
          })}
        </div>

        {stageItems.length === 0 ? (
          <p className="af-mono board-empty">{t('board.emptyStage')}</p>
        ) : (
          stageItems.map((item) => (
            <BoardCard
              key={itemKey(item.repo, item.number)}
              item={item}
              dragging={Boolean(dragged && itemKey(dragged.repo, dragged.number) === itemKey(item.repo, item.number))}
              onDragStart={startDrag}
              onDragEnd={endDrag}
            />
          ))
        )}
      </>
    );
  };

  return (
    <main id="main-content" className="af-main board-main" tabIndex={-1}>
      <div className="af-stack board-stack">
        <div className="af-row">
          <h1 className="af-display board-title">{t('board.title')}</h1>
          <span className="af-mono board-count">
            {filtering
              ? t('board.filteredCount', { shown: String(filtered.length), total: String(allItems.length) })
              : t('board.stageCount')}
          </span>
        </div>
        {renderContent()}
      </div>
    </main>
  );
}
