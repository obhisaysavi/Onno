import { FormEvent, useCallback, useEffect, useState } from 'react';
import {
  Check,
  Copy,
  HardDrive,
  Info,
  Palette,
  Save,
  UserPlus,
  Users,
} from 'lucide-react';
import {
  api,
  HealthResponse,
  HubSettings,
  User,
  UserWithGrants,
} from '../api/client';
import { ThemePreference } from '../hooks/useTheme';
import { formatBytes, normalizePath } from '../utils/format';
import { StatusChip } from './StatusChip';

type SettingsTab = 'appearance' | 'storage' | 'members' | 'about';

interface SettingsViewProps {
  user: User;
  health: HealthResponse | null;
  themePreference: ThemePreference;
  onChangeTheme: (pref: ThemePreference) => void;
  onBackToFiles: () => void;
}

export function SettingsView({
  user,
  health,
  themePreference,
  onChangeTheme,
  onBackToFiles,
}: SettingsViewProps) {
  const isAdmin = user.role === 'admin';
  const [activeTab, setActiveTab] = useState<SettingsTab>('appearance');

  // Password change state
  const [currentPassword, setCurrentPassword] = useState('');
  const [newPassword, setNewPassword] = useState('');
  const [confirmPassword, setConfirmPassword] = useState('');
  const [pwSaving, setPwSaving] = useState(false);
  const [pwError, setPwError] = useState<string | null>(null);
  const [pwNotice, setPwNotice] = useState<string | null>(null);

  // Admin hub settings state
  const [hubSettings, setHubSettings] = useState<HubSettings | null>(null);
  const [retentionDays, setRetentionDays] = useState('90');
  const [maxFileSizeMiB, setMaxFileSizeMiB] = useState('0');
  const [diskReservePct, setDiskReservePct] = useState('5');
  const [agentReadsPerMin, setAgentReadsPerMin] = useState('600');
  const [agentWritesPerMin, setAgentWritesPerMin] = useState('120');
  const [deviceConcurrency, setDeviceConcurrency] = useState('8');
  const [settingsLoading, setSettingsLoading] = useState(false);
  const [settingsSaving, setSettingsSaving] = useState(false);
  const [settingsError, setSettingsError] = useState<string | null>(null);
  const [settingsNotice, setSettingsNotice] = useState<string | null>(null);

  // Admin members & invites state
  const [members, setMembers] = useState<UserWithGrants[]>([]);
  const [membersLoading, setMembersLoading] = useState(false);
  const [membersError, setMembersError] = useState<string | null>(null);
  const [membersNotice, setMembersNotice] = useState<string | null>(null);
  const [inviteHint, setInviteHint] = useState('');
  const [inviteScope, setInviteScope] = useState('/');
  const [inviteMode, setInviteMode] = useState<'read' | 'write'>('write');
  const [inviteCreating, setInviteCreating] = useState(false);
  const [generatedInviteUrl, setGeneratedInviteUrl] = useState<string | null>(null);
  const [copiedInvite, setCopiedInvite] = useState(false);

  const loadAdminSettings = useCallback(async () => {
    if (!isAdmin) return;
    setSettingsLoading(true);
    setSettingsError(null);
    try {
      const res = await api.getAdminSettings();
      const s = res.settings;
      setHubSettings(s);
      setRetentionDays(String(s.retention_days));
      setMaxFileSizeMiB(s.max_file_size_bytes > 0 ? String(Math.round(s.max_file_size_bytes / (1024 * 1024))) : '0');
      setDiskReservePct(String(s.disk_reserve_percent));
      setAgentReadsPerMin(String(s.agent_reads_per_min));
      setAgentWritesPerMin(String(s.agent_writes_per_min));
      setDeviceConcurrency(String(s.device_max_concurrent_transfers));
    } catch (err) {
      setSettingsError(err instanceof Error ? err.message : 'Failed to load hub settings.');
    } finally {
      setSettingsLoading(false);
    }
  }, [isAdmin]);

  const loadMembers = useCallback(async () => {
    if (!isAdmin) return;
    setMembersLoading(true);
    setMembersError(null);
    try {
      const res = await api.listUsers();
      setMembers(res.users ?? []);
    } catch (err) {
      setMembersError(err instanceof Error ? err.message : 'Failed to load hub members.');
    } finally {
      setMembersLoading(false);
    }
  }, [isAdmin]);

  useEffect(() => {
    if (activeTab === 'storage' && isAdmin) {
      void loadAdminSettings();
    } else if (activeTab === 'members' && isAdmin) {
      void loadMembers();
    }
  }, [activeTab, isAdmin, loadAdminSettings, loadMembers]);

  async function handleChangePassword(e: FormEvent) {
    e.preventDefault();
    setPwError(null);
    setPwNotice(null);
    if (!currentPassword) {
      setPwError('Enter your current password.');
      return;
    }
    if (newPassword.length < 12) {
      setPwError('New password must be at least 12 characters.');
      return;
    }
    if (newPassword !== confirmPassword) {
      setPwError('New password and confirmation do not match.');
      return;
    }
    setPwSaving(true);
    try {
      await api.changePassword({
        current_password: currentPassword,
        new_password: newPassword,
      });
      setCurrentPassword('');
      setNewPassword('');
      setConfirmPassword('');
      setPwNotice('Password updated. All other browser sessions were signed out.');
    } catch (err) {
      setPwError(err instanceof Error ? err.message : 'Failed to change password.');
    } finally {
      setPwSaving(false);
    }
  }

  async function handleSaveHubSettings(e: FormEvent) {
    e.preventDefault();
    setSettingsError(null);
    setSettingsNotice(null);
    const parsedRetention = Number.parseInt(retentionDays, 10);
    const parsedMaxMiB = Number.parseInt(maxFileSizeMiB, 10);
    const parsedReserve = Number.parseFloat(diskReservePct);
    const parsedReads = Number.parseInt(agentReadsPerMin, 10);
    const parsedWrites = Number.parseInt(agentWritesPerMin, 10);
    const parsedConc = Number.parseInt(deviceConcurrency, 10);

    if (!Number.isFinite(parsedRetention) || parsedRetention < 1) {
      setSettingsError('Retention days must be at least 1.');
      return;
    }
    if (!Number.isFinite(parsedMaxMiB) || parsedMaxMiB < 0) {
      setSettingsError('Max file size cap must be 0 (unlimited) or a positive integer in MiB.');
      return;
    }
    if (!Number.isFinite(parsedReserve) || parsedReserve <= 0 || parsedReserve > 50) {
      setSettingsError('Disk reserve percent must be between 0.5 and 50.');
      return;
    }

    setSettingsSaving(true);
    try {
      const res = await api.updateAdminSettings({
        retention_days: parsedRetention,
        max_file_size_bytes: parsedMaxMiB === 0 ? 0 : parsedMaxMiB * 1024 * 1024,
        disk_reserve_percent: parsedReserve,
        agent_reads_per_min: Number.isFinite(parsedReads) && parsedReads > 0 ? parsedReads : undefined,
        agent_writes_per_min: Number.isFinite(parsedWrites) && parsedWrites > 0 ? parsedWrites : undefined,
        device_max_concurrent_transfers:
          Number.isFinite(parsedConc) && parsedConc > 0 ? parsedConc : undefined,
      });
      setHubSettings(res.settings);
      setRetentionDays(String(res.settings.retention_days));
      setSettingsNotice('Hub storage and limit settings saved.');
    } catch (err) {
      setSettingsError(err instanceof Error ? err.message : 'Could not save hub settings.');
    } finally {
      setSettingsSaving(false);
    }
  }

  async function handleCreateInvite(e: FormEvent) {
    e.preventDefault();
    setInviteCreating(true);
    setMembersError(null);
    setCopiedInvite(false);
    try {
      const res = await api.createInvite({
        username_hint: inviteHint.trim() || undefined,
        grants: [{ path_prefix: normalizePath(inviteScope || '/'), mode: inviteMode }],
      });
      const url = `${window.location.origin}/?invite=${encodeURIComponent(res.token)}`;
      setGeneratedInviteUrl(url);
      setInviteHint('');
      setMembersNotice('Created a single-use 7-day member invite link.');
    } catch (err) {
      setMembersError(err instanceof Error ? err.message : 'Could not create invite link.');
    } finally {
      setInviteCreating(false);
    }
  }

  async function handleToggleDisable(member: UserWithGrants) {
    const nextDisabled = !member.disabled_at;
    setMembersError(null);
    try {
      await api.disableUser(member.id, nextDisabled);
      setMembersNotice(
        nextDisabled
          ? `Disabled @${member.username} and disconnected active sessions.`
          : `Re-enabled @${member.username}.`,
      );
      await loadMembers();
    } catch (err) {
      setMembersError(err instanceof Error ? err.message : 'Could not update member status.');
    }
  }

  return (
    <section aria-label="Settings" className="section-stack">
      <div className="page-header" style={{ marginBottom: 0 }}>
        <div>
          <h1 className="page-title">Settings</h1>
          <p className="field-hint" style={{ marginTop: 4 }}>
            Appearance, account security, hub storage limits, member invites, and sync guarantees.
          </p>
        </div>
        <button type="button" className="btn" onClick={onBackToFiles}>
          Back to Files
        </button>
      </div>

      <div className="settings-layout">
        <nav className="paper-sheet settings-tabs" aria-label="Settings sections">
          <button
            type="button"
            className={`settings-tab-btn${activeTab === 'appearance' ? ' active' : ''}`}
            aria-current={activeTab === 'appearance' ? 'page' : undefined}
            onClick={() => setActiveTab('appearance')}
          >
            <Palette size={16} strokeWidth={1.85} aria-hidden="true" />
            <span>Appearance &amp; Account</span>
          </button>

          {isAdmin && (
            <button
              type="button"
              className={`settings-tab-btn${activeTab === 'storage' ? ' active' : ''}`}
              aria-current={activeTab === 'storage' ? 'page' : undefined}
              onClick={() => setActiveTab('storage')}
            >
              <HardDrive size={16} strokeWidth={1.85} aria-hidden="true" />
              <span>Hub Storage &amp; Limits</span>
            </button>
          )}

          {isAdmin && (
            <button
              type="button"
              className={`settings-tab-btn${activeTab === 'members' ? ' active' : ''}`}
              aria-current={activeTab === 'members' ? 'page' : undefined}
              onClick={() => setActiveTab('members')}
            >
              <Users size={16} strokeWidth={1.85} aria-hidden="true" />
              <span>Members &amp; Invites</span>
            </button>
          )}

          <button
            type="button"
            className={`settings-tab-btn${activeTab === 'about' ? ' active' : ''}`}
            aria-current={activeTab === 'about' ? 'page' : undefined}
            onClick={() => setActiveTab('about')}
          >
            <Info size={16} strokeWidth={1.85} aria-hidden="true" />
            <span>About &amp; Limitations</span>
          </button>
        </nav>

        <div className="section-stack">
          {/* Appearance & Account */}
          {activeTab === 'appearance' && (
            <>
              <div className="paper-sheet">
                <div className="sheet-header">
                  <h2 className="sheet-title">Appearance</h2>
                </div>
                <div className="sheet-body">
                  <p className="banner-text" style={{ marginBottom: 12 }}>
                    Choose Light, Dark, or System theme for this browser. Stored locally in your browser preferences.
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
                </div>
              </div>

              <div className="paper-sheet">
                <div className="sheet-header">
                  <h2 className="sheet-title">Account &amp; Password</h2>
                  <span className="mono-num">
                    @{user.username} · {user.role}
                  </span>
                </div>
                <div className="sheet-body">
                  {pwNotice && (
                    <div className="banner banner-info" role="status">
                      <div className="banner-body">
                        <span className="banner-title">{pwNotice}</span>
                      </div>
                    </div>
                  )}
                  {pwError && (
                    <div className="banner banner-error" role="alert">
                      <div className="banner-body">
                        <span className="banner-title">{pwError}</span>
                      </div>
                    </div>
                  )}

                  <form onSubmit={handleChangePassword} className="auth-form" noValidate>
                    <div className="field">
                      <label className="field-label" htmlFor="pw-current">
                        Current password
                      </label>
                      <input
                        id="pw-current"
                        className="input"
                        type="password"
                        autoComplete="current-password"
                        value={currentPassword}
                        onChange={(e) => setCurrentPassword(e.target.value)}
                        required
                      />
                    </div>

                    <div className="form-grid-2">
                      <div className="field">
                        <label className="field-label" htmlFor="pw-new">
                          New password (min 12 chars)
                        </label>
                        <input
                          id="pw-new"
                          className="input"
                          type="password"
                          autoComplete="new-password"
                          value={newPassword}
                          onChange={(e) => setNewPassword(e.target.value)}
                          required
                        />
                      </div>

                      <div className="field">
                        <label className="field-label" htmlFor="pw-confirm">
                          Confirm new password
                        </label>
                        <input
                          id="pw-confirm"
                          className="input"
                          type="password"
                          autoComplete="new-password"
                          value={confirmPassword}
                          onChange={(e) => setConfirmPassword(e.target.value)}
                          required
                        />
                      </div>
                    </div>

                    <div>
                      <button type="submit" className="btn btn-primary" disabled={pwSaving}>
                        {pwSaving ? 'Updating password…' : 'Update password'}
                      </button>
                    </div>
                  </form>
                </div>
              </div>
            </>
          )}

          {/* Hub Storage & Limits (Admin) */}
          {activeTab === 'storage' && isAdmin && (
            <div className="paper-sheet">
              <div className="sheet-header">
                <h2 className="sheet-title">Hub Storage &amp; Limits</h2>
                <StatusChip kind="synced" label={health?.status === 'ok' ? 'Hub healthy' : 'Checking'} />
              </div>
              <div className="sheet-body">
                <div className="kv-grid" style={{ marginBottom: 18 }}>
                  <div className="kv-card">
                    <span className="kv-label">TLS Mode</span>
                    <span className="kv-value mono-num">{health?.tls_mode || '—'}</span>
                  </div>
                  <div className="kv-card">
                    <span className="kv-label">Safety Reserve Clamp</span>
                    <span className="kv-value mono-num">
                      {hubSettings
                        ? `${formatBytes(hubSettings.disk_reserve_min_bytes)} – ${formatBytes(hubSettings.disk_reserve_max_bytes)}`
                        : '1.0 GB – 10.0 GB'}
                    </span>
                  </div>
                  <div className="kv-card">
                    <span className="kv-label">Retention</span>
                    <span className="kv-value mono-num">
                      {hubSettings ? `${hubSettings.retention_days} days` : '90 days'}
                    </span>
                  </div>
                </div>

                {settingsNotice && (
                  <div className="banner banner-info" role="status">
                    <div className="banner-body">
                      <span className="banner-title">{settingsNotice}</span>
                    </div>
                  </div>
                )}
                {settingsError && (
                  <div className="banner banner-error" role="alert">
                    <div className="banner-body">
                      <span className="banner-title">{settingsError}</span>
                    </div>
                  </div>
                )}

                {settingsLoading ? (
                  <p className="field-hint">Loading hub settings…</p>
                ) : (
                  <form onSubmit={handleSaveHubSettings} className="auth-form" noValidate>
                    <div className="form-grid-2">
                      <div className="field">
                        <label className="field-label" htmlFor="setting-retention">
                          Version &amp; Trash retention (days)
                        </label>
                        <input
                          id="setting-retention"
                          className="input input-mono"
                          type="number"
                          min={1}
                          value={retentionDays}
                          onChange={(e) => setRetentionDays(e.target.value)}
                        />
                        <span className="field-hint">Current versions are never auto-pruned.</span>
                      </div>

                      <div className="field">
                        <label className="field-label" htmlFor="setting-max-file">
                          Max file size cap (MiB, 0 = unlimited)
                        </label>
                        <input
                          id="setting-max-file"
                          className="input input-mono"
                          type="number"
                          min={0}
                          value={maxFileSizeMiB}
                          onChange={(e) => setMaxFileSizeMiB(e.target.value)}
                        />
                      </div>

                      <div className="field">
                        <label className="field-label" htmlFor="setting-disk-reserve">
                          Disk safety reserve (%)
                        </label>
                        <input
                          id="setting-disk-reserve"
                          className="input input-mono"
                          type="number"
                          step="0.5"
                          min={0.5}
                          max={50}
                          value={diskReservePct}
                          onChange={(e) => setDiskReservePct(e.target.value)}
                        />
                        <span className="field-hint">Uploads fail early with HTTP 507 below reserve.</span>
                      </div>

                      <div className="field">
                        <label className="field-label" htmlFor="setting-concurrency">
                          Device max concurrent transfers
                        </label>
                        <input
                          id="setting-concurrency"
                          className="input input-mono"
                          type="number"
                          min={1}
                          max={64}
                          value={deviceConcurrency}
                          onChange={(e) => setDeviceConcurrency(e.target.value)}
                        />
                      </div>

                      <div className="field">
                        <label className="field-label" htmlFor="setting-reads-min">
                          Agent/API reads per minute
                        </label>
                        <input
                          id="setting-reads-min"
                          className="input input-mono"
                          type="number"
                          min={1}
                          value={agentReadsPerMin}
                          onChange={(e) => setAgentReadsPerMin(e.target.value)}
                        />
                      </div>

                      <div className="field">
                        <label className="field-label" htmlFor="setting-writes-min">
                          Agent/API writes per minute
                        </label>
                        <input
                          id="setting-writes-min"
                          className="input input-mono"
                          type="number"
                          min={1}
                          value={agentWritesPerMin}
                          onChange={(e) => setAgentWritesPerMin(e.target.value)}
                        />
                      </div>
                    </div>

                    <div>
                      <button type="submit" className="btn btn-primary" disabled={settingsSaving}>
                        <Save size={15} strokeWidth={1.85} aria-hidden="true" />
                        <span>{settingsSaving ? 'Saving…' : 'Save hub settings'}</span>
                      </button>
                    </div>
                  </form>
                )}
              </div>
            </div>
          )}

          {/* Members & Invites (Admin) */}
          {activeTab === 'members' && isAdmin && (
            <>
              <div className="paper-sheet">
                <div className="sheet-header">
                  <h2 className="sheet-title">
                    <UserPlus size={18} strokeWidth={1.85} aria-hidden="true" />
                    <span>Create Member Invite Link</span>
                  </h2>
                  <span className="field-hint">Single-use, expires in 7 days. No email server required.</span>
                </div>
                <div className="sheet-body">
                  {membersNotice && (
                    <div className="banner banner-info" role="status">
                      <div className="banner-body">
                        <span className="banner-title">{membersNotice}</span>
                      </div>
                    </div>
                  )}
                  {membersError && (
                    <div className="banner banner-error" role="alert">
                      <div className="banner-body">
                        <span className="banner-title">{membersError}</span>
                      </div>
                    </div>
                  )}

                  <form onSubmit={handleCreateInvite} className="auth-form" noValidate>
                    <div className="form-grid-2">
                      <div className="field">
                        <label className="field-label" htmlFor="invite-hint-input">
                          Suggested username (optional)
                        </label>
                        <input
                          id="invite-hint-input"
                          className="input"
                          type="text"
                          value={inviteHint}
                          onChange={(e) => setInviteHint(e.target.value)}
                          placeholder="e.g. alex"
                        />
                      </div>

                      <div className="field">
                        <label className="field-label" htmlFor="invite-scope-input">
                          Initial folder scope
                        </label>
                        <input
                          id="invite-scope-input"
                          className="input input-mono"
                          type="text"
                          value={inviteScope}
                          onChange={(e) => setInviteScope(e.target.value)}
                          placeholder="/shared"
                        />
                      </div>
                    </div>

                    <div className="inline-actions" style={{ justifyContent: 'space-between' }}>
                      <div className="segmented" role="radiogroup" aria-label="Invite folder access">
                        <button
                          type="button"
                          role="radio"
                          aria-checked={inviteMode === 'read'}
                          className={inviteMode === 'read' ? 'active' : ''}
                          onClick={() => setInviteMode('read')}
                        >
                          Read-only
                        </button>
                        <button
                          type="button"
                          role="radio"
                          aria-checked={inviteMode === 'write'}
                          className={inviteMode === 'write' ? 'active' : ''}
                          onClick={() => setInviteMode('write')}
                        >
                          Read-write
                        </button>
                      </div>

                      <button type="submit" className="btn btn-primary" disabled={inviteCreating}>
                        <UserPlus size={15} strokeWidth={1.85} aria-hidden="true" />
                        <span>{inviteCreating ? 'Generating…' : 'Create invite link'}</span>
                      </button>
                    </div>
                  </form>

                  {generatedInviteUrl && (
                    <div className="banner banner-warn" style={{ marginTop: 16, marginBottom: 0 }}>
                      <div className="banner-body">
                        <div style={{ minWidth: 0, flex: 1 }}>
                          <span className="banner-title">Single-use invite link</span>
                          <p className="banner-text">
                            Share this URL privately with the new member. It works once and expires in 7 days.
                          </p>
                          <div className="token-reveal-box">
                            <span data-testid="invite-link-url">{generatedInviteUrl}</span>
                            <button
                              type="button"
                              className="btn btn-sm btn-primary"
                              onClick={() => {
                                void navigator.clipboard
                                  .writeText(generatedInviteUrl)
                                  .then(() => setCopiedInvite(true))
                                  .catch(() => {});
                              }}
                            >
                              {copiedInvite ? (
                                <>
                                  <Check size={14} strokeWidth={1.85} aria-hidden="true" />
                                  <span>Copied</span>
                                </>
                              ) : (
                                <>
                                  <Copy size={14} strokeWidth={1.85} aria-hidden="true" />
                                  <span>Copy link</span>
                                </>
                              )}
                            </button>
                          </div>
                        </div>
                      </div>
                    </div>
                  )}
                </div>
              </div>

              <div className="paper-sheet">
                <div className="sheet-header">
                  <h2 className="sheet-title">
                    <Users size={18} strokeWidth={1.85} aria-hidden="true" />
                    <span>Hub Members</span>
                    <span className="mono-num">({members.length})</span>
                  </h2>
                </div>
                {membersLoading ? (
                  <div className="sheet-body">
                    <p className="field-hint">Loading members…</p>
                  </div>
                ) : (
                  <table className="file-table" aria-label="Hub members">
                    <thead>
                      <tr>
                        <th>Username</th>
                        <th>Role</th>
                        <th>Folder Grants</th>
                        <th>Status</th>
                        <th style={{ textAlign: 'right' }}>Actions</th>
                      </tr>
                    </thead>
                    <tbody>
                      {members.map((m) => (
                        <tr key={m.id}>
                          <td style={{ fontWeight: 600 }}>@{m.username}</td>
                          <td className="mono-num">{m.role}</td>
                          <td>
                            <span className="scope-pill">
                              {m.role === 'admin'
                                ? '/ (All folders)'
                                : (m.grants ?? [])
                                    .map((g) => `${g.path_prefix} (${g.mode})`)
                                    .join(', ') || 'No grants'}
                            </span>
                          </td>
                          <td>
                            <StatusChip
                              kind={m.disabled_at ? 'offline' : 'synced'}
                              label={m.disabled_at ? 'Disabled' : 'Active'}
                            />
                          </td>
                          <td style={{ textAlign: 'right' }}>
                            {m.id === user.id ? (
                              <span className="field-hint">Current user</span>
                            ) : (
                              <button
                                type="button"
                                className={`btn btn-sm${m.disabled_at ? '' : ' btn-danger'}`}
                                onClick={() => void handleToggleDisable(m)}
                              >
                                {m.disabled_at ? 'Re-enable' : 'Disable'}
                              </button>
                            )}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                )}
              </div>
            </>
          )}

          {/* About & Limitations */}
          {activeTab === 'about' && (
            <div className="paper-sheet">
              <div className="sheet-header">
                <h2 className="sheet-title">About Onno &amp; Sync Guarantees</h2>
              </div>
              <div className="sheet-body">
                <div className="kv-grid" style={{ marginBottom: 18 }}>
                  <div className="kv-card">
                    <span className="kv-label">Hub Version</span>
                    <span className="kv-value mono-num">v{health?.version || '0.1.0'}</span>
                  </div>
                  <div className="kv-card">
                    <span className="kv-label">Licence</span>
                    <span className="kv-value">Apache-2.0</span>
                  </div>
                  <div className="kv-card">
                    <span className="kv-label">Instance ID</span>
                    <span className="kv-value mono-num" style={{ fontSize: 12.5 }}>
                      {health?.instance_id || '—'}
                    </span>
                  </div>
                </div>

                <div className="banner banner-info" style={{ marginBottom: 0 }}>
                  <div className="banner-body">
                    <Info size={18} strokeWidth={1.85} aria-hidden="true" />
                    <div>
                      <span className="banner-title">
                        Eventual file-level sync — no POSIX file locking
                      </span>
                      <p className="banner-text" style={{ marginTop: 4 }}>
                        Onno is built for sharing documents, source files, media, and AI agent outputs across devices. It provides eventual file-level sync with 90-day revision history and non-destructive conflict copies, not POSIX file locking or live database hosting. Do not run active SQLite, Postgres, or other live database files directly inside a synced or mounted Onno folder.
                      </p>
                    </div>
                  </div>
                </div>
              </div>
            </div>
          )}
        </div>
      </div>
    </section>
  );
}
