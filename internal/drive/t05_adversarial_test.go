package drive_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/store"
)

func advSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func advUpload(t *testing.T, drv *drive.Service, p *auth.Principal, req drive.InitUploadRequest, data []byte) (*drive.EntryMeta, error) {
	t.Helper()
	ctx := context.Background()
	req.TotalSize = int64(len(data))
	var hashes []string
	var chunks [][]byte
	for off := 0; off < len(data); off += blobs.MaxChunkSize {
		end := off + blobs.MaxChunkSize
		if end > len(data) {
			end = len(data)
		}
		c := data[off:end]
		chunks = append(chunks, c)
		hashes = append(hashes, advSHA256(c))
	}
	req.ChunkHashes = hashes

	initRes, err := drv.InitUpload(ctx, p, req, "127.0.0.1")
	if err != nil {
		return nil, err
	}
	for _, idx := range initRes.MissingChunks {
		if err := drv.PutUploadChunk(ctx, p, initRes.UploadID, idx, hashes[idx], bytes.NewReader(chunks[idx]), "127.0.0.1"); err != nil {
			return nil, err
		}
	}
	return drv.CommitUpload(ctx, p, initRes.UploadID, req.IdempotencyKey, "127.0.0.1")
}

func advReadAll(t *testing.T, drv *drive.Service, p *auth.Principal, remotePath string, rev int) []byte {
	t.Helper()
	oc, err := drv.OpenContent(context.Background(), p, remotePath, "", rev, "127.0.0.1")
	if err != nil {
		t.Fatalf("OpenContent(%s, r%d): %v", remotePath, rev, err)
	}
	defer func() { _ = oc.Stream.Close() }()
	b, err := io.ReadAll(oc.Stream)
	if err != nil {
		t.Fatalf("ReadAll(%s, r%d): %v", remotePath, rev, err)
	}
	return b
}

