/* Typed /api/v1 client with CSRF header, 4 MiB chunked resumable upload, and SSE live status */

export const CHUNK_SIZE = 4 * 1024 * 1024; // 4 MiB

export interface HealthResponse {
  status: string;
  version: string;
  instance_id: string;
  host_name?: string;
  setup_required: boolean;
  tls_mode: string;
  sharing_mode?: string;
  local_url?: string;
  share_urls?: string[];
  insecure_http_warning: boolean;
  tls_fingerprint_sha256?: string;
  listen_is_loopback?: boolean;
  lan_urls?: string[];
}

export interface SessionRecord {
  id: string;
  user_id: string;
  label?: string;
  last_seen_at?: string;
  expires_at: string;
  revoked_at?: string;
  created_at: string;
}

export interface LoginLinkResponse {
  id: string;
  code: string;
  url: string;
  purpose: 'open' | 'phone' | string;
  expires_at: string;
  self_signed_warning?: boolean;
}

export interface OnboardingAgentItem {
  id: string;
  label: string;
  actor_name: string;
  device_name?: string;
  token_type: string;
  grants: FolderGrant[];
  created_at: string;
  last_seen_at?: string;
}

export interface OnboardingStatusResponse {
  host_name: string;
  local_url: string;
  prompt_url: string;
  prompt_line: string;
  public_prompt_line: string;
  has_agent: boolean;
  connected_agents: OnboardingAgentItem[];
  file_count: number;
  has_files: boolean;
  sharing_mode: 'off' | 'lan' | 'tailscale' | 'domain' | string;
  sharing_enabled: boolean;
  connected_devices: OnboardingAgentItem[];
  pending_approvals: number;
  is_owner: boolean;
}

export interface SharingStatusResponse {
  mode: 'off' | 'lan' | 'tailscale' | 'domain' | string;
  host_name: string;
  local_url: string;
  share_urls: string[];
  domain?: string;
  public_url?: string;
  listen_addr?: string;
  tls_fingerprint_sha256?: string;
  self_signed_warning: boolean;
  firewall_confirmed: boolean;
  active: boolean;
}

export interface JoinInviteRecord {
  id: string;
  name: string;
  grants: FolderGrant[];
  status: 'pending_claim' | 'pending_approval' | 'approved' | 'rejected' | string;
  device_name?: string;
  device_os?: string;
  issued_token_id?: string;
  expires_at: string;
  claimed_at?: string;
  decided_at?: string;
  created_at: string;
}

export interface CreateJoinInviteResponse {
  invite: JoinInviteRecord;
  code: string;
  hub_url: string;
  pin?: string;
  windows_command: string;
  unix_command: string;
}

export interface User {
  id: string;
  username: string;
  role: 'admin' | 'member';
  created_at: string;
}

export interface FolderGrant {
  path_prefix: string;
  mode: 'read' | 'write' | string;
}

export interface UserWithGrants extends User {
  disabled_at?: string;
  password_changed_at?: string;
  grants: FolderGrant[];
}

export interface TokenRecord {
  id: string;
  user_id: string;
  label: string;
  token_type: 'device' | 'agent' | 'api' | string;
  actor_type: 'person' | 'agent' | string;
  actor_name: string;
  device_name?: string;
  grants: FolderGrant[];
  expires_at?: string;
  revoked_at?: string;
  created_at: string;
  last_seen_at?: string;
  client_mode?: 'sync' | 'mount' | string;
  online?: boolean;
}

export interface ReportedIgnoredItem {
  device_id: string;
  device_name: string;
  path: string;
  rule: string;
  reason: string;
}

export interface CreateTokenRequest {
  label: string;
  token_type: 'device' | 'agent' | 'api';
  actor_type?: 'person' | 'agent';
  actor_name?: string;
  device_name?: string;
  grants: FolderGrant[];
  expires_in_seconds?: number;
  never_expires?: boolean;
}

export interface CreateTokenResponse {
  token: TokenRecord;
  bearer_token: string;
}

export interface ConnectCodeRecord {
  id: string;
  user_id: string;
  device_name: string;
  grants: FolderGrant[];
  expires_at: string;
  used_at?: string;
  created_at: string;
}

export interface CreateConnectCodeResponse {
  connect_code: ConnectCodeRecord;
  code: string;
  tls_mode?: string;
  tls_fingerprint_sha256?: string;
  listen_is_loopback?: boolean;
  lan_urls?: string[];
}

