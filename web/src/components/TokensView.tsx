import { FormEvent, useCallback, useEffect, useState } from 'react';
import { Check, Copy, KeyRound, Plus, ShieldAlert, Trash2, X } from 'lucide-react';
import { api, FolderGrant, TokenRecord, User } from '../api/client';
import { formatRelativeTime, normalizePath } from '../utils/format';
import { ActorStamp, StatusChip } from './StatusChip';

type ExpiryChoice = '1h' | '24h' | '30d' | 'never';

const EXPIRY_SECONDS: Record<Exclude<ExpiryChoice, 'never'>, number> = {
  '1h': 3600,
  '24h': 86400,
  '30d': 30 * 86400,
};

function formatExpiry(expiresAt?: string): string {
  if (!expiresAt) return 'Never';
  const target = new Date(expiresAt).getTime();
  if (Number.isNaN(target)) return '—';
  const diffSec = Math.floor((target - Date.now()) / 1000);
  if (diffSec <= 0) return 'Expired';
  if (diffSec < 3600) return `In ${Math.max(1, Math.ceil(diffSec / 60))}m`;
  if (diffSec < 86400) return `In ${Math.ceil(diffSec / 3600)}h`;
  return `In ${Math.ceil(diffSec / 86400)}d`;
}

function scopeText(grants: FolderGrant[]): string {
  if (!grants || grants.length === 0) return '/';
  return grants.map((g) => g.path_prefix || '/').join(', ');
}

function accessLabel(grants: FolderGrant[]): 'Read-write' | 'Read-only' {
  return grants?.some((g) => g.mode === 'write') ? 'Read-write' : 'Read-only';
}

interface TokensViewProps {
  currentUser: User;
}

