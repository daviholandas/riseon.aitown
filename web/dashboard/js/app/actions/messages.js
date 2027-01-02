// Messages of the owner to the agents.

import { ApiError, api } from '../../api.js';
import { createMessageDraft, itemKey, notify, state } from '../../state.js';
import { announce, showToast } from '../notices.js';
import { loadDetail, refreshAll } from '../loaders.js';
import { applyItemUpdate, isItemObject, updateDetailMessages } from '../mutations.js';
import { handleAuthError } from '../session.js';

function newMessageId() {
  if (typeof crypto !== 'undefined' && typeof crypto.randomUUID === 'function') {
    try {
      return crypto.randomUUID();
    } catch {
      // fall through to the local id
    }
  }
  return `msg-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
}

function messageListFromResponse(res) {
  if (!res || typeof res !== 'object') return null;
  if (Array.isArray(res.messages)) return res.messages;
  if (res.item && typeof res.item === 'object' && Array.isArray(res.item.messages)) return res.item.messages;
  return null;
}

function messageFromResponse(res) {
  if (!res || typeof res !== 'object' || Array.isArray(res)) return null;
  if (res.message && typeof res.message === 'object' && typeof res.message.id === 'string') return res.message;
  if (typeof res.id === 'string' && typeof res.to === 'string' && typeof res.text === 'string') return res;
  return null;
}

export const messageActions = {
  async sendMessage(item, input = {}) {
    if (!item || !item.repo || item.number == null) return;
    if (!state.detailUi.messageDraft) state.detailUi.messageDraft = createMessageDraft();
    const draft = state.detailUi.messageDraft;
    if (draft.sending) return;
    const key = itemKey(item.repo, item.number);
    const to = String(input.to ?? draft.to ?? '').trim();
    const mode = String(input.mode ?? draft.mode ?? 'guide').trim() || 'guide';
    const text = String(input.text ?? draft.text ?? '');
    const changesScope = Boolean(input.changesScope ?? draft.changesScope);
    const trimmed = text.trim();
    if (!to) {
      draft.error = 'Escolha quem recebe a mensagem.';
      notify({ userAction: true });
      return;
    }
    if (!trimmed) {
      draft.error = 'Escreva a mensagem antes de enviar.';
      notify({ userAction: true });
      return;
    }
    if (trimmed.length > 4000) {
      draft.error = 'A mensagem pode ter até 4000 caracteres.';
      notify({ userAction: true });
      return;
    }
    const signature = JSON.stringify([to, mode, trimmed, changesScope]);
    const id = draft.pendingId && draft.pendingSignature === signature ? draft.pendingId : newMessageId();
    const payload = { id, to, mode, text: trimmed, changes_scope: changesScope };
    draft.sending = true;
    draft.error = null;
    notify({ userAction: true });
    try {
      const res = await api.sendMessage(item.repo, item.number, payload);
      draft.sending = false;
      draft.error = null;
      draft.pendingId = null;
      draft.pendingSignature = null;
      draft.pendingPayload = null;
      const draftStillSame = JSON.stringify([draft.to, draft.mode, String(draft.text || '').trim(), Boolean(draft.changesScope)]) === signature;
      if (draftStillSame) {
        draft.text = '';
        draft.changesScope = false;
      }
      let applied = false;
      if (isItemObject(res)) {
        applyItemUpdate(res);
        applied = true;
      }
      const list = messageListFromResponse(res);
      if (list) {
        updateDetailMessages(key, () => list.slice());
        applied = true;
      } else {
        const sent = messageFromResponse(res);
        if (sent) {
          updateDetailMessages(key, (cur) => {
            if (cur.some((m) => m && m.id === sent.id)) return cur.map((m) => (m && m.id === sent.id ? sent : m));
            return cur.concat(sent);
          });
          applied = true;
        }
      }
      if (!applied) {
        try {
          const data = await api.getMessages(item.repo, item.number);
          const fetched = Array.isArray(data) ? data : messageListFromResponse(data);
          if (fetched) updateDetailMessages(key, () => fetched.slice());
        } catch (err) {
          if (handleAuthError(err)) return;
        }
      }
      showToast(
        changesScope
          ? 'Mensagem enviada. O item volta para Refinamento e precisa de uma nova aprovação.'
          : 'Mensagem enviada.',
        'good',
      );
      announce('Mensagem enviada.');
      notify({ userAction: true });
      if (state.route.view === 'detail' && state.detail.key === key) {
        void loadDetail(item.repo, item.number, true);
      }
      if (state.sseStatus !== 'live') void refreshAll(true);
    } catch (err) {
      draft.sending = false;
      if (handleAuthError(err)) return;
      draft.pendingId = id;
      draft.pendingSignature = signature;
      draft.pendingPayload = { to: payload.to, mode: payload.mode, text: payload.text, changesScope: payload.changes_scope };
      draft.error = err instanceof ApiError ? err.message : 'Não foi possível enviar a mensagem.';
      showToast(draft.error, 'error');
      announce('Não foi possível enviar a mensagem. Tente novamente.');
      notify({ userAction: true });
    }
  },
};
