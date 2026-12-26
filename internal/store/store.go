package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite" // Pure-Go SQLite driver.
)

// Store manages the SQLite WAL database with separate single-writer and concurrent reader pools.
type Store struct {
	dbPath string
	writer *sql.DB
	reader *sql.DB
	now    func() time.Time
}

// Open initializes the SQLite database at dbPath, creates a timestamped pre-migration backup
// whenever schema migrations are pending on an existing database, applies migrations, and
// ensures hub_meta is initialized.
func Open(ctx context.Context, dbPath string) (*Store, error) {
	return openWithMigrations(ctx, dbPath, schemaMigrations, time.Now)
}

func openWithMigrations(ctx context.Context, dbPath string, migrations []migration, nowFn func() time.Time) (*Store, error) {
	if dbPath == "" {
		return nil, fmt.Errorf("store: dbPath is required")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("store: create parent dir: %w", err)
	}

	preExisting := false
	if info, err := os.Stat(dbPath); err == nil && info.Size() > 0 {
		preExisting = true
	}

	dsn := sqliteDSN(dbPath)
	writer, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("store: open writer: %w", err)
	}
	writer.SetMaxOpenConns(1)
	writer.SetMaxIdleConns(1)
	writer.SetConnMaxLifetime(0)

	if err := configurePragmas(ctx, writer); err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("store: writer pragmas: %w", err)
	}

	s := &Store{
		dbPath: dbPath,
		writer: writer,
		now:    nowFn,
	}

	if err := s.migrate(ctx, preExisting, migrations); err != nil {
		_ = writer.Close()
		return nil, err
	}

	reader, err := sql.Open("sqlite", dsn)
	if err != nil {
		_ = writer.Close()
		return nil, fmt.Errorf("store: open reader: %w", err)
	}
	reader.SetMaxOpenConns(8)
	reader.SetMaxIdleConns(4)
	reader.SetConnMaxLifetime(0)

	if err := configurePragmas(ctx, reader); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return nil, fmt.Errorf("store: reader pragmas: %w", err)
	}
	s.reader = reader

	return s, nil
}

func sqliteDSN(dbPath string) string {
	return fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)", filepath.ToSlash(dbPath))
}

