import { memo, useEffect, useState, type KeyboardEvent } from 'react';
import { sanitizeSingleLine } from '../../../js/app/shell.js';
import { t } from '../../i18n';
import type { Station } from './stations';

function useReducedMotion(): boolean {
  const [reduced, setReduced] = useState(() =>
    typeof window !== 'undefined' && typeof window.matchMedia === 'function'
      ? window.matchMedia('(prefers-reduced-motion: reduce)').matches
      : false,
  );
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return undefined;
    const mql = window.matchMedia('(prefers-reduced-motion: reduce)');
    const onChange = (e: MediaQueryListEvent) => setReduced(e.matches);
    mql.addEventListener('change', onChange);
    return () => mql.removeEventListener('change', onChange);
  }, []);
  return reduced;
}

interface Placed {
  station: Station;
  cx: number;
  cy: number;
}

interface Layout {
  width: number;
  height: number;
  wide: boolean;
  diamond: boolean;
  deckPoints: string;
  deckLeft: string;
  deckRight: string;
  deckOutline: string;
  corners: [number, number, number, number, number, number];
  gridLines: [number, number, number, number][];
  placed: Placed[];
}

function isPrototypeDiamond(stations: Station[]): boolean {
  if (stations.length !== 4) return false;
  const l0 = stations.filter((s) => s.level === 0);
  const l1 = stations.filter((s) => s.level === 1);
  const l2 = stations.filter((s) => s.level === 2);
  if (l0.length !== 1 || l1.length !== 2 || l2.length !== 1) return false;
  return (
    l1[0].dependsOn.includes(l0[0].id) &&
    l1[1].dependsOn.includes(l0[0].id) &&
    l2[0].dependsOn.includes(l1[0].id) &&
    l2[0].dependsOn.includes(l1[1].id)
  );
}

function computeLayout(stations: Station[]): Layout {
  if (isPrototypeDiamond(stations)) {
    const l0 = stations.find((s) => s.level === 0)!;
    const l1 = stations.filter((s) => s.level === 1);
    const l2 = stations.find((s) => s.level === 2)!;
    const placed: Placed[] = [
      { station: l0, cx: 300, cy: 96 },
      { station: l1[0], cx: 162, cy: 174 },
      { station: l1[1], cx: 438, cy: 174 },
      { station: l2, cx: 300, cy: 252 },
    ];
    return {
      width: 600,
      height: 356,
      wide: false,
      diamond: true,
      deckPoints: '300,41 566,174 300,307 34,174',
      deckLeft: '34,174 300,307 300,327 34,194',
      deckRight: '566,174 300,307 300,327 566,194',
      deckOutline: '34,174 300,307 566,174',
      corners: [34, 174, 566, 174, 300, 307],
      gridLines: [
        [256, 63, 522, 196], [212, 85, 478, 218], [168, 107, 434, 240], [124, 129, 390, 262], [80, 151, 346, 284],
        [344, 63, 78, 196], [388, 85, 122, 218], [432, 107, 166, 240], [476, 129, 210, 262], [520, 151, 254, 284],
      ],
      placed,
    };
  }

  const levels = new Map<number, Station[]>();
  let maxLevel = 0;
  for (const st of stations) {
    maxLevel = Math.max(maxLevel, st.level);
    const list = levels.get(st.level);
    if (list) list.push(st);
    else levels.set(st.level, [st]);
  }
  const maxCols = Math.max(1, ...Array.from(levels.values()).map((l) => l.length));
  const row0 = levels.get(0) || [];
  const row0Tall = row0.some((s) => s.state === 'running' || s.state === 'delivered' || s.state === 'joining' || s.state === 'failed' || s.state === 'returned');
  const colStep = 176;
  const rowStep = 152;
  const topPad = row0Tall ? 128 : 102;
  const bottomPad = 84;
  const width = Math.max(600, maxCols * colStep + 140);
  const height = Math.max(356, topPad + maxLevel * rowStep + bottomPad);

  const placed: Placed[] = [];
  for (let lv = 0; lv <= maxLevel; lv += 1) {
    const list = levels.get(lv) || [];
    list.forEach((st, idx) => {
      const cx = width / 2 + (idx - (list.length - 1) / 2) * colStep;
      const cy = topPad + lv * rowStep;
      placed.push({ station: st, cx, cy });
    });
  }

  const padX = 24;
  const topY = 26;
  const botY = height - 38;
  const gridLines: [number, number, number, number][] = [];
  for (let x = padX + 56; x < width - padX; x += 64) {
    gridLines.push([x, topY, x, botY]);
  }
  for (let y = topY + 56; y < botY; y += 64) {
    gridLines.push([padX, y, width - padX, y]);
  }

  return {
    width,
    height,
    wide: maxCols >= 3,
    diamond: false,
    deckPoints: `${padX},${topY + 18} ${width - padX},${topY + 18} ${width - padX},${botY} ${padX},${botY}`,
    deckLeft: `${padX},${botY} ${width / 2},${botY} ${width / 2},${botY + 16} ${padX},${botY + 16}`,
    deckRight: `${width / 2},${botY} ${width - padX},${botY} ${width - padX},${botY + 16} ${width / 2},${botY + 16}`,
    deckOutline: `${padX},${botY} ${width - padX},${botY}`,
    corners: [padX, botY, width - padX, botY, width / 2, botY],
    gridLines,
    placed,
  };
}

