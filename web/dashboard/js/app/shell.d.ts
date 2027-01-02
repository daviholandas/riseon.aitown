export type View = 'overview' | 'board' | 'detail' | 'factory' | 'agents' | 'projects' | 'metrics' | 'health';
export type SseStatus = 'offline' | 'connecting' | 'live' | 'reconnecting';

export type Stage = 'backlog' | 'refining' | 'ready' | 'in-progress' | 'review' | 'pull-request' | 'staging' | 'done';

export interface Run {
  state?: string;
  role?: string;
  cli?: string | null;
  provider?: string | null;
  model?: string | null;
  summary?: string | null;
  started_at?: string;
  finished_at?: string | null;
}

export interface BoardItem {
  repo: string;
  number: number;
  title: string;
  stage: Stage;
  stage_since?: string;
  updated_at?: string;
  type?: string | null;
  priority?: string | null;
  sensitive?: boolean;
  blocked?: boolean;
  removed?: boolean;
  closed?: unknown;
  needs_owner?: boolean;
  owner_action?: string | null;
  allowed_moves?: Stage[];
  production_pr_url?: string | null;
  pr?: { number: number; url: string; checks?: string } | null;
  run?: Run | null;
  /** Only for a task divided in parts. */
  parts?: { total: number; accepted: number } | null;
}

export interface Project {
  repo: string;
  paused?: boolean;
}

export interface WorkStatus {
  state: 'running' | 'waiting' | 'blocked' | 'closed' | 'idle';
  waitKind?: string | null;
  label: string;
  since: string | null;
  isRunning: boolean;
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
  board: { data: BoardData | null; loading: boolean; error: string | null };
  projects: { data: { projects?: Project[] } | null };
  /** Percentage of tasks merged without a correction of the owner. null without data. */
  autonomy: number | null;
  filters: Filters;
  /** The stage that the board shows. */
  boardStage: Stage;
  isDragging: boolean;
  /** A change that waits for the answer of the factory, by item key. */
  pendingItems: Record<string, { label: string } | undefined>;
};

export interface Filters {
  repo: string;
  type: string;
  priority: string;
}

export const actions: {
  navigate(view: View): void;
  openFactory(): void;
  openCreateModal(): void;
  refreshAll(silent: boolean): Promise<void>;
  logout(): Promise<void>;
  openItem(repo: string, number: number): void;
  moveItem(item: BoardItem, stage: Stage): Promise<void>;
  acceptHistory(item: BoardItem): Promise<void>;
  retryItem(item: BoardItem): Promise<void>;
  setFilter(key: keyof Filters, value: string): void;
  resetFilters(): void;
  setBoardStage(stage: Stage): void;
  flushPendingRender(): void;
  loadBoard(): Promise<void>;
};

export const STAGES: { id: Stage; label: string }[];
export const TYPES: { id: string; label: string }[];
export const PRIORITIES: { id: string; label: string }[];
export const OWNER_ACTION_LABELS: Record<string, string>;
export const CLI_LABELS: Record<string, string>;
export const AWAITING_OWNER_MERGE_CHIP: string;
export const STAGING_UNCONFIGURED_CHIP: string;
export const PROJECT_PAUSED_CHIP: string;

export const api: { login(password: string): Promise<unknown> };

export class ApiError extends Error {
  status: number;
}

export const iconPaths: Record<string, string[]>;

export function formatTime(value: string | undefined): string;
export function isAwaitingOwnerMerge(item: BoardItem): boolean;
export function isClosed(item: BoardItem): boolean;
export function isRemoved(item: BoardItem): boolean;
export function isStagingUnconfigured(item: BoardItem, projects?: Project[]): boolean;
export function isProjectPaused(item: BoardItem, projects?: Project[]): boolean;
export function hasClaimConflict(item: BoardItem): boolean;
export function workStatusMeta(item: BoardItem, projects?: Project[]): WorkStatus;
export function shortReason(item: BoardItem, max?: number): string;
export function agentText(run: Run): string;
export function typeLabel(type: string): string;
export function priorityLabel(priority: string): string;
export function stageLabel(stage: string): string;
export function sanitizeSingleLine(text: string, max?: number): string;
export function safeHttpsUrl(url: unknown): string | null;
export function formatRelative(iso?: string | null): string;
export function formatDurationBetween(startIso: string, endIso?: string | null, nowMs?: number): string;
export function itemKey(repo: string, number: number): string;
export function notifyMeta(notifications: unknown): { label: string; dot: string; title: string };
export function toggleTheme(): void;
export function boot(): Promise<void>;
export function signedIn(): Promise<void>;
export function renderLegacyView(): Node;
export function attachView(view: { root: HTMLElement; commit: () => void }): void;
export function subscribeStatus(listener: () => void): () => void;
