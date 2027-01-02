import { agentLabel, orderPlanParts, partWaitLines } from '../plan';
import {
  actions,
  agentText,
  formatInt,
  itemKey,
  sanitizeSingleLine,
  state,
  workStatusMeta,
  type AgentSpec,
  type Part,
  type ReviewStatus,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t, type MessageKey } from '../../i18n';
import { Icon } from '../../ui/Icon';
import { Chip, type Tone } from '../../ui/parts';
import { PART_STATES } from '../parts';
import { TeamCliLogo } from './TeamCliLogo';
import {
  agentSpecKey,
  engineerEntries,
  guessCliFromText,
  PART_STATE_ICONS,
  sumPartBudgets,
} from './TeamHelpers';
import { TeamPartDetail } from './TeamPartDetail';

const REVIEW_KIND_KEYS: Record<ReviewStatus['kind'], MessageKey> = {
  behavior: 'team.review.behavior',
  security: 'team.review.security',
  full: 'team.review.full',
};

const REVIEW_STATE_META: Record<ReviewStatus['state'], { label: MessageKey; tone?: Tone }> = {
  waiting: { label: 'team.review.waiting' },
  running: { label: 'team.review.running', tone: 'plasma' },
  approved: { label: 'team.review.approved', tone: 'acid' },
  changes_requested: { label: 'team.review.changesRequested', tone: 'crit' },
};

function PartStateChip({ partState }: { partState: Part['state'] }) {
  const meta = PART_STATES[partState] ?? { label: 'part.waiting' as MessageKey };
  const iconName = PART_STATE_ICONS[partState] ?? 'info';
  return (
    <Chip tone={meta.tone}>
      <Icon name={iconName} className="icon icon-xs" />
      <span>{t(meta.label)}</span>
    </Chip>
  );
}

function PartAgentPicker({
  task,
  part,
  pending,
}: {
  task: TaskDetail;
  part: Part;
  pending: boolean;
}) {
  const entries = engineerEntries(state.clis.data);
  const currentKey = agentSpecKey(part.agent);
  const hasCurrent = !currentKey || entries.some((e) => agentSpecKey(e) === currentKey);

  const onChange = (value: string) => {
    if (!value) {
      void actions.setPartAgent(task, part.id, null);
      return;
    }
    const found = entries.find((e) => agentSpecKey(e) === value);
    if (!found) return;
    const spec: AgentSpec = { cli: found.cli, provider: found.provider, model: found.model };
    void actions.setPartAgent(task, part.id, spec);
  };

  return (
    <select
      className="team-select af-mono"
      aria-label={t('team.roster.agentSelectLabel', { part: sanitizeSingleLine(part.title || part.id) })}
      data-focus-key={`part-agent:${part.id}`}
      value={currentKey}
      disabled={pending}
      onChange={(event) => onChange(event.target.value)}
    >
      <option value="">{t('team.roster.configuredOrder')}</option>
      {!hasCurrent && part.agent && (
        <option value={currentKey}>{agentLabel(part.agent)}</option>
      )}
      {entries.map((entry) => {
        const key = agentSpecKey(entry);
        const text = sanitizeSingleLine(entry.label || agentLabel(entry));
        const suffix = !entry.eligible && entry.reason ? ` — ${sanitizeSingleLine(entry.reason)}` : '';
        return (
          <option key={key} value={key} disabled={!entry.eligible && key !== currentKey}>
            {`${text}${suffix}`}
          </option>
        );
      })}
    </select>
  );
}

