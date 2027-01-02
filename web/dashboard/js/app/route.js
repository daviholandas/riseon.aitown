// Hash routes.

export function parseHash() {
  const hash = (window.location.hash || '').replace(/^#/, '');
  if (!hash || hash === 'overview') return { view: 'overview', repo: null, number: null };
  if (hash === 'board') return { view: 'board', repo: null, number: null };
  if (hash === 'agents') return { view: 'agents', repo: null, number: null };
  if (hash === 'projects') return { view: 'projects', repo: null, number: null };
  if (hash === 'metrics') return { view: 'metrics', repo: null, number: null };
  if (hash === 'health') return { view: 'health', repo: null, number: null };
  if (hash === 'factory') return { view: 'factory', repo: null, number: null };
  const itemMatch = hash.match(/^item\/([^/]+\/[^/]+)\/(\d+)$/);
  if (itemMatch) {
    return {
      view: 'detail',
      repo: decodeURIComponent(itemMatch[1]),
      number: Number(itemMatch[2]),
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
  else if (route.view === 'detail' && route.repo && route.number != null) {
    const [owner, name] = route.repo.split('/');
    next = `#item/${encodeURIComponent(owner)}/${encodeURIComponent(name)}/${route.number}`;
  }
  if (window.location.hash !== next) {
    window.location.hash = next;
  }
}
