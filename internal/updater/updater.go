// Package updater implements SHA-256 verified self-upgrade (`onno upgrade`) and
// clean uninstall (`onno uninstall`) preserving user data by default.
package updater

import (
	"bufio"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/onno-drive/onno/internal/mountfs"
	"github.com/onno-drive/onno/internal/service"
)

// DefaultReleaseBaseURL is the default GitHub Releases download prefix for Onno binaries.
const DefaultReleaseBaseURL = "https://github.com/obhisaysavi/Onno/releases/latest/download"

// ErrChecksumMismatch is returned when the downloaded binary's SHA-256 does not match SHA256SUMS.
var ErrChecksumMismatch = errors.New("updater: SHA-256 checksum mismatch (binary not replaced)")

// ErrAssetNotFound is returned when SHA256SUMS does not contain an entry for the target OS/arch.
var ErrAssetNotFound = errors.New("updater: target asset not found in SHA256SUMS")

// UpgradeOptions configures an Upgrade run.
type UpgradeOptions struct {
	CurrentVersion string
	TargetVersion  string
	ReleaseBaseURL string
	BinaryPath     string
	GOOS           string
	GOARCH         string
	HTTPClient     *http.Client
	ServiceManager *service.Manager
}

// UpgradeResult summarizes a completed Upgrade operation.
type UpgradeResult struct {
	AssetName         string   `json:"asset_name"`
	SHA256            string   `json:"sha256"`
	BinaryPath        string   `json:"binary_path"`
	PreviousBackup    string   `json:"previous_backup,omitempty"`
	RestartedServices []string `json:"restarted_services,omitempty"`
}

// AssetName returns the canonical Onno release binary filename for goos/goarch.
func AssetName(goos, goarch string) string {
	name := fmt.Sprintf("onno-%s-%s", goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// ParseSHA256Sums parses a standard SHA256SUMS file (`<64-hex>  <filename>`) into a filename->sha256 map.
func ParseSHA256Sums(r io.Reader) (map[string]string, error) {
	sums := make(map[string]string)
	scanner := bufio.NewScanner(r)
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return nil, fmt.Errorf("updater: malformed SHA256SUMS line %d", lineNum)
		}
		digest := strings.ToLower(fields[0])
		if len(digest) != 64 {
			return nil, fmt.Errorf("updater: invalid SHA-256 digest length on line %d", lineNum)
		}
		if _, err := hex.DecodeString(digest); err != nil {
			return nil, fmt.Errorf("updater: invalid hex digest on line %d: %w", lineNum, err)
		}
		filename := strings.TrimPrefix(fields[1], "*")
		filename = filepath.Base(filename)
		sums[filename] = digest
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("updater: read SHA256SUMS: %w", err)
	}
	return sums, nil
}

// Upgrade downloads the target Onno binary, verifies its SHA-256 checksum against SHA256SUMS,
// atomically replaces BinaryPath, and restarts any installed Onno services.
// If checksum verification fails, the existing binary is never modified.
func Upgrade(ctx context.Context, opts UpgradeOptions) (*UpgradeResult, error) {
	goos := strings.TrimSpace(opts.GOOS)
	if goos == "" {
		goos = runtime.GOOS
	}
	goarch := strings.TrimSpace(opts.GOARCH)
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	binPath := strings.TrimSpace(opts.BinaryPath)
	if binPath == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("updater: resolve executable: %w", err)
		}
		binPath = exe
	}
	baseURL := resolveReleaseBaseURL(opts.ReleaseBaseURL, opts.TargetVersion)
	client := opts.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Minute}
	}

	asset := AssetName(goos, goarch)
	sumsRC, err := openResource(ctx, client, joinResourceURL(baseURL, "SHA256SUMS"))
	if err != nil {
		return nil, fmt.Errorf("updater: fetch SHA256SUMS: %w", err)
	}
	sums, parseErr := ParseSHA256Sums(sumsRC)
	_ = sumsRC.Close()
	if parseErr != nil {
		return nil, parseErr
	}

	expectedHash, ok := sums[asset]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrAssetNotFound, asset)
	}

	binDir := filepath.Dir(binPath)
	if err := os.MkdirAll(binDir, 0o750); err != nil {
		return nil, fmt.Errorf("updater: ensure binary directory: %w", err)
	}
	tmpFile, err := os.CreateTemp(binDir, ".onno-upgrade-*.tmp")
	if err != nil {
		return nil, fmt.Errorf("updater: create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	binRC, err := openResource(ctx, client, joinResourceURL(baseURL, asset))
	if err != nil {
		_ = tmpFile.Close()
		return nil, fmt.Errorf("updater: fetch %s: %w", asset, err)
	}

	hasher := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmpFile, hasher), binRC); err != nil {
		_ = binRC.Close()
		_ = tmpFile.Close()
		return nil, fmt.Errorf("updater: download %s: %w", asset, err)
	}
	_ = binRC.Close()
	if err := tmpFile.Close(); err != nil {
		return nil, fmt.Errorf("updater: close temp binary: %w", err)
	}

	actualHash := hex.EncodeToString(hasher.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) != 1 {
		return nil, fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, expectedHash, actualHash)
	}

	if goos != "windows" {
		if err := os.Chmod(tmpPath, 0o755); err != nil { //nolint:gosec // executable binary requires execute permission.
			return nil, fmt.Errorf("updater: chmod binary: %w", err)
		}
	}

	backupPath, err := atomicSwapBinary(tmpPath, binPath, goos)
	if err != nil {
		return nil, fmt.Errorf("updater: replace binary: %w", err)
	}
	cleanupTmp = false

	res := &UpgradeResult{
		AssetName:      asset,
		SHA256:         actualHash,
		BinaryPath:     binPath,
		PreviousBackup: backupPath,
	}

	if opts.ServiceManager != nil {
		installed, err := opts.ServiceManager.ListInstalled(ctx)
		if err == nil {
			for _, st := range installed {
				if err := opts.ServiceManager.Restart(ctx, st.Role); err == nil {
					res.RestartedServices = append(res.RestartedServices, string(st.Role))
				}
			}
		}
	}
	return res, nil
}

