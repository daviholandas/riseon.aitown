import { useState } from 'react';
import { actions, sanitizeSingleLine, sanitizeText } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { ReadinessList } from '../ReadinessList';
import { Primary } from './Primary';
import { Dialog } from '../../ui/Dialog';
import type { StepProps } from './types';

export function Connection({ prep, busy, error, readOnly, run, onCancel, onConnected }: StepProps) {
  const [confirm, setConfirm] = useState(false);
  const report = prep.readiness;
  const missing = report?.checks?.find((item) => item.id === 'labels' && item.status === 'missing')?.items || [];
  return (
    <div className="prepare-body">
      <strong>{t('prep.merged')}</strong>
      <p>{t('prep.mergedDetail')}</p>
      {!!prep.branch_rules_steps?.length && (
        <>
          <h3>{t('prep.branchRules')}</h3>
          <ol>
            {prep.branch_rules_steps.map((step, i) => (
              <li key={i}>{sanitizeText(step)}</li>
            ))}
          </ol>
        </>
      )}
      {!!report?.checks?.length && <ReadinessList checks={report.checks} />}
      {!readOnly && (
        <div className="projects-actions">
          <button
            type="button"
            className="af-btn af-btn-xs"
            data-focus-key="prep-recheck"
            disabled={busy}
            onClick={() => void run(() => actions.refreshPreparation(prep.repo))}
          >
            {t('projects.recheck')}
          </button>
          {missing.length > 0 && (
            <button
              type="button"
              className="af-btn af-btn-xs"
              data-focus-key="prep-create-labels"
              disabled={busy}
              onClick={() => setConfirm(true)}
            >
              {t('projects.createLabels', { count: String(missing.length) })}
            </button>
          )}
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
          focusKey="prep-connect"
          disabled={busy || !report?.ready}
          onClick={() =>
            void run(async () => {
              await actions.connectPreparedProject(prep.repo);
              onConnected();
            })
          }
        >
          {t('projects.connect')}
        </Primary>
      )}
      {confirm && (
        <Dialog
          title={t('projects.createTitle')}
          onClose={() => setConfirm(false)}
          busy={busy}
          error={error}
          footer={
            <>
              <button type="button" className="af-btn" disabled={busy} onClick={() => setConfirm(false)}>
                {t('projects.cancel')}
              </button>
              <button
                type="button"
                className="af-btn af-btn-forge"
                data-focus-key="prep-labels-confirm"
                disabled={busy}
                onClick={() =>
                  void run(async () => {
                    await actions.createProjectLabels(prep.repo, missing);
                    await actions.refreshPreparation(prep.repo);
                    setConfirm(false);
                  })
                }
              >
                {t('projects.create')}
              </button>
            </>
          }
        >
          <p>{t('projects.createBody', { repo: sanitizeSingleLine(prep.repo) })}</p>
          <ul className="project-labels-preview">
            {missing.map((label, i) => (
              <li key={i}>{sanitizeSingleLine(label)}</li>
            ))}
          </ul>
        </Dialog>
      )}
    </div>
  );
}
