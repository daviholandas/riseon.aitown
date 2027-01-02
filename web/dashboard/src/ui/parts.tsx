import type { ReactNode } from 'react';
import { STAGES } from '../../js/app/shell.js';

export type Tone = 'forge' | 'plasma' | 'acid' | 'warn' | 'crit' | 'sec';

export function Chip({ tone, children }: { tone?: Tone; children: ReactNode }) {
  return <span className={tone ? `af-chip af-chip-${tone}` : 'af-chip'}>{children}</span>;
}

// StageBar is the bar of 8 segments: the stages behind are done, and the current one glows only while an agent works.
export function StageBar({ stage, running, label }: { stage: string; running: boolean; label: string }) {
  const current = STAGES.findIndex((s) => s.id === stage);
  return (
    <div className="af-seg-bar" role="img" aria-label={label}>
      {STAGES.map((s, i) => (
        <span
          key={s.id}
          className={i < current || stage === 'done' ? 'af-seg af-seg-done' : i === current && running ? 'af-seg af-seg-live' : 'af-seg'}
        />
      ))}
    </div>
  );
}
