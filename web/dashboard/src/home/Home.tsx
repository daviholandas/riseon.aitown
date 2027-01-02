import {
  AWAITING_OWNER_MERGE_CHIP,
  OWNER_ACTION_LABELS,
  actions,
  hasClaimConflict,
  isAwaitingOwnerMerge,
  isClosed,
  isRemoved,
  itemKey,
  safeHttpsUrl,
  sanitizeSingleLine,
  shortReason,
  state,
  type BoardItem,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { Chip } from '../ui/parts';

const ACTIVE_STAGES = new Set(['in-progress', 'review', 'pull-request', 'staging']);

function HomeCard({ item, pending }: { item: BoardItem; pending?: { label: string } }) {
  const key = itemKey(item.repo, item.number);
  const conflict = hasClaimConflict(item);
  const isBlocked = item.owner_action === 'unblock' || Boolean(item.blocked);
  const awaitingMerge = isAwaitingOwnerMerge(item);
  const isCrit = conflict || isBlocked;

  const chipLabel = conflict
    ? t('home.conflictChip')
    : (item.owner_action && OWNER_ACTION_LABELS[item.owner_action]) ||
      (isBlocked
        ? t('home.blockedChip')
        : awaitingMerge
          ? AWAITING_OWNER_MERGE_CHIP
          : t('home.decisionNeeded'));

  const reason = !pending && item.blocked ? shortReason(item, 140) : null;
  const prodUrl = item.owner_action === 'approve_production' ? safeHttpsUrl(item.production_pr_url) : null;
  const prUrl = awaitingMerge && !isBlocked && item.pr ? safeHttpsUrl(item.pr.url) : null;

  let primaryAction = null;
  if (item.owner_action === 'approve_production') {
    // Production is never approved in the dashboard; only link to the deploy PR when safe.
    if (prodUrl) {
      primaryAction = (
        <a className="af-btn af-btn-forge af-btn-xs" href={prodUrl} target="_blank" rel="noopener noreferrer">
          {t('home.openProductionPr')}
        </a>
      );
    }
  } else if (item.owner_action === 'approve_spec' && Array.isArray(item.allowed_moves) && item.allowed_moves.includes('ready')) {
    primaryAction = (
      <button
        type="button"
        className="af-btn af-btn-forge af-btn-xs"
        data-focus-key={`home-action-${key}`}
        disabled={Boolean(pending)}
        onClick={() => void actions.moveItem(item, 'ready')}
      >
        {t('home.approvePlan')}
      </button>
    );
  } else if (item.owner_action === 'accept_history') {
    primaryAction = (
      <button
        type="button"
        className="af-btn af-btn-forge af-btn-xs"
        data-focus-key={`home-action-${key}`}
        disabled={Boolean(pending)}
        onClick={() => void actions.acceptHistory(item)}
      >
        {t('home.acceptHistory')}
      </button>
    );
  } else if (awaitingMerge && !isBlocked) {
    if (prUrl && item.pr) {
      primaryAction = (
        <a className="af-btn af-btn-forge af-btn-xs" href={prUrl} target="_blank" rel="noopener noreferrer">
          {t('home.openPr', { number: String(item.pr.number) })}
        </a>
      );
    }
  } else if (isBlocked) {
    primaryAction = (
      <button
        type="button"
        className="af-btn af-btn-forge af-btn-xs"
        data-focus-key={`home-action-${key}`}
        disabled={Boolean(pending)}
        onClick={() => void actions.retryItem(item)}
      >
        {t('home.retry')}
      </button>
    );
  }

  return (
    <article
      className={isCrit ? 'af-card af-rail-crit' : 'af-card af-rail-forge'}
      data-item-key={key}
      aria-busy={pending ? 'true' : undefined}
    >
      <div className="af-row home-card-head">
        <Chip tone={isCrit ? 'crit' : 'forge'}>{chipLabel}</Chip>
        <span className="home-repo af-mono">{sanitizeSingleLine(item.repo)}</span>
      </div>
      <div className="home-card-title">{`#${item.number} · ${sanitizeSingleLine(item.title)}`}</div>
      {pending ? (
        <div className="home-status home-status-pending af-mono" role="status" aria-live="polite">
          {pending.label}
        </div>
      ) : reason ? (
        <div className="home-status af-mono">{reason}</div>
      ) : null}
      <div className="home-actions">
        {conflict ? (
          <button
            type="button"
            className="af-btn af-btn-crit af-btn-xs"
            data-focus-key={`home-open-${key}`}
            disabled={Boolean(pending)}
            onClick={() => actions.openItem(item.repo, item.number)}
          >
            {t('home.inspectProof')}
          </button>
        ) : (
          <>
            <button
              type="button"
              className="af-btn af-btn-xs"
              data-focus-key={`home-open-${key}`}
              disabled={Boolean(pending)}
              onClick={() => actions.openItem(item.repo, item.number)}
            >
              {t('home.viewTask')}
            </button>
            {primaryAction}
          </>
        )}
      </div>
    </article>
  );
}

export function Home() {
  if (state.board.loading && !state.board.data) {
    return (
      <main id="main-content" className="af-main" tabIndex={-1}>
        <div className="af-stack">
          <section className="af-card af-rail-forge" aria-labelledby="owner-turn-heading">
            <div className="home-eyebrow af-mono">{t('home.eyebrow')}</div>
            <h1 id="owner-turn-heading" className="home-title af-display">
              {t('home.loading')}
            </h1>
          </section>
        </div>
      </main>
    );
  }

  if (state.board.error && !state.board.data) {
    return (
      <main id="main-content" className="af-main" tabIndex={-1}>
        <div className="af-stack">
          <section className="af-card af-rail-crit" role="alert">
            <p className="home-error">{state.board.error}</p>
            <div className="home-actions">
              <button type="button" className="af-btn af-btn-xs" onClick={() => void actions.refreshAll(false)}>
                {t('home.retryLoad')}
              </button>
            </div>
          </section>
        </div>
      </main>
    );
  }

  const items = state.board.data?.items || [];
  const ownerItems = items.filter((it) => !isClosed(it) && (it.needs_owner || isAwaitingOwnerMerge(it)));
  const ownerKeys = new Set(ownerItems.map((it) => itemKey(it.repo, it.number)));
  const conflictItems = items.filter((it) => !isClosed(it) && hasClaimConflict(it));
  const extraConflicts = conflictItems.filter((it) => !ownerKeys.has(itemKey(it.repo, it.number)));
  const activeCount = items.filter((it) => !isClosed(it) && !isRemoved(it) && ACTIVE_STAGES.has(it.stage)).length;
  const hasAttention = conflictItems.length > 0 || items.some((it) => !isClosed(it) && it.blocked);

  const title =
    ownerItems.length > 0
      ? t('home.titleDecisions')
      : hasAttention
        ? t('home.titleAttention')
        : items.length === 0
          ? t('home.titleWaiting')
          : t('home.titleNormal');

  const cards = [...ownerItems, ...extraConflicts];
  const autonomyNull = state.autonomy === null;

  return (
    <main id="main-content" className="af-main" tabIndex={-1}>
      <div className="af-stack">
        <section className="af-card af-rail-forge" aria-labelledby="owner-turn-heading">
          <div className="home-eyebrow af-mono">{t('home.eyebrow')}</div>
          <h1 id="owner-turn-heading" className="home-title af-display">
            {title}
          </h1>
          <div className="home-kpis af-mono">
            <div className="home-kpi">
              <div className="home-kpi-val home-kpi-warn">{ownerItems.length}</div>
              <div className="home-kpi-label">{t('home.kpiOwner')}</div>
            </div>
            <div className="home-kpi">
              <div className="home-kpi-val home-kpi-plasma">{activeCount}</div>
              <div className="home-kpi-label">{t('home.kpiActive')}</div>
            </div>
            <div className="home-kpi">
              <div
                className="home-kpi-val home-kpi-acid"
                aria-label={autonomyNull ? t('home.noData') : undefined}
              >
                {autonomyNull ? '—' : `${state.autonomy}%`}
              </div>
              <div className="home-kpi-label">{t('home.kpiAutonomy')}</div>
            </div>
          </div>
        </section>
        {cards.map((item) => {
          const key = itemKey(item.repo, item.number);
          return <HomeCard key={key} item={item} pending={state.pendingItems[key]} />;
        })}
      </div>
    </main>
  );
}
