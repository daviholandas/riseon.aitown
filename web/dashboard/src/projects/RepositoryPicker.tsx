import { useState } from 'react';
import {
  actions,
  ApiError,
  NO_DATA,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  state,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { Dialog } from '../ui/Dialog';
import { Chip } from '../ui/parts';
import { Readiness } from './Readiness';
import { useAction } from './useAction';

let filterDraft = '';
export function RepositoryPicker({
  initialRepo,
  onClose,
  onPrepared,
}: {
  initialRepo?: string;
  onClose: () => void;
  onPrepared: (repo: string) => void;
}) {
  const [filter, setFilter] = useState(filterDraft);
  const [selected, setSelected] = useState(initialRepo ?? '');
  const { busy, error, run } = useAction();
  const available = state.availableProjects;
  const repos = available.data?.repositories ?? [];
  const needle = filter.trim().toLocaleLowerCase();
  const filtered = repos.filter((r) => `${r.repo} ${r.description ?? ''}`.toLocaleLowerCase().includes(needle));
  const url = safeHttpsUrl(available.data?.installation_url || state.projects.data?.installation_url || '');
  const installUrl = url && new URL(url).hostname.toLowerCase() === 'github.com' ? url : null;
  const start = (repo: string) =>
    run(async () => {
      const exists = state.preparations.data?.preparations?.some(
        (p) => p.repo === repo && ['diagnosing', 'choices', 'pr_open', 'merged'].includes(p.state),
      );
      if (!exists) {
        try {
          await actions.startPreparation(repo);
        } catch (err) {
          if (!(err instanceof ApiError) || err.status !== 409) throw err;
          await actions.loadPreparations(true);
          const found = state.preparations.data?.preparations.some(
            (item) =>
              item.repo === repo && ['diagnosing', 'choices', 'pr_open', 'merged', 'failed'].includes(item.state),
          );
          if (!found) throw err;
        }
      }
      onPrepared(repo);
    });
  return (
    <Dialog title={t('projects.picker')} onClose={onClose} busy={busy} error={error}>
      <div className="projects-picker">
        <p>
          {t('projects.installHint')}{' '}
          {installUrl ? (
            <a className="project-install-link" href={installUrl} target="_blank" rel="noopener noreferrer">
              {t('projects.installLink')}
            </a>
          ) : (
            t('projects.installMissing')
          )}
        </p>
        {available.data?.warning && <p role="status">{sanitizeText(available.data.warning)}</p>}
        {available.error && <p role="alert">{sanitizeSingleLine(available.error)}</p>}
        <div className="projects-picker-tools">
          <input
            type="search"
            className="af-input"
            aria-label={t('projects.filter')}
            placeholder={t('projects.filterHint')}
            data-focus-key="available-repo-filter"
            value={filter}
            onChange={(e) => {
              filterDraft = e.target.value;
              setFilter(e.target.value);
            }}
          />
          <button
            type="button"
            className="af-btn"
            data-focus-key="projects-refresh-available"
            disabled={available.loading || available.refreshing || busy}
            onClick={() => void actions.refreshAvailableProjects()}
          >
            {t('projects.refresh')}
          </button>
        </div>
        {available.loading && !available.data ? (
          <p>{t('projects.loading')}</p>
        ) : !repos.length ? (
          <p>{t('projects.noRepos')}</p>
        ) : !filtered.length ? (
          <p>{t('projects.noResults')}</p>
        ) : (
          <ul className="available-repo-list projects-list">
            {filtered.map((r) => (
              <li key={r.repo} className="chain-slot projects-repo">
                <div className="projects-repo-name">
                  <strong className="af-mono">{sanitizeSingleLine(r.repo)}</strong>{' '}
                  <Chip>{r.private == null ? NO_DATA : t(r.private ? 'projects.private' : 'projects.public')}</Chip>{' '}
                  {r.connected && (
                    <Chip tone="acid">{t(r.paused ? 'projects.connectedPaused' : 'projects.connected')}</Chip>
                  )}{' '}
                  {r.archived && <Chip tone="warn">{t('projects.archived')}</Chip>}{' '}
                  {r.disabled && <Chip tone="crit">{t('projects.disabled')}</Chip>}
                </div>
                {r.description && <p>{sanitizeText(r.description)}</p>}
                {r.default_branch && (
                  <p>
                    {t('projects.branch', {
                      branch: sanitizeSingleLine(r.default_branch),
                    })}
                  </p>
                )}
                <div className="projects-actions">
                  <button
                    type="button"
                    className="af-btn"
                    disabled={busy || r.archived || r.disabled}
                    data-focus-key={`avail-check-${r.repo}`}
                    onClick={() => setSelected(r.repo)}
                  >
                    {t('projects.check')}
                  </button>
                  {!r.connected && (
                    <button
                      type="button"
                      className="af-btn af-btn-forge"
                      disabled={busy || r.archived || r.disabled}
                      data-focus-key={`avail-prepare-${r.repo}`}
                      onClick={() => void start(r.repo)}
                    >
                      {t('projects.start')}
                    </button>
                  )}
                </div>
              </li>
            ))}
          </ul>
        )}
        {selected && (
          <Readiness
            key={selected}
            repo={selected}
            onConnected={() => {
              setSelected('');
              onClose();
            }}
          />
        )}
      </div>
    </Dialog>
  );
}
