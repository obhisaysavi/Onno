package drive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/store"
)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestPathValidationAndNormalization(t *testing.T) {
	// Valid Unicode NFD -> NFC normalization and case-preserving path_nfc / lowercase path_ci.
	nfd := "/Docs/Cafe\u0301/Readme.md"
	nfc, ci, err := NormalizeAndValidatePath(nfd)
	if err != nil {
		t.Fatalf("NormalizeAndValidatePath valid NFD: %v", err)
	}
	if nfc != "/Docs/Caf\u00e9/Readme.md" {
		t.Fatalf("expected NFC /Docs/Café/Readme.md, got %q", nfc)
	}
	if ci != "/docs/caf\u00e9/readme.md" {
		t.Fatalf("expected CI /docs/café/readme.md, got %q", ci)
	}

	// Cross-OS invalid names that MUST be rejected with ErrInvalidPath.
	invalidPaths := []string{
		"",
		"/CON",
		"/docs/con.txt",
		"/PRN",
		"/AUX.log",
		"/NUL.tar.gz",
		"/COM1",
		"/com9.txt",
		"/LPT1",
		"/lpt9.md",
		"/trailing-dot.",
		"/trailing-space ",
		"/dir/bad:name",
		"/dir/bad*name",
		"/dir/bad?name",
		`/dir/bad"name`,
		"/dir/bad<name",
		"/dir/bad>name",
		"/dir/bad|name",
		`/dir\bad`,
		"/dir/ctrl\x01char",
		"/dir/nul\x00byte",
		"/dir/../escape",
		"/dir/./dot",
		"/invalid\xffutf8",
	}
	for _, p := range invalidPaths {
		if _, _, err := NormalizeAndValidatePath(p); !errors.Is(err, ErrInvalidPath) {
			t.Errorf("expected ErrInvalidPath for %q, got %v", p, err)
		}
	}
}

func setupDriveTest(t *testing.T, clock func() time.Time) (*store.Store, *blobs.LocalStore, *auth.Service, *Service, *auth.Principal) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	bs, err := blobs.NewLocalStore(dir, blobs.LocalOptions{
		DiskSpaceFn: func(string) (blobs.DiskStats, error) {
			return blobs.DiskStats{TotalBytes: 100 << 30, FreeBytes: 50 << 30}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	authSvc := auth.NewService(st, auth.Options{
		MaxConcurrentHashes: 2,
		Clock:               clock,
		Sleep:               func(context.Context, time.Duration) error { return nil },
	})
	code, _, err := authSvc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("InitSetupCode: %v", err)
	}
	adminUser, _, err := authSvc.SetupAdmin(ctx, code, "admin", "StrongAdminPassword!123", "127.0.0.1")
	if err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}
	adminP := &auth.Principal{User: *adminUser, IsSession: true}

	drv := NewService(st, bs, authSvc, Options{Clock: clock})
	t.Cleanup(func() { drv.Close() })
	return st, bs, authSvc, drv, adminP
}

func createMemberPrincipal(t *testing.T, authSvc *auth.Service, adminP *auth.Principal, username string, grants []store.FolderGrant) *auth.Principal {
	t.Helper()
	ctx := context.Background()
	_, rawInv, err := authSvc.CreateInvite(ctx, adminP, username, grants, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite %s: %v", username, err)
	}
	u, _, err := authSvc.AcceptInvite(ctx, rawInv, username, "StrongMemberPassword!123", "127.0.0.1")
	if err != nil {
		t.Fatalf("AcceptInvite %s: %v", username, err)
	}
	return &auth.Principal{User: *u, IsSession: true}
}

