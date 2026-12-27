package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/onno-drive/onno/internal/updater"
)

func TestCLIHubAndMountInstallService(t *testing.T) {
	tmp := t.TempDir()
	svcDir := filepath.Join(tmp, "services")
	dataDir := filepath.Join(tmp, "hub-data")

	var out, errBuf bytes.Buffer
	code := run([]string{
		"hub", "install-service",
		"--listen", "127.0.0.1:9443",
		"--data-dir", dataDir,
		"--service-dir", svcDir,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("hub install-service exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Installed Onno hub auto-start service") {
		t.Fatalf("unexpected stdout: %s", out.String())
	}

	// Register mount service via `onno mount <mp> --install-service`.
	out.Reset()
	errBuf.Reset()
	mp := filepath.Join(tmp, "OnnoDrive")
	code = run([]string{
		"mount", mp,
		"--install-service",
		"--service-dir", svcDir,
		"--state-dir", filepath.Join(tmp, "mount-state"),
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("mount --install-service exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Installed Onno mount auto-start service") {
		t.Fatalf("unexpected stdout: %s", out.String())
	}

	// Uninstall hub service cleanly.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"hub", "uninstall-service", "--service-dir", svcDir}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("hub uninstall-service exit=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Removed Onno hub auto-start service") {
		t.Fatalf("unexpected stdout: %s", out.String())
	}
}

func TestCLIUpgradeAndUninstall(t *testing.T) {
	tmp := t.TempDir()
	relDir := filepath.Join(tmp, "release")
	svcDir := filepath.Join(tmp, "services")
	dataDir := filepath.Join(tmp, "data")
	cfgDir := filepath.Join(tmp, "config")
	mountDir := filepath.Join(tmp, "mount")
	for _, d := range []string{relDir, svcDir, dataDir, cfgDir, mountDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	asset := updater.AssetName(runtime.GOOS, runtime.GOARCH)
	origPayload := []byte("old-binary-bytes")
	newPayload := []byte("new-binary-bytes-v2")
	sum := sha256.Sum256(newPayload)
	validHex := hex.EncodeToString(sum[:])

	if err := os.WriteFile(filepath.Join(relDir, asset), newPayload, 0o644); err != nil {
		t.Fatalf("write asset: %v", err)
	}
	if err := os.WriteFile(filepath.Join(relDir, "SHA256SUMS"), []byte(fmt.Sprintf("%s  %s\n", validHex, asset)), 0o644); err != nil {
		t.Fatalf("write SHA256SUMS: %v", err)
	}

	binPath := filepath.Join(tmp, "onno-test-bin")
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}
	if err := os.WriteFile(binPath, origPayload, 0o755); err != nil {
		t.Fatalf("write orig bin: %v", err)
	}

	fileURL := "file:///" + filepath.ToSlash(relDir)
	if runtime.GOOS != "windows" {
		fileURL = "file://" + filepath.ToSlash(relDir)
	}

	// Valid upgrade succeeds.
	var out, errBuf bytes.Buffer
	code := run([]string{
		"upgrade",
		"--release-url", fileURL,
		"--binary-path", binPath,
		"--service-dir", svcDir,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("upgrade exit=%d stderr=%s", code, errBuf.String())
	}
	got, err := os.ReadFile(binPath)
	if err != nil || string(got) != string(newPayload) {
		t.Fatalf("upgraded binary mismatch: got %q, err=%v", string(got), err)
	}

	// Tamper SHA256SUMS -> upgrade must fail and keep binary intact.
	if err := os.WriteFile(filepath.Join(relDir, "SHA256SUMS"), []byte(strings.Repeat("0", 64)+"  "+asset+"\n"), 0o644); err != nil {
		t.Fatalf("tamper SHA256SUMS: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"upgrade",
		"--release-url", fileURL,
		"--binary-path", binPath,
		"--service-dir", svcDir,
	}, &out, &errBuf)
	if code == 0 {
		t.Fatalf("expected non-zero exit on tampered checksum")
	}
	got, _ = os.ReadFile(binPath)
	if string(got) != string(newPayload) {
		t.Fatalf("binary modified on failed upgrade!")
	}

	// Uninstall without --purge-data preserves user data.
	sentinel := filepath.Join(dataDir, "keep-me.txt")
	if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"uninstall",
		"--service-dir", svcDir,
		"--data-dir", dataDir,
		"--config-dir", cfgDir,
		"--mount-state-dir", mountDir,
		"--binary-path", binPath,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("uninstall exit=%d stderr=%s", code, errBuf.String())
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("expected user data preserved: %v", err)
	}

	// Uninstall with --purge-data deletes data directory.
	out.Reset()
	errBuf.Reset()
	code = run([]string{
		"uninstall",
		"--purge-data",
		"--service-dir", svcDir,
		"--data-dir", dataDir,
		"--config-dir", cfgDir,
		"--mount-state-dir", mountDir,
		"--binary-path", binPath,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("uninstall --purge-data exit=%d stderr=%s", code, errBuf.String())
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("expected dataDir purged, stat err=%v", err)
	}
}

func TestCLIHealthcheck(t *testing.T) {
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer okSrv.Close()

	var out, errBuf bytes.Buffer
	if code := run([]string{"healthcheck", "--url", okSrv.URL}, &out, &errBuf); code != 0 {
		t.Fatalf("healthcheck 200 exit=%d stderr=%s", code, errBuf.String())
	}

	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer failSrv.Close()

	out.Reset()
	errBuf.Reset()
	if code := run([]string{"healthcheck", "--url", failSrv.URL}, &out, &errBuf); code == 0 {
		t.Fatalf("expected non-zero exit on 503 healthcheck")
	}

	// Self-signed loopback HTTPS healthcheck succeeds with --insecure.
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer tlsSrv.Close()

	out.Reset()
	errBuf.Reset()
	if code := run([]string{"healthcheck", "--url", tlsSrv.URL, "--insecure"}, &out, &errBuf); code != 0 {
		t.Fatalf("healthcheck --insecure loopback TLS exit=%d stderr=%s", code, errBuf.String())
	}

	// --insecure MUST be refused for non-loopback targets.
	out.Reset()
	errBuf.Reset()
	if code := run([]string{"healthcheck", "--url", "https://192.168.1.10:8443/api/v1/health", "--insecure"}, &out, &errBuf); code == 0 {
		t.Fatalf("expected --insecure to be refused on non-loopback URL")
	}
}
