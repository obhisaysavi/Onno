import { Pause, Play, X, AlertTriangle, CheckCircle2 } from 'lucide-react';
import { formatBytes } from '../utils/format';

export interface UploadJob {
  id: string;
  fileName: string;
  targetPath: string;
  totalBytes: number;
  bytesSent: number;
  completedChunks: number;
  totalChunks: number;
  percent: number;
  status: 'uploading' | 'paused' | 'done' | 'error' | 'cancelled';
  errorMessage?: string;
  isDiskReserveError?: boolean;
}

interface UploadTrayProps {
  jobs: UploadJob[];
  onPause: (id: string) => void;
  onResume: (id: string) => void;
  onCancel: (id: string) => void;
  onClearFinished: () => void;
}

export function UploadTray({
  jobs,
  onPause,
  onResume,
  onCancel,
  onClearFinished,
}: UploadTrayProps) {
  if (jobs.length === 0) return null;

  const activeCount = jobs.filter((j) => j.status === 'uploading' || j.status === 'paused').length;

  return (
    <aside className="paper-sheet upload-tray" aria-label="Upload progress">
      <div className="upload-tray-head">
        <span>
          {activeCount > 0 ? `Uploading ${activeCount} file${activeCount > 1 ? 's' : ''}` : 'Uploads'}
        </span>
        {activeCount === 0 && (
          <button
            type="button"
            className="btn btn-ghost btn-sm"
            onClick={onClearFinished}
            aria-label="Dismiss upload tray"
          >
            <X size={15} strokeWidth={1.85} aria-hidden="true" />
          </button>
        )}
      </div>

      <div className="upload-tray-list">
        {jobs.map((job) => (
          <div key={job.id} className="upload-item">
            <div className="upload-item-row">
              <span className="upload-item-name" title={job.targetPath}>
                {job.fileName}
              </span>
              <div style={{ display: 'flex', alignItems: 'center', gap: 4, flexShrink: 0 }}>
                {job.status === 'uploading' && (
                  <button
                    type="button"
                    className="btn btn-ghost btn-sm"
                    onClick={() => onPause(job.id)}
                    aria-label={`Pause ${job.fileName}`}
                  >
                    <Pause size={14} strokeWidth={1.85} aria-hidden="true" />
                  </button>
                )}
                {job.status === 'paused' && (
                  <button
                    type="button"
                    className="btn btn-ghost btn-sm"
                    onClick={() => onResume(job.id)}
                    aria-label={`Resume ${job.fileName}`}
                  >
                    <Play size={14} strokeWidth={1.85} aria-hidden="true" />
                  </button>
                )}
                {(job.status === 'uploading' || job.status === 'paused') && (
                  <button
                    type="button"
                    className="btn btn-ghost btn-sm"
                    onClick={() => onCancel(job.id)}
                    aria-label={`Cancel ${job.fileName}`}
                  >
                    <X size={14} strokeWidth={1.85} aria-hidden="true" />
                  </button>
                )}
                {job.status === 'done' && (
                  <CheckCircle2
                    size={16}
                    strokeWidth={1.85}
                    style={{ color: 'var(--synced-ink)' }}
                    aria-label="Completed"
                  />
                )}
                {job.status === 'error' && (
                  <AlertTriangle
                    size={16}
                    strokeWidth={1.85}
                    style={{ color: 'var(--conflict-ink)' }}
                    aria-label="Failed"
                  />
                )}
              </div>
            </div>

            {job.status !== 'error' && job.status !== 'cancelled' && (
              <>
                <div className="progress-track" role="progressbar" aria-valuenow={job.percent} aria-valuemin={0} aria-valuemax={100}>
                  <div className="progress-fill" style={{ width: `${job.percent}%` }} />
                </div>
                <div className="upload-item-row">
                  <span className="field-hint">
                    {job.status === 'done'
                      ? 'Synced to hub'
                      : job.status === 'paused'
                        ? 'Paused'
                        : `Chunk ${Math.min(job.completedChunks + 1, job.totalChunks)} of ${job.totalChunks}`}
                  </span>
                  <span className="mono-num">
                    {formatBytes(job.bytesSent)} / {formatBytes(job.totalBytes)}
                  </span>
                </div>
              </>
            )}

            {job.status === 'cancelled' && <span className="field-hint">Upload cancelled</span>}

            {job.status === 'error' && (
              <div
                className="banner banner-error"
                role="alert"
                style={{ marginBottom: 0, padding: '8px 10px' }}
              >
                <div className="banner-body">
                  <div>
                    <span className="banner-title" style={{ fontSize: 12.5 }}>
                      {job.isDiskReserveError ? 'Hub disk space below safety reserve' : 'Upload failed'}
                    </span>
                    <p className="banner-text" style={{ fontSize: 12 }}>
                      {job.errorMessage}
                    </p>
                  </div>
                </div>
              </div>
            )}
          </div>
        ))}
      </div>
    </aside>
  );
}
