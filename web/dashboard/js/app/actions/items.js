// Changes of one item: move, retry, answer, close and stop.

import { ApiError, api } from '../../api.js';
import {
  PROJECT_PAUSED_RESUME_NOTE,
  isProjectPaused,
  moveConfirmationText,
  needsMoveConfirmation,
  stageLabel,
} from '../../format.js';
import { renderSafeMarkdown } from '../../markdown.js';
import { itemKey, notify, state } from '../../state.js';
import { closeTaskDialog, confirmDialog, el, showToast } from '../../ui.js';
import { loadDetail, refreshAll } from '../loaders.js';
import { applyItemUpdate, confirmingItems, isItemObject } from '../mutations.js';
import { handleAuthError } from '../session.js';

export const itemActions = {
  async moveItem(item, toStage, opts = {}) {
    const key = itemKey(item.repo, item.number);
    const { contentVersion, skipConfirm = false, onError } = opts;
    if (state.pendingItems[key] || confirmingItems.has(key)) return false;
    let approving = toStage === 'ready' && item.owner_action === 'approve_spec';
    if (!skipConfirm) {
      confirmingItems.add(key);
      try {
        if (approving && typeof item.body_markdown !== 'string') {
          item = await api.getItem(item.repo, item.number);
        }
        if (approving && (!item.content_version || typeof item.body_markdown !== 'string' ||
            item.owner_action !== 'approve_spec' || !item.allowed_moves?.includes('ready'))) {
          const msg = 'A aprovação mudou. Abra o item e leia a versão atual.';
          if (onError) onError(msg);
          showToast(msg, 'error');
          void refreshAll(true);
          return false;
        }
        if (needsMoveConfirmation(item, toStage)) {
          const paused = toStage === 'ready' && isProjectPaused(item, state.projects?.data?.projects);
          const baseBody = moveConfirmationText(item, toStage);
          const ok = await confirmDialog({
            title: approving ? 'Revisar e aprovar para Pronto' : `Mover para ${stageLabel(toStage)}`,
            body: paused ? `${baseBody} ${PROJECT_PAUSED_RESUME_NOTE}` : baseBody,
            preview: approving
              ? el('div', { class: 'modal-body markdown-body approval-preview', tabIndex: 0, 'aria-label': 'Texto para aprovação' },
                  el('h3', { text: item.title }), renderSafeMarkdown(item.body_markdown))
              : null,
            confirmLabel: approving ? 'Aprovar para Pronto' : `Mover para ${stageLabel(toStage)}`,
          });
          if (!ok) return false;
        }
      } catch (err) {
        if (handleAuthError(err)) return false;
        const msg = err instanceof ApiError ? err.message : 'Não foi possível mover o item.';
        if (onError) onError(msg);
        showToast(msg, 'error');
        return false;
      } finally {
        confirmingItems.delete(key);
      }
    }

    if (state.pendingItems[key]) return false;
    state.pendingItems[key] = { action: 'move', toStage, label: `Movendo para ${stageLabel(toStage)}…` };
    notify({ userAction: true });
    try {
      const updated = await api.moveItem(item.repo, item.number, {
        from: item.stage,
        to: toStage,
        contentVersion: approving ? (contentVersion ?? item.content_version) : undefined,
      });
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      const pausedToast = toStage === 'ready' && isProjectPaused(item, state.projects?.data?.projects);
      showToast(
        pausedToast
          ? `Item #${item.number} movido para ${stageLabel(toStage)}. ${PROJECT_PAUSED_RESUME_NOTE}`
          : `Item #${item.number} movido para ${stageLabel(toStage)}.`,
        'good',
      );
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
      return true;
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return false;
      const msg = err instanceof ApiError ? err.message : 'Não foi possível mover o item.';
      if (onError) onError(msg);
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
        showToast(msg, 'error');
        notify({ userAction: true });
        return false;
      }
      showToast(msg, 'error');
      notify({ userAction: true });
      return false;
    }
  },

  async retryItem(item) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let ok = false;
    const paused = isProjectPaused(item, state.projects?.data?.projects);
    try {
      ok = await confirmDialog({
        title: 'Tentar execução novamente',
        body: [
          item.run?.blocked_reason
            ? `O agente pediu uma decisão. Sem responder, a execução pode parar pelo mesmo motivo. Reexecutar "${item.title}" consome cota de modelo.`
            : `Reexecutar o agente para "${item.title}" consome cota de modelo.`,
          paused ? PROJECT_PAUSED_RESUME_NOTE : '',
          'Deseja confirmar?',
        ].filter(Boolean).join(' '),
        confirmLabel: 'Confirmar nova tentativa',
      });
    } finally {
      confirmingItems.delete(key);
    }
    if (!ok || state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'retry', label: 'Solicitando nova tentativa…' };
    notify({ userAction: true });
    try {
      const updated = await api.retryItem(item.repo, item.number);
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast(
        paused
          ? `Nova tentativa registrada para #${item.number}. ${PROJECT_PAUSED_RESUME_NOTE}`
          : `Nova tentativa solicitada para #${item.number}.`,
        'good',
      );
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Falha ao solicitar nova tentativa.', 'error');
      notify({ userAction: true });
    }
  },
  async answerItem(item, runId, answer) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'answer', label: 'Enviando resposta…' };
    notify({ userAction: true });
    try {
      const updated = await api.answerItem(item.repo, item.number, runId, answer);
      delete state.pendingItems[key];
      if (state.detailUi?.answers) delete state.detailUi.answers[`${key}:${runId}`];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast('Resposta enviada.', 'good');
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) void loadDetail(item.repo, item.number, true);
      if (state.sseStatus !== 'live') void refreshAll(true);
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Não foi possível enviar a resposta.', 'error');
      notify({ userAction: true });
    }
  },

  async acceptHistory(item) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let ok = false;
    try {
      ok = await confirmDialog({
        title: 'Aceitar o histórico de labels',
        body: `O despachante não conseguiu determinar quem aplicou ou removeu cada label de "${item.title}". Ao aceitar, você confirma que o histórico atual de labels desta issue está correto e que ela pode voltar a ser executada. Nenhuma outra decisão é tomada aqui.`,
        confirmLabel: 'Aceitar histórico',
      });
    } finally {
      confirmingItems.delete(key);
    }
    if (!ok || state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'accept_history', label: 'Aceitando histórico…' };
    notify({ userAction: true });
    try {
      const updated = await api.retryItem(item.repo, item.number, { acceptHistory: true });
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast(`Histórico de labels aceito para #${item.number}.`, 'good');
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Não foi possível aceitar o histórico.', 'error');
      notify({ userAction: true });
    }
  },

  async closeItem(item, { withoutStaging = false } = {}) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let choice = null;
    try {
      choice = await closeTaskDialog({ item, withoutStaging });
    } finally {
      confirmingItems.delete(key);
    }
    if (!choice || state.pendingItems[key]) return;
    state.pendingItems[key] = {
      action: 'close',
      label: choice.withoutStaging ? 'Concluindo sem homologação…' : 'Encerrando task…',
    };
    notify({ userAction: true });
    try {
      const updated = await api.closeItem(item.repo, item.number, choice);
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast(
        choice.outcome === 'cancelled'
          ? `Task #${item.number} cancelada.`
          : choice.withoutStaging
            ? `Task #${item.number} concluída sem homologação.`
            : `Task #${item.number} concluída.`,
        'good',
      );
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Não foi possível encerrar a task.', 'error');
      notify({ userAction: true });
    }
  },

  async stopItem(item) {
    const key = itemKey(item.repo, item.number);
    if (state.pendingItems[key] || confirmingItems.has(key)) return;
    confirmingItems.add(key);
    let ok = false;
    try {
      ok = await confirmDialog({
        title: 'Parar execução em curso',
        body: `Interromper a execução atual de "${item.title}"? O progresso não salvo do agente será descartado.`,
        confirmLabel: 'Parar execução',
        danger: true,
      });
    } finally {
      confirmingItems.delete(key);
    }
    if (!ok || state.pendingItems[key]) return;
    state.pendingItems[key] = { action: 'stop', label: 'Parando execução…' };
    notify({ userAction: true });
    try {
      const updated = await api.stopItem(item.repo, item.number);
      delete state.pendingItems[key];
      if (isItemObject(updated)) applyItemUpdate(updated);
      showToast(`Parada solicitada para #${item.number}.`, 'warn');
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') {
        void refreshAll(true);
      }
    } catch (err) {
      delete state.pendingItems[key];
      if (handleAuthError(err)) return;
      if (err instanceof ApiError && err.status === 409) {
        if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
        else void refreshAll(true);
      }
      showToast(err instanceof ApiError ? err.message : 'Falha ao interromper execução.', 'error');
      notify({ userAction: true });
    }
  },
};