func TestAdversarialT05_ThreeWayMergeAndConflictMatrix(t *testing.T) {
	ctx := context.Background()
	env := newT05Env(t)

	// Mint an admin API bearer token (non-device).
	_, rawAPITok, err := env.auth.CreateToken(ctx, env.admin, auth.CreateTokenRequest{
		Label:     "api-client",
		TokenType: store.TokenTypeAPI,
		ActorType: store.ActorTypePerson,
		ActorName: "alice-api",
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
		Never:     true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken api: %v", err)
	}
	apiP, err := env.auth.AuthenticateBearer(ctx, rawAPITok)
	if err != nil {
		t.Fatalf("AuthenticateBearer api: %v", err)
	}

	// 1. API & Web callers with stale expected_revision on non-overlapping edits MUST return 409 + diff (<= 64 KiB), NEVER auto-merge.
	baseText := "line1\nline2\nline3\nline4\nline5\n"
	headText := "LINE1_HEAD\nline2\nline3\nline4\nline5\n"
	incText := "line1\nline2\nline3\nline4\nLINE5_INC\n"

	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/merge/api-no-merge.txt"}, []byte(baseText)); err != nil {
		t.Fatalf("upload base: %v", err)
	}
	r1 := 1
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{
		Path:             "/merge/api-no-merge.txt",
		ExpectedRevision: &r1,
	}, []byte(headText)); err != nil {
		t.Fatalf("upload head: %v", err)
	}

	// API bearer token stale write on non-overlapping line 5 -> MUST return ConflictError + diff.
	_, err = advUpload(t, env.drive, apiP, drive.InitUploadRequest{
		Path:             "/merge/api-no-merge.txt",
		ClientMode:       store.ClientModeAPI,
		ExpectedRevision: &r1,
	}, []byte(incText))
	var ce *drive.ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("API stale non-overlapping write: want ConflictError, got %v", err)
	}
	if ce.CurrentRevision != 2 || ce.Diff == "" || len(ce.Diff) > drive.MaxConflictDiffBytes {
		t.Fatalf("unexpected ConflictError details: rev=%d diffLen=%d", ce.CurrentRevision, len(ce.Diff))
	}

	// Web session stale write on non-overlapping line 5 -> MUST also return ConflictError, NEVER auto-merge.
	_, err = advUpload(t, env.drive, env.admin, drive.InitUploadRequest{
		Path:             "/merge/api-no-merge.txt",
		ExpectedRevision: &r1,
	}, []byte(incText))
	if !errors.As(err, &ce) {
		t.Fatalf("Web session stale non-overlapping write: want ConflictError, got %v", err)
	}
	if got := string(advReadAll(t, env.drive, env.admin, "/merge/api-no-merge.txt", 0)); got != headText {
		t.Fatalf("file was mutated despite 409: got %q", got)
	}

	// Large diff truncation check (> 64 KiB diff must be capped at <= 64 KiB with DiffTruncated=true).
	var bigHead, bigInc strings.Builder
	for i := 0; i < 2000; i++ {
		fmt.Fprintf(&bigHead, "head-line-%04d-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\n", i)
		fmt.Fprintf(&bigInc, "inc-line-%04d-yyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyyy\n", i)
	}
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/merge/bigdiff.txt"}, []byte("init\n")); err != nil {
		t.Fatalf("upload bigdiff base: %v", err)
	}
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/merge/bigdiff.txt", ExpectedRevision: &r1}, []byte(bigHead.String())); err != nil {
		t.Fatalf("upload bigdiff head: %v", err)
	}
	_, err = advUpload(t, env.drive, apiP, drive.InitUploadRequest{Path: "/merge/bigdiff.txt", ExpectedRevision: &r1}, []byte(bigInc.String()))
	if !errors.As(err, &ce) {
		t.Fatalf("expected ConflictError for bigdiff, got %v", err)
	}
	if len(ce.Diff) > drive.MaxConflictDiffBytes || !ce.DiffTruncated {
		t.Fatalf("expected truncated diff <= %d bytes, got len=%d truncated=%v", drive.MaxConflictDiffBytes, len(ce.Diff), ce.DiffTruncated)
	}

	// 2. Every excluded extension MUST NOT auto-merge for sync OR mount -> conflict copy created instead.
	excludedExts := []string{".json", ".yaml", ".yml", ".toml", ".xml", ".csv", ".lock", ".ipynb", ".svg", ".JSON", ".YAML"}
	for i, ext := range excludedExts {
		mode := store.ClientModeSync
		if i%2 == 1 {
			mode = store.ClientModeMount
		}
		p := fmt.Sprintf("/excl/file%d%s", i, ext)
		if _, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: p, ClientMode: mode}, []byte(baseText)); err != nil {
			t.Fatalf("upload %s base: %v", p, err)
		}
		if _, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: p, ClientMode: mode, ExpectedRevision: &r1}, []byte(headText)); err != nil {
			t.Fatalf("upload %s head: %v", p, err)
		}
		meta, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: p, ClientMode: mode, ExpectedRevision: &r1}, []byte(incText))
		if err != nil {
			t.Fatalf("stale %s (%s) commit err: %v", mode, p, err)
		}
		if !meta.IsConflict || meta.PathNFC == p || !strings.Contains(meta.PathNFC, ".conflict-") {
			t.Fatalf("excluded ext %s auto-merged or failed to create conflict copy: got meta=%+v", ext, meta)
		}
		if gotHead := string(advReadAll(t, env.drive, env.admin, p, 0)); gotHead != headText {
			t.Fatalf("excluded ext %s head corrupted: got %q", ext, gotHead)
		}
	}

	// 3. NUL/binary bytes and invalid UTF-8 MUST NOT auto-merge for sync/mount -> conflict copy created.
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"nul_bytes", []byte("line1\nline2\nline3\nline4\n\x00binary\n")},
		{"invalid_utf8", []byte("line1\nline2\nline3\nline4\n\xff\xfe\xfd\n")},
	} {
		p := "/bin/" + tc.name + ".txt"
		if _, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: p, ClientMode: store.ClientModeSync}, []byte(baseText)); err != nil {
			t.Fatalf("%s base: %v", tc.name, err)
		}
		if _, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: p, ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte(headText)); err != nil {
			t.Fatalf("%s head: %v", tc.name, err)
		}
		meta, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: p, ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, tc.data)
		if err != nil {
			t.Fatalf("%s stale sync: %v", tc.name, err)
		}
		if !meta.IsConflict || !strings.Contains(meta.PathNFC, ".conflict-") {
			t.Fatalf("%s should have produced conflict copy, got %+v", tc.name, meta)
		}
	}

	// 4. Missing ancestor (pruned base revision) MUST NOT auto-merge -> conflict copy created.
	missingPath := "/merge/missing-ancestor.txt"
	mBase, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: missingPath, ClientMode: store.ClientModeSync}, []byte(baseText))
	if err != nil {
		t.Fatalf("missing ancestor base: %v", err)
	}
	// Advance time past 90d, upload rev 2, and run retention so rev 1 is pruned!
	env.now = env.now.Add(100 * 24 * time.Hour)
	if _, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: missingPath, ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte(headText)); err != nil {
		t.Fatalf("missing ancestor head: %v", err)
	}
	if _, err := env.store.RunRetention(ctx, 90); err != nil {
		t.Fatalf("RunRetention: %v", err)
	}
	// Verify rev 1 is gone.
	if _, err := env.store.GetRevisionByEntryAndNum(ctx, mBase.EntryID, 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected rev 1 to be pruned, got err=%v", err)
	}
	// Now sync client submits stale non-overlapping edit based on pruned rev 1 -> MUST create conflict copy!
	metaMiss, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{
		Path:             missingPath,
		ClientMode:       store.ClientModeSync,
		ExpectedRevision: &r1,
	}, []byte(incText))
	if err != nil {
		t.Fatalf("missing ancestor stale sync: %v", err)
	}
	if !metaMiss.IsConflict || !strings.Contains(metaMiss.PathNFC, ".conflict-") {
		t.Fatalf("missing ancestor should create conflict copy, got %+v", metaMiss)
	}

	// 5. Conflict copy collision avoidance (-2, -3) at identical timestamp never overwrites,
	//    AND conflict flag persists across subsequent edits until resolved/moved/deleted.
	colPath := "/coll/doc.txt"
	if _, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: colPath, ClientMode: store.ClientModeSync}, []byte("a\n")); err != nil {
		t.Fatalf("coll base: %v", err)
	}
	if _, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: colPath, ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte("b\n")); err != nil {
		t.Fatalf("coll head: %v", err)
	}
	// Same timestamp -> 3 overlapping stale commits produce base conflict, -2, -3 without overwriting.
	c1, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: colPath, ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte("c1\n"))
	if err != nil {
		t.Fatalf("c1: %v", err)
	}
	c2, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: colPath, ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte("c2\n"))
	if err != nil {
		t.Fatalf("c2: %v", err)
	}
	c3, err := advUpload(t, env.drive, env.device, drive.InitUploadRequest{Path: colPath, ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte("c3\n"))
	if err != nil {
		t.Fatalf("c3: %v", err)
	}
	if c1.PathNFC == c2.PathNFC || c2.PathNFC == c3.PathNFC || !strings.HasSuffix(c2.PathNFC, "-2.txt") || !strings.HasSuffix(c3.PathNFC, "-3.txt") {
		t.Fatalf("collision avoidance failed: c1=%s c2=%s c3=%s", c1.PathNFC, c2.PathNFC, c3.PathNFC)
	}
	// Verify all three have distinct contents intact.
	if string(advReadAll(t, env.drive, env.admin, c1.PathNFC, 0)) != "c1\n" ||
		string(advReadAll(t, env.drive, env.admin, c2.PathNFC, 0)) != "c2\n" ||
		string(advReadAll(t, env.drive, env.admin, c3.PathNFC, 0)) != "c3\n" {
		t.Fatalf("conflict copies overwrote each other")
	}
	// Subsequent edit to c1 MUST preserve IsConflict=true!
	c1Edited, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: c1.PathNFC, ExpectedRevision: &r1}, []byte("c1-edited\n"))
	if err != nil {
		t.Fatalf("edit c1: %v", err)
	}
	if !c1Edited.IsConflict {
		t.Fatalf("conflict flag cleared prematurely on subsequent edit to conflict file")
	}
	// Resolving c1 via ResolveConflict clears flag; moving c2 clears flag; deleting c3 removes from conflicts.
	if res, err := env.drive.ResolveConflict(ctx, env.admin, c1.EntryID, "", "127.0.0.1"); err != nil || res.IsConflict {
		t.Fatalf("ResolveConflict failed: res=%+v err=%v", res, err)
	}
	if moved, err := env.drive.Move(ctx, env.admin, drive.MoveRequest{SourcePath: c2.PathNFC, DestPath: "/coll/c2-kept.txt"}, "127.0.0.1"); err != nil || moved.IsConflict {
		t.Fatalf("Move should clear conflict flag: moved=%+v err=%v", moved, err)
	}
	if _, err := env.drive.Delete(ctx, env.admin, drive.DeleteRequest{Path: c3.PathNFC}, "127.0.0.1"); err != nil {
		t.Fatalf("Delete c3: %v", err)
	}
	cList, err := env.drive.ListConflicts(ctx, env.admin, "/coll", "", 50, "127.0.0.1")
	if err != nil {
		t.Fatalf("ListConflicts /coll: %v", err)
	}
	if len(cList.Entries) != 0 {
		t.Fatalf("expected 0 unresolved conflicts in /coll, got %d", len(cList.Entries))
	}

	// 6. Trash restore into occupied path -> 409; rejects force_conflict_copy=true; succeeds only with target_path.
	orig, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/trash-test/item.txt"}, []byte("old-version"))
	if err != nil {
		t.Fatalf("upload orig: %v", err)
	}
	if _, err := env.drive.Delete(ctx, env.admin, drive.DeleteRequest{Path: "/trash-test/item.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("delete orig: %v", err)
	}
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/trash-test/item.txt"}, []byte("new-occupant")); err != nil {
		t.Fatalf("upload occupant: %v", err)
	}
	// Restore into occupied path -> 409 Conflict.
	_, err = env.drive.RestoreFile(ctx, env.admin, drive.RestoreFileRequest{EntryID: orig.EntryID}, "127.0.0.1")
	if !errors.As(err, &ce) {
		t.Fatalf("restore into occupied path: want ConflictError, got %v", err)
	}
	// Restore with force_conflict_copy=true -> MUST be rejected with ErrInvalidRequest.
	_, err = env.drive.RestoreFile(ctx, env.admin, drive.RestoreFileRequest{EntryID: orig.EntryID, ForceConflictCopy: true}, "127.0.0.1")
	if !errors.Is(err, drive.ErrInvalidRequest) {
		t.Fatalf("restore with force_conflict_copy=true: want ErrInvalidRequest, got %v", err)
	}
	// Restore with explicit target_path -> succeeds.
	restored, err := env.drive.RestoreFile(ctx, env.admin, drive.RestoreFileRequest{
		EntryID:    orig.EntryID,
		TargetPath: "/trash-test/item-restored.txt",
	}, "127.0.0.1")
	if err != nil || restored.PathNFC != "/trash-test/item-restored.txt" {
		t.Fatalf("restore with target_path failed: meta=%+v err=%v", restored, err)
	}
	if got := string(advReadAll(t, env.drive, env.admin, "/trash-test/item-restored.txt", 0)); got != "old-version" {
		t.Fatalf("restored content mismatch: got %q", got)
	}
}

