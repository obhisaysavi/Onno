import { FormEvent, useCallback, useEffect, useRef, useState } from 'react';
import {
  AlertTriangle,
  Bot,
  Check,
  Copy,
  Edit3,
  Globe,
  Laptop,
  Network,
  Plus,
  QrCode as QrIcon,
  ShieldCheck,
  Smartphone,
  Trash2,
  Wifi,
  X,
} from 'lucide-react';
import {
  api,
  CreateJoinInviteResponse,
  FolderGrant,
  JoinInviteRecord,
  LoginLinkResponse,
  SharingStatusResponse,
  TokenRecord,
} from '../api/client';
import { formatRelativeTime, formatTimeUntil } from '../utils/format';
import { QrCode } from './QrCode';

interface SharingViewProps {
  onPendingCountChange?: (count: number) => void;
}

const SHARING_MODES: ReadonlyArray<{
  id: 'off' | 'lan' | 'tailscale' | 'domain';
  title: string;
  reaches: string;
  badge: string;
}> = [
  {
    id: 'off',
    title: 'Off (this PC only)',
    reaches: 'Only apps and agents running on this PC can reach Onno (loopback 127.0.0.1).',
    badge: 'Private',
  },
  {
    id: 'lan',
    title: 'Same network',
    reaches: 'PCs and phones on your Wi-Fi or Ethernet. Uses a pinned self-signed TLS certificate.',
    badge: 'Pinned TLS',
  },
  {
    id: 'tailscale',
    title: 'Tailscale',
    reaches: 'Your devices anywhere on your private Tailscale network (no router port forwarding).',
    badge: 'Tailnet',
  },
  {
    id: 'domain',
    title: 'My own domain',
    reaches: 'Reachable from anywhere over the internet with automatic Let’s Encrypt HTTPS.',
    badge: 'Auto-TLS',
  },
];

