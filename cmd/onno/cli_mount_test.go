package main

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/mountfs"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/internal/syncengine"
)

func TestCLIMountUsageAndUnmountRegistry(t *testing.T) {
	// Missing mountpoint returns usage exit code 2.
	var stdout, stderr bytes.Buffer
	if code := run([]string{"mount"}, &stdout, &stderr); code != 2 {
		t.Fatalf("onno mount without args: want exit 2, got %d (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "Usage: onno mount") {
		t.Fatalf("expected mount usage message, got %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"unmount"}, &stdout, &stderr); code != 2 {
		t.Fatalf("onno unmount without args: want exit 2, got %d", code)
	}

	// Unmounting an unregistered mountpoint returns exit 1 with clear error.
	stateDir := t.TempDir()
	mp := filepath.Join(t.TempDir(), "drive")
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"unmount", mp, "--state-dir", stateDir}, &stdout, &stderr); code != 1 {
		t.Fatalf("onno unmount unknown: want exit 1, got %d", code)
	}

	// Register a mount record (using current PID so Unmount won't signal another process) and verify `onno unmount` cleans it up.
	if err := mountfs.RegisterMount(stateDir, mountfs.MountRecord{
		Mountpoint: mp,
		PID:        os.Getpid(),
		StateDir:   stateDir,
		Driver:     "test-driver",
		StartedAt:  time.Now().UTC(),
	}); err != nil {
		t.Fatalf("RegisterMount: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"unmount", mp, "--state-dir", stateDir}, &stdout, &stderr); code != 0 {
		t.Fatalf("onno unmount registered: want exit 0, got %d (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Unmounted") {
		t.Fatalf("expected Unmounted confirmation, got %q", stdout.String())
	}

	remaining, err := mountfs.ListMounts(stateDir)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected empty mount registry after onno unmount, got len=%d err=%v", len(remaining), err)
	}
}

func TestCLIMountActionableErrorWithoutDriver(t *testing.T) {
	if mountfs.ProbeDriver().Available {
		t.Skip("host OS mount driver is installed; skipping unavailable-driver CLI test")
	}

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
		t.Fatalf("InitSetupCode: %v", err)
	}
	admin, _, err := authSvc.SetupAdmin(ctx, setupCode, "alice", "super-secret-password-123", "127.0.0.1")
	if err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}
	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           "0.1.0-test",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dataDir,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	hs := httptest.NewServer(srv.Handler())
	defer hs.Close()

	_, rawCode, err := authSvc.CreateConnectCode(ctx, &auth.Principal{User: *admin, IsSession: true}, "cli-mount-dev", []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateConnectCode: %v", err)
	}

	clientDir := t.TempDir()
	cfgPath := filepath.Join(clientDir, "client.json")
	if _, err := syncengine.Connect(ctx, syncengine.ConnectOptions{
		HubURL:     hs.URL,
		Code:       rawCode,
		ConfigPath: cfgPath,
		SyncDir:    filepath.Join(clientDir, "sync"),
	}); err != nil {
		t.Fatalf("Connect: %v", err)
	}

	var stdout, stderr bytes.Buffer
	mp := filepath.Join(t.TempDir(), "mnt")
	code := run([]string{
		"mount", mp,
		"--config", cfgPath,
		"--state-dir", filepath.Join(clientDir, "mount-state"),
		"--cache-max-bytes", "1048576",
	}, &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 when OS mount driver absent, got %d (stderr=%s)", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "OS mount driver unavailable") {
		t.Fatalf("expected actionable driver-unavailable error, got %q", stderr.String())
	}
}