func atomicSwapBinary(tmpPath, targetPath, goos string) (string, error) {
	if goos != "windows" {
		if err := os.Rename(tmpPath, targetPath); err != nil {
			return "", err
		}
		return "", nil
	}

	// On Windows, a running .exe cannot be overwritten in-place, but it can be renamed aside.
	oldPath := targetPath + ".old"
	_ = os.Remove(oldPath)

	hadExisting := false
	if _, err := os.Stat(targetPath); err == nil {
		hadExisting = true
		if err := os.Rename(targetPath, oldPath); err != nil {
			return "", fmt.Errorf("rename existing binary aside: %w", err)
		}
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		if hadExisting {
			_ = os.Rename(oldPath, targetPath)
		}
		return "", err
	}
	if hadExisting {
		// Best-effort cleanup of .old; if locked by running process, leave it safely aside.
		if err := os.Remove(oldPath); err != nil {
			return oldPath, nil
		}
	}
	return "", nil
}

// UninstallOptions configures an Uninstall run.
type UninstallOptions struct {
	BinaryPath     string
	DataDir        string
	ConfigDir      string
	MountStateDir  string
	PurgeData      bool
	ServiceManager *service.Manager
	ListMountsFn   func(stateDir string) ([]mountfs.MountRecord, error)
	UnmountFn      func(mountpoint, stateDir string) error
}

// UninstallResult summarizes what Uninstall removed or preserved.
type UninstallResult struct {
	RemovedServices []string `json:"removed_services,omitempty"`
	Unmounted       []string `json:"unmounted,omitempty"`
	RemovedBinary   bool     `json:"removed_binary"`
	BinaryMovedOld  string   `json:"binary_moved_old,omitempty"`
	DataPreserved   bool     `json:"data_preserved"`
	PurgedDirs      []string `json:"purged_dirs,omitempty"`
}