function IsoCube({ top, left, right, stroke }: { top: string; left: string; right: string; stroke: string }) {
  return (
    <>
      <polygon points="0,-7 8,-3 0,1 -8,-3" fill={top} stroke={stroke} strokeWidth="0.9" />
      <polygon points="-8,-3 0,1 0,9 -8,5" fill={left} stroke={stroke} strokeWidth="0.9" />
      <polygon points="8,-3 0,1 0,9 8,5" fill={right} stroke={stroke} strokeWidth="0.9" />
    </>
  );
}

interface ConveyorProps {
  d: string;
  poly: string;
  stroke: string;
  moving: boolean;
  broken: boolean;
  dur: string;
  cubeColors: [string, string, string, string];
  reducedMotion: boolean;
  mx: number;
  my: number;
}

const Conveyor = memo(function Conveyor({
  d,
  poly,
  stroke,
  moving,
  broken,
  dur,
  cubeColors,
  reducedMotion,
  mx,
  my,
}: ConveyorProps) {
  return (
    <g>
      <polygon points={poly} fill="#141d2e" stroke={broken ? '#ff2a5f' : '#2c3e60'} strokeWidth="1.1" />
      <path d={d} stroke={stroke} strokeWidth="3" strokeOpacity={moving ? 0.85 : 0.65} className={moving ? 'belt-tread' : 'belt-stopped'} />
      {moving && !reducedMotion && (
        <g>
          <animateMotion dur={dur} repeatCount="indefinite" path={d} />
          <IsoCube top={cubeColors[0]} left={cubeColors[1]} right={cubeColors[2]} stroke={cubeColors[3]} />
        </g>
      )}
      {broken && (
        <>
          <line x1={mx - 7} y1={my - 9} x2={mx + 7} y2={my + 9} stroke="#ff2a5f" strokeWidth="3.5" filter="url(#floorGlowForge)" />
          <circle cx={mx} cy={my} r="6" fill="#2b0a14" stroke="#ff2a5f" strokeWidth="1.8" />
          <text x={mx} y={my + 3.5} textAnchor="middle" fill="#ff2a5f" className="iso-text-sm">✕</text>
        </>
      )}
    </g>
  );
});

function tagPalette(state: Station['state'], disagree: boolean) {
  if (disagree) return { bg: '#1f1608', stroke: '#ffb800', ink: '#ffd15c' };
  switch (state) {
    case 'accepted':
    case 'joined':
      return { bg: '#081d15', stroke: '#14f195', ink: '#14f195' };
    case 'running':
    case 'delivered':
      return { bg: '#081824', stroke: '#00e5ff', ink: '#00e5ff' };
    case 'joining':
    case 'returned':
      return { bg: '#1f1608', stroke: '#ffb800', ink: '#ffd15c' };
    case 'failed':
      return { bg: '#240912', stroke: '#ff2a5f', ink: '#ff6e93' };
    default:
      return { bg: '#101624', stroke: '#4a5f85', ink: '#9aa9c4' };
  }
}

interface StationNodeProps {
  id: string;
  state: Station['state'];
  kind: Station['kind'];
  disagree: boolean;
  cx: number;
  cy: number;
  reducedMotion: boolean;
  onSelect: (id: string) => void;
}

