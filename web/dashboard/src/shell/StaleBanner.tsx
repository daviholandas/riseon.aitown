import { actions, formatTime, state } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';

export function StaleBanner() {
  const data = state.board.data;
  if (!data || (data.github_ok !== false && !data.stale)) return null;
  const down = data.github_ok === false;
  return (
    <div className={down ? 'alert-banner alert-banner-crit' : 'alert-banner'} role="alert">
      <div className="alert-banner-main">
        <Icon name="alert" />
        <span>{t(down ? 'stale.githubDown' : 'stale.outdated', { time: formatTime(data.generated_at) })}</span>
      </div>
      <button type="button" className="btn btn-secondary btn-sm" data-focus-key="stale-retry" onClick={() => void actions.refreshAll(false)}>
        {t('stale.retry')}
      </button>
    </div>
  );
}
