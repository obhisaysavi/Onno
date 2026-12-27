package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestStoreWALPragmasAndHubMeta(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "onno.db")

	st, err := Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	var journalMode string
	if err := st.Reader().QueryRowContext(ctx, "PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}

	var fk int
	if err := st.Writer().QueryRowContext(ctx, "PRAGMA foreign_keys;").Scan(&fk); err != nil {
		t.Fatalf("query foreign_keys: %v", err)
	}
	if fk != 1 {
		t.Fatalf("expected foreign_keys=1, got %d", fk)
	}

	var busyTimeout int
	if err := st.Writer().QueryRowContext(ctx, "PRAGMA busy_timeout;").Scan(&busyTimeout); err != nil {
		t.Fatalf("query busy_timeout: %v", err)
	}
	if busyTimeout != 5000 {
		t.Fatalf("expected busy_timeout=5000, got %d", busyTimeout)
	}

	if stats := st.Writer().Stats(); stats.MaxOpenConnections != 1 {
		t.Fatalf("expected writer MaxOpenConnections=1, got %d", stats.MaxOpenConnections)
	}

	meta, err := st.GetHubMeta(ctx)
	if err != nil {
		t.Fatalf("GetHubMeta failed: %v", err)
	}
	if meta.InstanceID == "" {
		t.Fatalf("expected non-empty instance_id")
	}
	if meta.SchemaVersion != LatestSchemaVersion() {
		t.Fatalf("expected schema_version=%d, got %d", LatestSchemaVersion(), meta.SchemaVersion)
	}
	if meta.Settings.RetentionDays != 90 || meta.Settings.AgentReadsPerMin != 600 || meta.Settings.AgentWritesPerMin != 120 {
		t.Fatalf("unexpected default settings: %+v", meta.Settings)
	}
}

func TestStorePreMigrationBackup(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "onno.db")

	// Open with v1 schema first.
	st1, err := openWithMigrations(ctx, dbPath, schemaMigrations, time.Now)
	if err != nil {
		t.Fatalf("initial open: %v", err)
	}
	meta1, err := st1.GetHubMeta(ctx)
	if err != nil {
		t.Fatalf("GetHubMeta: %v", err)
	}
	_ = st1.Close()

	// Re-open with a synthetic next migration to verify automatic timestamped pre-migration backup.
	nextVer := LatestSchemaVersion() + 1
	migsNext := append([]migration{}, schemaMigrations...)
	migsNext = append(migsNext, migration{
		version: nextVer,
		name:    "test_next_column",
		sql:     `CREATE TABLE IF NOT EXISTS test_next_marker (id INTEGER PRIMARY KEY);`,
	})

	fixedNow := func() time.Time { return time.Date(2026, 6, 1, 12, 30, 0, 0, time.UTC) }
	st2, err := openWithMigrations(ctx, dbPath, migsNext, fixedNow)
	if err != nil {
		t.Fatalf("next open: %v", err)
	}
	defer func() { _ = st2.Close() }()

	meta2, err := st2.GetHubMeta(ctx)
	if err != nil {
		t.Fatalf("GetHubMeta next: %v", err)
	}
	if meta2.SchemaVersion != nextVer {
		t.Fatalf("expected schema_version=%d, got %d", nextVer, meta2.SchemaVersion)
	}
	if meta2.InstanceID != meta1.InstanceID {
		t.Fatalf("expected instance_id preserved across migration")
	}

	expectedBackup := filepath.Join(dir, fmt.Sprintf("onno.db.pre-migrate-v%d-20260601T123000Z.bak", LatestSchemaVersion()))
	info, err := os.Stat(expectedBackup)
	if err != nil {
		t.Fatalf("expected pre-migration backup %q to exist: %v", expectedBackup, err)
	}
	if info.Size() == 0 {
		t.Fatalf("expected non-empty pre-migration backup file")
	}
}

