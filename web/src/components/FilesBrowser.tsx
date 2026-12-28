import { DragEvent, useEffect, useMemo, useRef, useState } from 'react';
import {
  FileCode2,
  FileImage,
  FileSpreadsheet,
  FileText,
  FileVideo,
  Folder,
  FolderPlus,
  RefreshCw,
  Upload,
  WifiOff,
  XCircle,
} from 'lucide-react';
import { EntryMeta, SearchResultItem, SyncConnectionState } from '../api/client';
import {
  formatBytes,
  formatRelativeTime,
  isDefaultIgnoredName,
  parentPath,
  pathBreadcrumbs,
} from '../utils/format';
import {
  EmptyFolderIllustration,
  NoSearchMatchesIllustration,
  OfflineCatIllustration,
} from './Illustrations';
import { ActorStamp, StatusChip, StatusKind } from './StatusChip';
import { UploadJob } from './UploadTray';

interface FilesBrowserProps {
  currentPath: string;
  entries: EntryMeta[];
  loading: boolean;
  error: string | null;
  connectionState: SyncConnectionState;
  conflictCount: number;
  searchQuery: string;
  searchResults: SearchResultItem[];
  searchLoading: boolean;
  searchError: string | null;
  activeUploads: UploadJob[];
  onNavigate: (path: string) => void;
  onRetry: () => void;
  onOpenNewFolder: () => void;
  onTriggerUpload: () => void;
  onDropFiles: (files: FileList) => void;
  onClearSearch: () => void;
  onSelectFile: (entry: EntryMeta) => void;
}

function FileIcon({ entry }: { entry: EntryMeta }) {
  if (entry.is_dir) {
    return (
      <span className="file-icon folder" aria-hidden="true">
        <Folder size={16} strokeWidth={1.85} />
      </span>
    );
  }
  const lower = entry.name.toLowerCase();
  const mime = entry.mime_type ?? '';
  let Icon = FileText;
  if (lower.endsWith('.csv') || lower.endsWith('.xlsx')) {
    Icon = FileSpreadsheet;
  } else if (
    lower.endsWith('.svg') ||
    lower.endsWith('.html') ||
    lower.endsWith('.ts') ||
    lower.endsWith('.tsx') ||
    lower.endsWith('.js') ||
    lower.endsWith('.go') ||
    lower.endsWith('.json') ||
    lower.endsWith('.py')
  ) {
    Icon = FileCode2;
  } else if (mime.startsWith('image/') || /\.(png|jpe?g|webp|gif|avif)$/.test(lower)) {
    Icon = FileImage;
  } else if (mime.startsWith('video/') || /\.(mp4|webm|mov)$/.test(lower)) {
    Icon = FileVideo;
  }

  return (
    <span className={`file-icon${entry.is_conflict ? ' conflict' : ''}`} aria-hidden="true">
      <Icon size={16} strokeWidth={1.85} />
    </span>
  );
}

function getEntrySubtitle(entry: EntryMeta, uploadJob?: UploadJob): string {
  if (uploadJob && uploadJob.status === 'uploading') {
    return `Uploading chunk ${Math.min(uploadJob.completedChunks + 1, uploadJob.totalChunks)} of ${uploadJob.totalChunks}`;
  }
  if (isDefaultIgnoredName(entry.name)) {
    return 'Ignored by default rule';
  }
  if (entry.is_conflict) {
    return '2 copies kept · review conflict';
  }
  if (entry.is_dir) {
    return 'Folder';
  }
  const lower = entry.name.toLowerCase();
  if (lower.endsWith('.svg') || lower.endsWith('.html')) {
    return 'Source text preview only';
  }
  if (lower.endsWith('.md')) {
    return `Markdown · Rev ${entry.revision}`;
  }
  return entry.revision > 0 ? `Rev ${entry.revision}` : 'File';
}

function getEntryStatus(entry: EntryMeta, uploadJob?: UploadJob): { kind: StatusKind; label?: string } {
  if (uploadJob && uploadJob.status === 'uploading') {
    return { kind: 'syncing', label: `Syncing ${uploadJob.percent}%` };
  }
  if (isDefaultIgnoredName(entry.name)) {
    return { kind: 'ignored' };
  }
  if (entry.is_conflict) {
    return { kind: 'conflict' };
  }
  return { kind: 'synced' };
}

