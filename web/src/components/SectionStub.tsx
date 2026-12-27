import { Clock, EyeOff, KeyRound, MonitorSmartphone, Settings, Trash2 } from 'lucide-react';
import { ThemePreference } from '../hooks/useTheme';

export type NavSection =
  | 'files'
  | 'history'
  | 'trash'
  | 'ignored'
  | 'devices'
  | 'tokens'
  | 'settings';

interface SectionStubProps {
  section: Exclude<NavSection, 'files'>;
  themePreference: ThemePreference;
  onChangeTheme: (pref: ThemePreference) => void;
  hubVersion?: string;
  onBackToFiles: () => void;
}

const META: Record<
  Exclude<NavSection, 'files'>,
  { title: string; subtitle: string; note: string; icon: typeof Clock }
> = {
  history: {
    title: 'Version History',
    subtitle: '90-day revision timeline with Human and Agent ink stamps.',
    note: 'Full revision preview, diff compare, and one-click restore arrive in ticket T-10.',
    icon: Clock,
  },
  trash: {
    title: 'Trash',
    subtitle: 'Deleted files are kept for 90 days before automatic removal.',
    note: 'Trash listing, restore, and admin permanent delete arrive in ticket T-10.',
    icon: Trash2,
  },
  ignored: {
    title: 'Ignored Files',
    subtitle: 'Transparent view of .onnoignore and default ignore rules (.git, node_modules, temp files).',
    note: 'Rule editor and per-folder opt-in controls arrive in ticket T-11.',
    icon: EyeOff,
  },
  devices: {
    title: 'Devices & Agents',
    subtitle: 'Manage synced desktop devices, selective sync folders, and MCP agents.',
    note: 'Connect-code generator, selective sync tree, and MCP agent setup arrive in ticket T-11.',
    icon: MonitorSmartphone,
  },
  tokens: {
    title: 'Access Tokens',
    subtitle: 'Folder-scoped read-only and read-write tokens for agents and scripts.',
    note: 'Token creation, one-time reveal banner, and immediate revocation arrive in ticket T-11.',
    icon: KeyRound,
  },
  settings: {
    title: 'Settings',
    subtitle: 'Appearance, hub storage limits, member invites, and sync information.',
    note: 'Admin storage limits and member invite generator arrive in ticket T-11.',
    icon: Settings,
  },
};

export function SectionStub({
  section,
  themePreference,
  onChangeTheme,
  hubVersion,
  onBackToFiles,
}: SectionStubProps) {
  const info = META[section];
  const Icon = info.icon;

  return (
    <section aria-label={info.title}>
      <div className="page-header">
        <div>
          <h1 className="page-title">{info.title}</h1>
          <p className="field-hint" style={{ marginTop: 4 }}>
            {info.subtitle}
          </p>
        </div>
        <button type="button" className="btn" onClick={onBackToFiles}>
          Back to Files
        </button>
      </div>

      {section === 'settings' && (
        <div className="paper-sheet" style={{ padding: 22, marginBottom: 18 }}>
          <h2
            style={{
              fontFamily: 'var(--font-display)',
              fontSize: 20,
              fontWeight: 600,
              marginBottom: 8,
            }}
          >
            Appearance
          </h2>
          <p className="banner-text" style={{ marginBottom: 14 }}>
            Choose how Onno looks on this browser. Stored locally in your browser preferences.
          </p>
          <div className="segmented" role="radiogroup" aria-label="Theme preference">
            {(['light', 'dark', 'system'] as ThemePreference[]).map((opt) => (
              <button
                key={opt}
                type="button"
                role="radio"
                aria-checked={themePreference === opt}
                className={themePreference === opt ? 'active' : ''}
                onClick={() => onChangeTheme(opt)}
              >
                {opt.charAt(0).toUpperCase() + opt.slice(1)}
              </button>
            ))}
          </div>
          {hubVersion && (
            <p className="mono-num" style={{ marginTop: 16 }}>
              Hub version: v{hubVersion} · Apache-2.0
            </p>
          )}
        </div>
      )}

      <div className="paper-sheet empty-state">
        <span className="file-icon folder" style={{ width: 44, height: 44 }} aria-hidden="true">
          <Icon size={20} strokeWidth={1.85} />
        </span>
        <h2>{info.title}</h2>
        <p>{info.note}</p>
      </div>
    </section>
  );
}