func TestAdversarialT05_FTS5SearchInjectionAndPermissions(t *testing.T) {
	ctx := context.Background()
	env := newT05Env(t)

	// Create 5 matching files in /secret (alphabetically before /public AND higher frequency)
	// and 2 matching files in /public.
	for i := 1; i <= 5; i++ {
		p := fmt.Sprintf("/aaa-secret/file%d.txt", i)
		if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: p}, []byte("zxqneedle zxqneedle zxqneedle secret content")); err != nil {
			t.Fatalf("upload %s: %v", p, err)
		}
	}
	for i := 1; i <= 2; i++ {
		p := fmt.Sprintf("/public/file%d.txt", i)
		if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: p}, []byte("zxqneedle public content")); err != nil {
			t.Fatalf("upload %s: %v", p, err)
		}
	}

	// Prefix collision setup: create /docs/ok.txt and /docs-private/secret.txt
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/docs/ok.txt"}, []byte("prefixtrap ab")); err != nil {
		t.Fatalf("upload /docs/ok.txt: %v", err)
	}
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/docs-private/secret.txt"}, []byte("prefixtrap ab")); err != nil {
		t.Fatalf("upload /docs-private/secret.txt: %v", err)
	}

	if err := env.drive.Indexer().WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	// 1. FTS5 syntax injection payloads MUST NEVER return a SQL error.
	injectionQueries := []string{
		`"`, `""`, `"""`, `*`, `***`,
		`OR`, `AND`, `NOT`, `NEAR`, `NEAR/2`,
		`(`, `)`, `()`, `(zxqneedle`, `zxqneedle)`,
		`-`, `--`, `---`, `-zxqneedle`,
		`:`, `path_nfc:secret`, `content:zxqneedle`,
		`%`, `_`, `\%`, `\\_`, `%_%`,
		`"zxqneedle" OR *`, `zxqneedle*`,
		`' OR 1=1 --`, `"; DROP TABLE entries; --`,
		"a\"b*c(d)e-f:g%h_i OR NEAR",
	}
	for _, q := range injectionQueries {
		if _, err := env.drive.Search(ctx, env.admin, q, "", "", 20, "127.0.0.1"); err != nil {
			t.Fatalf("search injection query %q returned error: %v", q, err)
		}
	}

	// 2. Folder permission filtering applied BEFORE LIMIT:
	// member has /public write; asking limit=2 MUST get both /public files on page 1, zero /aaa-secret leakage, no next_cursor.
	res, err := env.drive.Search(ctx, env.member, "zxqneedle", "", "", 2, "127.0.0.1")
	if err != nil {
		t.Fatalf("member search: %v", err)
	}
	if len(res.Results) != 2 {
		t.Fatalf("expected 2 /public results on page 1 (filter BEFORE LIMIT), got %d: %+v", len(res.Results), res.Results)
	}
	if res.NextCursor != "" {
		t.Fatalf("expected empty NextCursor (zero count leakage from /aaa-secret), got %q", res.NextCursor)
	}
	for _, r := range res.Results {
		if !strings.HasPrefix(r.PathNFC, "/public/") {
			t.Fatalf("leaked restricted file in search: %s", r.PathNFC)
		}
	}

	// 3. Substring/prefix collision: grant on /docs MUST NOT match /docs-private/secret.txt!
	_, docsTokRaw, err := env.auth.CreateToken(ctx, env.admin, auth.CreateTokenRequest{
		Label:     "docs-only",
		TokenType: store.TokenTypeAPI,
		ActorType: store.ActorTypeAgent,
		ActorName: "docs-bot",
		Grants:    []store.FolderGrant{{PathPrefix: "/docs", Mode: store.ModeRead}},
		Never:     true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken docs-only: %v", err)
	}
	docsP, err := env.auth.AuthenticateBearer(ctx, docsTokRaw)
	if err != nil {
		t.Fatalf("AuthenticateBearer docs-only: %v", err)
	}

	// Test both >= 3 rune FTS5 query ("prefixtrap") and < 3 rune LIKE query ("ab").
	for _, q := range []string{"prefixtrap", "ab"} {
		dRes, err := env.drive.Search(ctx, docsP, q, "", "", 50, "127.0.0.1")
		if err != nil {
			t.Fatalf("docs-only search %q: %v", q, err)
		}
		if len(dRes.Results) != 1 || dRes.Results[0].PathNFC != "/docs/ok.txt" {
			t.Fatalf("prefix collision on query %q: want only /docs/ok.txt, got %+v", q, dRes.Results)
		}
	}
}

