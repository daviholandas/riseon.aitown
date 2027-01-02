import { actions, state } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { activeView, dockItems } from './navigation';

export function MobileDock({ inert }: { inert: boolean }) {
  const [overview, board, agents, metrics] = dockItems();
  const current = activeView(state.route.view);

  const renderItem = (item: typeof overview) => {
    const label = t(item.label);
    return (
      <button
        key={item.id}
        type="button"
        className="dock-item"
        data-focus-key={`dock-${item.id}`}
        aria-current={current === item.view ? 'page' : undefined}
        onClick={() => item.run()}
      >
        <Icon name={item.icon} />
        <span>{label}</span>
      </button>
    );
  };

  return (
    <nav className="dock" aria-label={t('nav.label')} inert={inert}>
      {renderItem(overview)}
      {renderItem(board)}
      <div className="dock-fab-wrap">
        <button
          type="button"
          className="dock-fab"
          aria-label={t('header.newItem')}
          data-focus-key="dock-new-item"
          onClick={() => actions.openCreateModal()}
        >
          +
        </button>
      </div>
      {renderItem(agents)}
      {renderItem(metrics)}
    </nav>
  );
}
