import {
  AGENT_STATE_LABELS,
  actions,
  state,
  NO_DATA,
  sanitizeSingleLine,
  type AgentActivity,
  type RoleAgentsView,
} from '../../js/app/shell.js';
import { t, type MessageKey } from '../i18n';
import { Chip } from '../ui/parts';
import { TeamActivity } from './TeamActivity';
import { TeamEditor } from './TeamEditor';
import { validateDraftChain } from './rules';
import type { ModelEntry, ModelRole, RoleEntryView } from '../../js/app/shell.js';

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
          runtime: true,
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
      ) : !runtime && modelRole ? (
        <>
          <Chip>{t(modelRole.customized ? 'agents.customized' : 'agents.default')}</Chip>
          {modelRole.active_run && <p className="agents-warning af-mono">{t('agents.activeRun')}</p>}
          <TeamEditor source={{
            id: roleId,
            runtime: false,
            name,
            version: modelRole.version,
            entries: modelEntries(modelRole.current),
            options: [{ cli: '', label: '', providers: modelRole.allowed_providers }],
            customized: modelRole.customized,
            slotBusy: state.models.data?.slot_busy,
            suggestions: Object.fromEntries((state.models.data?.catalog?.providers || []).map(provider =>
              [provider.provider, provider.models.map(model => model.id)])),
            validate: entries => validateDraftChain(modelRole, entries, state.models.data?.kilo_allowed_owners),
            test: async entry => {
              const report = await actions.testRoleModels(roleId, [{ provider: entry.provider, model: entry.model }]);
              return report.results?.[0] || { status: 'unavailable' };
            },
            save: async (entries, version) => modelSnapshot(
              (await actions.saveRoleModels(roleId, entries.map(({ provider, model }) => ({ provider, model })), version))
                .roles?.find(role => role.role === roleId),
            ),
            reset: async version => modelSnapshot((await actions.resetRoleModels(roleId, version))
              .roles?.find(role => role.role === roleId)),
            reload: async () => {
              await actions.loadModels(true);
              if (state.models.error) throw new Error(state.models.error);
              return state.models.data?.roles?.find(role => role.role === roleId)?.version;
            },
          }} />
        </>
      ) : <p className="agents-empty af-mono">{NO_DATA}</p>}
    </article>
  );
}

function modelEntries(entries: ModelEntry[]): RoleEntryView[] {
  return entries.map(entry => ({ ...entry, cli: '', label: '', eligible: true }));
}

function modelSnapshot(role: ModelRole | undefined) {
  return role ? { version: role.version, entries: modelEntries(role.current) } : undefined;
}