export function TeamRoster({ task }: { task: TaskDetail }) {
  const rawParts = task.plan?.parts ?? [];
  const parts = orderPlanParts(rawParts);
  const hasPlan = parts.length > 0;
  const totalBudget = sumPartBudgets(parts);
  const awaitingApproval = task.owner_action === 'approve_spec';
  const pending = Boolean(state.pendingItems[itemKey(task.repo, task.number)]);
  const reviews = task.reviews ?? [];
  const hasDisagreement =
    reviews.some((r) => r.state === 'approved') && reviews.some((r) => r.state === 'changes_requested');
  const ws = workStatusMeta(task, state.projects.data?.projects);

  return (
    <section className="af-card af-rail-plasma team-card" aria-labelledby="team-roster-heading">
      <div className="af-row team-card-head">
        <h2 id="team-roster-heading" className="af-display team-card-title">
          {t('team.roster.title')}
        </h2>
        {hasPlan ? (
          <span className="af-mono team-muted-xs">
            {`${parts.length === 1 ? t('team.roster.partCountOne') : t('team.roster.partCountMany', { count: String(parts.length) })} · ${t('team.roster.tokensShort', { total: formatInt(totalBudget) })}`}
          </span>
        ) : (
          <Chip>{t('team.roster.noPlanBadge')}</Chip>
        )}
      </div>

      {awaitingApproval && hasPlan && (
        <div className="team-approval-banner" aria-labelledby="team-approval-heading">
          <div className="team-approval-head">
            <Icon name="info" className="icon icon-sm" />
            <h3 id="team-approval-heading" className="team-approval-title">
              {t('team.roster.approvalTitle')}
            </h3>
          </div>
          <p className="af-mono team-approval-total">
            {t('team.roster.approvalTotal', { total: formatInt(totalBudget) })}
          </p>
        </div>
      )}

      <div className="team-group">
        <div className="af-mono team-sublabel">{t('team.roster.writersLabel')}</div>
        {hasPlan ? (
          <ol className="team-list">
            {parts.map((part) => {
              const waits = partWaitLines(part, task, parts);
              return (
                <li key={part.id} className="chain-slot team-row">
                  <div className="team-row-top">
                    <div className="team-row-ident">
                      <TeamCliLogo cli={part.agent?.cli} />
                      <div className="team-row-titles">
                        <div className="team-row-name-line">
                          <code className="af-mono team-part-code">{sanitizeSingleLine(part.id)}</code>
                          <span className="team-row-title">{sanitizeSingleLine(part.title || part.id)}</span>
                        </div>
                        <div className="af-mono team-row-agent">
                          {awaitingApproval ? (
                            <PartAgentPicker task={task} part={part} pending={pending} />
                          ) : (
                            agentLabel(part.agent)
                          )}
                        </div>
                        {waits.length > 0 && (
                          <div className="af-mono team-row-waits">{waits.join(' · ')}</div>
                        )}
                      </div>
                    </div>
                    <PartStateChip partState={part.state} />
                  </div>
                  <TeamPartDetail task={task} part={part} parts={parts} />
                </li>
              );
            })}
          </ol>
        ) : (
          <div className="chain-slot team-row">
            <div className="team-row-top">
              <div className="team-row-ident">
                <TeamCliLogo cli={task.run?.cli} />
                <div className="team-row-titles">
                  <div className="team-row-title">{t('team.roster.wholeTask')}</div>
                  <div className="af-mono team-row-agent">
                    {task.run ? agentText(task.run) : t('team.roster.defaultAgent')}
                  </div>
                </div>
              </div>
              <Chip tone={ws.isRunning ? 'plasma' : ws.state === 'blocked' ? 'crit' : undefined}>
                {sanitizeSingleLine(ws.label)}
              </Chip>
            </div>
          </div>
        )}
      </div>

      <div className="team-group">
        <div className="af-mono team-sublabel">{t('team.roster.reviewersLabel')}</div>
        {hasDisagreement && (
          <div className="team-review-disagree" role="alert">
            <Icon name="alert" className="icon icon-sm" />
            <span>{t('team.review.disagree')}</span>
          </div>
        )}
        {reviews.length > 0 ? (
          <ul className="team-list">
            {reviews.map((review, index) => {
              const kindLabel = t(REVIEW_KIND_KEYS[review.kind] ?? 'team.review.full');
              const stateMeta = REVIEW_STATE_META[review.state] ?? { label: 'team.review.waiting' as MessageKey };
              const cli = guessCliFromText(review.agent);
              return (
                <li key={`${review.kind}-${index}`} className={`chain-slot team-row${review.state === 'changes_requested' && hasDisagreement ? ' is-disagree' : ''}`}>
                  <div className="team-row-top">
                    <div className="team-row-ident">
                      <TeamCliLogo cli={cli} />
                      <div className="team-row-titles">
                        <div className="team-row-title">{kindLabel}</div>
                        <div className="af-mono team-row-agent">
                          {review.agent ? sanitizeSingleLine(review.agent) : t('team.review.noAgent')}
                          {typeof review.tokens === 'number' && ` · ${t('team.review.tokens', { tokens: formatInt(review.tokens) })}`}
                        </div>
                      </div>
                    </div>
                    <Chip tone={stateMeta.tone}>{t(stateMeta.label)}</Chip>
                  </div>
                </li>
              );
            })}
          </ul>
        ) : (
          <div className="chain-slot team-row">
            <div className="team-row-top">
              <div className="team-row-ident">
                <TeamCliLogo cli={null} />
                <div className="team-row-titles">
                  <div className="team-row-title">{t('team.review.full')}</div>
                  <div className="af-mono team-row-agent">{t('team.roster.defaultAgent')}</div>
                </div>
              </div>
              <Chip>{t('team.review.waiting')}</Chip>
            </div>
          </div>
        )}
      </div>
    </section>
  );
}
