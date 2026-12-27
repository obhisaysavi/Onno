package syncengine

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/drive"
)

// TestReproF1_RemoteRenameDoesNotOverwriteExistingLocalFile reproduces F-1:
// Device A renames /old.txt -> /new.txt while Device B offline-edits /old.txt AND creates a new local /new.txt.
// B's sync MUST NOT silently overwrite B's local /new.txt with os.Rename(oldLocal, newLocal).
func TestReproF1_RemoteRenameDoesNotOverwriteExistingLocalFile(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("f1-a", nil)
	engB, cfgB := hub.connectDevice("f1-b", nil)
	ctx := context.Background()

	oldA := filepath.Join(cfgA.SyncDir, "old.txt")
	oldB := filepath.Join(cfgB.SyncDir, "old.txt")
	newB := filepath.Join(cfgB.SyncDir, "new.txt")

	if err := os.WriteFile(oldA, []byte("base-content\n"), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A base: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B base: %v", err)
	}

	// Device A renames /old.txt -> /new.txt on hub.
	metaOld, err := engA.Client().GetMeta(ctx, "/old.txt", "")
	if err != nil {
		t.Fatalf("get meta /old.txt: %v", err)
	}
	if _, err := engA.Client().Move(ctx, drive.MoveRequest{
		EntryID:          metaOld.EntryID,
		SourcePath:       "/old.txt",
		DestPath:         "/new.txt",
		ExpectedRevision: &metaOld.Revision,
	}); err != nil {
		t.Fatalf("move on hub: %v", err)
	}

	// Device B (offline) edits /old.txt AND creates a completely distinct local /new.txt.
	if err := os.WriteFile(oldB, []byte("B-edited-old-content\n"), 0o644); err != nil {
		t.Fatalf("edit oldB: %v", err)
	}
	if err := os.WriteFile(newB, []byte("B-brand-new-file-must-not-be-lost\n"), 0o644); err != nil {
		t.Fatalf("create newB: %v", err)
	}

	// Device B syncs.
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A: %v", err)
	}

	// Verify BOTH contents survive somewhere in B's sync dir (and on hub) — zero silent loss!
	foundOldEdit := false
	foundBrandNew := false
	entries, err := os.ReadDir(cfgB.SyncDir)
	if err != nil {
		t.Fatalf("readdir B: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		raw, _ := os.ReadFile(filepath.Join(cfgB.SyncDir, e.Name()))
		if bytes.Contains(raw, []byte("B-edited-old-content")) {
			foundOldEdit = true
		}
		if bytes.Contains(raw, []byte("B-brand-new-file-must-not-be-lost")) {
			foundBrandNew = true
		}
	}
	if !foundBrandNew {
		t.Fatalf("SILENT DATA LOSS (F-1): B's brand-new /new.txt was overwritten by remote rename!")
	}
	if !foundOldEdit {
		t.Fatalf("SILENT DATA LOSS (F-1): B's offline edit of /old.txt was lost during remote rename!")
	}
}

// TestReproF2_RemoteDeleteLockedLocalFileDoesNotLoseTracking reproduces F-2:
// Device A deletes /locked.txt on hub while Device B has an unsynced edit on /locked.txt that is temporarily locked.
// B MUST NOT drop state tracking while locked, and MUST resurrect the edit with original EntryID once unlocked.
func TestReproF2_RemoteDeleteLockedLocalFileDoesNotLoseTracking(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("f2-a", nil)

	var locked atomic.Bool
	engB, cfgB := hub.connectDevice("f2-b", func(cfg *EngineConfig) {
		cfg.OpenFileForRead = func(p string) (*os.File, error) {
			if locked.Load() && filepath.Base(p) == "locked.txt" {
				return nil, os.ErrPermission
			}
			return os.Open(p)
		}
	})
	ctx := context.Background()

	pA := filepath.Join(cfgA.SyncDir, "locked.txt")
	pB := filepath.Join(cfgB.SyncDir, "locked.txt")

	if err := os.WriteFile(pA, []byte("v1-base\n"), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A base: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B base: %v", err)
	}

	origMeta, err := engA.Client().GetMeta(ctx, "/locked.txt", "")
	if err != nil {
		t.Fatalf("get orig meta: %v", err)
	}

	// A deletes /locked.txt on hub.
	if err := os.Remove(pA); err != nil {
		t.Fatalf("remove pA: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A delete: %v", err)
	}

	// B modifies /locked.txt locally and locks it.
	if err := os.WriteFile(pB, []byte("v2-local-edit-while-locked\n"), 0o644); err != nil {
		t.Fatalf("edit pB: %v", err)
	}
	locked.Store(true)

	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B while locked: %v", err)
	}

	// Tracking entry MUST still exist in B's state DB while locked.
	se, err := engB.StateDB().GetEntry(ctx, "/locked.txt")
	if err != nil || se == nil {
		t.Fatalf("F-2 REPRODUCED: applyRemoteDeleteLocked dropped state DB tracking for locked file (err=%v)", err)
	}

	// Unlock and sync: B's edit MUST resurrect /locked.txt with the original EntryID.
	locked.Store(false)
	engB.now = func() time.Time { return time.Now().Add(10 * time.Minute) }
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B after unlock: %v", err)
	}
	resurrected, err := engA.Client().GetMeta(ctx, "/locked.txt", "")
	if err != nil {
		t.Fatalf("resurrected meta missing: %v", err)
	}
	if resurrected.EntryID != origMeta.EntryID {
		t.Fatalf("expected resurrected EntryID %s, got %s", origMeta.EntryID, resurrected.EntryID)
	}
}

