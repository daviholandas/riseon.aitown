// CYBER SKYLINE, the brand mark. The same drawing is in public/favicon.svg.
export function Logo({ size }: { size: number }) {
  return (
    <svg className="logo" width={size} height={size} viewBox="0 0 64 64" fill="none" aria-hidden="true">
      <path d="M7 51H57" stroke="#00e5ff" strokeWidth="2.8" />
      <path d="M13 55H51" stroke="#ff6b00" strokeWidth="1.5" strokeDasharray="4 4" />
      <path d="M12 50V26L21 20V50Z" fill="#182235" stroke="#9aa9c4" strokeWidth="2.5" />
      <path d="M26 50V16L32 10L38 16V50Z" fill="rgba(255,107,0,0.28)" stroke="#ff6b00" strokeWidth="2.9" />
      <path d="M43 50V24L52 29V50Z" fill="#182235" stroke="#00e5ff" strokeWidth="2.5" />
      <circle className="spire spire-1" cx="21" cy="14" r="2.6" fill="#00e5ff" />
      <circle className="spire spire-2" cx="32" cy="5.5" r="3" fill="#ff6b00" />
      <circle className="spire spire-3" cx="43" cy="18" r="2.6" fill="#14f195" />
    </svg>
  );
}
