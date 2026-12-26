package drive_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/store"
)

type t05Env struct {
	t      *testing.T
	dir    string
	now    time.Time
	store  *store.Store
	blobs  blobs.BlobStore
	auth   *auth.Service
	drive  *drive.Service
	admin  *auth.Principal
	device *auth.Principal
	member *auth.Principal
}

func newT05Env(t *testing.T) *t05Env {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	env := &t05Env{t: t, dir: dir, now: now}
	clock := func() time.Time { return env.now }

	st, err := store.Open(ctx, filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.SetClock(clock)
	t.Cleanup(func() { _ = st.Close() })

	bs, err := blobs.NewLocalStore(dir, blobs.LocalOptions{
		ReservePolicy: blobs.ReservePolicy{Percent: 0, MinBytes: 0, MaxBytes: 0},
	})
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	authSvc := auth.NewService(st, auth.Options{Clock: clock})
	drv := drive.NewService(st, bs, authSvc, drive.Options{Clock: clock})
	t.Cleanup(drv.Close)

	code, _, err := authSvc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("InitSetupCode: %v", err)
	}
	adminUser, sess, err := authSvc.SetupAdmin(ctx, code, "alice", "StrongAdminPass123!", "127.0.0.1")
	if err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}
	adminP := &auth.Principal{User: *adminUser, IsSession: true, SessionID: sess.SessionID, CSRFToken: sess.CSRFToken}

	// Device token for sync/mount tests.
	_, rawDevTok, err := authSvc.CreateToken(ctx, adminP, auth.CreateTokenRequest{
		Label:      "laptop",
		TokenType:  store.TokenTypeDevice,
		ActorType:  store.ActorTypePerson,
		ActorName:  "alice",
		DeviceName: "thinkpad",
		Grants:     []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
		Never:      true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken device: %v", err)
	}
	devP, err := authSvc.AuthenticateBearer(ctx, rawDevTok)
	if err != nil {
		t.Fatalf("AuthenticateBearer device: %v", err)
	}

	// Member restricted strictly to /public.
	_, invTok, err := authSvc.CreateInvite(ctx, adminP, "bob", []store.FolderGrant{
		{PathPrefix: "/public", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	bobUser, bobSess, err := authSvc.AcceptInvite(ctx, invTok, "bob", "StrongMemberPass123!", "127.0.0.1")
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	memberP := &auth.Principal{User: *bobUser, IsSession: true, SessionID: bobSess.SessionID, CSRFToken: bobSess.CSRFToken}

	env.store = st
	env.blobs = bs
	env.auth = authSvc
	env.drive = drv
	env.admin = adminP
	env.device = devP
	env.member = memberP
	return env
}

func (e *t05Env) upload(p *auth.Principal, req drive.InitUploadRequest, data []byte) (*drive.EntryMeta, error) {
	ctx := context.Background()
	req.TotalSize = int64(len(data))
	initRes, err := e.drive.InitUpload(ctx, p, req, "127.0.0.1")
	if err != nil {
		return nil, err
	}
	for _, idx := range initRes.MissingChunks {
		off := idx * blobs.MaxChunkSize
		end := off + blobs.MaxChunkSize
		if end > len(data) {
			end = len(data)
		}
		part := data[off:end]
		sum := sha256.Sum256(part)
		if err := e.drive.PutUploadChunk(ctx, p, initRes.UploadID, idx, hex.EncodeToString(sum[:]), bytes.NewReader(part), "127.0.0.1"); err != nil {
			return nil, err
		}
	}
	return e.drive.CommitUpload(ctx, p, initRes.UploadID, req.IdempotencyKey, "127.0.0.1")
}

func (e *t05Env) readAll(p *auth.Principal, path string, rev int) string {
	e.t.Helper()
	opened, err := e.drive.OpenContent(context.Background(), p, path, "", rev, "127.0.0.1")
	if err != nil {
		e.t.Fatalf("OpenContent(%q, rev=%d): %v", path, rev, err)
	}
	defer func() { _ = opened.Stream.Close() }()
	b, err := io.ReadAll(opened.Stream)
	if err != nil {
		e.t.Fatalf("ReadAll(%q): %v", path, err)
	}
	return string(b)
}

func TestSyncThreeWayAutoMergeAndDualPreMergeHistory(t *testing.T) {
	env := newT05Env(t)
	ctx := context.Background()

	// Base rev 1 (CRLF).
	m1, err := env.upload(env.device, drive.InitUploadRequest{
		Path:       "/notes/plan.md",
		ClientMode: store.ClientModeSync,
	}, []byte("line1\r\nline2\r\nline3\r\nline4\r\n"))
	if err != nil {
		t.Fatalf("upload rev 1: %v", err)
	}

	// Head rev 2 edits line1.
	rev1 := m1.Revision
	_, err = env.upload(env.device, drive.InitUploadRequest{
		Path:             "/notes/plan.md",
		ClientMode:       store.ClientModeSync,
		ExpectedRevision: &rev1,
	}, []byte("HEAD_LINE1\r\nline2\r\nline3\r\nline4\r\n"))
	if err != nil {
		t.Fatalf("upload rev 2: %v", err)
	}

	// Stale sync client based on rev 1 edits line4 -> non-overlapping -> auto-merges!
	mergedMeta, err := env.upload(env.device, drive.InitUploadRequest{
		Path:             "/notes/plan.md",
		ClientMode:       store.ClientModeSync,
		ExpectedRevision: &rev1,
	}, []byte("line1\r\nline2\r\nline3\r\nINCOMING_LINE4\r\n"))
	if err != nil {
		t.Fatalf("stale sync merge commit failed: %v", err)
	}
	if mergedMeta.IsConflict {
		t.Fatalf("expected clean merge, not conflict copy")
	}
	if mergedMeta.PathNFC != "/notes/plan.md" {
		t.Fatalf("expected canonical path, got %q", mergedMeta.PathNFC)
	}

	gotMerged := env.readAll(env.admin, "/notes/plan.md", 0)
	wantMerged := "HEAD_LINE1\r\nline2\r\nline3\r\nINCOMING_LINE4\r\n"
	if gotMerged != wantMerged {
		t.Fatalf("merged content mismatch:\ngot:  %q\nwant: %q", gotMerged, wantMerged)
	}

	// Verify BOTH pre-merge revisions exist in history and merged rev has both parent_rev_id & merge_parent_rev_id.
	hist, err := env.drive.GetHistory(ctx, env.admin, "/notes/plan.md", "", "", 20, "127.0.0.1")
	if err != nil {
		t.Fatalf("GetHistory: %v", err)
	}
	if len(hist.Revisions) != 4 {
		t.Fatalf("expected 4 revisions (base, head, incoming pre-merge, merged), got %d", len(hist.Revisions))
	}
	latest := hist.Revisions[0]
	if latest.ParentRevID == "" || latest.MergeParentRevID == "" {
		t.Fatalf("expected merged revision to record both parent_rev_id and merge_parent_rev_id: %+v", latest)
	}

	// Confirm incoming pre-merge revision (rev 3) is restorable.
	expRev := latest.Revision
	restored, err := env.drive.RestoreFile(ctx, env.admin, drive.RestoreFileRequest{
		Path:             "/notes/plan.md",
		TargetRevision:   3,
		ExpectedRevision: &expRev,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("RestoreFile pre-merge rev 3: %v", err)
	}
	if got := env.readAll(env.admin, restored.PathNFC, 0); got != "line1\r\nline2\r\nline3\r\nINCOMING_LINE4\r\n" {
		t.Fatalf("restored pre-merge rev mismatch: %q", got)
	}
}

func TestConflictMatrixAllRows(t *testing.T) {
	env := newT05Env(t)
	ctx := context.Background()

	// 1. Overlapping sync edit -> conflict copy with -2 collision avoidance & persistent is_conflict.
	m1, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/a.txt", ClientMode: store.ClientModeSync}, []byte("a\nb\nc\n"))
	if err != nil {
		t.Fatalf("upload a.txt: %v", err)
	}
	r1 := m1.Revision
	if _, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/a.txt", ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte("a\nhead\nc\n")); err != nil {
		t.Fatalf("upload head: %v", err)
	}
	c1, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/a.txt", ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte("a\nconflict1\nc\n"))
	if err != nil {
		t.Fatalf("overlap 1: %v", err)
	}
	if !c1.IsConflict || !strings.Contains(c1.PathNFC, ".conflict-alice-") {
		t.Fatalf("expected conflict copy, got %+v", c1)
	}
	// Second overlapping edit at same second -> appends -2 (never overwrites).
	c2, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/a.txt", ClientMode: store.ClientModeSync, ExpectedRevision: &r1}, []byte("a\nconflict2\nc\n"))
	if err != nil {
		t.Fatalf("overlap 2: %v", err)
	}
	if !c2.IsConflict || !strings.HasSuffix(c2.PathNFC, "-2.txt") {
		t.Fatalf("expected -2 collision avoidance, got %q", c2.PathNFC)
	}
	// Subsequent edit to conflict entry preserves is_conflict = true.
	c1r := c1.Revision
	c1Edited, err := env.upload(env.admin, drive.InitUploadRequest{Path: c1.PathNFC, ExpectedRevision: &c1r}, []byte("still conflict\n"))
	if err != nil {
		t.Fatalf("edit conflict entry: %v", err)
	}
	if !c1Edited.IsConflict {
		t.Fatalf("expected is_conflict to persist across edits")
	}
	// Resolve conflict clears is_conflict.
	resolved, err := env.drive.ResolveConflict(ctx, env.admin, c1.EntryID, "", "127.0.0.1")
	if err != nil {
		t.Fatalf("ResolveConflict: %v", err)
	}
	if resolved.IsConflict {
		t.Fatalf("expected is_conflict=false after ResolveConflict")
	}

	// 2. Excluded extension (.json) on sync -> conflict copy even on non-overlapping lines.
	j1, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/cfg.json", ClientMode: store.ClientModeSync}, []byte("{\n  \"a\": 1,\n  \"b\": 2\n}\n"))
	if err != nil {
		t.Fatalf("upload json: %v", err)
	}
	jr1 := j1.Revision
	if _, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/cfg.json", ClientMode: store.ClientModeSync, ExpectedRevision: &jr1}, []byte("{\n  \"a\": 10,\n  \"b\": 2\n}\n")); err != nil {
		t.Fatalf("upload json rev 2: %v", err)
	}
	jc, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/cfg.json", ClientMode: store.ClientModeSync, ExpectedRevision: &jr1}, []byte("{\n  \"a\": 1,\n  \"b\": 20\n}\n"))
	if err != nil {
		t.Fatalf("upload json stale: %v", err)
	}
	if !jc.IsConflict {
		t.Fatalf("expected .json stale sync commit to create conflict copy, not auto-merge")
	}

	// 3. API stale expected_revision -> 409 Conflict with diff summary (never auto-merges).
	_, err = env.upload(env.admin, drive.InitUploadRequest{Path: "/docs/a.txt", ClientMode: store.ClientModeAPI, ExpectedRevision: &r1}, []byte("a\napi-edit\nc\n"))
	var ce *drive.ConflictError
	if !errors.As(err, &ce) {
		t.Fatalf("expected ConflictError for stale API commit, got %v", err)
	}
	if ce.CurrentRevision != 2 || !strings.Contains(ce.Diff, "-head") || !strings.Contains(ce.Diff, "+api-edit") {
		t.Fatalf("unexpected ConflictError diff: %+v", ce)
	}

	// 4. Delete vs. Edit (matched by entry_id) -> Edit wins / resurrects file!
	d1, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/del-edit.txt", ClientMode: store.ClientModeSync}, []byte("v1"))
	if err != nil {
		t.Fatalf("upload del-edit: %v", err)
	}
	if _, err := env.drive.Delete(ctx, env.admin, drive.DeleteRequest{Path: "/docs/del-edit.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("delete del-edit: %v", err)
	}
	dr1 := d1.Revision
	resurrected, err := env.upload(env.device, drive.InitUploadRequest{
		EntryID:          d1.EntryID,
		Path:             "/docs/del-edit.txt",
		ClientMode:       store.ClientModeSync,
		ExpectedRevision: &dr1,
	}, []byte("v2-resurrected"))
	if err != nil {
		t.Fatalf("delete vs edit resurrect failed: %v", err)
	}
	if resurrected.EntryID != d1.EntryID || env.readAll(env.admin, "/docs/del-edit.txt", 0) != "v2-resurrected" {
		t.Fatalf("expected edit to resurrect entry %s", d1.EntryID)
	}

	// 5. Rename vs. Edit (matched by entry_id) -> edit applied at new renamed path!
	re1, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/old-name.txt", ClientMode: store.ClientModeSync}, []byte("before"))
	if err != nil {
		t.Fatalf("upload old-name: %v", err)
	}
	if _, err := env.drive.Move(ctx, env.admin, drive.MoveRequest{EntryID: re1.EntryID, SourcePath: "/docs/old-name.txt", DestPath: "/docs/new-name.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("move old-name: %v", err)
	}
	rer1 := re1.Revision
	editedAtNew, err := env.upload(env.device, drive.InitUploadRequest{
		EntryID:          re1.EntryID,
		Path:             "/docs/old-name.txt",
		ClientMode:       store.ClientModeSync,
		ExpectedRevision: &rer1,
	}, []byte("after-at-new-path"))
	if err != nil {
		t.Fatalf("rename vs edit failed: %v", err)
	}
	if editedAtNew.PathNFC != "/docs/new-name.txt" || env.readAll(env.admin, "/docs/new-name.txt", 0) != "after-at-new-path" {
		t.Fatalf("expected edit applied at /docs/new-name.txt, got %+v", editedAtNew)
	}

	// 6. Rename vs. Rename (same entry_id moved to two paths) -> keep both; second flagged is_conflict=true!
	rr1, err := env.upload(env.device, drive.InitUploadRequest{Path: "/docs/rr-orig.txt", ClientMode: store.ClientModeSync}, []byte("rr-content"))
	if err != nil {
		t.Fatalf("upload rr-orig: %v", err)
	}
	if _, err := env.drive.Move(ctx, env.admin, drive.MoveRequest{EntryID: rr1.EntryID, SourcePath: "/docs/rr-orig.txt", DestPath: "/docs/rr-a.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("first rename: %v", err)
	}
	rrSecond, err := env.drive.Move(ctx, env.device, drive.MoveRequest{EntryID: rr1.EntryID, SourcePath: "/docs/rr-orig.txt", DestPath: "/docs/rr-b.txt"}, "127.0.0.1")
	if err != nil {
		t.Fatalf("second rename: %v", err)
	}
	if rrSecond.PathNFC != "/docs/rr-b.txt" || !rrSecond.IsConflict {
		t.Fatalf("expected second rename at /docs/rr-b.txt with is_conflict=true, got %+v", rrSecond)
	}
	if env.readAll(env.admin, "/docs/rr-a.txt", 0) != "rr-content" || env.readAll(env.admin, "/docs/rr-b.txt", 0) != "rr-content" {
		t.Fatalf("expected both renamed copies to preserve content")
	}

	// 7. Folder deleted vs. child added/edited -> folder survives containing added/edited child; sibling stays in trash!
	if _, err := env.upload(env.admin, drive.InitUploadRequest{Path: "/proj/keep.txt"}, []byte("keep")); err != nil {
		t.Fatalf("upload /proj/keep.txt: %v", err)
	}
	if _, err := env.upload(env.admin, drive.InitUploadRequest{Path: "/proj/stay-deleted.txt"}, []byte("gone")); err != nil {
		t.Fatalf("upload /proj/stay-deleted.txt: %v", err)
	}
	if _, err := env.drive.Delete(ctx, env.admin, drive.DeleteRequest{Path: "/proj"}, "127.0.0.1"); err != nil {
		t.Fatalf("delete /proj: %v", err)
	}
	// Child added into deleted folder /proj:
	if _, err := env.upload(env.admin, drive.InitUploadRequest{Path: "/proj/new-child.txt"}, []byte("alive")); err != nil {
		t.Fatalf("add child to deleted folder: %v", err)
	}
	listing, err := env.drive.ListEntries(ctx, env.admin, "/proj", "", 50, "127.0.0.1")
	if err != nil {
		t.Fatalf("ListEntries /proj: %v", err)
	}
	if len(listing.Entries) != 1 || listing.Entries[0].PathNFC != "/proj/new-child.txt" {
		t.Fatalf("expected only /proj/new-child.txt live in /proj (unaffected siblings stay in trash), got %+v", listing.Entries)
	}

	// 8. Trash restore into occupied path -> 409 unless target_path provided; force_conflict_copy rejected.
	tr1, err := env.upload(env.admin, drive.InitUploadRequest{Path: "/docs/trash-me.txt"}, []byte("original"))
	if err != nil {
		t.Fatalf("upload trash-me: %v", err)
	}
	if _, err := env.drive.Delete(ctx, env.admin, drive.DeleteRequest{Path: "/docs/trash-me.txt"}, "127.0.0.1"); err != nil {
		t.Fatalf("delete trash-me: %v", err)
	}
	if _, err := env.upload(env.admin, drive.InitUploadRequest{Path: "/docs/trash-me.txt"}, []byte("occupant")); err != nil {
		t.Fatalf("upload occupant: %v", err)
	}
	if _, err := env.drive.RestoreFile(ctx, env.admin, drive.RestoreFileRequest{EntryID: tr1.EntryID, ForceConflictCopy: true}, "127.0.0.1"); !errors.Is(err, drive.ErrInvalidRequest) {
		t.Fatalf("expected ErrInvalidRequest for force_conflict_copy on restore, got %v", err)
	}
	if _, err := env.drive.RestoreFile(ctx, env.admin, drive.RestoreFileRequest{EntryID: tr1.EntryID}, "127.0.0.1"); !errors.Is(err, drive.ErrConflict) {
		t.Fatalf("expected ErrConflict when restoring to occupied path, got %v", err)
	}
	restoredAlt, err := env.drive.RestoreFile(ctx, env.admin, drive.RestoreFileRequest{EntryID: tr1.EntryID, TargetPath: "/docs/restored-alt.txt"}, "127.0.0.1")
	if err != nil {
		t.Fatalf("restore with target_path: %v", err)
	}
	if env.readAll(env.admin, restoredAlt.PathNFC, 0) != "original" {
		t.Fatalf("expected restored original content")
	}
}

func TestSearchPermissionFilterBeforeLimitAndAsyncIndexer(t *testing.T) {
	env := newT05Env(t)
	ctx := context.Background()

	// Upload 5 secret files and 3 public files all containing "quasar_token_xyz".
	for i := 1; i <= 5; i++ {
		if _, err := env.upload(env.admin, drive.InitUploadRequest{
			Path: "/secret/s" + string(rune('0'+i)) + ".txt",
		}, []byte("confidential quasar_token_xyz payload")); err != nil {
			t.Fatalf("upload secret %d: %v", i, err)
		}
	}
	for i := 1; i <= 3; i++ {
		if _, err := env.upload(env.admin, drive.InitUploadRequest{
			Path: "/public/p" + string(rune('0'+i)) + ".txt",
		}, []byte("open quasar_token_xyz payload")); err != nil {
			t.Fatalf("upload public %d: %v", i, err)
		}
	}
	// Upload a binary file (contains NUL byte) in /public: filename indexed, content skipped.
	if _, err := env.upload(env.admin, drive.InitUploadRequest{
		Path: "/public/binary_quasar_bin.dat",
	}, []byte{0x00, 0x01, 'b', 'i', 'n', 's', 'e', 'c', 'r', 'e', 't'}); err != nil {
		t.Fatalf("upload binary: %v", err)
	}

	if err := env.drive.Indexer().WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	// Member (restricted to /public) searches with limit=2:
	// MUST return 2 full /public results on page 1 (NOT 0 or short page!) and 1 on page 2.
	page1, err := env.drive.Search(ctx, env.member, "quasar_token_xyz", "", "", 2, "127.0.0.1")
	if err != nil {
		t.Fatalf("Search page1: %v", err)
	}
	if len(page1.Results) != 2 {
		t.Fatalf("expected full page of 2 public results (no short page from secret files), got %d", len(page1.Results))
	}
	if page1.NextCursor == "" {
		t.Fatalf("expected next_cursor on page 1")
	}
	for _, r := range page1.Results {
		if !strings.HasPrefix(r.PathNFC, "/public/") {
			t.Fatalf("secret path leaked into member search: %q", r.PathNFC)
		}
	}

	page2, err := env.drive.Search(ctx, env.member, "quasar_token_xyz", "", page1.NextCursor, 2, "127.0.0.1")
	if err != nil {
		t.Fatalf("Search page2: %v", err)
	}
	if len(page2.Results) != 1 || page2.NextCursor != "" {
		t.Fatalf("expected 1 result and empty next_cursor on page 2, got %d (cursor=%q)", len(page2.Results), page2.NextCursor)
	}

	// Binary file: found by filename, NOT by NUL-containing binary content.
	byName, err := env.drive.Search(ctx, env.member, "binary_quasar_bin", "", "", 10, "127.0.0.1")
	if err != nil || len(byName.Results) != 1 {
		t.Fatalf("expected binary file to be found by filename, got %d (err=%v)", len(byName.Results), err)
	}
	byContent, err := env.drive.Search(ctx, env.member, "binsecret", "", "", 10, "127.0.0.1")
	if err != nil || len(byContent.Results) != 0 {
		t.Fatalf("expected binary file content to be skipped by FTS indexer, got %d", len(byContent.Results))
	}
}

func TestGC24hGraceLiveProtectionAndConcurrentUploadRace(t *testing.T) {
	env := newT05Env(t)
	ctx := context.Background()

	// Create rev 1 (chunk A) and rev 2 (chunk B) for /docs/gc.txt.
	dataA := []byte("chunk-A-old-revision-data")
	sumA := sha256.Sum256(dataA)
	hashA := hex.EncodeToString(sumA[:])

	dataB := []byte("chunk-B-live-revision-data")
	sumB := sha256.Sum256(dataB)
	hashB := hex.EncodeToString(sumB[:])

	m1, err := env.upload(env.admin, drive.InitUploadRequest{Path: "/docs/gc.txt"}, dataA)
	if err != nil {
		t.Fatalf("upload rev 1: %v", err)
	}
	r1 := m1.Revision
	if _, err := env.upload(env.admin, drive.InitUploadRequest{Path: "/docs/gc.txt", ExpectedRevision: &r1}, dataB); err != nil {
		t.Fatalf("upload rev 2: %v", err)
	}

	// Advance clock 95 days (> 90d retention).
	env.now = env.now.Add(95 * 24 * time.Hour)

	// Run GC: rev 1 pruned, chunk A marked, live rev 2 (chunk B) NEVER pruned, chunk A NOT swept yet (0h < 24h grace).
	gc1, err := env.drive.RunGC(ctx, 24*time.Hour)
	if err != nil {
		t.Fatalf("RunGC 1: %v", err)
	}
	if gc1.Retention.PrunedRevisions != 1 || gc1.MarkedChunks != 1 || gc1.SweptChunks != 0 {
		t.Fatalf("unexpected GC 1 stats: %+v", gc1)
	}
	if ok, _ := env.blobs.HasChunk(ctx, hashA); !ok {
		t.Fatalf("chunk A must NOT be deleted before 24h grace period")
	}
	if ok, _ := env.blobs.HasChunk(ctx, hashB); !ok {
		t.Fatalf("live chunk B must NEVER be deleted")
	}

	// Advance clock 25 hours (> 24h grace), BUT start an active upload session referencing chunk A (GC race!).
	env.now = env.now.Add(25 * time.Hour)
	if _, err := env.drive.InitUpload(ctx, env.admin, drive.InitUploadRequest{
		Path:        "/docs/race-ref.txt",
		TotalSize:   int64(len(dataA)),
		ChunkHashes: []string{hashA},
	}, "127.0.0.1"); err != nil {
		t.Fatalf("InitUpload race: %v", err)
	}

	gcRace, err := env.drive.RunGC(ctx, 24*time.Hour)
	if err != nil {
		t.Fatalf("RunGC race: %v", err)
	}
	if gcRace.SweptChunks != 0 {
		t.Fatalf("expected 0 swept chunks while active upload session references chunk A, got %d", gcRace.SweptChunks)
	}
	if ok, _ := env.blobs.HasChunk(ctx, hashA); !ok {
		t.Fatalf("chunk A was deleted despite active upload session reference!")
	}

	// Expire the abandoned upload session (> 24h), re-mark chunk A, wait 24h grace, then sweep!
	env.now = env.now.Add(25 * time.Hour)
	if _, err := env.drive.RunGC(ctx, 24*time.Hour); err != nil {
		t.Fatalf("RunGC expire+mark: %v", err)
	}
	env.now = env.now.Add(25 * time.Hour)
	gcFinal, err := env.drive.RunGC(ctx, 24*time.Hour)
	if err != nil {
		t.Fatalf("RunGC final sweep: %v", err)
	}
	if gcFinal.SweptChunks != 1 {
		t.Fatalf("expected chunk A to be swept after 24h grace with no refs, got %+v", gcFinal)
	}
	if ok, _ := env.blobs.HasChunk(ctx, hashA); ok {
		t.Fatalf("chunk A blob should be unlinked after sweep")
	}
	// Live rev 2 is still readable even at > 140 days old!
	if got := env.readAll(env.admin, "/docs/gc.txt", 0); got != string(dataB) {
		t.Fatalf("live file corrupted or pruned: %q", got)
	}
}

func TestBackupRestoreLocalS3CorruptionAndInstanceRotation(t *testing.T) {
	env := newT05Env(t)
	ctx := context.Background()

	if _, err := env.upload(env.admin, drive.InitUploadRequest{Path: "/docs/important.txt"}, []byte("backup-payload-123")); err != nil {
		t.Fatalf("upload: %v", err)
	}

	backupDir := filepath.Join(t.TempDir(), "backup-1")
	manifest, err := env.drive.Backup(ctx, backupDir)
	if err != nil {
		t.Fatalf("Backup local: %v", err)
	}
	if manifest.ChunkCount != 1 {
		t.Fatalf("expected 1 chunk in manifest, got %d", manifest.ChunkCount)
	}

	// 1. Restore to a fresh local data dir and verify instance_id rotation + content.
	restoredDir := filepath.Join(t.TempDir(), "restored-local")
	restoredBlobs, err := blobs.NewLocalStore(restoredDir, blobs.LocalOptions{
		ReservePolicy: blobs.ReservePolicy{Percent: 0, MinBytes: 0, MaxBytes: 0},
	})
	if err != nil {
		t.Fatalf("NewLocalStore restored: %v", err)
	}
	res, err := drive.RestoreBackup(ctx, backupDir, restoredDir, restoredBlobs)
	if err != nil {
		t.Fatalf("RestoreBackup local: %v", err)
	}
	if res.NewInstanceID == "" || res.NewInstanceID == res.OldInstanceID {
		t.Fatalf("expected instance_id rotation, old=%q new=%q", res.OldInstanceID, res.NewInstanceID)
	}

	// Verify restored hub rejects old instance_id with ErrResyncRequired!
	restoredStore, err := store.Open(ctx, filepath.Join(restoredDir, "onno.db"))
	if err != nil {
		t.Fatalf("open restored store: %v", err)
	}
	defer func() { _ = restoredStore.Close() }()
	if _, _, err := restoredStore.CheckChangesCursor(ctx, 0, res.OldInstanceID); !errors.Is(err, store.ErrResyncRequired) {
		t.Fatalf("expected ErrResyncRequired for stale instance_id after restore, got %v", err)
	}

	// 2. Restore into an S3-backed blob store and backup again from S3!
	s3Srv := newInMemoryS3Server()
	defer s3Srv.Close()
	s3Store, err := blobs.NewS3Store(blobs.S3Config{
		Endpoint:        s3Srv.URL,
		Region:          "us-east-1",
		Bucket:          "onno-test",
		AccessKeyID:     "AKIA",
		SecretAccessKey: "SECRET",
		PathStyle:       true,
		CacheDir:        filepath.Join(t.TempDir(), "s3-cache"),
		CacheMaxBytes:   16 << 20,
		ReservePolicy:   blobs.ReservePolicy{Percent: 0, MinBytes: 0, MaxBytes: 0},
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	s3DataDir := filepath.Join(t.TempDir(), "restored-s3")
	if _, err := drive.RestoreBackup(ctx, backupDir, s3DataDir, s3Store); err != nil {
		t.Fatalf("RestoreBackup to S3: %v", err)
	}
	s3DB, err := store.Open(ctx, filepath.Join(s3DataDir, "onno.db"))
	if err != nil {
		t.Fatalf("open s3 db: %v", err)
	}
	defer func() { _ = s3DB.Close() }()
	s3Drv := drive.NewService(s3DB, s3Store, auth.NewService(s3DB, auth.Options{}), drive.Options{})
	defer s3Drv.Close()
	s3BackupDir := filepath.Join(t.TempDir(), "backup-from-s3")
	s3Manifest, err := s3Drv.Backup(ctx, s3BackupDir)
	if err != nil {
		t.Fatalf("Backup from S3: %v", err)
	}
	if s3Manifest.ChunkCount != 1 {
		t.Fatalf("expected 1 chunk in S3 backup, got %d", s3Manifest.ChunkCount)
	}

	// 3. Tamper with a chunk byte in backupDir -> RestoreBackup MUST reject with ErrBackupCorrupted.
	chunkHash := manifest.Chunks[0].ChunkHash
	chunkPath := filepath.Join(backupDir, "blobs", chunkHash[:2], chunkHash)
	rawChunk, err := os.ReadFile(chunkPath)
	if err != nil {
		t.Fatalf("read backup chunk: %v", err)
	}
	rawChunk[0] ^= 0xFF
	if err := os.WriteFile(chunkPath, rawChunk, 0o600); err != nil {
		t.Fatalf("tamper backup chunk: %v", err)
	}
	badTarget := filepath.Join(t.TempDir(), "should-fail")
	badBlobs, _ := blobs.NewLocalStore(badTarget, blobs.LocalOptions{ReservePolicy: blobs.ReservePolicy{}})
	if _, err := drive.RestoreBackup(ctx, backupDir, badTarget, badBlobs); !errors.Is(err, drive.ErrBackupCorrupted) {
		t.Fatalf("expected ErrBackupCorrupted on tampered chunk, got %v", err)
	}
}

func newInMemoryS3Server() *httptest.Server {
	var mu sync.RWMutex
	objects := make(map[string][]byte)
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.URL.Path
		switch r.Method {
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[key] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			mu.RLock()
			data, ok := objects[key]
			mu.RUnlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodHead:
			mu.RLock()
			_, ok := objects[key]
			mu.RUnlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodDelete:
			mu.Lock()
			delete(objects, key)
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
}