func TestMultiChunkResumeIdempotentCommitAndStreamingSeek(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	_, _, _, drv, adminP := setupDriveTest(t, func() time.Time { return now })

	// Construct a 2-chunk payload: 4 MiB + 123 KiB.
	chunk0 := bytes.Repeat([]byte("A"), blobs.MaxChunkSize)
	chunk1 := bytes.Repeat([]byte("B"), 123*1024)
	full := append(append([]byte(nil), chunk0...), chunk1...)
	h0, h1, hFull := sha256Hex(chunk0), sha256Hex(chunk1), sha256Hex(full)

	idemKey := "upload-key-1"
	initRes, err := drv.InitUpload(ctx, adminP, InitUploadRequest{
		Path:           "/big/video.bin",
		TotalSize:      int64(len(full)),
		CreateOnly:     true,
		ChunkHashes:    []string{h0, h1},
		IdempotencyKey: idemKey,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("InitUpload: %v", err)
	}
	if len(initRes.MissingChunks) != 2 || initRes.MissingChunks[0] != 0 || initRes.MissingChunks[1] != 1 {
		t.Fatalf("unexpected missing chunks: %v", initRes.MissingChunks)
	}

	// Upload chunk 0, then simulate disconnect/resume via same idempotency_key.
	if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 0, h0, bytes.NewReader(chunk0), "127.0.0.1"); err != nil {
		t.Fatalf("PutUploadChunk 0: %v", err)
	}
	resumeRes, err := drv.InitUpload(ctx, adminP, InitUploadRequest{
		Path:           "/big/video.bin",
		TotalSize:      int64(len(full)),
		CreateOnly:     true,
		ChunkHashes:    []string{h0, h1},
		IdempotencyKey: idemKey,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("resume InitUpload: %v", err)
	}
	if resumeRes.UploadID != initRes.UploadID {
		t.Fatalf("expected same upload_id on resume, got %q vs %q", resumeRes.UploadID, initRes.UploadID)
	}
	if len(resumeRes.MissingChunks) != 1 || resumeRes.MissingChunks[0] != 1 {
		t.Fatalf("expected missing_chunks=[1] on resume, got %v", resumeRes.MissingChunks)
	}

	// Upload chunk 1 and commit.
	if err := drv.PutUploadChunk(ctx, adminP, initRes.UploadID, 1, h1, bytes.NewReader(chunk1), "127.0.0.1"); err != nil {
		t.Fatalf("PutUploadChunk 1: %v", err)
	}
	meta1, err := drv.CommitUpload(ctx, adminP, initRes.UploadID, idemKey, "127.0.0.1")
	if err != nil {
		t.Fatalf("CommitUpload: %v", err)
	}
	if meta1.Revision != 1 || meta1.SHA256 != hFull || meta1.Size != int64(len(full)) {
		t.Fatalf("unexpected committed meta: %+v", meta1)
	}

	// Idempotent retry of CommitUpload MUST return rev 1 without creating rev 2.
	metaRetry, err := drv.CommitUpload(ctx, adminP, initRes.UploadID, idemKey, "127.0.0.1")
	if err != nil {
		t.Fatalf("CommitUpload retry: %v", err)
	}
	if metaRetry.Revision != 1 || metaRetry.EntryID != meta1.EntryID {
		t.Fatalf("commit retry was not idempotent: %+v", metaRetry)
	}

	// Stream & seek across the 4 MiB chunk boundary using OpenContent.
	opened, err := drv.OpenContent(ctx, adminP, "/big/video.bin", "", 0, "127.0.0.1")
	if err != nil {
		t.Fatalf("OpenContent: %v", err)
	}
	defer func() { _ = opened.Stream.Close() }()

	if _, err := opened.Stream.Seek(blobs.MaxChunkSize-4, io.SeekStart); err != nil {
		t.Fatalf("Seek across boundary: %v", err)
	}
	buf := make([]byte, 8)
	if _, err := io.ReadFull(opened.Stream, buf); err != nil {
		t.Fatalf("ReadFull across boundary: %v", err)
	}
	if string(buf) != "AAAABBBB" {
		t.Fatalf("cross-chunk seek read %q, want AAAABBBB", string(buf))
	}
}

func TestAccessControlledDedupOracle(t *testing.T) {
	ctx := context.Background()
	_, _, authSvc, drv, adminP := setupDriveTest(t, time.Now)

	userA := createMemberPrincipal(t, authSvc, adminP, "alice", []store.FolderGrant{{PathPrefix: "/alice", Mode: store.ModeWrite}})
	userB := createMemberPrincipal(t, authSvc, adminP, "bob", []store.FolderGrant{{PathPrefix: "/bob", Mode: store.ModeWrite}})

	secret := []byte("top-secret-alice-data-never-leak-dedup-oracle")
	secretHash := sha256Hex(secret)

	// Alice uploads /alice/secret.txt.
	initA, err := drv.InitUpload(ctx, userA, InitUploadRequest{
		Path:        "/alice/secret.txt",
		TotalSize:   int64(len(secret)),
		ChunkHashes: []string{secretHash},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Alice InitUpload: %v", err)
	}
	if err := drv.PutUploadChunk(ctx, userA, initA.UploadID, 0, secretHash, bytes.NewReader(secret), "127.0.0.1"); err != nil {
		t.Fatalf("Alice PutChunk: %v", err)
	}
	if _, err := drv.CommitUpload(ctx, userA, initA.UploadID, "", "127.0.0.1"); err != nil {
		t.Fatalf("Alice Commit: %v", err)
	}

	// Bob tries to probe whether secretHash exists on the hub by uploading to /bob/probe.txt.
	// Bob has NO read access to /alice -> missing_chunks MUST STILL include [0]!
	initB, err := drv.InitUpload(ctx, userB, InitUploadRequest{
		Path:        "/bob/probe.txt",
		TotalSize:   int64(len(secret)),
		ChunkHashes: []string{secretHash},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Bob InitUpload: %v", err)
	}
	if len(initB.MissingChunks) != 1 || initB.MissingChunks[0] != 0 {
		t.Fatalf("DEDUP ORACLE LEAK: Bob skipped uploading Alice's private chunk! missing=%v", initB.MissingChunks)
	}

	// Alice DOES have read access to /alice/secret.txt -> Alice CAN skip uploading the same chunk!
	initA2, err := drv.InitUpload(ctx, userA, InitUploadRequest{
		Path:        "/alice/copy.txt",
		TotalSize:   int64(len(secret)),
		ChunkHashes: []string{secretHash},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("Alice second InitUpload: %v", err)
	}
	if len(initA2.MissingChunks) != 0 {
		t.Fatalf("expected Alice to dedup her own readable chunk, got missing=%v", initA2.MissingChunks)
	}
	if _, err := drv.CommitUpload(ctx, userA, initA2.UploadID, "", "127.0.0.1"); err != nil {
		t.Fatalf("Alice dedup commit: %v", err)
	}
}

func TestClientModeRestrictionAndUploadExpiry(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	_, _, authSvc, drv, adminP := setupDriveTest(t, func() time.Time { return now })

	// Web session cannot use client_mode=sync or mount.
	if _, err := drv.InitUpload(ctx, adminP, InitUploadRequest{
		Path:       "/sync-test.txt",
		TotalSize:  5,
		ClientMode: "sync",
	}, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for web session client_mode=sync, got %v", err)
	}

	// Agent token cannot use client_mode=mount.
	agentTok, _, err := authSvc.CreateToken(ctx, adminP, auth.CreateTokenRequest{
		Label:     "agent",
		TokenType: store.TokenTypeAgent,
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken agent: %v", err)
	}
	agentP := &auth.Principal{User: adminP.User, Token: agentTok}
	if _, err := drv.InitUpload(ctx, agentP, InitUploadRequest{
		Path:       "/mount-test.txt",
		TotalSize:  5,
		ClientMode: "mount",
	}, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for agent token client_mode=mount, got %v", err)
	}

	// Device token CAN use client_mode=sync and expires after 24h.
	devTok, _, err := authSvc.CreateToken(ctx, adminP, auth.CreateTokenRequest{
		Label:      "laptop",
		TokenType:  store.TokenTypeDevice,
		DeviceName: "laptop",
		Grants:     []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken device: %v", err)
	}
	devP := &auth.Principal{User: adminP.User, Token: devTok}
	res, err := drv.InitUpload(ctx, devP, InitUploadRequest{
		Path:       "/sync-ok.txt",
		TotalSize:  5,
		ClientMode: "sync",
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("device InitUpload: %v", err)
	}

	// Advance clock by 25 hours -> chunk upload and commit must fail with ErrUploadExpired.
	now = now.Add(25 * time.Hour)
	data := []byte("hello")
	if err := drv.PutUploadChunk(ctx, devP, res.UploadID, 0, sha256Hex(data), bytes.NewReader(data), "127.0.0.1"); !errors.Is(err, ErrUploadExpired) {
		t.Fatalf("expected ErrUploadExpired on PutUploadChunk, got %v", err)
	}
	if _, err := drv.CommitUpload(ctx, devP, res.UploadID, "", "127.0.0.1"); !errors.Is(err, ErrUploadExpired) {
		t.Fatalf("expected ErrUploadExpired on CommitUpload, got %v", err)
	}
}

func TestMovePermissionsAndDeleteSoftTrashReusePath(t *testing.T) {
	ctx := context.Background()
	_, _, authSvc, drv, adminP := setupDriveTest(t, time.Now)

	// Upload /src/a.txt as admin.
	data := []byte("content-v1")
	u, err := drv.InitUpload(ctx, adminP, InitUploadRequest{Path: "/src/a.txt", TotalSize: int64(len(data))}, "127.0.0.1")
	if err != nil {
		t.Fatalf("init: %v", err)
	}
	if err := drv.PutUploadChunk(ctx, adminP, u.UploadID, 0, sha256Hex(data), bytes.NewReader(data), "127.0.0.1"); err != nil {
		t.Fatalf("put: %v", err)
	}
	if _, err := drv.CommitUpload(ctx, adminP, u.UploadID, "", "127.0.0.1"); err != nil {
		t.Fatalf("commit: %v", err)
	}

	// Member with write on /src and read-only on /dst MUST be denied Move(/src/a.txt -> /dst/a.txt).
	member := createMemberPrincipal(t, authSvc, adminP, "mover", []store.FolderGrant{
		{PathPrefix: "/src", Mode: store.ModeWrite},
		{PathPrefix: "/dst", Mode: store.ModeRead},
	})
	if _, err := drv.Move(ctx, member, MoveRequest{SourcePath: "/src/a.txt", DestPath: "/dst/a.txt"}, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden moving to read-only dest, got %v", err)
	}

	// force_conflict_copy MUST be rejected on Move and Delete.
	if _, err := drv.Move(ctx, adminP, MoveRequest{SourcePath: "/src/a.txt", DestPath: "/dst/a.txt", ForceConflictCopy: true}, "127.0.0.1"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for Move force_conflict_copy, got %v", err)
	}
	if _, err := drv.Delete(ctx, adminP, DeleteRequest{Path: "/src/a.txt", ForceConflictCopy: true}, "127.0.0.1"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for Delete force_conflict_copy, got %v", err)
	}

	// Soft-delete /src/a.txt -> creating a new file at /src/a.txt MUST succeed (partial unique index).
	if _, err := drv.Delete(ctx, adminP, DeleteRequest{Path: "/src/a.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	data2 := []byte("content-new-entry")
	u2, err := drv.InitUpload(ctx, adminP, InitUploadRequest{Path: "/src/a.txt", TotalSize: int64(len(data2)), CreateOnly: true}, "127.0.0.1")
	if err != nil {
		t.Fatalf("InitUpload after soft-delete: %v", err)
	}
	if err := drv.PutUploadChunk(ctx, adminP, u2.UploadID, 0, sha256Hex(data2), bytes.NewReader(data2), "127.0.0.1"); err != nil {
		t.Fatalf("PutChunk after soft-delete: %v", err)
	}
	meta2, err := drv.CommitUpload(ctx, adminP, u2.UploadID, "", "127.0.0.1")
	if err != nil {
		t.Fatalf("CommitUpload after soft-delete: %v", err)
	}
	if meta2.Revision != 1 {
		t.Fatalf("expected new entry rev 1 after soft-delete, got %d", meta2.Revision)
	}
}
