import {
  formatDateTime,
  sanitizeSingleLine,
  sanitizeText,
  type LeadTurn,
  type Part,
} from '../../../js/app/shell.js';
import { t } from '../../i18n';
import { Icon } from '../../ui/Icon';
import { Chip } from '../../ui/parts';
import { leadActionText } from './TeamHelpers';

function sourceLabel(source: string): string {
  if (source === 'turn') return t('team.turns.sourceTurn');
  if (source === 'coordinator') return t('team.turns.sourceCoordinator');
  return sanitizeSingleLine(source || 'Lead');
}

export function TeamLeadTurns({ turns, parts }: { turns: LeadTurn[]; parts: Part[] }) {
  if (turns.length === 0) return null;
  const ordered = turns.slice().sort((a, b) => (Date.parse(b.at || '') || 0) - (Date.parse(a.at || '') || 0));

  return (
    <section className="af-card team-card" aria-labelledby="team-turns-heading">
      <div className="af-row team-card-head">
        <h2 id="team-turns-heading" className="af-display team-card-title">
          {t('team.turns.title')}
        </h2>
        <span className="af-mono team-muted-xs">
          {ordered.length === 1
            ? t('team.turns.countOne')
            : t('team.turns.countMany', { count: String(ordered.length) })}
        </span>
      </div>

      <ol className="team-turns">
        {ordered.map((turn, idx) => {
          const actions = turn.actions ?? [];
          return (
            <li key={`${turn.run_id ?? turn.at}-${idx}`} className="chain-slot team-turn">
              <div className="af-row team-turn-head">
                <time className="af-mono team-muted-xs" dateTime={turn.at || ''}>
                  {formatDateTime(turn.at)}
                </time>
                <Chip>{sourceLabel(turn.source)}</Chip>
              </div>
              {turn.summary && <p className="team-text">{sanitizeText(turn.summary)}</p>}
              {actions.length > 0 && (
                <ul className="team-turn-actions">
                  {actions.map((action, aIdx) => {
                    const refused = action.refused?.trim();
                    return (
                      <li
                        key={aIdx}
                        className={refused ? 'team-turn-action is-refused' : 'team-turn-action'}
                      >
                        <strong className="team-turn-action-title">{leadActionText(action, parts)}</strong>
                        {action.text?.trim() && <p className="team-text">{sanitizeText(action.text)}</p>}
                        {refused && (
                          <p className="team-turn-refusal">
                            <Icon name="alert" className="icon icon-xs" />
                            <span>{t('team.turns.refused', { reason: sanitizeText(refused) })}</span>
                          </p>
                        )}
                      </li>
                    );
                  })}
                </ul>
              )}
            </li>
          );
        })}
      </ol>
    </section>
  );
}
