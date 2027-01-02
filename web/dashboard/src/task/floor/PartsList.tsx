import {
  STEP_KIND_LABELS,
  actions,
  formatDurationBetween,
  runCurrentActivity,
  sanitizeSingleLine,
  state,
  traceKey,
  type TaskDetail,
  type TraceStep,
} from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Chip } from '../../ui/parts';
import type { Station } from './stations';

function rowStateClass(st: Station['state']): string {
  switch (st) {
    case 'accepted':
    case 'joined':
      return 'st-accepted';
    case 'running':
    case 'delivered':
      return 'st-running';
    case 'joining':
      return 'st-joining';
    case 'returned':
      return 'st-returned';
    case 'failed':
      return 'st-failed';
    default:
      return 'st-waiting';
  }
}

function stepPrefix(step: TraceStep): string {
  if (step.status === 'ok') return '✓';
  if (step.status === 'failed') return '✕';
  if (step.status === 'running') return '◉';
  return '▸';
}

function formatStepLine(step: TraceStep): string {
  const text = sanitizeSingleLine(step.title || step.command || STEP_KIND_LABELS[step.kind] || '', 120);
  return `${stepPrefix(step)} ${text}`;
}

export function PartsList({
  task,
  stations,
  selectedId,
  onSelect,
}: {
  task: TaskDetail;
  stations: Station[];
  selectedId: string;
  onSelect: (id: string) => void;
}) {
  return (
    <div className="parts-list">
      {stations.map((st) => {
        const selected = st.id === selectedId;
        const traceEntry = selected && st.runId ? state.runTraces[traceKey(task.repo, task.number, st.runId)] : undefined;
        const trace = traceEntry?.data || null;
        const doing = selected && st.state === 'running' && st.run && trace
          ? runCurrentActivity(st.run, trace)
          : st.doing;

        const isRunning = st.state === 'running' && Boolean(st.startedAt);
        const duration = st.startedAt
          ? formatDurationBetween(st.startedAt, isRunning ? null : st.finishedAt)
          : '—';

        const steps = Array.isArray(trace?.steps) ? trace!.steps!.slice(-3) : [];
        let logText = '';
        if (selected && st.runId) {
          if (traceEntry?.loading && !trace) logText = t('floor.logLoading');
          else if (traceEntry?.error && !trace) logText = sanitizeSingleLine(traceEntry.error, 140);
          else if (steps.length > 0) logText = steps.map(formatStepLine).join('\n');
          else if (trace) logText = t('floor.logEmpty');
        }

        return (
          <article
            key={st.id}
            className={`part-row ${rowStateClass(st.state)}${selected ? ' selected' : ''}${st.disagreement ? ' st-disagree' : ''}`}
            data-part-id={st.id}
          >
            <button
              type="button"
              className="part-row-btn"
              aria-pressed={selected}
              data-focus-key={`part-node:${st.id}`}
              onClick={() => onSelect(st.id)}
            >
              <span className="af-row part-row-head">
                <span className="part-row-title-wrap">
                  <span className="af-mono part-row-code">{st.code}</span>
                  <strong className="part-row-title">{st.title}</strong>
                </span>
                <Chip tone={st.tone}>{st.label}</Chip>
              </span>

              {doing && <span className="part-row-doing">{doing}</span>}
              {st.disagreement && (
                <span className="af-mono part-row-disagree" role="status">
                  {st.disagreement}
                </span>
              )}

              <span className="af-mono part-row-meta">
                <span className="part-row-role">{st.role}</span>
                {' · '}
                <span className="part-row-agent">{st.agent}</span>
                {' · '}
                <span className="part-row-dur">
                  {'⏱ '}
                  {isRunning && st.startedAt ? (
                    <span data-live-elapsed={`part:${st.id}`} data-started-at={st.startedAt}>
                      {duration}
                    </span>
                  ) : (
                    <span>{duration}</span>
                  )}
                </span>
              </span>
            </button>

            {selected && st.runId && (
              <div className="part-row-extra">
                <div className="part-row-links">
                  <button
                    type="button"
                    className="af-mono task-meta-link"
                    data-focus-key={`part-run:${st.runId}`}
                    onClick={() => {
                      actions.toggleRun(task, st.runId!, true);
                      actions.openTaskSection('runs');
                    }}
                  >
                    {t('floor.viewRun')}
                  </button>
                </div>
                {logText && <pre className="mini-log af-mono">{logText}</pre>}
              </div>
            )}
          </article>
        );
      })}
    </div>
  );
}