func TestStoreAuditPagination(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "onno.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	for i := 0; i < 5; i++ {
		if err := st.AppendAudit(ctx, AuditEntry{
			EventType: "test_event",
			ActorName: "admin",
		}); err != nil {
			t.Fatalf("AppendAudit %d: %v", i, err)
		}
	}

	page1, next1, err := st.ListAudit(ctx, 0, 2)
	if err != nil {
		t.Fatalf("ListAudit page1: %v", err)
	}
	if len(page1) != 2 || next1 == 0 {
		t.Fatalf("expected 2 entries and non-zero cursor, got len=%d next=%d", len(page1), next1)
	}

	page2, next2, err := st.ListAudit(ctx, next1, 2)
	if err != nil {
		t.Fatalf("ListAudit page2: %v", err)
	}
	if len(page2) != 2 || next2 == 0 {
		t.Fatalf("expected 2 entries and non-zero cursor, got len=%d next=%d", len(page2), next2)
	}

	page3, next3, err := st.ListAudit(ctx, next2, 2)
	if err != nil {
		t.Fatalf("ListAudit page3: %v", err)
	}
	if len(page3) != 1 || next3 != 0 {
		t.Fatalf("expected 1 entry and zero cursor, got len=%d next=%d", len(page3), next3)
	}
}