func configurePragmas(ctx context.Context, db *sql.DB) error {
	pragmas := []string{
		"PRAGMA journal_mode = WAL;",
		"PRAGMA foreign_keys = ON;",
		"PRAGMA busy_timeout = 5000;",
		"PRAGMA synchronous = NORMAL;",
	}
	for _, p := range pragmas {
		if _, err := db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

// Close closes both reader and writer SQLite connection pools.
func (s *Store) Close() error {
	var firstErr error
	if s.reader != nil {
		if err := s.reader.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if s.writer != nil {
		if err := s.writer.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Writer returns the dedicated single-writer connection pool.
func (s *Store) Writer() *sql.DB { return s.writer }

// Reader returns the concurrent reader connection pool.
func (s *Store) Reader() *sql.DB { return s.reader }

// DBPath returns the filesystem path of the SQLite database file.
func (s *Store) DBPath() string { return s.dbPath }

// SetClock overrides the internal clock function (primarily for deterministic testing).
func (s *Store) SetClock(nowFn func() time.Time) {
	if nowFn != nil {
		s.now = nowFn
	}
}

// BackupSnapshot creates a consistent, self-contained SQLite snapshot at destPath using VACUUM INTO.
func (s *Store) BackupSnapshot(ctx context.Context, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o700); err != nil {
		return fmt.Errorf("store: mkdir backup dest: %w", err)
	}
	if err := os.Remove(destPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("store: remove existing snapshot target: %w", err)
	}
	if _, err := s.writer.ExecContext(ctx, `VACUUM INTO ?`, destPath); err != nil {
		return fmt.Errorf("store: vacuum into snapshot: %w", err)
	}
	return nil
}

// RotateInstanceID generates and persists a brand-new hub instance_id (used by onno restore).
func (s *Store) RotateInstanceID(ctx context.Context) (string, error) {
	newID := uuid.NewString()
	nowStr := s.now().UTC().Format(time.RFC3339Nano)
	if _, err := s.writer.ExecContext(ctx,
		`UPDATE hub_meta SET instance_id = ?, updated_at = ? WHERE id = 1`,
		newID, nowStr); err != nil {
		return "", fmt.Errorf("store: rotate instance_id: %w", err)
	}
	return newID, nil
}

func (s *Store) currentSchemaVersion(ctx context.Context) (int, bool, error) {
	var tableName string
	err := s.writer.QueryRowContext(ctx,
		`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'hub_meta'`).Scan(&tableName)
	if err == sql.ErrNoRows {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: check hub_meta table: %w", err)
	}
	var ver int
	err = s.writer.QueryRowContext(ctx, `SELECT schema_version FROM hub_meta WHERE id = 1`).Scan(&ver)
	if err == sql.ErrNoRows {
		return 0, true, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("store: read schema_version: %w", err)
	}
	return ver, true, nil
}

func (s *Store) migrate(ctx context.Context, preExisting bool, migrations []migration) error {
	currentVer, hasMetaTable, err := s.currentSchemaVersion(ctx)
	if err != nil {
		return err
	}

	targetVer := 0
	for _, m := range migrations {
		if m.version > targetVer {
			targetVer = m.version
		}
	}

	if currentVer < targetVer && preExisting {
		// Checkpoint WAL so the backup file is self-contained before migrating.
		_, _ = s.writer.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE);")
		if _, err := s.backupDatabaseFile(currentVer); err != nil {
			return fmt.Errorf("store: pre-migration backup: %w", err)
		}
	}

	for _, m := range migrations {
		if m.version <= currentVer {
			continue
		}
		tx, err := s.writer.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("store: begin migration v%d: %w", m.version, err)
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("store: apply migration v%d (%s): %w", m.version, m.name, err)
		}
		nowStr := s.now().UTC().Format(time.RFC3339Nano)
		if !hasMetaTable && m.version == 1 {
			defaultSettings, err := json.Marshal(DefaultHubSettings())
			if err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("store: marshal default settings: %w", err)
			}
			_, err = tx.ExecContext(ctx, `
				INSERT INTO hub_meta (id, instance_id, schema_version, settings_json, created_at, updated_at)
				VALUES (1, ?, ?, ?, ?, ?)
				ON CONFLICT(id) DO UPDATE SET schema_version = excluded.schema_version, updated_at = excluded.updated_at`,
				uuid.NewString(), m.version, string(defaultSettings), nowStr, nowStr)
			if err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("store: init hub_meta: %w", err)
			}
			hasMetaTable = true
		} else {
			_, err = tx.ExecContext(ctx,
				`UPDATE hub_meta SET schema_version = ?, updated_at = ? WHERE id = 1`,
				m.version, nowStr)
			if err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("store: bump schema_version to v%d: %w", m.version, err)
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("store: commit migration v%d: %w", m.version, err)
		}
		currentVer = m.version
	}

	// Ensure hub_meta row exists even if an existing DB had an empty hub_meta table.
	if hasMetaTable {
		var count int
		if err := s.writer.QueryRowContext(ctx, `SELECT COUNT(*) FROM hub_meta WHERE id = 1`).Scan(&count); err != nil {
			return fmt.Errorf("store: check hub_meta row: %w", err)
		}
		if count == 0 {
			defaultSettings, err := json.Marshal(DefaultHubSettings())
			if err != nil {
				return fmt.Errorf("store: marshal default settings: %w", err)
			}
			nowStr := s.now().UTC().Format(time.RFC3339Nano)
			_, err = s.writer.ExecContext(ctx, `
				INSERT INTO hub_meta (id, instance_id, schema_version, settings_json, created_at, updated_at)
				VALUES (1, ?, ?, ?, ?, ?)`,
				uuid.NewString(), targetVer, string(defaultSettings), nowStr, nowStr)
			if err != nil {
				return fmt.Errorf("store: seed hub_meta: %w", err)
			}
		}
	}

	return nil
}

func (s *Store) backupDatabaseFile(fromVersion int) (string, error) {
	ts := s.now().UTC().Format("20060102T150405Z")
	backupPath := fmt.Sprintf("%s.pre-migrate-v%d-%s.bak", s.dbPath, fromVersion, ts)

	src, err := os.Open(s.dbPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = src.Close() }()

	dst, err := os.OpenFile(backupPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600) //nolint:gosec // backupPath is derived from hub dbPath.
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return "", err
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return "", err
	}
	if err := dst.Close(); err != nil {
		return "", err
	}
	return backupPath, nil
}
