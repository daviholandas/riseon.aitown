import { sanitizeText, type TaskDetail } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Icon } from '../../ui/Icon';
import { TeamDivision } from './TeamDivision';
import { TeamLeadTurns } from './TeamLeadTurns';
import { TeamRoster } from './TeamRoster';

export function Team({ task }: { task: TaskDetail }) {
  const plan = task.plan;
  const parts = plan?.parts ?? [];
  const warnings = (plan?.warnings ?? []).map((w) => sanitizeText(w)).filter(Boolean);
  const contract = plan?.contract?.trim() ? sanitizeText(plan.contract.trim()) : '';
  const turns = plan?.lead_turns ?? [];

  return (
    <div className="af-stack team-root">
      {warnings.length > 0 && (
        <section className="af-card af-rail-warn team-warnings" role="note" aria-labelledby="team-warnings-heading">
          <div className="team-warnings-head">
            <Icon name="alert" className="icon icon-sm" />
            <h2 id="team-warnings-heading" className="team-warnings-title">
              {t('team.warningsTitle')}
            </h2>
          </div>
          <ul className="team-warnings-list">
            {warnings.map((warning, i) => (
              <li key={i}>{warning}</li>
            ))}
          </ul>
        </section>
      )}

      <TeamDivision task={task} />

      <TeamRoster task={task} />

      {contract && (
        <section className="af-card team-card" aria-labelledby="team-contract-heading">
          <h2 id="team-contract-heading" className="af-display team-card-title">
            {t('team.contract.title')}
          </h2>
          <p className="team-text team-contract-text">{contract}</p>
        </section>
      )}

      <TeamLeadTurns turns={turns} parts={parts} />
    </div>
  );
}
