import { actions } from '../../js/app/shell.js';
import { t } from '../i18n';
import { Icon } from '../ui/Icon';
import { activeView, type Destination } from './navigation';

interface Props {
  to: Destination;
  className: string;
  prefix: string;
  onNavigate?: () => void;
}

export function NavButton({ to, className, prefix, onNavigate }: Props) {
  return (
    <button
      type="button"
      className={className}
      data-focus-key={`${prefix}-${to.view}`}
      aria-current={activeView() === to.view ? 'page' : undefined}
      onClick={() => {
        onNavigate?.();
        actions.navigate(to.view);
      }}
    >
      <Icon name={to.icon} />
      <span>{t(to.label)}</span>
      {to.count !== null && <span className="nav-count">{to.count}</span>}
    </button>
  );
}
