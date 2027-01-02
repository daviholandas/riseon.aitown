import {
  AGENT_STATE_LABELS,
  actions,
  state,
  NO_DATA,
  sanitizeSingleLine,
  type AgentActivity,
  type ModelRole,
  type RoleAgentsView,
} from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';
import { Chip } from '../ui/parts';
import { TeamActivity } from './TeamActivity';
import { TeamMember } from './TeamMember';
import { TeamEditor } from './TeamEditor';

const ROLE_NAMES: Record<string, MessageKey> = {
  engineer: 'agents.engineer',
  lead: 'agents.lead',
  reviewer: 'agents.reviewer',
  housekeeper: 'agents.housekeeper',
};

export function TeamCard({ roleId, runtimeRole, modelRole, activity, runtime }: {
  roleId: string;
  runtimeRole?: RoleAgentsView;
  modelRole?: ModelRole;
  activity: AgentActivity[];
  runtime: boolean;
}) {
  const working = activity.filter(agent => agent.state === 'running');
  const agentState = working.length ? 'running' : activity.some(agent => agent.state === 'unavailable')
    ? 'unavailable' : activity.length ? activity[0].state : '';
  const entries = runtime ? runtimeRole?.entries : modelRole?.current;
  const name = ROLE_NAMES[roleId] ? t(ROLE_NAMES[roleId]) : sanitizeSingleLine(runtimeRole?.label || modelRole?.label || roleId);
  return (
    <article className={`af-card ${roleId === 'engineer' ? 'af-rail-plasma' : 'af-rail-acid'} agents-team`} data-role={roleId}>
      <div className="af-row agents-team-head">
        <div>
          <h3 className="af-display agents-team-title">{name}</h3>
          <TeamActivity roleId={roleId} working={working} />
        </div>
        <Chip tone={agentState === 'running' ? 'plasma' : agentState === 'idle' ? 'acid' : agentState === 'unavailable' ? 'crit' : undefined}>
          {sanitizeSingleLine((AGENT_STATE_LABELS[agentState] || NO_DATA).toLocaleUpperCase('pt-BR'))}
        </Chip>
      </div>
      {runtimeRole?.review_warning && (
        <p className="agents-warning af-mono" role="status">{sanitizeSingleLine(runtimeRole.review_warning)}</p>
      )}
      {runtime && runtimeRole ? (
        <TeamEditor source={{
          id: roleId,
          name,
          version: runtimeRole.version,
          entries: runtimeRole.entries,
          options: runtimeRole.options,
          customized: runtimeRole.customized,
          suggestions: Object.fromEntries((state.models.data?.catalog?.providers || []).map(provider =>
            [provider.provider, provider.models.map(model => model.id)])),
          test: entry => actions.testRoleAgent(roleId, entry),
          save: async (entries, version) => (await actions.saveRoleAgents(roleId, entries, version))
            .roles?.find(role => role.role === roleId),
          reset: async version => (await actions.resetRoleAgents(roleId, version))
            .roles?.find(role => role.role === roleId),
          reload: async () => {
            await actions.loadCLIs(true);
            if (state.clis.error) throw new Error(state.clis.error);
            return actions.roleAgents(roleId)?.version;
          },
        }} />
      ) : entries?.length ? (
        <ol className="agents-chain">
          {entries.map((entry, index) => (
            <TeamMember
              key={`${runtime ? runtimeRole?.entries[index]?.cli || '' : ''}-${entry.provider}-${entry.model}-${index}`}
              entry={entry}
              runtimeEntry={runtime ? runtimeRole?.entries[index] : undefined}
              runtimeRole={runtimeRole}
              index={index}
            />
          ))}
        </ol>
      ) : <p className="agents-empty af-mono">{NO_DATA}</p>}
    </article>
  );
}