const StationNode = memo(function StationNode({
  id,
  state,
  kind,
  disagree,
  cx,
  cy,
  reducedMotion,
  onSelect,
}: StationNodeProps) {
  const done = state === 'accepted' || state === 'joined';
  const running = state === 'running';
  const joining = state === 'joining';
  const failed = state === 'failed';
  const returned = state === 'returned';
  const cancelled = state === 'cancelled';
  const waiting = state === 'waiting' || state === 'queued';

  const onKeyDown = (event: KeyboardEvent<SVGGElement>) => {
    if (event.key === 'Enter' || event.key === ' ') {
      event.preventDefault();
      onSelect(id);
    }
  };

  if (kind === 'gate') {
    const stroke = disagree ? '#ffb800' : done ? '#14f195' : running ? '#00e5ff' : failed ? '#ff2a5f' : returned ? '#ffb800' : '#4a5f85';
    const fill = done ? '#0c281e' : running ? '#0a212e' : failed ? '#240912' : returned ? '#1f1608' : 'rgba(13,18,30,0.75)';
    const dashed = waiting || cancelled ? '5 4' : undefined;
    const archDash = waiting || cancelled ? '4 4' : undefined;

    return (
      <g
        className={cancelled ? 'iso-station iso-dim' : 'iso-station'}
        data-iso={id}
        transform={`translate(${cx},${cy})`}
        onClick={() => onSelect(id)}
        onKeyDown={onKeyDown}
      >
        <polygon points="0,-28 56,0 0,28 -56,0" fill={fill} stroke={stroke} strokeWidth="1.8" strokeDasharray={dashed} />
        <path d="M-32,-4 L-32,-44 L0,-60 L32,-44 L32,-4" stroke={stroke} strokeWidth="3.2" strokeDasharray={archDash} fill="none" />
        {(running || done || returned) && (
          <g transform="translate(0,-4)">
            <IsoCube
              top={done ? '#5ef7b5' : returned ? '#ffd466' : '#5cf0ff'}
              left={done ? '#0d9960' : returned ? '#b87600' : '#008fa3'}
              right={done ? '#07613d' : returned ? '#7a4d00' : '#005566'}
              stroke={stroke}
            />
          </g>
        )}
        {running && (
          <polygon className="qa-scan" points="0,-34 26,-21 0,-8 -26,-21" fill="rgba(20,241,149,0.28)" stroke="#14f195" strokeWidth="1.5" />
        )}
        {failed && (
          <>
            <circle className="alarm-flash" cx="0" cy="-68" r="7" fill="#ff2a5f" filter="url(#floorGlowForge)" />
            <circle cx="0" cy="-68" r="3" fill="#fff" />
          </>
        )}
        {done && !disagree && (
          <>
            <path d="M0,12 L0,62" stroke="#14f195" strokeWidth="2.5" strokeDasharray="4 4" className="belt-tread" />
            {!reducedMotion && (
              <g filter="url(#floorGlowCyan)">
                <animateMotion dur="2.2s" repeatCount="indefinite" path="M0,12 L0,62" />
                <IsoCube top="#6ef7be" left="#0ea870" right="#07613d" stroke="#ffffff" />
              </g>
            )}
          </>
        )}
      </g>
    );
  }

  return (
    <g
      className={cancelled ? 'iso-station iso-dim' : 'iso-station'}
      data-iso={id}
      transform={`translate(${cx},${cy})`}
      onClick={() => onSelect(id)}
      onKeyDown={onKeyDown}
    >
      {done ? (
        <>
          <polygon points="0,-22 44,0 0,22 -44,0" fill="#102920" stroke="#14f195" strokeWidth="1.6" />
          <polygon points="-44,0 0,22 0,32 -44,10" fill="#091b14" stroke="#14f195" strokeOpacity="0.5" />
          <polygon points="44,0 0,22 0,32 44,10" fill="#06130e" stroke="#14f195" strokeOpacity="0.5" />
          <g className="prism-float" filter="url(#floorGlowCyan)">
            <polygon points="0,-42 18,-20 0,-6 -18,-20" fill="rgba(20,241,149,0.28)" stroke="#14f195" strokeWidth="1.8" />
            <path d="M-6,-21 L-1.5,-16.5 L7,-26" stroke="#f3f6fc" strokeWidth="2.2" strokeLinecap="square" />
          </g>
        </>
      ) : joining ? (
        <>
          <polygon points="0,-26 52,0 0,26 -52,0" fill="#171429" stroke="#ffb800" strokeWidth="1.8" />
          <polygon points="-52,0 0,26 0,38 -52,12" fill="#0d0b1a" />
          <polygon points="52,0 0,26 0,38 52,12" fill="#080712" />
          <g transform="translate(0,-1)">
            <IsoCube top="#d59cff" left="#7e22ce" right="#4a117d" stroke="#ffb800" />
          </g>
          <path d="M-32,-4 L-32,-48 L0,-64 L32,-48 L32,-4" stroke="#a855f7" strokeWidth="4" fill="none" />
          <path d="M-32,-4 L-32,-48 L0,-64 L32,-48 L32,-4" stroke="#f3f6fc" strokeOpacity="0.35" strokeWidth="1.2" fill="none" />
          <line className="weld-arc" x1="0" y1="-59" x2="0" y2="-10" stroke="#ffb800" strokeWidth="3" filter="url(#floorGlowForge)" />
          <circle className="weld-arc" cx="0" cy="-8" r="5" fill="#fff2b3" filter="url(#floorGlowForge)" />
          <circle className="spark-1" cx="-6" cy="-10" r="2" fill="#ffb800" />
          <circle className="spark-2" cx="7" cy="-12" r="2" fill="#a855f7" />
        </>
      ) : waiting || cancelled ? (
        <>
          <polygon
            points="0,-24 50,0 0,24 -50,0"
            fill="rgba(13,18,30,0.72)"
            stroke={cancelled ? '#4b5d7e' : '#5e7399'}
            strokeWidth="1.6"
            strokeDasharray="5 4"
          />
          {cancelled && (
            <path d="M-10,-8 L10,8 M10,-8 L-10,8" stroke="#6d7f9f" strokeWidth="2.4" strokeLinecap="round" />
          )}
        </>
      ) : (
        <>
          <polygon
            points="0,-26 52,0 0,26 -52,0"
            fill={returned ? '#1c1812' : '#131c2e'}
            stroke={failed ? '#ff2a5f' : returned ? '#ffb800' : '#00e5ff'}
            strokeWidth="1.8"
          />
          <polygon points="-52,0 0,26 0,38 -52,12" fill="#0c1220" />
          <polygon points="52,0 0,26 0,38 52,12" fill="#080d17" />
          <g transform="translate(0,-2)">
            <IsoCube
              top={failed ? '#ff5c85' : returned ? '#ffd466' : '#ff9436'}
              left={failed ? '#a31237' : returned ? '#b87600' : '#c94b00'}
              right={failed ? '#6e0a23' : returned ? '#7a4d00' : '#8a3200'}
              stroke={failed ? '#ff2a5f' : returned ? '#ffb800' : '#ffb46b'}
            />
          </g>
          {running && (
            <>
              <g className="arm-nod">
                <path d="M-26,-10 L-14,-32 L0,-18" stroke="#ff8e3b" strokeWidth="3" strokeLinecap="round" strokeLinejoin="round" />
                <circle cx="-14" cy="-32" r="3.5" fill="#00e5ff" />
                <circle cx="0" cy="-18" r="2.6" fill="#ff6b00" filter="url(#floorGlowForge)" />
              </g>
              <polygon className="laser-scan" points="0,-36 36,-18 0,0 -36,-18" fill="rgba(0,229,255,0.22)" stroke="#00e5ff" strokeWidth="1.4" />
              <circle className="spark-1" cx="-6" cy="-8" r="2.2" fill="#ff8c24" />
              <circle className="spark-2" cx="6" cy="-12" r="1.8" fill="#00e5ff" />
              <circle className="spark-3" cx="-1" cy="-5" r="2" fill="#ffb800" />
            </>
          )}
          <polygon
            points="-44,-4 0,18 0,-36 -44,-58"
            fill={failed ? 'url(#floorGlassCrit)' : returned ? 'url(#floorGlassWarn)' : 'url(#floorGlassCyan)'}
            stroke={failed ? '#ff2a5f' : returned ? '#ffb800' : '#00e5ff'}
            strokeWidth="1.3"
            strokeOpacity="0.8"
          />
          <polygon
            points="44,-4 0,18 0,-36 44,-58"
            fill={failed ? 'url(#floorGlassCrit)' : returned ? 'url(#floorGlassWarn)' : 'url(#floorGlassCyan)'}
            stroke={failed ? '#ff2a5f' : returned ? '#ffb800' : '#00e5ff'}
            strokeWidth="1.3"
            strokeOpacity="0.8"
          />
          <polygon
            points="0,-80 44,-58 0,-36 -44,-58"
            fill={failed ? 'rgba(255,42,95,0.14)' : returned ? 'rgba(255,184,0,0.12)' : 'rgba(0,229,255,0.10)'}
            stroke={failed ? '#ff2a5f' : returned ? '#ffb800' : '#00e5ff'}
            strokeWidth="1.5"
          />
          {failed && (
            <>
              <circle className="alarm-flash" cx="0" cy="-88" r="7" fill="#ff2a5f" filter="url(#floorGlowForge)" />
              <circle cx="0" cy="-88" r="3" fill="#fff" />
            </>
          )}
        </>
      )}

    </g>
  );
});

