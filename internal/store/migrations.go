package store

type migration struct {
	version int
	name    string
	sql     string
}

var schemaMigrations = []migration{
	{
		version: 1,
		name:    "initial_auth_tokens_audit",
		sql: `
CREATE TABLE IF NOT EXISTS hub_meta (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	instance_id TEXT NOT NULL,
	schema_version INTEGER NOT NULL,
	settings_json TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
	id TEXT PRIMARY KEY,
	username TEXT NOT NULL UNIQUE COLLATE NOCASE,
	password_hash TEXT NOT NULL,
	role TEXT NOT NULL CHECK (role IN ('admin', 'member')),
	disabled_at TEXT,
	password_changed_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS invites (
	id TEXT PRIMARY KEY,
	token_hash TEXT NOT NULL UNIQUE,
	username_hint TEXT NOT NULL DEFAULT '',
	grants_json TEXT NOT NULL DEFAULT '[]',
	created_by TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at TEXT NOT NULL,
	used_at TEXT,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token_hash TEXT NOT NULL UNIQUE,
	csrf_token TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	revoked_at TEXT,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);

CREATE TABLE IF NOT EXISTS user_folder_grants (
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	path_prefix TEXT NOT NULL,
	mode TEXT NOT NULL CHECK (mode IN ('read', 'write')),
	PRIMARY KEY (user_id, path_prefix)
);

CREATE TABLE IF NOT EXISTS tokens (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	label TEXT NOT NULL DEFAULT '',
	token_type TEXT NOT NULL CHECK (token_type IN ('device', 'agent', 'api')),
	actor_type TEXT NOT NULL CHECK (actor_type IN ('person', 'agent')),
	actor_name TEXT NOT NULL,
	device_name TEXT NOT NULL DEFAULT '',
	token_hash TEXT NOT NULL UNIQUE,
	expires_at TEXT,
	revoked_at TEXT,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_tokens_user_id ON tokens(user_id);

CREATE TABLE IF NOT EXISTS token_folder_grants (
	token_id TEXT NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
	path_prefix TEXT NOT NULL,
	mode TEXT NOT NULL CHECK (mode IN ('read', 'write')),
	PRIMARY KEY (token_id, path_prefix)
);

CREATE TABLE IF NOT EXISTS device_sync_folders (
	token_id TEXT NOT NULL REFERENCES tokens(id) ON DELETE CASCADE,
	path_prefix TEXT NOT NULL,
	PRIMARY KEY (token_id, path_prefix)
);

CREATE TABLE IF NOT EXISTS connect_codes (
	id TEXT PRIMARY KEY,
	code_hash TEXT NOT NULL UNIQUE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	device_name TEXT NOT NULL,
	grants_json TEXT NOT NULL DEFAULT '[]',
	expires_at TEXT NOT NULL,
	used_at TEXT,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_connect_codes_expires_at ON connect_codes(expires_at);

CREATE TABLE IF NOT EXISTS audit_log (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	event_type TEXT NOT NULL,
	actor_user_id TEXT NOT NULL DEFAULT '',
	actor_type TEXT NOT NULL DEFAULT '',
	actor_name TEXT NOT NULL DEFAULT '',
	target_type TEXT NOT NULL DEFAULT '',
	target_id TEXT NOT NULL DEFAULT '',
	ip_address TEXT NOT NULL DEFAULT '',
	details_json TEXT NOT NULL DEFAULT '{}',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_log_created_at ON audit_log(created_at DESC, id DESC);
`,
	},
	{
		version: 2,
		name:    "blobs_files_uploads_changes",
		sql: `
CREATE TABLE IF NOT EXISTS entries (
	id TEXT PRIMARY KEY,
	parent_id TEXT REFERENCES entries(id) ON DELETE SET NULL,
	path_nfc TEXT NOT NULL,
	path_ci TEXT NOT NULL,
	is_dir INTEGER NOT NULL DEFAULT 0 CHECK (is_dir IN (0, 1)),
	current_revision_id TEXT,
	deleted_at TEXT,
	executable INTEGER NOT NULL DEFAULT 0 CHECK (executable IN (0, 1)),
	is_conflict INTEGER NOT NULL DEFAULT 0 CHECK (is_conflict IN (0, 1)),
	conflict_resolved_at TEXT,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_entries_live_path_ci ON entries(path_ci) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_entries_parent_id ON entries(parent_id) WHERE deleted_at IS NULL;

CREATE TABLE IF NOT EXISTS revisions (
	id TEXT PRIMARY KEY,
	entry_id TEXT NOT NULL REFERENCES entries(id) ON DELETE CASCADE,
	rev_num INTEGER NOT NULL,
	parent_rev_id TEXT,
	merge_parent_rev_id TEXT,
	size_bytes INTEGER NOT NULL DEFAULT 0,
	sha256 TEXT NOT NULL,
	mime_type TEXT NOT NULL DEFAULT 'application/octet-stream',
	author_type TEXT NOT NULL,
	author_name TEXT NOT NULL,
	device_name TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	UNIQUE(entry_id, rev_num)
);
CREATE INDEX IF NOT EXISTS idx_revisions_entry_id ON revisions(entry_id, rev_num DESC);

CREATE TABLE IF NOT EXISTS chunks (
	chunk_hash TEXT PRIMARY KEY,
	size_bytes INTEGER NOT NULL,
	created_at TEXT NOT NULL,
	gc_marked_at TEXT
);

CREATE TABLE IF NOT EXISTS revision_chunks (
	revision_id TEXT NOT NULL REFERENCES revisions(id) ON DELETE CASCADE,
	chunk_index INTEGER NOT NULL,
	chunk_hash TEXT NOT NULL REFERENCES chunks(chunk_hash),
	chunk_size INTEGER NOT NULL,
	PRIMARY KEY (revision_id, chunk_index)
);
CREATE INDEX IF NOT EXISTS idx_revision_chunks_hash ON revision_chunks(chunk_hash);

CREATE TABLE IF NOT EXISTS upload_sessions (
	id TEXT PRIMARY KEY,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	token_id TEXT NOT NULL DEFAULT '',
	entry_id TEXT NOT NULL DEFAULT '',
	target_path TEXT NOT NULL,
	total_size INTEGER NOT NULL,
	client_mode TEXT NOT NULL CHECK (client_mode IN ('api', 'sync', 'mount')),
	expected_revision INTEGER,
	create_only INTEGER NOT NULL DEFAULT 0 CHECK (create_only IN (0, 1)),
	force_conflict_copy INTEGER NOT NULL DEFAULT 0 CHECK (force_conflict_copy IN (0, 1)),
	executable INTEGER,
	idempotency_key TEXT NOT NULL DEFAULT '',
	chunk_hashes_json TEXT NOT NULL DEFAULT '[]',
	uploaded_chunks_json TEXT NOT NULL DEFAULT '{}',
	expires_at TEXT NOT NULL,
	committed_rev_id TEXT NOT NULL DEFAULT '',
	committed_entry_id TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_upload_sessions_expires_at ON upload_sessions(expires_at);
CREATE INDEX IF NOT EXISTS idx_upload_sessions_idempotency ON upload_sessions(user_id, idempotency_key) WHERE idempotency_key != '';

CREATE TABLE IF NOT EXISTS changes (
	change_id INTEGER PRIMARY KEY AUTOINCREMENT,
	entry_id TEXT NOT NULL,
	event_type TEXT NOT NULL,
	path_nfc TEXT NOT NULL,
	rev_num INTEGER NOT NULL DEFAULT 0,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_changes_created_at ON changes(created_at);
`,
	},
	{
		version: 3,
		name:    "fts5_search_and_gc_state",
		sql: `
CREATE VIRTUAL TABLE IF NOT EXISTS entries_fts USING fts5(
	entry_id UNINDEXED,
	path_nfc,
	content,
	tokenize = 'trigram'
);

CREATE TABLE IF NOT EXISTS gc_state (
	id INTEGER PRIMARY KEY CHECK (id = 1),
	changes_pruned_through_id INTEGER NOT NULL DEFAULT 0
);
INSERT OR IGNORE INTO gc_state (id, changes_pruned_through_id) VALUES (1, 0);

CREATE INDEX IF NOT EXISTS idx_entries_deleted_at ON entries(deleted_at) WHERE deleted_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_entries_is_conflict ON entries(is_conflict, path_ci) WHERE deleted_at IS NULL AND is_conflict = 1;
`,
	},
	{
		version: 4,
		name:    "fts_rowid_map",
		sql: `
CREATE TABLE IF NOT EXISTS fts_rowid_map (
	entry_id TEXT PRIMARY KEY,
	fts_rowid INTEGER NOT NULL
);
INSERT OR REPLACE INTO fts_rowid_map (entry_id, fts_rowid)
SELECT entry_id, rowid FROM entries_fts;
`,
	},
	{
		version: 5,
		name:    "plug_and_play_onboarding_sharing",
		sql: `
ALTER TABLE sessions ADD COLUMN label TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN last_seen_at TEXT NOT NULL DEFAULT '';

CREATE TABLE IF NOT EXISTS login_links (
	id TEXT PRIMARY KEY,
	code_hash TEXT NOT NULL UNIQUE,
	user_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	purpose TEXT NOT NULL DEFAULT 'open' CHECK (purpose IN ('open', 'phone')),
	label TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL,
	used_at TEXT,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_login_links_expires_at ON login_links(expires_at);

CREATE TABLE IF NOT EXISTS join_invites (
	id TEXT PRIMARY KEY,
	code_hash TEXT NOT NULL UNIQUE,
	name TEXT NOT NULL,
	grants_json TEXT NOT NULL DEFAULT '[]',
	status TEXT NOT NULL DEFAULT 'pending_claim' CHECK (status IN ('pending_claim', 'pending_approval', 'approved', 'rejected')),
	device_name TEXT NOT NULL DEFAULT '',
	device_os TEXT NOT NULL DEFAULT '',
	claim_secret_hash TEXT NOT NULL DEFAULT '',
	issued_token_id TEXT NOT NULL DEFAULT '',
	expires_at TEXT NOT NULL,
	claimed_at TEXT,
	decided_at TEXT,
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_join_invites_status ON join_invites(status, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_join_invites_claim_secret ON join_invites(claim_secret_hash) WHERE claim_secret_hash != '';
`,
	},
	{
		version: 6,
		name:    "scoped_device_web_sessions",
		sql: `
ALTER TABLE login_links ADD COLUMN token_id TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN token_id TEXT NOT NULL DEFAULT '';
`,
	},
}

// LatestSchemaVersion returns the highest built-in schema migration version.
func LatestSchemaVersion() int {
	maxVer := 0
	for _, m := range schemaMigrations {
		if m.version > maxVer {
			maxVer = m.version
		}
	}
	return maxVer
}
