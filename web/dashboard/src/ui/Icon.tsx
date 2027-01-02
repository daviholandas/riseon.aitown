import { iconPaths } from '../../js/app/shell.js';

export function Icon({ name, className = 'icon icon-sm' }: { name: string; className?: string }) {
  return (
    <svg viewBox="0 0 24 24" className={className} aria-hidden="true">
      {(iconPaths[name] ?? []).map((d) => (
        <path key={d} d={d} />
      ))}
    </svg>
  );
}
