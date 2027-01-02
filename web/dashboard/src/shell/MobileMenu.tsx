import { useEffect, useRef, useState } from 'react';
import { actions, state, toggleTheme } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { NavButton } from './NavButton';
import { activeView, destinations } from './navigation';
import { AlertsPill } from './StatusPills';

// MobileMenu holds what has no place in the dock. It is a disclosure: Tab goes through it and Escape closes it.
export function MobileMenu() {
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const toggle = useRef<HTMLButtonElement>(null);
  const { projects, health } = destinations();
  const dark = state.theme === 'dark';
  const here = activeView() === 'projects' || activeView() === 'health';

  useEffect(() => {
    if (!open) return undefined;
    const outside = (event: Event) => {
      if (!box.current?.contains(event.target as Node)) setOpen(false);
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      setOpen(false);
      toggle.current?.focus();
    };
    const leave = () => setOpen(false);
    document.addEventListener('pointerdown', outside);
    document.addEventListener('focusin', outside);
    document.addEventListener('keydown', escape);
    window.addEventListener('hashchange', leave);
    return () => {
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('focusin', outside);
      document.removeEventListener('keydown', escape);
      window.removeEventListener('hashchange', leave);
    };
  }, [open]);

  // The focus goes back to the button before the action: a dialog returns the focus to where it was.
  const close = () => {
    setOpen(false);
    toggle.current?.focus();
  };
  const run = (action: () => unknown) => () => {
    close();
    void action();
  };

  return (
    <div className="mobile-menu" ref={box}>
      <button
        type="button"
        ref={toggle}
        className={here ? 'icon-btn menu-toggle is-here' : 'icon-btn menu-toggle'}
        aria-label={t('header.menu')}
        aria-expanded={open}
        aria-controls="mobile-menu-panel"
        data-focus-key="header-menu"
        onClick={() => setOpen(!open)}
      >
        <Icon name={open ? 'close' : 'filter'} />
      </button>
      <div id="mobile-menu-panel" className="menu-panel" hidden={!open}>
        <NavButton to={projects} className="menu-item" prefix="menu" onNavigate={close} />
        <NavButton to={health} className="menu-item" prefix="menu" onNavigate={close} />
        <button type="button" className="menu-item" data-focus-key="menu-theme" onClick={run(toggleTheme)}>
          <Icon name={dark ? 'sun' : 'moon'} />
          <span>{t(dark ? 'header.themeToLight' : 'header.themeToDark')}</span>
        </button>
        <button type="button" className="menu-item" data-focus-key="menu-refresh" onClick={run(() => actions.refreshAll(false))}>
          <Icon name="refresh" />
          <span>{t('header.refresh')}</span>
        </button>
        <div className="menu-status">
          <AlertsPill />
        </div>
        <button type="button" className="menu-item" data-focus-key="menu-logout" onClick={run(() => actions.logout())}>
          <Icon name="logout" />
          <span>{t('header.logout')}</span>
        </button>
      </div>
    </div>
  );
}
