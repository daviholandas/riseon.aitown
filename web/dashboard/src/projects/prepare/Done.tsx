import { actions, sanitizeSingleLine } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import type { StepProps } from './types';
import { Primary } from './Primary';

export function Done({ prep, onDismiss }: StepProps) {
  return (
    <div className="prepare-body">
      <strong>{t('prep.connected', { repo: sanitizeSingleLine(prep.repo) })}</strong>
      <p>{t('prep.connectedDetail')}</p>
      <button type="button" className="af-btn af-btn-xs" onClick={onDismiss}>
        {t('prep.close')}
      </button>
      <Primary focusKey="prep-board" onClick={() => actions.navigate('board')}>
        {t('prep.boardShort')}
      </Primary>
    </div>
  );
}
