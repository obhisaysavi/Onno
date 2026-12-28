/* File Preview, Inline Text Editor, 409 Conflict Diff Flow, and Details Drawer (spec/06-ui-design.md §8.3) */
import { useCallback, useEffect, useMemo, useState } from 'react';
import {
  AlertTriangle,
  ArrowLeft,
  Check,
  Clock,
  Download,
  File as FileIconGeneric,
  Pencil,
  Save,
  ShieldAlert,
  Trash2,
  WrapText,
  X,
} from 'lucide-react';
import {
  api,
  ConflictError,
  EntryMeta,
  RevisionMeta,
  saveTextFile,
} from '../api/client';
import { computeLineDiff, DiffLine, parseUnifiedDiff } from '../utils/diff';
import { classifyFile } from '../utils/fileTypes';
import { formatBytes, formatRelativeTime, pathBreadcrumbs } from '../utils/format';
import { DiffView } from './DiffView';
import { MarkdownView } from './MarkdownView';
import { PdfPreview } from './PdfPreview';
import { ActorStamp, StatusChip } from './StatusChip';

interface FilePreviewProps {
  entry: EntryMeta;
  initialRevision?: number;
  initialCompareRevision?: number;
  onBackToFolder: (folderPath: string) => void;
  onOpenHistory: (entry: EntryMeta) => void;
  onEntryUpdated: (entry: EntryMeta) => void;
  onEntryDeleted: (entry: EntryMeta) => void;
  onOpenFile: (entry: EntryMeta, notice?: string) => void;
}

type ViewTab = 'rendered' | 'source' | 'diff';

interface StaleSaveConflict {
  currentRevision?: number;
  author?: string;
  updatedAt?: string;
  diffLines: DiffLine[];
  diffTruncated: boolean;
  latestContent?: string;
}

