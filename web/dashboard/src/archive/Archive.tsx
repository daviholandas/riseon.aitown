import {
  actions,
  formatDateTime,
  itemKey,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  state,
  type ArchivedItem,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { Chip } from '../ui/parts';

function ArchiveCard({ item }: { item: ArchivedItem }) {
  const key = itemKey(item.repo, item.number);
  const pending = Boolean(state.pendingItems[key]);
  const issueUrl = safeHttpsUrl(item.url);
  const completed = item.outcome === 'completed';
  const reason = item.archived_reason ? sanitizeText(item.archived_reason).trim() : '';

  return (
    <article
      className={completed ? 'af-card af-rail-acid archive-card' : 'af-card archive-card'}
      data-item-key={key}
      aria-busy={pending ? true : undefined}
    >
      <div className="af-row archive-card-head">
        <div className="archive-card-meta">
          <span className="af-mono archive-repo">{sanitizeSingleLine(`${item.repo} #${item.number}`)}</span>
          <Chip tone={completed ? 'acid' : undefined}>
            {t(completed ? 'archive.outcomeCompleted' : 'archive.outcomeCancelled')}
          </Chip>
        </div>
        <time className="af-mono archive-date" dateTime={item.archived_at || ''}>
          {formatDateTime(item.archived_at)}
        </time>
      </div>

      <h2 className="archive-card-title">{sanitizeSingleLine(item.title)}</h2>

      {reason && (
        <p className="archive-reason">
          <span className="af-mono archive-reason-label">{`${t('archive.reasonLabel')}: `}</span>
          <span>{reason}</span>
        </p>
      )}

      <div className="archive-card-actions">
        {issueUrl && (
          <a className="af-btn af-btn-xs" href={issueUrl} target="_blank" rel="noopener noreferrer">
            <Icon name="external" className="icon icon-xs" />
            <span>{t('archive.openIssue')}</span>
          </a>
        )}
        <button
          type="button"
          className="af-btn af-btn-forge af-btn-xs"
          data-focus-key={`archive-restore:${key}`}
          disabled={pending}
          onClick={() => void actions.unarchiveItem(item)}
        >
          <Icon name="refresh" className="icon icon-xs" />
          <span>{t('archive.restore')}</span>
        </button>
      </div>
    </article>
  );
}

export function Archive() {
  const { data, loading, error } = state.archive;
  const items = data?.items ?? [];
  const nextBefore = data?.nextBefore ?? '';

  return (
    <main id="main-content" className="af-main archive-main" tabIndex={-1}>
      <div className="af-stack">
        <header className="archive-header">
          <button
            type="button"
            className="af-btn af-btn-xs"
            data-focus-key="archive-back"
            onClick={() => actions.navigate('board')}
          >
            <Icon name="back" className="icon icon-xs" />
            <span>{t('archive.back')}</span>
          </button>
          <h1 className="af-display archive-title">{t('archive.title')}</h1>
        </header>

        {loading && !data && (
          <section className="af-card" role="status">
            <p className="team-muted">{t('archive.loading')}</p>
          </section>
        )}

        {error && (
          <section className="af-card af-rail-crit archive-error" role="alert">
            <p className="team-text">{error}</p>
            <div className="archive-card-actions">
              <button
                type="button"
                className="af-btn af-btn-xs"
                data-focus-key="archive-retry"
                onClick={() => void actions.loadArchive()}
              >
                {t('archive.retry')}
              </button>
            </div>
          </section>
        )}

        {!loading && !error && data && items.length === 0 && (
          <section className="af-card archive-empty">
            <p className="team-muted">{t('archive.empty')}</p>
          </section>
        )}

        {items.length > 0 && (
          <div className="af-stack archive-list">
            {items.map((item) => (
              <ArchiveCard key={itemKey(item.repo, item.number)} item={item} />
            ))}
          </div>
        )}

        {nextBefore && (
          <div className="archive-more">
            <button
              type="button"
              className="af-btn"
              data-focus-key="archive-more"
              disabled={loading}
              onClick={() => void actions.loadArchive(nextBefore)}
            >
              {t('archive.loadMore')}
            </button>
          </div>
        )}
      </div>
    </main>
  );
}