export interface HubSettings {
  retention_days: number;
  max_file_size_bytes: number;
  disk_reserve_percent: number;
  disk_reserve_min_bytes: number;
  disk_reserve_max_bytes: number;
  agent_reads_per_min: number;
  agent_writes_per_min: number;
  device_max_concurrent_transfers: number;
  s3_lru_cache_bytes: number;
}

export type HubSettingsPatch = Partial<HubSettings>;

export interface InviteRecord {
  id: string;
  username_hint?: string;
  grants: FolderGrant[];
  created_by: string;
  expires_at: string;
  used_at?: string;
  created_at: string;
}

export interface CreateInviteResponse {
  invite: InviteRecord;
  token: string;
}

export interface AuthResponse {
  user: User;
  csrf_token: string;
}

export interface EntryMeta {
  entry_id: string;
  path_nfc: string;
  name: string;
  is_dir: boolean;
  revision: number;
  size: number;
  sha256?: string;
  mime_type?: string;
  executable: boolean;
  is_conflict: boolean;
  author_type?: 'person' | 'agent' | string;
  author_name?: string;
  device_name?: string;
  created_at: string;
  updated_at: string;
}

export interface ListEntriesResponse {
  path: string;
  entries: EntryMeta[];
  next_cursor?: string;
}

export interface SearchResultItem extends EntryMeta {
  snippet?: string;
}

export interface SearchResponse {
  query: string;
  results: SearchResultItem[];
  next_cursor?: string;
}

export interface ConflictListResponse {
  entries: EntryMeta[];
  next_cursor?: string;
}

export interface RevisionMeta {
  id: string;
  entry_id: string;
  revision: number;
  parent_rev_id?: string;
  merge_parent_rev_id?: string;
  size: number;
  sha256: string;
  mime_type: string;
  author_type: 'person' | 'agent' | string;
  author_name: string;
  device_name?: string;
  created_at: string;
}

export interface HistoryResponse {
  entry_id: string;
  path_nfc: string;
  revisions: RevisionMeta[];
  next_cursor?: string;
}

export interface RestoreFileRequest {
  entry_id?: string;
  path?: string;
  target_revision?: number;
  expected_revision?: number;
  target_path?: string;
}

export interface TrashEntry extends EntryMeta {
  deleted_at: string;
}

export interface TrashListResponse {
  entries: TrashEntry[];
  next_cursor?: string;
}

export interface ChangesResponse {
  instance_id: string;
  latest_change_id: number;
  changes: ChangeEvent[];
  has_more: boolean;
}

export interface ConflictDetails {
  current_revision?: number;
  current_sha256?: string;
  author?: string;
  updated_at?: string;
  diff?: string;
  diff_truncated?: boolean;
}

export interface InitUploadResponse {
  upload_id: string;
  chunk_size: number;
  missing_chunks: number[];
  expires_at: string;
}

export interface ChangeEvent {
  change_id: number;
  entry_id: string;
  path_nfc: string;
  event_type: string;
  revision?: number;
  created_at?: string;
}

export class ApiError extends Error {
  status: number;
  code: string;
  details?: Record<string, unknown>;

  constructor(status: number, code: string, message: string, details?: Record<string, unknown>) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

export class ConflictError extends ApiError {
  currentRevision?: number;
  currentSha256?: string;
  author?: string;
  updatedAt?: string;
  diff?: string;
  diffTruncated: boolean;

