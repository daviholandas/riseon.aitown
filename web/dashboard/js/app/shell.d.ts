export type View = 'overview' | 'board' | 'detail' | 'factory' | 'agents' | 'projects' | 'metrics' | 'health';
export type SseStatus = 'offline' | 'connecting' | 'live' | 'reconnecting';

export interface BoardItem {
  repo?: string;
  number?: number;
  updated_at?: string;
  needs_owner?: boolean;
  run?: { state?: string; started_at?: string; finished_at?: string | null } | null;
}

export interface BoardData {
  items?: BoardItem[];
  github_ok?: boolean;
  stale?: boolean;
  generated_at?: string;
  notifications?: unknown;
}

export const state: {
  auth: 'checking' | 'unauthenticated' | 'authenticated';
  theme: 'light' | 'dark';
  route: { view: View };
  sseStatus: SseStatus;
  board: { data: BoardData | null };
};

export const actions: {
  navigate(view: View): void;
  openFactory(): void;
  openCreateModal(): void;
  refreshAll(silent: boolean): Promise<void>;
  logout(): Promise<void>;
};

export const api: { login(password: string): Promise<unknown> };

export class ApiError extends Error {
  status: number;
}

export const iconPaths: Record<string, string[]>;

export function formatTime(value: string | undefined): string;
export function isAwaitingOwnerMerge(item: BoardItem): boolean;
export function notifyMeta(notifications: unknown): { label: string; dot: string; title: string };
export function toggleTheme(): void;
export function boot(): Promise<void>;
export function signedIn(): Promise<void>;
export function renderLegacyView(): Node;
export function attachView(view: { root: HTMLElement; commit: () => void }): void;
export function subscribeStatus(listener: () => void): () => void;
