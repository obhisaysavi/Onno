import { useCallback, useEffect, useMemo, useState } from 'react';
import { AlertTriangle, EyeOff, Folder, Save, X } from 'lucide-react';
import { api, ApiError, ReportedIgnoredItem, saveTextFile } from '../api/client';
import { StatusChip } from './StatusChip';

interface DefaultRule {
  pattern: string;
  reason: string;
  optInCapable: boolean;
}

const DEFAULT_RULES: DefaultRule[] = [
  {
    pattern: '.DS_Store',
    reason: 'macOS Finder folder view metadata — regenerated automatically per Mac.',
    optInCapable: false,
  },
  {
    pattern: 'Thumbs.db',
    reason: 'Windows Explorer thumbnail cache — machine-local and noisy to sync.',
    optInCapable: false,
  },
  {
    pattern: '*.tmp',
    reason: 'Temporary atomic-write files created while editors save.',
    optInCapable: false,
  },
  {
    pattern: '~$*',
    reason: 'Office and editor lock/owner files that do not represent saved documents.',
    optInCapable: false,
  },
  {
    pattern: '.git',
    reason: 'Git repositories contain thousands of small objects and assume local filesystem locking.',
    optInCapable: true,
  },
  {
    pattern: 'node_modules',
    reason: 'Dependency trees can contain tens of thousands of files and are better rebuilt with npm/pnpm.',
    optInCapable: true,
  },
];

type OptInTargetKind = '.git' | 'node_modules';

function buildOptInRule(folderPath: string, kind: OptInTargetKind): string {
  const clean = folderPath === '/' ? '' : folderPath.replace(/^\/+|\/+$/g, '');
  return clean ? `!${clean}/${kind}` : `!${kind}`;
}

function parseCustomRules(text: string): Array<{ line: number; rule: string; isNegation: boolean }> {
  const out: Array<{ line: number; rule: string; isNegation: boolean }> = [];
  const lines = text.split(/\r?\n/);
  lines.forEach((raw, idx) => {
    const trimmed = raw.trim();
    if (!trimmed || trimmed.startsWith('#')) return;
    out.push({
      line: idx + 1,
      rule: trimmed,
      isNegation: trimmed.startsWith('!'),
    });
  });
  return out;
}

