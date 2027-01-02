// Everything a view can ask the app to do.

import { agentActions } from './agents.js';
import { detailActions } from './detail.js';
import { itemActions } from './items.js';
import { messageActions } from './messages.js';
import { navigationActions } from './navigation.js';
import { projectActions } from './projects.js';

export const actions = {
  ...navigationActions,
  ...detailActions,
  ...projectActions,
  ...agentActions,
  ...itemActions,
  ...messageActions,
};