func TestFTSRowIDMapBulkDeleteNoCorruption(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "onno.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	// Seed a directory with two child files and index them in FTS5.
	dirEntry, _, err := st.CreateFolder(ctx, "/folder", "/folder")
	if err != nil {
		t.Fatalf("CreateFolder /folder: %v", err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	insertFile := func(id, parentID, pathNFC, content string) {
		t.Helper()
		revID := "rev-" + id
		if _, err := st.Writer().ExecContext(ctx,
			`INSERT INTO entries (id, parent_id, path_nfc, path_ci, is_dir, current_revision_id, created_at, updated_at)
			 VALUES (?, ?, ?, ?, 0, ?, ?, ?)`,
			id, parentID, pathNFC, strings.ToLower(pathNFC), revID, nowStr, nowStr); err != nil {
			t.Fatalf("insert entry %s: %v", pathNFC, err)
		}
		if _, err := st.Writer().ExecContext(ctx,
			`INSERT INTO revisions (id, entry_id, rev_num, size_bytes, sha256, mime_type, author_type, author_name, device_name, created_at)
			 VALUES (?, ?, 1, ?, 'abc', 'text/plain', 'person', 'admin', '', ?)`,
			revID, id, len(content), nowStr); err != nil {
			t.Fatalf("insert rev %s: %v", pathNFC, err)
		}
		if err := st.UpsertFTSContent(ctx, id, content); err != nil {
			t.Fatalf("UpsertFTSContent %s: %v", pathNFC, err)
		}
	}

	insertFile("child-a", dirEntry.ID, "/folder/child-a.txt", "alpha-child-content")
	insertFile("child-b", dirEntry.ID, "/folder/child-b.txt", "beta-child-content")

	// Soft-delete /folder (bulk-deletes children's FTS rows + must clear fts_rowid_map).
	if _, err := st.SoftDeleteEntry(ctx, dirEntry.ID, nil); err != nil {
		t.Fatalf("SoftDeleteEntry /folder: %v", err)
	}

	var staleMapCount int
	if err := st.Reader().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM fts_rowid_map WHERE entry_id IN (?, 'child-a', 'child-b')`,
		dirEntry.ID).Scan(&staleMapCount); err != nil {
		t.Fatalf("count stale fts_rowid_map: %v", err)
	}
	if staleMapCount != 0 {
		t.Fatalf("expected 0 stale fts_rowid_map rows after dir soft-delete, got %d", staleMapCount)
	}

	// Create an unrelated live file (which may reuse the freed FTS5 rowids).
	liveDir, _, err := st.CreateFolder(ctx, "/live", "/live")
	if err != nil {
		t.Fatalf("CreateFolder /live: %v", err)
	}
	insertFile("survivor", liveDir.ID, "/live/survivor.txt", "unique-survivor-token-777")

	// Permanently delete child-a from trash and restore child-b to a new path.
	if err := st.PermanentDeleteTrashEntry(ctx, "child-a"); err != nil {
		t.Fatalf("PermanentDeleteTrashEntry child-a: %v", err)
	}
	if _, err := st.RestoreEntryRevision(ctx, RestoreParams{
		EntryID:       "child-b",
		TargetPathNFC: "/restored/child-b.txt",
		TargetPathCI:  "/restored/child-b.txt",
		AuthorType:    ActorTypePerson,
		AuthorName:    "admin",
	}); err != nil {
		t.Fatalf("RestoreEntryRevision child-b: %v", err)
	}

	// Survivor MUST remain searchable in FTS5!
	hits, _, err := st.SearchEntries(ctx, "unique-survivor-token-777", "", []string{"/"}, 0, 10)
	if err != nil {
		t.Fatalf("SearchEntries survivor: %v", err)
	}
	if len(hits) != 1 || hits[0].Entry.ID != "survivor" {
		t.Fatalf("expected survivor to remain searchable, got %+v", hits)
	}

	// Also verify EmptyTrash and RunRetention leave survivor intact and fts_rowid_map clean.
	if _, err := st.EmptyTrash(ctx); err != nil {
		t.Fatalf("EmptyTrash: %v", err)
	}
	if _, err := st.RunRetention(ctx, 1); err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	hits, _, err = st.SearchEntries(ctx, "unique-survivor-token-777", "", []string{"/"}, 0, 10)
	if err != nil || len(hits) != 1 || hits[0].Entry.ID != "survivor" {
		t.Fatalf("expected survivor searchable after EmptyTrash & RunRetention, got %+v (err=%v)", hits, err)
	}
}

func TestStoreMigrationV3ToV4BackfillsFTSRowIDMap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "onno.db")

	// 1. Open with v3 schema only (schemaMigrations[:3]) and seed a pre-v4 FTS row.
	st3, err := openWithMigrations(ctx, dbPath, schemaMigrations[:3], time.Now)
	if err != nil {
		t.Fatalf("open v3: %v", err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := st3.Writer().ExecContext(ctx,
		`INSERT INTO entries (id, parent_id, path_nfc, path_ci, is_dir, created_at, updated_at)
		 VALUES ('pre-v4-entry', NULL, '/legacy.txt', '/legacy.txt', 0, ?, ?)`,
		nowStr, nowStr); err != nil {
		_ = st3.Close()
		t.Fatalf("insert v3 entry: %v", err)
	}
	if _, err := st3.Writer().ExecContext(ctx,
		`INSERT INTO entries_fts (entry_id, path_nfc, content) VALUES ('pre-v4-entry', '/legacy.txt', 'legacy-needle-xyz')`); err != nil {
		_ = st3.Close()
		t.Fatalf("insert v3 fts: %v", err)
	}
	_ = st3.Close()

	// 2. Re-open with full v4 migrations using deterministic clock.
	fixedNow := func() time.Time { return time.Date(2026, 12, 27, 8, 15, 0, 0, time.UTC) }
	st4, err := openWithMigrations(ctx, dbPath, schemaMigrations, fixedNow)
	if err != nil {
		t.Fatalf("open v4: %v", err)
	}
	defer func() { _ = st4.Close() }()

	// Verify pre-migration backup from v3 exists and is non-empty.
	backupPath := filepath.Join(dir, "onno.db.pre-migrate-v3-20261227T081500Z.bak")
	if info, err := os.Stat(backupPath); err != nil || info.Size() == 0 {
		t.Fatalf("expected non-empty v3 pre-migration backup %q: err=%v", backupPath, err)
	}

	// Verify fts_rowid_map was backfilled accurately.
	var mappedRowID, actualRowID int64
	if err := st4.Reader().QueryRowContext(ctx,
		`SELECT fts_rowid FROM fts_rowid_map WHERE entry_id = 'pre-v4-entry'`).Scan(&mappedRowID); err != nil {
		t.Fatalf("query backfilled fts_rowid_map: %v", err)
	}
	if err := st4.Reader().QueryRowContext(ctx,
		`SELECT rowid FROM entries_fts WHERE entry_id = 'pre-v4-entry'`).Scan(&actualRowID); err != nil {
		t.Fatalf("query actual fts rowid: %v", err)
	}
	if mappedRowID != actualRowID {
		t.Fatalf("fts_rowid_map mismatch: mapped=%d actual=%d", mappedRowID, actualRowID)
	}

	// Verify updating and deleting the backfilled row works cleanly with zero duplicates.
	if err := st4.UpsertFTSContent(ctx, "pre-v4-entry", "updated-needle-999"); err != nil {
		t.Fatalf("UpsertFTSContent on backfilled row: %v", err)
	}
	var rowCount int
	if err := st4.Reader().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM entries_fts WHERE entry_id = 'pre-v4-entry'`).Scan(&rowCount); err != nil {
		t.Fatalf("count fts rows after upsert: %v", err)
	}
	if rowCount != 1 {
		t.Fatalf("expected exactly 1 FTS row after upsert, got %d", rowCount)
	}
}
