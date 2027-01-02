import { AGENT_STATE_LABELS, actions, NO_DATA, sanitizeSingleLine, type AgentActivity, type ModelRole, type RoleAgentsView } from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';
import { CliLogo } from '../ui/CliLogo';
import { Chip } from '../ui/parts';
import { optionFor, providerDisplayName, providerName, rankLabel } from './rules';

const ROLE_NAMES: Record<string, MessageKey> = { engineer: 'agents.engineer', lead: 'agents.lead', reviewer: 'agents.reviewer', housekeeper: 'agents.housekeeper' };

export function TeamCard({ roleId, runtimeRole, modelRole, activity, runtime }: { roleId: string; runtimeRole?: RoleAgentsView; modelRole?: ModelRole; activity: AgentActivity[]; runtime: boolean }) {
  const working = activity.filter(agent => agent.state === 'running');
  const agentState = working.length ? 'running' : activity.some(agent => agent.state === 'unavailable') ? 'unavailable' : activity.length ? activity[0].state : '';
  const entries = runtime ? runtimeRole?.entries : modelRole?.current;
  const name = ROLE_NAMES[roleId] ? t(ROLE_NAMES[roleId]) : sanitizeSingleLine(runtimeRole?.label || modelRole?.label || roleId);
  return <article className={`af-card ${roleId === 'engineer' ? 'af-rail-plasma' : 'af-rail-acid'} agents-team`} data-role={roleId}>
    <div className="af-row agents-team-head"><div><h3 className="af-display agents-team-title">{name}</h3>{working.map((agent, index) => <div className="agents-activity af-mono" key={index}>{[agent.cli, agent.provider, agent.model].filter(Boolean).map(value => sanitizeSingleLine(value!)).join(' · ') || NO_DATA}{agent.item && <> · <button type="button" className="agents-task-link" data-focus-key={`role-item-${roleId}-${agent.item.repo}-${agent.item.number}`} onClick={() => actions.openItem(agent.item!.repo, agent.item!.number)}>{`${sanitizeSingleLine(agent.item.repo)} #${agent.item.number}${agent.item.title ? ` · ${sanitizeSingleLine(agent.item.title)}` : ''}`}</button></>}{!agent.item && ` · ${NO_DATA}`}</div>)}{working.length === 0 && <div className="agents-activity af-mono">{NO_DATA}</div>}</div><Chip tone={agentState === 'running' ? 'plasma' : agentState === 'idle' ? 'acid' : agentState === 'unavailable' ? 'crit' : undefined}>{sanitizeSingleLine((AGENT_STATE_LABELS[agentState] || NO_DATA).toLocaleUpperCase('pt-BR'))}</Chip></div>
    {runtimeRole?.review_warning && <p className="agents-warning af-mono" role="status">{sanitizeSingleLine(runtimeRole.review_warning)}</p>}
    {entries?.length ? <ol className="agents-chain">{entries.map((entry, index) => {
      const runtimeEntry = runtime ? runtimeRole?.entries[index] : undefined;
      return <li className="chain-slot agents-chain-slot" key={`${runtimeEntry?.cli || ''}-${entry.provider}-${entry.model}-${index}`}>
        {runtimeEntry && <CliLogo cli={runtimeEntry.cli}/>}<div className="agents-entry-content"><div className="agents-rank af-mono">{index + 1}. {rankLabel(index)}</div><div className="agents-entry-name">{runtimeEntry && <>{sanitizeSingleLine((runtimeRole && optionFor(runtimeRole, runtimeEntry.cli)?.label) || runtimeEntry.cli)} · </>}<span className="af-mono">{sanitizeSingleLine(entry.model || t('agents.modelDefault'))}</span></div><div className="agents-entry-provider af-mono">{sanitizeSingleLine(runtime ? providerName(entry.provider) : providerDisplayName(entry.provider))}</div>{runtimeEntry && <div className={runtimeEntry.eligible ? 'agents-entry-ready af-mono' : 'agents-entry-unavailable af-mono'}>{runtimeEntry.eligible ? t('agents.ready') : sanitizeSingleLine(runtimeEntry.reason || NO_DATA)}</div>}{runtimeEntry?.warning && <p className="agents-warning af-mono">{sanitizeSingleLine(runtimeEntry.warning)}</p>}{runtimeEntry?.good_at?.length ? <div className="agents-tags">{runtimeEntry.good_at.map((label, i) => <Chip key={i}>{sanitizeSingleLine(label)}</Chip>)}</div> : null}</div>
      </li>;
    })}</ol> : <p className="agents-empty af-mono">{NO_DATA}</p>}
  </article>;
}
