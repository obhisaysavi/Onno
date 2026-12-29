import { ChangeEvent, useCallback, useEffect, useRef, useState } from 'react';
import {
  api,
  ApiError,
  EntryMeta,
  getStoredUser,
  HealthResponse,
  SearchResultItem,
  setSessionState,
  subscribeEvents,
  SyncConnectionState,
  uploadFileChunked,
  User,
} from './api/client';
import { AppShell, NavSection } from './components/AppShell';
import { AuthMode, AuthScreens } from './components/AuthScreens';
import { ChecklistView, RelativeUploadFile } from './components/ChecklistView';
import { CreateKind, CreateModal } from './components/CreateModal';
import { DevicesAgentsView } from './components/DevicesAgentsView';
import { ThingsToTryView, ToolsView } from './components/ExploreTabs';
import { FilePreview } from './components/FilePreview';
import { FilesBrowser } from './components/FilesBrowser';
import { HistoryView } from './components/HistoryView';
import { IgnoredView } from './components/IgnoredView';
import { SettingsView } from './components/SettingsView';
import { SharingView } from './components/SharingView';
import { TokensView } from './components/TokensView';
import { TrashView } from './components/TrashView';
import { UploadJob, UploadTray } from './components/UploadTray';
import { useTheme } from './hooks/useTheme';
import { joinPath, normalizePath, parentPath } from './utils/format';

interface UploadControlHandle {
  paused: boolean;
  cancelled: boolean;
  resumeWaiters: Array<() => void>;
  abortController: AbortController;
}