  constructor(message: string, details?: ConflictDetails) {
    super(409, 'conflict', message, details as Record<string, unknown> | undefined);
    this.name = 'ConflictError';
    this.currentRevision =
      typeof details?.current_revision === 'number' ? details.current_revision : undefined;
    this.currentSha256 = typeof details?.current_sha256 === 'string' ? details.current_sha256 : undefined;
    this.author = typeof details?.author === 'string' ? details.author : undefined;
    this.updatedAt = typeof details?.updated_at === 'string' ? details.updated_at : undefined;
    this.diff = typeof details?.diff === 'string' ? details.diff : undefined;
    this.diffTruncated = Boolean(details?.diff_truncated);
  }
}

const CSRF_KEY = 'onno-csrf';
const USER_KEY = 'onno-user';

let csrfTokenMemory: string | null = null;

export function getCsrfToken(): string | null {
  if (csrfTokenMemory) return csrfTokenMemory;
  try {
    csrfTokenMemory = sessionStorage.getItem(CSRF_KEY);
  } catch {
    // ignore
  }
  return csrfTokenMemory;
}

export function setSessionState(user: User | null, csrfToken?: string | null): void {
  if (csrfToken !== undefined) {
    csrfTokenMemory = csrfToken;
    try {
      if (csrfToken) sessionStorage.setItem(CSRF_KEY, csrfToken);
      else sessionStorage.removeItem(CSRF_KEY);
    } catch {
      // ignore
    }
  }
  try {
    if (user) sessionStorage.setItem(USER_KEY, JSON.stringify(user));
    else sessionStorage.removeItem(USER_KEY);
  } catch {
    // ignore
  }
}

export function getStoredUser(): User | null {
  try {
    const raw = sessionStorage.getItem(USER_KEY);
    if (raw) return JSON.parse(raw) as User;
  } catch {
    // ignore
  }
  return null;
}

async function requestJSON<T>(
  url: string,
  options: {
    method?: string;
    body?: unknown;
    headers?: Record<string, string>;
    signal?: AbortSignal;
  } = {},
): Promise<T> {
  const method = (options.method ?? 'GET').toUpperCase();
  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...(options.headers ?? {}),
  };

  if (options.body !== undefined) {
    headers['Content-Type'] = 'application/json';
  }

  if (method !== 'GET' && method !== 'HEAD') {
    const csrf = getCsrfToken();
    if (csrf) {
      headers['X-Onno-CSRF'] = csrf;
    }
  }

  const res = await fetch(url, {
    method,
    headers,
    credentials: 'same-origin',
    body: options.body !== undefined ? JSON.stringify(options.body) : undefined,
    signal: options.signal,
  });

  if (!res.ok) {
    let code = 'http_error';
    let message = `Request failed (${res.status})`;
    let details: Record<string, unknown> | undefined;
    try {
      const parsed = (await res.json()) as {
        error?: { code?: string; message?: string; details?: Record<string, unknown> };
      };
      if (parsed?.error) {
        code = parsed.error.code ?? code;
        message = parsed.error.message ?? message;
        details = parsed.error.details;
      }
    } catch {
      // non-JSON error body
    }
    if (res.status === 409) {
      throw new ConflictError(message, details as ConflictDetails | undefined);
    }
    throw new ApiError(res.status, code, message, details);
  }

  return (await res.json()) as T;
}

function buildFileQuery(opts: {
  path?: string;
  entryId?: string;
  revision?: number;
  download?: boolean;
}): string {
  const qs = new URLSearchParams();
  if (opts.path) qs.set('path', opts.path);
  if (opts.entryId) qs.set('entry_id', opts.entryId);
  if (opts.revision && opts.revision > 0) qs.set('revision', String(opts.revision));
  if (opts.download) qs.set('download', '1');
  return qs.toString();
}

