export type View = 'overview' | 'board' | 'archive' | 'detail' | 'factory' | 'agents' | 'projects' | 'metrics' | 'health';
export type SseStatus = 'offline' | 'connecting' | 'live' | 'reconnecting';

export type Stage = 'backlog' | 'refining' | 'ready' | 'in-progress' | 'review' | 'pull-request' | 'staging' | 'done';

/** A part of the task page. null is the first one, the factory floor. */
export type TaskSection = 'team' | 'conversation' | 'runs' | 'rounds' | 'description' | 'history' | 'metrics';
export type TaskDialog = 'move' | 'edit' | 'archive' | 'delete' | 'follow_up' | 'approve';

export interface AgentSpec {
  cli: string;
  provider?: string;
  model?: string;
}

export interface Run {
  id?: string;
  attempt?: number;
  round?: number;
  activity?: string;
  error?: string | null;
  failure_kind?: string | null;
  retry_at?: string | null;
  problems?: { field?: string; problem?: string }[];
  warning?: string | null;
  blocked_reason?: string;
  review_kind?: string;
  review?: { decision: string; findings?: Record<string, number> } | null;
  work_saved?: boolean | null;
  risks?: string[];
  tests_run?: { command: string; passed: boolean; details: string }[];
  input_tokens?: number;
  fresh_input_tokens?: number;
  cached_input_tokens?: number;
  output_tokens?: number;
  usage_unknown?: boolean;
  queue_note?: string;
  took_over_from?: string;
  takeover_reason?: string;
  work_note?: string;
  next_step?: string;
  problem_type?: string;
  problem_reason_id?: string;
  problem_actor?: string;
  problem_owner_action?: string;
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
  merged?: boolean;
  blocked?: boolean;
  removed?: boolean;
  closed?: unknown;
  needs_owner?: boolean;
  owner_action?: string | null;
  allowed_moves?: Stage[];
  production_pr_url?: string | null;
  pr?: { number: number; url: string; checks?: string; review?: string } | null;
  run?: Run | null;
  /** Only for a task divided in parts. */
  parts?: { total: number; accepted: number } | null;
}

export type PartState =
  | 'waiting' | 'queued' | 'running' | 'delivered' | 'returned' | 'accepted' | 'joining' | 'joined' | 'failed' | 'cancelled';

export interface Part {
  id: string;
  title: string;
  task: string;
  files?: string[];
  acceptance?: string[];
  depends_on?: string[];
  agent?: AgentSpec | null;
  token_budget?: number;
  state: PartState;
  wait_reason?: string;
  returns?: number;
  tokens?: number;
  runs?: Run[];
  branch_url?: string;
  decision?: string;
  updated_at?: string;
}

export interface LeadTurn {
  at: string;
  source: string;
  run_id?: string;
  summary: string;
  actions?: { action: string; part?: string; text?: string; agent?: AgentSpec | null; parts?: Partial<Part>[]; refused?: string }[];
}

export interface Plan {
  contract?: string;
  parts?: Part[];
  warnings?: string[];
  lead_turns?: LeadTurn[];
}

export type DivisionMode = 'lead' | 'divide' | 'single';

export interface ReviewStatus {
  kind: 'behavior' | 'security' | 'full';
  state: 'waiting' | 'running' | 'approved' | 'changes_requested';
  agent?: string;
  run_id?: string;
  tokens?: number;
}

export interface Message {
  id: string;
  at: string;
  from: 'owner' | 'lead' | 'agent' | 'factory';
  to: string;
  mode?: '' | 'guide' | 'pause' | 'adjust';
  text: string;
  state: 'sent' | 'delivered' | 'next_run' | 'not_delivered';
  run_id?: string;
}

export interface Round {
  number: number;
  started_at: string;
  ended_at?: string | null;
  origin?: { reason: string; from: string; to: string; keep_code: boolean; actor: string; source: string } | null;
  pr?: number | null;
  pr_url?: string;
  outcome?: 'returned' | 'merged' | 'completed' | 'cancelled' | '';
  runs: number;
  tokens: number;
  duration_hours: number;
}

