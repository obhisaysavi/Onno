package mountfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/syncengine"
)

func TestAdversarialCacheCorruptionDetectedOnlineAndOffline(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	peer, _ := hub.connectDevice("peer-corrupt", nil)
	orig := []byte("integrity-verified-content-1234567890")
	uploadHelper(t, peer, "/sec/integrity.txt", orig, nil)

	var offline atomic.Bool
	eng, _ := hub.connectDevice("mount-corrupt", &offline)
	stateDir := t.TempDir()
	vd, err := Open(eng, Options{StateDir: stateDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	// Populate cache.
	if got := readAllFromDrive(t, vd, "/sec/integrity.txt"); !bytes.Equal(got, orig) {
		t.Fatalf("initial read mismatch: %q", string(got))
	}

	// Locate and corrupt the cached blob file on disk (same length, flipped bytes).
	corruptCacheBlobs := func() int {
		t.Helper()
		cacheDir := filepath.Join(stateDir, "cache")
		entries, err := os.ReadDir(cacheDir)
		if err != nil {
			t.Fatalf("ReadDir cache: %v", err)
		}
		corrupted := 0
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".blob") {
				p := filepath.Join(cacheDir, e.Name())
				tampered := bytes.Repeat([]byte("X"), len(orig))
				if err := os.WriteFile(p, tampered, 0o600); err != nil {
					t.Fatalf("tamper blob %s: %v", p, err)
				}
				corrupted++
			}
		}
		return corrupted
	}

	if n := corruptCacheBlobs(); n == 0 {
		t.Fatal("expected at least one cached .blob file to corrupt")
	}

	// Online read MUST detect SHA-256 mismatch, evict corrupted blob, and re-fetch valid bytes from hub.
	gotOnline := readAllFromDrive(t, vd, "/sec/integrity.txt")
	if !bytes.Equal(gotOnline, orig) {
		t.Fatalf("online ReadFile served corrupted bytes: got %q, want %q", string(gotOnline), string(orig))
	}

	// Corrupt again, then go offline: MUST NOT silently serve corrupted bytes.
	if n := corruptCacheBlobs(); n == 0 {
		t.Fatal("expected re-cached .blob file to corrupt")
	}
	offline.Store(true)

	rc, _, err := vd.ReadFile(ctx, "/sec/integrity.txt")
	if err == nil {
		data, _ := io.ReadAll(rc)
		_ = rc.Close()
		t.Fatalf("offline ReadFile silently served corrupted cache bytes: %q", string(data))
	}
	if !errors.Is(err, ErrOfflineUncached) || !errors.Is(err, syscall.EIO) {
		t.Fatalf("expected ErrOfflineUncached (EIO) on corrupted offline cache, got %v", err)
	}
}

