import { actions, type View } from '../../js/app/shell.js';
import type { MessageKey } from '../i18n';

export interface NavItem {
  id: string;
  view?: View;
  label: MessageKey;
  icon: string;
  run: () => void;
}

// Single list used by the sidebar (desktop rail + phone/tablet drawer) and the dock.
export const NAV_ITEMS: NavItem[] = [
  { id: 'overview', view: 'overview', label: 'nav.overview', icon: 'dock-overview', run: () => actions.navigate('overview') },
  { id: 'board', view: 'board', label: 'nav.board', icon: 'dock-board', run: () => actions.navigate('board') },
  { id: 'factory', view: 'factory', label: 'nav.factory', icon: 'nav-factory', run: () => actions.openFactory() },
  { id: 'agents', view: 'agents', label: 'nav.agents', icon: 'dock-agents', run: () => actions.navigate('agents') },
  { id: 'projects', view: 'projects', label: 'nav.projects', icon: 'server', run: () => actions.navigate('projects') },
  { id: 'metrics', view: 'metrics', label: 'nav.metrics', icon: 'dock-metrics', run: () => actions.navigate('metrics') },
  { id: 'health', view: 'health', label: 'nav.health', icon: 'shield', run: () => actions.navigate('health') },
];

export const DOCK_IDS = ['overview', 'board', 'agents', 'metrics'] as const;

export function dockItems(): NavItem[] {
  return DOCK_IDS.map((id) => NAV_ITEMS.find((item) => item.id === id)!);
}

// Any task page marks "Task" active, and the archive is a part of the Board.
export function activeView(view: View): View {
  if (view === 'archive') return 'board';
  return view === 'detail' ? 'factory' : view;
}
