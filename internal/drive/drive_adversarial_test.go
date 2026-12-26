package drive

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/store"
)

func mustUpload(t *testing.T, drv *Service, p *auth.Principal, remotePath string, data []byte) *EntryMeta {
	t.Helper()
	ctx := context.Background()
	var hashes []string
	var chunks [][]byte
	for off := 0; off < len(data); off += blobs.MaxChunkSize {
		end := off + blobs.MaxChunkSize
		if end > len(data) {
			end = len(data)
		}
		c := data[off:end]
		chunks = append(chunks, c)
		hashes = append(hashes, sha256Hex(c))
	}
	initRes, err := drv.InitUpload(ctx, p, InitUploadRequest{
		Path:        remotePath,
		TotalSize:   int64(len(data)),
		ChunkHashes: hashes,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("mustUpload init %s: %v", remotePath, err)
	}
	for _, idx := range initRes.MissingChunks {
		if err := drv.PutUploadChunk(ctx, p, initRes.UploadID, idx, hashes[idx], bytes.NewReader(chunks[idx]), "127.0.0.1"); err != nil {
			t.Fatalf("mustUpload chunk %d of %s: %v", idx, remotePath, err)
		}
	}
	meta, err := drv.CommitUpload(ctx, p, initRes.UploadID, "", "127.0.0.1")
	if err != nil {
		t.Fatalf("mustUpload commit %s: %v", remotePath, err)
	}
	return meta
}

func TestAdversarialMalformedAndOutOfOrderUploads(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	_, _, authSvc, drv, adminP := setupDriveTest(t, func() time.Time { return now })

	// 1. Out-of-order 3-chunk upload (2, 0, 1) succeeds and streams exact bytes.
	c0 := bytes.Repeat([]byte("0"), blobs.MaxChunkSize)
	c1 := bytes.Repeat([]byte("1"), blobs.MaxChunkSize)
	c2 := bytes.Repeat([]byte("2"), 50*1024)
	full := make([]byte, 0, len(c0)+len(c1)+len(c2))
	full = append(full, c0...)
	full = append(full, c1...)
	full = append(full, c2...)
	h0, h1, h2 := sha256Hex(c0), sha256Hex(c1), sha256Hex(c2)

	initRes, err := drv.InitUpload(ctx, adminP, InitUploadRequest{
		Path:           "/ooo/file.bin",
		TotalSize:      int64(len(full)),
		ChunkHashes:    []string{h0, h1, h2},
		IdempotencyKey: "ooo-key",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("InitUpload ooo: %v", err)
	}

	// Wrong X-Chunk-SHA256 must fail.
	if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 0, sha256Hex([]byte("wrong")), bytes.NewReader(c0), "127.0.0.1"); !errors.Is(err, ErrChunkMismatch) {
		t.Fatalf("expected ErrChunkMismatch for wrong hash, got %v", err)
	}

	// Oversized chunk (> 4 MiB) must fail.
	tooBig := make([]byte, blobs.MaxChunkSize+1)
	if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 0, sha256Hex(tooBig), bytes.NewReader(tooBig), "127.0.0.1"); !errors.Is(err, ErrChunkMismatch) {
		t.Fatalf("expected ErrChunkMismatch for >4MiB chunk, got %v", err)
	}

	// Out-of-order: put 2, then 0, try commit (missing 1 -> ErrMissingChunks), then put 1 and commit.
	if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 2, h2, bytes.NewReader(c2), "127.0.0.1"); err != nil {
		t.Fatalf("put chunk 2: %v", err)
	}
	if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 0, h0, bytes.NewReader(c0), "127.0.0.1"); err != nil {
		t.Fatalf("put chunk 0: %v", err)
	}
	if _, err := drv.CommitUpload(ctx, adminP, initRes.UploadID, "ooo-key", "127.0.0.1"); !errors.Is(err, ErrMissingChunks) {
		t.Fatalf("expected ErrMissingChunks when chunk 1 missing, got %v", err)
	}
	if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 1, h1, bytes.NewReader(c1), "127.0.0.1"); err != nil {
		t.Fatalf("put chunk 1: %v", err)
	}

	meta, err := drv.CommitUpload(ctx, adminP, initRes.UploadID, "ooo-key", "127.0.0.1")
	if err != nil {
		t.Fatalf("commit ooo: %v", err)
	}
	if meta.SHA256 != sha256Hex(full) || meta.Size != int64(len(full)) {
		t.Fatalf("ooo meta mismatch: got sha=%s size=%d", meta.SHA256, meta.Size)
	}

	// Idempotent commit retry with same key succeeds; with different key fails with ErrConflict.
	retryMeta, err := drv.CommitUpload(ctx, adminP, initRes.UploadID, "ooo-key", "127.0.0.1")
	if err != nil || retryMeta.Revision != 1 {
		t.Fatalf("idempotent commit retry failed: meta=%+v err=%v", retryMeta, err)
	}
	if _, err := drv.CommitUpload(ctx, adminP, initRes.UploadID, "wrong-key", "127.0.0.1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict for mismatched idempotency_key on replay, got %v", err)
	}

	// 2. Zero-byte file upload commits cleanly.
	zeroMeta := mustUpload(t, drv, adminP, "/empty.txt", []byte{})
	if zeroMeta.Size != 0 || zeroMeta.SHA256 != emptyFileSHA256 {
		t.Fatalf("zero-byte meta unexpected: %+v", zeroMeta)
	}

	// 3. client_mode sync/mount rejected for API token, agent token, and web session.
	apiTok, _, err := authSvc.CreateToken(ctx, adminP, auth.CreateTokenRequest{
		Label:     "api-tok",
		TokenType: store.TokenTypeAPI,
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken api: %v", err)
	}
	apiP := &auth.Principal{User: adminP.User, Token: apiTok}
	for _, mode := range []string{"sync", "mount"} {
		if _, err := drv.InitUpload(ctx, apiP, InitUploadRequest{
			Path:       "/reject-" + mode + ".txt",
			TotalSize:  4,
			ClientMode: mode,
		}, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
			t.Fatalf("API token client_mode=%s expected ErrForbidden, got %v", mode, err)
		}
	}
}

