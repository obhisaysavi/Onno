package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/onno-drive/onno/internal/mountfs"
	"github.com/onno-drive/onno/internal/service"
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestUpgradeHTTPValidAndTampered(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	asset := AssetName(runtime.GOOS, runtime.GOARCH)
	origContent := []byte("original-onno-binary-v0.1.0")
	newContent := []byte("upgraded-onno-binary-v0.2.0-verified")
	validHash := sha256Hex(newContent)

	serveTampered := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%s  %s\n", validHash, asset)
		case "/" + asset:
			if serveTampered {
				_, _ = w.Write([]byte("TAMPERED-MALICIOUS-BINARY"))
				return
			}
			_, _ = w.Write(newContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	binPath := filepath.Join(tmp, "onno")
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}
	if err := os.WriteFile(binPath, origContent, 0o755); err != nil {
		t.Fatalf("write original binary: %v", err)
	}

	// 1. Tampered binary MUST fail with ErrChecksumMismatch and NEVER modify original binary.
	serveTampered = true
	_, err := Upgrade(ctx, UpgradeOptions{
		ReleaseBaseURL: srv.URL,
		BinaryPath:     binPath,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
	})
	if !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}
	gotAfterTamper, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read binary after tamper: %v", err)
	}
	if string(gotAfterTamper) != string(origContent) {
		t.Fatalf("original binary was modified on checksum mismatch! got %q", string(gotAfterTamper))
	}

	// 2. Valid binary succeeds and restarts installed services.
	svcDir := filepath.Join(tmp, "services")
	mgr, err := service.NewManager(service.ManagerOptions{ServiceRoot: svcDir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := mgr.Install(ctx, service.Spec{Role: service.RoleHub, BinaryPath: binPath, Args: []string{"hub"}}); err != nil {
		t.Fatalf("install hub service: %v", err)
	}

	serveTampered = false
	res, err := Upgrade(ctx, UpgradeOptions{
		ReleaseBaseURL: srv.URL,
		BinaryPath:     binPath,
		GOOS:           runtime.GOOS,
		GOARCH:         runtime.GOARCH,
		ServiceManager: mgr,
	})
	if err != nil {
		t.Fatalf("valid Upgrade failed: %v", err)
	}
	if res.SHA256 != validHash {
		t.Fatalf("SHA256 = %s, want %s", res.SHA256, validHash)
	}
	if len(res.RestartedServices) != 1 || res.RestartedServices[0] != "hub" {
		t.Fatalf("expected hub restarted, got %+v", res.RestartedServices)
	}
	gotAfterUpgrade, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatalf("read upgraded binary: %v", err)
	}
	if string(gotAfterUpgrade) != string(newContent) {
		t.Fatalf("upgraded binary content mismatch: got %q", string(gotAfterUpgrade))
	}
}

func TestUpgradeFileURL(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	relDir := filepath.Join(tmp, "release")
	if err := os.MkdirAll(relDir, 0o755); err != nil {
		t.Fatalf("mkdir release: %v", err)
	}

	asset := AssetName("linux", "amd64")
	payload := []byte("linux-amd64-binary-payload")
	if err := os.WriteFile(filepath.Join(relDir, asset), payload, 0o644); err != nil {
		t.Fatalf("write asset: %v", err)
	}
	sums := fmt.Sprintf("%s  %s\n", sha256Hex(payload), asset)
	if err := os.WriteFile(filepath.Join(relDir, "SHA256SUMS"), []byte(sums), 0o644); err != nil {
		t.Fatalf("write SHA256SUMS: %v", err)
	}

	binPath := filepath.Join(tmp, "bin", "onno")
	fileURL := "file:///" + filepath.ToSlash(relDir)
	if runtime.GOOS != "windows" {
		fileURL = "file://" + filepath.ToSlash(relDir)
	}

	res, err := Upgrade(ctx, UpgradeOptions{
		ReleaseBaseURL: fileURL,
		BinaryPath:     binPath,
		GOOS:           "linux",
		GOARCH:         "amd64",
	})
	if err != nil {
		t.Fatalf("file:// Upgrade failed: %v", err)
	}
	if res.AssetName != asset {
		t.Fatalf("AssetName = %s, want %s", res.AssetName, asset)
	}
	got, err := os.ReadFile(binPath)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("binary mismatch: got %q, err=%v", string(got), err)
	}
}

