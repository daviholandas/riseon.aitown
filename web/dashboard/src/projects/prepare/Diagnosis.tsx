import { actions, sanitizeSingleLine, sanitizeText } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import type { StepProps } from './types';
import { DiagnosisSummary } from './DiagnosisSummary';
import { Primary } from './Primary';

export function Diagnosis({ prep, busy, readOnly, run, onCancel, onDismiss }: StepProps) {
  if (readOnly && prep.diagnosis) {
    return (
      <div className="prepare-body">
        <DiagnosisSummary diagnosis={prep.diagnosis} />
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
            focusKey="prep-refresh-diag"
            disabled={busy}
            onClick={() => void run(() => actions.loadPreparations(true))}
          >
            {t('prep.refresh')}
          </Primary>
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
            className="af-btn af-btn-crit af-btn-xs"
            data-focus-key="prep-cancel"
            disabled={busy}
            onClick={onCancel}
          >
            {t('prep.cancel')}
          </button>
          <button
            type="button"
            className="af-btn af-btn-xs"
            data-focus-key="projects-refresh"
            disabled={busy}
            onClick={() => void run(() => actions.loadPreparations(true))}
          >
            {t('prep.refresh')}
          </button>
          <button type="button" className="af-btn af-btn-xs" onClick={onDismiss}>
            {t('prep.close')}
          </button>
        </div>
      )}
      {!readOnly && (
        <Primary
          focusKey="prep-retry"
          disabled={busy}
          onClick={() => void run(() => actions.retryPreparation(prep.repo))}
        >
          {t('prep.retryShort')}
        </Primary>
      )}
    </div>
  );
}
