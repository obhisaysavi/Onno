package drive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/onno-drive/onno/internal/auth"
)

func uploadSmallForTest(ctx context.Context, drv *Service, p *auth.Principal, path string, data []byte) (*EntryMeta, error) {
	hash := sha256Hex(data)
	hashes := []string{hash}
	if len(data) == 0 {
		hashes = nil
	}
	initRes, err := drv.InitUpload(ctx, p, InitUploadRequest{
		Path:        path,
		TotalSize:   int64(len(data)),
		ChunkHashes: hashes,
	}, "127.0.0.1")
	if err != nil {
		return nil, err
	}
	for _, idx := range initRes.MissingChunks {
		if err := drv.PutUploadChunk(ctx, p, initRes.UploadID, idx, hash, bytes.NewReader(data), "127.0.0.1"); err != nil {
			return nil, err
		}
	}
	return drv.CommitUpload(ctx, p, initRes.UploadID, "", "127.0.0.1")
}

// TestAtomicFolderDeleteIfEmpty verifies F-3 at the hub transaction layer:
// 1. DeleteRequest{IfEmpty: true} rejects a non-empty folder with ErrConflict (409) without trashing children.
// 2. Once empty, DeleteRequest{IfEmpty: true} succeeds cleanly.
// 3. Under concurrent child creation vs. Delete(IfEmpty: true), a committed child is NEVER wiped.
func TestAtomicFolderDeleteIfEmpty(t *testing.T) {
	_, _, _, drv, adminP := setupDriveTest(t, nil)
	ctx := context.Background()

	// 1. Create /box and /box/keep.txt.
	if _, _, err := drv.CreateFolder(ctx, adminP, "/box", "127.0.0.1"); err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	if _, err := uploadSmallForTest(ctx, drv, adminP, "/box/keep.txt", []byte("precious")); err != nil {
		t.Fatalf("upload keep.txt: %v", err)
	}

	// IfEmpty delete on non-empty /box MUST fail with ErrConflict.
	_, err := drv.Delete(ctx, adminP, DeleteRequest{Path: "/box", IfEmpty: true}, "127.0.0.1")
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on non-empty IfEmpty dir delete, got %v", err)
	}
	// /box/keep.txt MUST still be live!
	if _, err := drv.GetMeta(ctx, adminP, "/box/keep.txt", "", "127.0.0.1"); err != nil {
		t.Fatalf("/box/keep.txt lost after rejected IfEmpty delete: %v", err)
	}

	// Delete /box/keep.txt, then IfEmpty delete on now-empty /box MUST succeed.
	if _, err := drv.Delete(ctx, adminP, DeleteRequest{Path: "/box/keep.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("delete keep.txt: %v", err)
	}
	if _, err := drv.Delete(ctx, adminP, DeleteRequest{Path: "/box", IfEmpty: true}, "127.0.0.1"); err != nil {
		t.Fatalf("expected IfEmpty delete on empty /box to succeed, got %v", err)
	}

	// 2. Concurrent race: 20 iterations racing Delete(IfEmpty: true) against child upload in the same folder.
	for i := 0; i < 20; i++ {
		dirPath := fmt.Sprintf("/race-%02d", i)
		childPath := fmt.Sprintf("%s/child.txt", dirPath)
		if _, _, err := drv.CreateFolder(ctx, adminP, dirPath, "127.0.0.1"); err != nil {
			t.Fatalf("CreateFolder %s: %v", dirPath, err)
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)

		var childErr error
		go func() {
			defer wg.Done()
			<-start
			_, childErr = uploadSmallForTest(ctx, drv, adminP, childPath, []byte("must-survive"))
		}()

		go func() {
			defer wg.Done()
			<-start
			_, _ = drv.Delete(ctx, adminP, DeleteRequest{Path: dirPath, IfEmpty: true}, "127.0.0.1")
		}()

		close(start)
		wg.Wait()

		if childErr != nil {
			t.Fatalf("iter %d: child upload failed: %v", i, childErr)
		}
		// Regardless of goroutine scheduling order, the committed child MUST still be live!
		if _, err := drv.GetMeta(ctx, adminP, childPath, "", "127.0.0.1"); err != nil {
			t.Fatalf("iter %d: RACE DATA LOSS! %s was wiped by concurrent IfEmpty dir delete: %v", i, childPath, err)
		}
	}
}