func TestUninstallPreservesDataByDefaultAndPurgesOnFlag(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	svcDir := filepath.Join(tmp, "services")
	dataDir := filepath.Join(tmp, "data")
	configDir := filepath.Join(tmp, "config")
	mountDir := filepath.Join(tmp, "mount-state")
	binPath := filepath.Join(tmp, "onno.exe")

	for _, d := range []string{dataDir, configDir, mountDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	dataSentinel := filepath.Join(dataDir, "onno.db")
	cfgSentinel := filepath.Join(configDir, "config.json")
	if err := os.WriteFile(dataSentinel, []byte("precious-user-data"), 0o600); err != nil {
		t.Fatalf("write data sentinel: %v", err)
	}
	if err := os.WriteFile(cfgSentinel, []byte(`{"hub":"https://hub.local"}`), 0o600); err != nil {
		t.Fatalf("write cfg sentinel: %v", err)
	}
	if err := os.WriteFile(binPath, []byte("binary"), 0o755); err != nil {
		t.Fatalf("write bin: %v", err)
	}

	mgr, err := service.NewManager(service.ManagerOptions{ServiceRoot: svcDir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := mgr.Install(ctx, service.Spec{Role: service.RoleSync, BinaryPath: binPath, Args: []string{"sync"}}); err != nil {
		t.Fatalf("install sync service: %v", err)
	}

	var unmounted []string
	res, err := Uninstall(ctx, UninstallOptions{
		BinaryPath:     binPath,
		DataDir:        dataDir,
		ConfigDir:      configDir,
		MountStateDir:  mountDir,
		PurgeData:      false,
		ServiceManager: mgr,
		ListMountsFn: func(_ string) ([]mountfs.MountRecord, error) {
			return []mountfs.MountRecord{{Mountpoint: filepath.Join(tmp, "OnnoDrive")}}, nil
		},
		UnmountFn: func(mp, _ string) error {
			unmounted = append(unmounted, mp)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Uninstall (preserve): %v", err)
	}
	if !res.DataPreserved || !res.RemovedBinary || len(res.RemovedServices) != 1 || len(unmounted) != 1 {
		t.Fatalf("unexpected Uninstall result: %+v unmounted=%v", res, unmounted)
	}
	if _, err := os.Stat(binPath); !os.IsNotExist(err) {
		t.Fatalf("expected binary removed, stat err=%v", err)
	}
	// User data MUST still exist!
	if _, err := os.Stat(dataSentinel); err != nil {
		t.Fatalf("user data was deleted without --purge-data: %v", err)
	}
	if _, err := os.Stat(cfgSentinel); err != nil {
		t.Fatalf("user config was deleted without --purge-data: %v", err)
	}

	// Now run with PurgeData: true.
	res2, err := Uninstall(ctx, UninstallOptions{
		DataDir:        dataDir,
		ConfigDir:      configDir,
		MountStateDir:  mountDir,
		PurgeData:      true,
		ServiceManager: mgr,
		ListMountsFn:   func(_ string) ([]mountfs.MountRecord, error) { return nil, nil },
	})
	if err != nil {
		t.Fatalf("Uninstall (purge): %v", err)
	}
	if res2.DataPreserved || len(res2.PurgedDirs) != 3 {
		t.Fatalf("unexpected purge result: %+v", res2)
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("expected dataDir purged, stat err=%v", err)
	}
}

func TestUninstallPurgePreValidationAndCaseFold(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()

	svcDir := filepath.Join(tmp, "services")
	binPath := filepath.Join(tmp, "onno-keep.exe")
	if err := os.WriteFile(binPath, []byte("keep-binary"), 0o755); err != nil {
		t.Fatalf("write bin: %v", err)
	}

	mgr, err := service.NewManager(service.ManagerOptions{ServiceRoot: svcDir})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	svcPath, err := mgr.Install(ctx, service.Spec{Role: service.RoleHub, BinaryPath: binPath, Args: []string{"hub"}})
	if err != nil {
		t.Fatalf("install hub service: %v", err)
	}

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir: %v", err)
	}
	unsafeTarget := home
	if runtime.GOOS == "windows" {
		// Flip case to verify case-insensitive rejection on Windows.
		if strings.ToUpper(home) != home {
			unsafeTarget = strings.ToUpper(home)
		} else {
			unsafeTarget = strings.ToLower(home)
		}
	}

	unmountCalled := false
	_, err = Uninstall(ctx, UninstallOptions{
		BinaryPath:     binPath,
		DataDir:        unsafeTarget,
		MountStateDir:  filepath.Join(tmp, "mount-state"),
		PurgeData:      true,
		ServiceManager: mgr,
		ListMountsFn: func(_ string) ([]mountfs.MountRecord, error) {
			return []mountfs.MountRecord{{Mountpoint: filepath.Join(tmp, "OnnoDrive")}}, nil
		},
		UnmountFn: func(_, _ string) error {
			unmountCalled = true
			return nil
		},
	})
	if err == nil {
		t.Fatalf("expected Uninstall to reject unsafe purge dir %q", unsafeTarget)
	}
	if unmountCalled {
		t.Fatal("UnmountFn was called despite invalid purge target")
	}
	if _, err := os.Stat(binPath); err != nil {
		t.Fatalf("BinaryPath was deleted despite rejected purge target: %v", err)
	}
	if _, err := os.Stat(svcPath); err != nil {
		t.Fatalf("Service definition was deleted despite rejected purge target: %v", err)
	}
}