/** The task with everything of its page: GET /api/v1/items/{owner}/{repo}/{number} (internal/board). */
export interface TaskDetail extends BoardItem {
  url?: string;
  author?: string;
  created_at?: string;
  content_version?: string;
  blocked_reason?: string | null;
  body_markdown?: string;
  branch_url?: string;
  merged?: boolean;
  closed?: { outcome: 'completed' | 'cancelled'; without_staging?: boolean; pr_closed?: boolean; at: string; by_owner: boolean } | null;
  closing?: { outcome: string; error?: string } | null;
  returning?: { from: string; to: string; reason: string; keep_code: boolean; error?: string; at: string } | null;
  allowed_returns?: Stage[];
  allowed_actions?: ('edit' | 'archive' | 'delete' | 'follow_up')[];
  round?: number;
  /** The task came back to Refinamento and waits for the owner to change it or to call the Lead. */
  owner_turn?: boolean;
  problem?: { type: string; type_label: string; reason_id: string; reason: string; actor: string; owner_action: string; needs_owner: boolean } | null;
  division?: { mode: DivisionMode; agents: AgentSpec[]; reason?: string; editable: boolean } | null;
  reviews?: ReviewStatus[];
  readiness?: {
    state: 'checking' | 'questions' | 'ready';
    rounds?: number;
    check?: Record<'goal' | 'criteria' | 'verification' | 'access_and_data' | 'dependencies' | 'risks' | 'size', string> & { checked?: string[] };
    questions?: { id: string; topic: string; question: string; options?: string[] }[];
    answers?: { id: string; topic?: string; answer: string; at: string }[];
    missing?: string[];
    wait_reason?: string;
    force_spec?: boolean;
  } | null;
  runs?: Run[];
  events?: { at: string; kind: string; text: string; url: string | null }[];
  related?: { repo: string; number: number; title: string; url: string; relation: 'follow_up' | 'origin' }[];
  plan?: Plan | null;
  messages?: Message[];
  rounds?: Round[];
  metrics?: TaskMetrics | null;
}

export interface TaskMetrics {
  started_at: string | null;
  merged_at: string | null;
  lead_time_hours: number | null;
  stages?: { stage: string; hours: number; entries: number }[];
  agent_hours: number | null;
  owner_wait_hours: number | null;
  breakdown?: { agents_hours: number; ci_hours: number; owner_hours: number; other_hours: number } | null;
  tokens?: { total: number; cached_pct: number | null } | null;
  runs: number;
  failed_runs: number;
  corrections?: { total: number; ci: number; review: number; owner: number; unknown: number };
  first_pass_checks: boolean | null;
  returns?: number;
  readiness_rounds?: number;
}

export interface TraceStep {
  seq: number;
  at?: string;
  kind: string;
  status?: string;
  title?: string;
  tool?: string;
  command?: string;
  output?: string;
  reason?: string;
  provider?: string;
  model?: string;
  input_tokens?: number;
  output_tokens?: number;
  exit_code?: number | null;
  duration_ms?: number | null;
  truncated?: boolean;
}

export interface Trace {
  run?: Run;
  live: boolean;
  available: boolean;
  truncated?: boolean;
  steps?: TraceStep[];
  diagnostics?: string;
}

export interface ArchivedItem {
  repo: string;
  number: number;
  title: string;
  url: string;
  stage: Stage;
  outcome: 'completed' | 'cancelled';
  archived_at: string;
  archived_reason?: string;
}

