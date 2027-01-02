// The DOM view of the routes that are not React components yet.

import { state } from '../state.js';
import { renderHealthView } from '../views/health.js';
import { renderMetricsView } from '../views/metrics.js';
import { actions } from './actions/index.js';

export function renderLegacyView() {
  if (state.route.view === 'metrics') return renderMetricsView(state, actions);
  return renderHealthView(state, actions);
}
