package main

import (
	"context"
	"crypto/tls"
	"flag"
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
	"github.com/onno-drive/onno/internal/syncengine"
	"github.com/onno-drive/onno/internal/updater"
)

func runHubInstallService(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hub install-service", flag.ContinueOnError)
	fs.SetOutput(stderr)

	listen := fs.String("listen", "127.0.0.1:8443", "address to listen on (host:port)")
	dataDir := fs.String("data-dir", defaultDataDir(), "hub data directory")
	domain := fs.String("domain", "", "public domain name for automatic Let's Encrypt HTTPS")
	behindProxy := fs.Bool("behind-proxy", false, "run HTTP behind a trusted reverse proxy")
	trustedProxies := fs.String("trusted-proxies", "127.0.0.1/32,::1/128", "comma-separated CIDRs/IPs trusted for X-Forwarded-* headers")
	allowInsecure := fs.Bool("allow-insecure-http", false, "allow plaintext HTTP on non-loopback interfaces")
	serviceDir := fs.String("service-dir", "", "override OS service definition directory")
	systemWide := fs.Bool("system", false, "install system-wide Linux systemd unit (/etc/systemd/system)")
	binaryPath := fs.String("binary-path", "", "override onno binary path in service definition")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	mgr, err := service.NewManager(service.ManagerOptions{
		ServiceRoot: *serviceDir,
		SystemWide:  *systemWide,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno hub install-service: %v\n", err)
		return 1
	}

	hubArgs := []string{"hub", "--listen", *listen, "--data-dir", *dataDir}
	if strings.TrimSpace(*domain) != "" {
		hubArgs = append(hubArgs, "--domain", strings.TrimSpace(*domain))
	}
	if *behindProxy {
		hubArgs = append(hubArgs, "--behind-proxy", "--trusted-proxies", *trustedProxies)
	}
	if *allowInsecure {
		hubArgs = append(hubArgs, "--allow-insecure-http")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	path, err := mgr.Install(ctx, service.Spec{
		Role:       service.RoleHub,
		BinaryPath: *binaryPath,
		Args:       hubArgs,
		WorkDir:    *dataDir,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno hub install-service: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "Installed Onno hub auto-start service: %s\n", path)
	return 0
}

func runHubUninstallService(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("hub uninstall-service", flag.ContinueOnError)
	fs.SetOutput(stderr)

	serviceDir := fs.String("service-dir", "", "override OS service definition directory")
	systemWide := fs.Bool("system", false, "remove system-wide Linux systemd unit")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	mgr, err := service.NewManager(service.ManagerOptions{
		ServiceRoot: *serviceDir,
		SystemWide:  *systemWide,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno hub uninstall-service: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	removed, err := mgr.Uninstall(ctx, service.RoleHub)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno hub uninstall-service: %v\n", err)
		return 1
	}
	if removed {
		_, _ = fmt.Fprintln(stdout, "Removed Onno hub auto-start service.")
	} else {
		_, _ = fmt.Fprintln(stdout, "Onno hub service was not installed.")
	}
	return 0
}

func runUpgrade(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	fs.SetOutput(stderr)

	version := fs.String("version", "", "target release version (e.g. v0.2.0; defaults to latest)")
	releaseURL := fs.String("release-url", "", "override release base URL (supports https://, http://, file://)")
	binaryPath := fs.String("binary-path", "", "override path to binary to replace (defaults to current executable)")
	serviceDir := fs.String("service-dir", "", "override OS service definition directory")
	targetOS := fs.String("os", runtime.GOOS, "override target OS for asset selection")
	targetArch := fs.String("arch", runtime.GOARCH, "override target architecture for asset selection")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	mgr, err := service.NewManager(service.ManagerOptions{
		ServiceRoot: *serviceDir,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno upgrade: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	res, err := updater.Upgrade(ctx, updater.UpgradeOptions{
		CurrentVersion: Version,
		TargetVersion:  *version,
		ReleaseBaseURL: *releaseURL,
		BinaryPath:     *binaryPath,
		GOOS:           *targetOS,
		GOARCH:         *targetArch,
		ServiceManager: mgr,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno upgrade: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "Upgraded %s (SHA-256 verified: %s)\n", res.BinaryPath, res.SHA256)
	if len(res.RestartedServices) > 0 {
		_, _ = fmt.Fprintf(stdout, "Restarted services: %s\n", strings.Join(res.RestartedServices, ", "))
	}
	if res.PreviousBackup != "" {
		_, _ = fmt.Fprintf(stdout, "Previous binary moved to %s (will be removed on next run).\n", res.PreviousBackup)
	}
	return 0
}

func runUninstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(stderr)

	purgeData := fs.Bool("purge-data", false, "permanently delete hub data, client config, and mount cache (off by default)")
	serviceDir := fs.String("service-dir", "", "override OS service definition directory")
	dataDir := fs.String("data-dir", defaultDataDir(), "hub/client data directory")
	configDir := fs.String("config-dir", filepath.Dir(syncengine.DefaultConfigPath()), "client config directory")
	mountStateDir := fs.String("mount-state-dir", mountfs.DefaultMountStateDir(), "mount state directory")
	binaryPath := fs.String("binary-path", "", "override path to binary to remove (defaults to current executable)")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	bin := strings.TrimSpace(*binaryPath)
	if bin == "" {
		if exe, err := os.Executable(); err == nil {
			bin = exe
		}
	}

	mgr, err := service.NewManager(service.ManagerOptions{
		ServiceRoot: *serviceDir,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno uninstall: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	res, err := updater.Uninstall(ctx, updater.UninstallOptions{
		BinaryPath:     bin,
		DataDir:        *dataDir,
		ConfigDir:      *configDir,
		MountStateDir:  *mountStateDir,
		PurgeData:      *purgeData,
		ServiceManager: mgr,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno uninstall: %v\n", err)
		return 1
	}

	if len(res.RemovedServices) > 0 {
		_, _ = fmt.Fprintf(stdout, "Removed services: %s\n", strings.Join(res.RemovedServices, ", "))
	}
	if len(res.Unmounted) > 0 {
		_, _ = fmt.Fprintf(stdout, "Unmounted drives: %s\n", strings.Join(res.Unmounted, ", "))
	}
	if res.RemovedBinary {
		if res.BinaryMovedOld != "" {
			_, _ = fmt.Fprintf(stdout, "Binary moved aside to %s (delete after process exits).\n", res.BinaryMovedOld)
		} else {
			_, _ = fmt.Fprintf(stdout, "Removed binary: %s\n", bin)
		}
	}
	if res.DataPreserved {
		_, _ = fmt.Fprintln(stdout, "User data and config preserved. Pass --purge-data to delete them.")
	} else {
		_, _ = fmt.Fprintf(stdout, "Purged data directories: %s\n", strings.Join(res.PurgedDirs, ", "))
	}
	return 0
}

func runHealthcheck(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	fs.SetOutput(stderr)

	targetURL := fs.String("url", "https://127.0.0.1:8443/api/v1/health", "health endpoint URL")
	timeout := fs.Duration("timeout", 5*time.Second, "request timeout")
	insecure := fs.Bool("insecure", false, "skip TLS certificate verification for loopback self-signed healthchecks only")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, *targetURL, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno healthcheck: %v\n", err)
		return 1
	}
	client := &http.Client{Timeout: *timeout}
	if *insecure {
		u, uerr := url.Parse(*targetURL)
		if uerr != nil {
			_, _ = fmt.Fprintf(stderr, "onno healthcheck: invalid url: %v\n", uerr)
			return 1
		}
		host := strings.ToLower(u.Hostname())
		if host != "127.0.0.1" && host != "::1" && host != "localhost" {
			_, _ = fmt.Fprintln(stderr, "onno healthcheck: --insecure is only permitted for loopback targets (127.0.0.1, ::1, localhost)")
			return 2
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.TLSClientConfig = &tls.Config{
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true, //nolint:gosec // Explicitly restricted to loopback self-signed healthchecks above.
		}
		client.Transport = tr
	}
	resp, err := client.Do(req)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno healthcheck: %v\n", err)
		return 1
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode != http.StatusOK {
		_, _ = fmt.Fprintf(stderr, "onno healthcheck: status %d\n", resp.StatusCode)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, "ok")
	return 0
}
