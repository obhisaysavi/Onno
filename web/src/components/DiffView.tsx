/* Unified diff view using --diff-add-bg / --diff-del-bg tokens (spec/06-ui-design.md §2.1, §8.3) */
import { DiffLine } from '../utils/diff';

interface DiffViewProps {
  lines: DiffLine[];
  baseLabel?: string;
  targetLabel?: string;
  truncated?: boolean;
}

export function DiffView({
  lines,
  baseLabel = 'Latest saved version',
  targetLabel = 'Your edits',
  truncated = false,
}: DiffViewProps) {
  if (lines.length === 0) {
    return (
      <div className="diff-empty">
        <p>No line differences to display.</p>
      </div>
    );
  }

  return (
    <div className="diff-view" role="region" aria-label="Text diff comparison">
      <div className="diff-legend">
        <span className="diff-legend-del">− {baseLabel}</span>
        <span className="diff-legend-add">+ {targetLabel}</span>
      </div>
      <div className="diff-scroll">
        <table className="diff-table">
          <tbody>
            {lines.map((line, idx) => (
              <tr key={idx} className={`diff-row diff-${line.kind}`}>
                <td className="diff-num">{line.oldNum ?? ''}</td>
                <td className="diff-num">{line.newNum ?? ''}</td>
                <td className="diff-sign" aria-hidden="true">
                  {line.kind === 'add' ? '+' : line.kind === 'del' ? '−' : line.kind === 'meta' ? '…' : ' '}
                </td>
                <td className="diff-code">
                  <span>{line.text || '\u00A0'}</span>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
      {truncated && (
        <div className="diff-truncated-note">
          Diff summary was truncated for size. Download the file to inspect full changes.
        </div>
      )}
    </div>
  );
}
