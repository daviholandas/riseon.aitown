// The item page: parts, runs and their steps.

import { buildRunReportText, findFailingStep, isRunActive } from '../../format.js';
import { notify, state, traceKey } from '../../state.js';
import { copyPlainText } from '../clipboard.js';
import { announce, showToast } from '../notices.js';
import { ensureLiveElapsedTicker, findRunById, stopLivePoll, syncLivePolling } from '../polling.js';
import { loadRunTrace } from '../trace.js';

export const detailActions = {
  selectPart(partId) {
    if (!partId) return;
    if (state.detailUi.selectedPart === partId) return;
    state.detailUi.selectedPart = partId;
    notify({ userAction: true });
  },

  toggleRun(item, runId, forceOpen) {
    if (!item || !runId) return;
    const key = traceKey(item.repo, item.number, runId);
    const currentlyOpen = state.detailUi.expandedRuns.has(runId);
    const nextOpen = typeof forceOpen === 'boolean' ? forceOpen : !currentlyOpen;
    if (nextOpen === currentlyOpen) return;
    if (!nextOpen) {
      state.detailUi.expandedRuns.delete(runId);
      stopLivePoll(key);
      ensureLiveElapsedTicker();
    } else {
      state.detailUi.expandedRuns.add(runId);
      const existing = state.runTraces[key];
      if (!existing || existing.error || !existing.data || isRunActive(findRunById(item, runId), existing.data)) {
        loadRunTrace(item.repo, item.number, runId, false);
      }
      syncLivePolling();
    }
    notify({ userAction: true });
  },

  toggleStep(runId, seq) {
    const sk = `${runId}:${seq}`;
    if (state.detailUi.expandedSteps.has(sk)) {
      state.detailUi.expandedSteps.delete(sk);
    } else {
      state.detailUi.expandedSteps.add(sk);
    }
    notify({ userAction: true });
  },

  setRunFilter(runId, filter) {
    state.detailUi.runFilters[runId] = filter === 'problems' ? 'problems' : 'all';
    const item = state.detail.data;
    const entry = item ? state.runTraces[traceKey(item.repo, item.number, runId)] : null;
    const steps = entry?.data && Array.isArray(entry.data.steps) ? entry.data.steps : [];
    const count =
      filter === 'problems'
        ? steps.filter((s) => s.status === 'failed' || s.kind === 'error' || s.kind === 'provider_switch').length
        : steps.length;
    announce(
      filter === 'problems'
        ? `Mostrando só problemas: ${count} ${count === 1 ? 'passo' : 'passos'}.`
        : `Mostrando todos os passos: ${count}.`,
    );
    notify({ userAction: true });
  },

  toggleDiagnostics(runId) {
    if (state.detailUi.diagnosticsOpen.has(runId)) {
      state.detailUi.diagnosticsOpen.delete(runId);
    } else {
      state.detailUi.diagnosticsOpen.add(runId);
    }
    notify({ userAction: true });
  },

  openFailingStep(item, runId) {
    if (!item || !runId) return;
    const key = traceKey(item.repo, item.number, runId);
    state.detailUi.expandedRuns.add(runId);
    state.detailUi.runFilters[runId] = 'all';
    const entry = state.runTraces[key];
    if (entry && entry.data && entry.data.available) {
      const failing = findFailingStep(entry.data);
      if (failing) {
        state.detailUi.expandedSteps.add(`${runId}:${failing.seq}`);
        state.detailUi.scrollToStep = { runId, seq: failing.seq };
      } else {
        state.detailUi.scrollToStep = { runId, seq: -1 };
      }
      notify({ userAction: true });
      syncLivePolling();
    } else {
      state.detailUi.scrollToStep = { runId, seq: null };
      loadRunTrace(item.repo, item.number, runId, false);
      notify({ userAction: true });
    }
  },

  async copyRunReport(item, run) {
    if (!item || !run) return;
    const key = traceKey(item.repo, item.number, run.id);
    const trace = state.runTraces[key]?.data || null;
    const report = buildRunReportText({ item, run, trace });
    const ok = await copyPlainText(report);
    if (ok) {
      showToast('Relatório copiado para a área de transferência.', 'good');
      announce('Relatório copiado.');
    } else {
      showToast('Não foi possível copiar o relatório.', 'error');
      announce('Não foi possível copiar o relatório.');
    }
  },

  loadRunTrace,
};
