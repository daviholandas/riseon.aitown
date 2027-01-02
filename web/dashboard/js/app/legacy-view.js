// The DOM view of the routes that are not React components yet.

import { state } from '../state.js';
import { renderAgentsView } from '../views/agents.js';
import { renderProjectsView } from '../views/projects.js';
import { actions } from './actions/index.js';

export function renderLegacyView() {
  return state.route.view === 'agents' ? renderAgentsView(state, actions) : renderProjectsView(state, actions);
}