export function FilePreview({
  entry: initialEntry,
  initialRevision,
  initialCompareRevision,
  onBackToFolder,
  onOpenHistory,
  onEntryUpdated,
  onEntryDeleted,
  onOpenFile,
}: FilePreviewProps) {
  const [entry, setEntry] = useState<EntryMeta>(initialEntry);
  const [viewingRevision, setViewingRevision] = useState<number | undefined>(initialRevision);
  const [revisions, setRevisions] = useState<RevisionMeta[]>([]);
  const [contentText, setContentText] = useState<string>('');
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  const fileType = useMemo(
    () => classifyFile(entry.name, entry.mime_type),
    [entry.name, entry.mime_type],
  );

  const defaultTab: ViewTab = fileType.kind === 'markdown' ? 'rendered' : 'source';
  const [activeTab, setActiveTab] = useState<ViewTab>(defaultTab);
  const [softWrap, setSoftWrap] = useState(true);

  // Inline editor state
  const [editing, setEditing] = useState(false);
  const [draftText, setDraftText] = useState('');
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState<string | null>(null);
  const [saveNotice, setSaveNotice] = useState<string | null>(null);

  // 409 Conflict state
  const [staleConflict, setStaleConflict] = useState<StaleSaveConflict | null>(null);

  // History diff comparison state (for unresolved conflict banner "Compare diff")
  const [compareDiffLines, setCompareDiffLines] = useState<DiffLine[] | null>(null);
  const [compareLabel, setCompareLabel] = useState<{ base: string; target: string }>({
    base: 'Previous revision',
    target: 'Current revision',
  });
  const [resolvingConflict, setResolvingConflict] = useState(false);
  const [deleting, setDeleting] = useState(false);

  const isTextKind =
    fileType.kind === 'markdown' || fileType.kind === 'code' || fileType.kind === 'html-svg';
  const isHistorical = viewingRevision !== undefined && viewingRevision !== entry.revision;
  const hasUnsaved = editing && draftText !== contentText;

  const crumbs = useMemo(() => pathBreadcrumbs(entry.path_nfc), [entry.path_nfc]);
  const downloadUrl = useMemo(
    () => api.fileDownloadUrl({ path: entry.path_nfc, revision: viewingRevision, download: true }),
    [entry.path_nfc, viewingRevision],
  );
  const inlineMediaUrl = useMemo(
    () => api.fileContentUrl({ path: entry.path_nfc, revision: viewingRevision }),
    [entry.path_nfc, viewingRevision],
  );

  const loadFile = useCallback(
    async (signal?: AbortSignal) => {
      setLoading(true);
      setLoadError(null);
      try {
        const [meta, hist] = await Promise.all([
          api.getFileMeta({ path: entry.path_nfc }).catch(() => entry),
          api.getFileHistory({ path: entry.path_nfc, limit: 50 }).catch(() => ({
            entry_id: entry.entry_id,
            path_nfc: entry.path_nfc,
            revisions: [] as RevisionMeta[],
          })),
        ]);
        if (signal?.aborted) return;
        setEntry(meta);
        setRevisions(hist.revisions ?? []);

        const kind = classifyFile(meta.name, meta.mime_type).kind;
        if (kind === 'markdown' || kind === 'code' || kind === 'html-svg') {
          const txt = await api.getFileContentText({
            path: meta.path_nfc,
            revision: viewingRevision,
            signal,
          });
          if (signal?.aborted) return;
          setContentText(txt);
          setDraftText(txt);

          if (initialCompareRevision && initialCompareRevision > 0) {
            const baseTxt = await api.getFileContentText({
              path: meta.path_nfc,
              revision: initialCompareRevision,
              signal,
            });
            if (signal?.aborted) return;
            setCompareDiffLines(computeLineDiff(baseTxt, txt));
            setCompareLabel({
              base: `Rev ${initialCompareRevision}`,
              target: `Rev ${meta.revision} (Current)`,
            });
            setActiveTab('diff');
          }
        }
      } catch (err) {
        if (signal?.aborted || (err instanceof DOMException && err.name === 'AbortError')) return;
        setLoadError(err instanceof Error ? err.message : 'Could not load file preview.');
      } finally {
        if (!signal?.aborted) setLoading(false);
      }
    },
    [entry.path_nfc, viewingRevision, initialCompareRevision], // eslint-disable-line react-hooks/exhaustive-deps
  );

  useEffect(() => {
    setEntry(initialEntry);
    setViewingRevision(initialRevision);
    setEditing(false);
    setStaleConflict(null);
    setCompareDiffLines(null);
    setSaveError(null);
    setSaveNotice(null);
    setActiveTab(
      initialCompareRevision
        ? 'diff'
        : classifyFile(initialEntry.name, initialEntry.mime_type).kind === 'markdown'
          ? 'rendered'
          : 'source',
    );
  }, [initialEntry.entry_id, initialEntry.path_nfc, initialRevision, initialCompareRevision]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    const ac = new AbortController();
    void loadFile(ac.signal);
    return () => ac.abort();
  }, [loadFile]);

  const handleSave = useCallback(
    async (opts?: { overrideExpectedRevision?: number; forceConflictCopy?: boolean }) => {
      setSaving(true);
      setSaveError(null);
      setSaveNotice(null);
      try {
        const expectedRev = opts?.overrideExpectedRevision ?? entry.revision;

        const updated = await saveTextFile({
          path: entry.path_nfc,
          content: draftText,
          expectedRevision: expectedRev,
          forceConflictCopy: opts?.forceConflictCopy,
        });

        setStaleConflict(null);
        setEditing(false);

        if (opts?.forceConflictCopy && updated.path_nfc !== entry.path_nfc) {
          onEntryUpdated(updated);
          onOpenFile(updated, `Saved separate copy as ${updated.name}.`);
          return;
        }

        setEntry(updated);
        setContentText(draftText);
        setViewingRevision(undefined);
        onEntryUpdated(updated);
        setSaveNotice(`Saved Rev ${updated.revision}.`);

        // Refresh history list in drawer
        const hist = await api.getFileHistory({ path: updated.path_nfc, limit: 50 }).catch(() => null);
        if (hist) setRevisions(hist.revisions ?? []);
      } catch (err) {
        if (err instanceof ConflictError) {
          // Fetch latest content so diff is always complete even if server returned 409 at init
          let latestText: string | undefined;
          let latestMeta: EntryMeta | undefined;
          try {
            const [m, t] = await Promise.all([
              api.getFileMeta({ path: entry.path_nfc }),
              api.getFileContentText({ path: entry.path_nfc }),
            ]);
            latestMeta = m;
            latestText = t;
          } catch {
            // fallback to server diff only
          }

          const diffLines =
            err.diff && err.diff.trim().length > 0
              ? parseUnifiedDiff(err.diff)
              : computeLineDiff(latestText ?? contentText, draftText);

          setStaleConflict({
            currentRevision: err.currentRevision ?? latestMeta?.revision,
            author: err.author ?? latestMeta?.author_name,
            updatedAt: err.updatedAt ?? latestMeta?.updated_at,
            diffLines,
            diffTruncated: err.diffTruncated,
            latestContent: latestText,
          });
          setActiveTab('diff');
        } else {
          setSaveError(err instanceof Error ? err.message : 'Could not save file.');
        }
      } finally {
        setSaving(false);
      }
    },
    [entry, draftText, contentText, onEntryUpdated, onOpenFile],
  );

  // Cmd/Ctrl+S keyboard shortcut in edit mode
  useEffect(() => {
    if (!editing) return;
    function onKeyDown(e: KeyboardEvent) {
      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 's') {
        e.preventDefault();
        if (!saving) void handleSave();
      }
    }
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [editing, saving, handleSave]);

  const handleUseLatest = async () => {
    setStaleConflict(null);
    setEditing(false);
    setViewingRevision(undefined);
    await loadFile();
    setSaveNotice('Reloaded the latest saved version.');
  };

  const handleCompareConflict = async () => {
    // If this is a conflict copy (e.g. foo.conflict-owner-20261228-181454.md), compare against sibling foo.md first.
    if (entry.is_conflict) {
      const siblingPath = entry.path_nfc.replace(/\.conflict-[^/.]+(?=\.[^/.]+$|$)/, '');
      if (siblingPath && siblingPath !== entry.path_nfc) {
        try {
          const siblingText = await api.getFileContentText({ path: siblingPath });
          const siblingName = siblingPath.split('/').pop() || siblingPath;
          setCompareDiffLines(computeLineDiff(siblingText, contentText));
          setCompareLabel({
            base: `${siblingName} (Original)`,
            target: `${entry.name} (Conflict copy)`,
          });
          setActiveTab('diff');
          return;
        } catch {
          // Fall back to previous revision if original sibling was moved or deleted.
        }
      }
    }
    const prevRev = revisions.find((r) => r.revision < entry.revision);
    if (!prevRev) {
      setCompareDiffLines(computeLineDiff('', contentText));
      setCompareLabel({ base: 'Empty', target: `Rev ${entry.revision}` });
      setActiveTab('diff');
      return;
    }
    try {
      const prevText = await api.getFileContentText({
        path: entry.path_nfc,
        revision: prevRev.revision,
      });
      setCompareDiffLines(computeLineDiff(prevText, contentText));
      setCompareLabel({
        base: `Rev ${prevRev.revision} (${prevRev.author_name || 'Unknown'})`,
        target: `Rev ${entry.revision} (${entry.author_name || 'Current'})`,
      });
      setActiveTab('diff');
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : 'Could not load revision diff.');
    }
  };

  const handleResolveConflict = async () => {
    setResolvingConflict(true);
    setSaveError(null);
    try {
      const updated = await api.resolveConflict(entry.entry_id);
      setEntry(updated);
      onEntryUpdated(updated);
      setSaveNotice('Conflict marked as resolved.');
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : 'Could not mark conflict resolved.');
    } finally {
      setResolvingConflict(false);
    }
  };

  const handleDeleteToTrash = async () => {
    setDeleting(true);
    setSaveError(null);
    try {
      await api.deleteEntry({ path: entry.path_nfc, entry_id: entry.entry_id });
      onEntryDeleted(entry);
    } catch (err) {
      setSaveError(err instanceof Error ? err.message : 'Could not move file to Trash.');
      setDeleting(false);
    }
  };

  const codeLines = useMemo(() => contentText.replace(/\r\n/g, '\n').split('\n'), [contentText]);
  const showDiffTab = Boolean(staleConflict || compareDiffLines);

  return (
    <section aria-label={`File preview: ${entry.name}`}>
      {/* Header */}
      <div className="page-header">
        <div style={{ minWidth: 0 }}>
          <nav className="breadcrumbs" aria-label="Breadcrumb">
            {crumbs.map((c, idx) => (
              <span key={c.path} style={{ display: 'inline-flex', alignItems: 'center', gap: 6 }}>
                {idx > 0 && <span aria-hidden="true">/</span>}
                {idx === crumbs.length - 1 ? (
                  <span aria-current="page">{c.label}</span>
                ) : (
                  <button
                    type="button"
                    className="breadcrumb-btn"
                    onClick={() => onBackToFolder(c.path)}
                  >
                    {c.label}
                  </button>
                )}
              </span>
            ))}
          </nav>

          <h1 className="page-title">
            <button
              type="button"
              className="btn btn-ghost btn-sm"
              onClick={() => onBackToFolder(crumbs.length > 1 ? crumbs[crumbs.length - 2].path : '/')}
              aria-label="Back to folder"
              style={{ marginLeft: -6 }}
            >
              <ArrowLeft size={18} strokeWidth={1.85} aria-hidden="true" />
            </button>
            <span style={{ wordBreak: 'break-word' }}>{entry.name}</span>
          </h1>
        </div>

        <div className="preview-header-actions">
          <button
            type="button"
            className="btn"
            onClick={() => onOpenHistory(entry)}
          >
            <Clock size={15} strokeWidth={1.85} aria-hidden="true" />
            <span>History ({Math.max(revisions.length, entry.revision)})</span>
          </button>

          <a href={downloadUrl} download={entry.name} className="btn">
            <Download size={15} strokeWidth={1.85} aria-hidden="true" />
            <span>Download</span>
          </a>

          {fileType.editable && !isHistorical && !editing && (
            <button
              type="button"
              className="btn btn-primary"
              onClick={() => {
                setDraftText(contentText);
                setEditing(true);
                setStaleConflict(null);
                setSaveNotice(null);
                setSaveError(null);
              }}
            >
              <Pencil size={15} strokeWidth={1.85} aria-hidden="true" />
              <span>Edit file</span>
            </button>
          )}

          {!isHistorical && !editing && (
            <button
              type="button"
              className="btn btn-ghost"
              disabled={deleting}
              onClick={() => void handleDeleteToTrash()}
              aria-label="Move to Trash"
              title="Move to Trash"
            >
              <Trash2 size={16} strokeWidth={1.85} aria-hidden="true" />
            </button>
          )}
        </div>
      </div>

      {/* Historical revision banner */}
      {isHistorical && (
        <div className="banner banner-info" role="status">
          <div className="banner-body">
            <Clock size={18} strokeWidth={1.85} aria-hidden="true" style={{ flexShrink: 0, marginTop: 2 }} />
            <div>
              <span className="banner-title">Viewing historical revision Rev {viewingRevision}</span>
              <p className="banner-text">
                Latest saved version is Rev {entry.revision}. Restore from History to make this the current version.
              </p>
            </div>
          </div>
          <button
            type="button"
            className="btn btn-sm"
            onClick={() => setViewingRevision(undefined)}
          >
            Return to latest
          </button>
        </div>
      )}

      {/* Unresolved conflict banner */}
      {entry.is_conflict && !staleConflict && (
        <div className="conflict-banner" role="alert">
          <div className="conflict-copy">
            <strong>
              <AlertTriangle
                size={15}
                strokeWidth={2}
                aria-hidden="true"
                style={{ verticalAlign: '-2px', marginRight: 6 }}
              />
              Two offline edits overlapped
            </strong>
            <p>Both copies were saved safely. Compare changes or mark this conflict resolved.</p>
          </div>
          <div className="conflict-actions">
            {isTextKind && (
              <button
                type="button"
                className="btn btn-sm"
                onClick={() => void handleCompareConflict()}
              >
                Compare diff
              </button>
            )}
            <button
              type="button"
              className="btn btn-sm btn-primary"
              disabled={resolvingConflict}
              onClick={() => void handleResolveConflict()}
            >
              <Check size={14} strokeWidth={2} aria-hidden="true" />
              {resolvingConflict ? 'Resolving…' : 'Mark resolved'}
            </button>
          </div>
        </div>
      )}

      {/* 409 Stale Save Conflict Card */}
      {staleConflict && (
        <div className="conflict-banner" role="alert">
          <div className="conflict-copy">
            <strong>
              <AlertTriangle
                size={15}
                strokeWidth={2}
                aria-hidden="true"
                style={{ verticalAlign: '-2px', marginRight: 6 }}
              />
              File changed while you were editing
            </strong>
            <p>
              {staleConflict.author ? `${staleConflict.author} saved ` : 'Someone else saved '}
              Rev {staleConflict.currentRevision ?? entry.revision + 1}
              {staleConflict.updatedAt ? ` (${formatRelativeTime(staleConflict.updatedAt)})` : ''}.
              Review the diff below and choose how to proceed.
            </p>
          </div>
          <div className="conflict-actions">
            <button
              type="button"
              className="btn btn-sm btn-primary"
              disabled={saving}
              onClick={() =>
                void handleSave({
                  overrideExpectedRevision: staleConflict.currentRevision ?? entry.revision + 1,
                })
              }
            >
              Keep mine
            </button>
            <button
              type="button"
              className="btn btn-sm"
              disabled={saving}
              onClick={() => void handleUseLatest()}
            >
              Use latest
            </button>
            <button
              type="button"
              className="btn btn-sm"
              disabled={saving}
              onClick={() => void handleSave({ forceConflictCopy: true })}
            >
              Save as separate copy
            </button>
          </div>
        </div>
      )}

      {saveError && (
        <div className="banner banner-error" role="alert">
          <div className="banner-body">
            <div>
              <span className="banner-title">Could not complete action</span>
              <p className="banner-text">{saveError}</p>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => setSaveError(null)}>
            Dismiss
          </button>
        </div>
      )}

      {saveNotice && (
        <div className="banner banner-info" role="status">
          <div className="banner-body">
            <div>
              <span className="banner-title">{saveNotice}</span>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => setSaveNotice(null)}>
            Dismiss
          </button>
        </div>
      )}

      {/* Main 2-column grid (document + right details drawer) */}
      <div className="preview-grid">
        <div className="paper-sheet" style={{ minWidth: 0 }}>
          {/* Toolbar */}
          <div className="preview-toolbar">
            <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
              {editing && !staleConflict ? (
                <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                  <button
                    type="button"
                    className="btn btn-sm btn-primary"
                    disabled={saving}
                    onClick={() => void handleSave()}
                  >
                    <Save size={14} strokeWidth={1.85} aria-hidden="true" />
                    <span>{saving ? 'Saving…' : 'Save'}</span>
                  </button>
                  <button
                    type="button"
                    className="btn btn-sm"
                    disabled={saving}
                    onClick={() => {
                      setEditing(false);
                      setDraftText(contentText);
                      setStaleConflict(null);
                    }}
                  >
                    <X size={14} strokeWidth={1.85} aria-hidden="true" />
                    <span>Cancel</span>
                  </button>
                  {hasUnsaved && (
                    <span className="unsaved-indicator" aria-live="polite">
                      <span className="unsaved-dot" aria-hidden="true" />
                      Unsaved changes
                    </span>
                  )}
                </div>
              ) : isTextKind ? (
                <div className="segmented" role="tablist" aria-label="Preview mode">
                  {fileType.kind === 'markdown' && (
                    <button
                      type="button"
                      role="tab"
                      aria-selected={activeTab === 'rendered'}
                      className={activeTab === 'rendered' ? 'active' : ''}
                      onClick={() => setActiveTab('rendered')}
                    >
                      Rendered
                    </button>
                  )}
                  <button
                    type="button"
                    role="tab"
                    aria-selected={activeTab === 'source'}
                    className={activeTab === 'source' ? 'active' : ''}
                    onClick={() => setActiveTab('source')}
                  >
                    Source
                  </button>
                  {showDiffTab && (
                    <button
                      type="button"
                      role="tab"
                      aria-selected={activeTab === 'diff'}
                      className={activeTab === 'diff' ? 'active' : ''}
                      onClick={() => setActiveTab('diff')}
                    >
                      Diff
                    </button>
                  )}
                </div>
              ) : (
                <span className="mono-num">{fileType.label}</span>
              )}

              {!editing && isTextKind && activeTab === 'source' && (
                <button
                  type="button"
                  className="btn btn-ghost btn-sm"
                  aria-pressed={softWrap}
                  onClick={() => setSoftWrap((w) => !w)}
                  title="Toggle soft line wrap"
                >
                  <WrapText size={14} strokeWidth={1.85} aria-hidden="true" />
                  <span>{softWrap ? 'Wrap: On' : 'Wrap: Off'}</span>
                </button>
              )}
            </div>

            <span className="mono-num">
              {fileType.label}
              {fileType.encoding ? ` · ${fileType.encoding}` : ''} · {formatBytes(entry.size)}
            </span>
          </div>

          {/* FR-12 HTML & SVG explicit safety notice */}
          {fileType.kind === 'html-svg' && (
            <div className="safety-strip" role="note">
              <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                <ShieldAlert size={16} strokeWidth={1.85} aria-hidden="true" />
                <span>Shown as source text for safety — download to open locally</span>
              </div>
              <a href={downloadUrl} download={entry.name} className="btn btn-sm">
                <Download size={13} strokeWidth={1.85} aria-hidden="true" />
                Download raw file
              </a>
            </div>
          )}

          {/* Content Stage */}
          {loading ? (
            <div className="empty-state" aria-busy="true">
              <p className="mono-num">Loading file…</p>
            </div>
          ) : loadError ? (
            <div className="empty-state">
              <h2>Could not load file</h2>
              <p>{loadError}</p>
              <button type="button" className="btn btn-primary" onClick={() => void loadFile()}>
                Retry
              </button>
            </div>
          ) : activeTab === 'diff' && staleConflict ? (
            <DiffView
              lines={staleConflict.diffLines}
              baseLabel={`Latest saved version (Rev ${staleConflict.currentRevision ?? entry.revision + 1})`}
              targetLabel="Your edits"
              truncated={staleConflict.diffTruncated}
            />
          ) : activeTab === 'diff' && compareDiffLines ? (
            <DiffView
              lines={compareDiffLines}
              baseLabel={compareLabel.base}
              targetLabel={compareLabel.target}
            />
          ) : editing ? (
            <div className="editor-wrap">
              <label htmlFor="onno-file-editor" className="sr-only">
                Edit {entry.name}
              </label>
              <textarea
                id="onno-file-editor"
                className="editor-textarea"
                value={draftText}
                onChange={(e) => setDraftText(e.target.value)}
                spellCheck={fileType.kind === 'markdown'}
                rows={18}
              />
              <div className="editor-footer">
                <span className="mono-num">
                  {draftText.split('\n').length} lines · Press Ctrl+S / ⌘S to save
                </span>
              </div>
            </div>
          ) : fileType.kind === 'markdown' && activeTab === 'rendered' ? (
            <MarkdownView source={contentText} />
          ) : isTextKind ? (
            <div className={`code-viewer${softWrap ? ' is-wrap' : ''}`}>
              <table className="code-table">
                <tbody>
                  {codeLines.map((line, idx) => (
                    <tr key={idx}>
                      <td className="code-line-num">{idx + 1}</td>
                      <td className="code-line-text">{line || '\u00A0'}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          ) : fileType.kind === 'image' ? (
            <div className="media-stage">
              <img src={inlineMediaUrl} alt={entry.name} className="media-image" />
            </div>
          ) : fileType.kind === 'audio' ? (
            <div className="media-stage">
              <audio controls src={inlineMediaUrl} className="media-audio">
                Your browser does not support audio playback.
              </audio>
            </div>
          ) : fileType.kind === 'video' ? (
            <div className="media-stage">
              <video controls src={inlineMediaUrl} className="media-video">
                Your browser does not support video playback.
              </video>
            </div>
          ) : fileType.kind === 'pdf' ? (
            <PdfPreview
              path={entry.path_nfc}
              revision={viewingRevision}
              downloadUrl={downloadUrl}
              fileName={entry.name}
            />
          ) : (
            <div className="empty-state">
              <span className="file-icon folder" style={{ width: 48, height: 48 }} aria-hidden="true">
                <FileIconGeneric size={22} strokeWidth={1.85} />
              </span>
              <h2>Preview is not available for this file type</h2>
              <p>
                {fileType.label} ({formatBytes(entry.size)}) · Rev {entry.revision}. Download the
                file to open it in your local app.
              </p>
              <div className="empty-actions">
                <a href={downloadUrl} download={entry.name} className="btn btn-primary">
                  <Download size={16} strokeWidth={1.85} aria-hidden="true" />
                  Download
                </a>
              </div>
            </div>
          )}
        </div>

        {/* Right Details Drawer */}
        <aside className="preview-drawer" aria-label="File details and recent history">
          <div className="detail-card">
            <h2 className="detail-heading">File details</h2>
            <dl className="meta-list">
              <dt>Status</dt>
              <dd>
                <StatusChip kind={entry.is_conflict ? 'conflict' : 'synced'} />
              </dd>
              <dt>Revision</dt>
              <dd className="mono-num">Rev {entry.revision}</dd>
              <dt>Size</dt>
              <dd className="mono-num">{formatBytes(entry.size)}</dd>
              <dt>Retention</dt>
              <dd>90 days</dd>
              <dt>Updated</dt>
              <dd className="mono-num" title={entry.updated_at}>
                {formatRelativeTime(entry.updated_at)}
              </dd>
            </dl>
          </div>

          <div className="detail-card">
            <h2 className="detail-heading">Recent history</h2>
            {revisions.length === 0 ? (
              <p className="field-hint">No revision records yet.</p>
            ) : (
              <ul className="rev-list">
                {revisions.slice(0, 3).map((rev, idx) => {
                  const isCurrent = rev.revision === entry.revision && idx === 0;
                  return (
                    <li
                      key={rev.id || rev.revision}
                      className={`rev-item${isCurrent ? ' current' : ''}`}
                    >
                      <div className="rev-top">
                        <button
                          type="button"
                          className="rev-num-btn"
                          onClick={() =>
                            setViewingRevision(isCurrent ? undefined : rev.revision)
                          }
                        >
                          Rev {rev.revision}
                          {isCurrent ? ' · Current' : ''}
                        </button>
                        <span className="rev-time" title={rev.created_at}>
                          {formatRelativeTime(rev.created_at)}
                        </span>
                      </div>
                      <ActorStamp
                        authorType={rev.author_type}
                        authorName={rev.author_name}
                        deviceName={rev.device_name}
                      />
                    </li>
                  );
                })}
              </ul>
            )}
            <button
              type="button"
              className="btn btn-sm"
              style={{ width: '100%', marginTop: 14 }}
              onClick={() => onOpenHistory(entry)}
            >
              View all history
            </button>
          </div>
        </aside>
      </div>
    </section>
  );
}
