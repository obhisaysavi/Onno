import { FormEvent, useCallback, useEffect, useState } from 'react';
import {
  Bot,
  Check,
  Clock,
  Copy,
  FolderTree,
  Laptop,
  Plus,
  RefreshCw,
  ShieldAlert,
  Trash2,
  X,
} from 'lucide-react';
import {
  api,
  CreateConnectCodeResponse,
  FolderGrant,
  TokenRecord,
} from '../api/client';
import { formatRelativeTime, normalizePath } from '../utils/format';
import { ActorStamp, StatusChip } from './StatusChip';

type ExpiryChoice = '1h' | '24h' | '30d' | 'never';

const EXPIRY_SECONDS: Record<Exclude<ExpiryChoice, 'never'>, number> = {
  '1h': 3600,
  '24h': 86400,
  '30d': 30 * 86400,
};

function formatExpiryCountdown(expiresAt?: string): string {
  if (!expiresAt) return 'Never expires';
  const target = new Date(expiresAt).getTime();
  if (Number.isNaN(target)) return '—';
  const diffSec = Math.floor((target - Date.now()) / 1000);
  if (diffSec <= 0) return 'Expired';
  if (diffSec < 3600) return `Expires in ${Math.max(1, Math.ceil(diffSec / 60))}m`;
  if (diffSec < 86400) return `Expires in ${Math.ceil(diffSec / 3600)}h`;
  return `Expires in ${Math.ceil(diffSec / 86400)}d`;
}

function formatGrantScope(grants: FolderGrant[]): string {
  if (!grants || grants.length === 0) return '/';
  return grants.map((g) => g.path_prefix || '/').join(', ');
}

function formatGrantAccess(grants: FolderGrant[]): 'Read-write' | 'Read-only' {
  if (grants?.some((g) => g.mode === 'write')) return 'Read-write';
  return 'Read-only';
}

async function copyText(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    return false;
  }
}

async function discoverHubFolders(): Promise<string[]> {
  const found = new Set<string>(['/']);
  try {
    const rootRes = await api.listEntries('/', undefined, 100);
    const topDirs = (rootRes.entries ?? []).filter((e) => e.is_dir);
    for (const dir of topDirs) {
      found.add(dir.path_nfc);
      try {
        const subRes = await api.listEntries(dir.path_nfc, undefined, 100);
        for (const sub of subRes.entries ?? []) {
          if (sub.is_dir) found.add(sub.path_nfc);
        }
      } catch {
        // ignore unreadable subfolder
      }
    }
  } catch {
    // ignore listing error
  }
  return Array.from(found).sort((a, b) => a.localeCompare(b));
}