export function App() {
  const { preference, resolvedTheme, setPreference, toggleTheme } = useTheme();

  const [bootState, setBootState] = useState<'loading' | 'ready' | 'error'>('loading');
  const [bootError, setBootError] = useState<string | null>(null);
  const [health, setHealth] = useState<HealthResponse | null>(null);
  const [user, setUser] = useState<User | null>(getStoredUser);
  const [inviteToken, setInviteToken] = useState<string>(() => {
    const params = new URLSearchParams(window.location.search);
    return params.get('invite') ?? '';
  });

  // Workspace state
  const [activeSection, setActiveSection] = useState<NavSection>('start');
  const [pendingApprovalCount, setPendingApprovalCount] = useState(0);
  const [currentPath, setCurrentPath] = useState<string>('/');
  const [entries, setEntries] = useState<EntryMeta[]>([]);
  const [entriesLoading, setEntriesLoading] = useState(false);
  const [entriesError, setEntriesError] = useState<string | null>(null);
  const [conflictCount, setConflictCount] = useState(0);
  const [trashCount, setTrashCount] = useState(0);
  const [connectionState, setConnectionState] = useState<SyncConnectionState>('syncing');

  // Search state
  const [searchQuery, setSearchQuery] = useState('');
  const [searchResults, setSearchResults] = useState<SearchResultItem[]>([]);
  const [searchLoading, setSearchLoading] = useState(false);
  const [searchError, setSearchError] = useState<string | null>(null);

  // Modals, Preview & Uploads
  const [createKind, setCreateKind] = useState<CreateKind | null>(null);
  const [selectedFile, setSelectedFile] = useState<EntryMeta | null>(null);
  const [previewRevision, setPreviewRevision] = useState<number | undefined>(undefined);
  const [compareRevision, setCompareRevision] = useState<number | undefined>(undefined);
  const [historyTarget, setHistoryTarget] = useState<EntryMeta | null>(null);
  const [workspaceNotice, setWorkspaceNotice] = useState<string | null>(null);
  const [loginLinkError, setLoginLinkError] = useState<string | null>(null);
  const [uploadJobs, setUploadJobs] = useState<UploadJob[]>([]);

  const uploadControls = useRef<Map<string, UploadControlHandle>>(new Map());
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const searchInputRef = useRef<HTMLInputElement | null>(null);

  // Boot: check /api/v1/health and verify existing session cookie if setup is complete
  const bootstrap = useCallback(async () => {
    setBootState('loading');
    setBootError(null);
    try {
      const h = await api.getHealth();
      setHealth(h);

      // Auto-redeem single-use login link (?login_code=...) from `onno open` or phone QR code.
      const params = new URLSearchParams(window.location.search);
      const loginCode = params.get('login_code');
      if (loginCode) {
        try {
          const redeemed = await api.redeemLoginLink(loginCode);
          setUser(redeemed.user);
          if (redeemed.user.role !== 'admin') {
            setActiveSection('files');
          }
          params.delete('login_code');
          const cleanUrl = `${window.location.pathname}${params.toString() ? `?${params.toString()}` : ''}${window.location.hash}`;
          window.history.replaceState({}, '', cleanUrl);
          setBootState('ready');
          return;
        } catch (err) {
          params.delete('login_code');
          window.history.replaceState({}, '', window.location.pathname);
          setSessionState(null, null);
          setUser(null);
          setLoginLinkError(
            err instanceof ApiError
              ? err.message
              : 'Login link is invalid, expired, or already used. Run `onno open` for a fresh link.',
          );
          setBootState('ready');
          return;
        }
      }

      if (h.setup_required) {
        setUser(null);
        setBootState('ready');
        return;
      }

      // Probe authenticated endpoint to check if session cookie is active
      try {
        const status = await api.getOnboardingStatus();
        setPendingApprovalCount(status.pending_approvals ?? 0);
        if (!status.is_owner) {
          setActiveSection('files');
        }
        const stored = getStoredUser();
        setUser(
          stored ?? {
            id: 'session',
            username: status.is_owner ? 'owner' : 'member',
            role: status.is_owner ? 'admin' : 'member',
            created_at: new Date().toISOString(),
          },
        );
      } catch (err) {
        if (err instanceof ApiError && err.status === 401) {
          setSessionState(null, null);
          setUser(null);
        } else {
          throw err;
        }
      }
      setBootState('ready');
    } catch (err) {
      setBootError(
        err instanceof Error
          ? err.message
          : 'Could not reach your Onno hub. Check that the server is running.',
      );
      setBootState('error');
    }
  }, []);

  useEffect(() => {
    void bootstrap();
  }, [bootstrap]);

  const loadDirectory = useCallback(async (path: string) => {
    const norm = normalizePath(path);
    setEntriesLoading(true);
    setEntriesError(null);
    try {
      const [listRes, confRes, tCount] = await Promise.all([
        api.listEntries(norm, undefined, 100),
        api.listConflicts(norm, 50).catch(() => ({ entries: [] })),
        api.listTrashCount().catch(() => 0),
      ]);
      setEntries(listRes.entries ?? []);
      setConflictCount(confRes.entries?.length ?? 0);
      setTrashCount(tCount);
    } catch (err) {
      if (err instanceof ApiError && err.status === 401) {
        setSessionState(null, null);
        setUser(null);
        return;
      }
      setEntriesError(err instanceof Error ? err.message : 'Failed to load folder contents.');
    } finally {
      setEntriesLoading(false);
    }
  }, []);

  useEffect(() => {
    if (user && activeSection === 'files') {
      void loadDirectory(currentPath);
    }
  }, [user, activeSection, currentPath, loadDirectory]);

  // SSE live updates
  useEffect(() => {
    if (!user) return;
    const unsubscribe = subscribeEvents(health?.instance_id, {
      onConnectionChange: (state) => setConnectionState(state),
      onChange: () => {
        if (activeSection === 'files') {
          void loadDirectory(currentPath);
        }
      },
    });
    return unsubscribe;
  }, [user, health?.instance_id, activeSection, currentPath, loadDirectory]);

  // Debounced search
  useEffect(() => {
    if (!user) return;
    const trimmed = searchQuery.trim();
    if (!trimmed) {
      setSearchResults([]);
      setSearchError(null);
      setSearchLoading(false);
      return;
    }

    let cancelled = false;
    setSearchLoading(true);
    setSearchError(null);
    const timer = window.setTimeout(async () => {
      try {
        const res = await api.searchFiles(trimmed);
        if (!cancelled) {
          setSearchResults(res.results ?? []);
        }
      } catch (err) {
        if (!cancelled) {
          setSearchError(err instanceof Error ? err.message : 'Search failed.');
        }
      } finally {
        if (!cancelled) setSearchLoading(false);
      }
    }, 180);

    return () => {
      cancelled = true;
      window.clearTimeout(timer);
    };
  }, [user, searchQuery]);

  // Global keyboard shortcuts: Cmd/Ctrl+K, /, u
  useEffect(() => {
    if (!user) return;
    function onKeyDown(e: KeyboardEvent) {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        searchInputRef.current?.focus();
        return;
      }
      const target = e.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable)
      ) {
        return;
      }
      if (e.key === '/') {
        e.preventDefault();
        searchInputRef.current?.focus();
      } else if (e.key.toLowerCase() === 'u' && !e.metaKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        fileInputRef.current?.click();
      }
    }
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [user]);

  const enqueueUploads = useCallback(
    (files: File[] | FileList, targetFolder: string) => {
      const list = Array.from(files);
      for (const file of list) {
        const id = `${Date.now()}-${Math.random().toString(36).slice(2, 8)}`;
        const targetPath = joinPath(targetFolder, file.name);
        const totalChunks = Math.max(1, Math.ceil(file.size / (4 * 1024 * 1024)));

        const handle: UploadControlHandle = {
          paused: false,
          cancelled: false,
          resumeWaiters: [],
          abortController: new AbortController(),
        };
        uploadControls.current.set(id, handle);

        setUploadJobs((prev) => [
          ...prev,
          {
            id,
            fileName: file.name,
            targetPath,
            totalBytes: file.size,
            bytesSent: 0,
            completedChunks: 0,
            totalChunks,
            percent: 0,
            status: 'uploading',
          },
        ]);

        const controller = {
          isPaused: () => handle.paused,
          isCancelled: () => handle.cancelled,
          signal: handle.abortController.signal,
          waitWhilePaused: () =>
            new Promise<void>((resolve) => {
              if (!handle.paused || handle.cancelled) {
                resolve();
                return;
              }
              handle.resumeWaiters.push(resolve);
            }),
        };

        void uploadFileChunked({
          path: targetPath,
          file,
          controller,
          onProgress: (p) => {
            setUploadJobs((prev) =>
              prev.map((j) =>
                j.id === id
                  ? {
                      ...j,
                      completedChunks: p.completedChunks,
                      totalChunks: p.totalChunks,
                      bytesSent: p.bytesSent,
                      percent: p.percent,
                    }
                  : j,
              ),
            );
          },
        })
          .then(() => {
            setUploadJobs((prev) =>
              prev.map((j) => (j.id === id ? { ...j, status: 'done', percent: 100 } : j)),
            );
            void loadDirectory(targetFolder);
          })
          .catch((err) => {
            if (handle.cancelled || (err instanceof DOMException && err.name === 'AbortError')) {
              setUploadJobs((prev) =>
                prev.map((j) => (j.id === id ? { ...j, status: 'cancelled' } : j)),
              );
              return;
            }
            const isDiskReserve =
              err instanceof ApiError &&
              (err.status === 507 || err.code === 'insufficient_storage');
            setUploadJobs((prev) =>
              prev.map((j) =>
                j.id === id
                  ? {
                      ...j,
                      status: 'error',
                      isDiskReserveError: isDiskReserve,
                      errorMessage:
                        err instanceof Error ? err.message : 'Upload could not complete.',
                    }
                  : j,
              ),
            );
          })
          .finally(() => {
            uploadControls.current.delete(id);
          });
      }
    },
    [loadDirectory],
  );

  const enqueueRelativeUploads = useCallback(
    async (items: RelativeUploadFile[], baseFolder: string) => {
      const createdDirs = new Set<string>();
      for (const item of items) {
        const rel = item.relativePath.replace(/^\/+/, '');
        const lastSlash = rel.lastIndexOf('/');
        let folder = normalizePath(baseFolder);
        if (lastSlash > 0) {
          const subDir = rel.slice(0, lastSlash);
          folder = joinPath(baseFolder, subDir);
          if (!createdDirs.has(folder)) {
            createdDirs.add(folder);
            await api.createFolder(folder).catch(() => {});
          }
        }
        enqueueUploads([item.file], folder);
      }
    },
    [enqueueUploads],
  );

  const handlePauseUpload = useCallback((id: string) => {
    const h = uploadControls.current.get(id);
    if (!h) return;
    h.paused = true;
    setUploadJobs((prev) => prev.map((j) => (j.id === id ? { ...j, status: 'paused' } : j)));
  }, []);

  const handleResumeUpload = useCallback((id: string) => {
    const h = uploadControls.current.get(id);
    if (!h) return;
    h.paused = false;
    const waiters = h.resumeWaiters.splice(0);
    waiters.forEach((fn) => fn());
    setUploadJobs((prev) => prev.map((j) => (j.id === id ? { ...j, status: 'uploading' } : j)));
  }, []);

  const handleCancelUpload = useCallback((id: string) => {
    const h = uploadControls.current.get(id);
    if (!h) return;
    h.cancelled = true;
    h.paused = false;
    const waiters = h.resumeWaiters.splice(0);
    waiters.forEach((fn) => fn());
    h.abortController.abort();
  }, []);

  const handleFileInputChange = (e: ChangeEvent<HTMLInputElement>) => {
    if (e.target.files && e.target.files.length > 0) {
      enqueueUploads(e.target.files, currentPath);
      e.target.value = '';
    }
  };

  const handleCreateSubmit = async (name: string, initialContent?: string) => {
    const targetPath = joinPath(currentPath, name);
    if (createKind === 'folder') {
      await api.createFolder(targetPath);
      await loadDirectory(currentPath);
      return;
    }
    const blob = new Blob([initialContent ?? ''], { type: 'text/plain; charset=utf-8' });
    const ac = new AbortController();
    await uploadFileChunked({
      path: targetPath,
      file: blob,
      createOnly: true,
      controller: {
        isPaused: () => false,
        isCancelled: () => false,
        waitWhilePaused: async () => {},
        signal: ac.signal,
      },
    });
    await loadDirectory(currentPath);
  };

  if (bootState === 'loading') {
    return (
      <div className="auth-page" aria-busy="true">
        <div className="paper-sheet auth-card" style={{ textAlign: 'center' }}>
          <p className="mono-num">Connecting to Onno hub…</p>
        </div>
      </div>
    );
  }

  if (bootState === 'error') {
    return (
      <div className="auth-page">
        <div className="paper-sheet auth-card">
          <div className="banner banner-error" role="alert" style={{ marginBottom: 16 }}>
            <div className="banner-body">
              <div>
                <span className="banner-title">Could not reach hub</span>
                <p className="banner-text">{bootError}</p>
              </div>
            </div>
          </div>
          <button type="button" className="btn btn-primary" onClick={() => void bootstrap()}>
            Retry
          </button>
        </div>
      </div>
    );
  }

  if (!user) {
    const authMode: AuthMode = health?.setup_required
      ? 'setup'
      : inviteToken
        ? 'invite'
        : 'login';

    return (
      <AuthScreens
        mode={authMode}
        inviteToken={inviteToken}
        hubVersion={health?.version}
        initialError={loginLinkError}
        resolvedTheme={resolvedTheme}
        onToggleTheme={toggleTheme}
        onAuthenticated={(u) => {
          setLoginLinkError(null);
          setUser(u);
          if (inviteToken) {
            setInviteToken('');
            window.history.replaceState({}, '', '/');
          }
          if (health?.setup_required) {
            setHealth({ ...health, setup_required: false });
          }
        }}
      />
    );
  }

  return (
    <>
      <input
        ref={fileInputRef}
        type="file"
        multiple
        className="sr-only"
        aria-label="Choose files to upload"
        onChange={handleFileInputChange}
      />

      <AppShell
        activeSection={activeSection}
        onSelectSection={(sec) => {
          setActiveSection(sec);
          if (sec === 'files') {
            setSelectedFile(null);
            setPreviewRevision(undefined);
          } else if (sec === 'history') {
            setHistoryTarget(null);
          }
          setWorkspaceNotice(null);
        }}
        user={user}
        hubVersion={health?.version}
        connectionState={connectionState}
        conflictCount={conflictCount}
        trashCount={trashCount}
        pendingApprovalCount={pendingApprovalCount}
        searchQuery={searchQuery}
        onSearchChange={(q) => {
          setSearchQuery(q);
          if (q.trim()) {
            setSelectedFile(null);
            setPreviewRevision(undefined);
          }
        }}
        searchInputRef={searchInputRef}
        resolvedTheme={resolvedTheme}
        onToggleTheme={toggleTheme}
        onOpenNewFolder={() => setCreateKind('folder')}
        onOpenNewFile={() => setCreateKind('file')}
        onTriggerUpload={() => fileInputRef.current?.click()}
        onLogout={() => {
          void api.logout().finally(() => {
            setUser(null);
            setEntries([]);
            setCurrentPath('/');
            setSelectedFile(null);
            setHistoryTarget(null);
          });
        }}
      >
        {workspaceNotice && (
          <div className="banner banner-info" role="status">
            <div className="banner-body">
              <div>
                <span className="banner-title">{workspaceNotice}</span>
              </div>
            </div>
            <button type="button" className="btn btn-sm" onClick={() => setWorkspaceNotice(null)}>
              Dismiss
            </button>
          </div>
        )}

        {activeSection === 'start' ? (
          <ChecklistView
            onUploadFilesWithPaths={(items) => void enqueueRelativeUploads(items, currentPath)}
            onGoToSharing={() => setActiveSection('sharing')}
            onGoToFiles={() => setActiveSection('files')}
            onGoToTools={() => setActiveSection('tools')}
          />
        ) : activeSection === 'sharing' ? (
          <SharingView onPendingCountChange={setPendingApprovalCount} />
        ) : activeSection === 'try' ? (
          <ThingsToTryView />
        ) : activeSection === 'tools' ? (
          <ToolsView />
        ) : activeSection === 'files' && selectedFile ? (
          <FilePreview
            entry={selectedFile}
            initialRevision={previewRevision}
            initialCompareRevision={compareRevision}
            onBackToFolder={(folderPath) => {
              setSelectedFile(null);
              setPreviewRevision(undefined);
              setCompareRevision(undefined);
              setCurrentPath(normalizePath(folderPath));
              void loadDirectory(folderPath);
            }}
            onOpenHistory={(entry) => {
              setCompareRevision(undefined);
              setHistoryTarget(entry);
              setActiveSection('history');
            }}
            onEntryUpdated={(updated) => {
              setSelectedFile(updated);
              void loadDirectory(currentPath);
            }}
            onEntryDeleted={(deleted) => {
              setSelectedFile(null);
              setPreviewRevision(undefined);
              setCompareRevision(undefined);
              setWorkspaceNotice(`Moved ${deleted.name} to Trash.`);
              const folder = parentPath(deleted.path_nfc);
              setCurrentPath(folder);
              void loadDirectory(folder);
            }}
            onOpenFile={(nextEntry, notice) => {
              setSelectedFile(nextEntry);
              setPreviewRevision(undefined);
              setCompareRevision(undefined);
              if (notice) setWorkspaceNotice(notice);
            }}
          />
        ) : activeSection === 'files' ? (
          <FilesBrowser
            currentPath={currentPath}
            entries={entries}
            loading={entriesLoading}
            error={entriesError}
            connectionState={connectionState}
            conflictCount={conflictCount}
            searchQuery={searchQuery}
            searchResults={searchResults}
            searchLoading={searchLoading}
            searchError={searchError}
            activeUploads={uploadJobs}
            onNavigate={(nextPath) => {
              setCurrentPath(normalizePath(nextPath));
              setSearchQuery('');
              setWorkspaceNotice(null);
            }}
            onRetry={() => void loadDirectory(currentPath)}
            onOpenNewFolder={() => setCreateKind('folder')}
            onTriggerUpload={() => fileInputRef.current?.click()}
            onDropFiles={(files) => enqueueUploads(files, currentPath)}
            onClearSearch={() => setSearchQuery('')}
            onSelectFile={(entry) => {
              setSelectedFile(entry);
              setPreviewRevision(undefined);
              setCompareRevision(undefined);
              setWorkspaceNotice(null);
            }}
          />
        ) : activeSection === 'history' ? (
          <HistoryView
            targetEntry={historyTarget}
            onBackToFiles={() => {
              setHistoryTarget(null);
              setActiveSection('files');
            }}
            onPreviewRevision={(entry, rev) => {
              setSelectedFile(entry);
              setPreviewRevision(rev);
              setCompareRevision(undefined);
              setActiveSection('files');
            }}
            onCompareRevision={(entry, rev) => {
              setSelectedFile(entry);
              setPreviewRevision(undefined);
              setCompareRevision(rev);
              setActiveSection('files');
            }}
            onRestored={(updated) => {
              setSelectedFile(updated);
              setPreviewRevision(undefined);
              setCompareRevision(undefined);
              setHistoryTarget(null);
              setActiveSection('files');
              setWorkspaceNotice(`Restored ${updated.name} as Rev ${updated.revision}.`);
              void loadDirectory(parentPath(updated.path_nfc));
            }}
            onOpenFilePath={(path) => {
              void api
                .getFileMeta({ path })
                .then((meta) => {
                  setSelectedFile(meta);
                  setPreviewRevision(undefined);
                  setActiveSection('files');
                })
                .catch(() => {
                  setWorkspaceNotice(`Could not open ${path}. It may have been moved or deleted.`);
                });
            }}
          />
        ) : activeSection === 'trash' ? (
          <TrashView
            isAdmin={user.role === 'admin'}
            onTrashChanged={() => {
              void api.listTrashCount().then(setTrashCount).catch(() => {});
              void loadDirectory(currentPath);
            }}
            onRestoredEntry={() => {
              // TrashView renders its own restoration banner; avoid duplicate toasts.
            }}
          />
        ) : activeSection === 'devices' ? (
          <DevicesAgentsView />
        ) : activeSection === 'ignored' ? (
          <IgnoredView />
        ) : activeSection === 'tokens' ? (
          <TokensView currentUser={user} />
        ) : (
          <SettingsView
            user={user}
            health={health}
            themePreference={preference}
            onChangeTheme={setPreference}
            onBackToFiles={() => setActiveSection('files')}
          />
        )}
      </AppShell>

      {createKind && (
        <CreateModal
          kind={createKind}
          currentPath={currentPath}
          onClose={() => setCreateKind(null)}
          onSubmit={handleCreateSubmit}
        />
      )}

      <UploadTray
        jobs={uploadJobs}
        onPause={handlePauseUpload}
        onResume={handleResumeUpload}
        onCancel={handleCancelUpload}
        onClearFinished={() =>
          setUploadJobs((prev) =>
            prev.filter((j) => j.status === 'uploading' || j.status === 'paused'),
          )
        }
      />
    </>
  );
}
