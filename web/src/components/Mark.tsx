/** Channel Manager's mark: two systems (the hotel's and the seller's) with a channel between them that carries
 *  changes both ways and keeps them in step. The favicon (public/favicon.svg) is the same drawing. */
export function Mark({ size = 28, className = "" }: { size?: number; className?: string }) {
  return (
    <svg viewBox="0 0 32 32" width={size} height={size} aria-hidden="true" focusable="false" className={`mark ${className}`}>
      <rect width="32" height="32" rx="8" className="mark__tile" />
      <g className="mark__glyph">
        <rect x="6" y="7" width="4.5" height="18" rx="2.25" />
        <rect x="21.5" y="7" width="4.5" height="18" rx="2.25" />
      </g>
      <g className="mark__flow" fill="none" strokeWidth="2.25" strokeLinecap="round" strokeLinejoin="round">
        <path d="M12.5 12.5h7M17 9.75l2.75 2.75L17 15.25" />
        <path d="M19.5 19.5h-7M15 16.75l-2.75 2.75L15 22.25" />
      </g>
    </svg>
  );
}