interface StationTagProps {
  id: string;
  code: string;
  label: string;
  state: Station['state'];
  disagree: boolean;
  cx: number;
  cy: number;
  tagY: number;
  onSelect: (id: string) => void;
}

const StationTag = memo(function StationTag({
  id,
  code,
  label,
  state,
  disagree,
  cx,
  cy,
  tagY,
  onSelect,
}: StationTagProps) {
  const pal = tagPalette(state, disagree);
  const done = state === 'accepted' || state === 'joined';
  const shortTag = disagree
    ? `${code} · ${t('floor.reviewsDisagreeShort')}`
    : done
      ? `${code} · ${label} ✓`
      : `${code} · ${label}`;
  const tagText = sanitizeSingleLine(shortTag, 22);
  const tagW = Math.max(106, Math.min(156, tagText.length * 6.8 + 20));
  return (
    <g className="iso-station" transform={`translate(${cx},${cy})`} onClick={() => onSelect(id)}>
      <g className="hud-tag">
        <rect x={-tagW / 2} y={tagY} width={tagW} height="22" rx="6" fill={pal.bg} stroke={pal.stroke} strokeWidth="1.3" />
        <text x="0" y={tagY + 14.5} textAnchor="middle" fill={pal.ink} className="iso-text-tag">{tagText}</text>
      </g>
    </g>
  );
});