export function IgnoredView() {
  const [content, setContent] = useState('');
  const [savedContent, setSavedContent] = useState('');
  const [revision, setRevision] = useState<number | undefined>(undefined);
  const [folders, setFolders] = useState<string[]>(['/']);
  const [reportedIgnored, setReportedIgnored] = useState<ReportedIgnoredItem[]>([]);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [editorExpanded, setEditorExpanded] = useState(true);

  const [pendingOptIn, setPendingOptIn] = useState<{
    folder: string;
    kind: OptInTargetKind;
  } | null>(null);

  const loadData = useCallback(async () => {
    setLoading(true);
    setError(null);
    try {
      const [rootRes, ignoredRes] = await Promise.all([
        api.listEntries('/', undefined, 100),
        api.listIgnored().catch(() => ({ items: [] as ReportedIgnoredItem[] })),
      ]);
      setReportedIgnored(ignoredRes.items ?? []);
      const dirPaths = ['/', ...(rootRes.entries ?? []).filter((e) => e.is_dir).map((e) => e.path_nfc)];
      setFolders(Array.from(new Set(dirPaths)).sort((a, b) => a.localeCompare(b)));

      try {
        const [meta, text] = await Promise.all([
          api.getFileMeta({ path: '/.onnoignore' }),
          api.getFileContentText({ path: '/.onnoignore' }),
        ]);
        setRevision(meta.revision);
        setContent(text);
        setSavedContent(text);
      } catch (err) {
        if (err instanceof ApiError && err.status === 404) {
          setRevision(undefined);
          setContent('');
          setSavedContent('');
        } else {
          throw err;
        }
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Failed to load ignore settings.');
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    void loadData();
  }, [loadData]);

  useEffect(() => {
    if (!pendingOptIn) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !saving) setPendingOptIn(null);
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [pendingOptIn, saving]);

  const customRules = useMemo(() => parseCustomRules(content), [content]);
  const activeRuleSet = useMemo(
    () => new Set(customRules.map((r) => r.rule)),
    [customRules],
  );

  const saveIgnoreText = useCallback(
    async (nextText: string, successMessage: string) => {
      setSaving(true);
      setError(null);
      try {
        const updated = await saveTextFile({
          path: '/.onnoignore',
          content: nextText,
          expectedRevision: revision,
        });
        setRevision(updated.revision);
        setContent(nextText);
        setSavedContent(nextText);
        setNotice(successMessage);
      } catch (err) {
        setError(err instanceof Error ? err.message : 'Could not save /.onnoignore.');
      } finally {
        setSaving(false);
      }
    },
    [revision],
  );

  async function handleConfirmOptIn() {
    if (!pendingOptIn) return;
    const rule = buildOptInRule(pendingOptIn.folder, pendingOptIn.kind);
    const lines = content ? content.split(/\r?\n/) : [];
    if (!lines.some((l) => l.trim() === rule)) {
      lines.push(rule);
    }
    const nextText = `${lines.join('\n').replace(/^\n+/, '')}\n`;
    const label = `${pendingOptIn.folder === '/' ? '' : pendingOptIn.folder}/${pendingOptIn.kind}`;
    await saveIgnoreText(nextText, `Opted in ${label} in /.onnoignore.`);
    setPendingOptIn(null);
  }

  async function handleRemoveOptIn(folder: string, kind: OptInTargetKind) {
    const rule = buildOptInRule(folder, kind);
    const lines = content.split(/\r?\n/).filter((l) => l.trim() !== rule);
    const nextText = lines.length > 0 ? `${lines.join('\n')}\n` : '';
    const label = `${folder === '/' ? '' : folder}/${kind}`;
    await saveIgnoreText(nextText, `Removed ${label} opt-in from /.onnoignore.`);
  }

  const isDirty = content !== savedContent;

  return (
    <section aria-label="Ignored Files" className="section-stack">
      <div className="page-header" style={{ marginBottom: 0 }}>
        <div>
          <h1 className="page-title">Ignored Files</h1>
          <p className="field-hint" style={{ marginTop: 4 }}>
            Transparent view of default ignore rules and your drive-wide{' '}
            <code className="doc-inline-code">/.onnoignore</code> file.
          </p>
        </div>
      </div>

      {notice && (
        <div className="banner banner-info" role="status" style={{ marginBottom: 0 }}>
          <div className="banner-body">
            <span className="banner-title">{notice}</span>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => setNotice(null)}>
            Dismiss
          </button>
        </div>
      )}

      {error && (
        <div className="banner banner-error" role="alert" style={{ marginBottom: 0 }}>
          <div className="banner-body">
            <div>
              <span className="banner-title">Could not load or save /.onnoignore</span>
              <p className="banner-text">{error}</p>
            </div>
          </div>
          <button type="button" className="btn btn-sm" onClick={() => void loadData()}>
            Retry
          </button>
        </div>
      )}

      {/* Reported per-device local ignored/skipped paths */}
      <div className="paper-sheet">
        <div className="sheet-header">
          <h2 className="sheet-title">
            <EyeOff size={18} strokeWidth={1.85} aria-hidden="true" />
            <span>Skipped &amp; Ignored Local Paths</span>
            <span className="mono-num">({reportedIgnored.length})</span>
          </h2>
          <span className="field-hint">
            Reported live by connected <code className="doc-inline-code">onno sync</code> devices.
          </span>
        </div>

        {loading ? (
          <div className="sheet-body">
            <p className="field-hint">Loading reported ignored paths…</p>
          </div>
        ) : reportedIgnored.length === 0 ? (
          <div className="sheet-body">
            <p className="field-hint">
              No local skipped or ignored paths reported by connected devices yet.
            </p>
          </div>
        ) : (
          <table className="file-table" aria-label="Device-reported ignored paths">
            <thead>
              <tr>
                <th>Device</th>
                <th>Path</th>
                <th>Rule</th>
                <th>Reason</th>
              </tr>
            </thead>
            <tbody>
              {reportedIgnored.map((item, idx) => (
                <tr key={`${item.device_id}-${item.path}-${idx}`}>
                  <td>{item.device_name || item.device_id}</td>
                  <td className="mono-num">{item.path}</td>
                  <td>
                    <span className="scope-pill">{item.rule}</span>
                  </td>
                  <td className="field-hint">{item.reason}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {/* Active /.onnoignore editor */}
      <div className="paper-sheet">
        <div className="sheet-header">
          <h2 className="sheet-title">
            <EyeOff size={18} strokeWidth={1.85} aria-hidden="true" />
            <span>Active /.onnoignore Rules</span>
            {revision !== undefined && <span className="mono-num">Rev {revision}</span>}
          </h2>
          <div className="inline-actions">
            <button
              type="button"
              className="btn btn-sm"
              onClick={() => setEditorExpanded((prev) => !prev)}
            >
              {editorExpanded ? 'Collapse editor' : 'Expand editor'}
            </button>
            <button
              type="button"
              className="btn btn-sm btn-primary"
              disabled={loading || saving || !isDirty}
              onClick={() => void saveIgnoreText(content, 'Saved /.onnoignore rules.')}
            >
              <Save size={14} strokeWidth={1.85} aria-hidden="true" />
              <span>{saving ? 'Saving…' : 'Save .onnoignore'}</span>
            </button>
          </div>
        </div>

        {editorExpanded && (
          <div className="sheet-body">
            <label htmlFor="onnoignore-editor" className="field-label" style={{ display: 'block', marginBottom: 6 }}>
              Pattern rules (one per line; prefix with <code className="doc-inline-code">!</code> to opt a path back in)
            </label>
            <textarea
              id="onnoignore-editor"
              className="ignore-editor-textarea"
              value={content}
              onChange={(e) => setContent(e.target.value)}
              placeholder={'# Example custom rules\n*.log\ndist/\n!projects/demo/node_modules'}
              disabled={loading || saving}
            />
            {customRules.length > 0 && (
              <div style={{ marginTop: 12 }}>
                <span className="field-hint">Parsed active rules:</span>
                <div className="inline-actions" style={{ marginTop: 6 }}>
                  {customRules.map((item) => (
                    <span key={`${item.line}-${item.rule}`} className="scope-pill">
                      {item.rule} · line {item.line}
                    </span>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}
      </div>

      {/* Per-folder .git / node_modules opt-in */}
      <div className="paper-sheet">
        <div className="sheet-header">
          <h2 className="sheet-title">
            <Folder size={18} strokeWidth={1.85} aria-hidden="true" />
            <span>Per-Folder Opt-In (.git &amp; node_modules)</span>
          </h2>
          <span className="field-hint">
            Ignored by default. Opting in adds a negation line to <code className="doc-inline-code">/.onnoignore</code>.
          </span>
        </div>

        {loading ? (
          <div className="sheet-body">
            <p className="field-hint">Loading folders…</p>
          </div>
        ) : (
          <table className="file-table" aria-label="Per-folder ignore opt-in controls">
            <thead>
              <tr>
                <th>Folder</th>
                <th>.git Status</th>
                <th>node_modules Status</th>
              </tr>
            </thead>
            <tbody>
              {folders.map((folder) => {
                const gitRule = buildOptInRule(folder, '.git');
                const nmRule = buildOptInRule(folder, 'node_modules');
                const gitOptedIn = activeRuleSet.has(gitRule);
                const nmOptedIn = activeRuleSet.has(nmRule);

                return (
                  <tr key={folder}>
                    <td className="mono-num" style={{ color: 'var(--ink-primary)', fontWeight: 600 }}>
                      {folder === '/' ? '/ (Drive root)' : folder}
                    </td>
                    <td>
                      <div className="inline-actions">
                        <StatusChip
                          kind={gitOptedIn ? 'synced' : 'ignored'}
                          label={gitOptedIn ? 'Opted in' : 'Default rule: .git'}
                        />
                        {gitOptedIn ? (
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={saving}
                            onClick={() => void handleRemoveOptIn(folder, '.git')}
                          >
                            Ignore again
                          </button>
                        ) : (
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={saving}
                            onClick={() => setPendingOptIn({ folder, kind: '.git' })}
                          >
                            Opt in .git
                          </button>
                        )}
                      </div>
                    </td>
                    <td>
                      <div className="inline-actions">
                        <StatusChip
                          kind={nmOptedIn ? 'synced' : 'ignored'}
                          label={nmOptedIn ? 'Opted in' : 'Default rule: node_modules'}
                        />
                        {nmOptedIn ? (
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={saving}
                            onClick={() => void handleRemoveOptIn(folder, 'node_modules')}
                          >
                            Ignore again
                          </button>
                        ) : (
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={saving}
                            onClick={() => setPendingOptIn({ folder, kind: 'node_modules' })}
                          >
                            Opt in node_modules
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

      {/* Default Ignore Rules */}
      <div className="paper-sheet">
        <div className="sheet-header">
          <h2 className="sheet-title">Default Ignore Rules</h2>
          <span className="field-hint">Applied automatically by all Onno sync clients.</span>
        </div>
        <table className="file-table" aria-label="Default ignore rules">
          <thead>
            <tr>
              <th>Pattern</th>
              <th>Reason</th>
              <th>Rule Source</th>
            </tr>
          </thead>
          <tbody>
            {DEFAULT_RULES.map((rule) => (
              <tr key={rule.pattern}>
                <td>
                  <code className="doc-inline-code">{rule.pattern}</code>
                </td>
                <td style={{ color: 'var(--ink-secondary)' }}>{rule.reason}</td>
                <td>
                  <StatusChip kind="ignored" label={`Default rule: ${rule.pattern}`} />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>

      {/* Explicit Opt-In Warning Modal (FR-5, FR-7) */}
      {pendingOptIn && (
        <div
          className="modal-scrim"
          role="dialog"
          aria-modal="true"
          aria-labelledby="optin-warning-title"
          onClick={(e) => {
            if (e.target === e.currentTarget && !saving) setPendingOptIn(null);
          }}
        >
          <div className="paper-sheet modal-card modal-card-wide">
            <div className="modal-head">
              <h2 id="optin-warning-title" className="modal-title">
                Sync {pendingOptIn.kind} in {pendingOptIn.folder}?
              </h2>
              <button
                type="button"
                className="btn btn-ghost"
                onClick={() => !saving && setPendingOptIn(null)}
                aria-label="Close dialog"
              >
                <X size={18} strokeWidth={1.85} aria-hidden="true" />
              </button>
            </div>

            <div className="banner banner-warn" role="alert">
              <div className="banner-body">
                <AlertTriangle size={18} strokeWidth={1.85} aria-hidden="true" />
                <div>
                  <span className="banner-title">High sync volume &amp; no POSIX file locking</span>
                  <p className="banner-text" style={{ marginTop: 4 }}>
                    Onno provides eventual file-level sync, not POSIX file locking. Syncing{' '}
                    <code className="doc-inline-code">{pendingOptIn.kind}</code> can upload thousands of small files and cause index or lock-file conflicts if two machines modify the folder at the same time.
                  </p>
                </div>
              </div>
            </div>

            <p className="field-hint" style={{ marginBottom: 16 }}>
              Confirming adds{' '}
              <code className="doc-inline-code">
                {buildOptInRule(pendingOptIn.folder, pendingOptIn.kind)}
              </code>{' '}
              to <code className="doc-inline-code">/.onnoignore</code>.
            </p>

            <div className="modal-actions">
              <button
                type="button"
                className="btn"
                onClick={() => setPendingOptIn(null)}
                disabled={saving}
              >
                Cancel
              </button>
              <button
                type="button"
                className="btn btn-primary"
                onClick={() => void handleConfirmOptIn()}
                disabled={saving}
              >
                {saving ? 'Updating…' : `Confirm opt-in (${pendingOptIn.kind})`}
              </button>
            </div>
          </div>
        </div>
      )}
    </section>
  );
}
