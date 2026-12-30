package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/internal/syncengine"
)

func TestCLIPlugAndPlayTwoPCSyncMCPAndCloudBackupRestore(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	hostDataDir := filepath.Join(tmp, "host", "data")
	hostCfgPath := filepath.Join(tmp, "host", "client.json")
	hostSyncDir := filepath.Join(tmp, "host", "sync")
	pcBCfgPath := filepath.Join(tmp, "pcb", "client.json")
	pcBSyncDir := filepath.Join(tmp, "pcb", "sync")

	// 1. Run `onno setup` (idempotent, no-open, no-service, no-start since we mount an httptest server).
	var out, errBuf bytes.Buffer
	if code := run([]string{
		"setup", "--data-dir", hostDataDir, "--config", hostCfgPath, "--sync-dir", hostSyncDir,
		"--no-open", "--no-service", "--no-start", "--json",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("onno setup failed (%d): %s", code, errBuf.String())
	}
	// Re-running `onno setup` is idempotent and keeps the same token_id.
	cfg1, err := syncengine.LoadConfig(hostCfgPath, nil)
	if err != nil {
		t.Fatalf("load host config: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{
		"setup", "--data-dir", hostDataDir, "--config", hostCfgPath, "--sync-dir", hostSyncDir,
		"--no-open", "--no-service", "--no-start", "--json",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("second onno setup failed (%d): %s", code, errBuf.String())
	}
	cfg2, _ := syncengine.LoadConfig(hostCfgPath, nil)
	if cfg1.TokenID != cfg2.TokenID {
		t.Fatalf("re-running onno setup changed owner token (%s != %s)", cfg1.TokenID, cfg2.TokenID)
	}

	// Start live HTTP hub backed by hostDataDir.
	st, err := store.Open(ctx, filepath.Join(hostDataDir, "onno.db"))
	if err != nil {
		t.Fatalf("open host db: %v", err)
	}
	authSvc := auth.NewService(st, auth.Options{})
	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		ListenAddr:        "127.0.0.1:0",
		DataDir:           hostDataDir,
		LocalLoopbackHTTP: true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer func() {
		ts.Close()
		_ = st.Close()
	}()

	// Point host client config at live httptest server URL.
	cfg2.HubURL = ts.URL
	if err := syncengine.SaveConfig(hostCfgPath, cfg2, nil); err != nil {
		t.Fatalf("update host cfg url: %v", err)
	}

	// 2. Test `onno open --no-browser` mints a single-use login link.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"open", "--config", hostCfgPath, "--no-browser"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno open failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "login_code=") {
		t.Fatalf("expected login_code URL, got: %s", out.String())
	}

	// 3. Test auto-provisioned `onno mcp --agent OpenCode` over stdio (no manual token config!).
	mcpIn := strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}` + "\n" +
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_skill","arguments":{}}}` + "\n" +
			`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"write_file","arguments":{"path":"/from-opencode.md","content":"hello from opencode","create_only":true}}}` + "\n",
	)
	var mcpOut, mcpErr bytes.Buffer
	if code := runMCP([]string{"--config", hostCfgPath, "--agent", "OpenCode"}, mcpIn, &mcpOut, &mcpErr); code != 0 {
		t.Fatalf("onno mcp failed (%d): stderr=%s stdout=%s", code, mcpErr.String(), mcpOut.String())
	}
	if !strings.Contains(mcpOut.String(), "expected_revision") || !strings.Contains(mcpOut.String(), "from-opencode.md") {
		t.Fatalf("unexpected mcp stdio output: %s", mcpOut.String())
	}

	// 4. Two-PC invite -> join -> host approve -> two-way sync!
	out.Reset()
	errBuf.Reset()
	if code := run([]string{
		"invite", "--config", hostCfgPath, "--name", "PC-B", "--folder", "/", "--access", "write", "--json",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("onno invite failed (%d): %s", code, errBuf.String())
	}
	var invResp struct {
		Invite struct {
			ID string `json:"id"`
		} `json:"invite"`
		Code string `json:"code"`
	}
	if err := json.Unmarshal(out.Bytes(), &invResp); err != nil {
		t.Fatalf("unmarshal invite: %v", err)
	}

	joinDone := make(chan int, 1)
	var joinOut, joinErr bytes.Buffer
	go func() {
		joinDone <- run([]string{
			"join", ts.URL, "--code", invResp.Code, "--name", "PC-B-Laptop",
			"--config", pcBCfgPath, "--sync-dir", pcBSyncDir, "--yes", "--timeout", "15",
		}, &joinOut, &joinErr)
	}()

	// Wait until invite reaches pending_approval, then host approves via CLI.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var listOut, listErr bytes.Buffer
		_ = run([]string{"invites", "list", "--config", hostCfgPath, "--json"}, &listOut, &listErr)
		if strings.Contains(listOut.String(), "pending_approval") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"invites", "approve", "--config", hostCfgPath, invResp.Invite.ID}, &out, &errBuf); code != 0 {
		t.Fatalf("onno invites approve failed (%d): %s", code, errBuf.String())
	}

	if code := <-joinDone; code != 0 {
		t.Fatalf("onno join failed (%d): stdout=%s stderr=%s", code, joinOut.String(), joinErr.String())
	}

	// PC-B syncs down `/from-opencode.md`, writes `/from-pcb.txt`, syncs up; Host syncs down `/from-pcb.txt`.
	if code := run([]string{"sync", "--config", pcBCfgPath, "--once"}, &bytes.Buffer{}, &errBuf); code != 0 {
		t.Fatalf("PC-B first sync failed (%d): %s", code, errBuf.String())
	}
	gotOnPCB, err := os.ReadFile(filepath.Join(pcBSyncDir, "from-opencode.md"))
	if err != nil || string(gotOnPCB) != "hello from opencode" {
		t.Fatalf("PC-B missing host file: err=%v content=%q", err, string(gotOnPCB))
	}
	if err := os.WriteFile(filepath.Join(pcBSyncDir, "from-pcb.txt"), []byte("hello from PC-B"), 0o600); err != nil {
		t.Fatalf("write PC-B file: %v", err)
	}
	if code := run([]string{"sync", "--config", pcBCfgPath, "--once"}, &bytes.Buffer{}, &errBuf); code != 0 {
		t.Fatalf("PC-B second sync failed (%d): %s", code, errBuf.String())
	}
	var hostSyncOut bytes.Buffer
	if code := run([]string{"sync", "--config", hostCfgPath, "--once"}, &hostSyncOut, &errBuf); code != 0 {
		t.Fatalf("Host sync failed (%d): %s", code, errBuf.String())
	}
	gotOnHost, err := os.ReadFile(filepath.Join(hostSyncDir, "from-pcb.txt"))
	if err != nil || string(gotOnHost) != "hello from PC-B" {
		entries, _ := os.ReadDir(hostSyncDir)
		t.Fatalf("Host missing PC-B file (syncOut=%q cfgSyncDir=%q entries=%v): err=%v content=%q", hostSyncOut.String(), cfg2.SyncDir, entries, err, string(gotOnHost))
	}

	// 5. Cloud-synced folder backup & restore verification.
	cloudFolder := filepath.Join(tmp, "Google Drive", "Backups", "onno-backup")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"backup", "--data-dir", hostDataDir, cloudFolder}, &out, &errBuf); code != 0 {
		t.Fatalf("onno backup to cloud folder failed (%d): %s", code, errBuf.String())
	}
	restoredDataDir := filepath.Join(tmp, "restored-data")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"restore", "--data-dir", restoredDataDir, cloudFolder}, &out, &errBuf); code != 0 {
		t.Fatalf("onno restore from cloud folder failed (%d): %s", code, errBuf.String())
	}
	origMeta, _ := st.GetHubMeta(ctx)
	restoredStore, err := store.Open(ctx, filepath.Join(restoredDataDir, "onno.db"))
	if err != nil {
		t.Fatalf("open restored db: %v", err)
	}
	defer func() { _ = restoredStore.Close() }()
	restoredMeta, err := restoredStore.GetHubMeta(ctx)
	if err != nil {
		t.Fatalf("restored hub meta: %v", err)
	}
	if restoredMeta.InstanceID == origMeta.InstanceID {
		t.Fatalf("restore must rotate instance_id")
	}
	fileCount, err := restoredStore.CountLiveFiles(ctx)
	if err != nil || fileCount < 2 {
		t.Fatalf("expected >= 2 restored files, got %d (err=%v)", fileCount, err)
	}
}