export interface CliModelCheck { model: string; ok: boolean; checked_at?: string; error?: string }
export interface CliView {
  cli: string; label: string; version?: string; available: boolean; signed_in: boolean;
  expires_at?: string; checked_at?: string; check_ok: boolean; check_error?: string;
  eligible: boolean; reason?: string; renew_command?: string; renew_note?: string;
  running: number; max_runs: number; models?: CliModelCheck[];
}
export interface RoleEntry { cli: string; provider: string; model: string; good_at?: string[] }
export interface RoleEntryView extends RoleEntry { label: string; eligible: boolean; reason?: string; warning?: string }
export interface CliOption { cli: string; label: string; providers: string[] }
export interface RoleAgentsView {
  role: string; label: string; version: number; customized: boolean; changed_at?: string | null;
  entries: RoleEntryView[]; default: RoleEntry[]; options: CliOption[]; review_warning?: string;
}
export interface ClisData {
  enabled: boolean; clis?: CliView[]; roles?: RoleAgentsView[];
  limits?: { agent_changes?: number | null; task_tokens?: number | null }; warning?: string;
}
export interface AgentActivity {
  role: string; state: string; item?: { repo: string; number: number; title?: string } | null;
  cli?: string | null; provider?: string | null; model?: string | null; since?: string | null;
}
export interface ModelEntry { provider: string; model: string }
export interface ModelRole {
  role: string; label: string; allowed_providers: string[]; current: ModelEntry[]; default: ModelEntry[];
  version: number; customized: boolean; changed_at?: string | null; active_run?: boolean;
}
export interface CatalogProvider {
  provider: string; label: string; ok: boolean; error?: string; fetched_at?: string;
  models: { id: string; name?: string }[];
}
export interface ModelsData {
  warning?: string; slot_busy?: boolean; kilo_allowed_owners?: string[]; roles?: ModelRole[];
  catalog?: { fetched_at?: string; cached?: boolean; providers?: CatalogProvider[] };
}
export interface AgentTestResult {
  cli?: string; provider?: string; model?: string; status: string; label?: string;
  message?: string; latency_ms?: number; retry_at?: string;
}

export interface Project {
  repo: string;
  paused?: boolean; active_runs?: number; open?: number; in_progress?: number;
  default_branch?: string; source?: string; paused_at?: string | null; deploy_configured?: boolean;
}

export interface AvailableRepository { repo: string; description?: string; default_branch?: string; private?: boolean; connected?: boolean; paused?: boolean; archived?: boolean; disabled?: boolean }
export interface ReadinessCheck { id: string; label: string; status: string; blocking: boolean; detail?: string; action?: string; items?: string[] }
export interface ReadinessReport { repo: string; ready: boolean; checks?: ReadinessCheck[]; default_branch?: string; kind?: string; delivery?: string }
export interface PrepareCommands { restore: string; build: string; lint: string; test: string; integration: string; bundle?: string }
export interface PrepareImage { name: string; dockerfile: string; context: string }
export interface PrepareChoices {
  kind: string; delivery: string; commands: PrepareCommands; images?: PrepareImage[]; sensitive_paths: string[];
  codeowner: string; factory_ci_repo: string; factory_ci_sha: string; conflict_resolutions?: Record<string, string>;
}
export interface PrepareToolchainMatch { name: string; requested_version: string; resolved_version?: string; available: boolean; note?: string; suggested_override?: string }
export interface PrepareDiagnosis {
  summary: string; supported: boolean; unsupported_reason?: string; kind: string; delivery: string;
  languages: string[]; tools: { name: string; version: string; source: string }[]; commands: PrepareCommands;
  tests_need_docker: boolean; dockerfiles: PrepareImage[]; sensitive_paths: { path: string; reason: string }[];
  risks: string[]; missing: string[];
}
export interface PreparePreview {
  base_branch: string; base_sha: string; diff_hash: string; generated_at: string;
  files: { path: string; action: string; needs_choice: boolean; allowed_resolutions?: string[]; selected_resolution?: string; conflict_reason?: string; diff: string }[];
  has_conflicts: boolean; self_check_ok: boolean; self_check_errors?: string[]; warnings?: string[]; command_notice: string;
}
export interface Preparation {
  id: string; repo: string; state: string; created_at: string; updated_at: string; default_branch: string;
  diagnosis?: PrepareDiagnosis; choices?: PrepareChoices; preview?: PreparePreview;
  toolchain_matches?: PrepareToolchainMatch[]; missing_toolchains?: PrepareToolchainMatch[];
  pr?: { number: number; url: string; branch: string; base: string; state: string; base_sha: string; commit_sha: string; opened_at: string; merged_at?: string; merge_sha?: string };
  readiness?: ReadinessReport; error?: string; error_kind?: string; error_actions?: string[]; install_url?: string;
  failed_state?: string; branch_rules_steps?: string[]; factory_ci_repo?: string; factory_ci_sha?: string; owner_handle?: string; active_phase?: string;
}
export interface PreparationsData {
  preparations: Preparation[]; open_count: number; open_limit: number; factory_ci_repo?: string; factory_ci_sha?: string;
  toolchains: { name: string; versions: string[] }[];
}
export interface ProjectOptions { repo: string; deploy_repo?: string; deploy_actor?: string; production_url?: string; check_app?: string; checks?: string[] }
export interface ProjectData { projects?: Project[]; installation_url?: string }
export interface AvailableProjectsData { repositories?: AvailableRepository[]; installation_url?: string; warning?: string; owner?: string }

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

