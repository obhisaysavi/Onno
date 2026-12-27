import { DragEvent, useCallback, useEffect, useRef, useState } from 'react';
import {
  Bot,
  Check,
  CheckCircle2,
  Circle,
  Copy,
  FolderUp,
  Share2,
  Terminal,
  Trash2,
  Upload,
} from 'lucide-react';
import { api, OnboardingStatusResponse } from '../api/client';
import { formatRelativeTime } from '../utils/format';

export interface RelativeUploadFile {
  file: File;
  relativePath: string;
}

interface ChecklistViewProps {
  onUploadFilesWithPaths: (items: RelativeUploadFile[]) => void;
  onGoToSharing: () => void;
  onGoToFiles: () => void;
  onGoToTools: () => void;
}

type WebkitEntry = {
  isFile: boolean;
  isDirectory: boolean;
  name: string;
  file?: (cb: (f: File) => void, err?: (e: unknown) => void) => void;
  createReader?: () => {
    readEntries: (cb: (entries: WebkitEntry[]) => void, err?: (e: unknown) => void) => void;
  };
};

async function collectEntries(entry: WebkitEntry, prefix: string): Promise<RelativeUploadFile[]> {
  if (entry.isFile && entry.file) {
    return new Promise((resolve) => {
      entry.file!(
        (file) => resolve([{ file, relativePath: prefix ? `${prefix}/${file.name}` : file.name }]),
        () => resolve([]),
      );
    });
  }
  if (entry.isDirectory && entry.createReader) {
    const reader = entry.createReader();
    const out: RelativeUploadFile[] = [];
    const nextPrefix = prefix ? `${prefix}/${entry.name}` : entry.name;
    const readBatch = (): Promise<WebkitEntry[]> =>
      new Promise((resolve) => reader.readEntries((entries) => resolve(entries), () => resolve([])));
    let batch = await readBatch();
    while (batch.length > 0) {
      for (const child of batch) {
        const sub = await collectEntries(child, nextPrefix);
        out.push(...sub);
      }
      batch = await readBatch();
    }
    return out;
  }
  return [];
}

