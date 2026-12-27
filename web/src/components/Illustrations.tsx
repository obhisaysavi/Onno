/* Hand-inked single-weight Cat-in-Toast SVG illustrations (Apache-2.0) — spec/06-ui-design.md §6.2 */

export function EmptyFolderIllustration() {
  return (
    <svg width="120" height="100" viewBox="0 0 120 100" fill="none" aria-hidden="true">
      {/* Open paper folder back */}
      <path
        d="M16 42 L16 32 C16 29 18 27 21 27 L46 27 L52 34 L99 34 C102 34 104 36 104 39 L104 46"
        fill="var(--bg-subtle)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      {/* Cat-in-toast peeking over folder */}
      <path
        d="M40 50 C39 39 42 30 51 27 C59 24 70 25 76 30 C82 35 81 44 79 50"
        fill="var(--bg-canvas)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path
        d="M48 49 C48 43 50 40 52 36 C53.5 34 55.5 35 56.5 38 C59 38 61 38 63.5 38 C64.5 35 66.5 34 68 36 C70 40 72 43 72 49"
        fill="var(--bg-surface)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <circle cx="55.5" cy="45" r="1.8" fill="var(--ink-primary)" />
      <circle cx="64.5" cy="45" r="1.8" fill="var(--ink-primary)" />
      {/* Folder front flap with terracotta crust accent */}
      <path
        d="M12 48 L108 48 L102 82 C101.5 85 99 87 96 87 L24 87 C21 87 18.5 85 18 82 Z"
        fill="var(--bg-surface)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path d="M14 52 L106 52" stroke="var(--crust-accent)" strokeWidth="3" strokeLinecap="round" />
    </svg>
  );
}

export function OfflineCatIllustration() {
  return (
    <svg width="120" height="100" viewBox="0 0 120 100" fill="none" aria-hidden="true">
      {/* Sleeping cat-in-toast */}
      <path
        d="M24 72 C23 58 24 47 26 43 C23 36 27 26 40 23 C51 21 66 23 73 28 C80 33 80 41 75 46 C78 51 78 58 75 67 L70 77 L28 76 C25 76 24 74 24 72 Z"
        fill="var(--bg-canvas)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path
        d="M36 58 C36 50 39 46 42 41 C43.5 38 46 39 47.5 43 C50 43 52 43 54.5 43 C56 39 58.5 38 60 41 C63 46 66 50 66 58 C66 67 59 71 51 71 C43 71 36 67 36 58 Z"
        fill="var(--bg-surface)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      {/* Closed sleeping eyes */}
      <path d="M43 57 Q46 60 49 57" stroke="var(--ink-primary)" strokeWidth="2.3" strokeLinecap="round" />
      <path d="M53 57 Q56 60 59 57" stroke="var(--ink-primary)" strokeWidth="2.3" strokeLinecap="round" />
      {/* Z z */}
      <path d="M84 30 L91 30 L84 38 L91 38" stroke="var(--crust-accent)" strokeWidth="2.3" strokeLinecap="round" strokeLinejoin="round" />
      <path d="M95 20 L100 20 L95 26 L100 26" stroke="var(--crust-accent)" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
      {/* Disconnected plug */}
      <path d="M86 72 L96 72 M96 66 L104 66 L104 78 L96 78 Z M104 69 L109 69 M104 75 L109 75" stroke="var(--ink-primary)" strokeWidth="2.5" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  );
}

export function NoSearchMatchesIllustration() {
  return (
    <svg width="120" height="100" viewBox="0 0 120 100" fill="none" aria-hidden="true">
      {/* Cat-in-toast */}
      <path
        d="M20 74 C19 60 20 49 22 45 C19 38 23 28 36 25 C47 23 62 25 69 30 C76 35 76 43 71 48 C74 53 74 60 71 69 L66 79 L24 78 C21 78 20 76 20 74 Z"
        fill="var(--bg-canvas)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <path
        d="M32 59 C32 51 35 47 38 42 C39.5 39 42 40 43.5 44 C46 44 48 44 50.5 44 C52 40 54.5 39 56 42 C59 47 62 51 62 59 C62 68 55 72 47 72 C39 72 32 68 32 59 Z"
        fill="var(--bg-surface)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinecap="round"
        strokeLinejoin="round"
      />
      <circle cx="42" cy="58" r="2" fill="var(--ink-primary)" />
      <circle cx="52" cy="58" r="2" fill="var(--ink-primary)" />
      {/* Magnifying glass */}
      <circle cx="84" cy="48" r="14" fill="var(--bg-surface)" stroke="var(--crust-accent)" strokeWidth="2.8" />
      <path d="M94 58 L106 70" stroke="var(--ink-primary)" strokeWidth="3.2" strokeLinecap="round" />
      <path d="M79 44 Q82 41 86 42" stroke="var(--ink-muted)" strokeWidth="2" strokeLinecap="round" />
    </svg>
  );
}

export function EmptyTrashIllustration() {
  return (
    <svg width="120" height="100" viewBox="0 0 120 100" fill="none" aria-hidden="true">
      {/* Tidy crumb-free plate */}
      <ellipse
        cx="60"
        cy="66"
        rx="42"
        ry="15"
        fill="var(--bg-surface)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
      />
      <ellipse
        cx="60"
        cy="66"
        rx="28"
        ry="9"
        fill="var(--bg-canvas)"
        stroke="var(--border-soft)"
        strokeWidth="2"
      />
      {/* Two tiny sparkles */}
      <path
        d="M40 34 L40 44 M35 39 L45 39"
        stroke="var(--crust-accent)"
        strokeWidth="2.5"
        strokeLinecap="round"
      />
      <path
        d="M82 26 L82 34 M78 30 L86 30"
        stroke="var(--crust-accent)"
        strokeWidth="2.2"
        strokeLinecap="round"
      />
      <circle cx="62" cy="40" r="2.2" fill="var(--ink-primary)" />
    </svg>
  );
}

export function ConflictToastIllustration() {
  return (
    <svg width="120" height="100" viewBox="0 0 120 100" fill="none" aria-hidden="true">
      {/* Left toast slice */}
      <path
        d="M14 68 L14 42 C14 34 22 28 34 28 C46 28 52 34 52 42 L52 68 Z"
        fill="var(--bg-canvas)"
        stroke="var(--ink-primary)"
        strokeWidth="2.5"
        strokeLinejoin="round"
      />
      {/* Right offset toast slice */}
      <path
        d="M68 74 L68 48 C68 40 76 34 88 34 C100 34 106 40 106 48 L106 74 Z"
        fill="var(--bg-surface)"
        stroke="var(--conflict-border)"
        strokeWidth="2.5"
        strokeLinejoin="round"
      />
      {/* Dashed bridge between slices */}
      <path
        d="M52 52 L68 56"
        stroke="var(--crust-accent)"
        strokeWidth="2.5"
        strokeDasharray="4 4"
        strokeLinecap="round"
      />
    </svg>
  );
}
