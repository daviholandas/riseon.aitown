import {
  NO_DATA, actions, formatSpan, formatTokens, sanitizeSingleLine, stageLabel, type MetricsData,
} from '../../js/app/shell.js';
import { t } from '../i18n';
import { Table, TimeBar } from './charts';
import { describeTime, TIME_PARTS } from './rules';

export function RecentTasks({ tasks }: { tasks: NonNullable<MetricsData['tasks']> }) {
  if (!tasks.length) return null;
  return (
    <section className="af-card">
      <div className="af-row">
        <strong className="af-mono metrics-heading">{t('metrics.tasks')}</strong>
        <span className="af-mono metrics-muted">{t('metrics.merge')}</span>
      </div>
      <ul className="metrics-legend af-mono" aria-label={t('metrics.legend')}>
        {TIME_PARTS.map((part) => (
          <li key={part.id}>
            <span className={`metrics-swatch metrics-series-${part.id}`} />
            {t(part.label)}
          </li>
        ))}
      </ul>
      <div className="metrics-list metrics-task-list">
        {tasks.map((task) => {
          const numbers = [
            task.lead_time_hours != null
              ? `${t('metrics.delivery')} ${formatSpan(task.lead_time_hours)}` : stageLabel(task.stage),
            `${t('metrics.agents')} ${formatSpan(task.agent_hours)}`,
            task.owner_wait_hours != null ? `${t('metrics.you')} ${formatSpan(task.owner_wait_hours)}` : '',
            task.tokens ? `${formatTokens(task.tokens.total)} tokens` : '',
            task.corrections?.total
              ? `${task.corrections.total} ${t(task.corrections.total === 1 ? 'metrics.correction' : 'metrics.corrections')}`
              : '',
          ].filter(Boolean);
          return (
            <div className="metrics-task" key={`${task.repo}:${task.number}`}>
              <button type="button" className="metrics-task-link" data-focus-key={`metrics-task-${task.repo}-${task.number}`}
                onClick={() => actions.openItem(task.repo, task.number)}>
                {`#${task.number} ${sanitizeSingleLine(task.title)}`}
              </button>
              <div className="af-mono metrics-muted">{numbers.join(' · ')}</div>
              <TimeBar breakdown={task.breakdown} />
            </div>
          );
        })}
      </div>
      <details className="af-details">
        <summary>{t('metrics.taskTable')}</summary>
        <Table caption={t('metrics.tasks')} headers={[t('metrics.task'), t('metrics.delivery'), t('metrics.where')]}
          rows={tasks.map((task) => [
            `${sanitizeSingleLine(task.repo)} #${task.number}`,
            formatSpan(task.lead_time_hours),
            task.breakdown ? describeTime(task.breakdown) : NO_DATA,
          ])} />
      </details>
    </section>
  );
}
