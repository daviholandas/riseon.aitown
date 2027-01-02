import {
  NO_DATA, actions, formatDateTime, safeHttpsUrl, sanitizeSingleLine, sanitizeText, state,
  type HealthData, type HealthRow,
} from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';
import { Chip, type Tone } from '../ui/parts';

const statuses: Record<string, { label: MessageKey; tone?: Tone }> = {
  queued: { label: 'health.queued' },
  running: { label: 'health.running', tone: 'plasma' },
  diagnosed: { label: 'health.diagnosed', tone: 'acid' },
  failed: { label: 'health.failed', tone: 'crit' },
};
const confidence: Record<string, MessageKey> = {
  low: 'health.confidenceLow', medium: 'health.confidenceMedium', high: 'health.confidenceHigh',
};

function Link({ url, closed }: { url?: string; closed?: boolean }) {
  const safe = safeHttpsUrl(url);
  if (!safe) return url ? <span>{t('health.openPr')} ({NO_DATA})</span> : null;
  return (
    <a className="af-btn af-btn-xs" href={safe} target="_blank" rel="noopener noreferrer">
      {t(closed ? 'health.closedPr' : 'health.openPr')}
    </a>
  );
}

function Investigate({ row, again }: { row: HealthRow; again?: boolean }) {
  return (
    <button
      type="button"
      className="af-btn af-btn-xs health-ask"
      data-fingerprint={row.fingerprint}
      data-focus-key={`investigate-${row.fingerprint}`}
      disabled={state.health.pending !== null}
      onClick={() => void actions.investigate(row.fingerprint)}
    >
      {t(state.health.pending === row.fingerprint ? 'health.pending' : again ? 'health.again' : 'health.investigate')}
    </button>
  );
}

function Status({ value }: { value?: string }) {
  const status = value ? statuses[value] : undefined;
  return status ? <Chip tone={status.tone}>{t(status.label)}</Chip> : null;
}

function HealthKpis({ data }: { data: HealthData }) {
  const values = [
    [data.feed_known && Array.isArray(data.open) ? String(data.open.length) : NO_DATA, t('health.open')],
    [Array.isArray(data.waiting) ? String(data.waiting.length) : NO_DATA, t('health.waiting')],
    [typeof data.solved_alone_30d === 'number' ? String(data.solved_alone_30d) : NO_DATA, t('health.solved')],
  ];
  return (
    <div className="home-kpis af-mono">
      {values.map(([value, label]) => (
        <div className="home-kpi" key={label}>
          <div className="home-kpi-val">{value}</div>
          <div className="home-kpi-label">{label}</div>
        </div>
      ))}
    </div>
  );
}

function WaitingCard({ row }: { row: HealthRow }) {
  return (
    <article className="chain-slot health-row">
      <h3>{sanitizeSingleLine(row.title)}</h3>
      {row.action && <p>{sanitizeText(row.action)}</p>}
      <div className="health-actions">
        <Link url={row.pull_url} />
      </div>
    </article>
  );
}

function OpenCard({ row }: { row: HealthRow }) {
  return (
    <article className="chain-slot health-row" data-fingerprint={row.fingerprint}>
      <div className="af-row health-row-head">
        <h3>{sanitizeSingleLine(row.title)}</h3>
        <Status value={row.investigation} />
      </div>
      {row.detail && <p>{sanitizeText(row.detail)}</p>}
      {row.since && <p className="af-mono health-date">{t('health.since', { date: formatDateTime(row.since) })}</p>}
      <div className="health-actions">
        {row.tasks?.map((task) => (
          <button
            type="button"
            className="af-btn af-btn-xs"
            key={`${task.repo}#${task.number}`}
            onClick={() => actions.openItem(task.repo, task.number)}
          >
            {sanitizeSingleLine(task.repo)}#{task.number}
          </button>
        ))}
        {row.can_investigate && !row.investigation && <Investigate row={row} />}
      </div>
    </article>
  );
}

