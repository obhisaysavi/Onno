/* Trash view with 90d countdown, restore (with 409 occupied target_path prompt), and admin permanent delete (spec/06-ui-design.md §8.5) */
import { FormEvent, useCallback, useEffect, useState } from 'react';
import { AlertTriangle, RotateCcw, Trash2, X } from 'lucide-react';
import { api, ConflictError, EntryMeta, TrashEntry } from '../api/client';
import { formatBytes, formatRelativeTime } from '../utils/format';
import { EmptyTrashIllustration } from './Illustrations';
import { ActorStamp } from './StatusChip';

interface TrashViewProps {
  isAdmin: boolean;
  onTrashChanged: () => void;
  onRestoredEntry: (entry: EntryMeta) => void;
}

function daysRemaining(deletedAt: string, retentionDays = 90): number {
  const ts = new Date(deletedAt).getTime();
  if (Number.isNaN(ts)) return retentionDays;
  const elapsedDays = Math.floor((Date.now() - ts) / (1000 * 60 * 60 * 24));
  return Math.max(0, retentionDays - elapsedDays);
}

function suggestAlternatePath(originalPath: string): string {
  const slash = originalPath.lastIndexOf('/');
  const dir = slash >= 0 ? originalPath.slice(0, slash + 1) : '/';
  const name = slash >= 0 ? originalPath.slice(slash + 1) : originalPath;
  const dot = name.lastIndexOf('.');
  if (dot > 0) {
    return `${dir}${name.slice(0, dot)}-restored${name.slice(dot)}`;
  }
  return `${dir}${name}-restored`;
}

