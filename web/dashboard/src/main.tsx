import { flushSync } from 'react-dom';
import { createRoot } from 'react-dom/client';
import { attachView, boot, state } from '../js/app/shell.js';
import { App } from './App';
import './styles/fonts.css';
import './styles/tokens.css';
import './styles/base.css';
import './styles/shell.css';
import './styles/components.css';
import './styles/home.css';
import './styles/board.css';
import './styles/login.css';
import './styles/task.css';
import './styles/task-runs.css';
import './styles/task-actions.css';
import './styles/toasts.css';
import './styles/task-team.css';
import './styles/agents.css';
import './styles/projects.css';
import './styles/health.css';
import './styles/metrics.css';

const container = document.getElementById('app')!;
const react = createRoot(container);
let version = 0;

// The app decides when to draw (one frame per change, never under a drag or an open select), so React only
// renders when asked and does it at once.
attachView({
  root: container,
  commit: () => flushSync(() => react.render(<App version={++version} />)),
});

// The skip link must not change the hash: the hash is the route.
document.querySelector('.skip-link')?.addEventListener('click', (event) => {
  event.preventDefault();
  document.getElementById('main-content')?.focus();
});

// The browser tests read the state to prove that a lost session clears it.
Object.defineProperty(window, '__factoryState', { get: () => state });

void boot();
