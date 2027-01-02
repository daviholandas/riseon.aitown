// Hash routes.

// The parts of the task page after the first one (the factory floor), as they show in the address.
export const TASK_SECTIONS = ['team', 'conversation', 'runs', 'rounds', 'description', 'history', 'metrics'];

export function parseHash() {
  const hash = (window.location.hash || '').replace(/^#/, '');
  if (!hash || hash === 'overview') return { view: 'overview', repo: null, number: null };
  if (hash === 'board') return { view: 'board', repo: null, number: null };
  if (hash === 'agents') return { view: 'agents', repo: null, number: null };
  if (hash === 'projects') return { view: 'projects', repo: null, number: null };
  if (hash === 'metrics') return { view: 'metrics', repo: null, number: null };
  if (hash === 'health') return { view: 'health', repo: null, number: null };
  if (hash === 'factory') return { view: 'factory', repo: null, number: null };
  if (hash === 'archive') return { view: 'archive', repo: null, number: null };
  const itemMatch = hash.match(/^item\/([^/]+\/[^/]+)\/(\d+)(?:\/([a-z]+))?$/);
  if (itemMatch) {
    return {
      view: 'detail',
      repo: decodeURIComponent(itemMatch[1]),
      number: Number(itemMatch[2]),
      section: TASK_SECTIONS.includes(itemMatch[3]) ? itemMatch[3] : null,
    };
  }
  return { view: 'overview', repo: null, number: null };
}

export function setHash(route) {
  let next = '#overview';
  if (route.view === 'board') next = '#board';
  else if (route.view === 'agents') next = '#agents';
  else if (route.view === 'projects') next = '#projects';
  else if (route.view === 'metrics') next = '#metrics';
  else if (route.view === 'health') next = '#health';
  else if (route.view === 'factory') next = '#factory';
  else if (route.view === 'archive') next = '#archive';
  else if (route.view === 'detail' && route.repo && route.number != null) {
    const [owner, name] = route.repo.split('/');
    next = `#item/${encodeURIComponent(owner)}/${encodeURIComponent(name)}/${route.number}${route.section ? `/${route.section}` : ''}`;
  }
  if (window.location.hash !== next) {
    window.location.hash = next;
  }
}