// TestReproF3_LocalDirDeleteDoesNotWipeConcurrentRemoteChild reproduces F-3:
// Device A deletes local /shared/a.txt and /shared; between A's pull and push, Device B creates /shared/b.txt on hub.
// A's local directory delete MUST NOT recursively soft-delete /shared/b.txt on the hub!
func TestReproF3_LocalDirDeleteDoesNotWipeConcurrentRemoteChild(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("f3-a", nil)
	engB, cfgB := hub.connectDevice("f3-b", nil)
	ctx := context.Background()

	dirA := filepath.Join(cfgA.SyncDir, "shared")
	if err := os.MkdirAll(dirA, 0o750); err != nil {
		t.Fatalf("mkdir shared: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dirA, "a.txt"), []byte("a-data"), 0o644); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A init: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B init: %v", err)
	}

	// Device A deletes /shared/a.txt and /shared locally.
	if err := os.RemoveAll(dirA); err != nil {
		t.Fatalf("removeAll dirA: %v", err)
	}

	// Simulate race: A already ran pullRemoteLocked (saw no new changes), then B uploads /shared/b.txt BEFORE A pushes!
	if err := os.WriteFile(filepath.Join(cfgB.SyncDir, "shared", "b.txt"), []byte("b-precious-data"), 0o644); err != nil {
		t.Fatalf("write b.txt: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B b.txt: %v", err)
	}

	// Now A's scanAndPushLocalLocked runs with stale view of /shared.
	engA.syncMu.Lock()
	err := engA.scanAndPushLocalLocked(ctx)
	engA.syncMu.Unlock()
	if err != nil {
		t.Fatalf("scanAndPushLocalLocked: %v", err)
	}

	// /shared/b.txt MUST still be live on the hub!
	if _, err := engB.Client().GetMeta(ctx, "/shared/b.txt", ""); err != nil {
		t.Fatalf("SILENT DATA LOSS (F-3): A's local dir delete wiped B's concurrent /shared/b.txt on hub: %v", err)
	}
}