export function ChecklistView({
  onUploadFilesWithPaths,
  onGoToSharing,
  onGoToFiles,
  onGoToTools,
}: ChecklistViewProps) {
  const [status, setStatus] = useState<OnboardingStatusResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<string | null>(null);
  const [copiedKey, setCopiedKey] = useState<string | null>(null);
  const [dragOver, setDragOver] = useState(false);
  const [revokingId, setRevokingId] = useState<string | null>(null);

  const filePickerRef = useRef<HTMLInputElement | null>(null);
  const folderPickerRef = useRef<HTMLInputElement | null>(null);

  const loadStatus = useCallback(async () => {
    try {
      setError(null);
      const res = await api.getOnboardingStatus();
      setStatus(res);
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load setup checklist.');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadStatus();
  }, [loadStatus]);

  async function copyText(key: string, value: string) {
    try {
      await navigator.clipboard.writeText(value);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((prev) => (prev === key ? null : prev)), 2000);
    } catch {
      // ignore clipboard errors
    }
  }

  async function handleDrop(e: DragEvent<HTMLDivElement>) {
    e.preventDefault();
    setDragOver(false);
    const items = e.dataTransfer?.items;
    if (items && items.length > 0) {
      const collected: RelativeUploadFile[] = [];
      for (let i = 0; i < items.length; i++) {
        const item = items[i] as DataTransferItem & { webkitGetAsEntry?: () => WebkitEntry | null };
        const entry = item.webkitGetAsEntry?.();
        if (entry) {
          collected.push(...(await collectEntries(entry, '')));
        } else {
          const f = item.getAsFile();
          if (f) collected.push({ file: f, relativePath: f.name });
        }
      }
      if (collected.length > 0) {
        onUploadFilesWithPaths(collected);
        return;
      }
    }
    const files = Array.from(e.dataTransfer?.files ?? []);
    if (files.length > 0) {
      onUploadFilesWithPaths(files.map((file) => ({ file, relativePath: file.name })));
    }
  }

  async function handleRevokeAgent(id: string) {
    setRevokingId(id);
    try {
      await api.revokeToken(id);
      await loadStatus();
    } finally {
      setRevokingId(null);
    }
  }

  const completedSteps =
    (status?.has_agent ? 1 : 0) +
    (status?.has_files ? 1 : 0) +
    (status && (status.sharing_enabled || status.connected_devices.length > 0) ? 1 : 0);

  return (
    <section aria-labelledby="checklist-heading">
      <div className="page-header">
        <div>
          <span className="mono-label">Host checklist</span>
          <h1 id="checklist-heading" className="page-title">
            Welcome to {status?.host_name || 'your Onno drive'}
          </h1>
          <p className="page-subtitle">
            {completedSteps} of 3 steps complete. Everything runs on this PC until you turn sharing on.
          </p>
        </div>
        <div className="header-actions">
          <button type="button" className="btn" onClick={onGoToFiles}>
            Open Files
          </button>
          <button type="button" className="btn" onClick={onGoToTools}>
            View Tools
          </button>
        </div>
      </div>

      {error && (
        <div className="banner banner-error" role="alert" style={{ marginBottom: 16 }}>
          <div className="banner-body">
            <div>
              <span className="banner-title">Could not load checklist</span>
              <p className="banner-text">{error}</p>
            </div>
          </div>
        </div>
      )}

      {loading && !status ? (
        <div className="paper-sheet" aria-busy="true" style={{ padding: 24 }}>
          <div className="skeleton-line" style={{ width: '40%', height: 22, marginBottom: 12 }} />
          <div className="skeleton-line" style={{ width: '80%', height: 14 }} />
        </div>
      ) : (
        <div className="checklist-stack">
          {/* Step 1: Connect your agent */}
          <article className="paper-sheet checklist-card">
            <div className="checklist-card-head">
              <div className="checklist-step-title">
                {status?.has_agent ? (
                  <CheckCircle2 size={20} style={{ color: 'var(--synced-ink)' }} aria-hidden="true" />
                ) : (
                  <Circle size={20} style={{ color: 'var(--ink-muted)' }} aria-hidden="true" />
                )}
                <div>
                  <h2 className="section-title">1. Connect your agent</h2>
                  <p className="caption">
                    Paste this one line into OpenCode, Claude Code, Codex, or Cursor. Each agent gets its own revocable token and can never delete permanently.
                  </p>
                </div>
              </div>
              <span className={`chip ${status?.has_agent ? 'chip-synced' : 'chip-offline'}`}>
                {status?.connected_agents.length ?? 0} connected
              </span>
            </div>

            <div className="code-copy-box">
              <code>{status?.prompt_line}</code>
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => status && void copyText('prompt', status.prompt_line)}
              >
                {copiedKey === 'prompt' ? <Check size={15} /> : <Copy size={15} />}
                {copiedKey === 'prompt' ? 'Copied prompt' : 'Copy prompt'}
              </button>
            </div>

            {status && status.connected_agents.length > 0 && (
              <div className="checklist-sublist">
                <span className="mono-label">Connected agents</span>
                <ul className="mini-token-list">
                  {status.connected_agents.map((ag) => (
                    <li key={ag.id} className="mini-token-row">
                      <span className="stamp stamp-agent">
                        <Bot size={13} aria-hidden="true" />
                        {ag.actor_name || ag.label} · MCP
                      </span>
                      <span className="caption">
                        {ag.last_seen_at ? `Seen ${formatRelativeTime(ag.last_seen_at)}` : 'Ready'}
                      </span>
                      <button
                        type="button"
                        className="btn btn-danger btn-sm"
                        disabled={revokingId === ag.id}
                        onClick={() => void handleRevokeAgent(ag.id)}
                      >
                        <Trash2 size={13} aria-hidden="true" />
                        Revoke
                      </button>
                    </li>
                  ))}
                </ul>
              </div>
            )}
          </article>

          {/* Step 2: Add your files */}
          <article className="paper-sheet checklist-card">
            <div className="checklist-card-head">
              <div className="checklist-step-title">
                {status?.has_files ? (
                  <CheckCircle2 size={20} style={{ color: 'var(--synced-ink)' }} aria-hidden="true" />
                ) : (
                  <Circle size={20} style={{ color: 'var(--ink-muted)' }} aria-hidden="true" />
                )}
                <div>
                  <h2 className="section-title">2. Add your files</h2>
                  <p className="caption">
                    Drop files or whole folders here (resumable chunked upload), or upload from your terminal.
                  </p>
                </div>
              </div>
              <span className={`chip ${status?.has_files ? 'chip-synced' : 'chip-offline'}`}>
                {status?.file_count ?? 0} {(status?.file_count ?? 0) === 1 ? 'file' : 'files'}
              </span>
            </div>

            <div className="two-col-split">
              <div
                className={`dropzone-card${dragOver ? ' drag-active' : ''}`}
                onDragOver={(e) => {
                  e.preventDefault();
                  setDragOver(true);
                }}
                onDragLeave={() => setDragOver(false)}
                onDrop={(e) => void handleDrop(e)}
              >
                <FolderUp size={24} style={{ color: 'var(--crust-accent)' }} aria-hidden="true" />
                <p className="heading-sm" style={{ margin: '6px 0 4px' }}>
                  Drag and drop files or folders here
                </p>
                <p className="caption" style={{ marginBottom: 12 }}>
                  Large uploads stream in 4 MiB chunks with pause and resume.
                </p>
                <div className="inline-actions">
                  <button
                    type="button"
                    className="btn btn-primary"
                    onClick={() => filePickerRef.current?.click()}
                  >
                    <Upload size={15} aria-hidden="true" />
                    Choose files
                  </button>
                  <button
                    type="button"
                    className="btn"
                    onClick={() => folderPickerRef.current?.click()}
                  >
                    <FolderUp size={15} aria-hidden="true" />
                    Choose folder
                  </button>
                </div>
                <input
                  ref={filePickerRef}
                  type="file"
                  multiple
                  style={{ display: 'none' }}
                  onChange={(e) => {
                    const files = Array.from(e.target.files ?? []);
                    if (files.length > 0) {
                      onUploadFilesWithPaths(files.map((file) => ({ file, relativePath: file.name })));
                    }
                    e.target.value = '';
                  }}
                />
                <input
                  ref={folderPickerRef}
                  type="file"
                  multiple
                  {...({ webkitdirectory: '', directory: '' } as Record<string, string>)}
                  style={{ display: 'none' }}
                  onChange={(e) => {
                    const files = Array.from(e.target.files ?? []);
                    if (files.length > 0) {
                      onUploadFilesWithPaths(
                        files.map((file) => ({
                          file,
                          relativePath:
                            (file as File & { webkitRelativePath?: string }).webkitRelativePath || file.name,
                        })),
                      );
                    }
                    e.target.value = '';
                  }}
                />
              </div>

              <div className="cli-mirror-card">
                <div className="cli-mirror-head">
                  <Terminal size={15} aria-hidden="true" />
                  <span className="mono-label">Terminal equivalent</span>
                </div>
                <pre className="code-block">
                  <code>{`onno put ./notes.md /notes.md\nonno ls /`}</code>
                </pre>
                <button
                  type="button"
                  className="btn btn-sm"
                  onClick={() => void copyText('put', 'onno put ./notes.md /notes.md')}
                >
                  {copiedKey === 'put' ? <Check size={14} /> : <Copy size={14} />}
                  {copiedKey === 'put' ? 'Copied' : 'Copy command'}
                </button>
              </div>
            </div>
          </article>

          {/* Step 3: Share with another PC */}
          <article className="paper-sheet checklist-card">
            <div className="checklist-card-head">
              <div className="checklist-step-title">
                {status && (status.sharing_enabled || status.connected_devices.length > 0) ? (
                  <CheckCircle2 size={20} style={{ color: 'var(--synced-ink)' }} aria-hidden="true" />
                ) : (
                  <Circle size={20} style={{ color: 'var(--ink-muted)' }} aria-hidden="true" />
                )}
                <div>
                  <h2 className="section-title">3. Share with another PC or phone</h2>
                  <p className="caption">
                    Turn on sharing for your local network, Tailscale, or domain. Send a one-line invite command — nothing connects until you click Approve.
                  </p>
                </div>
              </div>
              <span className={`chip ${status?.sharing_enabled ? 'chip-synced' : 'chip-offline'}`}>
                {status?.sharing_enabled ? `Sharing: ${status.sharing_mode}` : 'This PC only'}
              </span>
            </div>

            <div className="inline-actions" style={{ justifyContent: 'space-between', flexWrap: 'wrap' }}>
              <span className="caption">
                {status && status.pending_approvals > 0
                  ? `${status.pending_approvals} pending join request(s) waiting for your approval.`
                  : `${status?.connected_devices.length ?? 0} other PC(s) connected.`}
              </span>
              <button type="button" className="btn btn-primary" onClick={onGoToSharing}>
                <Share2 size={15} aria-hidden="true" />
                {status?.sharing_enabled ? 'Add a person or PC' : 'Turn on sharing & invite'}
              </button>
            </div>
          </article>
        </div>
      )}
    </section>
  );
}
