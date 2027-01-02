import { actions, sanitizeSingleLine, sanitizeText } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import type { StepProps } from './types';

export function Diagnosis({ prep, busy, readOnly, run, onCancel, onDismiss }: StepProps) {
  if (readOnly && prep.diagnosis) {
    const diagnosis = prep.diagnosis;
    return (
      <div className="prepare-body">
        <strong>{t('prep.summary')}</strong>
        <p>{sanitizeText(diagnosis.summary)}</p>
        {!!diagnosis.languages?.length && (
          <p>{t('prep.languages', { languages: diagnosis.languages.map(sanitizeSingleLine).join(', ') })}</p>
        )}
        {diagnosis.tests_need_docker && <p>{t('prep.docker')}</p>}
        {!!diagnosis.risks?.length && (
          <>
            <strong>{t('prep.risks')}</strong>
            <ul>
              {diagnosis.risks.map((risk, i) => (
                <li key={i}>{sanitizeText(risk)}</li>
              ))}
            </ul>
          </>
        )}
        {!!diagnosis.missing?.length && (
          <>
            <strong>{t('prep.missing')}</strong>
            <ul>
              {diagnosis.missing.map((item, i) => (
                <li key={i}>{sanitizeText(item)}</li>
              ))}
            </ul>
          </>
        )}
      </div>
    );
  }
  if (prep.state !== 'failed') {
    return (
      <div className="prepare-body">
        <p>{t('prep.analyzing', { repo: sanitizeSingleLine(prep.repo) })}</p>
        <p>{t('prep.analyzingDetail')}</p>
        {!readOnly && (
          <div className="projects-actions">
            <button
              type="button"
              className="af-btn"
              data-focus-key="prep-refresh-diag"
              disabled={busy}
              onClick={() => void run(() => actions.loadPreparations(true))}
            >
              {t('prep.refresh')}
            </button>
            <button
              type="button"
              className="af-btn af-btn-crit"
              data-focus-key="prep-cancel"
              disabled={busy}
              onClick={onCancel}
            >
              {t('prep.cancel')}
            </button>
          </div>
        )}
      </div>
    );
  }
  const title =
    prep.error_kind === 'unsupported'
      ? 'prep.unsupported'
      : prep.error_kind === 'missing_toolchain'
        ? 'prep.missingTools'
        : 'prep.failed';
  return (
    <div className="prepare-body">
      <div role="alert">
        <strong>{t(title)}</strong>
        {prep.error && <p>{sanitizeText(prep.error)}</p>}
      </div>
      {!!prep.error_actions?.length && (
        <>
          <h3>{t('prep.errorActions')}</h3>
          <ul>
            {prep.error_actions.map((item, i) => (
              <li key={i}>{sanitizeText(item)}</li>
            ))}
          </ul>
        </>
      )}
      {!!prep.missing_toolchains?.length && (
        <>
          <h3>{t('prep.missingInventory')}</h3>
          <ul>
            {prep.missing_toolchains.map((item, i) => (
              <li key={i}>
                {sanitizeSingleLine(`${item.name} ${item.requested_version}`)}
                {item.suggested_override &&
                  ` → bright_sandbox_tools: { ${sanitizeSingleLine(item.suggested_override)} }`}
              </li>
            ))}
          </ul>
        </>
      )}
      {!readOnly && (
        <div className="projects-actions">
          <button
            type="button"
            className="af-btn af-btn-forge"
            data-focus-key="prep-retry"
            disabled={busy}
            onClick={() => void run(() => actions.retryPreparation(prep.repo))}
          >
            {t('prep.retry')}
          </button>
          <button
            type="button"
            className="af-btn af-btn-crit"
            data-focus-key="prep-cancel"
            disabled={busy}
            onClick={onCancel}
          >
            {t('prep.cancel')}
          </button>
          <button type="button" className="af-btn" onClick={onDismiss}>
            {t('prep.close')}
          </button>
        </div>
      )}
    </div>
  );
}
