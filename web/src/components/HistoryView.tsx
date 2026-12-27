/* Version History & Non-Destructive Restore (spec/06-ui-design.md §8.4, FR-8) */
import { useCallback, useEffect, useState } from 'react';
import { ArrowLeft, Clock, Eye, GitCompareArrows, RotateCcw, X } from 'lucide-react';
import { api, ChangeEvent, EntryMeta, RevisionMeta } from '../api/client';
import { classifyFile } from '../utils/fileTypes';
import { formatBytes, formatRelativeTime } from '../utils/format';
import { EmptyFolderIllustration } from './Illustrations';
import { ActorStamp } from './StatusChip';

interface HistoryViewProps {
  targetEntry: EntryMeta | null;
  onBackToFiles: () => void;
  onPreviewRevision: (entry: EntryMeta, revision: number) => void;
  onCompareRevision: (entry: EntryMeta, revision: number) => void;
  onRestored: (entry: EntryMeta) => void;
  onOpenFilePath: (path: string) => void;
}

export function HistoryView({
  targetEntry,
  onBackToFiles,
  onPreviewRevision,
  onCompareRevision,
  onRestored,
  onOpenFilePath,
}: HistoryViewProps) {
  const [revisions, setRevisions] = useState<RevisionMeta[]>([]);
  const [recentChanges, setRecentChanges] = useState<ChangeEvent[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [restoreTarget, setRestoreTarget] = useState<RevisionMeta | null>(null);
  const [restoring, setRestoring] = useState(false);
  const [restoreError, setRestoreError] = useState<string | null>(null);

  const loadHistory = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      if (targetEntry) {
        const res = await api.getFileHistory({
          path: targetEntry.path_nfc,
          entryId: targetEntry.entry_id,
          limit: 100,
        });
        setRevisions(res.revisions ?? []);
      } else {
        const res = await api.listChanges(0, 50);
        const list = [...(res.changes ?? [])].reverse();
        setRecentChanges(list);
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not load version history.');
    } finally {
      setLoading(false);
    }
  }, [targetEntry]);

  useEffect(() => {
    void loadHistory();
  }, [loadHistory]);

  // Close restore modal on Escape (respecting busy state)
  useEffect(() => {
    if (!restoreTarget) return;
    function onKeyDown(e: KeyboardEvent) {
      if (e.key === 'Escape' && !restoring) {
        setRestoreTarget(null);
      }
    }
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [restoreTarget, restoring]);

  const handleConfirmRestore = async () => {
    if (!targetEntry || !restoreTarget) return;
    setRestoring(true);
    setRestoreError(null);
    try {
      const updated = await api.restoreFile({
        entry_id: targetEntry.entry_id,
        path: targetEntry.path_nfc,
        target_revision: restoreTarget.revision,
      });
      setRestoreTarget(null);
      onRestored(updated);
    } catch (err) {
      setRestoreError(err instanceof Error ? err.message : 'Could not restore revision.');
    } finally {
      setRestoring(false);
    }
  };

  if (!targetEntry) {
    return (
      <section aria-label="Recent version history">
        <div className="page-header">
          <div>
            <h1 className="page-title">Version History</h1>
            <p className="field-hint" style={{ marginTop: 4 }}>
              Recent file revisions across your drive. Old versions are kept for 90 days; current versions are never auto-pruned.
            </p>
          </div>
          <button type="button" className="btn" onClick={onBackToFiles}>
            <ArrowLeft size={15} strokeWidth={1.85} aria-hidden="true" />
            Back to Files
          </button>
        </div>

        {error && (
          <div className="banner banner-error" role="alert">
            <div className="banner-body">
              <div>
                <span className="banner-title">Could not load history</span>
                <p className="banner-text">{error}</p>
              </div>
            </div>
            <button type="button" className="btn btn-sm" onClick={() => void loadHistory()}>
              Retry
            </button>
          </div>
        )}

        <div className="paper-sheet" aria-busy={loading}>
          {loading ? (
            <div className="empty-state">
              <p className="mono-num">Loading recent changes…</p>
            </div>
          ) : recentChanges.length === 0 ? (
            <div className="empty-state">
              <EmptyFolderIllustration />
              <h2>No revision history yet</h2>
              <p>Create or edit a file to start building a 90-day revision timeline.</p>
              <button type="button" className="btn btn-primary" onClick={onBackToFiles}>
                Browse Files
              </button>
            </div>
          ) : (
            <table className="file-table">
              <thead>
                <tr>
                  <th>Path</th>
                  <th>Event</th>
                  <th>Revision</th>
                  <th>Actions</th>
                </tr>
              </thead>
              <tbody>
                {recentChanges.map((ev) => (
                  <tr key={ev.change_id}>
                    <td>
                      <span className="file-name-text">{ev.path_nfc}</span>
                    </td>
                    <td>
                      <span className="status-chip status-cloud">{ev.event_type}</span>
                    </td>
                    <td className="mono-num">{ev.revision ? `Rev ${ev.revision}` : '—'}</td>
                    <td>
                      {ev.event_type !== 'delete' && (
                        <button
                          type="button"
                          className="btn btn-sm"
                          onClick={() => onOpenFilePath(ev.path_nfc)}
                        >
                          Open file
                        </button>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          )}
        </div>
      </section>
    );
  }

  const latestRev = revisions[0]?.revision ?? targetEntry.revision;
  const targetKind = classifyFile(targetEntry.name, targetEntry.mime_type).kind;
  const canDiffTarget =
    targetKind === 'markdown' || targetKind === 'code' || targetKind === 'html-svg';

  return (
    <section aria-label={`Version history for ${targetEntry.name}`}>
      <div className="page-header">
        <div>
          <p className="breadcrumbs">{targetEntry.path_nfc}</p>
          <h1 className="page-title">
            <Clock size={22} strokeWidth={1.85} aria-hidden="true" />
            <span>History · {targetEntry.name}</span>
          </h1>
          <p className="field-hint" style={{ marginTop: 4 }}>
            Old revisions are kept for 90 days. Restoring creates a new revision and never deletes history.
          </p>
        </div>
        <button
          type="button"
          className="btn"
          onClick={() => onPreviewRevision(targetEntry, latestRev)}
        >
          <ArrowLeft size={15} strokeWidth={1.85} aria-hidden="true" />
          Back to file
        </button>
      </div>

      {error && (
        <div className="banner banner-error" role="alert">
          <div className="banner-body">
            <div>
              <span className="banner-title">Could not load file history</span>
              <p className="banner-text">{error}</p>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => void loadHistory()}>
            Retry
          </button>
        </div>
      )}

      <div className="paper-sheet" aria-busy={loading}>
        {loading ? (
          <div className="empty-state">
            <p className="mono-num">Loading revisions…</p>
          </div>
        ) : revisions.length === 0 ? (
          <div className="empty-state">
            <h2>No revisions found</h2>
            <p>This file does not have any saved revisions yet.</p>
          </div>
        ) : (
          <table className="file-table history-table">
            <thead>
              <tr>
                <th>Revision</th>
                <th>Changed by</th>
                <th>Size</th>
                <th>Saved</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {revisions.map((rev, idx) => {
                const isCurrent = idx === 0;
                const prev = revisions[idx + 1];
                const delta = prev ? rev.size - prev.size : null;
                return (
                  <tr key={rev.id || rev.revision} style={{ cursor: 'default' }}>
                    <td>
                      <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                        <span className="rev-num">Rev {rev.revision}</span>
                        {isCurrent && (
                          <span className="status-chip status-synced">Current</span>
                        )}
                        {rev.merge_parent_rev_id && (
                          <span className="status-chip status-syncing">Auto-merged</span>
                        )}
                      </div>
                      {isCurrent && (
                        <span className="file-sub">Never auto-pruned</span>
                      )}
                    </td>
                    <td>
                      <ActorStamp
                        authorType={rev.author_type}
                        authorName={rev.author_name}
                        deviceName={rev.device_name}
                      />
                    </td>
                    <td className="mono-num">
                      {formatBytes(rev.size)}
                      {delta !== null && delta !== 0 && (
                        <span className="file-sub">
                          {delta > 0 ? `+${formatBytes(delta)}` : `−${formatBytes(Math.abs(delta))}`}
                        </span>
                      )}
                    </td>
                    <td className="mono-num" title={rev.created_at}>
                      {formatRelativeTime(rev.created_at)}
                    </td>
                    <td>
                      <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
                        <button
                          type="button"
                          className="btn btn-sm"
                          onClick={() => onPreviewRevision(targetEntry, rev.revision)}
                        >
                          <Eye size={14} strokeWidth={1.85} aria-hidden="true" />
                          Preview
                        </button>
                        {!isCurrent && canDiffTarget && (
                          <button
                            type="button"
                            className="btn btn-sm"
                            onClick={() => onCompareRevision(targetEntry, rev.revision)}
                          >
                            <GitCompareArrows size={14} strokeWidth={1.85} aria-hidden="true" />
                            Compare with current
                          </button>
                        )}
                        {!isCurrent && (
                          <button
                            type="button"
                            className="btn btn-sm btn-primary"
                            onClick={() => {
                              setRestoreError(null);
                              setRestoreTarget(rev);
                            }}
                          >
                            <RotateCcw size={14} strokeWidth={1.85} aria-hidden="true" />
                            Restore
                          </button>
                        )}
                      </div>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>

      {/* Non-destructive Restore confirmation modal */}
      {restoreTarget && (
        <div
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="restore-rev-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !restoring) setRestoreTarget(null);
          }}
        >
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="restore-rev-title" className="modal-title">
                Restore Rev {restoreTarget.revision}?
              </h2>
              <button
                type="button"
                className="btn btn-ghost"
                onClick={() => setRestoreTarget(null)}
                disabled={restoring}
                aria-label="Close modal"
              >
                <X size={18} strokeWidth={1.85} aria-hidden="true" />
              </button>
            </div>
            <p className="banner-text">
              Restore Rev {restoreTarget.revision} of <strong>{targetEntry.name}</strong> as a new
              revision? Rev {latestRev} will remain safely in history.
            </p>
            {restoreError && (
              <p className="field-error" role="alert" style={{ marginTop: 10 }}>
                {restoreError}
              </p>
            )}
            <div className="modal-actions">
              <button
                type="button"
                className="btn"
                disabled={restoring}
                onClick={() => setRestoreTarget(null)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={restoring}
                onClick={() => void handleConfirmRestore()}
              >
                <RotateCcw size={14} strokeWidth={1.85} aria-hidden="true" />
                {restoring ? 'Restoring…' : `Restore Rev ${restoreTarget.revision}`}
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