export function Scene({
  stations,
  selectedId,
  onSelect,
}: {
  stations: Station[];
  selectedId: string;
  onSelect: (id: string) => void;
}) {
  const reducedMotion = useReducedMotion();
  const layout = computeLayout(stations);
  const byId = new Map(layout.placed.map((p) => [p.station.id, p]));
  const selected = byId.get(selectedId) || layout.placed[0];
  const anyGateDone = stations.some((s) => s.kind === 'gate' && (s.state === 'accepted' || s.state === 'joined'));

  const edges: { key: string; props: ConveyorProps }[] = [];
  for (const target of layout.placed) {
    for (const depId of target.station.dependsOn) {
      const src = byId.get(depId);
      if (!src) continue;
      const srcDone = src.station.state === 'accepted' || src.station.state === 'joined';
      const broken = src.station.state === 'failed';
      const moving = srcDone && target.station.state !== 'failed' && !broken;
      const stroke = broken ? '#ff2a5f' : srcDone ? '#14f195' : '#3a4e73';
      const dx = target.cx - src.cx;
      const dy = target.cy - src.cy;
      const len = Math.hypot(dx, dy) || 1;
      const ux = dx / len;
      const uy = dy / len;
      const x1 = src.cx + ux * 32;
      const y1 = src.cy + uy * 26;
      const x2 = target.cx - ux * 32;
      const y2 = target.cy - uy * 26;
      const nx = -uy * 6;
      const ny = ux * 6;
      const d = `M ${x1.toFixed(1)} ${y1.toFixed(1)} L ${x2.toFixed(1)} ${y2.toFixed(1)}`;
      const poly = `${(x1 + nx).toFixed(1)},${(y1 + ny).toFixed(1)} ${(x1 - nx).toFixed(1)},${(y1 - ny).toFixed(1)} ${(x2 - nx).toFixed(1)},${(y2 - ny).toFixed(1)} ${(x2 + nx).toFixed(1)},${(y2 + ny).toFixed(1)}`;
      const markerT = layout.diamond ? 0.44 : 0.34;
      edges.push({
        key: `${depId}->${target.station.id}`,
        props: {
          d,
          poly,
          stroke,
          moving,
          broken,
          dur: '1.9s',
          cubeColors: target.station.kind === 'gate'
            ? ['#5cf0ff', '#008fa3', '#005566', '#00e5ff']
            : ['#6ef7be', '#0c8a58', '#065736', '#14f195'],
          reducedMotion,
          mx: x1 + (x2 - x1) * markerT,
          my: y1 + (y2 - y1) * markerT,
        },
      });
    }
  }

  return (
    <div className="iso-stage-box" data-scroll-key="floor-scene">
      <svg
        className={layout.wide ? 'iso-svg iso-svg-wide' : 'iso-svg'}
        viewBox={`0 0 ${layout.width} ${layout.height}`}
        fill="none"
        role="img"
        aria-label={t('floor.sceneLabel')}
        aria-hidden={undefined}
      >
        <defs>
          <filter id="floorGlowCyan" x="-30%" y="-30%" width="160%" height="160%">
            <feGaussianBlur stdDeviation="3.5" result="b" />
            <feMerge><feMergeNode in="b" /><feMergeNode in="SourceGraphic" /></feMerge>
          </filter>
          <filter id="floorGlowForge" x="-30%" y="-30%" width="160%" height="160%">
            <feGaussianBlur stdDeviation="4" result="b" />
            <feMerge><feMergeNode in="b" /><feMergeNode in="SourceGraphic" /></feMerge>
          </filter>
          <linearGradient id="floorDeckGrad" x1="0" y1="0" x2="1" y2="1">
            <stop offset="0%" stopColor="#11192b" />
            <stop offset="55%" stopColor="#0b101c" />
            <stop offset="100%" stopColor="#070a12" />
          </linearGradient>
          <linearGradient id="floorGlassCyan" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor="#00e5ff" stopOpacity="0.22" />
            <stop offset="100%" stopColor="#00e5ff" stopOpacity="0.04" />
          </linearGradient>
          <linearGradient id="floorGlassWarn" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor="#ffb800" stopOpacity="0.26" />
            <stop offset="100%" stopColor="#ffb800" stopOpacity="0.05" />
          </linearGradient>
          <linearGradient id="floorGlassCrit" x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor="#ff2a5f" stopOpacity="0.30" />
            <stop offset="100%" stopColor="#ff2a5f" stopOpacity="0.06" />
          </linearGradient>
        </defs>

        <polygon points={layout.deckLeft} fill="#090d18" stroke="#1e2b45" strokeWidth="1" />
        <polygon points={layout.deckRight} fill="#060911" stroke="#1a243b" strokeWidth="1" />
        <polygon points={layout.deckPoints} fill="url(#floorDeckGrad)" stroke="#293b5e" strokeWidth="1.4" />

        <g stroke="#00e5ff" strokeOpacity="0.075" strokeWidth="1">
          {layout.gridLines.map(([x1, y1, x2, y2], i) => (
            <line key={i} x1={x1} y1={y1} x2={x2} y2={y2} />
          ))}
        </g>

        <polyline points={layout.deckOutline} stroke="#00e5ff" strokeOpacity="0.45" strokeWidth="1.6" fill="none" />
        <circle cx={layout.corners[0]} cy={layout.corners[1]} r="3" fill="#ff6b00" />
        <circle cx={layout.corners[2]} cy={layout.corners[3]} r="3" fill="#00e5ff" />
        {layout.diamond && (
          <circle cx={layout.corners[4]} cy={layout.corners[5]} r="3.5" fill={anyGateDone ? '#14f195' : '#ff6b00'} />
        )}

        {selected && (
          <g transform={`translate(${selected.cx},${selected.cy})`}>
            <polygon
              className="spot-ring"
              points="0,-34 68,0 0,34 -68,0"
              fill="rgba(0,229,255,0.06)"
              stroke="#00e5ff"
              strokeWidth="2"
              strokeDasharray="6 4"
            />
          </g>
        )}

        {edges.map((edge) => (
          <Conveyor key={edge.key} {...edge.props} />
        ))}

        {layout.placed.map(({ station, cx, cy }) => (
          <StationNode
            key={station.id}
            id={station.id}
            state={station.state}
            kind={station.kind}
            disagree={Boolean(station.disagreement)}
            cx={cx}
            cy={cy}
            reducedMotion={reducedMotion}
            onSelect={onSelect}
          />
        ))}

        <g className="iso-tags">
          {layout.placed.map(({ station, cx, cy }) => {
            const tagY =
              station.kind === 'gate'
                ? 38
                : layout.diamond && station.level === 0
                  ? -78
                  : station.state === 'accepted' || station.state === 'joined'
                    ? -72
                    : station.state === 'waiting' || station.state === 'queued' || station.state === 'cancelled'
                      ? -52
                      : -104;
            return (
              <StationTag
                key={station.id}
                id={station.id}
                code={station.code}
                label={station.label}
                state={station.state}
                disagree={Boolean(station.disagreement)}
                cx={cx}
                cy={cy}
                tagY={tagY}
                onSelect={onSelect}
              />
            );
          })}
        </g>
      </svg>
    </div>
  );
}
