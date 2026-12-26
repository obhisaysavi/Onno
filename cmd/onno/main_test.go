package main

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/web"
)

func TestCLIHelpAndVersion(t *testing.T) {
	t.Run("version flag", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"--version"}, &out, &errOut)
		if code != 0 {
			t.Fatalf("expected exit 0, got %d (stderr=%q)", code, errOut.String())
		}
		if !strings.HasPrefix(out.String(), "onno ") {
			t.Fatalf("expected version prefix 'onno ', got %q", out.String())
		}
	})

	t.Run("help flag", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"--help"}, &out, &errOut)
		if code != 0 {
			t.Fatalf("expected exit 0, got %d", code)
		}
		if !strings.Contains(out.String(), "Usage:") {
			t.Fatalf("expected usage text in help output, got %q", out.String())
		}
	})

	t.Run("unknown command returns non-zero", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"does-not-exist"}, &out, &errOut)
		if code == 0 {
			t.Fatalf("expected non-zero exit for unknown command")
		}
	})
}

func TestCLIAdminResetPassword(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	dbPath := filepath.Join(dataDir, "onno.db")

	st, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	svc := auth.NewService(st, auth.Options{MaxConcurrentHashes: 2})
	setupCode, _, err := svc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("InitSetupCode: %v", err)
	}
	_, sess, err := svc.SetupAdmin(ctx, setupCode, "admin", "InitialPassword!123", "127.0.0.1")
	if err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}
	_ = st.Close()

	var out, errOut bytes.Buffer
	code := run([]string{"admin", "reset-password", "--data-dir", dataDir, "--password", "RecoveredPassword!456"}, &out, &errOut)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr=%q)", code, errOut.String())
	}

	st2, err := store.Open(ctx, dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = st2.Close() }()
	svc2 := auth.NewService(st2, auth.Options{MaxConcurrentHashes: 2})

	// Old session must be invalidated.
	if _, err := svc2.AuthenticateSession(ctx, sess.RawToken); err == nil {
		t.Fatalf("expected old session to be revoked after CLI password reset")
	}
	// New password must work.
	if _, _, err := svc2.Login(ctx, "admin", "RecoveredPassword!456", "127.0.0.1"); err != nil {
		t.Fatalf("expected login with recovered password to succeed: %v", err)
	}
}

func TestEmbeddedWebDistContainsIndexHTML(t *testing.T) {
	data, err := fs.ReadFile(web.DistFS, "dist/index.html")
	if err != nil {
		t.Fatalf("expected embedded dist/index.html: %v", err)
	}
	if !strings.Contains(string(data), "<div id=\"root\">") {
		t.Fatalf("embedded dist/index.html missing root mount point")
	}
}

func TestOpenAPIContractValidBase(t *testing.T) {
	specPath := filepath.Join("..", "..", "openapi.yaml")
	raw, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("failed to read openapi.yaml: %v", err)
	}
	content := string(raw)
	required := []string{
		"openapi: 3.1.0",
		"title: Onno Hub HTTP API",
		"name: Apache-2.0",
		"/health:",
		"/setup:",
		"/auth/login:",
		"/auth/logout:",
		"/auth/change-password:",
		"/invites:",
		"/invites/accept:",
		"/connect-codes:",
		"/connect-codes/exchange:",
		"/tokens:",
		"/tokens/{id}:",
		"/admin/settings:",
		"/admin/users:",
		"/audit:",
		"ErrorResponse:",
	}
	for _, needle := range required {
		if !strings.Contains(content, needle) {
			t.Errorf("openapi.yaml missing required section %q", needle)
		}
	}
}
