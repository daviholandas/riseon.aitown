import { actions } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { Logo } from '../ui/Logo';
import { LivePill } from './StatusPills';

interface Props {
  open: boolean;
  onToggle: () => void;
  toggleRef: React.RefObject<HTMLButtonElement | null>;
}

export function Header({ open, onToggle, toggleRef }: Props) {
  return (
    <header className="topbar">
      <div className="topbar-left">
        <button
          type="button"
          ref={toggleRef}
          className="menu-toggle"
          aria-label={t(open ? 'header.menuClose' : 'header.menuOpen')}
          aria-expanded={open}
          aria-controls="sidebar-nav"
          data-focus-key="header-menu"
          onClick={onToggle}
        >
          <Icon name={open ? 'close' : 'menu'} className="icon icon-nav" />
        </button>
        <button type="button" className="brand" onClick={() => actions.navigate('overview')}>
          <span className="brand-mark">
            <Logo size={24} />
          </span>
          <span className="brand-title">{t('brand.name')}</span>
        </button>
      </div>
      <div className="topbar-actions">
        <LivePill />
      </div>
    </header>
  );
}
