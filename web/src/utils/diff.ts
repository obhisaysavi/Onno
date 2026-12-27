/* Unified diff parser and lightweight line-diff generator */

export interface DiffLine {
  kind: 'context' | 'add' | 'del' | 'meta';
  text: string;
  oldNum?: number;
  newNum?: number;
}

export function parseUnifiedDiff(raw: string): DiffLine[] {
  const lines = raw.replace(/\r\n/g, '\n').split('\n');
  const out: DiffLine[] = [];
  let oldNum = 0;
  let newNum = 0;

  for (const line of lines) {
    if (line.startsWith('@@')) {
      const m = line.match(/@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/);
      if (m) {
        oldNum = parseInt(m[1], 10);
        newNum = parseInt(m[2], 10);
      }
      out.push({ kind: 'meta', text: line });
    } else if (line.startsWith('--- ') || line.startsWith('+++ ')) {
      out.push({ kind: 'meta', text: line });
    } else if (line.startsWith('+')) {
      out.push({ kind: 'add', text: line.slice(1), newNum: newNum++ });
    } else if (line.startsWith('-')) {
      out.push({ kind: 'del', text: line.slice(1), oldNum: oldNum++ });
    } else if (line.startsWith(' ')) {
      out.push({ kind: 'context', text: line.slice(1), oldNum: oldNum++, newNum: newNum++ });
    } else if (line.length > 0) {
      out.push({ kind: 'context', text: line, oldNum: oldNum++, newNum: newNum++ });
    }
  }
  return out;
}

/* Compute line-by-line LCS diff between baseText (latest/old) and targetText (yours/new). */
export function computeLineDiff(baseText: string, targetText: string, maxLines = 1500): DiffLine[] {
  const a = baseText.replace(/\r\n/g, '\n').split('\n');
  const b = targetText.replace(/\r\n/g, '\n').split('\n');

  if (a.length > maxLines || b.length > maxLines) {
    // Fallback linear scan for very large files
    const out: DiffLine[] = [];
    const maxLen = Math.max(a.length, b.length);
    for (let i = 0; i < Math.min(maxLen, maxLines); i++) {
      if (a[i] === b[i]) {
        out.push({ kind: 'context', text: a[i] ?? '', oldNum: i + 1, newNum: i + 1 });
      } else {
        if (i < a.length) out.push({ kind: 'del', text: a[i], oldNum: i + 1 });
        if (i < b.length) out.push({ kind: 'add', text: b[i], newNum: i + 1 });
      }
    }
    if (maxLen > maxLines) {
      out.push({ kind: 'meta', text: `… diff truncated after ${maxLines} lines` });
    }
    return out;
  }

  const m = a.length;
  const n = b.length;
  const dp: Uint32Array[] = Array.from({ length: m + 1 }, () => new Uint32Array(n + 1));

  for (let i = m - 1; i >= 0; i--) {
    for (let j = n - 1; j >= 0; j--) {
      if (a[i] === b[j]) {
        dp[i][j] = dp[i + 1][j + 1] + 1;
      } else {
        dp[i][j] = Math.max(dp[i + 1][j], dp[i][j + 1]);
      }
    }
  }

  const out: DiffLine[] = [];
  let i = 0;
  let j = 0;
  while (i < m && j < n) {
    if (a[i] === b[j]) {
      out.push({ kind: 'context', text: a[i], oldNum: i + 1, newNum: j + 1 });
      i++;
      j++;
    } else if (dp[i + 1][j] >= dp[i][j + 1]) {
      out.push({ kind: 'del', text: a[i], oldNum: i + 1 });
      i++;
    } else {
      out.push({ kind: 'add', text: b[j], newNum: j + 1 });
      j++;
    }
  }
  while (i < m) {
    out.push({ kind: 'del', text: a[i], oldNum: i + 1 });
    i++;
  }
  while (j < n) {
    out.push({ kind: 'add', text: b[j], newNum: j + 1 });
    j++;
  }
  return out;
}