export function SharingView({ onPendingCountChange }: SharingViewProps) {
  const [sharing, setSharing] = useState<SharingStatusResponse | null>(null);
  const [invites, setInvites] = useState<JoinInviteRecord[]>([]);
  const [tokens, setTokens] = useState<TokenRecord[]>([]);
  const [revokingToken, setRevokingToken] = useState<TokenRecord | null>(null);
  const [revoking, setRevoking] = useState(false);
  const revokeDialogRef = useRef<HTMLDivElement | null>(null);
  const revokeCancelRef = useRef<HTMLButtonElement | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  // Sharing mode editor
  const [selectedMode, setSelectedMode] = useState<'off' | 'lan' | 'tailscale' | 'domain'>('off');
  const [domainInput, setDomainInput] = useState('');
  const [publicURLInput, setPublicURLInput] = useState('');
  const [firewallConfirmed, setFirewallConfirmed] = useState(false);
  const [savingSharing, setSavingSharing] = useState(false);

  // Invite modal state
  const [inviteOpen, setInviteOpen] = useState(false);
  const [inviteName, setInviteName] = useState('');
  const [inviteFolders, setInviteFolders] = useState('/');
  const [inviteMode, setInviteMode] = useState<'read' | 'write'>('write');
  const [createdInvite, setCreatedInvite] = useState<CreateJoinInviteResponse | null>(null);
  const [creatingInvite, setCreatingInvite] = useState(false);

  // Phone QR modal state
  const [phoneLink, setPhoneLink] = useState<LoginLinkResponse | null>(null);
  const [loadingPhone, setLoadingPhone] = useState(false);

  // Edit grants modal
  const [editingToken, setEditingToken] = useState<TokenRecord | null>(null);
  const [editFolders, setEditFolders] = useState('/');
  const [editMode, setEditMode] = useState<'read' | 'write'>('write');

  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  const loadAll = useCallback(async () => {
    try {
      setError(null);
      const [sh, inv, tok] = await Promise.all([
        api.getSharing(),
        api.listJoinInvites(),
        api.listTokens(true),
      ]);
      setSharing(sh);
      setSelectedMode((sh.mode as 'off' | 'lan' | 'tailscale' | 'domain') || 'off');
      setDomainInput(sh.domain ?? '');
      setPublicURLInput(sh.public_url ?? '');
      setFirewallConfirmed(Boolean(sh.firewall_confirmed));
      const invList = inv.invites ?? [];
      setInvites(invList);
      const pending = invList.filter((i) => i.status === 'pending_approval').length;
      onPendingCountChange?.(pending);
      setTokens((tok.tokens ?? []).filter((t) => !t.revoked_at && t.label !== 'owner-host'));
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load sharing settings.');
    } finally {
      setLoading(false);
    }
  }, [onPendingCountChange]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setInviteOpen(false);
        setPhoneLink(null);
        setEditingToken(null);
      }
    };
    window.addEventListener('keydown', onKey);
    return () => window.removeEventListener('keydown', onKey);
  }, []);

  async function copyText(key: string, text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((prev) => (prev === key ? null : prev)), 2000);
    } catch {
      // ignore
    }
  }

  async function handleSaveSharing(e: FormEvent) {
    e.preventDefault();
    if (selectedMode !== 'off' && !firewallConfirmed) {
      setError('Please confirm that you want to open Onno to this network before turning sharing on.');
      return;
    }
    setSavingSharing(true);
    setError(null);
    setNotice(null);
    try {
      const updated = await api.updateSharing({
        mode: selectedMode,
        domain: domainInput.trim(),
        public_url: publicURLInput.trim(),
        firewall_confirmed: selectedMode !== 'off' ? firewallConfirmed : false,
      });
      setSharing(updated);
      setNotice(
        updated.mode === 'off'
          ? 'Sharing turned off. Onno now listens on this PC only.'
          : `Sharing enabled (${updated.mode}).`,
      );
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not update sharing mode.');
    } finally {
      setSavingSharing(false);
    }
  }

  async function handleCreateInvite(e: FormEvent) {
    e.preventDefault();
    if (!inviteName.trim()) return;
    setCreatingInvite(true);
    setError(null);
    try {
      const grants: FolderGrant[] = inviteFolders
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
        .map((path_prefix) => ({ path_prefix, mode: inviteMode }));
      const res = await api.createJoinInvite({
        name: inviteName.trim(),
        grants: grants.length > 0 ? grants : [{ path_prefix: '/', mode: inviteMode }],
      });
      setCreatedInvite(res);
      await loadAll();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not create invite.');
    } finally {
      setCreatingInvite(false);
    }
  }

  async function handleDecision(id: string, approve: boolean) {
    setError(null);
    try {
      if (approve) {
        await api.approveJoinInvite(id);
        setNotice('Approved! The PC now has scoped access.');
      } else {
        await api.rejectJoinInvite(id);
        setNotice('Rejected. No access was granted.');
      }
      await loadAll();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Decision failed.');
    }
  }

  async function handleOpenPhoneQR() {
    setLoadingPhone(true);
    setError(null);
    try {
      const res = await api.createLoginLink({ purpose: 'phone', label: 'Phone browser' });
      setPhoneLink(res);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not create phone QR code.');
    } finally {
      setLoadingPhone(false);
    }
  }

  async function handleSaveGrants(e: FormEvent) {
    e.preventDefault();
    if (!editingToken) return;
    const grants: FolderGrant[] = editFolders
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
      .map((path_prefix) => ({ path_prefix, mode: editMode }));
    try {
      await api.updateTokenGrants(
        editingToken.id,
        grants.length > 0 ? grants : [{ path_prefix: '/', mode: editMode }],
      );
      setEditingToken(null);
      setNotice('Folder access updated immediately.');
      await loadAll();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not update folder access.');
    }
  }

  useEffect(() => {
    if (!revokingToken) return;
    const previouslyFocused = document.activeElement as HTMLElement | null;
    revokeCancelRef.current?.focus();

    function onKeyDown(e: KeyboardEvent) {
      if (e.key === 'Escape') {
        e.preventDefault();
        if (!revoking) setRevokingToken(null);
        return;
      }
      if (e.key !== 'Tab') return;
      const root = revokeDialogRef.current;
      if (!root) return;
      const focusable = Array.from(
        root.querySelectorAll<HTMLElement>(
          'button:not([disabled]), [href], input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])',
        ),
      );
      if (focusable.length === 0) return;
      const first = focusable[0];
      const last = focusable[focusable.length - 1];
      const active = document.activeElement as HTMLElement | null;
      if (e.shiftKey) {
        if (!active || active === first || !root.contains(active)) {
          e.preventDefault();
          last.focus();
        }
      } else {
        if (!active || active === last || !root.contains(active)) {
          e.preventDefault();
          first.focus();
        }
      }
    }

    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('keydown', onKeyDown);
      if (previouslyFocused && document.contains(previouslyFocused)) {
        previouslyFocused.focus();
      }
    };
  }, [revokingToken, revoking]);

  async function handleRevoke(id: string) {
    setRevoking(true);
    try {
      await api.revokeToken(id);
      setRevokingToken(null);
      setNotice('Access revoked immediately.');
      await loadAll();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not revoke access.');
    } finally {
      setRevoking(false);
    }
  }

  const pendingApprovals = invites.filter((i) => i.status === 'pending_approval');
  const pendingClaims = invites.filter((i) => i.status === 'pending_claim');

  return (
    <section aria-labelledby="sharing-heading">
      <div className="page-header">
        <div>
          <span className="mono-label">Sharing &amp; access</span>
          <h1 id="sharing-heading" className="page-title">
            Share {sharing?.host_name || 'this PC'}
          </h1>
          <p className="page-subtitle">
            All devices talk only to this host hub. Nothing connects until you approve it.
          </p>
        </div>
        <div className="header-actions">
          <button
            type="button"
            className="btn"
            disabled={loadingPhone}
            onClick={() => void handleOpenPhoneQR()}
          >
            <Smartphone size={15} aria-hidden="true" />
            Open on a phone (QR)
          </button>
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => {
              setCreatedInvite(null);
              setInviteName('');
              setInviteFolders('/');
              setInviteMode('write');
              setInviteOpen(true);
            }}
          >
            <Plus size={15} aria-hidden="true" />
            Add a person or PC
          </button>
        </div>
      </div>

      {error && (
        <div className="banner banner-error" role="alert" style={{ marginBottom: 16 }}>
          <div className="banner-body">
            <div>
              <span className="banner-title">Action needed</span>
              <p className="banner-text">{error}</p>
            </div>
          </div>
        </div>
      )}

      {notice && (
        <div className="banner banner-info" role="status" style={{ marginBottom: 16 }}>
          <div className="banner-body">
            <ShieldCheck size={18} aria-hidden="true" />
            <span>{notice}</span>
          </div>
        </div>
      )}

      {/* Pending Join Approvals */}
      {pendingApprovals.length > 0 && (
        <div className="paper-sheet" style={{ padding: 20, marginBottom: 20, borderColor: 'var(--crust-accent)' }}>
          <span className="mono-label" style={{ color: 'var(--crust-accent)' }}>
            Waiting for your approval
          </span>
          <div className="approval-list">
            {pendingApprovals.map((inv) => (
              <div key={inv.id} className="approval-row">
                <div>
                  <p className="heading-sm" style={{ margin: 0 }}>
                    {inv.device_name || 'A PC'} wants to join as <strong>{inv.name}</strong>
                  </p>
                  <p className="caption" style={{ margin: '4px 0 0' }}>
                    {inv.device_os ? `${inv.device_os} · ` : ''}
                    Access: {inv.grants.map((g) => `${g.path_prefix} (${g.mode})`).join(', ')}
                  </p>
                </div>
                <div className="inline-actions">
                  <button
                    type="button"
                    className="btn btn-primary"
                    onClick={() => void handleDecision(inv.id, true)}
                  >
                    Approve
                  </button>
                  <button
                    type="button"
                    className="btn btn-danger"
                    onClick={() => void handleDecision(inv.id, false)}
                  >
                    Reject
                  </button>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Pending Unclaimed Invites */}
      {pendingClaims.length > 0 && (
        <div className="paper-sheet" style={{ padding: 20, marginBottom: 20 }}>
          <div className="checklist-card-head" style={{ marginBottom: 10 }}>
            <div>
              <span className="mono-label">Pending invites</span>
              <p className="caption" style={{ margin: '4px 0 0' }}>
                Created invite codes waiting for someone to run <code>onno join</code>.
              </p>
            </div>
            <span className="mono-label">{pendingClaims.length} pending</span>
          </div>
          <div className="approval-list">
            {pendingClaims.map((inv) => (
              <div key={inv.id} className="approval-row">
                <div>
                  <p className="heading-sm" style={{ margin: 0 }}>
                    {inv.name}
                  </p>
                  <p className="caption" style={{ margin: '4px 0 0' }}>
                    Access: {inv.grants.map((g) => `${g.path_prefix} (${g.mode})`).join(', ')}
                    {' · '}Expires {formatTimeUntil(inv.expires_at)}
                  </p>
                </div>
                <div className="inline-actions">
                  <button
                    type="button"
                    className="btn btn-danger btn-sm"
                    onClick={() => void handleDecision(inv.id, false)}
                  >
                    Cancel invite
                  </button>
                </div>
              </div>
            ))}
          </div>
        </div>
      )}

      {/* Turn on Sharing */}
      <form className="paper-sheet" style={{ padding: 22, marginBottom: 20 }} onSubmit={handleSaveSharing}>
        <div className="checklist-card-head" style={{ marginBottom: 14 }}>
          <div>
            <h2 className="section-title">Reachability</h2>
            <p className="caption">
              Choose who can reach this host. You can turn sharing back off at any time.
            </p>
          </div>
          <span className={`chip ${sharing?.mode && sharing.mode !== 'off' ? 'chip-synced' : 'chip-offline'}`}>
            {sharing?.mode === 'off' || !sharing ? 'Loopback only' : `Active: ${sharing.mode}`}
          </span>
        </div>

        <div className="mode-grid" role="radiogroup" aria-label="Sharing mode">
          {SHARING_MODES.map((m) => (
            <label
              key={m.id}
              className={`mode-card${selectedMode === m.id ? ' selected' : ''}`}
            >
              <input
                type="radio"
                name="sharing-mode"
                value={m.id}
                checked={selectedMode === m.id}
                onChange={() => setSelectedMode(m.id)}
              />
              <div className="mode-card-body">
                <div className="mode-card-top">
                  <span className="heading-sm">
                    {m.id === 'lan' && <Wifi size={14} style={{ marginRight: 6 }} />}
                    {m.id === 'tailscale' && <Network size={14} style={{ marginRight: 6 }} />}
                    {m.id === 'domain' && <Globe size={14} style={{ marginRight: 6 }} />}
                    {m.title}
                  </span>
                  <span className="mono-label">{m.badge}</span>
                </div>
                <p className="caption" style={{ margin: '4px 0 0' }}>
                  {m.reaches}
                </p>
              </div>
            </label>
          ))}
        </div>

        {selectedMode === 'domain' && (
          <div className="field" style={{ marginTop: 14 }}>
            <label htmlFor="sharing-domain" className="field-label">
              Your domain name
            </label>
            <input
              id="sharing-domain"
              className="input"
              placeholder="drive.yourdomain.com"
              value={domainInput}
              onChange={(e) => setDomainInput(e.target.value)}
            />
          </div>
        )}

        {selectedMode === 'tailscale' && (
          <div className="field" style={{ marginTop: 14 }}>
            <label htmlFor="sharing-ts-url" className="field-label">
              Tailscale URL (optional, e.g. https://my-pc.tailnet.ts.net)
            </label>
            <input
              id="sharing-ts-url"
              className="input"
              placeholder="https://my-pc.tail1234.ts.net"
              value={publicURLInput}
              onChange={(e) => setPublicURLInput(e.target.value)}
            />
          </div>
        )}

        {selectedMode !== 'off' && (
          <label className="firewall-confirm" style={{ marginTop: 14 }}>
            <input
              type="checkbox"
              checked={firewallConfirmed}
              onChange={(e) => setFirewallConfirmed(e.target.checked)}
            />
            <span className="caption">
              I confirm opening a network port on this PC (my OS firewall may prompt once to allow Onno).
            </span>
          </label>
        )}

        <div className="inline-actions" style={{ marginTop: 16, justifyContent: 'space-between', flexWrap: 'wrap' }}>
          <span className="caption mono-ui">
            Terminal mirror: <code>onno share {selectedMode}</code>
          </span>
          <button
            type="submit"
            className="btn btn-primary"
            disabled={savingSharing || (selectedMode === 'off' && (sharing?.mode === 'off' || !sharing))}
          >
            {savingSharing ? 'Saving...' : selectedMode === 'off' ? 'Turn sharing off' : 'Save sharing setting'}
          </button>
        </div>
      </form>

      {/* People, Devices & Agents */}
      <div className="paper-sheet" style={{ padding: 22 }}>
        <div className="checklist-card-head" style={{ marginBottom: 14 }}>
          <div>
            <h2 className="section-title">People, PCs &amp; agents</h2>
            <p className="caption">
              Change folder access or revoke any device immediately. A lost device can rejoin only with a new invite.
            </p>
          </div>
          <span className="mono-label">{tokens.length} active</span>
        </div>

        {loading ? (
          <div className="skeleton-line" style={{ height: 48 }} />
        ) : tokens.length === 0 ? (
          <p className="caption">No other people, PCs, or agents connected yet.</p>
        ) : (
          <div className="table-wrap">
            <table className="data-table data-table-mobile-cards">
              <thead>
                <tr>
                  <th>Name</th>
                  <th>Folders</th>
                  <th>Last seen</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {tokens.map((t) => (
                  <tr key={t.id}>
                    <td>
                      <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                        {t.actor_type === 'agent' ? (
                          <Bot size={15} aria-hidden="true" />
                        ) : (
                          <Laptop size={15} aria-hidden="true" />
                        )}
                        <span className={t.actor_type === 'agent' ? 'stamp stamp-agent' : 'stamp stamp-human'}>
                          {t.label || t.actor_name}
                        </span>
                      </div>
                    </td>
                    <td className="mono-ui">
                      {t.grants.map((g) => `${g.path_prefix} (${g.mode})`).join(', ')}
                    </td>
                    <td className="caption">
                      {t.last_seen_at ? formatRelativeTime(t.last_seen_at) : 'Not seen yet'}
                    </td>
                    <td>
                      <div className="inline-actions">
                        <button
                          type="button"
                          className="btn btn-sm"
                          onClick={() => {
                            setEditingToken(t);
                            setEditFolders(t.grants.map((g) => g.path_prefix).join(', '));
                            setEditMode(t.grants.some((g) => g.mode === 'write') ? 'write' : 'read');
                          }}
                        >
                          <Edit3 size={13} aria-hidden="true" />
                          Edit access
                        </button>
                        <button
                          type="button"
                          className="btn btn-danger btn-sm"
                          onClick={() => setRevokingToken(t)}
                        >
                          <Trash2 size={13} aria-hidden="true" />
                          Revoke
                        </button>
                      </div>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>

      {/* Add a person or PC Modal */}
      {inviteOpen && (
        <div className="modal-scrim" role="dialog" aria-modal="true" aria-labelledby="invite-modal-title">
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="invite-modal-title" className="section-title">
                Add a person or PC
              </h2>
              <button type="button" className="btn btn-ghost" aria-label="Close" onClick={() => setInviteOpen(false)}>
                <X size={16} />
              </button>
            </div>

            {!createdInvite ? (
              <form onSubmit={handleCreateInvite} className="modal-body">
                <div className="field">
                  <label htmlFor="inv-name" className="field-label">
                    Name (person or PC)
                  </label>
                  <input
                    id="inv-name"
                    className="input"
                    required
                    placeholder="Alex Laptop"
                    value={inviteName}
                    onChange={(e) => setInviteName(e.target.value)}
                  />
                </div>
                <div className="field">
                  <label htmlFor="inv-folders" className="field-label">
                    Folders (comma-separated)
                  </label>
                  <input
                    id="inv-folders"
                    className="input mono-ui"
                    value={inviteFolders}
                    onChange={(e) => setInviteFolders(e.target.value)}
                  />
                </div>
                <div className="field">
                  <label htmlFor="inv-access" className="field-label">
                    Permission
                  </label>
                  <select
                    id="inv-access"
                    className="input"
                    value={inviteMode}
                    onChange={(e) => setInviteMode(e.target.value as 'read' | 'write')}
                  >
                    <option value="write">Read and write</option>
                    <option value="read">Read only</option>
                  </select>
                </div>
                <p className="caption">
                  Single-use code expires in 24 hours. Contains no long-lived token; you still click Approve before access begins.
                </p>
                <div className="inline-actions" style={{ justifyContent: 'flex-end', marginTop: 12 }}>
                  <button type="button" className="btn" onClick={() => setInviteOpen(false)}>
                    Cancel
                  </button>
                  <button type="submit" className="btn btn-primary" disabled={creatingInvite}>
                    {creatingInvite ? 'Creating...' : 'Create invite command'}
                  </button>
                </div>
              </form>
            ) : (
              <div className="modal-body">
                <p className="caption">
                  Send one command to <strong>{createdInvite.invite.name}</strong>. When they run it, an approval prompt will appear here.
                </p>
                <div className="field">
                  <span className="field-label">Windows (PowerShell)</span>
                  <div className="code-copy-box">
                    <code>{createdInvite.windows_command}</code>
                    <button
                      type="button"
                      className="btn btn-sm"
                      onClick={() => void copyText('win', createdInvite.windows_command)}
                    >
                      {copiedKey === 'win' ? <Check size={14} /> : <Copy size={14} />}
                      {copiedKey === 'win' ? 'Copied' : 'Copy'}
                    </button>
                  </div>
                </div>
                <div className="field">
                  <span className="field-label">macOS &amp; Linux</span>
                  <div className="code-copy-box">
                    <code>{createdInvite.unix_command}</code>
                    <button
                      type="button"
                      className="btn btn-sm"
                      onClick={() => void copyText('unix', createdInvite.unix_command)}
                    >
                      {copiedKey === 'unix' ? <Check size={14} /> : <Copy size={14} />}
                      {copiedKey === 'unix' ? 'Copied' : 'Copy'}
                    </button>
                  </div>
                </div>
                <div className="inline-actions" style={{ justifyContent: 'flex-end', marginTop: 12 }}>
                  <button type="button" className="btn btn-primary" onClick={() => setInviteOpen(false)}>
                    Done
                  </button>
                </div>
              </div>
            )}
          </div>
        </div>
      )}

      {/* Phone QR Modal */}
      {phoneLink && (
        <div className="modal-scrim" role="dialog" aria-modal="true" aria-labelledby="phone-qr-title">
          <div className="paper-sheet modal-card" style={{ textAlign: 'center' }}>
            <div className="modal-head">
              <h2 id="phone-qr-title" className="section-title">
                <QrIcon size={16} style={{ marginRight: 6 }} />
                Open on a phone
              </h2>
              <button type="button" className="btn btn-ghost" aria-label="Close" onClick={() => setPhoneLink(null)}>
                <X size={16} />
              </button>
            </div>
            <div className="modal-body" style={{ alignItems: 'center' }}>
              <QrCode value={phoneLink.url} label="Single-use phone login QR code" />
              <p className="caption" style={{ marginTop: 12 }}>
                Single-use link expires in 5 minutes. Scan with your phone camera.
              </p>
              {phoneLink.self_signed_warning && (
                <div className="banner banner-warning" role="note" style={{ textAlign: 'left', marginTop: 8 }}>
                  <div className="banner-body">
                    <AlertTriangle size={16} aria-hidden="true" style={{ flexShrink: 0 }} />
                    <span className="caption">
                      Self-signed TLS mode: your phone browser will show a one-time certificate warning. Use Tailscale or your own domain for a trusted certificate.
                    </span>
                  </div>
                </div>
              )}
              <div className="code-copy-box" style={{ width: '100%', marginTop: 8 }}>
                <code style={{ wordBreak: 'break-all' }}>{phoneLink.url}</code>
                <button
                  type="button"
                  className="btn btn-sm"
                  onClick={() => void copyText('phone', phoneLink.url)}
                >
                  {copiedKey === 'phone' ? <Check size={14} /> : <Copy size={14} />}
                </button>
              </div>
            </div>
          </div>
        </div>
      )}

      {/* Edit Grants Modal */}
      {editingToken && (
        <div className="modal-scrim" role="dialog" aria-modal="true" aria-labelledby="edit-grants-title">
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="edit-grants-title" className="section-title">
                Edit access for {editingToken.label || editingToken.actor_name}
              </h2>
              <button type="button" className="btn btn-ghost" aria-label="Close" onClick={() => setEditingToken(null)}>
                <X size={16} />
              </button>
            </div>
            <form onSubmit={handleSaveGrants} className="modal-body">
              <div className="field">
                <label htmlFor="edit-folders" className="field-label">
                  Folders (comma-separated)
                </label>
                <input
                  id="edit-folders"
                  className="input mono-ui"
                  value={editFolders}
                  onChange={(e) => setEditFolders(e.target.value)}
                />
              </div>
              <div className="field">
                <label htmlFor="edit-mode" className="field-label">
                  Permission
                </label>
                <select
                  id="edit-mode"
                  className="input"
                  value={editMode}
                  onChange={(e) => setEditMode(e.target.value as 'read' | 'write')}
                >
                  <option value="write">Read and write</option>
                  <option value="read">Read only</option>
                </select>
              </div>
              <div className="inline-actions" style={{ justifyContent: 'flex-end', marginTop: 12 }}>
                <button type="button" className="btn" onClick={() => setEditingToken(null)}>
                  Cancel
                </button>
                <button type="submit" className="btn btn-primary">
                  Save access
                </button>
              </div>
            </form>
          </div>
        </div>
      )}
      {/* Revoke Access Confirmation Modal */}
      {revokingToken && (
        <div
          ref={revokeDialogRef}
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="revoke-confirm-title"
        >
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="revoke-confirm-title" className="section-title">
                Revoke access?
              </h2>
              <button
                type="button"
                className="btn btn-ghost"
                aria-label="Close"
                disabled={revoking}
                onClick={() => setRevokingToken(null)}
              >
                <X size={16} />
              </button>
            </div>
            <div className="modal-body">
              <p className="caption">
                Revoke access for <strong>{revokingToken.label || revokingToken.actor_name}</strong> immediately? It
                will no longer be able to read or write files until a new invite or token is issued.
              </p>
              <div className="inline-actions" style={{ justifyContent: 'flex-end', marginTop: 12 }}>
                <button
                  ref={revokeCancelRef}
                  type="button"
                  className="btn"
                  disabled={revoking}
                  onClick={() => setRevokingToken(null)}
                >
                  Cancel
                </button>
                <button
                  type="button"
                  className="btn btn-danger"
                  disabled={revoking}
                  onClick={() => void handleRevoke(revokingToken.id)}
                >
                  {revoking ? 'Revoking…' : 'Revoke access'}
                </button>
              </div>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