function CaseCard({ row }: { row: HealthRow }) {
  const d = row.diagnosis;
  return (
    <article className="chain-slot health-row">
      <div className="af-row health-row-head">
        <h3>{sanitizeSingleLine(row.title)}</h3>
        <Status value={row.status} />
      </div>
      <div className="health-actions">
        <Chip tone={row.open ? 'crit' : 'acid'}>{t(row.open ? 'health.problemOpen' : 'health.problemClosed')}</Chip>
        {d && <Chip>{d.confidence && confidence[d.confidence] ? t(confidence[d.confidence]) : NO_DATA}</Chip>}
      </div>
      {row.failure && <p>{sanitizeText(row.failure)}</p>}
      {d && (
        <dl className="health-facts">
          {d.cause && (
            <div>
              <dt>{t('health.cause')}</dt>
              <dd>{sanitizeText(d.cause)}</dd>
            </div>
          )}
          <div>
            <dt>{t('health.fix')}</dt>
            <dd>{d.fix_summary ? sanitizeText(d.fix_summary) : t(d.fix === 'owner_only' ? 'health.ownerOnly' : 'health.noFix')}</dd>
          </div>
          {d.owner_action && (
            <div>
              <dt>{t('health.action')}</dt>
              <dd>{sanitizeText(d.owner_action)}</dd>
            </div>
          )}
        </dl>
      )}
      {d?.evidence?.length ? (
        <details className="af-details">
          <summary>{t('health.evidence')}</summary>
          <ul>
            {d.evidence.map((e, i) => (
              <li key={i}>
                <code>{sanitizeSingleLine(e.where)}</code> {sanitizeText(e.detail)}
              </li>
            ))}
          </ul>
        </details>
      ) : null}
      {row.not_published && <p>{t('health.noPr', { reason: sanitizeSingleLine(row.not_published) })}</p>}
      <div className="health-actions">
        <Link url={row.pull_url} closed={row.pull_closed} />
        {row.can_investigate && <Investigate row={row} again />}
      </div>
    </article>
  );
}

function RepairedCard({ row }: { row: HealthRow }) {
  return (
    <article className="chain-slot health-row">
      <h3>{sanitizeSingleLine(row.title)}</h3>
      <p>{row.repair_text ? sanitizeText(row.repair_text) : t('health.returned')} ·{' '}
        <span className="health-date">{formatDateTime(row.at)}</span>
      </p>
    </article>
  );
}

export function Health() {
  const { data, loading, error } = state.health;
  const open = data?.open ?? [];
  const waiting = data?.waiting ?? [];
  const cases = data?.cases ?? [];
  const repaired = data?.repaired ?? [];
  const investigator = data?.investigator;
  return (
    <main id="main-content" className="af-main" tabIndex={-1}>
      <div className="af-stack">
        <section className="af-card af-rail-forge">
          <div className="af-row">
            <div>
              <div className="home-eyebrow af-mono">{t('health.eyebrow')}</div>
              <h1 className="home-title af-display">{t('health.title')}</h1>
            </div>
            <button type="button" className="af-btn af-btn-xs" data-focus-key="health-refresh"
              onClick={() => void actions.loadHealth()}>
              {t('health.refresh')}
            </button>
          </div>
          {data && <HealthKpis data={data} />}
          {data?.solved_since && (
            <p className="health-note af-mono">{t('health.counting', { date: formatDateTime(data.solved_since) })}</p>
          )}
        </section>
        {loading && !data && <div className="af-card" role="status">{t('health.loading')}</div>}
        {error && (
          <div className="af-card af-rail-crit" role="alert">
            {sanitizeText(error)}{' '}
            <button type="button" className="af-btn af-btn-xs" onClick={() => void actions.loadHealth()}>
              {t('health.refresh')}
            </button>
          </div>
        )}
        {data && <>
          {!data.feed_known && <div className="af-card af-rail-crit" role="status">{t('health.unknown')}</div>}
          <section className="af-card af-rail-forge health-section">
            <h2 id="health-waiting-heading">{t('health.waiting')}</h2>
            {waiting.length ? waiting.map((row, i) => <WaitingCard key={i} row={row} />)
              : <p>{Array.isArray(data.waiting) ? t('health.noneWaiting') : NO_DATA}</p>}
          </section>
          <section className="af-card af-rail-crit health-section">
            <h2 id="health-open-heading">{t('health.open')}</h2>
            {open.length ? open.map((row) => <OpenCard key={row.fingerprint} row={row} />)
              : <p>{data.feed_known && !Array.isArray(data.open) ? NO_DATA
                : t(data.feed_known ? 'health.noneOpen' : 'health.unknownState')}</p>}
          </section>
          <section className="af-card af-rail-sec health-section">
            <h2 id="health-cases-heading">{t('health.cases')}</h2>
            {investigator && <p className="af-mono">{investigator.available
              ? t('health.investigations', {
                used: investigator.used_today == null ? NO_DATA : String(investigator.used_today),
                limit: investigator.per_day == null ? NO_DATA : String(investigator.per_day),
              }) : sanitizeSingleLine(investigator.reason || NO_DATA)}</p>}
            {cases.length ? cases.map((row) => <CaseCard key={row.fingerprint} row={row} />)
              : <p>{Array.isArray(data.cases) ? t('health.noneCases') : NO_DATA}</p>}
          </section>
          <section className="af-card af-rail-acid health-section">
            <h2 id="health-repaired-heading">{t('health.repaired')}</h2>
            {repaired.length ? repaired.map((row, i) => <RepairedCard key={i} row={row} />)
              : <p>{data.solved_since && Array.isArray(data.repaired) ? t('health.noneRepaired') : NO_DATA}</p>}
          </section>
        </>}
      </div>
    </main>
  );
}
