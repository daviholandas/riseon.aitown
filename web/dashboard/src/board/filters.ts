import { state, type BoardItem } from '../../js/app/shell.js';

export const NO_TYPE = '__null__';

export function filtersActive(): boolean {
  return Object.values(state.filters).some((value) => value !== 'all');
}

export function matchesFilters(item: BoardItem): boolean {
  const { repo, type, priority } = state.filters;
  if (repo !== 'all' && item.repo !== repo) return false;
  if (type !== 'all' && (item.type ?? NO_TYPE) !== type) return false;
  return priority === 'all' || item.priority === priority;
}

export function filterRepos(): string[] {
  const repos = [...(state.board.data?.items ?? []), ...(state.projects.data?.projects ?? [])].map((x) => x.repo);
  return [...new Set(repos)].sort();
}
