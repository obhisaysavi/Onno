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
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

func TestCLIConnectSyncFoldersStatusIgnored(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	st, err := store.Open(ctx, filepath.Join(dataDir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	authSvc := auth.NewService(st, auth.Options{MaxConcurrentHashes: 2})
	setupCode, _, err := authSvc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("init setup: %v", err)
	}
	admin, _, err := authSvc.SetupAdmin(ctx, setupCode, "alice", "super-secret-password-123", "127.0.0.1")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	adminPrin := &auth.Principal{User: *admin, IsSession: true}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dataDir,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	_, rawCode, err := authSvc.CreateConnectCode(ctx, adminPrin, "cli-laptop", []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create connect code: %v", err)
	}

	clientDir := t.TempDir()
	syncDir := filepath.Join(clientDir, "Onno")
	cfgPath := filepath.Join(clientDir, "client.json")

	// 1. onno connect using documented positional-URL-first order: `onno connect <url> --code <code> ...`
	var out, errBuf bytes.Buffer
	code := run([]string{"connect", hs.URL, "--code", rawCode, "--sync-dir", syncDir, "--config", cfgPath}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("onno connect failed (%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Connected device") || strings.Contains(out.String(), rawCode) {
		t.Fatalf("unexpected connect output: %s", out.String())
	}

	// Create one synced file and one ignored file locally.
	if err := os.MkdirAll(filepath.Join(syncDir, "docs"), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(syncDir, "docs", "hello.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatalf("write hello: %v", err)
	}
	if err := os.WriteFile(filepath.Join(syncDir, "docs", "temp.tmp"), []byte("ignored"), 0o644); err != nil {
		t.Fatalf("write tmp: %v", err)
	}

	// 2. onno sync --once
	out.Reset()
	errBuf.Reset()
	code = run([]string{"sync", "--config", cfgPath, "--once"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("onno sync --once failed (%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
	if !strings.Contains(out.String(), "Sync complete") {
		t.Fatalf("unexpected sync output: %s", out.String())
	}

	// 3. onno sync folders add / list / remove
	out.Reset()
	errBuf.Reset()
	code = run([]string{"sync", "folders", "add", "--config", cfgPath, "/docs"}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "/docs") {
		t.Fatalf("onno sync folders add failed (%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run([]string{"sync", "folders", "list", "--config", cfgPath}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "/docs") {
		t.Fatalf("onno sync folders list failed (%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = run([]string{"sync", "folders", "remove", "--config", cfgPath, "/docs"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("onno sync folders remove failed (%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	// 4. onno status
	out.Reset()
	errBuf.Reset()
	code = run([]string{"status", "--config", cfgPath}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "State:") || !strings.Contains(out.String(), "cli-laptop") {
		t.Fatalf("onno status failed (%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}

	// 5. onno ignored
	out.Reset()
	errBuf.Reset()
	code = run([]string{"ignored", "--config", cfgPath}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "/docs/temp.tmp") {
		t.Fatalf("onno ignored failed (%d): stdout=%s stderr=%s", code, out.String(), errBuf.String())
	}
}
