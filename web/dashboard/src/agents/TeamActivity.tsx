import { actions, NO_DATA, sanitizeSingleLine, type AgentActivity } from '../../js/app/shell.js';

export function TeamActivity({ roleId, working }: { roleId: string; working: AgentActivity[] }) {
  return working.map((agent, index) => (
    <div className="agents-activity af-mono" key={index}>
      {[agent.cli, agent.provider, agent.model]
        .filter(Boolean)
        .map(value => sanitizeSingleLine(value!))
        .join(' · ') || NO_DATA}
      {agent.item ? (
        <>
          {' · '}
          <button
            type="button"
            className="agents-task-link"
            data-focus-key={`role-item-${roleId}-${agent.item.repo}-${agent.item.number}`}
            onClick={() => actions.openItem(agent.item!.repo, agent.item!.number)}
          >
            {`${sanitizeSingleLine(agent.item.repo)} #${agent.item.number}${agent.item.title ? ` · ${sanitizeSingleLine(agent.item.title)}` : ''}`}
          </button>
        </>
      ) : ` · ${NO_DATA}`}
    </div>
  ));
}
