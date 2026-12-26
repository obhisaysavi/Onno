import { AlertTriangle, CheckCircle2, Cloud, EyeOff, RefreshCw, WifiOff } from 'lucide-react';

export type StatusKind = 'synced' | 'syncing' | 'offline' | 'conflict' | 'cloud' | 'ignored';

interface StatusChipProps {
  kind: StatusKind;
  label?: string;
}

const DEFAULT_LABELS: Record<StatusKind, string> = {
  synced: 'Synced',
  syncing: 'Syncing',
  offline: 'Offline',
  conflict: 'Conflict',
  cloud: 'Cloud-only',
  ignored: '.onnoignore',
};

export function StatusChip({ kind, label }: StatusChipProps) {
  const text = label ?? DEFAULT_LABELS[kind];
  return (
    <span className={`status-chip status-${kind}`}>
      {kind === 'synced' && <CheckCircle2 size={13} strokeWidth={1.85} aria-hidden="true" />}
      {kind === 'syncing' && (
        <RefreshCw size={13} strokeWidth={1.85} className="spin-slow" aria-hidden="true" />
      )}
      {kind === 'offline' && <WifiOff size={13} strokeWidth={1.85} aria-hidden="true" />}
      {kind === 'conflict' && <AlertTriangle size={13} strokeWidth={1.85} aria-hidden="true" />}
      {kind === 'cloud' && <Cloud size={13} strokeWidth={1.85} aria-hidden="true" />}
      {kind === 'ignored' && <EyeOff size={13} strokeWidth={1.85} aria-hidden="true" />}
      <span>{text}</span>
    </span>
  );
}

interface ActorStampProps {
  authorType?: string;
  authorName?: string;
  deviceName?: string;
}

export function ActorStamp({ authorType, authorName, deviceName }: ActorStampProps) {
  const isAgent = authorType === 'agent';
  const name = authorName?.trim() || (isAgent ? 'MCP Agent' : 'You');
  const suffix = deviceName?.trim() || (isAgent ? 'MCP' : 'Web');
  const label = `${name} · ${suffix}`;

  return (
    <span className={`stamp ${isAgent ? 'stamp-agent' : 'stamp-human'}`} title={label}>
      {label}
    </span>
  );
}