export interface HealthRow {
  fingerprint: string; title: string; detail?: string; action?: string; pull_url?: string; pull_closed?: boolean;
  since?: string; at?: string; repair_text?: string; investigation?: string; status?: string; open?: boolean;
  failure?: string; not_published?: string; can_investigate?: boolean; tasks?: { repo: string; number: number }[];
  diagnosis?: { confidence?: string; cause?: string; fix_summary?: string; fix?: string; owner_action?: string; evidence?: { where: string; detail: string }[] };
}
export interface HealthData {
  feed_known: boolean; open?: HealthRow[]; waiting?: HealthRow[]; cases?: HealthRow[]; repaired?: HealthRow[];
  solved_alone_30d?: number | null; solved_since?: string; investigator?: { available?: boolean; used_today?: number; per_day?: number; reason?: string };
}
export const state: {
  health: { data: HealthData | null; loading: boolean; error: string | null; pending: string | null };
  auth: 'checking' | 'unauthenticated' | 'authenticated';
  theme: 'light' | 'dark';
  route: { view: View; repo: string | null; number: number | null; section?: TaskSection | null };
  sseStatus: SseStatus;
  board: { data: BoardData | null; loading: boolean; error: string | null };
  metrics: { loading: boolean; error: string | null; data: MetricsData | null; days: number; repo: string; appliedFilter?: { days: number; repo: string } };
  projects: { data: ProjectData | null; loading: boolean; error: string | null };
  availableProjects: { data: AvailableProjectsData | null; loading: boolean; error: string | null; refreshing: boolean };
  preparations: { data: PreparationsData | null; loading: boolean; error: string | null };
  /** Percentage of tasks merged without a correction of the owner. null without data. */
  autonomy: number | null;
  detail: { data: TaskDetail | null; loading: boolean; error: string | null; key: string | null };
  /** What is open on the page of the current task. It is new for each task. */
  detailUi: {
    selectedPart: string | null;
    selectedRun: string | null;
    dialog: TaskDialog | null;
    expandedRuns: Set<string>;
    expandedSteps: Set<string>;
    autoOpenedRuns?: Set<string>;
    diagnosticsOpen: Set<string>;
    runFilters: Record<string, 'all' | 'problems' | undefined>;
    /** Answers of the owner to a blocked run, by `${itemKey}:${runId}`. */
    answers?: Record<string, string>;
    messageDraft: {
      to: string;
      mode: 'guide' | 'pause' | 'adjust';
      text: string;
      changesScope: boolean;
      sending: boolean;
      error: string | null;
      pendingId: string | null;
      pendingSignature?: string | null;
      pendingPayload: { to: string; mode: string; text: string; changesScope: boolean } | null;
    };
  };
  runTraces: Record<string, { loading: boolean; error: string | null; data: Trace | null } | undefined>;
  clis: { data: ClisData | null; loading: boolean; error: string | null };
  agents: { data: { agents: AgentActivity[] } | null; loading: boolean; error: string | null };
  models: { data: ModelsData | null; loading: boolean; error: string | null; refreshing: boolean };
  archive: { data: { items: ArchivedItem[]; nextBefore: string } | null; loading: boolean; error: string | null };
  filters: Filters;
  /** The stage that the board shows. */
  boardStage: Stage;
  isDragging: boolean;
  /** A change that waits for the answer of the factory, by item key. */
  pendingItems: Record<string, { label: string } | undefined>;
};