function renderHighlightedSnippet(snippet: string, query: string) {
  if (!query.trim()) return snippet;
  const escaped = query.trim().replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const parts = snippet.split(new RegExp(`(${escaped})`, 'gi'));
  return parts.map((part, idx) =>
    part.toLowerCase() === query.trim().toLowerCase() ? (
      <mark key={idx} className="snippet-mark">
        {part}
      </mark>
    ) : (
      part
    ),
  );
}

export function FilesBrowser({
  currentPath,
  entries,
  loading,
  error,
  connectionState,
  conflictCount,
  searchQuery,
  searchResults,
  searchLoading,
  searchError,
  activeUploads,
  onNavigate,
  onRetry,
  onOpenNewFolder,
  onTriggerUpload,
  onDropFiles,
  onClearSearch,
  onSelectFile,
}: FilesBrowserProps) {
  const [focusedIndex, setFocusedIndex] = useState<number>(-1);
  const [draggingOver, setDraggingOver] = useState(false);
  const dragCounter = useRef(0);

  const isSearching = searchQuery.trim().length > 0;
  const crumbs = useMemo(() => pathBreadcrumbs(currentPath), [currentPath]);
  const folderTitle = crumbs[crumbs.length - 1]?.label ?? 'Home';

  const uploadByPath = useMemo(() => {
    const map = new Map<string, UploadJob>();
    for (const j of activeUploads) {
      if (j.status === 'uploading' || j.status === 'paused') {
        map.set(j.targetPath, j);
      }
    }
    return map;
  }, [activeUploads]);

  const sortedEntries = useMemo(() => {
    return [...entries].sort((a, b) => {
      if (a.is_dir !== b.is_dir) return a.is_dir ? -1 : 1;
      return a.name.localeCompare(b.name, undefined, { sensitivity: 'base' });
    });
  }, [entries]);

  const { filenameMatches, contentMatches } = useMemo(() => {
    const q = searchQuery.trim().toLowerCase();
    const byName: SearchResultItem[] = [];
    const byContent: SearchResultItem[] = [];
    for (const item of searchResults) {
      if (item.name.toLowerCase().includes(q)) {
        byName.push(item);
      } else {
        byContent.push(item);
      }
    }
    return { filenameMatches: byName, contentMatches: byContent };
  }, [searchResults, searchQuery]);

  const activeList = useMemo(
    () => (isSearching ? [...filenameMatches, ...contentMatches] : sortedEntries),
    [isSearching, filenameMatches, contentMatches, sortedEntries],
  );

  useEffect(() => {
    setFocusedIndex(-1);
  }, [currentPath, searchQuery]);

  // Keyboard navigation: ArrowUp, ArrowDown, Enter, Backspace
  useEffect(() => {
    function handleKeyDown(e: KeyboardEvent) {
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

      if (e.key === 'ArrowDown') {
        if (activeList.length === 0) return;
        e.preventDefault();
        setFocusedIndex((prev) => (prev < activeList.length - 1 ? prev + 1 : 0));
      } else if (e.key === 'ArrowUp') {
        if (activeList.length === 0) return;
        e.preventDefault();
        setFocusedIndex((prev) => (prev > 0 ? prev - 1 : activeList.length - 1));
      } else if (e.key === 'Enter' && focusedIndex >= 0 && focusedIndex < activeList.length) {
        e.preventDefault();
        const item = activeList[focusedIndex];
        if (item.is_dir) onNavigate(item.path_nfc);
        else onSelectFile(item);
      } else if (e.key === 'Backspace' && !isSearching && currentPath !== '/') {
        e.preventDefault();
        onNavigate(parentPath(currentPath));
      }
    }

    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, [activeList, focusedIndex, currentPath, isSearching, onNavigate, onSelectFile]);

  function handleDragEnter(e: DragEvent) {
    e.preventDefault();
    dragCounter.current += 1;
    if (e.dataTransfer.types.includes('Files')) {
      setDraggingOver(true);
    }
  }

  function handleDragLeave(e: DragEvent) {
    e.preventDefault();
    dragCounter.current -= 1;
    if (dragCounter.current <= 0) {
      dragCounter.current = 0;
      setDraggingOver(false);
    }
  }

  function handleDragOver(e: DragEvent) {
    e.preventDefault();
  }

  function handleDrop(e: DragEvent) {
    e.preventDefault();
    dragCounter.current = 0;
    setDraggingOver(false);
    if (e.dataTransfer.files && e.dataTransfer.files.length > 0) {
      onDropFiles(e.dataTransfer.files);
    }
  }

  function renderRow(entry: EntryMeta, idx: number, snippet?: string) {
    const uploadJob = uploadByPath.get(entry.path_nfc);
    const status = getEntryStatus(entry, uploadJob);
    const ignored = isDefaultIgnoredName(entry.name);
    const isFocused = idx === focusedIndex;

    const rowClasses = [
      entry.is_conflict ? 'is-conflict' : '',
      ignored ? 'is-ignored' : '',
      isFocused ? 'is-focused' : '',
    ]
      .filter(Boolean)
      .join(' ');

    return (
      <tr
        key={entry.entry_id || entry.path_nfc}
        className={rowClasses}
        tabIndex={0}
        aria-selected={isFocused}
        onClick={() => {
          setFocusedIndex(idx);
          if (entry.is_dir) onNavigate(entry.path_nfc);
          else onSelectFile(entry);
        }}
        onKeyDown={(e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            if (entry.is_dir) onNavigate(entry.path_nfc);
            else onSelectFile(entry);
          }
        }}
      >
        <td>
          <div className="file-name-cell">
            <FileIcon entry={entry} />
            <div className="file-meta-col">
              <span className="file-name-text">
                {entry.name}
                {entry.is_dir ? '/' : ''}
              </span>
              <span className="file-sub">
                {isSearching && (
                  <span className="mono-num" style={{ marginRight: 6, opacity: 0.85 }}>
                    {parentPath(entry.path_nfc)}
                  </span>
                )}
                {snippet
                  ? renderHighlightedSnippet(snippet, searchQuery)
                  : getEntrySubtitle(entry, uploadJob)}
              </span>
            </div>
          </div>
        </td>
        <td className="col-author">
          {ignored ? (
            <span className="mono-num">Local only</span>
          ) : (
            <ActorStamp
              authorType={entry.author_type}
              authorName={entry.author_name}
              deviceName={entry.device_name}
            />
          )}
        </td>
        <td className="col-status">
          <StatusChip kind={status.kind} label={status.label} />
        </td>
        <td className="col-size mono-num">{entry.is_dir ? '—' : formatBytes(entry.size)}</td>
        <td className="col-time mono-num" title={entry.updated_at}>
          {ignored ? '—' : formatRelativeTime(entry.updated_at)}
        </td>
      </tr>
    );
  }

  return (
    <section
      aria-label={isSearching ? 'Search results' : 'Files browser'}
      className="dropzone-wrap"
      onDragEnter={handleDragEnter}
      onDragLeave={handleDragLeave}
      onDragOver={handleDragOver}
      onDrop={handleDrop}
    >
      <div className="page-header">
        <div>
          <nav className="breadcrumbs" aria-label="Breadcrumb">
            {isSearching ? (
              <span style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                <button
                  type="button"
                  className="breadcrumb-btn"
                  onClick={() => {
                    onClearSearch();
                    onNavigate('/');
                  }}
                >
                  Home
                </button>
                <span aria-hidden="true">/</span>
                <span aria-current="page">Search results</span>
              </span>
            ) : (
              crumbs.map((c, idx) => (
                <span key={c.path} style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                  {idx > 0 && <span aria-hidden="true">/</span>}
                  {idx === crumbs.length - 1 ? (
                    <span aria-current="page">{c.label}</span>
                  ) : (
                    <button
                      type="button"
                      className="breadcrumb-btn"
                      onClick={() => onNavigate(c.path)}
                    >
                      {c.label}
                    </button>
                  )}
                </span>
              ))
            )}
          </nav>

          <h1 className="page-title">
            {isSearching ? `Search: “${searchQuery.trim()}”` : folderTitle}
          </h1>
        </div>

        <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
          {conflictCount > 0 && (
            <StatusChip
              kind="conflict"
              label={`${conflictCount} conflict${conflictCount === 1 ? '' : 's'} to review`}
            />
          )}
          {isSearching && (
            <button type="button" className="btn btn-sm" onClick={onClearSearch}>
              Clear search
            </button>
          )}
        </div>
      </div>

      {connectionState === 'offline' && (
        <div className="banner banner-warn" role="status">
          <div className="banner-body">
            <WifiOff size={18} strokeWidth={1.85} aria-hidden="true" style={{ flexShrink: 0, marginTop: 2 }} />
            <div>
              <span className="banner-title">Offline · Waiting to reconnect</span>
              <p className="banner-text">
                Live updates are paused until your Onno hub is reachable again.
              </p>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={onRetry}>
            <RefreshCw size={14} strokeWidth={1.85} aria-hidden="true" />
            Retry
          </button>
        </div>
      )}

      {(error || searchError) && (
        <div className="banner banner-error" role="alert">
          <div className="banner-body">
            <XCircle size={18} strokeWidth={1.85} aria-hidden="true" style={{ flexShrink: 0, marginTop: 2 }} />
            <div>
              <span className="banner-title">Could not reach hub</span>
              <p className="banner-text">{searchError || error}</p>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={onRetry}>
            Retry
          </button>
        </div>
      )}

      <div className="paper-sheet" aria-busy={loading || searchLoading}>
        {draggingOver && (
          <div className="drop-overlay">
            <Upload size={28} strokeWidth={1.85} aria-hidden="true" />
            <span>Drop files to upload to {folderTitle}</span>
          </div>
        )}

        {loading || searchLoading ? (
          <div role="status" aria-label="Loading files">
            {[0, 1, 2, 3].map((n) => (
              <div key={n} className="skeleton-row">
                <div className="skeleton-bar" style={{ width: `${62 + (n % 3) * 12}%` }} />
                <div className="skeleton-bar" style={{ width: '75%' }} />
                <div className="skeleton-bar" style={{ width: '65%' }} />
                <div className="skeleton-bar" style={{ width: '50%' }} />
                <div className="skeleton-bar" style={{ width: '55%' }} />
              </div>
            ))}
          </div>
        ) : isSearching ? (
          activeList.length === 0 ? (
            <div className="empty-state">
              <NoSearchMatchesIllustration />
              <h2>No matching files</h2>
              <p>
                Nothing in your permitted folders matched “{searchQuery.trim()}” by file name or text
                content.
              </p>
              <div className="empty-actions">
                <button type="button" className="btn" onClick={onClearSearch}>
                  Clear search
                </button>
              </div>
            </div>
          ) : (
            <div>
              {filenameMatches.length > 0 && (
                <>
                  <div className="search-group-header">
                    <span>Filename matches</span>
                    <span>{filenameMatches.length}</span>
                  </div>
                  <table className="file-table">
                    <thead>
                      <tr>
                        <th>Name</th>
                        <th>Last changed by</th>
                        <th>Status</th>
                        <th>Size</th>
                        <th>Updated</th>
                      </tr>
                    </thead>
                    <tbody>
                      {filenameMatches.map((item, idx) =>
                        renderRow(item, idx, item.snippet || item.path_nfc),
                      )}
                    </tbody>
                  </table>
                </>
              )}

              {contentMatches.length > 0 && (
                <>
                  <div className="search-group-header">
                    <span>Text content matches</span>
                    <span>{contentMatches.length}</span>
                  </div>
                  <table className="file-table">
                    <thead>
                      <tr>
                        <th>Name</th>
                        <th>Last changed by</th>
                        <th>Status</th>
                        <th>Size</th>
                        <th>Updated</th>
                      </tr>
                    </thead>
                    <tbody>
                      {contentMatches.map((item, idx) =>
                        renderRow(
                          item,
                          filenameMatches.length + idx,
                          item.snippet || item.path_nfc,
                        ),
                      )}
                    </tbody>
                  </table>
                </>
              )}
            </div>
          )
        ) : connectionState === 'offline' && sortedEntries.length === 0 ? (
          <div className="empty-state">
            <OfflineCatIllustration />
            <h2>Hub is currently offline</h2>
            <p>Your Onno hub could not be reached. Check your connection and try again.</p>
            <div className="empty-actions">
              <button type="button" className="btn btn-primary" onClick={onRetry}>
                Retry connection
              </button>
            </div>
          </div>
        ) : sortedEntries.length === 0 ? (
          <div className="empty-state">
            <EmptyFolderIllustration />
            <h2>This folder is empty</h2>
            <p>
              Upload files, drag and drop from your computer, or create a folder to get started.
            </p>
            <div className="empty-actions">
              <button type="button" className="btn" onClick={onOpenNewFolder}>
                <FolderPlus size={16} strokeWidth={1.85} aria-hidden="true" />
                New folder
              </button>
              <button type="button" className="btn btn-primary" onClick={onTriggerUpload}>
                <Upload size={16} strokeWidth={1.85} aria-hidden="true" />
                Upload files
              </button>
            </div>
          </div>
        ) : (
          <table className="file-table">
            <thead>
              <tr>
                <th>Name</th>
                <th>Last changed by</th>
                <th>Status</th>
                <th>Size</th>
                <th>Updated</th>
              </tr>
            </thead>
            <tbody>{sortedEntries.map((entry, idx) => renderRow(entry, idx))}</tbody>
          </table>
        )}
      </div>
    </section>
  );
}
