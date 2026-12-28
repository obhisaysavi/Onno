import { ReactNode, RefObject, useEffect, useState } from 'react';
import {
  CheckSquare,
  Clock,
  EyeOff,
  FilePlus2,
  Folder,
  FolderPlus,
  KeyRound,
  LogOut,
  MonitorSmartphone,
  Moon,
  MoreHorizontal,
  Search,
  Settings,
  Share2,
  Sparkles,
  Sun,
  Trash2,
  Upload,
  Wrench,
  X,
} from 'lucide-react';
import { SyncConnectionState, User } from '../api/client';
import { ResolvedTheme } from '../hooks/useTheme';
import { BrandLogo } from './BrandLogo';
import { StatusChip } from './StatusChip';

export type NavSection =
  | 'start'
  | 'files'
  | 'sharing'
  | 'try'
  | 'tools'
  | 'history'
  | 'trash'
  | 'ignored'
  | 'devices'
  | 'tokens'
  | 'settings';

interface AppShellProps {
  activeSection: NavSection;
  onSelectSection: (section: NavSection) => void;
  user: User;
  hubVersion?: string;
  connectionState: SyncConnectionState;
  conflictCount: number;
  trashCount: number;
  pendingApprovalCount?: number;
  searchQuery: string;
  onSearchChange: (q: string) => void;
  searchInputRef: RefObject<HTMLInputElement | null>;
  resolvedTheme: ResolvedTheme;
  onToggleTheme: () => void;
  onOpenNewFolder: () => void;
  onOpenNewFile: () => void;
  onTriggerUpload: () => void;
  onLogout: () => void;
  children: ReactNode;
}