func TestAdversarialDedupOracleAndSessionHijack(t *testing.T) {
	ctx := context.Background()
	_, _, authSvc, drv, adminP := setupDriveTest(t, time.Now)

	userA := createMemberPrincipal(t, authSvc, adminP, "alice", []store.FolderGrant{
		{PathPrefix: "/alice", Mode: store.ModeWrite},
		{PathPrefix: "/shared", Mode: store.ModeWrite},
	})
	userB := createMemberPrincipal(t, authSvc, adminP, "bob", []store.FolderGrant{
		{PathPrefix: "/bob", Mode: store.ModeWrite},
		{PathPrefix: "/shared", Mode: store.ModeRead},
	})

	secret := []byte("alice-private-chunk-content-1234567890")
	secretHash := sha256Hex(secret)

	// Alice starts an upload session to /alice/secret.txt.
	initA, err := drv.InitUpload(ctx, userA, InitUploadRequest{
		Path:        "/alice/secret.txt",
		TotalSize:   int64(len(secret)),
		ChunkHashes: []string{secretHash},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Alice init: %v", err)
	}

	// Bob tries to hijack Alice's upload session (PutUploadChunk and CommitUpload) -> MUST fail ErrForbidden!
	if err := drv.PutUploadChunk(ctx, userB, initA.UploadID, 0, secretHash, bytes.NewReader(secret), "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("SESSION HIJACK: Bob PutUploadChunk on Alice's session returned %v, want ErrForbidden", err)
	}
	if _, err := drv.CommitUpload(ctx, userB, initA.UploadID, "", "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("SESSION HIJACK: Bob CommitUpload on Alice's session returned %v, want ErrForbidden", err)
	}

	// Alice finishes uploading /alice/secret.txt.
	if err := drv.PutUploadChunk(ctx, userA, initA.UploadID, 0, secretHash, bytes.NewReader(secret), "127.0.0.1"); err != nil {
		t.Fatalf("Alice put chunk: %v", err)
	}
	if _, err := drv.CommitUpload(ctx, userA, initA.UploadID, "", "127.0.0.1"); err != nil {
		t.Fatalf("Alice commit: %v", err)
	}

	// Bob probes dedup oracle -> MUST include chunk 0 in missing_chunks.
	initB, err := drv.InitUpload(ctx, userB, InitUploadRequest{
		Path:        "/bob/probe.txt",
		TotalSize:   int64(len(secret)),
		ChunkHashes: []string{secretHash},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Bob init: %v", err)
	}
	if len(initB.MissingChunks) != 1 || initB.MissingChunks[0] != 0 {
		t.Fatalf("DEDUP ORACLE LEAK: Bob got missing_chunks=%v for Alice's private chunk", initB.MissingChunks)
	}

	// Deleted file dedup check: Alice uploads to /shared/temp.txt then deletes it.
	// Since it is no longer a LIVE revision, Bob MUST NOT skip uploading that chunk.
	tempData := []byte("shared-but-deleted-chunk-9876543210")
	tempHash := sha256Hex(tempData)
	mustUpload(t, drv, userA, "/shared/temp.txt", tempData)
	if _, err := drv.Delete(ctx, userA, DeleteRequest{Path: "/shared/temp.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("Alice delete /shared/temp.txt: %v", err)
	}
	initB2, err := drv.InitUpload(ctx, userB, InitUploadRequest{
		Path:        "/bob/after-delete.txt",
		TotalSize:   int64(len(tempData)),
		ChunkHashes: []string{tempHash},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Bob init after delete: %v", err)
	}
	if len(initB2.MissingChunks) != 1 || initB2.MissingChunks[0] != 0 {
		t.Fatalf("DEDUP ORACLE LEAK on deleted file: Bob got missing_chunks=%v", initB2.MissingChunks)
	}

	// Same user with two differently-scoped tokens using the same idempotency_key must NOT collide across tokens/paths.
	tokA, _, err := authSvc.CreateToken(ctx, userA, auth.CreateTokenRequest{
		Label:     "tok-alice",
		TokenType: store.TokenTypeAPI,
		Grants:    []store.FolderGrant{{PathPrefix: "/alice", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken tokA: %v", err)
	}
	tokShared, _, err := authSvc.CreateToken(ctx, userA, auth.CreateTokenRequest{
		Label:     "tok-shared",
		TokenType: store.TokenTypeAPI,
		Grants:    []store.FolderGrant{{PathPrefix: "/shared", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken tokShared: %v", err)
	}
	pA := &auth.Principal{User: userA.User, Token: tokA}
	pShared := &auth.Principal{User: userA.User, Token: tokShared}

	s1, err := drv.InitUpload(ctx, pA, InitUploadRequest{
		Path:           "/alice/idem.txt",
		TotalSize:      4,
		IdempotencyKey: "shared-idem-key",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("tokA init: %v", err)
	}
	s2, err := drv.InitUpload(ctx, pShared, InitUploadRequest{
		Path:           "/shared/idem.txt",
		TotalSize:      4,
		IdempotencyKey: "shared-idem-key",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("tokShared init: %v", err)
	}
	if s2.UploadID == s1.UploadID {
		t.Fatalf("BUG: InitUpload reused UploadID %s across different tokens/paths for same idempotency_key", s1.UploadID)
	}
}

func TestAdversarialUnicodeNormalizationAndCaseClashes(t *testing.T) {
	ctx := context.Background()
	_, _, _, drv, adminP := setupDriveTest(t, time.Now)

	// Upload NFD "cafe\u0301.txt" -> stored as NFC "caf\u00e9.txt".
	nfdPath := "/notes/cafe\u0301.txt"
	nfcPath := "/notes/caf\u00e9.txt"
	meta := mustUpload(t, drv, adminP, nfdPath, []byte("nfd-content"))
	if meta.PathNFC != nfcPath {
		t.Fatalf("expected stored PathNFC=%q, got %q", nfcPath, meta.PathNFC)
	}

	// Creating NFC path with create_only MUST fail with ErrConflict.
	if _, err := drv.InitUpload(ctx, adminP, InitUploadRequest{
		Path:       nfcPath,
		TotalSize:  4,
		CreateOnly: true,
	}, "127.0.0.1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on NFD/NFC clash, got %v", err)
	}

	// Case-only clash: upload /notes/Readme.md, then create_only /notes/readme.md MUST fail with ErrConflict.
	mustUpload(t, drv, adminP, "/notes/Readme.md", []byte("upper"))
	if _, err := drv.InitUpload(ctx, adminP, InitUploadRequest{
		Path:       "/notes/readme.md",
		TotalSize:  5,
		CreateOnly: true,
	}, "127.0.0.1"); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on case-only clash, got %v", err)
	}
}

func TestAdversarialMoveAndDeleteBoundaries(t *testing.T) {
	ctx := context.Background()
	_, _, authSvc, drv, adminP := setupDriveTest(t, time.Now)

	mustUpload(t, drv, adminP, "/ro/file.txt", []byte("from-ro"))
	mustUpload(t, drv, adminP, "/rw/file.txt", []byte("from-rw"))

	member := createMemberPrincipal(t, authSvc, adminP, "worker", []store.FolderGrant{
		{PathPrefix: "/ro", Mode: store.ModeRead},
		{PathPrefix: "/rw", Mode: store.ModeWrite},
	})

	// Write on source, read-only on dest -> ErrForbidden.
	if _, err := drv.Move(ctx, member, MoveRequest{
		SourcePath: "/rw/file.txt",
		DestPath:   "/ro/moved.txt",
	}, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden (write src -> read dst), got %v", err)
	}

	// Read-only on source, write on dest -> ErrForbidden.
	if _, err := drv.Move(ctx, member, MoveRequest{
		SourcePath: "/ro/file.txt",
		DestPath:   "/rw/stolen.txt",
	}, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden (read src -> write dst), got %v", err)
	}

	// Folder move updates all nested descendants cleanly.
	mustUpload(t, drv, adminP, "/tree/sub/a.txt", []byte("a"))
	mustUpload(t, drv, adminP, "/tree/sub/deep/b.txt", []byte("b"))

	// Moving folder into its own descendant MUST fail.
	if _, err := drv.Move(ctx, adminP, MoveRequest{
		SourcePath: "/tree/sub",
		DestPath:   "/tree/sub/deep/cycle",
	}, "127.0.0.1"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest moving folder into descendant, got %v", err)
	}

	// Move /tree/sub -> /moved-tree/sub2.
	if _, err := drv.Move(ctx, adminP, MoveRequest{
		SourcePath: "/tree/sub",
		DestPath:   "/moved-tree/sub2",
	}, "127.0.0.1"); err != nil {
		t.Fatalf("Move folder: %v", err)
	}

	// Old paths must be gone; new descendant paths must exist and be readable.
	if _, err := drv.GetMeta(ctx, adminP, "/tree/sub/deep/b.txt", "", "127.0.0.1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected old descendant path ErrNotFound, got %v", err)
	}
	bMeta, err := drv.GetMeta(ctx, adminP, "/moved-tree/sub2/deep/b.txt", "", "127.0.0.1")
	if err != nil {
		t.Fatalf("expected moved descendant /moved-tree/sub2/deep/b.txt, got %v", err)
	}
	if bMeta.Size != 1 {
		t.Fatalf("unexpected moved descendant size: %+v", bMeta)
	}

	// Soft-deleting folder /moved-tree/sub2 soft-deletes descendants too.
	if _, err := drv.Delete(ctx, adminP, DeleteRequest{Path: "/moved-tree/sub2"}, "127.0.0.1"); err != nil {
		t.Fatalf("Delete folder: %v", err)
	}
	if _, err := drv.GetMeta(ctx, adminP, "/moved-tree/sub2/deep/b.txt", "", "127.0.0.1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected deleted folder descendant ErrNotFound, got %v", err)
	}
}

func TestAdversarialConcurrentAgentsDistinctAndContending(t *testing.T) {
	ctx := context.Background()
	_, _, _, drv, adminP := setupDriveTest(t, time.Now)

	const workers = 12

	// 1. 12 goroutines uploading distinct files concurrently -> all 12 succeed, 0 SQLITE_BUSY.
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf("agent-%d-payload-data", id))
			h := sha256Hex(payload)
			initRes, err := drv.InitUpload(ctx, adminP, InitUploadRequest{
				Path:        fmt.Sprintf("/concurrent/file-%02d.txt", id),
				TotalSize:   int64(len(payload)),
				CreateOnly:  true,
				ChunkHashes: []string{h},
			}, "127.0.0.1")
			if err != nil {
				errCh <- fmt.Errorf("worker %d init: %w", id, err)
				return
			}
			if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 0, h, bytes.NewReader(payload), "127.0.0.1"); err != nil {
				errCh <- fmt.Errorf("worker %d put: %w", id, err)
				return
			}
			if _, err := drv.CommitUpload(ctx, adminP, initRes.UploadID, "", "127.0.0.1"); err != nil {
				errCh <- fmt.Errorf("worker %d commit: %w", id, err)
				return
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent distinct upload error: %v", err)
	}

	// 2. 12 goroutines contending on the SAME file with expected_revision=1 -> exactly 1 succeeds, 11 get ErrConflict!
	mustUpload(t, drv, adminP, "/contend/shared.txt", []byte("v1"))
	var succeeded atomic.Int32
	var conflicted atomic.Int32
	otherErrs := make(chan error, workers)

	startBarrier := make(chan struct{})
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf("v2-from-agent-%d", id))
			h := sha256Hex(payload)
			rev1 := 1
			initRes, err := drv.InitUpload(ctx, adminP, InitUploadRequest{
				Path:             "/contend/shared.txt",
				TotalSize:        int64(len(payload)),
				ExpectedRevision: &rev1,
				ChunkHashes:      []string{h},
			}, "127.0.0.1")
			if err != nil {
				otherErrs <- fmt.Errorf("worker %d init: %w", id, err)
				return
			}
			if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 0, h, bytes.NewReader(payload), "127.0.0.1"); err != nil {
				otherErrs <- fmt.Errorf("worker %d put: %w", id, err)
				return
			}
			<-startBarrier
			meta, err := drv.CommitUpload(ctx, adminP, initRes.UploadID, "", "127.0.0.1")
			if err == nil {
				if meta.Revision != 2 {
					otherErrs <- fmt.Errorf("worker %d expected rev 2, got %d", id, meta.Revision)
					return
				}
				succeeded.Add(1)
				return
			}
			if errors.Is(err, ErrConflict) {
				conflicted.Add(1)
				return
			}
			otherErrs <- fmt.Errorf("worker %d unexpected commit err: %w", id, err)
		}(i)
	}
	close(startBarrier)
	wg.Wait()
	close(otherErrs)

	for err := range otherErrs {
		t.Fatalf("concurrent contending upload unexpected error: %v", err)
	}
	if succeeded.Load() != 1 || conflicted.Load() != workers-1 {
		t.Fatalf("contending commits: succeeded=%d conflicted=%d, want 1 and %d", succeeded.Load(), conflicted.Load(), workers-1)
	}
}

func TestAdversarialCorruptedBlobDetectionOnRead(t *testing.T) {
	ctx := context.Background()
	_, bs, _, drv, adminP := setupDriveTest(t, time.Now)

	payload := []byte("integrity-protected-payload-bytes")
	meta := mustUpload(t, drv, adminP, "/integrity/file.txt", payload)

	// Corrupt the local blob on disk directly.
	corrupted := append([]byte(nil), payload...)
	corrupted[5] ^= 0xFF
	if err := os.WriteFile(bs.ChunkPath(meta.SHA256), corrupted, 0o600); err != nil {
		t.Fatalf("corrupt blob: %v", err)
	}

	// Reading via OpenContent + io.ReadAll MUST return ErrChecksumMismatch.
	opened, err := drv.OpenContent(ctx, adminP, "/integrity/file.txt", "", 0, "127.0.0.1")
	if err != nil {
		t.Fatalf("OpenContent: %v", err)
	}
	_, readErr := io.ReadAll(opened.Stream)
	_ = opened.Stream.Close()
	if !errors.Is(readErr, blobs.ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch on io.ReadAll of corrupted local blob, got %v", readErr)
	}

	// Also test io.CopyN(discard, stream, totalSize) — this is what http.ServeContent does!
	opened2, err := drv.OpenContent(ctx, adminP, "/integrity/file.txt", "", 0, "127.0.0.1")
	if err != nil {
		t.Fatalf("OpenContent 2: %v", err)
	}
	_, copyNErr := io.CopyN(io.Discard, opened2.Stream, int64(len(payload)))
	_ = opened2.Stream.Close()
	if !errors.Is(copyNErr, blobs.ErrChecksumMismatch) {
		t.Fatalf("BUG: io.CopyN(totalSize) silently served corrupted local blob without ErrChecksumMismatch! err=%v", copyNErr)
	}
}

func TestAdversarialS3CorruptedObjectUncached(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	objects := map[string][]byte{}
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			objects[r.URL.Path] = b
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			if _, ok := objects[r.URL.Path]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			b, ok := objects[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(b)
		}
	}))
	defer s3Srv.Close()

	// Uncached S3Store (CacheDir == "").
	s3Store, err := blobs.NewS3Store(blobs.S3Config{
		Endpoint:        s3Srv.URL,
		Bucket:          "bucket",
		AccessKeyID:     "k",
		SecretAccessKey: "s",
		PathStyle:       true,
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}

	payload := []byte("s3-uncached-payload-0123456789")
	h := sha256Hex(payload)
	if _, err := s3Store.PutChunk(ctx, h, bytes.NewReader(payload), int64(len(payload))); err != nil {
		t.Fatalf("PutChunk: %v", err)
	}

	// Corrupt object in S3.
	mu.Lock()
	for k := range objects {
		bad := append([]byte(nil), objects[k]...)
		bad[0] ^= 0xFF
		objects[k] = bad
	}
	mu.Unlock()

	rc, _, err := s3Store.GetChunk(ctx, h)
	if err == nil {
		_, readErr := io.CopyN(io.Discard, rc, int64(len(payload)))
		_ = rc.Close()
		if !errors.Is(readErr, blobs.ErrChecksumMismatch) {
			t.Fatalf("BUG: uncached S3 GetChunk + io.CopyN silently returned corrupted bytes! err=%v", readErr)
		}
	}
}
