import type { ReactNode } from 'react';

export function Primary({
  children,
  focusKey,
  disabled,
  onClick,
}: {
  children: ReactNode;
  focusKey: string;
  disabled?: boolean;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      className="af-btn af-btn-forge af-btn-xs prepare-next"
      data-focus-key={focusKey}
      disabled={disabled}
      onClick={onClick}
    >
      {children} →
    </button>
  );
}