export function AppShell({
  activeSection,
  onSelectSection,
  user,
  hubVersion,
  connectionState,
  conflictCount,
  trashCount,
  pendingApprovalCount = 0,
  searchQuery,
  onSearchChange,
  searchInputRef,
  resolvedTheme,
  onToggleTheme,
  onOpenNewFolder,
  onOpenNewFile,
  onTriggerUpload,
  onLogout,
  children,
}: AppShellProps) {
  const [moreOpen, setMoreOpen] = useState(false);
  const [mobileSearchOpen, setMobileSearchOpen] = useState(false);

  useEffect(() => {
    if (!moreOpen) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMoreOpen(false);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [moreOpen]);

  const isOwner = user.role === 'admin';
  const displayName = (() => {
    try {
      if (!isOwner) return user.username;
      return localStorage.getItem('onno-display-name') || user.username;
    } catch {
      return user.username;
    }
  })();

  const navTo = (section: NavSection) => {
    if (section !== 'files' && searchQuery) {
      onSearchChange('');
    }
    onSelectSection(section);
    setMoreOpen(false);
  };

  return (
    <>
      <a href="#main-content" className="skip-link">
        Skip to content
      </a>

      <div className="app-shell">
        {/* Desktop Sidebar */}
        <aside className="sidebar" aria-label="Sidebar navigation">
          <div className="brand">
            <div className="brand-left">
              <BrandLogo size={36} />
              <div style={{ minWidth: 0 }}>
                <span className="brand-title">Onno</span>
                <span className="brand-tag">
                  {isOwner ? `home-hub · v${hubVersion || '0.1'}` : `shared · ${user.username}`}
                </span>
              </div>
            </div>
            <button
              type="button"
              className="btn btn-ghost"
              onClick={onToggleTheme}
              aria-label={resolvedTheme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'}
              title={resolvedTheme === 'dark' ? 'Light theme' : 'Dark theme'}
            >
              {resolvedTheme === 'dark' ? (
                <Sun size={16} strokeWidth={1.85} aria-hidden="true" />
              ) : (
                <Moon size={16} strokeWidth={1.85} aria-hidden="true" />
              )}
            </button>
          </div>

          <nav aria-label="Drive navigation">
            <span className="nav-section-label">Drive</span>
            <ul className="nav-list">
              {isOwner && (
                <li>
                  <button
                    type="button"
                    className={`nav-btn${activeSection === 'start' ? ' active' : ''}`}
                    aria-current={activeSection === 'start' ? 'page' : undefined}
                    onClick={() => navTo('start')}
                  >
                    <span className="nav-left">
                      <CheckSquare size={16} strokeWidth={1.85} aria-hidden="true" />
                      Getting started
                    </span>
                  </button>
                </li>
              )}
              <li>
                <button
                  type="button"
                  className={`nav-btn${activeSection === 'files' ? ' active' : ''}`}
                  aria-current={activeSection === 'files' ? 'page' : undefined}
                  onClick={() => navTo('files')}
                >
                  <span className="nav-left">
                    <Folder size={16} strokeWidth={1.85} aria-hidden="true" />
                    Files
                  </span>
                  {conflictCount > 0 && <span className="nav-badge">{conflictCount}</span>}
                </button>
              </li>
              <li>
                <button
                  type="button"
                  className={`nav-btn${activeSection === 'try' ? ' active' : ''}`}
                  aria-current={activeSection === 'try' ? 'page' : undefined}
                  onClick={() => navTo('try')}
                >
                  <span className="nav-left">
                    <Sparkles size={16} strokeWidth={1.85} aria-hidden="true" />
                    Things to try
                  </span>
                </button>
              </li>
              <li>
                <button
                  type="button"
                  className={`nav-btn${activeSection === 'tools' ? ' active' : ''}`}
                  aria-current={activeSection === 'tools' ? 'page' : undefined}
                  onClick={() => navTo('tools')}
                >
                  <span className="nav-left">
                    <Wrench size={16} strokeWidth={1.85} aria-hidden="true" />
                    Tools
                  </span>
                </button>
              </li>
              <li>
                <button
                  type="button"
                  className={`nav-btn${activeSection === 'history' ? ' active' : ''}`}
                  aria-current={activeSection === 'history' ? 'page' : undefined}
                  onClick={() => navTo('history')}
                >
                  <span className="nav-left">
                    <Clock size={16} strokeWidth={1.85} aria-hidden="true" />
                    History
                  </span>
                </button>
              </li>
              <li>
                <button
                  type="button"
                  className={`nav-btn${activeSection === 'trash' ? ' active' : ''}`}
                  aria-current={activeSection === 'trash' ? 'page' : undefined}
                  onClick={() => navTo('trash')}
                >
                  <span className="nav-left">
                    <Trash2 size={16} strokeWidth={1.85} aria-hidden="true" />
                    Trash
                  </span>
                  {trashCount > 0 && <span className="nav-count">{trashCount}</span>}
                </button>
              </li>
              {isOwner && (
                <li>
                  <button
                    type="button"
                    className={`nav-btn${activeSection === 'ignored' ? ' active' : ''}`}
                    aria-current={activeSection === 'ignored' ? 'page' : undefined}
                    onClick={() => navTo('ignored')}
                  >
                    <span className="nav-left">
                      <EyeOff size={16} strokeWidth={1.85} aria-hidden="true" />
                      Ignored
                    </span>
                  </button>
                </li>
              )}
            </ul>

            {isOwner && (
              <>
                <span className="nav-section-label">Sharing &amp; Devices</span>
                <ul className="nav-list">
                  <li>
                    <button
                      type="button"
                      className={`nav-btn${activeSection === 'sharing' ? ' active' : ''}`}
                      aria-current={activeSection === 'sharing' ? 'page' : undefined}
                      onClick={() => navTo('sharing')}
                    >
                      <span className="nav-left">
                        <Share2 size={16} strokeWidth={1.85} aria-hidden="true" />
                        Sharing
                      </span>
                      {pendingApprovalCount > 0 && <span className="nav-badge">{pendingApprovalCount}</span>}
                    </button>
                  </li>
                  <li>
                    <button
                      type="button"
                      className={`nav-btn${activeSection === 'devices' ? ' active' : ''}`}
                      aria-current={activeSection === 'devices' ? 'page' : undefined}
                      onClick={() => navTo('devices')}
                    >
                      <span className="nav-left">
                        <MonitorSmartphone size={16} strokeWidth={1.85} aria-hidden="true" />
                        Devices &amp; Agents
                      </span>
                    </button>
                  </li>
                  <li>
                    <button
                      type="button"
                      className={`nav-btn${activeSection === 'tokens' ? ' active' : ''}`}
                      aria-current={activeSection === 'tokens' ? 'page' : undefined}
                      onClick={() => navTo('tokens')}
                    >
                      <span className="nav-left">
                        <KeyRound size={16} strokeWidth={1.85} aria-hidden="true" />
                        Tokens
                      </span>
                    </button>
                  </li>
                  <li>
                    <button
                      type="button"
                      className={`nav-btn${activeSection === 'settings' ? ' active' : ''}`}
                      aria-current={activeSection === 'settings' ? 'page' : undefined}
                      onClick={() => navTo('settings')}
                    >
                      <span className="nav-left">
                        <Settings size={16} strokeWidth={1.85} aria-hidden="true" />
                        Settings
                      </span>
                    </button>
                  </li>
                </ul>
              </>
            )}
          </nav>

          <div className="sidebar-footer">
            <div className="sync-card" aria-live="polite">
              <div className="sync-card-head">
                <StatusChip
                  kind={connectionState}
                  label={
                    connectionState === 'synced'
                      ? 'Synced'
                      : connectionState === 'syncing'
                        ? 'Syncing'
                        : 'Offline'
                  }
                />
                <span className="mono-num">Live</span>
              </div>
              <p className="sync-meta">
                {connectionState === 'synced' && 'Connected to your Onno hub for live updates.'}
                {connectionState === 'syncing' && 'Connecting to hub event stream…'}
                {connectionState === 'offline' && 'Hub unreachable. Retrying automatically.'}
              </p>
            </div>

            <div className="account-row">
              <div style={{ minWidth: 0 }}>
                <span className="account-user">{displayName}</span>
                <span className="account-role">@{user.username} · {user.role}</span>
              </div>
              <button
                type="button"
                className="btn btn-ghost"
                onClick={onLogout}
                aria-label="Sign out"
                title="Sign out"
              >
                <LogOut size={16} strokeWidth={1.85} aria-hidden="true" />
              </button>
            </div>
          </div>
        </aside>

        {/* Main Column */}
        <div className="main-col">
          <header className="topbar">
            <div className="mobile-brand">
              <BrandLogo size={28} compact />
              <span className="brand-title" style={{ fontSize: 20 }}>
                Onno
              </span>
            </div>

            <div className="search-wrap">
              <Search size={15} strokeWidth={1.85} className="search-icon" aria-hidden="true" />
              <input
                ref={searchInputRef}
                className="search-input"
                type="search"
                placeholder="Search file names and text..."
                aria-label="Search files"
                value={searchQuery}
                onChange={(e) => {
                  onSearchChange(e.target.value);
                  if (activeSection !== 'files') onSelectSection('files');
                }}
              />
              {searchQuery ? (
                <button
                  type="button"
                  className="search-clear"
                  onClick={() => onSearchChange('')}
                  aria-label="Clear search"
                >
                  <X size={13} strokeWidth={1.85} aria-hidden="true" />
                </button>
              ) : (
                <span className="search-kbd" aria-hidden="true">
                  ⌘K
                </span>
              )}
            </div>

            <div className="topbar-actions">
              <button
                type="button"
                className="btn btn-ghost mobile-theme-btn"
                onClick={onToggleTheme}
                aria-label={resolvedTheme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'}
              >
                {resolvedTheme === 'dark' ? (
                  <Sun size={18} strokeWidth={1.85} aria-hidden="true" />
                ) : (
                  <Moon size={18} strokeWidth={1.85} aria-hidden="true" />
                )}
              </button>

              <button
                type="button"
                className="btn"
                onClick={onOpenNewFolder}
                aria-label="New folder"
              >
                <FolderPlus size={16} strokeWidth={1.85} aria-hidden="true" />
                <span className="btn-label-hide">New folder</span>
              </button>

              <button
                type="button"
                className="btn"
                onClick={onOpenNewFile}
                aria-label="New file"
              >
                <FilePlus2 size={16} strokeWidth={1.85} aria-hidden="true" />
                <span className="btn-label-hide">New file</span>
              </button>

              <button type="button" className="btn btn-primary" onClick={onTriggerUpload}>
                <Upload size={16} strokeWidth={1.85} aria-hidden="true" />
                <span>Upload</span>
              </button>
            </div>
          </header>

          <main className="content" id="main-content">
            {mobileSearchOpen && (
              <div className="mobile-search-bar">
                <div className="search-wrap">
                  <Search size={15} strokeWidth={1.85} className="search-icon" aria-hidden="true" />
                  <input
                    className="search-input"
                    type="search"
                    placeholder="Search file names and text..."
                    aria-label="Search files on mobile"
                    value={searchQuery}
                    onChange={(e) => {
                      onSearchChange(e.target.value);
                      if (activeSection !== 'files') onSelectSection('files');
                    }}
                    autoFocus
                  />
                  {searchQuery && (
                    <button
                      type="button"
                      className="search-clear"
                      onClick={() => onSearchChange('')}
                      aria-label="Clear mobile search"
                    >
                      <X size={13} strokeWidth={1.85} aria-hidden="true" />
                    </button>
                  )}
                </div>
              </div>
            )}
            {children}
          </main>
        </div>
      </div>

      {/* Phone Bottom Navigation */}
      <nav className="mobile-nav" aria-label="Mobile navigation">
        <button
          type="button"
          className={`mobile-nav-btn${activeSection === 'files' && !mobileSearchOpen ? ' active' : ''}`}
          onClick={() => {
            setMobileSearchOpen(false);
            navTo('files');
          }}
        >
          <Folder size={20} strokeWidth={1.85} aria-hidden="true" />
          <span>Files</span>
        </button>

        <button
          type="button"
          className={`mobile-nav-btn${mobileSearchOpen ? ' active' : ''}`}
          onClick={() => {
            setMoreOpen(false);
            setMobileSearchOpen((prev) => !prev);
            onSelectSection('files');
          }}
        >
          <Search size={20} strokeWidth={1.85} aria-hidden="true" />
          <span>Search</span>
        </button>

        {isOwner ? (
          <button
            type="button"
            className={`mobile-nav-btn${activeSection === 'devices' ? ' active' : ''}`}
            onClick={() => {
              setMobileSearchOpen(false);
              navTo('devices');
            }}
          >
            <MonitorSmartphone size={20} strokeWidth={1.85} aria-hidden="true" />
            <span>Devices</span>
          </button>
        ) : (
          <button
            type="button"
            className={`mobile-nav-btn${activeSection === 'history' ? ' active' : ''}`}
            onClick={() => {
              setMobileSearchOpen(false);
              navTo('history');
            }}
          >
            <Clock size={20} strokeWidth={1.85} aria-hidden="true" />
            <span>History</span>
          </button>
        )}

        <button
          type="button"
          className={`mobile-nav-btn${moreOpen ? ' active' : ''}`}
          aria-expanded={moreOpen}
          onClick={() => setMoreOpen((prev) => !prev)}
        >
          <MoreHorizontal size={20} strokeWidth={1.85} aria-hidden="true" />
          <span>More</span>
        </button>
      </nav>

      {/* Phone More Drawer */}
      {moreOpen && (
        <div
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-label="More navigation"
          onClick={(e) => {
            if (e.target === e.currentTarget) setMoreOpen(false);
          }}
        >
          <div className="more-drawer-sheet">
            <div className="modal-head">
              <h2 className="modal-title" style={{ fontSize: 19 }}>
                More
              </h2>
              <button
                type="button"
                className="btn btn-ghost"
                onClick={() => setMoreOpen(false)}
                aria-label="Close drawer"
              >
                <X size={18} strokeWidth={1.85} aria-hidden="true" />
              </button>
            </div>
            <ul className="nav-list">
              {isOwner && (
                <>
                  <li>
                    <button type="button" className="nav-btn" onClick={() => navTo('start')}>
                      <span className="nav-left">
                        <CheckSquare size={16} strokeWidth={1.85} aria-hidden="true" />
                        Getting started
                      </span>
                    </button>
                  </li>
                  <li>
                    <button type="button" className="nav-btn" onClick={() => navTo('sharing')}>
                      <span className="nav-left">
                        <Share2 size={16} strokeWidth={1.85} aria-hidden="true" />
                        Sharing
                      </span>
                      {pendingApprovalCount > 0 && <span className="nav-badge">{pendingApprovalCount}</span>}
                    </button>
                  </li>
                </>
              )}
              <li>
                <button type="button" className="nav-btn" onClick={() => navTo('try')}>
                  <span className="nav-left">
                    <Sparkles size={16} strokeWidth={1.85} aria-hidden="true" />
                    Things to try
                  </span>
                </button>
              </li>
              <li>
                <button type="button" className="nav-btn" onClick={() => navTo('tools')}>
                  <span className="nav-left">
                    <Wrench size={16} strokeWidth={1.85} aria-hidden="true" />
                    Tools
                  </span>
                </button>
              </li>
              <li>
                <button type="button" className="nav-btn" onClick={() => navTo('history')}>
                  <span className="nav-left">
                    <Clock size={16} strokeWidth={1.85} aria-hidden="true" />
                    History
                  </span>
                </button>
              </li>
              <li>
                <button type="button" className="nav-btn" onClick={() => navTo('trash')}>
                  <span className="nav-left">
                    <Trash2 size={16} strokeWidth={1.85} aria-hidden="true" />
                    Trash
                  </span>
                </button>
              </li>
              {isOwner && (
                <>
                  <li>
                    <button type="button" className="nav-btn" onClick={() => navTo('ignored')}>
                      <span className="nav-left">
                        <EyeOff size={16} strokeWidth={1.85} aria-hidden="true" />
                        Ignored
                      </span>
                    </button>
                  </li>
                  <li>
                    <button type="button" className="nav-btn" onClick={() => navTo('tokens')}>
                      <span className="nav-left">
                        <KeyRound size={16} strokeWidth={1.85} aria-hidden="true" />
                        Tokens
                      </span>
                    </button>
                  </li>
                  <li>
                    <button type="button" className="nav-btn" onClick={() => navTo('settings')}>
                      <span className="nav-left">
                        <Settings size={16} strokeWidth={1.85} aria-hidden="true" />
                        Settings
                      </span>
                    </button>
                  </li>
                </>
              )}
              <li>
                <button
                  type="button"
                  className="nav-btn"
                  onClick={() => {
                    setMoreOpen(false);
                    onLogout();
                  }}
                >
                  <span className="nav-left">
                    <LogOut size={16} strokeWidth={1.85} aria-hidden="true" />
                    Sign out (@{user.username})
                  </span>
                </button>
              </li>
            </ul>
          </div>
        </div>
      )}
    </>
  );
}