func TestAdversarialPathTraversalAndInvalidNamesRejected(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	eng, _ := hub.connectDevice("mount-paths", nil)
	vd, err := Open(eng, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	badPaths := []string{
		"../../etc/passwd",
		"/docs/../../etc/passwd",
		"/docs/bad\x00name.txt",
		"/docs/CON.txt",
		"/docs/NUL",
		"/docs/COM1.log",
		"/docs/trailing.",
		"/docs/trailing ",
		`/docs/back\slash.txt`,
		"/docs/star*.txt",
	}

	for _, p := range badPaths {
		if _, err := vd.ReadDir(ctx, p); err == nil {
			t.Errorf("ReadDir(%q): expected rejection, got nil", p)
		}
		if _, err := vd.Stat(ctx, p); err == nil {
			t.Errorf("Stat(%q): expected rejection, got nil", p)
		}
		if rc, _, err := vd.ReadFile(ctx, p); err == nil {
			_ = rc.Close()
			t.Errorf("ReadFile(%q): expected rejection, got nil", p)
		}
		if _, err := vd.WriteFile(ctx, p, strings.NewReader("evil")); err == nil {
			t.Errorf("WriteFile(%q): expected rejection, got nil", p)
		}
		if err := vd.DeleteFile(ctx, p); err == nil {
			t.Errorf("DeleteFile(%q): expected rejection, got nil", p)
		}
		if _, err := vd.RenameFile(ctx, p, "/docs/ok.txt"); err == nil {
			t.Errorf("RenameFile(%q -> /docs/ok.txt): expected rejection, got nil", p)
		}
		if _, err := vd.RenameFile(ctx, "/docs/ok.txt", p); err == nil {
			t.Errorf("RenameFile(/docs/ok.txt -> %q): expected rejection, got nil", p)
		}
	}
}

func TestAdversarialOfflineWritebackCoalescingUncachedRestartAndENOSPC(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	peer, _ := hub.connectDevice("peer-wb", nil)
	cachedBase := "line 1\nline 2\nline 3\nline 4\nline 5\n"
	uploadHelper(t, peer, "/wb/cached.txt", []byte(cachedBase), nil)
	uploadHelper(t, peer, "/wb/uncached-existing.txt", []byte("original-uncached"), nil)

	var offline atomic.Bool
	var lowSpace atomic.Bool
	eng, _ := hub.connectDevice("mount-wb", &offline)
	stateDir := t.TempDir()

	spaceFn := func(_ string) (blobs.DiskStats, error) {
		if lowSpace.Load() {
			return blobs.DiskStats{TotalBytes: 100 << 30, FreeBytes: 512 << 20}, nil
		}
		return blobs.DiskStats{TotalBytes: 100 << 30, FreeBytes: 50 << 30}, nil
	}

	vd, err := Open(eng, Options{
		StateDir:    stateDir,
		DiskSpaceFn: spaceFn,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Warm ONLY /wb/cached.txt (rev 1); leave /wb/uncached-existing.txt uncached.
	if got := string(readAllFromDrive(t, vd, "/wb/cached.txt")); got != cachedBase {
		t.Fatalf("cachedBase mismatch: %q", got)
	}

	// Go offline.
	offline.Store(true)

	// Multiple offline edits to /wb/cached.txt MUST coalesce into 1 item preserving BaseRevision=1.
	edit1 := "line 1\nline 2\nline 3\nline 4\nline 5 edit-1\n"
	edit2 := "line 1\nline 2\nline 3\nline 4\nline 5 edit-2-final\n"
	if _, err := vd.WriteFile(ctx, "/wb/cached.txt", strings.NewReader(edit1)); err != nil {
		t.Fatalf("offline WriteFile edit1: %v", err)
	}
	if _, err := vd.WriteFile(ctx, "/wb/cached.txt", strings.NewReader(edit2)); err != nil {
		t.Fatalf("offline WriteFile edit2: %v", err)
	}
	if vd.Status().PendingWritebacks != 1 {
		t.Fatalf("expected coalesced queue len=1, got %d", vd.Status().PendingWritebacks)
	}
	snap := vd.wb.Snapshot()
	if snap[0].BaseRevision == nil || *snap[0].BaseRevision != 1 {
		t.Fatalf("expected coalesced BaseRevision=1, got %v", snap[0].BaseRevision)
	}

	// Offline write to a brand-new uncached file AND an existing uncached file.
	if _, err := vd.WriteFile(ctx, "/wb/new-offline.txt", strings.NewReader("created-while-offline")); err != nil {
		t.Fatalf("offline WriteFile new-offline.txt: %v", err)
	}
	if _, err := vd.WriteFile(ctx, "/wb/uncached-existing.txt", strings.NewReader("edited-uncached-offline")); err != nil {
		t.Fatalf("offline WriteFile uncached-existing.txt: %v", err)
	}
	if vd.Status().PendingWritebacks != 3 {
		t.Fatalf("expected 3 pending writebacks, got %d", vd.Status().PendingWritebacks)
	}

	// Trigger ENOSPC on another offline write: MUST return syscall.ENOSPC without corrupting existing queue or cache!
	lowSpace.Store(true)
	_, err = vd.WriteFile(ctx, "/wb/enospc-blocked.txt", strings.NewReader("should-not-enqueue"))
	if !errors.Is(err, syscall.ENOSPC) || !errors.Is(err, ErrNoSpace) {
		t.Fatalf("expected syscall.ENOSPC / ErrNoSpace, got %v", err)
	}
	lowSpace.Store(false)

	// Existing queue and cached content must be completely intact.
	if vd.Status().PendingWritebacks != 3 {
		t.Fatalf("queue corrupted after ENOSPC: want 3, got %d", vd.Status().PendingWritebacks)
	}
	if got := string(readAllFromDrive(t, vd, "/wb/cached.txt")); got != edit2 {
		t.Fatalf("cached.txt corrupted after ENOSPC: got %q", got)
	}
	if got := string(readAllFromDrive(t, vd, "/wb/new-offline.txt")); got != "created-while-offline" {
		t.Fatalf("new-offline.txt corrupted after ENOSPC: got %q", got)
	}

	// Simulate process restart while offline.
	if err := vd.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	vd2, err := Open(eng, Options{
		StateDir:    stateDir,
		DiskSpaceFn: spaceFn,
	})
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = vd2.Close() }()

	if vd2.Status().PendingWritebacks != 3 {
		t.Fatalf("expected 3 persisted writebacks after restart, got %d", vd2.Status().PendingWritebacks)
	}

	// Meanwhile peer makes a non-overlapping edit to line 1 of /wb/cached.txt at rev 1.
	rev1 := 1
	peerEdit := "line 1 peer-edit\nline 2\nline 3\nline 4\nline 5\n"
	uploadHelper(t, peer, "/wb/cached.txt", []byte(peerEdit), &rev1)

	// Reconnect and flush with client_mode="mount".
	offline.Store(false)
	report, err := vd2.FlushWriteback(ctx)
	if err != nil {
		t.Fatalf("FlushWriteback: %v", err)
	}
	if report.Flushed != 3 || report.Remaining != 0 {
		t.Fatalf("unexpected flush report: %+v", report)
	}
	if report.Merged != 1 {
		t.Fatalf("expected coalesced BaseRevision=1 to trigger 1 3-way auto-merge, got %+v", report)
	}
	if report.Conflicts != 1 {
		t.Fatalf("expected uncached offline write to existing hub path to trigger 1 conflict copy (spec/03 §3/§6), got %+v", report)
	}

	wantMerged := "line 1 peer-edit\nline 2\nline 3\nline 4\nline 5 edit-2-final\n"
	if got := string(readAllFromDrive(t, vd2, "/wb/cached.txt")); got != wantMerged {
		t.Fatalf("coalesced 3-way merge mismatch:\ngot:  %q\nwant: %q", got, wantMerged)
	}
	if got := string(readAllFromDrive(t, vd2, "/wb/new-offline.txt")); got != "created-while-offline" {
		t.Fatalf("new-offline.txt mismatch after flush: %q", got)
	}
	// Per spec/03 §3 & §6: offline mount write to an uncached existing hub path has no common ancestor,
	// so hub head stays at canonical path and mount's write is saved as a flagged conflict copy.
	if got := string(readAllFromDrive(t, vd2, "/wb/uncached-existing.txt")); got != "original-uncached" {
		t.Fatalf("canonical uncached-existing.txt should stay at hub head: got %q", got)
	}
	var conflictPath string
	for _, r := range report.Results {
		if r.Path == "/wb/uncached-existing.txt" && r.Conflict && r.Meta != nil && r.Meta.IsConflict {
			conflictPath = r.ResultPath
			break
		}
	}
	if conflictPath == "" || conflictPath == "/wb/uncached-existing.txt" {
		t.Fatalf("expected flagged conflict copy for /wb/uncached-existing.txt, got report=%+v", report.Results)
	}
	if got := string(readAllFromDrive(t, vd2, conflictPath)); got != "edited-uncached-offline" {
		t.Fatalf("conflict copy %s mismatch: got %q", conflictPath, got)
	}
}

func TestAdversarialConcurrentReadWriteRangeAndFlush(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	peer, _ := hub.connectDevice("peer-conc", nil)
	seedContent := bytes.Repeat([]byte("0123456789abcdef"), 512) // 8 KiB
	for i := 0; i < 4; i++ {
		uploadHelper(t, peer, fmt.Sprintf("/conc/read-%d.bin", i), seedContent, nil)
	}

	var offline atomic.Bool
	eng, _ := hub.connectDevice("mount-conc", &offline)
	vd, err := Open(eng, Options{
		StateDir:      t.TempDir(),
		MaxCacheBytes: 64 << 10,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	// 1. Concurrent ReadFile + ReadRange hitting the SAME uncached files simultaneously (tests PutStream/cache concurrency).
	var wg sync.WaitGroup
	errCh := make(chan error, 128)
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				p := fmt.Sprintf("/conc/read-%d.bin", (id+i)%4)
				rc, _, err := vd.ReadFile(ctx, p)
				if err != nil {
					errCh <- fmt.Errorf("goroutine %d ReadFile(%s): %w", id, p, err)
					return
				}
				data, err := io.ReadAll(rc)
				_ = rc.Close()
				if err != nil {
					errCh <- fmt.Errorf("goroutine %d ReadAll(%s): %w", id, p, err)
					return
				}
				if !bytes.Equal(data, seedContent) {
					errCh <- fmt.Errorf("goroutine %d ReadFile(%s): data corruption (len=%d)", id, p, len(data))
					return
				}
				slice, err := vd.ReadRange(ctx, p, 128, 64)
				if err != nil {
					errCh <- fmt.Errorf("goroutine %d ReadRange(%s): %w", id, p, err)
					return
				}
				if !bytes.Equal(slice, seedContent[128:192]) {
					errCh <- fmt.Errorf("goroutine %d ReadRange(%s): slice corruption", id, p)
					return
				}
			}
		}(g)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Errorf("concurrent read error: %v", err)
	}

	// 2. Queue offline writes, then trigger concurrent FlushWriteback + ReadFile + WriteFile simultaneously.
	offline.Store(true)
	for i := 0; i < 6; i++ {
		p := fmt.Sprintf("/conc/offline-%d.txt", i)
		if _, err := vd.WriteFile(ctx, p, strings.NewReader(fmt.Sprintf("payload-%d", i))); err != nil {
			t.Fatalf("offline WriteFile %s: %v", p, err)
		}
	}
	offline.Store(false)

	flushErrCh := make(chan error, 64)
	var wg2 sync.WaitGroup
	// 4 goroutines concurrently calling FlushWriteback on the same queue.
	for g := 0; g < 4; g++ {
		wg2.Add(1)
		go func(id int) {
			defer wg2.Done()
			if _, err := vd.FlushWriteback(ctx); err != nil {
				flushErrCh <- fmt.Errorf("flush worker %d: %w", id, err)
			}
		}(g)
	}
	// 4 goroutines concurrently writing distinct files while FlushWriteback is running.
	for g := 0; g < 4; g++ {
		wg2.Add(1)
		go func(id int) {
			defer wg2.Done()
			p := fmt.Sprintf("/conc/live-write-%d.txt", id)
			want := fmt.Sprintf("live-payload-%d", id)
			if _, err := vd.WriteFile(ctx, p, strings.NewReader(want)); err != nil {
				flushErrCh <- fmt.Errorf("writer %d: %w", id, err)
				return
			}
		}(g)
	}
	// 4 goroutines concurrently reading cached/hub files.
	for g := 0; g < 4; g++ {
		wg2.Add(1)
		go func(id int) {
			defer wg2.Done()
			p := fmt.Sprintf("/conc/read-%d.bin", id%4)
			slice, err := vd.ReadRange(ctx, p, 0, 32)
			if err != nil {
				flushErrCh <- fmt.Errorf("reader %d: %w", id, err)
				return
			}
			if !bytes.Equal(slice, seedContent[:32]) {
				flushErrCh <- fmt.Errorf("reader %d: data corruption", id)
			}
		}(g)
	}
	wg2.Wait()
	close(flushErrCh)
	for err := range flushErrCh {
		t.Errorf("concurrent write/flush error: %v", err)
	}

	// Final drain in case any live write queued during concurrent flush.
	if _, err := vd.FlushWriteback(ctx); err != nil {
		t.Fatalf("final FlushWriteback: %v", err)
	}
	if vd.Status().PendingWritebacks != 0 {
		t.Fatalf("expected 0 pending writebacks after drain, got %d", vd.Status().PendingWritebacks)
	}

	// Verify zero corruption and zero spurious conflict copies on all 6 offline files + 4 live files.
	entries, err := vd.ReadDir(ctx, "/conc")
	if err != nil {
		t.Fatalf("ReadDir(/conc): %v", err)
	}
	for _, e := range entries {
		if e.IsConflict || strings.Contains(e.PathNFC, ".conflict-") {
			t.Errorf("spurious conflict copy created by concurrent flush: %+v", e)
		}
	}
	for i := 0; i < 6; i++ {
		p := fmt.Sprintf("/conc/offline-%d.txt", i)
		want := fmt.Sprintf("payload-%d", i)
		if got := string(readAllFromDrive(t, vd, p)); got != want {
			t.Errorf("%s mismatch after concurrent flush: got %q, want %q", p, got, want)
		}
	}
	for i := 0; i < 4; i++ {
		p := fmt.Sprintf("/conc/live-write-%d.txt", i)
		want := fmt.Sprintf("live-payload-%d", i)
		if got := string(readAllFromDrive(t, vd, p)); got != want {
			t.Errorf("%s mismatch after concurrent write: got %q, want %q", p, got, want)
		}
	}
}

func TestAdversarialFlushRaceDoesNotDropCoalescedWrite(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	var offline atomic.Bool
	eng, _ := hub.connectDevice("mount-coalesce-race", &offline)
	vd, err := Open(eng, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	// Queue an offline edit v1.
	offline.Store(true)
	if _, err := vd.WriteFile(ctx, "/race/doc.txt", strings.NewReader("version-1")); err != nil {
		t.Fatalf("offline WriteFile v1: %v", err)
	}
	offline.Store(false)

	// Concurrently run FlushWriteback and WriteFile(v2) on the same path, repeated to expose any lost-update race.
	for iter := 0; iter < 5; iter++ {
		v1 := fmt.Sprintf("iter-%d-v1", iter)
		v2 := fmt.Sprintf("iter-%d-v2-latest", iter)

		offline.Store(true)
		if _, err := vd.WriteFile(ctx, "/race/doc.txt", strings.NewReader(v1)); err != nil {
			t.Fatalf("iter %d offline WriteFile v1: %v", iter, err)
		}
		offline.Store(false)

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _ = vd.FlushWriteback(ctx)
		}()
		go func() {
			defer wg.Done()
			_, _ = vd.WriteFile(ctx, "/race/doc.txt", strings.NewReader(v2))
		}()
		wg.Wait()

		if _, err := vd.FlushWriteback(ctx); err != nil {
			t.Fatalf("iter %d drain FlushWriteback: %v", iter, err)
		}

		// After both complete and queue drains, hub MUST have either v2 or a conflict copy with v2 — never silently lost!
		got := string(readAllFromDrive(t, vd, "/race/doc.txt"))
		if got != v2 {
			// Check if v2 was preserved in a conflict copy (acceptable if racing against rev), or silently dropped (BUG).
			entries, _ := vd.ReadDir(ctx, "/race")
			foundV2 := false
			for _, e := range entries {
				if !e.IsDir {
					if string(readAllFromDrive(t, vd, e.PathNFC)) == v2 {
						foundV2 = true
						break
					}
				}
			}
			if !foundV2 {
				t.Fatalf("iter %d: SILENT DATA LOSS! v2=%q was lost during concurrent FlushWriteback+WriteFile; canonical has %q", iter, v2, got)
			}
		}
	}
	_ = syncengine.DefaultConfigPath
}
