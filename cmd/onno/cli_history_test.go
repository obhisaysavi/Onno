package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

func TestCLISearchHistoryRestoreResolveAndBackupRestore(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	st, err := store.Open(ctx, filepath.Join(dataDir, "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	bs, err := blobs.NewLocalStore(dataDir, blobs.LocalOptions{
		ReservePolicy: blobs.ReservePolicy{Percent: 0, MinBytes: 0, MaxBytes: 0},
	})
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}
	authSvc := auth.NewService(st, auth.Options{})
	code, _, err := authSvc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("InitSetupCode: %v", err)
	}
	adminUser, sess, err := authSvc.SetupAdmin(ctx, code, "alice", "StrongAdminPass123!", "127.0.0.1")
	if err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}
	adminP := &auth.Principal{User: *adminUser, IsSession: true, SessionID: sess.SessionID, CSRFToken: sess.CSRFToken}
	_, rawTok, err := authSvc.CreateToken(ctx, adminP, auth.CreateTokenRequest{
		Label:     "cli",
		TokenType: store.TokenTypeAPI,
		ActorType: store.ActorTypePerson,
		ActorName: "alice",
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		ListenAddr: "127.0.0.1:0",
		DataDir:    dataDir,
		BlobStore:  bs,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())

	// Put v1 and v2 via CLI.
	tmpFile := filepath.Join(t.TempDir(), "notes.txt")
	_ = os.WriteFile(tmpFile, []byte("version one nebula_keyword"), 0o600)
	var out, errBuf bytes.Buffer
	if rc := run([]string{"put", "--url", ts.URL, "--token", rawTok, tmpFile, "/docs/notes.txt"}, &out, &errBuf); rc != 0 {
		t.Fatalf("put v1 failed: %s", errBuf.String())
	}

	_ = os.WriteFile(tmpFile, []byte("version two updated"), 0o600)
	out.Reset()
	errBuf.Reset()
	if rc := run([]string{"put", "--url", ts.URL, "--token", rawTok, "--expected-revision", "1", tmpFile, "/docs/notes.txt"}, &out, &errBuf); rc != 0 {
		t.Fatalf("put v2 failed: %s", errBuf.String())
	}

	// Create a conflict copy via --force-conflict-copy with stale rev 1.
	_ = os.WriteFile(tmpFile, []byte("conflict copy"), 0o600)
	out.Reset()
	errBuf.Reset()
	if rc := run([]string{"put", "--url", ts.URL, "--token", rawTok, "--expected-revision", "1", "--force-conflict-copy", tmpFile, "/docs/notes.txt"}, &out, &errBuf); rc != 0 {
		t.Fatalf("put conflict copy failed: %s", errBuf.String())
	}
	conflictPath := strings.Fields(out.String())[0]

	if err := srv.Drive().Indexer().WaitIdle(ctx); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	// 1. onno search
	out.Reset()
	errBuf.Reset()
	if rc := run([]string{"search", "--url", ts.URL, "--token", rawTok, "notes"}, &out, &errBuf); rc != 0 {
		t.Fatalf("search failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "/docs/notes.txt") {
		t.Fatalf("expected /docs/notes.txt in search output: %s", out.String())
	}

	// 2. onno history
	out.Reset()
	errBuf.Reset()
	if rc := run([]string{"history", "--url", ts.URL, "--token", rawTok, "/docs/notes.txt"}, &out, &errBuf); rc != 0 {
		t.Fatalf("history failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "r2") || !strings.Contains(out.String(), "r1") {
		t.Fatalf("expected r2 and r1 in history output: %s", out.String())
	}

	// 3. onno restore-file
	out.Reset()
	errBuf.Reset()
	if rc := run([]string{"restore-file", "--url", ts.URL, "--token", rawTok, "--expected-revision", "2", "/docs/notes.txt", "1"}, &out, &errBuf); rc != 0 {
		t.Fatalf("restore-file failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "rev 3") {
		t.Fatalf("expected rev 3 in restore-file output: %s", out.String())
	}

	// 4. onno resolve
	out.Reset()
	errBuf.Reset()
	if rc := run([]string{"resolve", "--url", ts.URL, "--token", rawTok, conflictPath}, &out, &errBuf); rc != 0 {
		t.Fatalf("resolve failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "resolved conflict") {
		t.Fatalf("expected resolved conflict message: %s", out.String())
	}

	// Close server/store before offline CLI backup/restore test.
	ts.Close()
	srv.Drive().Close()
	_ = st.Close()

	// 5. onno backup + onno restore
	backupDir := filepath.Join(t.TempDir(), "bak")
	out.Reset()
	errBuf.Reset()
	if rc := run([]string{"backup", "--data-dir", dataDir, backupDir}, &out, &errBuf); rc != 0 {
		t.Fatalf("backup failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "backup written to") {
		t.Fatalf("unexpected backup output: %s", out.String())
	}

	restoredDir := filepath.Join(t.TempDir(), "restored")
	out.Reset()
	errBuf.Reset()
	if rc := run([]string{"restore", "--data-dir", restoredDir, backupDir}, &out, &errBuf); rc != 0 {
		t.Fatalf("restore failed (%d): %s", rc, errBuf.String())
	}
	if !strings.Contains(out.String(), "rotated instance_id") {
		t.Fatalf("unexpected restore output: %s", out.String())
	}
}