func TestAdversarialT05_GCAndBackupRestoreResilience(t *testing.T) {
	ctx := context.Background()
	env := newT05Env(t)

	// 1. Current live revision older than 90 days MUST NEVER be pruned.
	liveOld, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/gc/ancient-live.txt"}, []byte("ancient-live-data"))
	if err != nil {
		t.Fatalf("upload ancient-live: %v", err)
	}
	// Also upload a file with 2 revisions so rev 1 becomes superseded.
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/gc/two-revs.txt"}, []byte("old-superseded-chunk")); err != nil {
		t.Fatalf("upload two-revs r1: %v", err)
	}
	supersededHash := advSHA256([]byte("old-superseded-chunk"))
	r1 := 1
	env.now = env.now.Add(1 * time.Hour)
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/gc/two-revs.txt", ExpectedRevision: &r1}, []byte("newer-current-chunk")); err != nil {
		t.Fatalf("upload two-revs r2: %v", err)
	}

	// Advance clock by 200 days (> 90d retention) and run GC.
	env.now = env.now.Add(200 * 24 * time.Hour)
	gc1, err := env.drive.RunGC(ctx, 24*time.Hour)
	if err != nil {
		t.Fatalf("RunGC 1: %v", err)
	}
	if gc1.Retention.PrunedRevisions != 1 {
		t.Fatalf("expected exactly 1 superseded revision pruned, got %d", gc1.Retention.PrunedRevisions)
	}
	// Live revision older than 90 days MUST still be readable!
	if got := string(advReadAll(t, env.drive, env.admin, "/gc/ancient-live.txt", liveOld.Revision)); got != "ancient-live-data" {
		t.Fatalf("live revision >90d was corrupted or pruned: got %q", got)
	}

	// 2. Marked chunk referenced by an active upload session MUST NOT be swept even past 24h grace!
	// supersededHash is now marked for GC. Advance 25h so grace period has elapsed,
	// THEN start an active upload session referencing supersededHash BEFORE sweeping.
	env.now = env.now.Add(25 * time.Hour)
	_, err = env.drive.InitUpload(ctx, env.admin, drive.InitUploadRequest{
		Path:        "/gc/resurrect-via-upload.txt",
		TotalSize:   int64(len("old-superseded-chunk")),
		ChunkHashes: []string{supersededHash},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("InitUpload referencing marked chunk: %v", err)
	}
	swept, err := env.store.SweepMarkedChunks(ctx, 24*time.Hour, func(h string) error {
		return env.blobs.DeleteChunk(ctx, h)
	})
	if err != nil {
		t.Fatalf("SweepMarkedChunks with active upload: %v", err)
	}
	if swept != 0 {
		t.Fatalf("chunk referenced by active upload session was swept! swept=%d", swept)
	}
	// Verify blob still exists on disk.
	rc, _, err := env.blobs.GetChunk(ctx, supersededHash)
	if err != nil {
		t.Fatalf("blob for active upload session was deleted: %v", err)
	}
	_ = rc.Close()

	// 3. Marked chunk referenced by a newly committed revision MUST NOT be swept.
	// Create another orphaned chunk, mark it, advance 25h, then commit a new revision referencing it.
	tempData := []byte("re-referenced-by-commit-chunk")
	tempHash := advSHA256(tempData)
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/gc/temp.txt"}, tempData); err != nil {
		t.Fatalf("upload temp: %v", err)
	}
	if _, err := env.drive.Delete(ctx, env.admin, drive.DeleteRequest{Path: "/gc/temp.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("delete temp: %v", err)
	}
	if _, err := env.drive.EmptyTrash(ctx, env.admin, "127.0.0.1"); err != nil {
		t.Fatalf("empty trash: %v", err)
	}
	if marked, err := env.store.MarkUnreferencedChunks(ctx); err != nil || marked == 0 {
		t.Fatalf("expected temp chunk to be marked: marked=%d err=%v", marked, err)
	}
	env.now = env.now.Add(25 * time.Hour)
	// Commit a new file with identical chunk content (which clears gc_marked_at and inserts revision_chunks).
	if _, err := advUpload(t, env.drive, env.admin, drive.InitUploadRequest{Path: "/gc/reborn.txt"}, tempData); err != nil {
		t.Fatalf("upload reborn: %v", err)
	}
	swept2, err := env.store.SweepMarkedChunks(ctx, 24*time.Hour, func(h string) error {
		if h == tempHash {
			t.Fatalf("attempted to delete newly-referenced chunk %s", h)
		}
		return env.blobs.DeleteChunk(ctx, h)
	})
	if err != nil {
		t.Fatalf("SweepMarkedChunks after commit: %v", err)
	}
	_ = swept2
	if got := string(advReadAll(t, env.drive, env.admin, "/gc/reborn.txt", 0)); got != string(tempData) {
		t.Fatalf("reborn file unreadable after sweep: got %q", got)
	}

	// 4. Backup & Restore resilience: corrupted chunk MUST fail cleanly without corrupting live target data.
	backupDir := filepath.Join(t.TempDir(), "backup-1")
	manifest, err := env.drive.Backup(ctx, backupDir)
	if err != nil {
		t.Fatalf("Backup: %v", err)
	}
	if manifest.ChunkCount == 0 {
		t.Fatalf("expected non-empty backup")
	}

	// Prepare a live target directory with an existing sentinel DB file to verify it is NOT corrupted on failed restore.
	targetDir := filepath.Join(t.TempDir(), "live-target")
	if err := os.MkdirAll(targetDir, 0o700); err != nil {
		t.Fatalf("mkdir targetDir: %v", err)
	}
	sentinelDB := filepath.Join(targetDir, "onno.db")
	sentinelContent := []byte("LIVE-UNTOUCHED-DB-SENTINEL")
	if err := os.WriteFile(sentinelDB, sentinelContent, 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	targetBlobs, err := blobs.NewLocalStore(targetDir, blobs.LocalOptions{
		ReservePolicy: blobs.ReservePolicy{Percent: 0, MinBytes: 0, MaxBytes: 0},
	})
	if err != nil {
		t.Fatalf("targetBlobs: %v", err)
	}

	// Copy backup to a corrupted copy and flip 1 byte in the first chunk.
	corruptDir := filepath.Join(t.TempDir(), "backup-corrupt")
	copyDir(t, backupDir, corruptDir)
	firstHash := manifest.Chunks[0].ChunkHash
	corruptChunkPath := filepath.Join(corruptDir, "blobs", firstHash[:2], firstHash)
	rawChunk, err := os.ReadFile(corruptChunkPath)
	if err != nil {
		t.Fatalf("read chunk to corrupt: %v", err)
	}
	rawChunk[0] ^= 0xFF
	if err := os.WriteFile(corruptChunkPath, rawChunk, 0o600); err != nil {
		t.Fatalf("write corrupted chunk: %v", err)
	}

	if _, err := drive.RestoreBackup(ctx, corruptDir, targetDir, targetBlobs); !errors.Is(err, drive.ErrBackupCorrupted) {
		t.Fatalf("expected ErrBackupCorrupted on corrupted chunk, got %v", err)
	}
	// Verify live sentinel DB was NOT touched!
	gotSentinel, err := os.ReadFile(sentinelDB)
	if err != nil || !bytes.Equal(gotSentinel, sentinelContent) {
		t.Fatalf("failed restore corrupted live target DB! got=%q err=%v", string(gotSentinel), err)
	}

	// 5. Valid restore rotates instance_id and triggers ErrResyncRequired on old instance_id.
	validTargetDir := filepath.Join(t.TempDir(), "restored-target")
	validBlobs, err := blobs.NewLocalStore(validTargetDir, blobs.LocalOptions{
		ReservePolicy: blobs.ReservePolicy{Percent: 0, MinBytes: 0, MaxBytes: 0},
	})
	if err != nil {
		t.Fatalf("validBlobs: %v", err)
	}
	restRes, err := drive.RestoreBackup(ctx, backupDir, validTargetDir, validBlobs)
	if err != nil {
		t.Fatalf("valid RestoreBackup: %v", err)
	}
	if restRes.NewInstanceID == "" || restRes.NewInstanceID == restRes.OldInstanceID {
		t.Fatalf("instance_id was not rotated: old=%s new=%s", restRes.OldInstanceID, restRes.NewInstanceID)
	}

	restoredStore, err := store.Open(ctx, filepath.Join(validTargetDir, "onno.db"))
	if err != nil {
		t.Fatalf("open restored store: %v", err)
	}
	t.Cleanup(func() { _ = restoredStore.Close() })
	restoredAuth := auth.NewService(restoredStore, auth.Options{})
	restoredDrv := drive.NewService(restoredStore, validBlobs, restoredAuth, drive.Options{})
	t.Cleanup(restoredDrv.Close)

	if _, err := restoredDrv.GetChanges(ctx, env.admin, 0, restRes.OldInstanceID, 50, "127.0.0.1"); !errors.Is(err, drive.ErrResyncRequired) {
		t.Fatalf("GetChanges with old instance_id: want ErrResyncRequired, got %v", err)
	}
	if _, _, _, err := restoredDrv.SubscribeEvents(ctx, env.admin, 0, restRes.OldInstanceID); !errors.Is(err, drive.ErrResyncRequired) {
		t.Fatalf("SubscribeEvents with old instance_id: want ErrResyncRequired, got %v", err)
	}
}

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
	if err != nil {
		t.Fatalf("copyDir(%s -> %s): %v", src, dst, err)
	}
}
