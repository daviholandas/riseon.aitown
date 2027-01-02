// Lightweight client state store for the Factory dashboard.

const THEME_STORAGE_KEY = 'factory_dashboard_theme';

function initialTheme() {
  try {
    const saved = localStorage.getItem(THEME_STORAGE_KEY);
    if (saved === 'light' || saved === 'dark') return saved;
  } catch {
    // ignore storage access issues
  }
  return 'dark';
}

export const state = {
  auth: 'checking', // checking | unauthenticated | authenticated
  theme: initialTheme(),
  route: { view: 'overview', repo: null, number: null },
  sseStatus: 'offline', // offline | connecting | live | reconnecting

  board: { loading: true, error: null, data: null },
  projects: { loading: true, error: null, data: null },
  availableProjects: { loading: false, error: null, data: null, refreshing: false },
  preparations: { loading: false, error: null, data: null },
  agents: { loading: true, error: null, data: null },
  models: { loading: true, error: null, data: null, refreshing: false },
  clis: { loading: true, error: null, data: null },
  metrics: { loading: true, error: null, data: null, days: 30, repo: '' },
  autonomy: null, // of the last 30 days in all projects, for Home
  health: { loading: true, error: null, data: null, pending: null },
  detail: { loading: false, error: null, data: null, key: null },
  runTraces: {}, // `${repo}#${number}:${runId}` -> { loading, error, data }
  detailUi: createDetailUiState(),

  filters: {
    repo: 'all',
    type: 'all',
    priority: 'all',
  },
  archive: { loading: false, error: null, data: null }, // tasks out of the board
  boardStage: 'in-progress', // the stage that the board shows
  isDragging: false,
  pendingItems: {}, // `${repo}#${number}` -> { action, label, toStage? }
};

export function createDetailUiState() {
  return {
    itemKey: null,
    expandedRuns: new Set(),
    expandedSteps: new Set(),
    runFilters: {}, // runId -> 'all' | 'problems'
    autoOpenedRuns: new Set(),
    autoOpenedSteps: new Set(),
    diagnosticsOpen: new Set(),
    scrollToStep: null, // { runId, seq }
    lastAnnounced: {},
    selectedPart: null,
    selectedRun: null,
    dialog: null, // the open form of the task: move | edit | archive | delete | follow_up | approve
    messageDraft: createMessageDraft(),
  };
}

export function createMessageDraft() {
  return {
    to: '',
    mode: 'guide',
    text: '',
    changesScope: false,
    sending: false,
    error: null,
    pendingId: null,
    pendingSignature: null,
    pendingPayload: null,
  };
}

export function resetDetailUi(itemKey = null) {
  state.detailUi = createDetailUiState();
  state.detailUi.itemKey = itemKey;
}

export function itemKey(repo, number) {
  return `${repo}#${number}`;
}

export function traceKey(repo, number, runId) {
  return `${repo}#${number}:${runId}`;
}

export function clearSessionData() {
  state.board = { loading: false, error: null, data: null };
  state.projects = { loading: false, error: null, data: null };
  state.availableProjects = { loading: false, error: null, data: null, refreshing: false };
  state.preparations = { loading: false, error: null, data: null };
  state.agents = { loading: false, error: null, data: null };
  state.models = { loading: false, error: null, data: null, refreshing: false };
  state.clis = { loading: true, error: null, data: null };
  state.metrics = { loading: false, error: null, data: null, days: 30, repo: '' };
  state.health = { loading: false, error: null, data: null, pending: null };
  state.detail = { loading: false, error: null, data: null, key: null };
  state.archive = { loading: false, error: null, data: null };
  state.runTraces = {};
  state.detailUi = createDetailUiState();
  state.isDragging = false;
  state.autonomy = null;
  state.pendingItems = {};
}

const listeners = new Set();

export function subscribe(fn) {
  listeners.add(fn);
  return () => listeners.delete(fn);
}

export function notify(opts = null) {
  for (const fn of listeners) {
    fn(state, opts);
  }
}

export function applyTheme(theme) {
  state.theme = theme === 'light' ? 'light' : 'dark';
  document.documentElement.setAttribute('data-theme', state.theme);
  try {
    localStorage.setItem(THEME_STORAGE_KEY, state.theme);
  } catch {
    // ignore
  }
  notify({ userAction: true });
}

export function toggleTheme() {
  applyTheme(state.theme === 'dark' ? 'light' : 'dark');
}