func TestInvitesRejectOutputGrammar(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	hostDataDir := filepath.Join(tmp, "host", "data")
	hostCfgPath := filepath.Join(tmp, "host", "client.json")
	hostSyncDir := filepath.Join(tmp, "host", "sync")

	var out, errBuf bytes.Buffer
	if code := run([]string{
		"setup", "--data-dir", hostDataDir, "--config", hostCfgPath, "--sync-dir", hostSyncDir,
		"--no-open", "--no-service", "--no-start", "--json",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("onno setup failed (%d): %s", code, errBuf.String())
	}

	st, err := store.Open(ctx, filepath.Join(hostDataDir, "onno.db"))
	if err != nil {
		t.Fatalf("open host db: %v", err)
	}
	defer func() { _ = st.Close() }()
	authSvc := auth.NewService(st, auth.Options{})
	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		ListenAddr:        "127.0.0.1:0",
		DataDir:           hostDataDir,
		LocalLoopbackHTTP: true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	cfg, err := syncengine.LoadConfig(hostCfgPath, nil)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cfg.HubURL = ts.URL
	if err := syncengine.SaveConfig(hostCfgPath, cfg, nil); err != nil {
		t.Fatalf("save config: %v", err)
	}

	out.Reset()
	errBuf.Reset()
	if code := run([]string{"invite", "--config", hostCfgPath, "--name", "RejectMe", "--folder", "/", "--access", "read", "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno invite failed (%d): %s", code, errBuf.String())
	}
	var invResp struct {
		Invite struct {
			ID string `json:"id"`
		} `json:"invite"`
	}
	if err := json.Unmarshal(out.Bytes(), &invResp); err != nil {
		t.Fatalf("unmarshal invite: %v", err)
	}

	out.Reset()
	errBuf.Reset()
	if code := run([]string{"invites", "reject", "--config", hostCfgPath, invResp.Invite.ID}, &out, &errBuf); code != 0 {
		t.Fatalf("onno invites reject failed (%d): %s", code, errBuf.String())
	}
	want := "Invite " + invResp.Invite.ID + " rejected."
	if strings.TrimSpace(out.String()) != want {
		t.Fatalf("got %q, want %q", strings.TrimSpace(out.String()), want)
	}
}

func TestStatusReportsSyncedIgnoredAndOfflineState(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	hostDataDir := filepath.Join(tmp, "host", "data")
	hostCfgPath := filepath.Join(tmp, "host", "client.json")
	hostSyncDir := filepath.Join(tmp, "host", "sync")

	var out, errBuf bytes.Buffer
	if code := run([]string{
		"setup", "--data-dir", hostDataDir, "--config", hostCfgPath, "--sync-dir", hostSyncDir,
		"--no-open", "--no-service", "--no-start", "--json",
	}, &out, &errBuf); code != 0 {
		t.Fatalf("onno setup failed (%d): %s", code, errBuf.String())
	}

	st, err := store.Open(ctx, filepath.Join(hostDataDir, "onno.db"))
	if err != nil {
		t.Fatalf("open host db: %v", err)
	}
	defer func() { _ = st.Close() }()
	authSvc := auth.NewService(st, auth.Options{})
	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		ListenAddr:        "127.0.0.1:0",
		DataDir:           hostDataDir,
		LocalLoopbackHTTP: true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())

	cfg, err := syncengine.LoadConfig(hostCfgPath, nil)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cfg.HubURL = ts.URL
	if err := syncengine.SaveConfig(hostCfgPath, cfg, nil); err != nil {
		t.Fatalf("save config: %v", err)
	}

	if err := os.MkdirAll(hostSyncDir, 0o755); err != nil {
		t.Fatalf("mkdir syncDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hostSyncDir, "hello.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatalf("write hello.txt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(hostSyncDir, ".DS_Store"), []byte("ignored"), 0o600); err != nil {
		t.Fatalf("write .DS_Store: %v", err)
	}

	// Sync passing --sync-dir equal to cfg.SyncDir (matching documented command).
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"sync", "--config", hostCfgPath, "--sync-dir", hostSyncDir, "--once"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno sync failed (%d): %s", code, errBuf.String())
	}

	// Query `onno status --json` while hub is online.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"status", "--config", hostCfgPath, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno status failed (%d): %s", code, errBuf.String())
	}
	var stOnline struct {
		HubRunning      bool   `json:"hub_running"`
		State           string `json:"state"`
		SyncedFileCount int    `json:"synced_file_count"`
		IgnoredCount    int    `json:"ignored_count"`
	}
	if err := json.Unmarshal(out.Bytes(), &stOnline); err != nil {
		t.Fatalf("unmarshal online status: %v", err)
	}
	if !stOnline.HubRunning || stOnline.State != "synced" || stOnline.SyncedFileCount != 1 || stOnline.IgnoredCount != 1 {
		t.Fatalf("unexpected online status: %+v", stOnline)
	}

	// Stop hub and verify `onno status --json` reports offline state.
	ts.Close()
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"status", "--config", hostCfgPath, "--json"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno status offline failed (%d): %s", code, errBuf.String())
	}
	var stOffline struct {
		HubRunning bool   `json:"hub_running"`
		State      string `json:"state"`
	}
	if err := json.Unmarshal(out.Bytes(), &stOffline); err != nil {
		t.Fatalf("unmarshal offline status: %v", err)
	}
	if stOffline.HubRunning || stOffline.State != "offline" {
		t.Fatalf("unexpected offline status: %+v", stOffline)
	}
}

func TestResolveHelpIncludesPathArgument(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := run([]string{"resolve", "--help"}, &out, &errBuf)
	if code != 2 {
		t.Fatalf("expected exit code 2 for --help, got %d", code)
	}
	if !strings.Contains(errBuf.String(), "Usage: onno resolve [flags] <remote-path>") {
		t.Fatalf("resolve --help missing positional path syntax; got:\n%s", errBuf.String())
	}
}
