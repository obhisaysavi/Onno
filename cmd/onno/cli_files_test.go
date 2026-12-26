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

func TestCLIFilesEndToEnd(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer func() { _ = st.Close() }()

	authSvc := auth.NewService(st, auth.Options{MaxConcurrentHashes: 2})
	setupCode, _, err := authSvc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("InitSetupCode: %v", err)
	}
	adminUser, _, err := authSvc.SetupAdmin(ctx, setupCode, "admin", "StrongCLIPassword!2026", "127.0.0.1")
	if err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}
	adminP := &auth.Principal{User: *adminUser, IsSession: true}
	_, rawToken, err := authSvc.CreateToken(ctx, adminP, auth.CreateTokenRequest{
		Label:     "cli",
		TokenType: store.TokenTypeAPI,
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}

	bs, err := blobs.NewLocalStore(dataDir, blobs.LocalOptions{
		DiskSpaceFn: func(string) (blobs.DiskStats, error) {
			return blobs.DiskStats{TotalBytes: 100 << 30, FreeBytes: 50 << 30}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		DataDir:           dataDir,
		AllowInsecureHTTP: true,
		BlobStore:         bs,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	t.Setenv("ONNO_URL", ts.URL)
	t.Setenv("ONNO_TOKEN", rawToken)

	// Prepare a multi-chunk (> 4 MiB) local file to prove streaming chunked CLI put & get.
	workDir := t.TempDir()
	srcPath := filepath.Join(workDir, "multi.bin")
	payload := append(bytes.Repeat([]byte("X"), blobs.MaxChunkSize), bytes.Repeat([]byte("Y"), 64*1024)...)
	if err := os.WriteFile(srcPath, payload, 0o600); err != nil {
		t.Fatalf("write src: %v", err)
	}

	var out, errBuf bytes.Buffer
	// 1. onno put --create-only
	if code := run([]string{"put", "--create-only", srcPath, "/cli/multi.bin"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno put failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "/cli/multi.bin") {
		t.Fatalf("unexpected put output: %q", out.String())
	}

	// 2. onno put --create-only again MUST fail with non-zero exit code (409 Conflict).
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"put", "--create-only", srcPath, "/cli/multi.bin"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit code on create-only conflict")
	}

	// 3. onno ls /cli
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"ls", "/cli"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno ls failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "/cli/multi.bin") {
		t.Fatalf("expected /cli/multi.bin in ls output: %q", out.String())
	}

	// 4. onno get /cli/multi.bin <dstPath>
	dstPath := filepath.Join(workDir, "downloaded.bin")
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"get", "/cli/multi.bin", dstPath}, &out, &errBuf); code != 0 {
		t.Fatalf("onno get failed (%d): %s", code, errBuf.String())
	}
	gotBytes, err := os.ReadFile(dstPath)
	if err != nil {
		t.Fatalf("read downloaded: %v", err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("downloaded bytes differ from uploaded payload (len %d vs %d)", len(gotBytes), len(payload))
	}

	// 5. onno mv /cli/multi.bin /cli/renamed.bin
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"mv", "/cli/multi.bin", "/cli/renamed.bin"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno mv failed (%d): %s", code, errBuf.String())
	}

	// 6. onno rm /cli/renamed.bin
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"rm", "/cli/renamed.bin"}, &out, &errBuf); code != 0 {
		t.Fatalf("onno rm failed (%d): %s", code, errBuf.String())
	}

	// 7. onno get on deleted file MUST return non-zero exit code.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"get", "/cli/renamed.bin", filepath.Join(workDir, "missing.bin")}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit code on missing file")
	}
}
