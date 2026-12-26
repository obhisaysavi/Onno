package syncengine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // Pure-Go SQLite driver.
)

// SyncedEntry represents a locally tracked file or directory in the client's state DB.
type SyncedEntry struct {
	PathNFC     string
	EntryID     string
	PathCI      string
	Revision    int
	SHA256      string
	Size        int64
	MtimeUnixNS int64
	Executable  bool
	IsDir       bool
	IsConflict  bool
}

// PendingRetry tracks a locked or temporarily failing local file with exponential backoff.
type PendingRetry struct {
	PathNFC       string    `json:"path_nfc"`
	Reason        string    `json:"reason"`
	Attempts      int       `json:"attempts"`
	FirstFailedAt time.Time `json:"first_failed_at"`
	NextRetryAt   time.Time `json:"next_retry_at"`
	Warned        bool      `json:"warned"`
}

// MassDeleteAlert records a paused mass-delete event awaiting explicit user confirmation.
type MassDeleteAlert struct {
	TriggeredAt  time.Time `json:"triggered_at"`
	Reason       string    `json:"reason"`
	PendingPaths []string  `json:"pending_paths"`
}

// StateDB is the client's local SQLite WAL metadata store.
type StateDB struct {
	db *sql.DB
}

// OpenStateDB opens (or creates) the local sync state SQLite database in WAL mode.
func OpenStateDB(dbPath string) (*StateDB, error) {
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("syncengine: create state db dir: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)", filepath.ToSlash(dbPath))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("syncengine: open state db: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	s := &StateDB{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the local state database.
func (s *StateDB) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *StateDB) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS sync_meta (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS synced_entries (
			path_nfc TEXT PRIMARY KEY,
			entry_id TEXT NOT NULL,
			path_ci TEXT NOT NULL,
			revision INTEGER NOT NULL,
			sha256 TEXT NOT NULL,
			size INTEGER NOT NULL,
			mtime_unix_ns INTEGER NOT NULL,
			executable INTEGER NOT NULL DEFAULT 0,
			is_dir INTEGER NOT NULL DEFAULT 0,
			is_conflict INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_synced_entries_entry_id ON synced_entries(entry_id)`,
		`CREATE INDEX IF NOT EXISTS idx_synced_entries_path_ci ON synced_entries(path_ci)`,
		`CREATE TABLE IF NOT EXISTS sync_folders (
			path_prefix TEXT PRIMARY KEY
		)`,
		`CREATE TABLE IF NOT EXISTS pending_retries (
			path_nfc TEXT PRIMARY KEY,
			reason TEXT NOT NULL,
			attempts INTEGER NOT NULL,
			first_failed_at INTEGER NOT NULL,
			next_retry_at INTEGER NOT NULL,
			warned INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS ignored_paths (
			path_nfc TEXT PRIMARY KEY,
			rule TEXT NOT NULL,
			reason TEXT NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("syncengine: migrate state db: %w", err)
		}
	}
	return nil
}

// GetMeta retrieves a string value from sync_meta (returns "", nil if not set).
func (s *StateDB) GetMeta(ctx context.Context, key string) (string, error) {
	var val string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM sync_meta WHERE key = ?`, key).Scan(&val)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return val, err
}

// SetMeta upserts a string value in sync_meta.
func (s *StateDB) SetMeta(ctx context.Context, key, val string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sync_meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, val)
	return err
}

// DeleteMeta removes a key from sync_meta.
func (s *StateDB) DeleteMeta(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sync_meta WHERE key = ?`, key)
	return err
}

// GetCursor returns (hub_instance_id, last_change_id).
func (s *StateDB) GetCursor(ctx context.Context) (string, int64, error) {
	inst, err := s.GetMeta(ctx, "hub_instance_id")
	if err != nil {
		return "", 0, err
	}
	rawID, err := s.GetMeta(ctx, "last_change_id")
	if err != nil {
		return "", 0, err
	}
	if rawID == "" {
		return inst, 0, nil
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil {
		return inst, 0, nil
	}
	return inst, id, nil
}

// SetCursor stores (hub_instance_id, last_change_id).
func (s *StateDB) SetCursor(ctx context.Context, instanceID string, changeID int64) error {
	if err := s.SetMeta(ctx, "hub_instance_id", instanceID); err != nil {
		return err
	}
	return s.SetMeta(ctx, "last_change_id", strconv.FormatInt(changeID, 10))
}

// UpsertEntry inserts or updates a synced entry record.
func (s *StateDB) UpsertEntry(ctx context.Context, e SyncedEntry) error {
	if e.PathCI == "" {
		e.PathCI = strings.ToLower(e.PathNFC)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO synced_entries(path_nfc, entry_id, path_ci, revision, sha256, size, mtime_unix_ns, executable, is_dir, is_conflict)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(path_nfc) DO UPDATE SET
			entry_id = excluded.entry_id,
			path_ci = excluded.path_ci,
			revision = excluded.revision,
			sha256 = excluded.sha256,
			size = excluded.size,
			mtime_unix_ns = excluded.mtime_unix_ns,
			executable = excluded.executable,
			is_dir = excluded.is_dir,
			is_conflict = excluded.is_conflict`,
		e.PathNFC, e.EntryID, e.PathCI, e.Revision, e.SHA256, e.Size, e.MtimeUnixNS,
		boolToInt(e.Executable), boolToInt(e.IsDir), boolToInt(e.IsConflict))
	return err
}

// DeleteEntry removes a synced entry by path_nfc.
func (s *StateDB) DeleteEntry(ctx context.Context, pathNFC string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM synced_entries WHERE path_nfc = ?`, pathNFC)
	return err
}

// DeleteEntriesUnderPrefix removes all synced entries at or under prefix (used when unselecting a folder without deleting on hub).
func (s *StateDB) DeleteEntriesUnderPrefix(ctx context.Context, prefix string) error {
	if prefix == "/" {
		_, err := s.db.ExecContext(ctx, `DELETE FROM synced_entries`)
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM synced_entries WHERE path_nfc = ? OR path_nfc LIKE ?`, prefix, prefix+"/%")
	return err
}

// GetEntry returns the synced entry at pathNFC, or nil if not found.
func (s *StateDB) GetEntry(ctx context.Context, pathNFC string) (*SyncedEntry, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT path_nfc, entry_id, path_ci, revision, sha256, size, mtime_unix_ns, executable, is_dir, is_conflict
		FROM synced_entries WHERE path_nfc = ?`, pathNFC)
	e, err := scanSyncedEntry(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return e, err
}

// GetEntryByID returns the synced entry with the given entry_id, or nil if not found.
func (s *StateDB) GetEntryByID(ctx context.Context, entryID string) (*SyncedEntry, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT path_nfc, entry_id, path_ci, revision, sha256, size, mtime_unix_ns, executable, is_dir, is_conflict
		FROM synced_entries WHERE entry_id = ? LIMIT 1`, entryID)
	e, err := scanSyncedEntry(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return e, err
}

// ListEntries returns all tracked synced entries ordered by path_nfc.
func (s *StateDB) ListEntries(ctx context.Context) ([]SyncedEntry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT path_nfc, entry_id, path_ci, revision, sha256, size, mtime_unix_ns, executable, is_dir, is_conflict
		FROM synced_entries ORDER BY path_nfc ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []SyncedEntry
	for rows.Next() {
		e, err := scanSyncedEntry(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *e)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanSyncedEntry(r rowScanner) (*SyncedEntry, error) {
	var e SyncedEntry
	var execInt, dirInt, confInt int
	if err := r.Scan(&e.PathNFC, &e.EntryID, &e.PathCI, &e.Revision, &e.SHA256, &e.Size, &e.MtimeUnixNS, &execInt, &dirInt, &confInt); err != nil {
		return nil, err
	}
	e.Executable = execInt != 0
	e.IsDir = dirInt != 0
	e.IsConflict = confInt != 0
	return &e, nil
}

// GetSyncFolders returns the locally cached selective sync folder allowlist.
func (s *StateDB) GetSyncFolders(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path_prefix FROM sync_folders ORDER BY path_prefix ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var folders []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		folders = append(folders, p)
	}
	return folders, rows.Err()
}

// SetSyncFolders replaces the locally cached selective sync folder allowlist.
func (s *StateDB) SetSyncFolders(ctx context.Context, folders []string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM sync_folders`); err != nil {
		return err
	}
	for _, f := range folders {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO sync_folders(path_prefix) VALUES(?)`, f); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// UpsertRetry records or updates a pending retry entry.
func (s *StateDB) UpsertRetry(ctx context.Context, r PendingRetry) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO pending_retries(path_nfc, reason, attempts, first_failed_at, next_retry_at, warned)
		VALUES(?, ?, ?, ?, ?, ?)
		ON CONFLICT(path_nfc) DO UPDATE SET
			reason = excluded.reason,
			attempts = excluded.attempts,
			first_failed_at = excluded.first_failed_at,
			next_retry_at = excluded.next_retry_at,
			warned = excluded.warned`,
		r.PathNFC, r.Reason, r.Attempts, r.FirstFailedAt.UTC().UnixNano(), r.NextRetryAt.UTC().UnixNano(), boolToInt(r.Warned))
	return err
}

// DeleteRetry clears a pending retry once the path succeeds.
func (s *StateDB) DeleteRetry(ctx context.Context, pathNFC string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM pending_retries WHERE path_nfc = ?`, pathNFC)
	return err
}

// GetRetry returns the pending retry for pathNFC, or nil if none exists.
func (s *StateDB) GetRetry(ctx context.Context, pathNFC string) (*PendingRetry, error) {
	var r PendingRetry
	var firstNS, nextNS int64
	var warnedInt int
	err := s.db.QueryRowContext(ctx, `
		SELECT path_nfc, reason, attempts, first_failed_at, next_retry_at, warned
		FROM pending_retries WHERE path_nfc = ?`, pathNFC).
		Scan(&r.PathNFC, &r.Reason, &r.Attempts, &firstNS, &nextNS, &warnedInt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.FirstFailedAt = time.Unix(0, firstNS).UTC()
	r.NextRetryAt = time.Unix(0, nextNS).UTC()
	r.Warned = warnedInt != 0
	return &r, nil
}

// ListRetries returns all pending retries ordered by path_nfc.
func (s *StateDB) ListRetries(ctx context.Context) ([]PendingRetry, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT path_nfc, reason, attempts, first_failed_at, next_retry_at, warned
		FROM pending_retries ORDER BY path_nfc ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []PendingRetry
	for rows.Next() {
		var r PendingRetry
		var firstNS, nextNS int64
		var warnedInt int
		if err := rows.Scan(&r.PathNFC, &r.Reason, &r.Attempts, &firstNS, &nextNS, &warnedInt); err != nil {
			return nil, err
		}
		r.FirstFailedAt = time.Unix(0, firstNS).UTC()
		r.NextRetryAt = time.Unix(0, nextNS).UTC()
		r.Warned = warnedInt != 0
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetIgnored replaces the persisted ignored-paths snapshot.
func (s *StateDB) SetIgnored(ctx context.Context, items []IgnoredEntry, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM ignored_paths`); err != nil {
		return err
	}
	ts := now.UTC().UnixNano()
	for _, it := range items {
		if _, err := tx.ExecContext(ctx,
			`INSERT OR REPLACE INTO ignored_paths(path_nfc, rule, reason, updated_at) VALUES(?, ?, ?, ?)`,
			it.Path, it.Rule, it.Reason, ts); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListIgnored returns all persisted ignored/skipped paths ordered by path.
func (s *StateDB) ListIgnored(ctx context.Context) ([]IgnoredEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT path_nfc, rule, reason FROM ignored_paths ORDER BY path_nfc ASC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []IgnoredEntry
	for rows.Next() {
		var it IgnoredEntry
		if err := rows.Scan(&it.Path, &it.Rule, &it.Reason); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// GetMassDeleteAlert returns the active paused mass-delete alert, or nil if none is active.
func (s *StateDB) GetMassDeleteAlert(ctx context.Context) (*MassDeleteAlert, error) {
	raw, err := s.GetMeta(ctx, "mass_delete_alert")
	if err != nil || raw == "" {
		return nil, err
	}
	var alert MassDeleteAlert
	if err := json.Unmarshal([]byte(raw), &alert); err != nil {
		return nil, err
	}
	return &alert, nil
}

// SetMassDeleteAlert persists or clears (when alert == nil) the active mass-delete alert.
func (s *StateDB) SetMassDeleteAlert(ctx context.Context, alert *MassDeleteAlert) error {
	if alert == nil {
		return s.DeleteMeta(ctx, "mass_delete_alert")
	}
	raw, err := json.Marshal(alert)
	if err != nil {
		return err
	}
	return s.SetMeta(ctx, "mass_delete_alert", string(raw))
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
