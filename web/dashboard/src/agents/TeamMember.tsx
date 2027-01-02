import { NO_DATA, sanitizeSingleLine, type ModelEntry, type RoleAgentsView, type RoleEntryView } from '../../js/app/shell.js';
import { t } from '../i18n';
import { CliLogo } from '../ui/CliLogo';
import { Chip } from '../ui/parts';
import { optionFor, providerDisplayName, providerName, rankLabel } from './rules';

export function TeamMember({ entry, runtimeEntry, runtimeRole, index }: {
  entry: ModelEntry;
  runtimeEntry?: RoleEntryView;
  runtimeRole?: RoleAgentsView;
  index: number;
}) {
  return (
    <li className="chain-slot agents-chain-slot">
      {runtimeEntry && <CliLogo cli={runtimeEntry.cli} />}
      <div className="agents-entry-content">
        <div className="agents-rank af-mono">{index + 1}. {rankLabel(index)}</div>
        <div className="agents-entry-name">
          {runtimeEntry && <>{sanitizeSingleLine((runtimeRole && optionFor(runtimeRole, runtimeEntry.cli)?.label) || runtimeEntry.cli)} · </>}
          <span className="af-mono">{sanitizeSingleLine(entry.model || t('agents.modelDefault'))}</span>
        </div>
        <div className="agents-entry-provider af-mono">
          {sanitizeSingleLine(runtimeEntry ? providerName(entry.provider) : providerDisplayName(entry.provider))}
        </div>
        {runtimeEntry && (
          <div className={runtimeEntry.eligible ? 'agents-entry-ready af-mono' : 'agents-entry-unavailable af-mono'}>
            {runtimeEntry.eligible ? t('agents.ready') : sanitizeSingleLine(runtimeEntry.reason || NO_DATA)}
          </div>
        )}
        {runtimeEntry?.warning && <p className="agents-warning af-mono">{sanitizeSingleLine(runtimeEntry.warning)}</p>}
        {runtimeEntry?.good_at?.length ? (
          <div className="agents-tags">
            {runtimeEntry.good_at.map((label, i) => <Chip key={i}>{sanitizeSingleLine(label)}</Chip>)}
          </div>
        ) : null}
      </div>
    </li>
  );
}
