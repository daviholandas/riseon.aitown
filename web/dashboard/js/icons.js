// Safe SVG icon builder using DOM APIs only (no innerHTML, strict CSP compliant).

const SVG_NS = 'http://www.w3.org/2000/svg';

export const PATHS = {
  menu: ['M4 7h16', 'M4 12h16', 'M4 17h16'],
  'dock-overview': ['M3 10.5L12 3l9 7.5V21h-6v-6H9v6H3z'],
  'dock-board': ['M3 4h5v16H3zM10 4h4v11h-4zM16 4h5v16h-5z'],
  'dock-agents': ['M6 7l6-4 6 4v7l-6 4-6-4z', 'M12 8.5a2 2 0 1 0 0 4 2 2 0 1 0 0-4z'],
  'dock-metrics': ['M4 20h16M7 16v-4M12 16V8M17 16v-6'],
  'nav-factory': ['M12 3l8 4.5v9L12 21l-8-4.5v-9L12 3z', 'M12 12l8-4.5', 'M12 12v9', 'M12 12L4 7.5'],
  bell: ['M6 16v-5a6 6 0 0 1 12 0v5l1.5 2h-15L6 16z', 'M10 21h4'],
  ok: ['M5 12.5l4.5 4.5L19 7.5'],
  no: ['M6.5 6.5l11 11', 'M17.5 6.5l-11 11'],
  alert: ['M12 5v8', 'M12 17.5v.5', 'M10.3 3.6L2.4 17.3A2 2 0 0 0 4.1 20h15.8a2 2 0 0 0 1.7-2.7L13.7 3.6a2 2 0 0 0-3.4 0z'],
  overview: ['M4 11l8-7 8 7v9h-5v-6H9v6H4z'],
  board: ['M4 5h4v14H4z', 'M10 5h4v10h-4z', 'M16 5h4v14h-4z'],
  agents: ['M12 3l7 3v5c0 4.2-2.9 7.5-7 9-4.1-1.5-7-4.8-7-9V6l7-3z', 'M9.5 11.5l1.8 1.8 3.5-3.8'],
  metrics: ['M4 20V4', 'M4 20h16', 'M8 16v-4', 'M12.5 16V8', 'M17 16v-6'],
  plus: ['M12 5v14', 'M5 12h14'],
  sun: ['M12 4v2', 'M12 18v2', 'M4 12h2', 'M18 12h2', 'M6.3 6.3l1.4 1.4', 'M16.3 16.3l1.4 1.4', 'M17.7 6.3l-1.4 1.4', 'M7.7 16.3l-1.4 1.4', 'M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8z'],
  moon: ['M20 14.5A8 8 0 0 1 9.5 4a7.5 7.5 0 1 0 10.5 10.5z'],
  logout: ['M10 4H5a1 1 0 0 0-1 1v14a1 1 0 0 0 1 1h5', 'M15 16l4-4-4-4', 'M19 12H9'],
  refresh: ['M20 12a8 8 0 1 1-2.34-5.66L20 8.5', 'M20 4v4.5h-4.5'],
  external: ['M14 4h6v6', 'M10 14L20 4', 'M19 13v6a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V6a1 1 0 0 1 1-1h6'],
  back: ['M19 12H5', 'M11 6l-6 6 6 6'],
  move: ['M7 8l-4 4 4 4', 'M17 8l4 4-4 4', 'M3 12h18'],
  lock: ['M7 11V8a5 5 0 0 1 10 0v3', 'M5 11h14v9H5z'],
  shield: ['M12 3l7 3v5c0 4.5-3 7.7-7 9-4-1.3-7-4.5-7-9V6l7-3z'],
  pr: ['M6 6a2 2 0 1 0 0 .01', 'M18 18a2 2 0 1 0 0 .01', 'M6 18a2 2 0 1 0 0 .01', 'M6 8v8', 'M18 16v-5a4 4 0 0 0-4-4h-3', 'M13 5l-2 2 2 2'],
  clock: ['M12 4a8 8 0 1 0 0 16 8 8 0 0 0 0-16z', 'M12 8v4l3 2'],
  server: ['M4 5h16v6H4z', 'M4 13h16v6H4z', 'M7.5 8h.01', 'M7.5 16h.01'],
  bot: ['M12 3v3', 'M5 8h14v10H5z', 'M9 12h.01', 'M15 12h.01', 'M9 15.5h6'],
  play: ['M8 6l10 6-10 6z'],
  stop: ['M7 7h10v10H7z'],
  pause: ['M8 5v14', 'M16 5v14'],
  merge: ['M6 4v6a4 4 0 0 0 4 4h8', 'M15 11l3 3-3 3', 'M6 20v-4'],
  close: ['M6 6l12 12', 'M18 6l-12 12'],
  filter: ['M4 6h16', 'M7 12h10', 'M10 18h4'],
  spark: ['M12 3l2.2 6.8L21 12l-6.8 2.2L12 21l-2.2-6.8L3 12l6.8-2.2z'],
  chevronDown: ['M6 9l6 6 6-6'],
  chevronRight: ['M9 6l6 6-6 6'],
  terminal: ['M4 5h16v14H4z', 'M8 10l3 2.5L8 15', 'M13 15h3'],
  message: ['M4 5h16v11H9l-5 4V5z'],
  swap: ['M7 7h11l-3-3', 'M17 17H6l3 3'],
  copy: ['M9 9h11v11H9z', 'M5 15H4V4h11v1'],
  info: ['M12 4a8 8 0 1 0 0 16 8 8 0 0 0 0-16z', 'M12 11v5', 'M12 8h.01'],
  cpu: ['M7 7h10v10H7z', 'M9 4v3', 'M15 4v3', 'M9 17v3', 'M15 17v3', 'M4 9h3', 'M4 15h3', 'M17 9h3', 'M17 15h3'],
  edit: ['M12 20h9', 'M16.5 3.5a2.1 2.1 0 0 1 3 3L7 19l-4 1 1-4z'],
  up: ['M12 19V5', 'M6 11l6-6 6 6'],
  down: ['M12 5v14', 'M6 13l6 6 6-6'],
  trash: ['M3 6h18', 'M8 6V4h8v2', 'M6 6l1 14h10l1-14'],
  archive: ['M3 4h18v4H3z', 'M5 8v12h14V8', 'M10 12h4'],
};

export function icon(name, className = 'icon') {
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  svg.setAttribute('class', className);
  svg.setAttribute('aria-hidden', 'true');
  const paths = PATHS[name] || PATHS.spark;
  for (const d of paths) {
    const p = document.createElementNS(SVG_NS, 'path');
    p.setAttribute('d', d);
    svg.appendChild(p);
  }
  return svg;
}
