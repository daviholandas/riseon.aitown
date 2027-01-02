// What the React shell uses of the DOM app. It is deleted together with the bridge.

export {
  AWAITING_OWNER_MERGE_CHIP,
  EVENT_KIND_LABELS,
  FAILURE_KIND_LABELS,
  PROJECT_PAUSED_MESSAGE,
  PROJECT_PAUSED_RESUME_NOTE,
  STAGING_UNCONFIGURED_MESSAGE,
  CLI_LABELS,
  AGENT_STATE_LABELS,
  CHECK_LABELS,
  REVIEW_LABELS,
  NO_DATA,
  OWNER_ACTION_LABELS,
  PRIORITIES,
  REVIEW_DECISION_LABELS,
  RUN_STATE_LABELS,
  STAGES,
  STEP_KIND_LABELS,
  STEP_STATUS_LABELS,
  TYPES,
  agentText,
  awaitingOwnerMergeMessage,
  canFinishWithoutStaging,
  closureOutcomeLabel,
  eventText,
  explainFailure,
  findFailingPhaseLabel,
  findFailingStep,
  formatCorrections,
  formatDateTime,
  formatDurationBetween,
  formatDurationMs,
  formatInputTokensLine,
  formatInt,
  formatNullable,
  formatPercent,
  formatReviewFindings,
  formatSpan,
  formatTimeSec,
  formatTokens,
  historicalRunNotice,
  isHistoricalFailedRun,
  isProblemStep,
  isProjectPaused,
  isRunActive,
  isStagingUnconfigured,
  problemMeta,
  roleLabel,
  runAgentNotes,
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
export { hasClaimConflict, copyPlainText, showToast, announce } from '../ui.js';
export { renderSafeMarkdown } from '../markdown.js';
export { api, ApiError } from '../api.js';
export { actions } from './actions/index.js';
export { boot, signedIn } from './controller.js';
export { renderLegacyView } from './legacy-view.js';
export { attachView } from './render.js';
export { subscribeStatus } from './status.js';

export { syncLivePolling } from './polling.js';

export { handleAuthError } from './session.js';
