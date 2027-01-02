import { actions, state, toggleTheme } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { Logo } from '../ui/Logo';
import { NavButton } from './NavButton';
import { destinations } from './navigation';
import { AlertsPill, LivePill } from './StatusPills';
import { MobileMenu } from './MobileMenu';

export function Header({ desktop }: { desktop: boolean }) {
  const dark = state.theme === 'dark';
  return (
    <header className="topbar">
      <div className="brand">
        <span className="brand-mark">
          <Logo size={26} />
        </span>
        <span className="brand-title">{t('brand.name')}</span>
      </div>
      {desktop ? (
        <>
          <nav className="primary-nav" aria-label={t('nav.label')}>
            {Object.values(destinations()).map((to) => (
              <NavButton key={to.view} to={to} className="nav-btn" prefix="nav" />
            ))}
          </nav>
          <div className="topbar-actions">
            <LivePill />
            <AlertsPill />
            <button
              type="button"
              className="btn btn-primary btn-sm"
              data-focus-key="header-new-item"
              onClick={() => actions.openCreateModal()}
            >
              <Icon name="plus" className="icon icon-xs" />
              {t('header.newItem')}
            </button>
            <button
              type="button"
              className="icon-btn"
              aria-label={t('header.refresh')}
              title={t('header.refresh')}
              data-focus-key="header-refresh"
              onClick={() => void actions.refreshAll(false)}
            >
              <Icon name="refresh" />
            </button>
            <button
              type="button"
              className="icon-btn"
              aria-label={t(dark ? 'header.themeToLight' : 'header.themeToDark')}
              title={t(dark ? 'header.themeLightTitle' : 'header.themeDarkTitle')}
              data-focus-key="header-theme"
              onClick={() => toggleTheme()}
            >
              <Icon name={dark ? 'sun' : 'moon'} />
            </button>
            <button
              type="button"
              className="icon-btn"
              aria-label={t('header.logout')}
              title={t('header.logout')}
              data-focus-key="header-logout"
              onClick={() => void actions.logout()}
            >
              <Icon name="logout" />
            </button>
          </div>
        </>
      ) : (
        <div className="topbar-actions">
          <LivePill />
          <MobileMenu />
        </div>
      )}
    </header>
  );
}
