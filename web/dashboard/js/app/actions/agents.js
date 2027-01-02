// Agents, models and CLIs.

import { api } from '../../api.js';
import { notify, state } from '../../state.js';
import { applyCLIs, loadAgents, loadCLIs, loadModels, refreshModelsCatalog } from '../loaders.js';

export const agentActions = {
  loadAgents,
  loadModels,
  refreshModelsCatalog,
  loadCLIs,
  roleAgents(role) {
    return (state.clis.data?.roles || []).find((r) => r.role === role) || null;
  },
  async saveRoleAgents(role, entries, version) {
    const data = await api.saveRoleAgents(role, entries, version);
    return applyCLIs(data);
  },
  async resetRoleAgents(role, version) {
    return applyCLIs(await api.resetRoleAgents(role, version));
  },
  async testRoleAgent(role, entry) {
    const result = await api.testRoleAgent(role, entry);
    // A test can change which CLIs and models are ready.
    await loadCLIs(true);
    return result;
  },
  async testRoleModels(role, models) {
    return api.testModels(role, models);
  },
  async saveRoleModels(role, models, version) {
    const data = await api.saveModels(role, models, version);
    state.models.data = data;
    state.models.error = null;
    notify({ userAction: true });
    return data;
  },
  async resetRoleModels(role, version) {
    const data = await api.resetModels(role, version);
    state.models.data = data;
    state.models.error = null;
    notify({ userAction: true });
    return data;
  },
};
