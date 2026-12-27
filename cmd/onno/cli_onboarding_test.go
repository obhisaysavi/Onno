package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

func TestConnectActionableErrorsAndSelfSignedPinFlow(t *testing.T) {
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
		t.Fatalf("init setup code: %v", err)
	}
	adminUser, _, err := authSvc.SetupAdmin(ctx, setupCode, "alice", "correct-horse-battery-staple", "127.0.0.1")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:    "0.1.0-test",
		ListenAddr: "0.0.0.0:8443",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	tlsCert, fp, err := httpapi.EnsureSelfSignedCert(filepath.Join(dataDir, "certs"), nil)
	if err != nil {
		t.Fatalf("EnsureSelfSignedCert: %v", err)
	}
	if fp != srv.TLSFingerprintSHA256() {
		t.Fatalf("fingerprint mismatch: %q vs %q", fp, srv.TLSFingerprintSHA256())
	}

	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS12,
		Certificates: []tls.Certificate{tlsCert},
	}
	ts.StartTLS()
	defer ts.Close()

	prin := &auth.Principal{User: *adminUser, IsSession: true}
	_, rawCode, err := authSvc.CreateConnectCode(ctx, prin, "Device-2", []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateConnectCode: %v", err)
	}

	cfgPath := filepath.Join(t.TempDir(), "client.json")
	syncDir := filepath.Join(t.TempDir(), "Onno")

	// 1. Connecting without --pin to self-signed HTTPS hub fails with an actionable hint mentioning --pin.
	var out1, err1 bytes.Buffer
	rc1 := runConnect([]string{ts.URL, "--code", rawCode, "--config", cfgPath, "--sync-dir", syncDir}, &out1, &err1)
	if rc1 == 0 {
		t.Fatalf("expected connect without --pin to fail on self-signed cert")
	}
	if !strings.Contains(err1.String(), "--pin") {
		t.Fatalf("expected actionable --pin hint in stderr, got: %s", err1.String())
	}

	// 2. Connecting WITH --pin <sha256> from hub succeeds cleanly on the first try!
	var out2, err2 bytes.Buffer
	rc2 := runConnect([]string{ts.URL, "--code", rawCode, "--pin", fp, "--config", cfgPath, "--sync-dir", syncDir}, &out2, &err2)
	if rc2 != 0 {
		t.Fatalf("expected connect with --pin to succeed, rc=%d stderr=%s", rc2, err2.String())
	}
	if !strings.Contains(out2.String(), `Connected device "Device-2"`) || !strings.Contains(out2.String(), "onno sync") {
		t.Fatalf("unexpected connect stdout: %s", out2.String())
	}

	// 3. Verify formatConnectError gives actionable localhost hint on connection refused.
	hint := formatConnectError("https://127.0.0.1:1", "", errString("dial tcp 127.0.0.1:1: connectex: connection refused"))
	if !strings.Contains(hint, "0.0.0.0:8443") || !strings.Contains(hint, "THIS machine") {
		t.Fatalf("expected localhost hint, got: %s", hint)
	}
}

type errString string

func (e errString) Error() string { return string(e) }
