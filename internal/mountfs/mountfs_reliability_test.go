package mountfs

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"
)

// TestReproF5a_MountOfflineUncachedWriteCreatesFlaggedConflictCopy verifies F-5a per spec/03 §3, §5, §6:
// An offline (or online) mount write to an uncached path that already exists on the hub MUST keep
// the hub version at the canonical path, save the mount's version as a conflict copy, and flag is_conflict=true.
func TestReproF5a_MountOfflineUncachedWriteCreatesFlaggedConflictCopy(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	peer, _ := hub.connectDevice("f5a-peer", nil)
	peerData := []byte("peer-important-data-must-remain-canonical\n")
	uploadHelper(t, peer, "/report.txt", peerData, nil)

	var offline atomic.Bool
	eng, _ := hub.connectDevice("f5a-mount", &offline)
	vd, err := Open(eng, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	// Go offline without ever reading /report.txt (uncached), then write /report.txt.
	offline.Store(true)
	mountData := "mount-offline-uncached-edit\n"
	if _, err := vd.WriteFile(ctx, "/report.txt", strings.NewReader(mountData)); err != nil {
		t.Fatalf("offline WriteFile: %v", err)
	}

	// Reconnect and flush.
	offline.Store(false)
	report, err := vd.FlushWriteback(ctx)
	if err != nil {
		t.Fatalf("FlushWriteback: %v", err)
	}
	if report.Flushed != 1 || report.Remaining != 0 || report.Conflicts != 1 {
		t.Fatalf("expected 1 flushed conflict copy, got %+v", report)
	}

	res := report.Results[0]
	if !res.Conflict || res.Meta == nil || !res.Meta.IsConflict {
		t.Fatalf("expected flagged conflict copy (is_conflict=true), got %+v", res)
	}
	if res.ResultPath == "/report.txt" || !strings.Contains(res.ResultPath, ".conflict-") {
		t.Fatalf("expected conflict copy filename, got %q", res.ResultPath)
	}

	// Canonical /report.txt MUST still hold peer's content, and conflict copy MUST hold mount's content.
	if got := readAllFromDrive(t, vd, "/report.txt"); !bytes.Equal(got, peerData) {
		t.Fatalf("canonical /report.txt overwritten: got %q, want %q", string(got), string(peerData))
	}
	if got := string(readAllFromDrive(t, vd, res.ResultPath)); got != mountData {
		t.Fatalf("conflict copy %s mismatch: got %q, want %q", res.ResultPath, got, mountData)
	}

	// Verify hub conflict list flags the entry as unresolved.
	conflicts, err := hub.server.Drive().ListConflicts(ctx, hub.adminPrin, "/", "", 50, "127.0.0.1")
	if err != nil {
		t.Fatalf("ListConflicts: %v", err)
	}
	foundFlagged := false
	for _, c := range conflicts.Entries {
		if c.PathNFC == res.ResultPath && c.IsConflict {
			foundFlagged = true
			break
		}
	}
	if !foundFlagged {
		t.Fatalf("conflict copy %q not flagged in hub ListConflicts: %+v", res.ResultPath, conflicts.Entries)
	}
}

// TestReproF5b_MountOfflineDeleteVsHubEditDoesNotDeadlockQueue verifies F-5b:
// Mount caches /a.txt (rev 1), goes offline, deletes /a.txt, then writes /b.txt.
// Meanwhile Peer edits /a.txt (rev 2). On reconnect, FlushWriteback MUST honor "Edit wins over Delete"
// (drop stale delete, keep /a.txt at rev 2) AND flush /b.txt instead of deadlocking the queue on 409.
func TestReproF5b_MountOfflineDeleteVsHubEditDoesNotDeadlockQueue(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	peer, _ := hub.connectDevice("f5b-peer", nil)
	uploadHelper(t, peer, "/a.txt", []byte("v1-base"), nil)
	m1, err := peer.Client().GetMeta(ctx, "/a.txt", "")
	if err != nil {
		t.Fatalf("get meta /a.txt: %v", err)
	}

	var offline atomic.Bool
	eng, _ := hub.connectDevice("f5b-mount", &offline)
	vd, err := Open(eng, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	// Populate cache with /a.txt (rev 1).
	if got := readAllFromDrive(t, vd, "/a.txt"); string(got) != "v1-base" {
		t.Fatalf("initial read: %q", string(got))
	}

	// Go offline: delete /a.txt, then write /b.txt.
	offline.Store(true)
	if err := vd.DeleteFile(ctx, "/a.txt"); err != nil {
		t.Fatalf("offline DeleteFile: %v", err)
	}
	if _, err := vd.WriteFile(ctx, "/b.txt", strings.NewReader("b-must-flush")); err != nil {
		t.Fatalf("offline WriteFile /b.txt: %v", err)
	}

	// Meanwhile peer edits /a.txt -> rev 2 (Delete vs. Edit -> Edit wins!).
	rev1 := m1.Revision
	uploadHelper(t, peer, "/a.txt", []byte("v2-peer-edit-wins"), &rev1)

	// Reconnect and flush.
	offline.Store(false)
	report, err := vd.FlushWriteback(ctx)
	if err != nil {
		t.Fatalf("QUEUE DEADLOCK (F-5b): FlushWriteback failed on Delete vs Edit 409 and blocked /b.txt: %v (remaining=%d)", err, report.Remaining)
	}
	if report.Remaining != 0 {
		t.Fatalf("expected 0 remaining writebacks, got %d", report.Remaining)
	}

	// Verify /a.txt kept peer's edit AND /b.txt was uploaded!
	if got := readAllFromDrive(t, vd, "/a.txt"); string(got) != "v2-peer-edit-wins" {
		t.Fatalf("/a.txt expected v2-peer-edit-wins, got %q", string(got))
	}
	if got := readAllFromDrive(t, vd, "/b.txt"); string(got) != "b-must-flush" {
		t.Fatalf("/b.txt expected b-must-flush, got %q", string(got))
	}
}
