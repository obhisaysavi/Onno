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
