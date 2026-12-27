/* Original hand-drawn Cat-in-Toast brand mark (Apache-2.0) matching 01-toast-and-ink.html */

interface BrandLogoProps {
  size?: number;
  compact?: boolean;
  className?: string;
}

export function BrandLogo({ size = 36, compact = false, className }: BrandLogoProps) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 100 100"
      fill="none"
      aria-hidden="true"
      className={className}
      style={{ flexShrink: 0, color: 'var(--ink-primary)' }}
    >
      {!compact && (
        <path
          d="M24 79 L72 80 L83 56 C86 50 85 45 81 42 C85 37 84 28 77 23"
          stroke="currentColor"
          strokeWidth={4.2}
          strokeLinecap="round"
          strokeLinejoin="round"
        />
      )}
      <path
        d="M18 71 C17 55 18 43 20 39 C21 36 24 35 24 35 C19 29 22 18 35 15 C47 12 63 14 71 19 C79 24 80 34 74 39 C78 43 79 49 77 56 L70 74 C68 77 65 77 58 76 L24 75 C19 75 18 73 18 71 Z"
        fill="var(--bg-canvas)"
        stroke="currentColor"
        strokeWidth={compact ? 5 : 4.2}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path
        d="M32 52 C32 43 36 38 39 32 C41 28 44 29 46 34 C49 34 52 34 55 34 C57 29 60 28 62 32 C65 38 68 43 68 52 C68 63 59 68 50 68 C41 68 32 63 32 52 Z"
        fill="var(--bg-surface)"
        stroke="currentColor"
        strokeWidth={compact ? 4.5 : 4}
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <circle cx="42" cy="52" r={compact ? 3 : 2.6} fill="currentColor" />
      <circle cx="58" cy="52" r={compact ? 3 : 2.6} fill="currentColor" />
      {!compact && (
        <>
          <path
            d="M46 56 L50 52.5 L54 56 Z"
            stroke="currentColor"
            strokeWidth={3}
            strokeLinejoin="round"
            fill="none"
          />
          <path
            d="M66 67 L66.5 70 M70 64 L71 67"
            stroke="currentColor"
            strokeWidth={3}
            strokeLinecap="round"
          />
        </>
      )}
    </svg>
  );
}
