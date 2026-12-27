import { useEffect, useState } from 'react';
import { BookOpen, Check, Copy, Sparkles, Terminal, Wrench } from 'lucide-react';
import { api } from '../api/client';

const THINGS_TO_TRY = [
  {
    title: 'Summarize a folder with your AI agent',
    description: 'Ask OpenCode, Claude Code, Codex, or Cursor to read your notes and produce a clean summary.',
    prompt: 'List the files in /notes on my Onno drive, read the most recent ones, and write a summary to /notes/weekly-summary.md.',
  },
  {
    title: 'Agent-to-agent handoff with revision history',
    description: 'Let one agent write research and another polish the draft. Every edit records its actor stamp and 90-day history.',
    prompt: 'Read /research/brief.md from Onno, then patch /research/draft.md using expected_revision so no edits are lost.',
  },
  {
    title: 'Sync a folder to a second PC',
    description: 'Turn on sharing, invite your laptop, click Approve, and watch files sync both ways — even after offline edits.',
    prompt: 'onno invite --name "Work Laptop" --folder / --access write',
  },
  {
    title: 'Back up to a cloud-synced folder',
    description: 'Save a hash-verified snapshot of your SQLite DB and blobs into Google Drive, OneDrive, iCloud, or Dropbox.',
    prompt: 'onno backup "$HOME/Google Drive/Backups/onno-backup"',
  },
];

const MCP_TOOLS_REFERENCE = [
  { name: 'get_skill', desc: 'Operating guide: search, read caps, safe expected_revision writes, and untrusted-data hygiene.' },
  { name: 'list_dir', desc: 'Browse a folder within permitted scope (paginated).' },
  { name: 'read_file', desc: 'Read text lines/byte ranges (<= 256 KiB) or bounded base64 binaries (<= 1 MiB).' },
  { name: 'write_file', desc: 'Create (create_only) or update (expected_revision) a file with 409 diff protection.' },
  { name: 'patch_file', desc: 'Exact-once search-and-replace edit protected by expected_revision.' },
  { name: 'move_file', desc: 'Move or rename a file/folder across permitted write scopes.' },
  { name: 'delete_file', desc: 'Soft-delete to Trash (90-day retention). Agents can never delete permanently.' },
  { name: 'search_files', desc: 'Full-text & filename search filtered to permitted folders before LIMIT.' },
  { name: 'file_history', desc: 'Inspect revision timeline with Human vs Agent actor stamps.' },
  { name: 'restore_version', desc: 'Restore any prior revision or recover a file from Trash.' },
  { name: 'list_conflicts', desc: 'List unresolved offline sync conflicts.' },
  { name: 'resolve_conflict', desc: 'Mark a conflict entry as resolved.' },
];

export function ThingsToTryView() {
  const [copiedIdx, setCopiedIdx] = useState<number | null>(null);

  async function copy(idx: number, text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedIdx(idx);
      window.setTimeout(() => setCopiedIdx((prev) => (prev === idx ? null : prev)), 2000);
    } catch {
      // ignore
    }
  }

  return (
    <section aria-labelledby="try-heading">
      <div className="page-header">
        <div>
          <span className="mono-label">Starter ideas</span>
          <h1 id="try-heading" className="page-title">
            Things to try
          </h1>
          <p className="page-subtitle">
            Copy a prompt into your connected AI client or run the terminal command directly.
          </p>
        </div>
      </div>

      <div className="try-grid">
        {THINGS_TO_TRY.map((item, idx) => (
          <article key={item.title} className="paper-sheet" style={{ padding: 20 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 6 }}>
              <Sparkles size={16} style={{ color: 'var(--crust-accent)' }} aria-hidden="true" />
              <h2 className="heading-sm" style={{ margin: 0 }}>
                {item.title}
              </h2>
            </div>
            <p className="caption" style={{ marginBottom: 12 }}>
              {item.description}
            </p>
            <div className="code-copy-box">
              <code>{item.prompt}</code>
              <button type="button" className="btn btn-sm" onClick={() => void copy(idx, item.prompt)}>
                {copiedIdx === idx ? <Check size={14} /> : <Copy size={14} />}
                {copiedIdx === idx ? 'Copied' : 'Copy'}
              </button>
            </div>
          </article>
        ))}
      </div>
    </section>
  );
}