export const api = {
  getHealth: () => requestJSON<HealthResponse>('/api/v1/health'),

  setupAdmin: async (payload: { setup_code: string; username: string; password: string }) => {
    const res = await requestJSON<AuthResponse>('/api/v1/setup', {
      method: 'POST',
      body: payload,
    });
    setSessionState(res.user, res.csrf_token);
    return res;
  },

  login: async (payload: { username: string; password: string }) => {
    const res = await requestJSON<AuthResponse>('/api/v1/auth/login', {
      method: 'POST',
      body: payload,
    });
    setSessionState(res.user, res.csrf_token);
    return res;
  },

  acceptInvite: async (payload: { token: string; username: string; password: string }) => {
    const res = await requestJSON<AuthResponse>('/api/v1/invites/accept', {
      method: 'POST',
      body: payload,
    });
    setSessionState(res.user, res.csrf_token);
    return res;
  },

  logout: async () => {
    try {
      await requestJSON<{ ok: boolean }>('/api/v1/auth/logout', { method: 'POST' });
    } finally {
      setSessionState(null, null);
    }
  },

  listEntries: (path: string, cursor?: string, limit = 100) => {
    const qs = new URLSearchParams({ path: path || '/', limit: String(limit) });
    if (cursor) qs.set('cursor', cursor);
    return requestJSON<ListEntriesResponse>(`/api/v1/entries?${qs.toString()}`);
  },

  createFolder: (path: string) =>
    requestJSON<EntryMeta>('/api/v1/folders', {
      method: 'POST',
      body: { path },
    }),

  deleteEntry: (payload: { path: string; entry_id?: string; expected_revision?: number }) =>
    requestJSON<{ deleted: boolean; entry: EntryMeta }>('/api/v1/files', {
      method: 'DELETE',
      body: payload,
    }),

  searchFiles: (q: string, path?: string, cursor?: string, limit = 50) => {
    const qs = new URLSearchParams({ q, limit: String(limit) });
    if (path && path !== '/') qs.set('path', path);
    if (cursor) qs.set('cursor', cursor);
    return requestJSON<SearchResponse>(`/api/v1/search?${qs.toString()}`);
  },

  listConflicts: (path?: string, limit = 50) => {
    const qs = new URLSearchParams({ limit: String(limit) });
    if (path && path !== '/') qs.set('path', path);
    return requestJSON<ConflictListResponse>(`/api/v1/conflicts?${qs.toString()}`);
  },

  resolveConflict: (entryId: string) =>
    requestJSON<EntryMeta>(`/api/v1/conflicts/${encodeURIComponent(entryId)}/resolve`, {
      method: 'POST',
    }),

  listIgnored: () => requestJSON<{ items: ReportedIgnoredItem[] }>('/api/v1/ignored'),

  getFileMeta: (opts: { path?: string; entryId?: string }) => {
    const qs = buildFileQuery(opts);
    return requestJSON<EntryMeta>(`/api/v1/files/meta?${qs}`);
  },

  fileDownloadUrl: (opts: { path?: string; entryId?: string; revision?: number; download?: boolean }) => {
    const qs = buildFileQuery({ ...opts, download: opts.download ?? true });
    return `/api/v1/files/content?${qs}`;
  },

  fileContentUrl: (opts: { path?: string; entryId?: string; revision?: number }) => {
    const qs = buildFileQuery(opts);
    return `/api/v1/files/content?${qs}`;
  },

  getFileContentText: async (opts: {
    path?: string;
    entryId?: string;
    revision?: number;
    signal?: AbortSignal;
  }): Promise<string> => {
    const qs = buildFileQuery(opts);
    const res = await fetch(`/api/v1/files/content?${qs}`, {
      credentials: 'same-origin',
      signal: opts.signal,
    });
    if (!res.ok) {
      throw new ApiError(res.status, 'content_fetch_failed', `Failed to load file (${res.status})`);
    }
    return await res.text();
  },

  getFileContentBuffer: async (opts: {
    path?: string;
    entryId?: string;
    revision?: number;
    signal?: AbortSignal;
  }): Promise<ArrayBuffer> => {
    const qs = buildFileQuery(opts);
    const res = await fetch(`/api/v1/files/content?${qs}`, {
      credentials: 'same-origin',
      signal: opts.signal,
    });
    if (!res.ok) {
      throw new ApiError(res.status, 'content_fetch_failed', `Failed to load file (${res.status})`);
    }
    return await res.arrayBuffer();
  },

  getFileHistory: (opts: { path?: string; entryId?: string; cursor?: string; limit?: number }) => {
    const qs = new URLSearchParams({ limit: String(opts.limit ?? 50) });
    if (opts.path) qs.set('path', opts.path);
    if (opts.entryId) qs.set('entry_id', opts.entryId);
    if (opts.cursor) qs.set('cursor', opts.cursor);
    return requestJSON<HistoryResponse>(`/api/v1/files/history?${qs.toString()}`);
  },

  restoreFile: (req: RestoreFileRequest) =>
    requestJSON<EntryMeta>('/api/v1/files/restore', {
      method: 'POST',
      body: req,
    }),

  listTrash: (cursor?: string, limit = 100) => {
    const qs = new URLSearchParams({ limit: String(limit) });
    if (cursor) qs.set('cursor', cursor);
    return requestJSON<TrashListResponse>(`/api/v1/trash?${qs.toString()}`);
  },

  deleteTrashEntry: (entryId: string) =>
    requestJSON<{ deleted: boolean; entry_id: string }>(
      `/api/v1/trash/${encodeURIComponent(entryId)}`,
      { method: 'DELETE' },
    ),

  emptyTrash: () =>
    requestJSON<{ emptied: boolean; deleted_count: number }>('/api/v1/trash/empty', {
      method: 'POST',
    }),

  listChanges: (since?: number, limit = 50) => {
    const qs = new URLSearchParams({ limit: String(limit) });
    if (since !== undefined) qs.set('since', String(since));
    return requestJSON<ChangesResponse>(`/api/v1/changes?${qs.toString()}`);
  },

  listTrashCount: async (): Promise<number> => {
    const res = await requestJSON<{ entries?: unknown[] }>('/api/v1/trash?limit=100');
    return res.entries?.length ?? 0;
  },

  listTokens: (all = false) =>
    requestJSON<{ tokens: TokenRecord[] }>(`/api/v1/tokens${all ? '?all=true' : ''}`),

  createToken: (payload: CreateTokenRequest) =>
    requestJSON<CreateTokenResponse>('/api/v1/tokens', {
      method: 'POST',
      body: payload,
    }),

  revokeToken: (id: string) =>
    requestJSON<{ ok: boolean }>(`/api/v1/tokens/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  createConnectCode: (payload: { device_name: string; grants: FolderGrant[] }) =>
    requestJSON<CreateConnectCodeResponse>('/api/v1/connect-codes', {
      method: 'POST',
      body: payload,
    }),

  getDeviceSyncFolders: (tokenId: string) =>
    requestJSON<{ folders: string[] }>(
      `/api/v1/devices/${encodeURIComponent(tokenId)}/sync-folders`,
    ),

  setDeviceSyncFolders: (tokenId: string, folders: string[]) =>
    requestJSON<{ folders: string[] }>(
      `/api/v1/devices/${encodeURIComponent(tokenId)}/sync-folders`,
      {
        method: 'PUT',
        body: { folders },
      },
    ),

  getAdminSettings: () => requestJSON<{ settings: HubSettings }>('/api/v1/admin/settings'),

  updateAdminSettings: (patch: HubSettingsPatch) =>
    requestJSON<{ settings: HubSettings }>('/api/v1/admin/settings', {
      method: 'PATCH',
      body: patch,
    }),

  listUsers: () => requestJSON<{ users: UserWithGrants[] }>('/api/v1/admin/users'),

  createInvite: (payload: { username_hint?: string; grants: FolderGrant[] }) =>
    requestJSON<CreateInviteResponse>('/api/v1/invites', {
      method: 'POST',
      body: payload,
    }),

  disableUser: (id: string, disabled: boolean) =>
    requestJSON<{ ok: boolean }>(`/api/v1/admin/users/${encodeURIComponent(id)}/disable`, {
      method: 'POST',
      body: { disabled },
    }),

  setUserGrants: (id: string, grants: FolderGrant[]) =>
    requestJSON<{ ok: boolean }>(`/api/v1/admin/users/${encodeURIComponent(id)}/grants`, {
      method: 'PUT',
      body: { grants },
    }),

  changePassword: (payload: { current_password: string; new_password: string }) =>
    requestJSON<{ ok: boolean }>('/api/v1/auth/change-password', {
      method: 'POST',
      body: payload,
    }),

  createLoginLink: (payload?: { purpose?: 'open' | 'phone'; label?: string }) =>
    requestJSON<LoginLinkResponse>('/api/v1/auth/link', {
      method: 'POST',
      body: payload ?? { purpose: 'open' },
    }),

  redeemLoginLink: async (code: string, label?: string): Promise<AuthResponse> => {
    const res = await requestJSON<AuthResponse>('/api/v1/auth/link/redeem', {
      method: 'POST',
      body: { code, label },
    });
    setSessionState(res.user, res.csrf_token);
    return res;
  },

  listSessions: () =>
    requestJSON<{ sessions: SessionRecord[]; current_session_id: string }>('/api/v1/sessions'),

  revokeSession: (id: string) =>
    requestJSON<{ ok: boolean }>(`/api/v1/sessions/${encodeURIComponent(id)}`, {
      method: 'DELETE',
    }),

  getOnboardingStatus: () => requestJSON<OnboardingStatusResponse>('/api/v1/onboarding/status'),

  getSharing: () => requestJSON<SharingStatusResponse>('/api/v1/sharing'),

  updateSharing: (payload: {
    mode: string;
    listen_addr?: string;
    domain?: string;
    public_url?: string;
    firewall_confirmed?: boolean;
  }) =>
    requestJSON<SharingStatusResponse>('/api/v1/sharing', {
      method: 'PUT',
      body: payload,
    }),

  listJoinInvites: () => requestJSON<{ invites: JoinInviteRecord[] }>('/api/v1/join-invites'),

  createJoinInvite: (payload: { name: string; grants: FolderGrant[] }) =>
    requestJSON<CreateJoinInviteResponse>('/api/v1/join-invites', {
      method: 'POST',
      body: payload,
    }),

  approveJoinInvite: (id: string) =>
    requestJSON<{ invite: JoinInviteRecord; token: TokenRecord }>(
      `/api/v1/join-invites/${encodeURIComponent(id)}/approve`,
      { method: 'POST' },
    ),

  rejectJoinInvite: (id: string) =>
    requestJSON<{ invite: JoinInviteRecord }>(
      `/api/v1/join-invites/${encodeURIComponent(id)}/reject`,
      { method: 'POST' },
    ),

  updateTokenGrants: (id: string, grants: FolderGrant[]) =>
    requestJSON<{ token: TokenRecord }>(`/api/v1/tokens/${encodeURIComponent(id)}/grants`, {
      method: 'PUT',
      body: { grants },
    }),

  getPromptMD: async (): Promise<string> => {
    const res = await fetch('/prompt.md', { credentials: 'include' });
    if (!res.ok) throw new ApiError(res.status, 'prompt_error', 'Failed to load prompt.md');
    return res.text();
  },
};

/* SHA-256 helper using Web Crypto API */
export async function sha256Hex(buf: ArrayBuffer): Promise<string> {
  const hashBuf = await crypto.subtle.digest('SHA-256', buf);
  const bytes = new Uint8Array(hashBuf);
  let hex = '';
  for (let i = 0; i < bytes.length; i++) {
    hex += bytes[i].toString(16).padStart(2, '0');
  }
  return hex;
}

export interface ChunkedUploadProgress {
  completedChunks: number;
  totalChunks: number;
  bytesSent: number;
  totalBytes: number;
  percent: number;
}

export interface ChunkedUploadController {
  isPaused: () => boolean;
  isCancelled: () => boolean;
  waitWhilePaused: () => Promise<void>;
  signal: AbortSignal;
}

export async function uploadFileChunked(opts: {
  path: string;
  file: Blob;
  createOnly?: boolean;
  expectedRevision?: number;
  forceConflictCopy?: boolean;
  controller: ChunkedUploadController;
  onProgress?: (p: ChunkedUploadProgress) => void;
}): Promise<EntryMeta> {
  const { path, file, createOnly, expectedRevision, forceConflictCopy, controller, onProgress } = opts;
  const totalSize = file.size;
  const chunkCount = totalSize === 0 ? 0 : Math.ceil(totalSize / CHUNK_SIZE);

  // Compute per-chunk SHA-256 hashes
  const chunkHashes: string[] = [];
  for (let i = 0; i < chunkCount; i++) {
    if (controller.isCancelled()) throw new DOMException('Upload cancelled', 'AbortError');
    const slice = file.slice(i * CHUNK_SIZE, Math.min(totalSize, (i + 1) * CHUNK_SIZE));
    const buf = await slice.arrayBuffer();
    chunkHashes.push(await sha256Hex(buf));
  }

  const idempotencyKey =
    typeof crypto.randomUUID === 'function'
      ? crypto.randomUUID()
      : `${Date.now()}-${Math.random().toString(36).slice(2)}`;

  const initBody: Record<string, unknown> = {
    path,
    total_size: totalSize,
    client_mode: 'api',
    chunk_hashes: chunkHashes,
    idempotency_key: idempotencyKey,
  };
  if (createOnly) {
    initBody.create_only = true;
  } else if (expectedRevision !== undefined) {
    initBody.expected_revision = expectedRevision;
  }
  if (forceConflictCopy) {
    initBody.force_conflict_copy = true;
  }

  const initRes = await requestJSON<InitUploadResponse>('/api/v1/uploads', {
    method: 'POST',
    body: initBody,
    signal: controller.signal,
  });

  const missingSet = new Set(initRes.missing_chunks ?? []);
  const chunkSize = initRes.chunk_size || CHUNK_SIZE;
  let completedChunks = chunkCount - missingSet.size;
  let bytesSent = completedChunks * chunkSize;

  const report = () => {
    const pct = chunkCount === 0 ? 100 : Math.min(99, Math.round((completedChunks / chunkCount) * 100));
    onProgress?.({
      completedChunks,
      totalChunks: Math.max(1, chunkCount),
      bytesSent: Math.min(totalSize, bytesSent),
      totalBytes: totalSize,
      percent: pct,
    });
  };
  report();

  for (let i = 0; i < chunkCount; i++) {
    if (!missingSet.has(i)) continue;
    await controller.waitWhilePaused();
    if (controller.isCancelled()) throw new DOMException('Upload cancelled', 'AbortError');

    const start = i * chunkSize;
    const end = Math.min(totalSize, start + chunkSize);
    const slice = file.slice(start, end);
    const headers: Record<string, string> = {
      'Content-Type': 'application/octet-stream',
      'X-Chunk-SHA256': chunkHashes[i],
    };
    const csrf = getCsrfToken();
    if (csrf) headers['X-Onno-CSRF'] = csrf;

    const putRes = await fetch(`/api/v1/uploads/${encodeURIComponent(initRes.upload_id)}/chunks/${i}`, {
      method: 'PUT',
      headers,
      credentials: 'same-origin',
      body: slice,
      signal: controller.signal,
    });

    if (!putRes.ok) {
      let code = 'upload_chunk_failed';
      let message = `Chunk ${i + 1} failed (${putRes.status})`;
      try {
        const parsed = (await putRes.json()) as { error?: { code?: string; message?: string } };
        if (parsed?.error) {
          code = parsed.error.code ?? code;
          message = parsed.error.message ?? message;
        }
      } catch {
        // ignore
      }
      throw new ApiError(putRes.status, code, message);
    }

    completedChunks++;
    bytesSent += end - start;
    report();
  }

  await controller.waitWhilePaused();
  if (controller.isCancelled()) throw new DOMException('Upload cancelled', 'AbortError');

  const committed = await requestJSON<EntryMeta>(
    `/api/v1/uploads/${encodeURIComponent(initRes.upload_id)}/commit`,
    {
      method: 'POST',
      body: { idempotency_key: idempotencyKey },
      signal: controller.signal,
    },
  );

  onProgress?.({
    completedChunks: Math.max(1, chunkCount),
    totalChunks: Math.max(1, chunkCount),
    bytesSent: totalSize,
    totalBytes: totalSize,
    percent: 100,
  });

  return committed;
}

export async function saveTextFile(opts: {
  path: string;
  content: string;
  expectedRevision?: number;
  forceConflictCopy?: boolean;
  signal?: AbortSignal;
}): Promise<EntryMeta> {
  const blob = new Blob([opts.content], { type: 'text/plain; charset=utf-8' });
  const ac = new AbortController();
  const signal = opts.signal ?? ac.signal;
  return uploadFileChunked({
    path: opts.path,
    file: blob,
    expectedRevision: opts.expectedRevision,
    forceConflictCopy: opts.forceConflictCopy,
    controller: {
      isPaused: () => false,
      isCancelled: () => signal.aborted,
      waitWhilePaused: async () => {},
      signal,
    },
  });
}

export type SyncConnectionState = 'synced' | 'syncing' | 'offline';

export function subscribeEvents(
  instanceId: string | undefined,
  callbacks: {
    onChange: (ev: ChangeEvent) => void;
    onConnectionChange: (state: SyncConnectionState) => void;
  },
): () => void {
  if (typeof EventSource === 'undefined') {
    return () => {};
  }
  const qs = new URLSearchParams();
  if (instanceId) qs.set('instance_id', instanceId);
  const url = `/api/v1/events${qs.toString() ? `?${qs.toString()}` : ''}`;

  callbacks.onConnectionChange('syncing');
  const es = new EventSource(url, { withCredentials: true });

  es.addEventListener('connected', () => {
    callbacks.onConnectionChange('synced');
  });

  es.addEventListener('change', (msg) => {
    callbacks.onConnectionChange('synced');
    try {
      const parsed = JSON.parse((msg as MessageEvent).data) as ChangeEvent;
      callbacks.onChange(parsed);
    } catch {
      // ignore malformed event
    }
  });

  es.addEventListener('resync_required', () => {
    callbacks.onChange({
      change_id: 0,
      entry_id: '',
      path_nfc: '/',
      event_type: 'resync_required',
    });
  });

  es.onerror = () => {
    if (es.readyState === EventSource.CLOSED) {
      callbacks.onConnectionChange('offline');
    } else {
      callbacks.onConnectionChange('offline');
    }
  };

  return () => {
    es.close();
  };
}
