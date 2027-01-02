// Projects and their preparation.

import { ApiError, api } from '../../api.js';
import { notify } from '../../state.js';
import {
  loadAvailableProjects,
  loadBoard,
  loadPreparations,
  loadProjects,
  refreshAvailableProjects,
  upsertPreparationLocal,
} from '../loaders.js';

export const projectActions = {
  loadBoard,
  loadProjects,
  loadAvailableProjects,
  refreshAvailableProjects,
  loadPreparations,
  async startPreparation(repo) {
    const prep = await api.startPreparation(repo);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  async retryPreparation(repo) {
    const prep = await api.retryPreparation(repo);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  async previewPreparation(repo, choices) {
    const prep = await api.previewPreparation(repo, choices);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  async openPreparationPR(repo, diffHash) {
    try {
      const prep = await api.openPreparationPR(repo, diffHash);
      upsertPreparationLocal(prep);
      notify({ userAction: true });
      return prep;
    } catch (err) {
      if (err instanceof ApiError && err.data?.preparation) {
        upsertPreparationLocal(err.data.preparation);
        notify({ userAction: true });
      }
      throw err;
    }
  },
  async refreshPreparation(repo) {
    const prep = await api.refreshPreparation(repo);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  async connectPreparedProject(repo, payload) {
    const prep = await api.connectPreparedProject(repo, payload);
    upsertPreparationLocal(prep);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    notify({ userAction: true });
    return prep;
  },
  async cancelPreparation(repo) {
    const prep = await api.cancelPreparation(repo);
    upsertPreparationLocal(prep);
    notify({ userAction: true });
    return prep;
  },
  checkProject: (repo, checks) => api.checkProject(repo, checks),
  async createProjectLabels(repo, labels) {
    return api.createProjectLabels(repo, labels);
  },
  async connectProject(payload) {
    const created = await api.connectProject(payload);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    return created;
  },
  async pauseProject(repo, activeRunAction) {
    const updated = await api.pauseProject(repo, activeRunAction);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    return updated;
  },
  async resumeProject(repo) {
    const updated = await api.resumeProject(repo);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    return updated;
  },
  async disconnectProject(repo) {
    const res = await api.disconnectProject(repo);
    await Promise.all([loadProjects(true), loadAvailableProjects(true), loadBoard(true)]);
    return res;
  },
};
