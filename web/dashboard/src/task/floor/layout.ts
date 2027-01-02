import type { Station } from './stations';

// The cells of the floor are diamonds. One step along an axis of the prototype moves 138 px to a side and 78 px down.
const STEP_X = 138;
const STEP_Y = 78;
// More stations than this on one level go to the next row, so a plan with many parts grows down and not to the sides.
const MAX_PER_ROW = 3;
// How far the floor goes past the center of the last station, in cells.
const EDGE = 0.46;
const THICKNESS = 20;

export interface Placed {
  station: Station;
  cx: number;
  cy: number;
}

type Point = [number, number];
type Line = [number, number, number, number];

export interface Layout {
  x: number;
  y: number;
  width: number;
  height: number;
  wide: boolean;
  diamond: boolean;
  deckPoints: string;
  deckLeft: string;
  deckRight: string;
  deckOutline: string;
  left: Point;
  right: Point;
  bottom: Point;
  gridLines: Line[];
  placed: Placed[];
}

const text = (points: Point[]) => points.map(([x, y]) => `${round(x)},${round(y)}`).join(' ');
const round = (value: number) => Math.round(value * 10) / 10;

// The prototype draws four stations: one, then two side by side, then one that joins them. It keeps its exact numbers.
function prototypeLayout(stations: Station[]): Layout | null {
  if (stations.length !== 4) return null;
  const rows = [0, 1, 2].map((level) => stations.filter((s) => s.level === level));
  const [[first], [left, right], [last]] = rows;
  if (rows[0].length !== 1 || rows[1].length !== 2 || rows[2].length !== 1) return null;
  const joined =
    left.dependsOn.includes(first.id) &&
    right.dependsOn.includes(first.id) &&
    last.dependsOn.includes(left.id) &&
    last.dependsOn.includes(right.id);
  if (!joined) return null;
  return {
    x: 0,
    y: 0,
    width: 600,
    height: 356,
    wide: false,
    diamond: true,
    deckPoints: '300,41 566,174 300,307 34,174',
    deckLeft: '34,174 300,307 300,327 34,194',
    deckRight: '566,174 300,307 300,327 566,194',
    deckOutline: '34,174 300,307 566,174',
    left: [34, 174],
    right: [566, 174],
    bottom: [300, 307],
    gridLines: [
      [256, 63, 522, 196], [212, 85, 478, 218], [168, 107, 434, 240], [124, 129, 390, 262], [80, 151, 346, 284],
      [344, 63, 78, 196], [388, 85, 122, 218], [432, 107, 166, 240], [476, 129, 210, 262], [520, 151, 254, 284],
    ],
    placed: [
      { station: first, cx: 300, cy: 96 },
      { station: left, cx: 162, cy: 174 },
      { station: right, cx: 438, cy: 174 },
      { station: last, cx: 300, cy: 252 },
    ],
  };
}

// computeLayout puts each level of the plan on the next diagonal of the isometric floor.
export function computeLayout(stations: Station[]): Layout {
  const exact = prototypeLayout(stations);
  if (exact) return exact;

  const rows: Station[][] = [];
  const maxLevel = stations.reduce((max, s) => Math.max(max, s.level), 0);
  for (let level = 0; level <= maxLevel; level += 1) {
    const list = stations.filter((s) => s.level === level);
    for (let i = 0; i < list.length; i += MAX_PER_ROW) rows.push(list.slice(i, i + MAX_PER_ROW));
  }

  // On a diagonal only every second column is a cell, and which ones alternates with the row.
  const cells = rows.flatMap((row, down) => {
    const shift = (row.length - 1 + down) % 2;
    return row.map((station, i) => ({ station, across: 2 * i - (row.length - 1) + shift, down }));
  });

  // The same cells on the two axes of the floor: a goes down to the right, b goes down to the left.
  const as = cells.map((c) => (c.down + c.across) / 2);
  const bs = cells.map((c) => (c.down - c.across) / 2);
  const a0 = Math.min(...as) - EDGE;
  const a1 = Math.max(...as) + EDGE;
  const b0 = Math.min(...bs) - EDGE;
  const b1 = Math.max(...bs) + EDGE;

  const originX = 34 + (b1 - a0) * STEP_X;
  // The first station may be tall, with its name above it, so the floor never starts at the border.
  const originY = Math.max(128, 34 - (a0 + b0) * STEP_Y);
  const at = (a: number, b: number): Point => [originX + (a - b) * STEP_X, originY + (a + b) * STEP_Y];

  const top = at(a0, b0);
  const right = at(a1, b0);
  const bottom = at(a1, b1);
  const left = at(a0, b1);
  const lower = ([x, y]: Point): Point => [x, y + THICKNESS];

  const gridLines: Line[] = [];
  for (let a = a0 + 1 / 3; a < a1 - 0.05; a += 1 / 3) gridLines.push([...at(a, b0), ...at(a, b1)]);
  for (let b = b0 + 1 / 3; b < b1 - 0.05; b += 1 / 3) gridLines.push([...at(a0, b), ...at(a1, b)]);

  const placed = cells.map(({ station, across, down }) => ({
    station,
    cx: originX + across * STEP_X,
    cy: originY + down * STEP_Y,
  }));
  // A long plan shows only the part of the floor that has stations; the floor goes on past the border.
  const long = rows.length > 5;
  const xs = placed.map((p) => p.cx);
  const ys = placed.map((p) => p.cy);
  const x0 = long ? Math.min(...xs) - 100 : 0;
  const y0 = long ? Math.min(...ys) - 128 : 0;
  const x1 = long ? Math.max(...xs) + 100 : Math.max(right[0], ...xs.map((x) => x + 84)) + 34;
  const y1 = long ? Math.max(...ys) + 90 : Math.max(bottom[1] + THICKNESS, ...ys.map((y) => y + 66)) + 14;

  return {
    x: Math.floor(x0),
    y: Math.floor(y0),
    width: Math.ceil(x1 - x0),
    height: Math.ceil(y1 - y0),
    wide: x1 - x0 > 760,
    diamond: false,
    deckPoints: text([top, right, bottom, left]),
    deckLeft: text([left, bottom, lower(bottom), lower(left)]),
    deckRight: text([right, bottom, lower(bottom), lower(right)]),
    deckOutline: text([left, bottom, right]),
    left,
    right,
    bottom,
    gridLines,
    placed,
  };
}
