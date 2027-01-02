// Where the time of a task went, from its start to the merge: a stacked bar in SVG attributes (strict CSP).

import { formatSpan } from '../format.js';
import { el } from '../ui.js';

const SVG_NS = 'http://www.w3.org/2000/svg';

export const TIME_PARTS = [
  { key: 'agents_hours', id: 'agents', label: 'Agentes' },
  { key: 'ci_hours', id: 'ci', label: 'CI' },
  { key: 'owner_hours', id: 'owner', label: 'Esperando você' },
  { key: 'other_hours', id: 'other', label: 'Outros' },
];

export function describeTime(breakdown) {
  return TIME_PARTS.map((p) => `${p.label}: ${formatSpan(breakdown?.[p.key])}`).join(', ');
}

export function timeBar(breakdown) {
  const total = TIME_PARTS.reduce((sum, p) => sum + Math.max(0, breakdown?.[p.key] || 0), 0);
  if (total <= 0) return null;
  const svg = document.createElementNS(SVG_NS, 'svg');
  svg.setAttribute('class', 'time-bar');
  svg.setAttribute('viewBox', '0 0 1000 10');
  svg.setAttribute('preserveAspectRatio', 'none');
  svg.setAttribute('role', 'img');
  svg.setAttribute('aria-label', describeTime(breakdown));
  let x = 0;
  for (const part of TIME_PARTS) {
    const width = (Math.max(0, breakdown[part.key] || 0) / total) * 1000;
    if (width <= 0) continue;
    const rect = document.createElementNS(SVG_NS, 'rect');
    rect.setAttribute('class', `time-${part.id}`);
    rect.setAttribute('x', x.toFixed(2));
    rect.setAttribute('y', '0');
    rect.setAttribute('width', width.toFixed(2));
    rect.setAttribute('height', '10');
    svg.appendChild(rect);
    x += width;
  }
  return svg;
}

export function timeLegend() {
  return el(
    'ul',
    { class: 'time-legend', 'aria-label': 'Legenda das barras' },
    ...TIME_PARTS.map((p) =>
      el('li', null, el('span', { class: `time-swatch time-${p.id}`, 'aria-hidden': 'true' }), p.label)),
  );
}
