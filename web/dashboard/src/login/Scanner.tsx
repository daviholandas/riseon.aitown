import { t } from '../i18n';

export function Scanner({ granted }: { granted: boolean }) {
  return (
    <div className={granted ? 'scanner unlocked' : 'scanner'}>
      <div className="scanner-hazard" />
      <div className="scanner-line" />
      <div className="lock-emblem">
        <span className="lock-ring" />
        <svg width="22" height="22" viewBox="0 0 24 24" fill="none" aria-hidden="true">
          <path className="lock-shackle" d="M8 11V7.8a4 4 0 0 1 8 0V11" strokeWidth="2" strokeLinecap="square" />
          <rect className="lock-body" x="5" y="11" width="14" height="9.5" rx="2" strokeWidth="1.9" />
          <circle className="lock-pin" cx="12" cy="15.5" r="1.4" />
        </svg>
      </div>
      <div className="scanner-text">
        <div role="status">
          <div className="scanner-label">{t(granted ? 'login.granted' : 'login.locked')}</div>
          <div className="scanner-detail">{t(granted ? 'login.grantedDetail' : 'login.lockedDetail')}</div>
        </div>
        <div className="scan-bars" aria-hidden="true">
          <span />
          <span />
          <span />
          <span />
          <span />
        </div>
      </div>
    </div>
  );
}