// TestReproF4_MidFlightLocalEditNotOverwrittenByConflictDownload reproduces F-4:
// Device B uploads a conflicting edit to /doc.txt; while UploadFile is in flight, the user edits /doc.txt again on disk.
// When UploadFile returns the conflict copy, B MUST NOT overwrite the newer mid-flight local edit with hub head!
func TestReproF4_MidFlightLocalEditNotOverwrittenByConflictDownload(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("f4-a", nil)
	engB, cfgB := hub.connectDevice("f4-b", nil)
	ctx := context.Background()

	pA := filepath.Join(cfgA.SyncDir, "doc.txt")
	pB := filepath.Join(cfgB.SyncDir, "doc.txt")

	if err := os.WriteFile(pA, []byte("line-1: base\n"), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A base: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B base: %v", err)
	}

	// A updates /doc.txt on hub (rev 2).
	if err := os.WriteFile(pA, []byte("line-1: A-head\n"), 0o644); err != nil {
		t.Fatalf("write A: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A rev2: %v", err)
	}

	// B edits /doc.txt locally (overlapping -> will produce conflict copy on hub).
	if err := os.WriteFile(pB, []byte("line-1: B-first-edit\n"), 0o644); err != nil {
		t.Fatalf("write B1: %v", err)
	}

	// Intercept B's commit HTTP request to simulate the user saving a newer edit to pB while upload is in flight.
	origRT := engB.Client().http.Transport
	if origRT == nil {
		origRT = http.DefaultTransport
	}
	var injected atomic.Bool
	engB.Client().http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := origRT.RoundTrip(req)
		if err == nil && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/commit") && injected.CompareAndSwap(false, true) {
			_ = os.WriteFile(pB, []byte("line-1: B-MIDFLIGHT-NEWER-EDIT\n"), 0o644)
		}
		return resp, err
	})

	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B: %v", err)
	}

	gotB, err := os.ReadFile(pB)
	if err != nil {
		t.Fatalf("read pB: %v", err)
	}
	if !bytes.Contains(gotB, []byte("B-MIDFLIGHT-NEWER-EDIT")) {
		t.Fatalf("SILENT DATA LOSS (F-4): mid-flight local edit was overwritten! got=%q", string(gotB))
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestF4_MidFlightEditDuringThreeWayMergeConvergesWithAllEdits verifies F-4 end-to-end on the
// 3-way auto-merge path: Device A's edit is merged on the hub while Device B edits again mid-upload.
// After further sync cycles, EVERY edit (A's edit, B's first edit, and B's mid-flight edit) MUST
// survive on Device A, Device B, and the hub.
func TestF4_MidFlightEditDuringThreeWayMergeConvergesWithAllEdits(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("f4m-a", nil)
	engB, cfgB := hub.connectDevice("f4m-b", nil)
	ctx := context.Background()

	var baseLines []string
	for i := 1; i <= 20; i++ {
		baseLines = append(baseLines, fmt.Sprintf("line-%02d: initial", i))
	}
	baseText := strings.Join(baseLines, "\n") + "\n"

	pA := filepath.Join(cfgA.SyncDir, "notes.txt")
	pB := filepath.Join(cfgB.SyncDir, "notes.txt")

	if err := os.WriteFile(pA, []byte(baseText), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A base: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B base: %v", err)
	}

	// Device A edits line 2 and pushes to hub (rev 2).
	editA := append([]string(nil), baseLines...)
	editA[1] = "line-02: A-edit"
	if err := os.WriteFile(pA, []byte(strings.Join(editA, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write A: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A rev2: %v", err)
	}

	// Device B edits line 10 (non-overlapping with A -> triggers hub 3-way auto-merge).
	editB1 := append([]string(nil), baseLines...)
	editB1[9] = "line-10: B-edit-1"
	if err := os.WriteFile(pB, []byte(strings.Join(editB1, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write B1: %v", err)
	}

	// While B's first upload is committing on the hub (which 3-way merges A + B1),
	// user saves a second edit on line 19 locally on Device B.
	editB2 := append([]string(nil), editB1...)
	editB2[18] = "line-19: B-midflight-edit-2"

	origRT := engB.Client().http.Transport
	if origRT == nil {
		origRT = http.DefaultTransport
	}
	var injected atomic.Bool
	engB.Client().http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := origRT.RoundTrip(req)
		if err == nil && req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/commit") && injected.CompareAndSwap(false, true) {
			_ = os.WriteFile(pB, []byte(strings.Join(editB2, "\n")+"\n"), 0o644)
		}
		return resp, err
	})

	// Cycle 1: B uploads B1 -> hub 3-way merges A + B1, but B preserves B2 on disk.
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B cycle 1: %v", err)
	}
	if !injected.Load() {
		t.Fatalf("expected mid-flight edit hook to trigger during B's commit")
	}

	// Cycle 2+: further sync cycles on B and A must converge with ALL 3 edits intact.
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B cycle 2: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A converge: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B converge: %v", err)
	}

	gotA, err := os.ReadFile(pA)
	if err != nil {
		t.Fatalf("read pA: %v", err)
	}
	gotB, err := os.ReadFile(pB)
	if err != nil {
		t.Fatalf("read pB: %v", err)
	}
	rc, _, err := engA.Client().DownloadStream(ctx, "/notes.txt", "", 0)
	if err != nil {
		t.Fatalf("download hub /notes.txt: %v", err)
	}
	gotHub, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("read hub /notes.txt: %v", err)
	}

	if !bytes.Equal(gotA, gotB) || !bytes.Equal(gotA, gotHub) {
		t.Fatalf("devices and hub did not converge:\nA=%s\nB=%s\nHub=%s", gotA, gotB, gotHub)
	}
	for _, want := range []string{"line-02: A-edit", "line-10: B-edit-1", "line-19: B-midflight-edit-2"} {
		if !strings.Contains(string(gotHub), want) {
			t.Fatalf("SILENT DATA LOSS (F-4 merge): missing %q after convergence:\n%s", want, gotHub)
		}
	}
}