// Uninstall stops and removes registered services, unmounts active drives, removes the binary,
// and preserves user data/config unless PurgeData is explicitly true.
func Uninstall(ctx context.Context, opts UninstallOptions) (*UninstallResult, error) {
	res := &UninstallResult{
		DataPreserved: !opts.PurgeData,
	}

	// Pre-validate all purge targets BEFORE stopping services, unmounting drives, or deleting binaries
	// so a rejected purge target produces zero destructive side effects.
	var purgeTargets []string
	if opts.PurgeData {
		seen := make(map[string]bool)
		for _, dir := range []string{opts.DataDir, opts.ConfigDir, opts.MountStateDir} {
			cleaned := strings.TrimSpace(dir)
			if cleaned == "" {
				continue
			}
			abs, err := filepath.Abs(cleaned)
			if err != nil {
				return res, fmt.Errorf("updater: resolve purge path %q: %w", cleaned, err)
			}
			key := abs
			if runtime.GOOS == "windows" {
				key = strings.ToLower(abs)
			}
			if seen[key] {
				continue
			}
			seen[key] = true
			if err := validateSafePurgeDir(abs); err != nil {
				return res, err
			}
			purgeTargets = append(purgeTargets, abs)
		}
	}

	if opts.ServiceManager != nil {
		for _, role := range service.AllRoles {
			removed, err := opts.ServiceManager.Uninstall(ctx, role)
			if err != nil {
				return res, fmt.Errorf("updater: uninstall service %s: %w", role, err)
			}
			if removed {
				res.RemovedServices = append(res.RemovedServices, string(role))
			}
		}
	}

	listMounts := opts.ListMountsFn
	if listMounts == nil {
		listMounts = mountfs.ListMounts
	}
	unmountFn := opts.UnmountFn
	if unmountFn == nil {
		unmountFn = mountfs.Unmount
	}
	mountStateDir := strings.TrimSpace(opts.MountStateDir)
	if mountStateDir != "" {
		mounts, err := listMounts(mountStateDir)
		if err != nil {
			return res, fmt.Errorf("updater: list mounts: %w", err)
		}
		for _, m := range mounts {
			if err := unmountFn(m.Mountpoint, mountStateDir); err != nil {
				return res, fmt.Errorf("updater: unmount %q: %w", m.Mountpoint, err)
			}
			res.Unmounted = append(res.Unmounted, m.Mountpoint)
		}
	}

	if binPath := strings.TrimSpace(opts.BinaryPath); binPath != "" {
		_ = os.Remove(binPath + ".old")
		if err := os.Remove(binPath); err == nil {
			res.RemovedBinary = true
		} else if !os.IsNotExist(err) {
			// On Windows, a running binary cannot be unlinked directly; rename aside.
			oldPath := binPath + ".old"
			if renameErr := os.Rename(binPath, oldPath); renameErr == nil {
				res.RemovedBinary = true
				res.BinaryMovedOld = oldPath
			} else {
				return res, fmt.Errorf("updater: remove binary %q: %w", binPath, err)
			}
		}
	}

	if opts.PurgeData {
		for _, abs := range purgeTargets {
			if _, err := os.Stat(abs); err == nil {
				if err := os.RemoveAll(abs); err != nil {
					return res, fmt.Errorf("updater: purge %q: %w", abs, err)
				}
				res.PurgedDirs = append(res.PurgedDirs, abs)
			}
		}
	}

	return res, nil
}

func validateSafePurgeDir(abs string) error {
	cleaned := filepath.Clean(abs)
	if cleaned == string(filepath.Separator) || cleaned == "." || cleaned == filepath.VolumeName(cleaned)+string(filepath.Separator) {
		return fmt.Errorf("updater: refusing to purge root directory %q", cleaned)
	}
	samePath := func(a, b string) bool {
		if runtime.GOOS == "windows" {
			return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
		}
		return filepath.Clean(a) == filepath.Clean(b)
	}
	if home, err := os.UserHomeDir(); err == nil && samePath(home, cleaned) {
		return fmt.Errorf("updater: refusing to purge user home directory %q", cleaned)
	}
	if runtime.GOOS == "windows" {
		if profile := strings.TrimSpace(os.Getenv("USERPROFILE")); profile != "" && samePath(profile, cleaned) {
			return fmt.Errorf("updater: refusing to purge user profile directory %q", cleaned)
		}
	}
	return nil
}

func resolveReleaseBaseURL(baseURL, version string) string {
	base := strings.TrimSpace(baseURL)
	if base != "" {
		return strings.TrimRight(base, "/")
	}
	ver := strings.TrimSpace(version)
	if ver != "" && ver != "latest" {
		if !strings.HasPrefix(ver, "v") {
			ver = "v" + ver
		}
		return "https://github.com/obhisaysavi/Onno/releases/download/" + ver
	}
	return DefaultReleaseBaseURL
}

func joinResourceURL(base, name string) string {
	return strings.TrimRight(base, "/") + "/" + name
}

func openResource(ctx context.Context, client *http.Client, rawURL string) (io.ReadCloser, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	switch u.Scheme {
	case "file":
		localPath, err := fileURLToPath(u)
		if err != nil {
			return nil, err
		}
		return os.Open(localPath) //nolint:gosec // explicit file:// release URL for local verification/offline upgrade.
	case "http", "https":
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("HTTP %d for %s", resp.StatusCode, rawURL)
		}
		return resp.Body, nil
	default:
		return nil, fmt.Errorf("unsupported URL scheme %q (expected https, http, or file)", u.Scheme)
	}
}

func fileURLToPath(u *url.URL) (string, error) {
	p := u.Path
	if runtime.GOOS == "windows" {
		// Handle file:///C:/path/to/file
		if len(p) >= 3 && p[0] == '/' && p[2] == ':' {
			p = p[1:]
		}
	}
	p = filepath.FromSlash(p)
	if strings.TrimSpace(p) == "" {
		return "", errors.New("empty file:// URL path")
	}
	return p, nil
}
