import { sanitizeSingleLine, sanitizeText, type PrepareDiagnosis } from '../../../js/app/shell.js';
import { t } from '../../i18n';

export function DiagnosisSummary({ diagnosis }: { diagnosis: PrepareDiagnosis }) {
  return (
    <div className="chain-slot prepare-summary">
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
