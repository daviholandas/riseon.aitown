// History of one run.

import { ApiError, api } from '../api.js';
import { findFailingStep, sanitizeSingleLine } from '../format.js';
import { notify, state, traceKey } from '../state.js';
import { announce } from './notices.js';
import { loadBoard, loadDetail, reqSeq } from './loaders.js';
import { isNearBottom, syncLivePolling } from './polling.js';
import { handleAuthError } from './session.js';
import { requestAutoScroll } from './snapshot.js';

function announceTraceChanges(runId, prevData, nextData) {
  if (!nextData) return;
  const last = state.detailUi.lastAnnounced[runId] || {};
  const prevSteps = prevData && Array.isArray(prevData.steps) ? prevData.steps : [];
  const nextSteps = Array.isArray(nextData.steps) ? nextData.steps : [];
  const lastStep = nextSteps.length > 0 ? nextSteps[nextSteps.length - 1] : null;

  if (prevData && prevData.live === true && nextData.live === false) {
    const runState = nextData.run && nextData.run.state;
    const msg =
      runState === 'failed'
        ? 'Execução terminou com falha.'
        : runState === 'stopped'
          ? 'Execução interrompida.'
          : 'Execução concluída.';
    announce(msg);
    state.detailUi.lastAnnounced[runId] = { live: false, seq: lastStep?.seq || 0 };
    return;
  }

  if (lastStep && lastStep.seq !== last.seq) {
    const shouldAnnounce =
      lastStep.kind === 'provider_switch' ||
      lastStep.kind === 'error' ||
      lastStep.status === 'failed' ||
      (lastStep.kind === 'phase' && prevData && nextSteps.length > prevSteps.length);
    if (shouldAnnounce) {
      announce(sanitizeSingleLine(lastStep.title || 'Execução atualizada.'));
    }
    state.detailUi.lastAnnounced[runId] = { live: Boolean(nextData.live), seq: lastStep.seq };
  }
}

export async function loadRunTrace(repo, number, runId, silent = false) {
  const key = traceKey(repo, number, runId);
  const seq = (reqSeq.traces[key] || 0) + 1;
  reqSeq.traces[key] = seq;

  const existing = state.runTraces[key];
  const prevData = existing ? existing.data : null;
  const prevStepCount = prevData && Array.isArray(prevData.steps) ? prevData.steps.length : 0;
  const wasAtBottom = silent && isNearBottom();

  if (!silent || !existing) {
    state.runTraces[key] = {
      loading: true,
      error: null,
      data: prevData,
    };
    notify();
  }

  try {
    const data = await api.getRunTrace(repo, number, runId);
    if (reqSeq.traces[key] !== seq) return;
    if (state.detail.key !== `${repo}#${number}`) return;

    state.runTraces[key] = { loading: false, error: null, data };

    // Sync updated run metadata (state, tokens, problems, retry_at, error) into item detail if live run changed.
    if (data && data.run && state.detail.data && state.detail.data.repo === repo && state.detail.data.number === number) {
      const item = state.detail.data;
      if (item.run && item.run.id === runId) {
        item.run = { ...item.run, ...data.run };
      }
      if (Array.isArray(item.runs)) {
        const idx = item.runs.findIndex((r) => r.id === runId);
        if (idx >= 0) item.runs[idx] = { ...item.runs[idx], ...data.run };
      }
      const parts = item.plan && Array.isArray(item.plan.parts) ? item.plan.parts : [];
      for (const part of parts) {
        if (!part || !Array.isArray(part.runs)) continue;
        const idx = part.runs.findIndex((r) => r && r.id === runId);
        if (idx >= 0) part.runs[idx] = { ...part.runs[idx], ...data.run };
      }
    }

    // Auto-open failing step once per run trace load.
    if (data && data.available && !state.detailUi.autoOpenedSteps.has(key)) {
      const failing = findFailingStep(data);
      if (failing) {
        state.detailUi.expandedSteps.add(`${runId}:${failing.seq}`);
        state.detailUi.autoOpenedSteps.add(key);
      }
    }

    // If user clicked "Abrir passo que falhou" before trace finished loading, focus it now.
    if (state.detailUi.scrollToStep && state.detailUi.scrollToStep.runId === runId && state.detailUi.scrollToStep.seq === null) {
      const failing = findFailingStep(data);
      if (failing) {
        state.detailUi.expandedSteps.add(`${runId}:${failing.seq}`);
        state.detailUi.scrollToStep = { runId, seq: failing.seq };
      } else {
        state.detailUi.scrollToStep = null;
      }
    }

    const nextStepCount = data && Array.isArray(data.steps) ? data.steps.length : 0;
    if (silent && wasAtBottom && nextStepCount > prevStepCount && data && data.live) {
      requestAutoScroll(runId);
    }

    announceTraceChanges(runId, prevData, data);

    // Refresh board/detail once when a live run finishes so badges and problem panel reflect final state.
    if (prevData && prevData.live === true && data && data.live === false) {
      loadDetail(repo, number, true);
      loadBoard(true);
    }
  } catch (err) {
    if (reqSeq.traces[key] !== seq) return;
    if (handleAuthError(err)) return;
    state.runTraces[key] = {
      loading: false,
      error: err instanceof ApiError ? err.message : 'Erro ao carregar histórico da execução.',
      data: prevData,
    };
    if (!silent) {
      announce('Falha ao carregar histórico da execução.');
    }
  } finally {
    if (reqSeq.traces[key] === seq) {
      notify();
      syncLivePolling();
    }
  }
}
