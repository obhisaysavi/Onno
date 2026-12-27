import { FormEvent, useState } from 'react';
import { Eye, EyeOff, Moon, Sun, XCircle } from 'lucide-react';
import { api, ApiError, User } from '../api/client';
import { ResolvedTheme } from '../hooks/useTheme';
import { BrandLogo } from './BrandLogo';

export type AuthMode = 'setup' | 'login' | 'invite';

interface AuthScreensProps {
  mode: AuthMode;
  inviteToken?: string;
  hubVersion?: string;
  resolvedTheme: ResolvedTheme;
  onToggleTheme: () => void;
  onAuthenticated: (user: User) => void;
}

export function AuthScreens({
  mode,
  inviteToken = '',
  hubVersion,
  resolvedTheme,
  onToggleTheme,
  onAuthenticated,
}: AuthScreensProps) {
  const [setupCode, setSetupCode] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const isPasswordTooShort = (mode === 'setup' || mode === 'invite') && password.length > 0 && password.length < 12;

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    setError(null);

    const trimmedUser = username.trim();
    if (!trimmedUser) {
      setError('Please enter a username.');
      return;
    }
    if ((mode === 'setup' || mode === 'invite') && password.length < 12) {
      setError('Password must be at least 12 characters long.');
      return;
    }
    if (mode === 'setup' && !setupCode.trim()) {
      setError('Please enter the one-time setup code printed by your hub.');
      return;
    }

    setSubmitting(true);
    try {
      if (mode === 'setup') {
        const res = await api.setupAdmin({
          setup_code: setupCode.trim(),
          username: trimmedUser,
          password,
        });
        if (displayName.trim()) {
          try {
            localStorage.setItem('onno-display-name', displayName.trim());
          } catch {
            // ignore
          }
        }
        onAuthenticated(res.user);
      } else if (mode === 'invite') {
        const res = await api.acceptInvite({
          token: inviteToken.trim(),
          username: trimmedUser,
          password,
        });
        if (displayName.trim()) {
          try {
            localStorage.setItem('onno-display-name', displayName.trim());
          } catch {
            // ignore
          }
        }
        onAuthenticated(res.user);
      } else {
        const res = await api.login({ username: trimmedUser, password });
        onAuthenticated(res.user);
      }
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.code === 'invalid_setup_code') {
          setError('That setup code was not recognized. Check your hub terminal or Docker logs.');
        } else if (err.code === 'unauthorized') {
          setError('Incorrect username or password. Please try again.');
        } else if (err.code === 'invite_invalid') {
          setError('This invite link is invalid, expired, or has already been used.');
        } else {
          setError(err.message);
        }
      } else {
        setError('Could not reach your Onno hub. Check that the hub is running and retry.');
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
          <h1 className="auth-title">
            {mode === 'setup' && 'Set up your Onno hub'}
            {mode === 'login' && 'Sign in to Onno'}
            {mode === 'invite' && 'Accept hub invite'}
          </h1>
          <p className="auth-subtitle">
            {mode === 'setup' && 'Create your admin account to start syncing devices and agents.'}
            {mode === 'login' &&
              `Self-hosted shared drive${hubVersion ? ` · v${hubVersion}` : ''}`}
            {mode === 'invite' && 'You were invited to join this Onno hub. Choose your account details below.'}
          </p>
        </div>

        {mode === 'setup' && (
          <div className="setup-callout">
            Find your one-time setup code printed in your hub terminal or Docker logs (
            <code>One-time setup code: ...</code>).
          </div>
        )}

        {error && (
          <div className="banner banner-error" role="alert">
            <div className="banner-body">
              <XCircle size={18} strokeWidth={1.85} aria-hidden="true" style={{ flexShrink: 0, marginTop: 2 }} />
              <div>
                <span className="banner-title">Could not continue</span>
                <p className="banner-text">{error}</p>
              </div>
            </div>
          </div>
        )}

        <form className="auth-form" onSubmit={handleSubmit} noValidate>
          {mode === 'setup' && (
            <div className="field">
              <label className="field-label" htmlFor="setup-code">
                Setup code
              </label>
              <input
                id="setup-code"
                name="setup_code"
                className="input input-mono"
                type="text"
                autoComplete="one-time-code"
                placeholder="Paste one-time setup code"
                value={setupCode}
                onChange={(e) => setSetupCode(e.target.value)}
                required
              />
            </div>
          )}

          {(mode === 'setup' || mode === 'invite') && (
            <div className="field">
              <label className="field-label" htmlFor="display-name">
                Your name
              </label>
              <input
                id="display-name"
                name="display_name"
                className="input"
                type="text"
                autoComplete="name"
                placeholder="e.g. Avi"
                value={displayName}
                onChange={(e) => setDisplayName(e.target.value)}
              />
            </div>
          )}

          <div className="field">
            <label className="field-label" htmlFor="username">
              Username
            </label>
            <input
              id="username"
              name="username"
              className="input"
              type="text"
              autoComplete="username"
              placeholder="e.g. avi"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              required
            />
          </div>

          <div className="field">
            <label className="field-label" htmlFor="password">
              Password
            </label>
            <div className="input-wrap">
              <input
                id="password"
                name="password"
                className={`input${isPasswordTooShort ? ' input-invalid' : ''}`}
                type={showPassword ? 'text' : 'password'}
                autoComplete={mode === 'login' ? 'current-password' : 'new-password'}
                placeholder={mode === 'login' ? 'Enter your password' : 'At least 12 characters'}
                aria-describedby={mode !== 'login' ? 'password-hint' : undefined}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                required
              />
              <button
                type="button"
                className="input-action"
                onClick={() => setShowPassword((prev) => !prev)}
                aria-label={showPassword ? 'Hide password' : 'Show password'}
              >
                {showPassword ? (
                  <EyeOff size={16} strokeWidth={1.85} aria-hidden="true" />
                ) : (
                  <Eye size={16} strokeWidth={1.85} aria-hidden="true" />
                )}
              </button>
            </div>
            {mode !== 'login' && (
              <span
                id="password-hint"
                className={isPasswordTooShort ? 'field-error' : 'field-hint'}
              >
                Minimum 12 characters required.
              </span>
            )}
          </div>

          <button type="submit" className="btn btn-primary" disabled={submitting} style={{ marginTop: 4 }}>
            {submitting
              ? 'Working…'
              : mode === 'setup'
                ? 'Create admin account'
                : mode === 'invite'
                  ? 'Join hub'
                  : 'Sign in'}
          </button>
        </form>
      </main>
    </div>
  );
}
