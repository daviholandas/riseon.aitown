import { useState } from 'react';
import { actions, NO_DATA, safeHttpsUrl, sanitizeSingleLine } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import type { StepProps } from './types';
import { Primary } from './Primary';

export function PullRequest({ prep, busy, readOnly, run, onCancel }: StepProps) {
  const [stillOpen, setStillOpen] = useState(false);
  const safe = safeHttpsUrl(prep.pr?.url || '');
  const url = safe && new URL(safe).hostname.toLowerCase() === 'github.com' ? safe : null;
  const number = prep.pr?.number == null ? NO_DATA : String(prep.pr.number);
  return (
    <div className="prepare-body">
      <strong>{t('prep.prOpen', { number })}</strong>
      <p>{t('prep.prReview', { branch: sanitizeSingleLine(prep.default_branch) || NO_DATA })}</p>
      {url && (
        <a className="af-btn af-btn-xs" href={url} target="_blank" rel="noopener noreferrer">
          {t('prep.prLink', { number })}
        </a>
      )}
      {stillOpen && <p role="status">{t('prep.stillOpen')}</p>}
      {!readOnly && (
        <div className="projects-actions">
          <button
            type="button"
            className="af-btn af-btn-crit af-btn-xs"
            data-focus-key="prep-cancel"
            disabled={busy}
            onClick={onCancel}
          >
            {t('prep.cancel')}
          </button>
        </div>
      )}
      {!readOnly && (
        <Primary
          focusKey="prep-check-merge"
          disabled={busy}
          onClick={() =>
            void run(async () => {
              const result = await actions.refreshPreparation(prep.repo);
              setStillOpen(result.state !== 'merged');
            })
          }
        >
          {t('prep.mergeShort')}
        </Primary>
      )}
    </div>
  );
}
