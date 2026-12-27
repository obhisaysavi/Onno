package syncengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

func TestAdversarialOfflineConflictsAndDeleteVsEdit(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("adv-a", nil)
	engB, cfgB := hub.connectDevice("adv-b", nil)
	ctx := context.Background()

	// 1. Non-overlapping offline edits -> hub auto-merges cleanly & both clients converge,
	//    with both pre-merge revisions preserved in hub history.
	var baseLines []string
	for i := 1; i <= 30; i++ {
		baseLines = append(baseLines, fmt.Sprintf("row-%02d: initial", i))
	}
	baseText := strings.Join(baseLines, "\n") + "\n"
	pA := filepath.Join(cfgA.SyncDir, "shared.txt")
	pB := filepath.Join(cfgB.SyncDir, "shared.txt")

	if err := os.WriteFile(pA, []byte(baseText), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A base: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B base: %v", err)
	}

	editA := append([]string(nil), baseLines...)
	editA[1] = "row-02: updated-by-A"
	editB := append([]string(nil), baseLines...)
	editB[28] = "row-29: updated-by-B"

	if err := os.WriteFile(pA, []byte(strings.Join(editA, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write A non-overlap: %v", err)
	}
	if err := os.WriteFile(pB, []byte(strings.Join(editB, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write B non-overlap: %v", err)
	}

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A non-overlap: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B non-overlap: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A converge non-overlap: %v", err)
	}

	gotA, _ := os.ReadFile(pA)
	gotB, _ := os.ReadFile(pB)
	if !bytes.Equal(gotA, gotB) {
		t.Fatalf("non-overlapping merge did not converge:\nA=%s\nB=%s", gotA, gotB)
	}
	if !strings.Contains(string(gotA), "row-02: updated-by-A") || !strings.Contains(string(gotA), "row-29: updated-by-B") {
		t.Fatalf("non-overlapping merge dropped edits:\n%s", gotA)
	}

	hist, err := hub.server.Drive().GetHistory(ctx, hub.adminPrin, "/shared.txt", "", "", 50, "127.0.0.1")
	if err != nil {
		t.Fatalf("get history: %v", err)
	}
	// Expect at least 4 revisions: rev1=base, rev2=A, rev3=B pre-merge, rev4=merged (or >=3 with both pre-merge stored).
	if len(hist.Revisions) < 3 {
		t.Fatalf("expected both pre-merge revisions preserved in history (>=3 total), got %d", len(hist.Revisions))
	}

	// 2. Overlapping offline edits -> hub keeps canonical head + conflict copy, both clients converge without data loss.
	curLines := strings.Split(strings.TrimSuffix(string(gotA), "\n"), "\n")
	ovA := append([]string(nil), curLines...)
	ovA[14] = "row-15: OVERLAP-A"
	ovB := append([]string(nil), curLines...)
	ovB[14] = "row-15: OVERLAP-B"

	if err := os.WriteFile(pA, []byte(strings.Join(ovA, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write A overlap: %v", err)
	}
	if err := os.WriteFile(pB, []byte(strings.Join(ovB, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write B overlap: %v", err)
	}

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A overlap: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B overlap: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A pull conflict: %v", err)
	}

	canonA, _ := os.ReadFile(pA)
	canonB, _ := os.ReadFile(pB)
	if !bytes.Equal(canonA, canonB) || !strings.Contains(string(canonA), "OVERLAP-A") {
		t.Fatalf("canonical head did not converge to A's edit:\nA=%s\nB=%s", canonA, canonB)
	}
	confA, _ := filepath.Glob(filepath.Join(cfgA.SyncDir, "shared.conflict-*.txt"))
	confB, _ := filepath.Glob(filepath.Join(cfgB.SyncDir, "shared.conflict-*.txt"))
	if len(confA) == 0 || len(confB) == 0 {
		t.Fatalf("expected conflict copy on BOTH clients; A=%v B=%v", confA, confB)
	}
	cbA, _ := os.ReadFile(confA[0])
	cbB, _ := os.ReadFile(confB[0])
	if !bytes.Equal(cbA, cbB) || !strings.Contains(string(cbA), "OVERLAP-B") {
		t.Fatalf("conflict copy did not preserve B's edit on both clients")
	}

	// 3a. Offline Delete vs. Edit (Edit syncs first, Delete syncs second -> Edit wins!)
	dve1A := filepath.Join(cfgA.SyncDir, "dve-edit-first.txt")
	dve1B := filepath.Join(cfgB.SyncDir, "dve-edit-first.txt")
	if err := os.WriteFile(dve1A, []byte("v1"), 0o644); err != nil {
		t.Fatalf("write dve1: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A dve1: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B dve1: %v", err)
	}
	// A edits offline, B deletes offline.
	if err := os.WriteFile(dve1A, []byte("v2-edit-wins"), 0o644); err != nil {
		t.Fatalf("edit dve1A: %v", err)
	}
	if err := os.Remove(dve1B); err != nil {
		t.Fatalf("delete dve1B: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A dve1 edit: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B dve1 delete: %v", err)
	}
	if got, err := os.ReadFile(dve1B); err != nil || string(got) != "v2-edit-wins" {
		t.Fatalf("Delete vs Edit (edit first): expected edit to win on B, got %q err=%v", got, err)
	}

	// 3b. Offline Delete vs. Edit (Delete syncs first, Edit syncs second -> Edit MUST win!)
	dve2A := filepath.Join(cfgA.SyncDir, "dve-delete-first.txt")
	dve2B := filepath.Join(cfgB.SyncDir, "dve-delete-first.txt")
	if err := os.WriteFile(dve2A, []byte("v1"), 0o644); err != nil {
		t.Fatalf("write dve2: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A dve2: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B dve2: %v", err)
	}
	// A deletes offline, B edits offline. A syncs FIRST!
	if err := os.Remove(dve2A); err != nil {
		t.Fatalf("delete dve2A: %v", err)
	}
	if err := os.WriteFile(dve2B, []byte("v2-resurrected-edit"), 0o644); err != nil {
		t.Fatalf("edit dve2B: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A dve2 delete: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B dve2 edit after remote delete: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A pull resurrected edit: %v", err)
	}
	if got, err := os.ReadFile(dve2A); err != nil || string(got) != "v2-resurrected-edit" {
		t.Fatalf("Delete vs Edit (delete first): expected edit to win and resurrect on A, got %q err=%v", got, err)
	}
	if got, err := os.ReadFile(dve2B); err != nil || string(got) != "v2-resurrected-edit" {
		t.Fatalf("Delete vs Edit (delete first): expected edit preserved on B, got %q err=%v", got, err)
	}

	// 4. Offline Rename vs. Edit -> Edit applied at renamed path, no phantom delete of renamed file!
	rveA := filepath.Join(cfgA.SyncDir, "rve-orig.txt")
	rveB := filepath.Join(cfgB.SyncDir, "rve-orig.txt")
	if err := os.WriteFile(rveA, []byte("rve-v1"), 0o644); err != nil {
		t.Fatalf("write rve: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A rve: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B rve: %v", err)
	}
	// Hub/A renames /rve-orig.txt -> /rve-moved.txt while B edits /rve-orig.txt offline.
	metaOrig, err := engA.Client().GetMeta(ctx, "/rve-orig.txt", "")
	if err != nil {
		t.Fatalf("get rve meta: %v", err)
	}
	if _, err := engA.Client().Move(ctx, drive.MoveRequest{
		EntryID:    metaOrig.EntryID,
		SourcePath: "/rve-orig.txt",
		DestPath:   "/rve-moved.txt",
	}); err != nil {
		t.Fatalf("move rve: %v", err)
	}
	if err := os.WriteFile(rveB, []byte("rve-v2-edited-offline"), 0o644); err != nil {
		t.Fatalf("edit rveB: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B rename-vs-edit: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A after rename-vs-edit: %v", err)
	}
	// Verify /rve-moved.txt still exists on hub with B's edit, SAME entry_id, and was NOT deleted & recreated by stale state DB entry!
	metaMoved, err := engA.Client().GetMeta(ctx, "/rve-moved.txt", "")
	if err != nil {
		t.Fatalf("Rename vs Edit: /rve-moved.txt missing on hub: %v", err)
	}
	if metaMoved.EntryID != metaOrig.EntryID {
		t.Fatalf("Rename vs Edit BUG: stale stateDB entry deleted renamed file and recreated new entry_id! orig=%s after=%s rev=%d", metaOrig.EntryID, metaMoved.EntryID, metaMoved.Revision)
	}
	// Verify NO spurious DELETE event was sent to the hub for this entry_id (stale stateDB path bug in engine.go:834-836).
	changesAfter, err := engA.Client().GetChanges(ctx, 0, "", 200)
	if err != nil {
		t.Fatalf("get changes: %v", err)
	}
	for _, ch := range changesAfter.Changes {
		if ch.EntryID == metaOrig.EntryID && (ch.EventType == "deleted" || ch.EventType == "delete") {
			t.Fatalf("Rename vs Edit BUG: client emitted spurious DELETE event (change_id=%d) for renamed entry %s because old path was not removed from stateDB before overwriting prev.PathNFC", ch.ChangeID, metaOrig.EntryID)
		}
	}
	gotMovedA, err := os.ReadFile(filepath.Join(cfgA.SyncDir, "rve-moved.txt"))
	if err != nil || string(gotMovedA) != "rve-v2-edited-offline" {
		t.Fatalf("Rename vs Edit: expected /rve-moved.txt to hold edited content on A, got %q err=%v", gotMovedA, err)
	}
	gotMovedB, err := os.ReadFile(filepath.Join(cfgB.SyncDir, "rve-moved.txt"))
	if err != nil || string(gotMovedB) != "rve-v2-edited-offline" {
		t.Fatalf("Rename vs Edit: expected /rve-moved.txt to hold edited content on B, got %q err=%v", gotMovedB, err)
	}
}

func TestAdversarialMassDeleteGuardEdgeCases(t *testing.T) {
	hub := newTestHub(t, false)
	eng, cfg := hub.connectDevice("adv-guard", nil)
	ctx := context.Background()

	// Non-trigger: 1 of 3 files in a folder MUST NOT trigger.
	for i := 1; i <= 3; i++ {
		p := filepath.Join(cfg.SyncDir, "three", fmt.Sprintf("f%d.txt", i))
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		_ = os.WriteFile(p, []byte("data"), 0o644)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync three: %v", err)
	}
	_ = os.Remove(filepath.Join(cfg.SyncDir, "three", "f1.txt"))
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync 1-of-3: %v", err)
	}
	if st := eng.Status(ctx); st.MassDeleteAlert != nil || st.State == StatePausedMassDelete {
		t.Fatalf("1-of-3 delete must NOT trigger mass-delete guard: %+v", st)
	}
	if _, err := eng.Client().GetMeta(ctx, "/three/f1.txt", ""); err == nil {
		t.Fatalf("expected /three/f1.txt deleted on hub")
	}

	// Trigger 4: 2 of 2 remaining files in /three -> MUST pause, Abort restores both!
	_ = os.Remove(filepath.Join(cfg.SyncDir, "three", "f2.txt"))
	_ = os.Remove(filepath.Join(cfg.SyncDir, "three", "f3.txt"))
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync 2-of-2: %v", err)
	}
	if st := eng.Status(ctx); st.State != StatePausedMassDelete || st.MassDeleteAlert == nil {
		t.Fatalf("expected Trigger 4 (2 of 2) pause, got %+v", st)
	}
	if _, err := eng.Client().GetMeta(ctx, "/three/f2.txt", ""); err != nil {
		t.Fatalf("Trigger 4 did not pause delete of /three/f2.txt: %v", err)
	}
	if err := eng.ResolveMassDelete(ctx, false); err != nil {
		t.Fatalf("abort Trigger 4: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.SyncDir, "three", "f2.txt")); err != nil {
		t.Fatalf("expected /three/f2.txt restored on abort: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.SyncDir, "three", "f3.txt")); err != nil {
		t.Fatalf("expected /three/f3.txt restored on abort: %v", err)
	}

	// Trigger 2: 10 of 30 files (33.3% > 25%) -> MUST pause; Resume propagates deletes!
	for i := 1; i <= 30; i++ {
		p := filepath.Join(cfg.SyncDir, "thirty", fmt.Sprintf("t%02d.txt", i))
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		_ = os.WriteFile(p, []byte("thirty"), 0o644)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync thirty: %v", err)
	}
	for i := 1; i <= 10; i++ {
		_ = os.Remove(filepath.Join(cfg.SyncDir, "thirty", fmt.Sprintf("t%02d.txt", i)))
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync 10-of-30: %v", err)
	}
	if st := eng.Status(ctx); st.State != StatePausedMassDelete || st.MassDeleteAlert == nil {
		t.Fatalf("expected Trigger 2 (10 of 30 = 33%%) pause, got %+v", st)
	}
	// Hub must still have t01.txt before Resume.
	if _, err := eng.Client().GetMeta(ctx, "/thirty/t01.txt", ""); err != nil {
		t.Fatalf("Trigger 2 did not pause delete of /thirty/t01.txt: %v", err)
	}
	// Resume propagates the 10 deletes and leaves t11..t30 intact.
	if err := eng.ResolveMassDelete(ctx, true); err != nil {
		t.Fatalf("resume Trigger 2: %v", err)
	}
	if _, err := eng.Client().GetMeta(ctx, "/thirty/t01.txt", ""); err == nil {
		t.Fatalf("expected /thirty/t01.txt deleted after Resume")
	}
	if _, err := eng.Client().GetMeta(ctx, "/thirty/t30.txt", ""); err != nil {
		t.Fatalf("expected /thirty/t30.txt preserved after Resume: %v", err)
	}

	// Trigger 1 (end-to-end): 51 files deleted out of 210 files (24.3% <= 25%) -> MUST pause!
	for i := 1; i <= 210; i++ {
		p := filepath.Join(cfg.SyncDir, "bulk", fmt.Sprintf("b%03d.txt", i))
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		_ = os.WriteFile(p, []byte("b"), 0o644)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync 210 bulk files: %v", err)
	}
	for i := 1; i <= 51; i++ {
		_ = os.Remove(filepath.Join(cfg.SyncDir, "bulk", fmt.Sprintf("b%03d.txt", i)))
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync 51-file delete: %v", err)
	}
	if st := eng.Status(ctx); st.State != StatePausedMassDelete || st.MassDeleteAlert == nil {
		t.Fatalf("expected Trigger 1 (51 deletes) pause, got %+v", st)
	}
	if _, err := eng.Client().GetMeta(ctx, "/bulk/b001.txt", ""); err != nil {
		t.Fatalf("Trigger 1 failed to pause /bulk/b001.txt: %v", err)
	}
	// Abort restores all 51 files locally and does not delete on hub.
	if err := eng.ResolveMassDelete(ctx, false); err != nil {
		t.Fatalf("abort Trigger 1: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.SyncDir, "bulk", "b001.txt")); err != nil {
		t.Fatalf("expected /bulk/b001.txt restored on abort: %v", err)
	}

	// Trigger 3: Missing sync root -> MUST pause; Abort recreates root and restores files!
	if err := os.RemoveAll(cfg.SyncDir); err != nil {
		t.Fatalf("remove sync root: %v", err)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync missing root: %v", err)
	}
	if st := eng.Status(ctx); st.State != StatePausedMassDelete || st.MassDeleteAlert == nil {
		t.Fatalf("expected Trigger 3 (missing root) pause, got %+v", st)
	}
	if _, err := eng.Client().GetMeta(ctx, "/three/f2.txt", ""); err != nil {
		t.Fatalf("Trigger 3 must preserve hub files: %v", err)
	}
	if err := eng.ResolveMassDelete(ctx, false); err != nil {
		t.Fatalf("abort Trigger 3: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.SyncDir, "three", "f2.txt")); err != nil {
		t.Fatalf("expected /three/f2.txt restored after Trigger 3 abort: %v", err)
	}
}

func TestAdversarialSelectiveSyncZeroPlaceholdersAndRemoteEdits(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("sel-writer", nil)
	engB, cfgB := hub.connectDevice("sel-reader", nil)
	ctx := context.Background()

	// Seed /selected and /unselected via A.
	_ = os.MkdirAll(filepath.Join(cfgA.SyncDir, "selected"), 0o750)
	_ = os.MkdirAll(filepath.Join(cfgA.SyncDir, "unselected"), 0o750)
	_ = os.WriteFile(filepath.Join(cfgA.SyncDir, "selected", "keep.txt"), []byte("keep-v1"), 0o644)
	_ = os.WriteFile(filepath.Join(cfgA.SyncDir, "unselected", "secret.txt"), []byte("secret-v1"), 0o644)
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A seed: %v", err)
	}

	// Allow only /selected on B.
	if _, err := engB.AddSyncFolder(ctx, "/selected"); err != nil {
		t.Fatalf("AddSyncFolder: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B initial: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfgB.SyncDir, "unselected")); !os.IsNotExist(err) {
		t.Fatalf("unselected folder must NOT exist on disk (zero placeholders): err=%v", err)
	}

	// Now A edits /unselected/secret.txt and adds /unselected/sub/new.txt remotely.
	_ = os.WriteFile(filepath.Join(cfgA.SyncDir, "unselected", "secret.txt"), []byte("secret-v2-remote-edit"), 0o644)
	_ = os.MkdirAll(filepath.Join(cfgA.SyncDir, "unselected", "sub"), 0o750)
	_ = os.WriteFile(filepath.Join(cfgA.SyncDir, "unselected", "sub", "new.txt"), []byte("brand-new"), 0o644)
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A remote edit in unselected: %v", err)
	}

	// B syncs delta changes -> /unselected MUST STILL NOT appear on disk!
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B after remote edit in unselected: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfgB.SyncDir, "unselected")); !os.IsNotExist(err) {
		t.Fatalf("unselected folder appeared on disk after remote edit! err=%v", err)
	}

	// Adding /unselected later materializes both files with latest content cleanly.
	if _, err := engB.AddSyncFolder(ctx, "/unselected"); err != nil {
		t.Fatalf("add /unselected: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B after adding /unselected: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(cfgB.SyncDir, "unselected", "secret.txt")); err != nil || string(got) != "secret-v2-remote-edit" {
		t.Fatalf("expected /unselected/secret.txt materialized with v2, got %q err=%v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(cfgB.SyncDir, "unselected", "sub", "new.txt")); err != nil || string(got) != "brand-new" {
		t.Fatalf("expected /unselected/sub/new.txt materialized, got %q err=%v", got, err)
	}
}

func TestAdversarialIgnoreInvalidNamesSymlinksAndTokenSecurity(t *testing.T) {
	hub := newTestHub(t, true)
	ctx := context.Background()

	goodPin, err := httpapi.PublicKeyFingerprintSHA256(hub.httpSrv.Certificate())
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	badPin := strings.Repeat("f", 64)

	_, rawCode, err := hub.auth.CreateConnectCode(ctx, hub.adminPrin, "sec-dev", []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create connect code: %v", err)
	}

	// 1. Mismatched TLS pin MUST be rejected with ErrTLSPinMismatch.
	if _, err := Connect(ctx, ConnectOptions{
		HubURL:    hub.httpSrv.URL,
		Code:      rawCode,
		PinSHA256: badPin,
	}); !errors.Is(err, ErrTLSPinMismatch) {
		t.Fatalf("expected ErrTLSPinMismatch, got %v", err)
	}

	// Connect with valid pin.
	clientDir := t.TempDir()
	syncDir := filepath.Join(clientDir, "sync")
	_ = os.MkdirAll(syncDir, 0o750)
	cfgPath := filepath.Join(clientDir, "client.json")

	cfg, err := Connect(ctx, ConnectOptions{
		HubURL:      hub.httpSrv.URL,
		Code:        rawCode,
		PinSHA256:   goodPin,
		ConfigPath:  cfgPath,
		SyncDir:     syncDir,
		StateDBPath: filepath.Join(clientDir, "state.db"),
	})
	if err != nil {
		t.Fatalf("connect with good pin: %v", err)
	}
	if red := cfg.Redacted(); red.BearerToken != "" {
		t.Fatalf("Config.Redacted() leaked bearer token")
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	eng, err := New(EngineConfig{
		HubURL:      cfg.HubURL,
		BearerToken: cfg.BearerToken,
		TokenID:     cfg.TokenID,
		DeviceName:  cfg.DeviceName,
		PinSHA256:   cfg.PinSHA256,
		SyncDir:     cfg.SyncDir,
		StateDBPath: cfg.StateDBPath,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("new engine: %v", err)
	}
	defer func() { _ = eng.Close() }()

	// 2. Default ignore rules + .onnoignore + plain-language reasons in ListIgnored().
	ignoredFiles := map[string]string{
		".onnoignore":                "*.log\n",
		".DS_Store":                  "ds",
		"Thumbs.db":                  "th",
		"scratch.tmp":                "tmp",
		"~$budget.xlsx":              "office-lock",
		".git/HEAD":                  "ref: refs/heads/main",
		"node_modules/a/index.js":    "module.exports = 1",
		"debug.log":                  "custom-ignore",
		"valid.txt":                  "ok",
	}
	for rel, body := range ignoredFiles {
		full := filepath.Join(syncDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(full), 0o750)
		_ = os.WriteFile(full, []byte(body), 0o644)
	}

	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync ignore check: %v", err)
	}
	ignMap := make(map[string]IgnoredEntry)
	for _, it := range eng.ListIgnored() {
		ignMap[it.Path] = it
	}
	for _, want := range []string{"/.DS_Store", "/Thumbs.db", "/scratch.tmp", "/~$budget.xlsx", "/.git", "/node_modules", "/debug.log"} {
		it, ok := ignMap[want]
		if !ok {
			t.Errorf("missing %s in ListIgnored()", want)
		} else if it.Reason == "" || it.Rule == "" {
			t.Errorf("empty rule/reason for %s: %+v", want, it)
		}
	}

	// 3. Invalid Windows names skipped cleanly without crashing.
	for _, bad := range []string{"CON.txt", "trailing.", "PRN", "AUX.md", "NUL", "COM9.bin", "LPT1", "bad*name.txt", "bad?name.txt", "trailing "} {
		_, reason, ok := ValidateLocalRelPath(bad)
		if ok || reason == "" {
			t.Errorf("expected ValidateLocalRelPath(%q) to reject with plain-language reason, got ok=%v reason=%q", bad, ok, reason)
		}
	}

	// 4. Revoked device token MUST stop syncing with a clear 401 error and NEVER leak token.
	if err := hub.auth.RevokeToken(ctx, hub.adminPrin, cfg.TokenID, "127.0.0.1"); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	_ = os.WriteFile(filepath.Join(syncDir, "after-revoke.txt"), []byte("should-fail"), 0o644)
	err = eng.SyncOnce(ctx)
	if err == nil {
		t.Fatalf("expected SyncOnce to fail after token revocation")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 APIError after revocation, got: %v", err)
	}
	if st := eng.Status(ctx); st.State != StateError || st.LastError == "" {
		t.Fatalf("expected StateError with clear LastError after revocation, got %+v", st)
	}
	if strings.Contains(err.Error(), cfg.BearerToken) || strings.Contains(logBuf.String(), cfg.BearerToken) || strings.Contains(logBuf.String(), rawCode) {
		t.Fatalf("SECRET LEAKED in error or logs!")
	}
}

func TestAdversarialMultiChunkLargeFileAndConcurrency(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("chunk-a", func(ec *EngineConfig) {
		ec.MaxConcurrentTransfers = 4
	})
	engB, cfgB := hub.connectDevice("chunk-b", func(ec *EngineConfig) {
		ec.MaxConcurrentTransfers = 4
	})
	ctx := context.Background()

	// Create a deterministic 9 MiB file (> 4 MiB => 3 chunks: 4 MiB + 4 MiB + 1 MiB).
	const fileSize = 9*1024*1024 + 12345
	buf := make([]byte, fileSize)
	for i := range buf {
		buf[i] = byte((i*31 + i/4096) & 0xff)
	}
	wantSum := sha256.Sum256(buf)
	wantSHA := hex.EncodeToString(wantSum[:])

	largeA := filepath.Join(cfgA.SyncDir, "large", "multi-chunk.bin")
	if err := os.MkdirAll(filepath.Dir(largeA), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(largeA, buf, 0o644); err != nil {
		t.Fatalf("write large file: %v", err)
	}

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A large upload: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B large download: %v", err)
	}

	largeB := filepath.Join(cfgB.SyncDir, "large", "multi-chunk.bin")
	gotBytes, err := os.ReadFile(largeB)
	if err != nil {
		t.Fatalf("read large file on B: %v", err)
	}
	if len(gotBytes) != fileSize {
		t.Fatalf("size mismatch: want %d, got %d", fileSize, len(gotBytes))
	}
	gotSum := sha256.Sum256(gotBytes)
	gotSHA := hex.EncodeToString(gotSum[:])
	if gotSHA != wantSHA {
		t.Fatalf("SHA-256 mismatch end-to-end: want %s, got %s", wantSHA, gotSHA)
	}

	// Verify HubClient enforces MaxConcurrentTransfers semaphore under concurrent downloads.
	var inFlight atomic.Int32
	var maxObserved atomic.Int32
	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := inFlight.Add(1)
		for {
			prev := maxObserved.Load()
			if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
		inFlight.Add(-1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("chunk-ok"))
	}))
	defer slowSrv.Close()

	const capLimit = 3
	hc, err := NewHubClient(slowSrv.URL, "tok", "id", "", capLimit, nil)
	if err != nil {
		t.Fatalf("new hub client: %v", err)
	}
	staging := t.TempDir()
	outDir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			dest := filepath.Join(outDir, fmt.Sprintf("f%d.txt", idx))
			_, _, _ = hc.DownloadToFile(ctx, fmt.Sprintf("/f%d.txt", idx), "", 0, staging, dest, "", false)
		}(i)
	}
	wg.Wait()
	if maxObserved.Load() > capLimit {
		t.Fatalf("transfer concurrency cap violated: maxObserved=%d > cap=%d", maxObserved.Load(), capLimit)
	}
	if maxObserved.Load() < 2 {
		t.Fatalf("expected concurrent transfers (>=2), got maxObserved=%d", maxObserved.Load())
	}
}
