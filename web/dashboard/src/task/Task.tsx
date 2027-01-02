import { actions, state, type TaskDetail } from '../../js/app/shell.js';
import { t } from '../i18n';
import { OwnerCard } from './actions/OwnerCard';
import { TaskDialogs } from './actions/TaskDialogs';
import { Console } from './Console';
import { FactoryFloor } from './floor/FactoryFloor';
import { Proof } from './Proof';
import { Conversation } from './sections/Conversation';
import { Description } from './sections/Description';
import { History } from './sections/History';
import { Rounds } from './sections/Rounds';
import { Runs } from './sections/Runs';
import { TaskMetrics } from './sections/TaskMetrics';
import { Team } from './sections/Team';
import { TaskHeader } from './TaskHeader';

function Section({ task }: { task: TaskDetail }) {
  switch (state.route.section) {
    case 'team':
      return <Team task={task} />;
    case 'conversation':
      return <Conversation task={task} />;
    case 'runs':
      return <Runs task={task} />;
    case 'rounds':
      return <Rounds task={task} />;
    case 'description':
      return <Description task={task} />;
    case 'history':
      return <History task={task} />;
    case 'metrics':
      return <TaskMetrics task={task} />;
    default:
      return (
        <>
          <Proof task={task} />
          <FactoryFloor task={task} />
        </>
      );
  }
}

export function Task() {
  const { data: task, loading, error } = state.detail;
  if (!task) {
    return (
      <main id="main-content" className="af-main" tabIndex={-1}>
        <section className="af-card">
          <p className="task-message" role={error ? 'alert' : 'status'}>
            {error ?? t(loading ? 'task.loading' : 'task.notFound')}
          </p>
          {error && state.route.repo && (
            <button
              type="button"
              className="af-btn"
              data-focus-key="task-retry"
              onClick={() => actions.openItem(state.route.repo!, state.route.number!, true)}
            >
              {t('task.retry')}
            </button>
          )}
        </section>
      </main>
    );
  }
  // The key gives each task its own forms and scene.
  return (
    <main key={`${task.repo}#${task.number}`} id="main-content" className="af-main task-main" tabIndex={-1}>
      <div className="af-stack">
        <TaskHeader task={task} />
        <OwnerCard task={task} />
        <Section task={task} />
      </div>
      <Console task={task} />
      <TaskDialogs task={task} />
    </main>
  );
}
