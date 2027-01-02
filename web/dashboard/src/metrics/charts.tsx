import { useId } from 'react';
import { describeTime, TIME_PARTS } from './rules';

type Tone = 'plasma' | 'acid' | 'warn' | 'crit';

export function Bar({ value, max = 100, tone = 'plasma', label }: {
  value?: number | null;
  max?: number;
  tone?: Tone;
  label: string;
}) {
  const gradient = useId();
  const width = typeof value === 'number' && Number.isFinite(value) && max > 0
    ? Math.max(0, Math.min(100, value / max * 100))
    : null;
  return (
    <svg className={`metrics-bar metrics-bar-${tone}`} viewBox="0 0 100 7" preserveAspectRatio="none"
      role="img" aria-label={label}>
      <defs>
        <linearGradient id={gradient} x1="0" y1="0" x2="1" y2="0">
          <stop className="metrics-gradient-start" offset="0" />
          <stop className="metrics-gradient-end" offset="1" />
        </linearGradient>
      </defs>
      <rect className="metrics-track" width="100" height="7" />
      {width !== null && <rect className="metrics-fill" width={width} height="7" rx="3.5" fill={`url(#${gradient})`} />}
    </svg>
  );
}

export function TimeBar({ breakdown }: { breakdown?: Record<string, number | null> | null }) {
  const values = TIME_PARTS.map((part) => Math.max(0, breakdown?.[part.key] || 0));
  const total = values.reduce((a, b) => a + b, 0);
  if (!total) return null;
  let x = 0;
  return (
    <svg className="metrics-time-bar" viewBox="0 0 100 8" preserveAspectRatio="none"
      role="img" aria-label={describeTime(breakdown)}>
      {TIME_PARTS.map((part, index) => {
        const width = values[index] / total * 100;
        const start = x;
        x += width;
        return width > 0 ? (
          <rect key={part.id} className={`metrics-series-${part.id}`} x={start} width={width} height="8" />
        ) : null;
      })}
    </svg>
  );
}

export function Table({ caption, headers, rows }: { caption: string; headers: string[]; rows: string[][] }) {
  return (
    <div className="metrics-table-scroll" role="region" tabIndex={0} aria-label={caption}>
      <table className="af-table">
        <caption className="sr-only">{caption}</caption>
        <thead>
          <tr>
            {headers.map((header) => <th scope="col" key={header}>{header}</th>)}
          </tr>
        </thead>
        <tbody>
          {rows.map((row, index) => (
            <tr key={index}>{row.map((cell, column) => <td key={column}>{cell}</td>)}</tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
