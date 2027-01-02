import {
  actions,
  formatDateTime,
  formatInt,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  type Part,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Icon } from '../../ui/Icon';
import { agentLabel, partWaitLines } from './TeamHelpers';

interface Props {
  task: TaskDetail;
  part: Part;
  parts: Part[];
}

export function TeamPartDetail({ task, part, parts }: Props) {
  const waits = partWaitLines(part, task, parts);
  const files = (part.files ?? []).filter((f): f is string => typeof f === 'string' && f.length > 0);
  const acceptance = (part.acceptance ?? []).filter((a): a is string => typeof a === 'string' && a.length > 0);
  const budget = Number(part.token_budget);
  const spent = Number(part.tokens);
  const hasBudget = Number.isFinite(budget) && budget > 0;
  const spentDisplay = Number.isFinite(spent) && spent >= 0 ? formatInt(spent) : formatInt(null);
  const budgetDisplay = Number.isFinite(budget) && budget >= 0 ? formatInt(budget) : formatInt(null);
  const progressValue = Number.isFinite(spent) && spent >= 0 ? Math.min(spent, hasBudget ? budget : spent) : 0;
  const overBudget = hasBudget && Number.isFinite(spent) && spent > budget;
  const branchUrl = safeHttpsUrl(part.branch_url);
  const partName = sanitizeSingleLine(part.title || part.id);
  const returns = part.returns ?? 0;
  const runs = part.runs ?? [];
  const lastRun = runs.length > 0 ? runs[runs.length - 1] : null;

  const openRuns = () => {
    actions.selectPart(part.id);
    if (lastRun?.id) {
      actions.toggleRun(task, lastRun.id, true);
    }
    actions.openTaskSection('runs');
  };

  return (
    <details className="af-details team-part-details">
      <summary>{t('team.part.detailsSummary')}</summary>
      <div className="team-part-detail-body">
        <dl className="team-part-facts">
          <dt>{t('team.part.agent')}</dt>
          <dd>{agentLabel(part.agent)}</dd>
          <dt>{t('team.part.tokens')}</dt>
          <dd className="team-part-tokens">
            <span className="af-mono">
              {t('team.part.tokensValue', { spent: spentDisplay, budget: budgetDisplay })}
            </span>
            {hasBudget && (
              <progress
                className={overBudget ? 'meter-bar part-budget-meter meter-crit' : 'meter-bar part-budget-meter'}
                max={budget}
                value={progressValue}
                aria-label={t('team.part.budgetAria', { part: partName })}
              />
            )}
            {returns > 0 && (
              <span className="team-muted-xs">
                {returns === 1
                  ? t('team.part.returnsOne')
                  : t('team.part.returnsMany', { count: String(returns) })}
              </span>
            )}
          </dd>
          {waits.length > 0 && (
            <>
              <dt>{t('team.part.waiting')}</dt>
              <dd>{waits.join(' · ')}</dd>
            </>
          )}
          {part.updated_at && (
            <>
              <dt>{t('team.part.updatedAt')}</dt>
              <dd className="af-mono">{formatDateTime(part.updated_at)}</dd>
            </>
          )}
          <dt>{t('team.part.branch')}</dt>
          <dd>
            {branchUrl ? (
              <a className="team-link" href={branchUrl} target="_blank" rel="noopener noreferrer">
                <Icon name="external" className="icon icon-xs" />
                <span>{t('team.part.openBranch')}</span>
              </a>
            ) : (
              <span className="team-muted">{t('team.part.noBranch')}</span>
            )}
          </dd>
        </dl>

        <div className="team-part-block">
          <div className="af-mono team-sublabel">{t('team.part.task')}</div>
          <p className="team-text">{part.task ? sanitizeText(part.task) : '—'}</p>
        </div>

        <div className="team-part-block">
          <div className="af-mono team-sublabel">{t('team.part.files')}</div>
          {files.length > 0 ? (
            <ul className="team-part-list">
              {files.map((file) => (
                <li key={file}>
                  <code className="af-mono team-code">{sanitizeSingleLine(file)}</code>
                </li>
              ))}
            </ul>
          ) : (
            <p className="team-muted">{t('team.part.noFiles')}</p>
          )}
        </div>

        <div className="team-part-block">
          <div className="af-mono team-sublabel">{t('team.part.acceptance')}</div>
          {acceptance.length > 0 ? (
            <ul className="team-part-list">
              {acceptance.map((line, i) => (
                <li key={i}>{sanitizeText(line)}</li>
              ))}
            </ul>
          ) : (
            <p className="team-muted">{t('team.part.noAcceptance')}</p>
          )}
        </div>

        <div className="team-part-block">
          <div className="af-mono team-sublabel">{t('team.part.lastDecision')}</div>
          <p className={part.decision ? 'team-text' : 'team-muted'}>
            {part.decision ? sanitizeText(part.decision) : t('team.part.noDecision')}
          </p>
        </div>

        <div className="team-part-actions">
          <button
            type="button"
            className="af-btn af-btn-xs"
            data-focus-key={`part-open-runs:${part.id}`}
            onClick={openRuns}
          >
            <Icon name="terminal" className="icon icon-xs" />
            <span>{t('team.part.openRuns')}</span>
          </button>
        </div>
      </div>
    </details>
  );
}