export interface MetricsGroup { runs?: number | null; failed?: number | null; hours?: number | null; total?: number | null; cached_pct?: number | null; cli?: string; model?: string; provider?: string; role?: string }
export interface MetricsData {
  operations?: { done?: number | null; without_owner_fix_pct?: number | null; without_owner_fix_sample?: number | null; first_pass_checks_pct?: number | null; first_pass_checks_sample?: number | null; median_lead_time_hours?: number | null; median_owner_wait_hours?: number | null; lead_time_sample?: number | null; owner_interventions?: number | null; provider_switches?: number | null; deploys_failed?: number | null; stage_hours?: Record<string, number | null> };
  usage?: MetricsGroup & { agent_hours?: number | null; failed_runs?: number | null; by_agent?: MetricsGroup[]; by_role?: MetricsGroup[]; daily?: { date: string; runs?: number | null; tokens?: number | null }[]; daily_limits?: { runs?: number | null; tokens?: number | null } };
  tasks?: { repo: string; number: number; title: string; stage: string; lead_time_hours?: number | null; agent_hours?: number | null; owner_wait_hours?: number | null; tokens?: { total?: number | null }; corrections?: { total?: number | null }; breakdown?: Record<string, number | null> | null }[];
  nodes?: { name?: string; up?: boolean | null; cpu_pct?: number | null; mem_pct?: number | null; disk_pct?: number | null; last_backup_at?: string | null; last_restore_test_at?: string | null }[];
}

export interface Filters {
  repo: string;
  type: string;
  priority: string;
}

