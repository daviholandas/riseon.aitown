import { actions, isClosed, isRemoved, itemKey, state, type TaskDetail } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Icon } from '../../ui/Icon';

interface Props {
  task: TaskDetail;
  choose: (run: () => unknown) => () => void;
}

// TaskActionsMenu renders the "Ações" group inside the task side menu with only the actions currently allowed.
export function TaskActionsMenu({ task, choose }: Props) {
  const allowed = Array.isArray(task.allowed_actions) ? task.allowed_actions : [];
  const pending = Boolean(state.pendingItems[itemKey(task.repo, task.number)]);
  const canEdit = allowed.includes('edit');
  const canFollowUp = allowed.includes('follow_up');
  const canClose = !isClosed(task) && !isRemoved(task);
  const canArchive = allowed.includes('archive');
  const canDelete = allowed.includes('delete');

  if (!canEdit && !canFollowUp && !canClose && !canArchive && !canDelete) return null;

  return (
    <div className="ta-menu-group" role="group" aria-label={t('taskActions.menuTitle')}>
      <div className="sidebar-filters-title">{t('taskActions.menuTitle')}</div>
      {canEdit && (
        <button
          type="button"
          className="sidebar-item"
          data-focus-key="task-action-edit"
          disabled={pending}
          onClick={choose(() => actions.openDialog('edit'))}
        >
          <Icon name="edit" className="icon icon-nav" />
          <span className="sidebar-label">{t('taskActions.edit')}</span>
        </button>
      )}
      {canFollowUp && (
        <button
          type="button"
          className="sidebar-item"
          data-focus-key="task-action-follow-up"
          disabled={pending}
          onClick={choose(() => actions.openDialog('follow_up'))}
        >
          <Icon name="plus" className="icon icon-nav" />
          <span className="sidebar-label">{t('taskActions.followUp')}</span>
        </button>
      )}
      {canClose && (
        <button
          type="button"
          className="sidebar-item"
          data-focus-key="close-task"
          disabled={pending}
          onClick={choose(() => void actions.closeItem(task, { withoutStaging: false }))}
        >
          <Icon name="close" className="icon icon-nav" />
          <span className="sidebar-label">{t('taskActions.close')}</span>
        </button>
      )}
      {canArchive && (
        <button
          type="button"
          className="sidebar-item"
          data-focus-key="task-action-archive"
          disabled={pending}
          onClick={choose(() => actions.openDialog('archive'))}
        >
          <Icon name="archive" className="icon icon-nav" />
          <span className="sidebar-label">{t('taskActions.archive')}</span>
        </button>
      )}
      {canDelete && (
        <button
          type="button"
          className="sidebar-item ta-menu-danger"
          data-focus-key="task-action-delete"
          disabled={pending}
          onClick={choose(() => actions.openDialog('delete'))}
        >
          <Icon name="trash" className="icon icon-nav" />
          <span className="sidebar-label">{t('taskActions.delete')}</span>
        </button>
      )}
    </div>
  );
}
