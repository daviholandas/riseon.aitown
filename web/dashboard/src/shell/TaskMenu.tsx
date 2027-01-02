import { actions, state, type TaskSection } from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';
import { TaskActionsMenu } from '../task/actions/TaskActionsMenu';
import { Icon } from '../ui/Icon';

const SECTIONS: { id: TaskSection | null; label: MessageKey; icon: string }[] = [
  { id: null, label: 'task.section.floor', icon: 'nav-factory' },
  { id: 'team', label: 'task.section.team', icon: 'dock-agents' },
  { id: 'conversation', label: 'task.section.conversation', icon: 'message' },
  { id: 'runs', label: 'task.section.runs', icon: 'terminal' },
  { id: 'rounds', label: 'task.section.rounds', icon: 'refresh' },
  { id: 'description', label: 'task.section.description', icon: 'info' },
  { id: 'history', label: 'task.section.history', icon: 'clock' },
  { id: 'metrics', label: 'task.section.metrics', icon: 'dock-metrics' },
];

interface Props {
  collapsed: boolean;
  onExpand: () => void;
  choose: (run: () => unknown) => () => void;
}

// TaskMenu has what the task page of the prototype has no place for: its other parts and the actions of the owner.
export function TaskMenu({ collapsed, onExpand, choose }: Props) {
  const title = t('task.menu', { number: String(state.route.number ?? '') });
  if (collapsed) {
    return (
      <div className="sidebar-group sidebar-filters">
        <button
          type="button"
          className="sidebar-item"
          data-focus-key="sidebar-task"
          data-tooltip={title}
          aria-label={title}
          onClick={onExpand}
        >
          <Icon name="nav-factory" className="icon icon-nav" />
        </button>
      </div>
    );
  }
  return (
    <div className="sidebar-group sidebar-filters" role="group" aria-label={title}>
      <div className="sidebar-filters-title">{title}</div>
      {SECTIONS.map((section) => (
        <button
          key={section.id ?? 'floor'}
          type="button"
          className="sidebar-item"
          data-focus-key={`task-section-${section.id ?? 'floor'}`}
          aria-current={(state.route.section ?? null) === section.id ? 'page' : undefined}
          onClick={choose(() => actions.openTaskSection(section.id))}
        >
          <Icon name={section.icon} className="icon icon-nav" />
          <span className="sidebar-label">{t(section.label)}</span>
        </button>
      ))}
      {state.detail.data && <TaskActionsMenu task={state.detail.data} choose={choose} />}
    </div>
  );
}