export const actions: {
  loadMetrics(silent?: boolean): Promise<void>;
  setMetricsFilter(filter: { days?: number; repo?: string }): Promise<void>;
  loadHealth(silent?: boolean): Promise<void>;
  investigate(fingerprint: string): Promise<void>;
  loadProjects(silent?: boolean): Promise<void>;
  loadAvailableProjects(silent?: boolean): Promise<void>;
  refreshAvailableProjects(): Promise<void>;
  loadPreparations(silent?: boolean): Promise<void>;
  startPreparation(repo: string): Promise<Preparation>;
  retryPreparation(repo: string): Promise<Preparation>;
  previewPreparation(repo: string, choices: PrepareChoices): Promise<Preparation>;
  openPreparationPR(repo: string, diffHash: string): Promise<Preparation>;
  refreshPreparation(repo: string): Promise<Preparation>;
  connectPreparedProject(repo: string): Promise<Preparation>;
  cancelPreparation(repo: string): Promise<Preparation>;
  checkProject(repo: string, checks?: string[]): Promise<ReadinessReport>;
  createProjectLabels(repo: string, labels: string[]): Promise<{ readiness?: ReadinessReport; created?: string[]; failed?: string[] }>;
  connectProject(payload: ProjectOptions): Promise<unknown>;
  pauseProject(repo: string, activeRunAction: 'finish' | 'stop'): Promise<unknown>;
  resumeProject(repo: string): Promise<unknown>;
  disconnectProject(repo: string): Promise<unknown>;
  navigate(view: View): void;
  loadAgents(silent?: boolean): Promise<void>;
  loadModels(silent?: boolean): Promise<void>;
  loadCLIs(silent?: boolean): Promise<void>;
  refreshModelsCatalog(): Promise<void>;
  roleAgents(role: string): RoleAgentsView | null;
  saveRoleAgents(role: string, entries: RoleEntry[], version: number): Promise<ClisData>;
  resetRoleAgents(role: string, version: number): Promise<ClisData>;
  testRoleAgent(role: string, entry: RoleEntry): Promise<AgentTestResult>;
  testRoleModels(role: string, entries: ModelEntry[]): Promise<{ results?: AgentTestResult[]; all_ok?: boolean; tested_at?: string }>;
  saveRoleModels(role: string, entries: ModelEntry[], version: number): Promise<ModelsData>;
  resetRoleModels(role: string, version: number): Promise<ModelsData>;
  openFactory(): void;
  openCreateModal(): void;
  refreshAll(silent: boolean): Promise<void>;
  logout(): Promise<void>;
  openItem(repo: string, number: number, forceReload?: boolean): void;
  openTaskSection(section: TaskSection | null): void;
  openDialog(name: TaskDialog): void;
  closeDialog(): void;
  notifyUserAction(): void;
  selectPart(partId: string): void;
  toggleRun(item: TaskDetail, runId: string, forceOpen?: boolean): void;
  toggleStep(runId: string, seq: number): void;
  setRunFilter(runId: string, filter: 'all' | 'problems'): void;
  toggleDiagnostics(runId: string): void;
  openFailingStep(item: TaskDetail, runId: string): void;
  copyRunReport(item: TaskDetail, run: Run): Promise<void>;
  loadRunTrace(repo: string, number: number, runId: string, silent?: boolean): Promise<void>;
  sendMessage(item: TaskDetail, input?: { to?: string; mode?: string; text?: string; changesScope?: boolean }): Promise<void>;
  answerItem(item: TaskDetail, runId: string, answer: string): Promise<void>;
  stopItem(item: BoardItem): Promise<void>;
  closeItem(item: BoardItem, options?: { withoutStaging?: boolean }): Promise<void>;
  /** These answer null when the factory refused; the reason is in a toast. */
  returnItem(item: TaskDetail, input: { to: Stage; reason: string; keepCode: boolean }, onError?: (message: string) => void): Promise<unknown>;
  refineItem(item: TaskDetail, note?: string, onError?: (message: string) => void): Promise<unknown>;
  editItem(item: TaskDetail, input: { title?: string; description?: string; specification?: string; contentVersion?: string }, onError?: (message: string) => void): Promise<unknown>;
  archiveItem(item: TaskDetail, reason?: string, onError?: (message: string) => void): Promise<unknown>;
  unarchiveItem(item: ArchivedItem): Promise<unknown>;
  deleteItem(item: TaskDetail, confirm: string, onError?: (message: string) => void): Promise<unknown>;
  followUpItem(item: TaskDetail, input: { title: string; body: string; type: string; priority: string; sensitive: boolean }, onError?: (message: string) => void): Promise<unknown>;
  answerReadiness(item: TaskDetail, answers: { id: string; answer: string }[], onError?: (message: string) => void): Promise<unknown>;
  setDivision(item: TaskDetail, choice: { mode: DivisionMode; agents: AgentSpec[] }): Promise<unknown>;
  setPartAgent(item: TaskDetail, partId: string, agent: AgentSpec | null): Promise<unknown>;
  loadArchive(before?: string): Promise<void>;
  moveItem(item: BoardItem, stage: Stage, opts?: { contentVersion?: string; skipConfirm?: boolean; onError?: (message: string) => void }): Promise<boolean>;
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
export const AGENT_STATE_LABELS: Record<string, string>;
export const AWAITING_OWNER_MERGE_CHIP: string;

export const api: {
  login(password: string): Promise<unknown>;
  createItem(payload: { repo: string; title: string; body: string; type: string; priority: string }): Promise<{ number: number }>;
};

export class ApiError extends Error {
  status: number;
  data?: { readiness?: ReadinessReport; [key: string]: unknown } | null;
}

export const iconPaths: Record<string, string[]>;

export const EVENT_KIND_LABELS: Record<string, string>;
export const NO_DATA: string;
export const FAILURE_KIND_LABELS: Record<string, string>;
export const PROJECT_PAUSED_MESSAGE: string;
export const PROJECT_PAUSED_RESUME_NOTE: string;
export const REVIEW_DECISION_LABELS: Record<string, string>;
export const RUN_STATE_LABELS: Record<string, string>;
export const STAGING_UNCONFIGURED_MESSAGE: string;
export const STEP_KIND_LABELS: Record<string, string>;
export const STEP_STATUS_LABELS: Record<string, string>;

export interface TraceSummary {
  available: boolean;
  stepCount: number;
  commands: number;
  failedCommands: number;
  switches: number;
  errors: number;
  inputTokens: number | null;
  outputTokens: number | null;
  totalTokens: number | null;
  currentStep: TraceStep | null;
  activeProvider: string | null;
  activeModel: string | null;
}

/** "Codex · openai / gpt-6.2-sol" of a run. */
export function agentText(run: Run, provider?: string | null, model?: string | null): string;
export function awaitingOwnerMergeMessage(item: BoardItem): string;
export function canFinishWithoutStaging(item: BoardItem, projects?: Project[]): boolean;
export function closureOutcomeLabel(item: TaskDetail): string;
export function eventText(event: { kind: string; text: string }): string;
export function explainFailure(input: { item?: TaskDetail; run: Run | null; trace?: Trace | null }): { id: string; what: string; why: string; next: string; known: boolean };
export function findFailingPhaseLabel(trace?: Trace | null): string | null;
export function findFailingStep(trace?: Trace | null): TraceStep | null;
export function formatCorrections(value: TaskMetrics['corrections']): string;
export function formatDateTime(value: string | null | undefined): string;
export function formatDurationMs(ms: number | null | undefined): string;
export function formatInputTokensLine(run: Run, totalInput: number | null | undefined): string;
export function formatInt(value: number | null | undefined): string;
export function formatNullable(value: unknown, formatter?: (val: unknown) => string): string;
export function formatPercent(value: number | null | undefined): string;
export function formatReviewFindings(review: Run['review']): string | null;
export function formatSpan(hours: number | null | undefined): string;
export function formatTimeSec(value: string | null | undefined): string;
export function formatTokens(value: number | null | undefined): string;
export function historicalRunNotice(item: BoardItem, run: Run): string | null;
export function isHistoricalFailedRun(item: BoardItem, run: Run | null): boolean;
export function isProblemStep(step: TraceStep | null | undefined): boolean;
export function isProjectPaused(item: BoardItem, projects?: Project[]): boolean;
export function isRunActive(run: Run | null | undefined, trace?: Trace | null): boolean;
export function isStagingUnconfigured(item: BoardItem, projects?: Project[]): boolean;
export function problemMeta(item: TaskDetail, run?: Run | null): { type: string; typeLabel: string; reason: string; actor: string; ownerAction: string; needsOwner: boolean } | null;
export function roleLabel(role: string | undefined): string;
export function runAgentNotes(run: Run): string[];
export function runCurrentActivity(run: Run, trace?: Trace | null): string;
export function sanitizeText(text: string): string;
export function shortenRunSummary(raw: string | null | undefined, maxLen?: number): { text: string; full: string; truncated: boolean };
export function summarizeTrace(trace: Trace | null | undefined, run?: Run | null): TraceSummary;
export function renderSafeMarkdown(text: string): Node;
export function traceKey(repo: string, number: number, runId: string): string;
export function formatTime(value: string | undefined): string;
export function isAwaitingOwnerMerge(item: BoardItem): boolean;
export function isClosed(item: BoardItem): boolean;
export function isRemoved(item: BoardItem): boolean;
export function hasClaimConflict(item: BoardItem): boolean;
export function workStatusMeta(item: BoardItem, projects?: Project[]): WorkStatus;
export function shortReason(item: BoardItem, max?: number): string;
export function typeLabel(type: string): string;
export function priorityLabel(priority: string): string;
export function stageLabel(stage: string): string;
export function sanitizeSingleLine(text: string, max?: number): string;
export function safeHttpsUrl(url: unknown): string | null;
export function formatDurationBetween(startIso: string, endIso?: string | null, nowMs?: number): string;
export function itemKey(repo: string, number: number): string;
export function notifyMeta(notifications: unknown): { label: string; dot: string; title: string };
export function toggleTheme(): void;
export function boot(): Promise<void>;
export function signedIn(): Promise<void>;
export function attachView(view: { root: HTMLElement; commit: () => void }): void;
export function subscribeStatus(listener: () => void): () => void;

export const CHECK_LABELS: Record<string, string>;
export const REVIEW_LABELS: Record<string, string>;
export function syncLivePolling(): void;

export function copyPlainText(text: string): Promise<boolean>;
export function showToast(message: string, tone?: 'info' | 'good' | 'warn' | 'error'): void;
export function announce(message: string): void;
export function handleAuthError(error: unknown): boolean;
