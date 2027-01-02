// What the React shell uses of the DOM app. It is deleted together with the bridge.

export {
  AWAITING_OWNER_MERGE_CHIP,
  EVENT_KIND_LABELS,
  PROJECT_PAUSED_MESSAGE,
  PROJECT_PAUSED_RESUME_NOTE,
  STAGING_UNCONFIGURED_MESSAGE,
  CLI_LABELS,
  CHECK_LABELS,
  OWNER_ACTION_LABELS,
  PRIORITIES,
  REVIEW_LABELS,
  STAGES,
  STEP_KIND_LABELS,
  TYPES,
  agentText,
  awaitingOwnerMergeMessage,
  canFinishWithoutStaging,
  closureOutcomeLabel,
  eventText,
  explainFailure,
  formatCorrections,
  formatDateTime,
  formatDurationBetween,
  formatDurationMs,
  formatInt,
  formatPercent,
  formatSpan,
  formatTokens,
  historicalRunNotice,
  isHistoricalFailedRun,
  isProjectPaused,
  isRunActive,
  isStagingUnconfigured,
  problemMeta,
  roleLabel,
  runCurrentActivity,
  sanitizeText,
  shortenRunSummary,
  summarizeTrace,
  formatTime,
  isAwaitingOwnerMerge,
  isClosed,
  isRemoved,
  notifyMeta,
  priorityLabel,
  safeHttpsUrl,
  sanitizeSingleLine,
  shortReason,
  stageLabel,
  typeLabel,
  workStatusMeta,
} from '../format.js';
export { PATHS as iconPaths } from '../icons.js';
export { itemKey, state, toggleTheme, traceKey } from '../state.js';
export { hasClaimConflict } from '../ui.js';
export { renderSafeMarkdown } from '../markdown.js';
export { api, ApiError } from '../api.js';
export { actions } from './actions/index.js';
export { boot, signedIn } from './controller.js';
export { renderLegacyView } from './legacy-view.js';
export { attachView } from './render.js';
export { agentLabel, layoutPlanParts, orderPlanParts, partWaitLines } from '../views/orchestration.js';
export { syncLivePolling } from './polling.js';
export { subscribeStatus } from './status.js';