export function ToolsView() {
  const [promptText, setPromptText] = useState<string>('');
  const [copiedKey, setCopiedKey] = useState<string | null>(null);

  useEffect(() => {
    api
      .getPromptMD()
      .then(setPromptText)
      .catch(() => setPromptText(''));
  }, []);

  async function copy(key: string, text: string) {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedKey(key);
      window.setTimeout(() => setCopiedKey((prev) => (prev === key ? null : prev)), 2000);
    } catch {
      // ignore
    }
  }

  const localPromptLine = `Read ${window.location.origin}/prompt.md and follow it to connect to Onno.`;

  return (
    <section aria-labelledby="tools-heading">
      <div className="page-header">
        <div>
          <span className="mono-label">MCP &amp; CLI reference</span>
          <h1 id="tools-heading" className="page-title">
            Tools
          </h1>
          <p className="page-subtitle">
            The Web UI and terminal use the same API, names, steps, and status.
          </p>
        </div>
      </div>

      <div className="checklist-stack">
        <article className="paper-sheet" style={{ padding: 20 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 8 }}>
            <BookOpen size={16} style={{ color: 'var(--crust-accent)' }} aria-hidden="true" />
            <h2 className="section-title">One-line agent setup</h2>
          </div>
          <div className="code-copy-box" style={{ marginBottom: 12 }}>
            <code>{localPromptLine}</code>
            <button type="button" className="btn btn-primary btn-sm" onClick={() => void copy('local', localPromptLine)}>
              {copiedKey === 'local' ? <Check size={14} /> : <Copy size={14} />}
              {copiedKey === 'local' ? 'Copied' : 'Copy'}
            </button>
          </div>
          {promptText && (
            <details>
              <summary className="caption" style={{ cursor: 'pointer', fontWeight: 600 }}>
                Inspect served /prompt.md
              </summary>
              <pre className="code-block" style={{ maxHeight: 260, overflow: 'auto', marginTop: 10 }}>
                <code>{promptText}</code>
              </pre>
            </details>
          )}
        </article>

        <article className="paper-sheet" style={{ padding: 20 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 12 }}>
            <Wrench size={16} style={{ color: 'var(--crust-accent)' }} aria-hidden="true" />
            <h2 className="section-title">MCP tools ({MCP_TOOLS_REFERENCE.length})</h2>
          </div>
          <div className="table-wrap">
            <table className="data-table">
              <thead>
                <tr>
                  <th>Tool</th>
                  <th>Purpose</th>
                </tr>
              </thead>
              <tbody>
                {MCP_TOOLS_REFERENCE.map((t) => (
                  <tr key={t.name}>
                    <td className="mono-ui" style={{ fontWeight: 600 }}>
                      {t.name}
                    </td>
                    <td className="caption">{t.desc}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </article>

        <article className="paper-sheet" style={{ padding: 20 }}>
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, marginBottom: 10 }}>
            <Terminal size={16} style={{ color: 'var(--crust-accent)' }} aria-hidden="true" />
            <h2 className="section-title">Terminal mirror commands</h2>
          </div>
          <pre className="code-block">
            <code>{`onno setup                              # Initialize host hub and open Web UI
onno open                               # Open Web UI with a single-use link
onno share [status|off|lan|tailscale|domain]
onno invite --name "Laptop" --folder / --access write
onno invites [list|approve <id>|reject <id>]
onno join <url> --code <code> --pin <sha256>
onno put ./file.md /file.md             # Upload file from terminal
onno backup ~/Google\\ Drive/onno-backup # Hash-verified backup to cloud folder`}</code>
          </pre>
        </article>
      </div>
    </section>
  );
}