export function DevicesAgentsView() {
  const [tokens, setTokens] = useState<TokenRecord[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  const [connectDeviceOpen, setConnectDeviceOpen] = useState(false);
  const [connectAgentOpen, setConnectAgentOpen] = useState(false);
  const [syncModalDevice, setSyncModalDevice] = useState<TokenRecord | null>(null);
  const [revokeTarget, setRevokeTarget] = useState<TokenRecord | null>(null);
  const [revoking, setRevoking] = useState(false);

  const loadTokens = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await api.listTokens();
      setTokens((res.tokens ?? []).filter((t) => !t.revoked_at));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load devices and agents.');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadTokens();
  }, [loadTokens]);

  useEffect(() => {
    if (!revokeTarget) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !revoking) setRevokeTarget(null);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [revokeTarget, revoking]);

  const devices = tokens.filter((t) => t.token_type === 'device');
  const agents = tokens.filter((t) => t.token_type === 'agent');

  async function handleConfirmRevoke() {
    if (!revokeTarget) return;
    setRevoking(true);
    setError(null);
    try {
      await api.revokeToken(revokeTarget.id);
      const name = revokeTarget.device_name || revokeTarget.label || revokeTarget.actor_name;
      setRevokeTarget(null);
      setNotice(
        revokeTarget.token_type === 'device'
          ? `Disconnected ${name}. Its device token was revoked immediately.`
          : `Revoked agent token "${name}".`,
      );
      await loadTokens();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not revoke token.');
    } finally {
      setRevoking(false);
    }
  }

  return (
    <section aria-label="Devices and Agents" className="section-stack">
      <div className="page-header" style={{ marginBottom: 0 }}>
        <div>
          <h1 className="page-title">Devices &amp; Agents</h1>
          <p className="field-hint" style={{ marginTop: 4 }}>
            Pair desktop devices with single-use connect codes and grant folder-scoped access to MCP agents.
          </p>
        </div>
        <div className="inline-actions">
          <button
            type="button"
            className="btn"
            onClick={() => setConnectDeviceOpen(true)}
          >
            <Laptop size={16} strokeWidth={1.85} aria-hidden="true" />
            <span>Connect device</span>
          </button>
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => setConnectAgentOpen(true)}
          >
            <Bot size={16} strokeWidth={1.85} aria-hidden="true" />
            <span>Connect MCP agent</span>
          </button>
        </div>
      </div>

      {notice && (
        <div className="banner banner-info" role="status" style={{ marginBottom: 0 }}>
          <div className="banner-body">
            <div>
              <span className="banner-title">{notice}</span>
            </div>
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
              <span className="banner-title">Could not update devices or agents</span>
              <p className="banner-text">{error}</p>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => void loadTokens()}>
            Retry
          </button>
        </div>
      )}

      {/* Your Devices */}
      <div className="paper-sheet">
        <div className="sheet-header">
          <h2 className="sheet-title">
            <Laptop size={18} strokeWidth={1.85} aria-hidden="true" />
            <span>Your Devices</span>
            <span className="mono-num">({devices.length})</span>
          </h2>
          <span className="field-hint">
            Unchecked selective-sync folders remain available via mount &amp; web.
          </span>
        </div>

        {loading ? (
          <div className="sheet-body">
            <p className="field-hint">Loading connected devices…</p>
          </div>
        ) : devices.length === 0 ? (
          <div className="empty-state" style={{ padding: '32px 20px' }}>
            <h3>No desktop devices connected yet</h3>
            <p>
              Generate a single-use 10-minute code to pair Windows, macOS, or Linux with{' '}
              <code className="doc-inline-code">onno connect</code>.
            </p>
            <button
              type="button"
              className="btn btn-primary"
              style={{ marginTop: 8 }}
              onClick={() => setConnectDeviceOpen(true)}
            >
              <Plus size={15} strokeWidth={1.85} aria-hidden="true" />
              <span>Connect device</span>
            </button>
          </div>
        ) : (
          <table className="file-table" aria-label="Connected desktop devices">
            <thead>
              <tr>
                <th>Device</th>
                <th>Mode</th>
                <th>Status</th>
                <th>Last seen</th>
                <th style={{ textAlign: 'right' }}>Actions</th>
              </tr>
            </thead>
            <tbody>
              {devices.map((dev) => {
                const modeLabel =
                  dev.client_mode === 'mount'
                    ? 'Virtual mount'
                    : dev.client_mode === 'sync'
                      ? 'Sync folder'
                      : 'Paired (not yet synced)';
                const statusKind = dev.online ? 'synced' : 'cloud';
                const statusLabel = dev.online
                  ? 'Online'
                  : dev.last_seen_at
                    ? 'Idle'
                    : 'Waiting for first sync';
                const activityTs = dev.last_seen_at || dev.created_at;
                return (
                <tr key={dev.id}>
                  <td>
                    <div style={{ fontWeight: 600 }}>
                      {dev.device_name || dev.label || 'Unnamed device'}
                    </div>
                    <div className="field-hint mono-num">{formatGrantScope(dev.grants)}</div>
                  </td>
                  <td>
                    <span className="scope-pill">{modeLabel}</span>
                  </td>
                  <td>
                    <StatusChip kind={statusKind} label={statusLabel} />
                  </td>
                  <td className="mono-num" title={activityTs}>
                    {formatRelativeTime(activityTs)}
                  </td>
                  <td style={{ textAlign: 'right' }}>
                    <div className="inline-actions" style={{ justifyContent: 'flex-end' }}>
                      <button
                        type="button"
                        className="btn btn-sm"
                        onClick={() => setSyncModalDevice(dev)}
                      >
                        <FolderTree size={14} strokeWidth={1.85} aria-hidden="true" />
                        <span>Selective sync</span>
                      </button>
                      <button
                        type="button"
                        className="btn btn-sm btn-danger"
                        onClick={() => setRevokeTarget(dev)}
                      >
                        <Trash2 size={14} strokeWidth={1.85} aria-hidden="true" />
                        <span>Disconnect</span>
                      </button>
                    </div>
                  </td>
                </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>

      {/* Connected Agents */}
      <div className="paper-sheet">
        <div className="sheet-header">
          <h2 className="sheet-title">
            <Bot size={18} strokeWidth={1.85} aria-hidden="true" />
            <span>Connected Agents</span>
            <span className="mono-num">({agents.length})</span>
          </h2>
          <span className="field-hint">
            Folder-scoped MCP agents (Streamable HTTP <code className="doc-inline-code">/mcp</code> &amp; stdio).
          </span>
        </div>

        {loading ? (
          <div className="sheet-body">
            <p className="field-hint">Loading connected agents…</p>
          </div>
        ) : agents.length === 0 ? (
          <div className="empty-state" style={{ padding: '32px 20px' }}>
            <h3>No MCP agents connected</h3>
            <p>
              Create a folder-scoped agent token to get ready-to-paste Claude Code stdio and Streamable HTTP configs.
            </p>
            <button
              type="button"
              className="btn btn-primary"
              style={{ marginTop: 8 }}
              onClick={() => setConnectAgentOpen(true)}
            >
              <Plus size={15} strokeWidth={1.85} aria-hidden="true" />
              <span>Connect MCP agent</span>
            </button>
          </div>
        ) : (
          <table className="file-table" aria-label="Connected MCP agents">
            <thead>
              <tr>
                <th>Agent</th>
                <th>Folder Scope</th>
                <th>Access</th>
                <th>Expiry</th>
                <th style={{ textAlign: 'right' }}>Actions</th>
              </tr>
            </thead>
            <tbody>
              {agents.map((ag) => (
                <tr key={ag.id}>
                  <td>
                    <div style={{ display: 'flex', flexDirection: 'column', gap: 4, alignItems: 'flex-start' }}>
                      <ActorStamp
                        authorType="agent"
                        authorName={ag.actor_name || ag.label}
                        deviceName="MCP"
                      />
                      <span className="field-hint">{ag.label}</span>
                    </div>
                  </td>
                  <td>
                    <span className="scope-pill">{formatGrantScope(ag.grants)}</span>
                  </td>
                  <td>
                    <StatusChip
                      kind={formatGrantAccess(ag.grants) === 'Read-write' ? 'syncing' : 'cloud'}
                      label={formatGrantAccess(ag.grants)}
                    />
                  </td>
                  <td className="mono-num">{formatExpiryCountdown(ag.expires_at)}</td>
                  <td style={{ textAlign: 'right' }}>
                    <button
                      type="button"
                      className="btn btn-sm btn-danger"
                      onClick={() => setRevokeTarget(ag)}
                    >
                      Revoke
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {connectDeviceOpen && (
        <ConnectDeviceModal
          onClose={() => {
            setConnectDeviceOpen(false);
            void loadTokens();
          }}
        />
      )}

      {connectAgentOpen && (
        <ConnectAgentModal
          onClose={() => {
            setConnectAgentOpen(false);
            void loadTokens();
          }}
          onCreated={() => {
            void loadTokens();
          }}
        />
      )}

      {syncModalDevice && (
        <SelectiveSyncModal
          device={syncModalDevice}
          onClose={() => setSyncModalDevice(null)}
          onSaved={(count) => {
            const devName = syncModalDevice.device_name || syncModalDevice.label;
            setNotice(
              count === 0
                ? `Updated selective sync for ${devName}: syncing all permitted folders.`
                : `Updated selective sync for ${devName}: ${count} folder(s) selected.`,
            );
            setSyncModalDevice(null);
          }}
        />
      )}

      {revokeTarget && (
        <div
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="revoke-device-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !revoking) setRevokeTarget(null);
          }}
        >
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="revoke-device-title" className="modal-title">
                {revokeTarget.token_type === 'device' ? 'Disconnect device?' : 'Revoke agent access?'}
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
              {revokeTarget.token_type === 'device'
                ? `This immediately revokes the device token for "${revokeTarget.device_name || revokeTarget.label}". Local files already on that machine stay untouched, but syncing will stop.`
                : `This immediately revokes "${revokeTarget.label}" (${revokeTarget.actor_name || 'MCP Agent'}). Active MCP sessions and API calls using this token will be disconnected.`}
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
                {revoking
                  ? 'Revoking…'
                  : revokeTarget.token_type === 'device'
                    ? 'Disconnect device'
                    : 'Revoke agent'}
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}

/* ---------------- Connect Device Modal (10m single-use code) ---------------- */

function isLoopbackHost(hostname: string): boolean {
  const h = hostname.toLowerCase();
  return h === 'localhost' || h === '127.0.0.1' || h === '::1' || h === '[::1]';
}

const INSTALL_CMD_UNIX =
  'curl -fsSL https://raw.githubusercontent.com/obhisaysavi/Onno/main/scripts/install.sh | sh';
const INSTALL_CMD_WIN =
  'irm https://raw.githubusercontent.com/obhisaysavi/Onno/main/scripts/install.ps1 | iex';

function ConnectDeviceModal({ onClose }: { onClose: () => void }) {
  const [deviceName, setDeviceName] = useState('Workstation');
  const [result, setResult] = useState<CreateConnectCodeResponse | null>(null);
  const [hubUrl, setHubUrl] = useState<string>(window.location.origin);
  const [autoStart, setAutoStart] = useState(false);
  const [installTab, setInstallTab] = useState<'unix' | 'win'>(() =>
    typeof navigator !== 'undefined' && /win/i.test(navigator.userAgent) ? 'win' : 'unix',
  );
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [remainingSec, setRemainingSec] = useState(600);

  const generateCode = useCallback(async (name: string) => {
    setLoading(true);
    setError(null);
    setCopiedKey(null);
    try {
      const res = await api.createConnectCode({
        device_name: name.trim() || 'My Device',
        grants: [{ path_prefix: '/', mode: 'write' }],
      });
      setResult(res);
      const lanUrls = res.lan_urls ?? [];
      if (isLoopbackHost(window.location.hostname) && lanUrls.length > 0) {
        setHubUrl(lanUrls[0]);
      } else {
        setHubUrl(window.location.origin);
      }
      const expMs = new Date(res.connect_code.expires_at).getTime();
      const secs = Number.isNaN(expMs)
        ? 600
        : Math.max(0, Math.round((expMs - Date.now()) / 1000));
      setRemainingSec(secs);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to generate connect code.');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void generateCode('Workstation');
  }, [generateCode]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !loading) onClose();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose, loading]);

  useEffect(() => {
    if (!result) return;
    const id = window.setInterval(() => {
      const expMs = new Date(result.connect_code.expires_at).getTime();
      const secs = Number.isNaN(expMs) ? 0 : Math.max(0, Math.floor((expMs - Date.now()) / 1000));
      setRemainingSec(secs);
    }, 1000);
    return () => window.clearInterval(id);
  }, [result]);

  const mins = String(Math.floor(remainingSec / 60)).padStart(2, '0');
  const secs = String(remainingSec % 60).padStart(2, '0');
  const pinArg =
    result?.tls_mode === 'self-signed' && result.tls_fingerprint_sha256
      ? ` --pin ${result.tls_fingerprint_sha256}`
      : '';
  const serviceArg = autoStart ? ' --install-service' : '';
  const connectCmd = result
    ? `onno connect ${hubUrl} --code ${result.code}${pinArg}${serviceArg}`
    : '';
  const lanChoices = result?.lan_urls ?? [];
  const showLoopbackWarning =
    Boolean(result?.listen_is_loopback) && isLoopbackHost(window.location.hostname);
  const installCmd = installTab === 'win' ? INSTALL_CMD_WIN : INSTALL_CMD_UNIX;

  return (
    <div
      className="modal-scrim"
      role="dialog"
      aria-modal="true"
      aria-labelledby="connect-device-title"
      onClick={(e) => {
        if (e.target === e.currentTarget && !loading) onClose();
      }}
    >
      <div className="paper-sheet modal-card modal-card-wide">
        <div className="modal-head">
          <h2 id="connect-device-title" className="modal-title">
            Connect a device
          </h2>
          <button
            type="button"
            className="btn btn-ghost"
            onClick={() => !loading && onClose()}
            aria-label="Close dialog"
          >
            <X size={18} strokeWidth={1.85} aria-hidden="true" />
          </button>
        </div>

        <p className="banner-text" style={{ marginBottom: 14 }}>
          Pair a Windows, macOS, or Linux machine in three quick steps. The single-use code expires in 10 minutes and exchanges for a device token stored locally.
        </p>

        {showLoopbackWarning && (
          <div className="banner banner-warn" role="status" style={{ marginBottom: 14 }}>
            <div className="banner-body">
              <ShieldAlert size={18} strokeWidth={1.85} aria-hidden="true" />
              <div>
                <span className="banner-title">Hub is listening on this machine only (loopback)</span>
                <p className="banner-text">
                  A second device cannot reach <code className="doc-inline-code">127.0.0.1</code>. Restart the hub with{' '}
                  <code className="doc-inline-code">onno hub --listen 0.0.0.0:8443</code> so it advertises your LAN address automatically.
                </p>
              </div>
            </div>
          </div>
        )}

        <form
          className="auth-form"
          onSubmit={(e) => {
            e.preventDefault();
            void generateCode(deviceName);
          }}
        >
          <div className="field">
            <label className="field-label" htmlFor="connect-device-name">
              Device name
            </label>
            <div className="inline-actions">
              <input
                id="connect-device-name"
                className="input"
                type="text"
                style={{ flex: 1 }}
                value={deviceName}
                onChange={(e) => setDeviceName(e.target.value)}
                placeholder="e.g. ThinkPad X1 or MacBook Pro"
              />
              <button type="submit" className="btn" disabled={loading}>
                <RefreshCw size={15} strokeWidth={1.85} aria-hidden="true" />
                <span>Generate new code</span>
              </button>
            </div>
          </div>
        </form>

        {lanChoices.length > 1 && (
          <div className="field" style={{ marginTop: 12 }}>
            <label className="field-label" htmlFor="connect-hub-url">
              Hub address for second device
            </label>
            <select
              id="connect-hub-url"
              className="input input-mono"
              value={hubUrl}
              onChange={(e) => setHubUrl(e.target.value)}
            >
              {lanChoices.map((u) => (
                <option key={u} value={u}>
                  {u}
                </option>
              ))}
              {!lanChoices.includes(window.location.origin) && (
                <option value={window.location.origin}>{window.location.origin} (current browser URL)</option>
              )}
            </select>
          </div>
        )}

        {error && (
          <div className="banner banner-error" role="alert" style={{ marginTop: 14 }}>
            <div className="banner-body">
              <span className="banner-title">{error}</span>
            </div>
          </div>
        )}

        <div style={{ marginTop: 14 }}>
          <div
            style={{
              display: 'flex',
              alignItems: 'center',
              justifyContent: 'space-between',
              gap: 8,
              marginBottom: 8,
              flexWrap: 'wrap',
            }}
          >
            <span className="field-label">1. Install Onno on your second device (if not installed)</span>
            <div className="segmented" role="tablist" aria-label="Installer OS">
              <button
                type="button"
                role="tab"
                aria-selected={installTab === 'unix'}
                className={installTab === 'unix' ? 'active' : ''}
                onClick={() => setInstallTab('unix')}
              >
                macOS / Linux
              </button>
              <button
                type="button"
                role="tab"
                aria-selected={installTab === 'win'}
                className={installTab === 'win' ? 'active' : ''}
                onClick={() => setInstallTab('win')}
              >
                Windows PowerShell
              </button>
            </div>
          </div>
          <div className="code-copy-box">
            <pre className="code-copy-pre">{installCmd}</pre>
            <button
              type="button"
              className="btn btn-sm"
              onClick={() => {
                void copyText(installCmd).then((ok) => {
                  if (ok) setCopiedKey('install');
                });
              }}
            >
              {copiedKey === 'install' ? (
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
          </div>
        </div>

        {result && (
          <div style={{ marginTop: 16 }}>
            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 8,
                marginBottom: 8,
                flexWrap: 'wrap',
              }}
            >
              <span className="field-label">2. Run this one-time connect command</span>
              <span className="countdown-pill" aria-live="off">
                <Clock size={13} strokeWidth={1.85} aria-hidden="true" />
                {remainingSec > 0 ? `Expires in ${mins}:${secs}` : 'Expired'}
              </span>
            </div>

            <div className="code-copy-box">
              <pre className="code-copy-pre" data-testid="connect-command">
                {connectCmd}
              </pre>
              <button
                type="button"
                className="btn btn-sm btn-primary"
                onClick={() => {
                  void copyText(connectCmd).then((ok) => {
                    if (ok) setCopiedKey('connect');
                  });
                }}
              >
                {copiedKey === 'connect' ? (
                  <>
                    <Check size={14} strokeWidth={1.85} aria-hidden="true" />
                    <span>Copied</span>
                  </>
                ) : (
                  <>
                    <Copy size={14} strokeWidth={1.85} aria-hidden="true" />
                    <span>Copy command</span>
                  </>
                )}
              </button>
            </div>

            <div style={{ marginTop: 10, display: 'flex', flexDirection: 'column', gap: 6 }}>
              <label className="sync-folder-label" htmlFor="connect-autostart-checkbox">
                <input
                  id="connect-autostart-checkbox"
                  type="checkbox"
                  className="sync-folder-checkbox"
                  checked={autoStart}
                  onChange={(e) => setAutoStart(e.target.checked)}
                />
                <span className="field-hint" style={{ color: 'var(--ink-primary)' }}>
                  Auto-start syncing on login (<code className="doc-inline-code">--install-service</code>)
                </span>
              </label>
              <p className="field-hint">
                3. {autoStart ? 'Sync starts automatically after connecting.' : (
                  <>
                    Start syncing with <code className="doc-inline-code">onno sync</code> (files sync to{' '}
                    <code className="doc-inline-code">~/Onno</code>).
                  </>
                )}
              </p>
            </div>
          </div>
        )}

        <div className="modal-actions" style={{ marginTop: 18 }}>
          <button type="button" className="btn btn-primary" onClick={onClose} disabled={loading}>
            Done
          </button>
        </div>
      </div>
    </div>
  );
}

/* ---------------- Connect MCP Agent Modal (One-Time Reveal + Snippets) ---------------- */

function ConnectAgentModal({
  onClose,
  onCreated,
}: {
  onClose: () => void;
  onCreated: () => void;
}) {
  const [agentName, setAgentName] = useState('Claude Code');
  const [folderScope, setFolderScope] = useState('/');
  const [mode, setMode] = useState<'read' | 'write'>('write');
  const [expiry, setExpiry] = useState<ExpiryChoice>('24h');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Kept strictly in React memory; cleared on modal close/unmount, never stored in Web Storage or logged.
  const [createdToken, setCreatedToken] = useState<string | null>(null);
  const [tlsPin, setTlsPin] = useState<string | null>(null);
  const [snippetTab, setSnippetTab] = useState<'stdio' | 'http'>('stdio');
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  useEffect(() => {
    let active = true;
    void api
      .getHealth()
      .then((h) => {
        if (!active) return;
        if (h.tls_mode === 'self-signed' && h.tls_fingerprint_sha256) {
          setTlsPin(h.tls_fingerprint_sha256);
        }
      })
      .catch(() => {
        // ignore
      });
    return () => {
      active = false;
    };
  }, []);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !submitting) {
        setCreatedToken(null);
        onClose();
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose, submitting]);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    const trimmedName = agentName.trim();
    if (!trimmedName) {
      setError('Please enter an agent name.');
      return;
    }
    const normScope = normalizePath(folderScope || '/');
    setSubmitting(true);
    setError(null);
    try {
      const res = await api.createToken({
        label: `${trimmedName} (${normScope})`,
        token_type: 'agent',
        actor_type: 'agent',
        actor_name: trimmedName,
        grants: [{ path_prefix: normScope, mode }],
        ...(expiry === 'never'
          ? { never_expires: true }
          : { expires_in_seconds: EXPIRY_SECONDS[expiry] }),
      });
      setCreatedToken(res.bearer_token);
      onCreated();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to create agent token.');
    } finally {
      setSubmitting(false);
    }
  }

  const origin = window.location.origin;
  const stdioEnv: Record<string, string> = createdToken
    ? {
        ONNO_URL: origin,
        ONNO_TOKEN: createdToken,
        ...(tlsPin ? { ONNO_TLS_PIN: tlsPin } : {}),
      }
    : {};
  const stdioSnippet = createdToken
    ? JSON.stringify(
        {
          mcpServers: {
            onno: {
              command: 'onno',
              args: ['mcp'],
              env: stdioEnv,
            },
          },
        },
        null,
        2,
      )
    : '';

  const httpSnippet = createdToken
    ? JSON.stringify(
        {
          mcpServers: {
            onno: {
              type: 'http',
              url: `${origin}/mcp`,
              headers: {
                Authorization: `Bearer ${createdToken}`,
              },
            },
          },
        },
        null,
        2,
      )
    : '';

  const activeSnippet = snippetTab === 'stdio' ? stdioSnippet : httpSnippet;

  return (
    <div
      className="modal-scrim"
      role="dialog"
      aria-modal="true"
      aria-labelledby="connect-agent-title"
      onClick={(e) => {
        if (e.target === e.currentTarget && !submitting) {
          setCreatedToken(null);
          onClose();
        }
      }}
    >
      <div className="paper-sheet modal-card modal-card-wide">
        <div className="modal-head">
          <h2 id="connect-agent-title" className="modal-title">
            Connect MCP agent
          </h2>
          <button
            type="button"
            className="btn btn-ghost"
            onClick={() => {
              if (!submitting) {
                setCreatedToken(null);
                onClose();
              }
            }}
            aria-label="Close dialog"
          >
            <X size={18} strokeWidth={1.85} aria-hidden="true" />
          </button>
        </div>

        {!createdToken ? (
          <form onSubmit={handleSubmit} className="auth-form" noValidate>
            <div className="field">
              <label className="field-label" htmlFor="mcp-agent-name">
                Agent name
              </label>
              <input
                id="mcp-agent-name"
                className="input"
                type="text"
                value={agentName}
                onChange={(e) => setAgentName(e.target.value)}
                placeholder="e.g. Claude Code or Codex"
                required
              />
            </div>

            <div className="field">
              <label className="field-label" htmlFor="mcp-folder-scope">
                Folder scope
              </label>
              <input
                id="mcp-folder-scope"
                className="input input-mono"
                type="text"
                value={folderScope}
                onChange={(e) => setFolderScope(e.target.value)}
                placeholder="/jobs/run-42"
              />
              <span className="field-hint">
                Use <code className="doc-inline-code">/</code> for all folders or restrict to a subfolder like{' '}
                <code className="doc-inline-code">/jobs/run-42</code>.
              </span>
            </div>

            <div className="form-grid-2">
              <div className="field">
                <span className="field-label">Access level</span>
                <div className="segmented" role="radiogroup" aria-label="Agent access level">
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

              <div className="field">
                <label className="field-label" htmlFor="mcp-expiry-select">
                  Expires
                </label>
                <select
                  id="mcp-expiry-select"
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
                {submitting ? 'Creating token…' : 'Generate agent config'}
              </button>
            </div>
          </form>
        ) : (
          <div>
            <div className="banner banner-warn" role="status">
              <div className="banner-body">
                <ShieldAlert size={18} strokeWidth={1.85} aria-hidden="true" />
                <div style={{ minWidth: 0, flex: 1 }}>
                  <span className="banner-title">Copy this token now</span>
                  <p className="banner-text">
                    This bearer token is shown once and will not be viewable after you close this dialog.
                  </p>
                  <div className="token-reveal-box">
                    <span data-testid="agent-token-reveal">{createdToken}</span>
                    <button
                      type="button"
                      className="btn btn-sm"
                      onClick={() => {
                        void copyText(createdToken).then((ok) => {
                          if (ok) setCopiedKey('token');
                        });
                      }}
                    >
                      {copiedKey === 'token' ? 'Copied' : 'Copy token'}
                    </button>
                  </div>
                </div>
              </div>
            </div>

            <div
              style={{
                display: 'flex',
                alignItems: 'center',
                justifyContent: 'space-between',
                gap: 8,
                marginBottom: 10,
                flexWrap: 'wrap',
              }}
            >
              <div className="segmented" role="tablist" aria-label="MCP transport snippet">
                <button
                  type="button"
                  role="tab"
                  aria-selected={snippetTab === 'stdio'}
                  className={snippetTab === 'stdio' ? 'active' : ''}
                  onClick={() => setSnippetTab('stdio')}
                >
                  Claude Code / stdio
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={snippetTab === 'http'}
                  className={snippetTab === 'http' ? 'active' : ''}
                  onClick={() => setSnippetTab('http')}
                >
                  Streamable HTTP (/mcp)
                </button>
              </div>
              <button
                type="button"
                className="btn btn-sm"
                onClick={() => {
                  void copyText(activeSnippet).then((ok) => {
                    if (ok) setCopiedKey(snippetTab);
                  });
                }}
              >
                {copiedKey === snippetTab ? 'Snippet copied' : 'Copy snippet'}
              </button>
            </div>

            <div className="code-copy-box">
              <pre className="code-copy-pre" data-testid="mcp-config-snippet">
                {activeSnippet}
              </pre>
            </div>

            <div className="modal-actions" style={{ marginTop: 16 }}>
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => {
                  setCreatedToken(null);
                  onClose();
                }}
              >
                Done
              </button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}

/* ---------------- Selective Sync Folders Modal ---------------- */

function SelectiveSyncModal({
  device,
  onClose,
  onSaved,
}: {
  device: TokenRecord;
  onClose: () => void;
  onSaved: (selectedCount: number) => void;
}) {
  const [hubFolders, setHubFolders] = useState<string[]>([]);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let active = true;
    setLoading(true);
    setError(null);
    void Promise.all([discoverHubFolders(), api.getDeviceSyncFolders(device.id)])
      .then(([folders, currentRes]) => {
        if (!active) return;
        const current = currentRes.folders ?? [];
        const allFolders = Array.from(new Set([...folders, ...current])).sort((a, b) =>
          a.localeCompare(b),
        );
        setHubFolders(allFolders);
        // If no allowlist is configured yet, treat all discovered folders as checked initially
        if (current.length === 0) {
          setSelected(new Set(allFolders));
        } else {
          setSelected(new Set(current));
        }
      })
      .catch((err) => {
        if (!active) return;
        setError(err instanceof Error ? err.message : 'Failed to load selective sync folders.');
      })
      .finally(() => {
        if (active) setLoading(false);
      });
    return () => {
      active = false;
    };
  }, [device.id]);

  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !saving) onClose();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose, saving]);

  function toggleFolder(folder: string) {
    setSelected((prev) => {
      const next = new Set(prev);
      if (next.has(folder)) next.delete(folder);
      else next.add(folder);
      return next;
    });
  }

  async function handleSave() {
    setSaving(true);
    setError(null);
    try {
      const nextList = Array.from(selected).sort((a, b) => a.localeCompare(b));
      await api.setDeviceSyncFolders(device.id, nextList);
      onSaved(nextList.length);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to save selective sync folders.');
    } finally {
      setSaving(false);
    }
  }

  return (
    <div
      className="modal-scrim"
      role="dialog"
      aria-modal="true"
      aria-labelledby="selective-sync-title"
      onClick={(e) => {
        if (e.target === e.currentTarget && !saving) onClose();
      }}
    >
      <div className="paper-sheet modal-card modal-card-wide">
        <div className="modal-head">
          <h2 id="selective-sync-title" className="modal-title">
            Selective Sync Folders
          </h2>
          <button
            type="button"
            className="btn btn-ghost"
            onClick={() => !saving && onClose()}
            aria-label="Close dialog"
          >
            <X size={18} strokeWidth={1.85} aria-hidden="true" />
          </button>
        </div>

        <p className="banner-text" style={{ marginBottom: 14 }}>
          Choose which folders sync locally to{' '}
          <strong>{device.device_name || device.label}</strong>. Unchecked folders are never stored locally as placeholders — they stay available via mount &amp; web.
        </p>

        {error && (
          <div className="banner banner-error" role="alert">
            <div className="banner-body">
              <span className="banner-title">{error}</span>
            </div>
          </div>
        )}

        {loading ? (
          <p className="field-hint">Loading folders…</p>
        ) : (
          <ul className="sync-folder-list" aria-label="Folders available for selective sync">
            {hubFolders.map((folder) => {
              const checked = selected.has(folder);
              const inputId = `sync-folder-${folder.replace(/[^a-zA-Z0-9]/g, '_')}`;
              return (
                <li key={folder} className="sync-folder-row">
                  <label htmlFor={inputId} className="sync-folder-label">
                    <input
                      id={inputId}
                      type="checkbox"
                      className="sync-folder-checkbox"
                      checked={checked}
                      onChange={() => toggleFolder(folder)}
                    />
                    <span className="mono-num" style={{ color: 'var(--ink-primary)' }}>
                      {folder === '/' ? '/ (All root files)' : folder}
                    </span>
                  </label>
                  {checked ? (
                    <StatusChip kind="synced" label="Synced locally" />
                  ) : (
                    <StatusChip kind="cloud" label="Available via mount & web" />
                  )}
                </li>
              );
            })}
          </ul>
        )}

        <div className="modal-actions" style={{ marginTop: 16 }}>
          <button type="button" className="btn" onClick={onClose} disabled={saving}>
            Cancel
          </button>
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => void handleSave()}
            disabled={loading || saving}
          >
            {saving ? 'Saving…' : 'Save sync folders'}
          </button>
        </div>
      </div>
    </div>
  );
}
