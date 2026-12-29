import { FormEvent, useState } from 'react';
import { KeyRound, Moon, Sun, Terminal, XCircle } from 'lucide-react';
import { api, ApiError, User } from '../api/client';
import { ResolvedTheme } from '../hooks/useTheme';
import { BrandLogo } from './BrandLogo';

export type AuthMode = 'setup' | 'login' | 'invite';

interface AuthScreensProps {
  mode: AuthMode;
  inviteToken?: string;
  hubVersion?: string;
  hostName?: string;
  initialError?: string | null;
  resolvedTheme: ResolvedTheme;
  onToggleTheme: () => void;
  onAuthenticated: (user: User) => void;
}

export function AuthScreens({
  hubVersion,
  hostName,
  initialError,
  resolvedTheme,
  onToggleTheme,
  onAuthenticated,
}: AuthScreensProps) {
  const [linkCode, setLinkCode] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(initialError ?? null);

  async function handleRedeem(e: FormEvent) {
    e.preventDefault();
    setError(null);
    const trimmed = linkCode.trim();
    if (!trimmed) {
      setError('Paste a single-use login code from `onno open` or scan a phone QR code.');
      return;
    }
    setSubmitting(true);
    try {
      const res = await api.redeemLoginLink(trimmed, 'Manual login link');
      onAuthenticated(res.user);
    } catch (err) {
      if (err instanceof ApiError) {
        setError(err.message);
      } else {
        setError('Could not reach your Onno hub. Check that Onno is running and retry.');
      }
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div className="auth-page">
      <button
        type="button"
        className="btn btn-ghost auth-theme-toggle"
        onClick={onToggleTheme}
        aria-label={resolvedTheme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'}
      >
        {resolvedTheme === 'dark' ? (
          <Sun size={18} strokeWidth={1.85} aria-hidden="true" />
        ) : (
          <Moon size={18} strokeWidth={1.85} aria-hidden="true" />
        )}
        <span>{resolvedTheme === 'dark' ? 'Light' : 'Dark'}</span>
      </button>

      <main className="paper-sheet auth-card" id="main-content">
        <div className="auth-header">
          <BrandLogo size={56} />
          <h1 className="auth-title">Open {hostName || 'Onno'}</h1>
          <p className="auth-subtitle">
            No passwords or OAuth. Open Onno with a single-use link from your terminal or scan a QR code from the host
            {hubVersion ? ` · v${hubVersion}` : ''}.
          </p>
        </div>

        <div className="setup-callout">
          <div style={{ display: 'flex', alignItems: 'center', gap: 6, marginBottom: 4 }}>
            <Terminal size={14} aria-hidden="true" />
            <strong>On this host PC:</strong>
          </div>
          Run <code>onno open</code> in your terminal to open a fresh single-use link automatically.
        </div>

        {error && (
          <div className="banner banner-error" role="alert">
            <div className="banner-body">
              <XCircle size={18} strokeWidth={1.85} aria-hidden="true" style={{ flexShrink: 0, marginTop: 2 }} />
              <div>
                <span className="banner-title">Could not open session</span>
                <p className="banner-text">{error}</p>
              </div>
            </div>
          </div>
        )}

        <form className="auth-form" onSubmit={handleRedeem} noValidate>
          <div className="field">
            <label htmlFor="login-link-code" className="field-label">
              Single-use link code
            </label>
            <input
              id="login-link-code"
              className="input mono-ui"
              autoComplete="off"
              placeholder="Paste code from onno open --no-browser"
              value={linkCode}
              onChange={(e) => setLinkCode(e.target.value)}
            />
          </div>

          <button type="submit" className="btn btn-primary" disabled={submitting} style={{ width: '100%' }}>
            <KeyRound size={15} aria-hidden="true" />
            {submitting ? 'Opening...' : 'Open drive'}
          </button>
        </form>
      </main>
    </div>
  );
}