export function TokensView({ currentUser }: TokensViewProps) {
  const [tokens, setTokens] = useState<TokenRecord[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  // One-time reveal token held ONLY in React state; cleared on dismiss/unmount/reload.
  const [revealedToken, setRevealedToken] = useState<{ label: string; value: string } | null>(null);
  const [copiedReveal, setCopiedReveal] = useState(false);

  const [createOpen, setCreateOpen] = useState(false);
  const [revokeTarget, setRevokeTarget] = useState<TokenRecord | null>(null);
  const [revoking, setRevoking] = useState(false);

  const loadTokens = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await api.listTokens();
      setTokens((res.tokens ?? []).filter((t) => !t.revoked_at));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load access tokens.');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadTokens();
    return () => {
      // Ensure one-time secret is cleared on unmount
      setRevealedToken(null);
    };
  }, [loadTokens]);

  useEffect(() => {
    if (!revokeTarget) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !revoking) setRevokeTarget(null);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [revokeTarget, revoking]);

  async function handleConfirmRevoke() {
    if (!revokeTarget) return;
    setRevoking(true);
    setError(null);
    try {
      await api.revokeToken(revokeTarget.id);
      const label = revokeTarget.label || revokeTarget.device_name || revokeTarget.id;
      setRevokeTarget(null);
      setNotice(`Revoked token "${label}" immediately.`);
      await loadTokens();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to revoke token.');
    } finally {
      setRevoking(false);
    }
  }

  return (
    <section aria-label="Access Tokens" className="section-stack">
      <div className="page-header" style={{ marginBottom: 0 }}>
        <div>
          <h1 className="page-title">Access Tokens</h1>
          <p className="field-hint" style={{ marginTop: 4 }}>
            Create folder-scoped read-only or read-write bearer tokens for scripts, CLI automation, and AI agents.
          </p>
        </div>
        <button
          type="button"
          className="btn btn-primary"
          onClick={() => setCreateOpen(true)}
        >
          <Plus size={16} strokeWidth={1.85} aria-hidden="true" />
          <span>Create token</span>
        </button>
      </div>

      {/* One-Time Reveal Banner (--syncing-bg via .banner-warn) */}
      {revealedToken && (
        <div className="banner banner-warn" role="status" data-testid="token-reveal-banner" style={{ marginBottom: 0 }}>
          <div className="banner-body">
            <ShieldAlert size={18} strokeWidth={1.85} aria-hidden="true" />
            <div style={{ minWidth: 0, flex: 1 }}>
              <span className="banner-title">
                Copy this token now ({revealedToken.label})
              </span>
              <p className="banner-text">
                You won&apos;t be able to view it again after you dismiss this banner, navigate away, or reload.
              </p>
              <div className="token-reveal-box">
                <span data-testid="revealed-bearer-token">{revealedToken.value}</span>
                <div className="inline-actions">
                  <button
                    type="button"
                    className="btn btn-sm btn-primary"
                    onClick={() => {
                      void navigator.clipboard
                        .writeText(revealedToken.value)
                        .then(() => setCopiedReveal(true))
                        .catch(() => {});
                    }}
                  >
                    {copiedReveal ? (
                      <>
                        <Check size={14} strokeWidth={1.85} aria-hidden="true" />
                        <span>Copied</span>
                      </>
                    ) : (
                      <>
                        <Copy size={14} strokeWidth={1.85} aria-hidden="true" />
                        <span>Copy</span>
                      </>
                    )}
                  </button>
                  <button
                    type="button"
                    className="btn btn-sm"
                    onClick={() => {
                      setRevealedToken(null);
                      setCopiedReveal(false);
                    }}
                  >
                    Dismiss
                  </button>
                </div>
              </div>
            </div>
          </div>
        </div>
      )}

      {notice && (
        <div className="banner banner-info" role="status" style={{ marginBottom: 0 }}>
          <div className="banner-body">
            <span className="banner-title">{notice}</span>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => setNotice(null)}>
            Dismiss
          </button>
        </div>
      )}

      {error && (
        <div className="banner banner-error" role="alert" style={{ marginBottom: 0 }}>
          <div className="banner-body">
            <div>
              <span className="banner-title">Token action failed</span>
              <p className="banner-text">{error}</p>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => void loadTokens()}>
            Retry
          </button>
        </div>
      )}

      <div className="paper-sheet">
        <div className="sheet-header">
          <h2 className="sheet-title">
            <KeyRound size={18} strokeWidth={1.85} aria-hidden="true" />
            <span>Active Tokens</span>
            <span className="mono-num">({tokens.length})</span>
          </h2>
          <span className="field-hint">Tokens are stored as SHA-256 hashes only.</span>
        </div>

        {loading ? (
          <div className="sheet-body">
            <p className="field-hint">Loading tokens…</p>
          </div>
        ) : tokens.length === 0 ? (
          <div className="empty-state" style={{ padding: '32px 20px' }}>
            <h3>No active access tokens</h3>
            <p>Create a folder-scoped token for an agent, CLI script, or backup job.</p>
            <button
              type="button"
              className="btn btn-primary"
              style={{ marginTop: 8 }}
              onClick={() => setCreateOpen(true)}
            >
              <Plus size={15} strokeWidth={1.85} aria-hidden="true" />
              <span>Create token</span>
            </button>
          </div>
        ) : (
          <table className="file-table" aria-label="Active access tokens">
            <thead>
              <tr>
                <th>Label</th>
                <th>Owner / Actor</th>
                <th>Folder Scope</th>
                <th>Access</th>
                <th>Created</th>
                <th>Expires</th>
                <th style={{ textAlign: 'right' }}>Actions</th>
              </tr>
            </thead>
            <tbody>
              {tokens.map((tok) => (
                <tr key={tok.id}>
                  <td>
                    <div style={{ fontWeight: 600 }}>{tok.label || tok.device_name || 'Token'}</div>
                    <span className="field-hint mono-num">{tok.token_type}</span>
                  </td>
                  <td>
                    <ActorStamp
                      authorType={tok.actor_type}
                      authorName={tok.actor_name || currentUser.username}
                      deviceName={
                        tok.token_type === 'agent'
                          ? 'MCP'
                          : tok.device_name || tok.token_type.toUpperCase()
                      }
                    />
                  </td>
                  <td>
                    <span className="scope-pill">{scopeText(tok.grants)}</span>
                  </td>
                  <td>
                    <StatusChip
                      kind={accessLabel(tok.grants) === 'Read-write' ? 'syncing' : 'cloud'}
                      label={accessLabel(tok.grants)}
                    />
                  </td>
                  <td className="mono-num" title={tok.created_at}>
                    {formatRelativeTime(tok.created_at)}
                  </td>
                  <td className="mono-num">{formatExpiry(tok.expires_at)}</td>
                  <td style={{ textAlign: 'right' }}>
                    <button
                      type="button"
                      className="btn btn-sm btn-danger"
                      onClick={() => setRevokeTarget(tok)}
                    >
                      <Trash2 size={14} strokeWidth={1.85} aria-hidden="true" />
                      <span>Revoke</span>
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {createOpen && (
        <CreateTokenModal
          defaultActorName={currentUser.username}
          onClose={() => setCreateOpen(false)}
          onCreated={(label, bearerToken) => {
            setCreateOpen(false);
            setCopiedReveal(false);
            setRevealedToken({ label, value: bearerToken });
            void loadTokens();
          }}
        />
      )}

      {revokeTarget && (
        <div
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="revoke-token-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !revoking) setRevokeTarget(null);
          }}
        >
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="revoke-token-title" className="modal-title">
                Revoke access token?
              </h2>
              <button
                type="button"
                className="btn btn-ghost"
                onClick={() => !revoking && setRevokeTarget(null)}
                aria-label="Close dialog"
              >
                <X size={18} strokeWidth={1.85} aria-hidden="true" />
              </button>
            </div>
            <p className="banner-text" style={{ marginBottom: 16 }}>
              Revoking <strong>{revokeTarget.label || revokeTarget.id}</strong> immediately invalidates all API, CLI, sync, and MCP requests using this token.
            </p>
            <div className="modal-actions">
              <button
                type="button"
                className="btn"
                onClick={() => setRevokeTarget(null)}
                disabled={revoking}
              >
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-danger"
                onClick={() => void handleConfirmRevoke()}
                disabled={revoking}
              >
                {revoking ? 'Revoking…' : 'Revoke token'}
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}

/* ---------------- Create Token Modal ---------------- */

function CreateTokenModal({
  defaultActorName,
  onClose,
  onCreated,
}: {
  defaultActorName: string;
  onClose: () => void;
  onCreated: (label: string, bearerToken: string) => void;
}) {
  const [label, setLabel] = useState('');
  const [tokenType, setTokenType] = useState<'api' | 'agent'>('api');
  const [actorName, setActorName] = useState('');
  const [folderScope, setFolderScope] = useState('/');
  const [mode, setMode] = useState<'read' | 'write'>('read');
  const [expiry, setExpiry] = useState<ExpiryChoice>('30d');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !submitting) onClose();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose, submitting]);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    const trimmedLabel = label.trim();
    if (!trimmedLabel) {
      setError('Please enter a token label.');
      return;
    }
    const normScope = normalizePath(folderScope || '/');
    const resolvedActorType = tokenType === 'agent' ? 'agent' : 'person';
    const resolvedActorName =
      actorName.trim() || (tokenType === 'agent' ? trimmedLabel : defaultActorName);

    setSubmitting(true);
    setError(null);
    try {
      const res = await api.createToken({
        label: trimmedLabel,
        token_type: tokenType,
        actor_type: resolvedActorType,
        actor_name: resolvedActorName,
        grants: [{ path_prefix: normScope, mode }],
        ...(expiry === 'never'
          ? { never_expires: true }
          : { expires_in_seconds: EXPIRY_SECONDS[expiry] }),
      });
      onCreated(trimmedLabel, res.bearer_token);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to create token.');
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div
      className="modal-scrim"
      role="dialog"
      aria-modal="true"
      aria-labelledby="create-token-title"
      onClick={(e) => {
        if (e.target === e.currentTarget && !submitting) onClose();
      }}
    >
      <div className="paper-sheet modal-card">
        <div className="modal-head">
          <h2 id="create-token-title" className="modal-title">
            Create access token
          </h2>
          <button
            type="button"
            className="btn btn-ghost"
            onClick={() => !submitting && onClose()}
            aria-label="Close dialog"
          >
            <X size={18} strokeWidth={1.85} aria-hidden="true" />
          </button>
        </div>

        <form onSubmit={handleSubmit} className="auth-form" noValidate>
          <div className="field">
            <label className="field-label" htmlFor="token-label-input">
              Label
            </label>
            <input
              id="token-label-input"
              className="input"
              type="text"
              value={label}
              onChange={(e) => setLabel(e.target.value)}
              placeholder="e.g. CI Deploy Bot or Sandbox Run 42"
              required
              autoFocus
            />
          </div>

          <div className="form-grid-2">
            <div className="field">
              <span className="field-label">Token type</span>
              <div className="segmented" role="radiogroup" aria-label="Token type">
                <button
                  type="button"
                  role="radio"
                  aria-checked={tokenType === 'api'}
                  className={tokenType === 'api' ? 'active' : ''}
                  onClick={() => setTokenType('api')}
                >
                  API / CLI
                </button>
                <button
                  type="button"
                  role="radio"
                  aria-checked={tokenType === 'agent'}
                  className={tokenType === 'agent' ? 'active' : ''}
                  onClick={() => setTokenType('agent')}
                >
                  Agent
                </button>
              </div>
            </div>

            <div className="field">
              <span className="field-label">Access</span>
              <div className="segmented" role="radiogroup" aria-label="Token access">
                <button
                  type="button"
                  role="radio"
                  aria-checked={mode === 'read'}
                  className={mode === 'read' ? 'active' : ''}
                  onClick={() => setMode('read')}
                >
                  Read-only
                </button>
                <button
                  type="button"
                  role="radio"
                  aria-checked={mode === 'write'}
                  className={mode === 'write' ? 'active' : ''}
                  onClick={() => setMode('write')}
                >
                  Read-write
                </button>
              </div>
            </div>
          </div>

          <div className="field">
            <label className="field-label" htmlFor="token-actor-input">
              Actor name (optional)
            </label>
            <input
              id="token-actor-input"
              className="input"
              type="text"
              value={actorName}
              onChange={(e) => setActorName(e.target.value)}
              placeholder={tokenType === 'agent' ? 'e.g. Codex' : defaultActorName}
            />
          </div>

          <div className="form-grid-2">
            <div className="field">
              <label className="field-label" htmlFor="token-scope-input">
                Folder scope
              </label>
              <input
                id="token-scope-input"
                className="input input-mono"
                type="text"
                value={folderScope}
                onChange={(e) => setFolderScope(e.target.value)}
                placeholder="/jobs/run-42"
              />
            </div>

            <div className="field">
              <label className="field-label" htmlFor="token-expiry-select">
                Expires
              </label>
              <select
                id="token-expiry-select"
                className="input"
                value={expiry}
                onChange={(e) => setExpiry(e.target.value as ExpiryChoice)}
              >
                <option value="1h">1 hour</option>
                <option value="24h">24 hours</option>
                <option value="30d">30 days</option>
                <option value="never">Never</option>
              </select>
            </div>
          </div>

          {error && (
            <span className="field-error" role="alert">
              {error}
            </span>
          )}

          <div className="modal-actions">
            <button type="button" className="btn" onClick={onClose} disabled={submitting}>
              Cancel
            </button>
            <button type="submit" className="btn btn-primary" disabled={submitting}>
              {submitting ? 'Creating…' : 'Create token'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
