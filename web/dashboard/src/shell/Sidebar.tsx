import { useEffect, useRef, useSyncExternalStore } from 'react';
import { actions, notifyMeta, state, subscribeStatus, toggleTheme } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { BoardFilters } from './BoardFilters';
import { activeView, NAV_ITEMS } from './navigation';
import { TaskMenu } from './TaskMenu';

interface Props {
  desktop: boolean;
  open: boolean;
  onClose: () => void;
  onExpand: () => void;
  toggleRef: React.RefObject<HTMLButtonElement | null>;
}

export function Sidebar({ desktop, open, onClose, onExpand, toggleRef }: Props) {
  const panel = useRef<HTMLElement>(null);
  const notifications = useSyncExternalStore(subscribeStatus, () => state.board.data?.notifications);
  const alerts = notifyMeta(notifications);
  const dark = state.theme === 'dark';
  const current = activeView(state.route.view);
  const drawer = !desktop;

  // Phone/tablet drawer: lock background scroll, move the focus in, close on Escape or outside tap.
  useEffect(() => {
    if (!drawer || !open) return undefined;
    document.body.classList.add('drawer-open');
    const first = panel.current?.querySelector<HTMLElement>('button');
    first?.focus();
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') return;
      onClose();
      toggleRef.current?.focus();
    };
    window.addEventListener('keydown', onKey);
    return () => {
      document.body.classList.remove('drawer-open');
      window.removeEventListener('keydown', onKey);
    };
  }, [drawer, open, onClose, toggleRef]);

  const choose = (run: () => unknown) => () => {
    if (drawer) {
      onClose();
      toggleRef.current?.focus();
    }
    void run();
  };

  const cls = [
    'sidebar',
    open ? 'is-open' : 'is-closed',
    drawer ? 'is-drawer' : 'is-rail',
  ].join(' ');

  return (
    <>
      {drawer && open && (
        <div
          className="sidebar-backdrop"
          aria-hidden="true"
          onClick={() => {
            onClose();
            toggleRef.current?.focus();
          }}
        />
      )}
      <aside
        id="sidebar-nav"
        ref={panel}
        className={cls}
        aria-label={t('nav.label')}
        aria-hidden={drawer && !open ? true : undefined}
        hidden={drawer && !open}
      >
        <nav className="sidebar-group" aria-label={t('nav.label')}>
          {NAV_ITEMS.map((item) => {
            const label = t(item.label);
            const active = current === item.view;
            return (
              <button
                key={item.id}
                type="button"
                className="sidebar-item"
                data-focus-key={`sidebar-${item.id}`}
                data-tooltip={label}
                aria-label={label}
                aria-current={active ? 'page' : undefined}
                onClick={choose(item.run)}
              >
                <Icon name={item.icon} className="icon icon-nav" />
                <span className="sidebar-label">{label}</span>
              </button>
            );
          })}
        </nav>

        {(state.route.view === 'board' || state.route.view === 'archive') && <BoardFilters collapsed={desktop && !open} onExpand={onExpand} choose={choose} />}
        {state.route.view === 'detail' && <TaskMenu collapsed={desktop && !open} onExpand={onExpand} choose={choose} />}

        <div className="sidebar-group sidebar-bottom" role="group" aria-label={t('nav.actionsLabel')}>
          <button
            type="button"
            className="sidebar-item"
            data-focus-key="sidebar-new-item"
            data-tooltip={t('header.newItem')}
            aria-label={t('header.newItem')}
            onClick={choose(() => actions.openCreateModal())}
          >
            <Icon name="plus" className="icon icon-nav" />
            <span className="sidebar-label">{t('header.newItem')}</span>
          </button>

          <div
            id="notify-status-pill"
            className="sidebar-item sidebar-status"
            role="status"
            aria-live="polite"
            aria-label={alerts.label}
            data-tooltip={alerts.label}
            tabIndex={0}
            title={alerts.title}
          >
            <span className="sidebar-dot-wrap" aria-hidden="true">
              <Icon name="bell" className="icon icon-nav" />
              <span className={`status-dot ${alerts.dot}`} />
            </span>
            <span className="sidebar-label">{alerts.label}</span>
          </div>

          <button
            type="button"
            className="sidebar-item"
            data-focus-key="sidebar-refresh"
            data-tooltip={t('header.refresh')}
            aria-label={t('header.refresh')}
            onClick={choose(() => actions.refreshAll(false))}
          >
            <Icon name="refresh" className="icon icon-nav" />
            <span className="sidebar-label">{t('header.refresh')}</span>
          </button>

          <button
            type="button"
            className="sidebar-item"
            data-focus-key="sidebar-theme"
            data-tooltip={t(dark ? 'header.themeToLight' : 'header.themeToDark')}
            aria-label={t(dark ? 'header.themeToLight' : 'header.themeToDark')}
            onClick={choose(toggleTheme)}
          >
            <Icon name={dark ? 'sun' : 'moon'} className="icon icon-nav" />
            <span className="sidebar-label">{t(dark ? 'header.themeToLight' : 'header.themeToDark')}</span>
          </button>

          <button
            type="button"
            className="sidebar-item"
            data-focus-key="sidebar-logout"
            data-tooltip={t('header.logout')}
            aria-label={t('header.logout')}
            onClick={choose(() => actions.logout())}
          >
            <Icon name="logout" className="icon icon-nav" />
            <span className="sidebar-label">{t('header.logout')}</span>
          </button>
        </div>
      </aside>
    </>
  );
}
