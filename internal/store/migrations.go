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
}
