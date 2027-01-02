// What the owner does with a task besides moving it forward: send back, refine, edit, archive, delete, continue it,
// answer the questions of the readiness check and choose how it is divided.

import { ApiError, api } from '../../api.js';
import { stageLabel } from '../../format.js';
import { itemKey, notify, state } from '../../state.js';
import { showToast } from '../notices.js';
import { loadArchive, loadDetail, refreshAll } from '../loaders.js';
import { applyItemUpdate, isItemObject } from '../mutations.js';
import { handleAuthError } from '../session.js';
import { navigationActions } from './navigation.js';

// change runs one write on a task. It returns the answer, or null when it failed; the error is in a toast and the form
// stays open with what the owner wrote.
async function change(item, label, call, done, onError) {
  const key = itemKey(item.repo, item.number);
  if (state.pendingItems[key]) return null;
  state.pendingItems[key] = { action: 'lifecycle', label };
  notify({ userAction: true });
  let answer = null;
  try {
    answer = (await call()) ?? {};
    if (isItemObject(answer) && answer.content_version && answer.number === item.number) applyItemUpdate(answer);
    showToast(done, 'good');
  } catch (err) {
    if (handleAuthError(err)) return null;
    if (isItemObject(err.data?.item)) applyItemUpdate(err.data.item);
    const msg = err instanceof ApiError ? err.message : 'Não foi possível concluir a ação.';
    if (onError) onError(msg);
    showToast(msg, 'error');
  } finally {
    delete state.pendingItems[key];
    notify({ userAction: true });
  }
  if (state.route.view === 'detail' && state.detail.key === key) void loadDetail(item.repo, item.number, true);
  if (state.sseStatus !== 'live') void refreshAll(true);
  return answer;
}

// leave closes the form of a task that is no longer on the board.
function leave(item) {
  const key = itemKey(item.repo, item.number);
  if (state.board.data?.items) {
    state.board.data = {
      ...state.board.data,
      items: state.board.data.items.filter((it) => itemKey(it.repo, it.number) !== key),
    };
  }
  if (state.detail.key === key) navigationActions.navigate('board');
}

export const lifecycleActions = {
  returnItem(item, { to, reason, keepCode }, onError) {
    return change(item, `Devolvendo para ${stageLabel(to)}…`,
      () => api.returnItem(item.repo, item.number, { from: item.stage, to, reason, keepCode }),
      `Task #${item.number} devolvida para ${stageLabel(to)}.`, onError);
  },

  refineItem(item, note = '', onError) {
    return change(item, 'Chamando o Lead…', () => api.refineItem(item.repo, item.number, note), 'O Lead vai refinar a task.', onError);
  },

  editItem(item, { title, description, specification, contentVersion }, onError) {
    return change(item, 'Salvando…',
      () => api.editItem(item.repo, item.number, {
        content_version: contentVersion ?? item.content_version, title, description, specification,
      }), 'Task atualizada.', onError);
  },

  async archiveItem(item, reason = '', onError) {
    const answer = await change(item, 'Arquivando…', () => api.archiveItem(item.repo, item.number, reason), `Task #${item.number} arquivada.`, onError);
    if (answer) leave(item);
    return answer;
  },

  async unarchiveItem(item) {
    const answer = await change(item, 'Restaurando…', () => api.unarchiveItem(item.repo, item.number), `Task #${item.number} de volta ao Board.`);
    if (answer) void loadArchive();
    return answer;
  },

  async deleteItem(item, confirm, onError) {
    const answer = await change(item, 'Excluindo…',
      () => api.deleteItem(item.repo, item.number, { content_version: item.content_version, confirm }),
      `Task #${item.number} excluída.`, onError);
    if (answer) leave(item);
    return answer;
  },

  async followUpItem(item, payload, onError) {
    const created = await change(item, 'Criando…', () => api.followUpItem(item.repo, item.number, payload), 'Nova task criada.', onError);
    if (isItemObject(created)) {
      applyItemUpdate(created);
      navigationActions.openItem(created.repo, created.number);
    }
    return created;
  },

  answerReadiness(item, answers, onError) {
    return change(item, 'Enviando respostas…',
      () => api.answerReadiness(item.repo, item.number, { content_version: item.content_version, answers }),
      'Respostas enviadas.', onError);
  },

  setDivision(item, choice) {
    return change(item, 'Salvando a divisão…', () => api.setDivision(item.repo, item.number, choice), 'Divisão atualizada.');
  },

  // null gives the part back to the configured order.
  setPartAgent(item, partId, agent) {
    return change(item, 'Trocando o agente…', () => api.setPartAgent(item.repo, item.number, partId, agent), 'Agente da parte atualizado.');
  },
};
