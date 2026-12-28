/* Plain-language formatting & path helpers */

export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return '—';
  if (bytes === 0) return '0 B';
  const units = ['B', 'KB', 'MB', 'GB', 'TB'];
  let val = bytes;
  let idx = 0;
  while (val >= 1024 && idx < units.length - 1) {
    val /= 1024;
    idx++;
  }
  return idx === 0 ? `${val} B` : `${val.toFixed(val >= 100 ? 0 : 1)} ${units[idx]}`;
}

export function formatRelativeTime(iso: string): string {
  if (!iso) return '—';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '—';
  const diffSec = Math.floor((Date.now() - date.getTime()) / 1000);
  if (diffSec < 45) return 'Just now';
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `${diffMin}m ago`;
  const diffHr = Math.floor(diffMin / 60);
  if (diffHr < 24) return `${diffHr}h ago`;
  const diffDay = Math.floor(diffHr / 24);
  if (diffDay === 1) return 'Yesterday';
  if (diffDay < 30) return `${diffDay}d ago`;
  return date.toLocaleDateString();
}

export function formatTimeUntil(iso: string): string {
  if (!iso) return '—';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '—';
  const diffSec = Math.floor((date.getTime() - Date.now()) / 1000);
  if (diffSec <= 0) return 'Expired';
  if (diffSec < 60) return 'in <1m';
  const diffMin = Math.floor(diffSec / 60);
  if (diffMin < 60) return `in ${diffMin}m`;
  const diffHr = Math.round(diffMin / 60);
  if (diffHr < 48) return `in ${diffHr}h`;
  return `in ${Math.round(diffHr / 24)}d`;
}

export function normalizePath(p: string): string {
  const cleaned = p.replace(/\\/g, '/').replace(/\/+/g, '/').trim();
  if (!cleaned || cleaned === '/') return '/';
  const withLead = cleaned.startsWith('/') ? cleaned : `/${cleaned}`;
  return withLead.length > 1 && withLead.endsWith('/') ? withLead.slice(0, -1) : withLead;
}

export function joinPath(parent: string, name: string): string {
  const base = normalizePath(parent);
  const seg = name.replace(/^\/+|\/+$/g, '');
  if (!seg) return base;
  return base === '/' ? `/${seg}` : `${base}/${seg}`;
}

export function parentPath(p: string): string {
  const norm = normalizePath(p);
  if (norm === '/') return '/';
  const idx = norm.lastIndexOf('/');
  return idx <= 0 ? '/' : norm.slice(0, idx);
}

export interface BreadcrumbSegment {
  label: string;
  path: string;
}

export function pathBreadcrumbs(p: string): BreadcrumbSegment[] {
  const norm = normalizePath(p);
  const crumbs: BreadcrumbSegment[] = [{ label: 'Home', path: '/' }];
  if (norm === '/') return crumbs;
  const parts = norm.slice(1).split('/');
  let acc = '';
  for (const part of parts) {
    acc += `/${part}`;
    crumbs.push({ label: part, path: acc });
  }
  return crumbs;
}

const DEFAULT_IGNORED_NAMES = new Set(['.git', 'node_modules', '.ds_store', 'thumbs.db']);

export function isDefaultIgnoredName(name: string): boolean {
  const lower = name.toLowerCase();
  if (DEFAULT_IGNORED_NAMES.has(lower)) return true;
  if (lower.endsWith('.tmp') || lower.startsWith('~$')) return true;
  return false;
}
