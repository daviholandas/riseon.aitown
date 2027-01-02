import {
  NO_DATA,
  formatDateTime,
  formatInt,
  formatSpan,
  formatTokens,
  safeHttpsUrl,
  sanitizeSingleLine,
  sanitizeText,
  stageLabel,
  type Round,
  type TaskDetail,
} from '../../../js/app/shell.js';
import { t, type MessageKey } from '../../i18n';
import { Chip, type Tone } from '../../ui/parts';

const OUTCOME_META: Record<string, { label: MessageKey; tone?: Tone }> = {
  returned: { label: 'rounds.outcome.returned', tone: 'warn' },
  merged: { label: 'rounds.outcome.merged', tone: 'acid' },
  completed: { label: 'rounds.outcome.completed', tone: 'acid' },
  cancelled: { label: 'rounds.outcome.cancelled' },
};

function RoundCard({ round }: { round: Round }) {
  const outcomeMeta = round.outcome ? OUTCOME_META[round.outcome] : undefined;
  const prUrl = safeHttpsUrl(round.pr_url);
  const rail =
    round.outcome === 'returned'
      ? 'af-rail-warn'
      : round.outcome === 'merged' || round.outcome === 'completed'
        ? 'af-rail-acid'
        : !round.ended_at
          ? 'af-rail-plasma'
          : '';

  return (
    <article className={rail ? `af-card round-card ${rail}` : 'af-card round-card'} data-round={round.number}>
      <div className="af-row round-head">
        <h3 className="round-title af-mono">{t('rounds.item', { number: String(round.number) })}</h3>
        {outcomeMeta ? (
          <Chip tone={outcomeMeta.tone}>{t(outcomeMeta.label)}</Chip>
        ) : round.outcome ? (
          <Chip>{sanitizeSingleLine(round.outcome)}</Chip>
        ) : !round.ended_at ? (
          <Chip tone="plasma">{t('rounds.running')}</Chip>
        ) : null}
      </div>

      <div className="round-dates af-mono">
        <span>{t('rounds.started', { value: formatDateTime(round.started_at) })}</span>
        {round.ended_at && <span>{t('rounds.ended', { value: formatDateTime(round.ended_at) })}</span>}
      </div>

      {round.origin && (
        <div className="round-origin">
          <div className="af-row round-origin-head">
            <span className="round-route af-mono">
              {`${stageLabel(round.origin.from)} → ${stageLabel(round.origin.to)}`}
            </span>
            <Chip tone={round.origin.keep_code ? 'acid' : 'warn'}>
              {t(round.origin.keep_code ? 'rounds.codeKept' : 'rounds.codeDropped')}
            </Chip>
          </div>
          <p className="round-reason">{sanitizeText(round.origin.reason)}</p>
        </div>
      )}

      <dl className="round-facts af-mono">
        <div className="round-fact">
          <dt>{t('rounds.pr')}</dt>
          <dd>
            {round.pr ? (
              prUrl ? (
                <a className="task-link" href={prUrl} target="_blank" rel="noopener noreferrer">
                  {`#${round.pr}`}
                </a>
              ) : (
                `#${round.pr}`
              )
            ) : (
              NO_DATA
            )}
          </dd>
        </div>
        <div className="round-fact">
          <dt>{t('rounds.runs')}</dt>
          <dd>{formatInt(round.runs)}</dd>
        </div>
        <div className="round-fact">
          <dt>{t('rounds.tokens')}</dt>
          <dd>{formatTokens(round.tokens)}</dd>
        </div>
        <div className="round-fact">
          <dt>{t('rounds.duration')}</dt>
          <dd>{formatSpan(round.duration_hours)}</dd>
        </div>
      </dl>
    </article>
  );
}

export function Rounds({ task }: { task: TaskDetail }) {
  const rounds = (Array.isArray(task.rounds) ? task.rounds : [])
    .slice()
    .sort((a, b) => (b.number ?? 0) - (a.number ?? 0));
  const countLabel = t(rounds.length === 1 ? 'rounds.countOne' : 'rounds.countMany', {
    count: String(rounds.length),
  });

  return (
    <section className="af-stack" aria-labelledby="rounds-heading">
      <div className="af-card af-row task-section-bar">
        <h2 id="rounds-heading" className="task-section-title af-display">
          {t('rounds.title')}
        </h2>
        <span className="task-section-count af-mono">{countLabel}</span>
      </div>

      {rounds.length === 0 ? (
        <div className="af-card">
          <p className="task-empty af-mono">{t('rounds.empty')}</p>
        </div>
      ) : (
        rounds.map((round) => <RoundCard key={round.number} round={round} />)
      )}
    </section>
  );
}
