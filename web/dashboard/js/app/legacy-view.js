// The existing DOM view of the current route.

import { state } from '../state.js';
import { renderAgentsView } from '../views/agents.js';
import { renderBoardView } from '../views/board.js';
import { renderDetailView } from '../views/detail.js';
import { renderHealthView } from '../views/health.js';
import { renderMetricsView } from '../views/metrics.js';
import { renderOverviewView } from '../views/overview.js';
import { renderProjectsView } from '../views/projects.js';
import { actions } from './actions/index.js';

export function renderLegacyView() {
  if (state.route.view === 'board') return renderBoardView(state, actions);
  if (state.route.view === 'detail') return renderDetailView(state, actions);
  if (state.route.view === 'agents') return renderAgentsView(state, actions);
  if (state.route.view === 'projects') return renderProjectsView(state, actions);
  if (state.route.view === 'metrics') return renderMetricsView(state, actions);
  if (state.route.view === 'health') return renderHealthView(state, actions);
  return renderOverviewView(state, actions);
}
