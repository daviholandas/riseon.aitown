import { isAwaitingOwnerMerge, state, type View } from '../../js/app/shell.js';
import type { MessageKey } from '../i18n';

export interface Destination {
  view: View;
  label: MessageKey;
  icon: string;
  count: number | null;
}

export function destinations(): Record<'overview' | 'board' | 'agents' | 'projects' | 'metrics' | 'health', Destination> {
  const items = state.board.data?.items ?? [];
  const owner = items.filter((item) => item.needs_owner || isAwaitingOwnerMerge(item)).length;
  return {
    overview: { view: 'overview', label: 'nav.overview', icon: 'overview', count: owner || null },
    board: { view: 'board', label: 'nav.board', icon: 'board', count: items.length || null },
    agents: { view: 'agents', label: 'nav.agents', icon: 'agents', count: null },
    projects: { view: 'projects', label: 'nav.projects', icon: 'server', count: null },
    metrics: { view: 'metrics', label: 'nav.metrics', icon: 'metrics', count: null },
    health: { view: 'health', label: 'nav.health', icon: 'shield', count: null },
  };
}

// An item page belongs to the board.
export function activeView(): View {
  return state.route.view === 'detail' ? 'board' : state.route.view;
}
