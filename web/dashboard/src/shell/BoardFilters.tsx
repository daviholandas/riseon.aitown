import { actions, PRIORITIES, state, TYPES, type Filters } from '../../js/app/shell.js';
import { filterRepos, filtersActive, NO_TYPE } from '../board/filters';
import { t, type MessageKey } from '../i18n';
import { Icon } from '../ui/Icon';

interface Option {
  id: string;
  label: string;
}

// BoardFilters lives in the side menu, because the board of the prototype has no place for it.
export function BoardFilters({ collapsed, onExpand, choose }: { collapsed: boolean; onExpand: () => void; choose: (run: () => unknown) => () => void }) {
  const active = filtersActive();
  const onArchive = state.route.view === 'archive';
  const head = (
    <>
      <span className="sidebar-dot-wrap" aria-hidden="true">
        <Icon name="filter" className="icon icon-nav" />
        {active && <span className="status-dot status-dot-live" />}
      </span>
      <span className="sidebar-label">{t('filters.title')}</span>
    </>
  );
  const archiveBtn = (
    <button
      type="button"
      className="sidebar-item"
      data-focus-key="sidebar-archive"
      data-tooltip={t('archive.nav')}
      aria-label={t('archive.nav')}
      aria-current={onArchive ? 'page' : undefined}
      onClick={choose(() => actions.navigate('archive'))}
    >
      <Icon name="archive" className="icon icon-nav" />
      <span className="sidebar-label">{t('archive.nav')}</span>
    </button>
  );
  if (collapsed) {
    return (
      <div className="sidebar-group sidebar-filters">
        {!onArchive && (
          <button
            type="button"
            className="sidebar-item"
            data-focus-key="sidebar-filters"
            data-tooltip={t('filters.title')}
            aria-label={t('filters.title')}
            onClick={onExpand}
          >
            {head}
          </button>
        )}
        {archiveBtn}
      </div>
    );
  }
  const repos = filterRepos().map((repo) => ({ id: repo, label: repo }));
  return (
    <div className="sidebar-group sidebar-filters" role="group" aria-label={t('filters.title')}>
      {!onArchive && (
        <>
          <div className="sidebar-filters-title">{head}</div>
          <Filter name="repo" label="filters.repo" all="filters.allRepos" options={repos} />
          <Filter name="type" label="filters.type" all="filters.allTypes" options={[...TYPES, { id: NO_TYPE, label: t('filters.noType') }]} />
          <Filter name="priority" label="filters.priority" all="filters.allPriorities" options={PRIORITIES} />
          {active && (
            <button type="button" className="af-btn af-btn-xs" data-focus-key="filter-reset" onClick={() => actions.resetFilters()}>
              {t('filters.clear')}
            </button>
          )}
        </>
      )}
      {archiveBtn}
    </div>
  );
}

function Filter({ name, label, all, options }: { name: keyof Filters; label: MessageKey; all: MessageKey; options: Option[] }) {
  return (
    <label className="sidebar-filter">
      <span>{t(label)}</span>
      <select id={`filter-${name}`} value={state.filters[name]} onChange={(event) => actions.setFilter(name, event.target.value)}>
        <option value="all">{t(all)}</option>
        {options.map((option) => (
          <option key={option.id} value={option.id}>
            {option.label}
          </option>
        ))}
      </select>
    </label>
  );
}
