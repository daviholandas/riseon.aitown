import { actions } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { NavButton } from './NavButton';
import { destinations } from './navigation';

export function MobileDock() {
  const { overview, board, agents, metrics } = destinations();
  return (
    <nav className="dock" aria-label={t('nav.label')}>
      <NavButton to={overview} className="dock-item" prefix="dock" />
      <NavButton to={board} className="dock-item" prefix="dock" />
      <button
        type="button"
        className="dock-fab"
        aria-label={t('header.newItem')}
        data-focus-key="dock-new-item"
        onClick={() => actions.openCreateModal()}
      >
        <Icon name="plus" className="icon icon-lg" />
      </button>
      <NavButton to={agents} className="dock-item" prefix="dock" />
      <NavButton to={metrics} className="dock-item" prefix="dock" />
    </nav>
  );
}