export function TrashView({ isAdmin, onTrashChanged, onRestoredEntry }: TrashViewProps) {
  const [entries, setEntries] = useState<TrashEntry[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);

  // 409 occupied path modal
  const [occupiedItem, setOccupiedItem] = useState<TrashEntry | null>(null);
  const [targetPath, setTargetPath] = useState('');
  const [restoreSubmitting, setRestoreSubmitting] = useState(false);
  const [restoreModalError, setRestoreModalError] = useState<string | null>(null);

  // Admin danger modals
  const [deleteTarget, setDeleteTarget] = useState<TrashEntry | null>(null);
  const [confirmEmptyOpen, setConfirmEmptyOpen] = useState(false);
  const [dangerBusy, setDangerBusy] = useState(false);

  const loadTrash = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const res = await api.listTrash(undefined, 100);
      setEntries(res.entries ?? []);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not load Trash.');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadTrash();
  }, [loadTrash]);

  // Close active modal on Escape (respecting busy state)
  useEffect(() => {
    if (!occupiedItem && !deleteTarget && !confirmEmptyOpen) return;
    function onKeyDown(e: KeyboardEvent) {
      if (e.key !== 'Escape') return;
      if (occupiedItem && !restoreSubmitting) setOccupiedItem(null);
      else if (deleteTarget && !dangerBusy) setDeleteTarget(null);
      else if (confirmEmptyOpen && !dangerBusy) setConfirmEmptyOpen(false);
    }
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [occupiedItem, deleteTarget, confirmEmptyOpen, restoreSubmitting, dangerBusy]);

  const handleRestore = async (item: TrashEntry) => {
    setError(null);
    setNotice(null);
    try {
      const restored = await api.restoreFile({ entry_id: item.entry_id });
      setNotice(`Restored ${restored.path_nfc}.`);
      await loadTrash();
      onTrashChanged();
      onRestoredEntry(restored);
    } catch (err) {
      if (err instanceof ConflictError) {
        setOccupiedItem(item);
        setTargetPath(suggestAlternatePath(item.path_nfc));
        setRestoreModalError(null);
      } else {
        setError(err instanceof Error ? err.message : 'Could not restore item.');
      }
    }
  };

  const handleRestoreToTarget = async (e: FormEvent) => {
    e.preventDefault();
    if (!occupiedItem) return;
    const trimmed = targetPath.trim();
    if (!trimmed) {
      setRestoreModalError('Enter a destination path.');
      return;
    }
    setRestoreSubmitting(true);
    setRestoreModalError(null);
    try {
      const restored = await api.restoreFile({
        entry_id: occupiedItem.entry_id,
        target_path: trimmed,
      });
      setOccupiedItem(null);
      setNotice(`Restored to ${restored.path_nfc}.`);
      await loadTrash();
      onTrashChanged();
      onRestoredEntry(restored);
    } catch (err) {
      setRestoreModalError(
        err instanceof Error ? err.message : 'Could not restore to that path.',
      );
    } finally {
      setRestoreSubmitting(false);
    }
  };

  const handlePermanentDelete = async () => {
    if (!deleteTarget) return;
    setDangerBusy(true);
    setError(null);
    try {
      await api.deleteTrashEntry(deleteTarget.entry_id);
      setNotice(`Permanently deleted ${deleteTarget.name}.`);
      setDeleteTarget(null);
      await loadTrash();
      onTrashChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not delete item permanently.');
    } finally {
      setDangerBusy(false);
    }
  };

  const handleEmptyTrash = async () => {
    setDangerBusy(true);
    setError(null);
    try {
      const res = await api.emptyTrash();
      setNotice(`Emptied Trash (${res.deleted_count} item${res.deleted_count === 1 ? '' : 's'} removed).`);
      setConfirmEmptyOpen(false);
      await loadTrash();
      onTrashChanged();
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Could not empty Trash.');
    } finally {
      setDangerBusy(false);
    }
  };

  return (
    <section aria-label="Trash">
      <div className="page-header">
        <div>
          <h1 className="page-title">Trash</h1>
          <p className="field-hint" style={{ marginTop: 4 }}>
            Deleted files are kept for 90 days before automatic removal.
          </p>
        </div>

        {isAdmin && entries.length > 0 && (
          <button
            type="button"
            className="btn btn-danger"
            onClick={() => setConfirmEmptyOpen(true)}
          >
            <Trash2 size={15} strokeWidth={1.85} aria-hidden="true" />
            Empty trash
          </button>
        )}
      </div>

      {error && (
        <div className="banner banner-error" role="alert">
          <div className="banner-body">
            <div>
              <span className="banner-title">Trash action failed</span>
              <p className="banner-text">{error}</p>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => setError(null)}>
            Dismiss
          </button>
        </div>
      )}

      {notice && (
        <div className="banner banner-info" role="status">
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

      <div className="paper-sheet" aria-busy={loading}>
        {loading ? (
          <div className="empty-state">
            <p className="mono-num">Loading Trash…</p>
          </div>
        ) : entries.length === 0 ? (
          <div className="empty-state">
            <EmptyTrashIllustration />
            <h2>Trash is empty</h2>
            <p>Deleted files appear here for 90 days so you can restore them anytime.</p>
          </div>
        ) : (
          <table className="file-table trash-table">
            <thead>
              <tr>
                <th>Original path</th>
                <th>Deleted by</th>
                <th>Deleted</th>
                <th>Auto-removes</th>
                <th>Actions</th>
              </tr>
            </thead>
            <tbody>
              {entries.map((item) => {
                const daysLeft = daysRemaining(item.deleted_at);
                return (
                  <tr key={item.entry_id} style={{ cursor: 'default' }}>
                    <td>
                      <span className="file-name-text">{item.name}</span>
                      <span className="file-sub">
                        {item.path_nfc} · {item.is_dir ? 'Folder' : formatBytes(item.size)}
                      </span>
                    </td>
                    <td>
                      <ActorStamp
                        authorType={item.author_type}
                        authorName={item.author_name}
                        deviceName={item.device_name}
                      />
                    </td>
                    <td className="mono-num" title={item.deleted_at}>
                      {formatRelativeTime(item.deleted_at)}
                    </td>
                    <td className="mono-num">
                      in {daysLeft} day{daysLeft === 1 ? '' : 's'}
                    </td>
                    <td>
                      <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
                        <button
                          type="button"
                          className="btn btn-sm btn-primary"
                          onClick={() => void handleRestore(item)}
                        >
                          <RotateCcw size={14} strokeWidth={1.85} aria-hidden="true" />
                          Restore
                        </button>
                        {isAdmin && (
                          <button
                            type="button"
                            className="btn btn-sm btn-danger"
                            onClick={() => setDeleteTarget(item)}
                          >
                            Delete permanently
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

      {/* 409 Occupied path restore modal */}
      {occupiedItem && (
        <div
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="restore-occupied-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !restoreSubmitting) setOccupiedItem(null);
          }}
        >
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="restore-occupied-title" className="modal-title">
                Original path is occupied
              </h2>
              <button
                type="button"
                className="btn btn-ghost"
                disabled={restoreSubmitting}
                onClick={() => setOccupiedItem(null)}
                aria-label="Close modal"
              >
                <X size={18} strokeWidth={1.85} aria-hidden="true" />
              </button>
            </div>
            <p className="banner-text" style={{ marginBottom: 14 }}>
              A file already exists at <code>{occupiedItem.path_nfc}</code>. Choose a new path to
              restore <strong>{occupiedItem.name}</strong> safely without overwriting it.
            </p>
            <form onSubmit={(e) => void handleRestoreToTarget(e)}>
              <div className="field">
                <label htmlFor="restore-target-path" className="field-label">
                  Restore to path
                </label>
                <input
                  id="restore-target-path"
                  className={`input input-mono${restoreModalError ? ' input-invalid' : ''}`}
                  value={targetPath}
                  onChange={(e) => setTargetPath(e.target.value)}
                  autoFocus
                />
                {restoreModalError && (
                  <span className="field-error" role="alert">
                    {restoreModalError}
                  </span>
                )}
              </div>
              <div className="modal-actions">
                <button
                  type="button"
                  className="btn"
                  disabled={restoreSubmitting}
                  onClick={() => setOccupiedItem(null)}
                >
                  Cancel
                </button>
                <button type="submit" className="btn btn-primary" disabled={restoreSubmitting}>
                  <RotateCcw size={14} strokeWidth={1.85} aria-hidden="true" />
                  {restoreSubmitting ? 'Restoring…' : 'Restore to new path'}
                </button>
              </div>
            </form>
          </div>
        </div>
      )}

      {/* Admin permanent delete single item modal */}
      {deleteTarget && (
        <div
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="perm-delete-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !dangerBusy) setDeleteTarget(null);
          }}
        >
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="perm-delete-title" className="modal-title">
                Delete permanently?
              </h2>
              <button
                type="button"
                className="btn btn-ghost"
                disabled={dangerBusy}
                onClick={() => setDeleteTarget(null)}
                aria-label="Close modal"
              >
                <X size={18} strokeWidth={1.85} aria-hidden="true" />
              </button>
            </div>
            <p className="banner-text">
              <AlertTriangle
                size={15}
                strokeWidth={2}
                aria-hidden="true"
                style={{ verticalAlign: '-2px', marginRight: 6, color: 'var(--conflict-ink)' }}
              />
              Permanently remove <strong>{deleteTarget.path_nfc}</strong> and all of its revision
              history? This cannot be undone.
            </p>
            <div className="modal-actions">
              <button
                type="button"
                className="btn"
                disabled={dangerBusy}
                onClick={() => setDeleteTarget(null)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={dangerBusy}
                onClick={() => void handlePermanentDelete()}
              >
                {dangerBusy ? 'Deleting…' : 'Delete permanently'}
              </button>
            </div>
          </div>
        </div>
      )}

      {/* Admin empty trash confirmation modal */}
      {confirmEmptyOpen && (
        <div
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="empty-trash-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !dangerBusy) setConfirmEmptyOpen(false);
          }}
        >
          <div className="paper-sheet modal-card">
            <div className="modal-head">
              <h2 id="empty-trash-title" className="modal-title">
                Empty all trash?
              </h2>
              <button
                type="button"
                className="btn btn-ghost"
                disabled={dangerBusy}
                onClick={() => setConfirmEmptyOpen(false)}
                aria-label="Close modal"
              >
                <X size={18} strokeWidth={1.85} aria-hidden="true" />
              </button>
            </div>
            <p className="banner-text">
              Permanently delete all {entries.length} item{entries.length === 1 ? '' : 's'} in
              Trash? This action cannot be undone.
            </p>
            <div className="modal-actions">
              <button
                type="button"
                className="btn"
                disabled={dangerBusy}
                onClick={() => setConfirmEmptyOpen(false)}
              >
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-danger"
                disabled={dangerBusy}
                onClick={() => void handleEmptyTrash()}
              >
                {dangerBusy ? 'Emptying…' : 'Empty trash'}
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
