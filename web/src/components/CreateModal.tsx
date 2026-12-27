import { FormEvent, useEffect, useRef, useState } from 'react';
import { X } from 'lucide-react';

export type CreateKind = 'folder' | 'file';

interface CreateModalProps {
  kind: CreateKind;
  currentPath: string;
  onClose: () => void;
  onSubmit: (name: string, initialContent?: string) => Promise<void>;
}

export function CreateModal({ kind, currentPath, onClose, onSubmit }: CreateModalProps) {
  const [name, setName] = useState('');
  const [content, setContent] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [submitting, setSubmitting] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    inputRef.current?.focus();
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose();
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [onClose]);

  async function handleSubmit(e: FormEvent) {
    e.preventDefault();
    const trimmed = name.trim();
    if (!trimmed) {
      setError(`Please enter a ${kind} name.`);
      return;
    }
    if (trimmed.includes('/') || trimmed.includes('\\')) {
      setError('Name cannot contain slashes.');
      return;
    }
    setError(null);
    setSubmitting(true);
    try {
      await onSubmit(trimmed, kind === 'file' ? content : undefined);
      onClose();
    } catch (err) {
      setError(err instanceof Error ? err.message : `Could not create ${kind}.`);
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <div
      className="modal-scrim"
      role="dialog"
      aria-modal="true"
      aria-labelledby="create-modal-title"
      onClick={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div className="paper-sheet modal-card">
        <div className="modal-head">
          <h2 id="create-modal-title" className="modal-title">
            {kind === 'folder' ? 'New folder' : 'New file'}
          </h2>
          <button type="button" className="btn btn-ghost" onClick={onClose} aria-label="Close dialog">
            <X size={18} strokeWidth={1.85} aria-hidden="true" />
          </button>
        </div>

        <p className="field-hint" style={{ marginBottom: 14 }}>
          Location: <span className="mono-num">{currentPath}</span>
        </p>

        <form onSubmit={handleSubmit} className="auth-form" noValidate>
          <div className="field">
            <label className="field-label" htmlFor="create-name-input">
              {kind === 'folder' ? 'Folder name' : 'File name'}
            </label>
            <input
              ref={inputRef}
              id="create-name-input"
              className={`input${error ? ' input-invalid' : ''}`}
              type="text"
              placeholder={kind === 'folder' ? 'e.g. q4-launch' : 'e.g. notes.md'}
              value={name}
              onChange={(e) => setName(e.target.value)}
              aria-describedby={error ? 'create-name-error' : undefined}
              required
            />
            {error && (
              <span id="create-name-error" className="field-error" role="alert">
                {error}
              </span>
            )}
          </div>

          {kind === 'file' && (
            <div className="field">
              <label className="field-label" htmlFor="create-content-input">
                Initial text (optional)
              </label>
              <textarea
                id="create-content-input"
                className="input input-mono"
                rows={4}
                placeholder="# Notes"
                value={content}
                onChange={(e) => setContent(e.target.value)}
              />
            </div>
          )}

          <div className="modal-actions">
            <button type="button" className="btn" onClick={onClose} disabled={submitting}>
              Cancel
            </button>
            <button type="submit" className="btn btn-primary" disabled={submitting}>
              {submitting ? 'Creating…' : kind === 'folder' ? 'Create folder' : 'Create file'}
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
