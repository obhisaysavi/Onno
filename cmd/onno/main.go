// Package main is the single-binary entry point for Onno (hub, sync, mount, MCP, and CLI).
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/web"
)

// Version is set at build time via -ldflags.
var Version = "0.1.0-dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printHelp(stdout)
		return 0
	}

	switch args[0] {
	case "-v", "--version", "version":
		_, _ = fmt.Fprintf(stdout, "onno %s\n", Version)
		return 0
	case "setup":
		return runSetup(args[1:], stdout, stderr)
	case "open":
		return runOpen(args[1:], stdout, stderr)
	case "share":
		return runShare(args[1:], stdout, stderr)
	case "invite":
		return runInvite(args[1:], stdout, stderr)
	case "invites":
		return runInvites(args[1:], stdout, stderr)
	case "approve":
		return runInvites(append([]string{"approve"}, args[1:]...), stdout, stderr)
	case "reject":
		return runInvites(append([]string{"reject"}, args[1:]...), stdout, stderr)
	case "join":
		return runJoin(args[1:], stdout, stderr)
	case "hub":
		return runHub(args[1:], stdout, stderr)
	case "admin":
		return runAdmin(args[1:], stdout, stderr)
	case "ls":
		return runLS(args[1:], stdout, stderr)
	case "get":
		return runGet(args[1:], stdout, stderr)
	case "put":
		return runPut(args[1:], stdout, stderr)
	case "mv":
		return runMV(args[1:], stdout, stderr)
	case "rm":
		return runRM(args[1:], stdout, stderr)
	case "search":
		return runSearch(args[1:], stdout, stderr)
	case "history":
		return runHistory(args[1:], stdout, stderr)
	case "restore-file":
		return runRestoreFile(args[1:], stdout, stderr)
	case "resolve":
		return runResolve(args[1:], stdout, stderr)
	case "backup":
		return runBackup(args[1:], stdout, stderr)
	case "restore":
		return runRestore(args[1:], stdout, stderr)
	case "mcp":
		return runMCP(args[1:], os.Stdin, stdout, stderr)
	case "connect":
		return runConnect(args[1:], stdout, stderr)
	case "sync":
		return runSync(args[1:], stdout, stderr)
	case "status":
		return runStatus(args[1:], stdout, stderr)
	case "ignored":
		return runIgnored(args[1:], stdout, stderr)
	case "mount":
		return runMount(args[1:], stdout, stderr)
	case "unmount":
		return runUnmount(args[1:], stdout, stderr)
	case "upgrade":
		_ = web.DistFS
		return runUpgrade(args[1:], stdout, stderr)
	case "uninstall":
		return runUninstall(args[1:], stdout, stderr)
	case "healthcheck":
		return runHealthcheck(args[1:], stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
		printHelp(stderr)
		return 1
	}
}

func defaultDataDir() string {
	if env := strings.TrimSpace(os.Getenv("ONNO_DATA_DIR")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".onno"
	}
	return filepath.Join(home, ".onno")
}

func defaultMaxConcurrentHashes() int {
	if raw := strings.TrimSpace(os.Getenv("ONNO_MAX_CONCURRENT_HASHES")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return auth.DefaultMaxHashConns
}

func runHub(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "install-service":
			return runHubInstallService(args[1:], stdout, stderr)
		case "uninstall-service":
			return runHubUninstallService(args[1:], stdout, stderr)
		}
	}

	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(stderr)

	listen := fs.String("listen", "127.0.0.1:8443", "address to listen on (host:port)")
	dataDir := fs.String("data-dir", defaultDataDir(), "hub data directory")
	domain := fs.String("domain", "", "public domain name for automatic Let's Encrypt HTTPS")
	behindProxy := fs.Bool("behind-proxy", false, "run HTTP behind a trusted reverse proxy")
	trustedProxies := fs.String("trusted-proxies", "127.0.0.1/32,::1/128", "comma-separated CIDRs/IPs trusted for X-Forwarded-* headers")
	allowInsecure := fs.Bool("allow-insecure-http", false, "allow plaintext HTTP on non-loopback interfaces (NOT recommended)")
	localHTTP := fs.Bool("local-http", false, "serve loopback-only hub over HTTP (127.0.0.1:<port>) with Host/Origin protection")
	maxHashes := fs.Int("max-concurrent-hashes", defaultMaxConcurrentHashes(), "maximum concurrent Argon2id password hashes")
	s3Endpoint := fs.String("s3-endpoint", "", "optional S3-compatible endpoint URL for blob storage")
	s3Bucket := fs.String("s3-bucket", "", "S3 bucket name (required when --s3-endpoint is set)")
	s3Region := fs.String("s3-region", "us-east-1", "S3 region")
	s3AccessKey := fs.String("s3-access-key", os.Getenv("ONNO_S3_ACCESS_KEY"), "S3 access key ID (or ONNO_S3_ACCESS_KEY)")
	s3SecretKey := fs.String("s3-secret-key", os.Getenv("ONNO_S3_SECRET_KEY"), "S3 secret access key (or ONNO_S3_SECRET_KEY)")
	s3PathStyle := fs.Bool("s3-path-style", true, "use S3 path-style URLs")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))

	dbPath := filepath.Join(*dataDir, "onno.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno hub: open store: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()

	authSvc := auth.NewService(st, auth.Options{
		MaxConcurrentHashes: *maxHashes,
		Logger:              logger,
	})

	if code, needed, err := authSvc.InitSetupCode(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno hub: init setup code: %v\n", err)
		return 1
	} else if needed {
		_, _ = fmt.Fprintf(stdout, "Onno initial setup required. One-time setup code: %s\n", code)
	}

	var blobStore blobs.BlobStore
	if strings.TrimSpace(*s3Endpoint) != "" {
		settings := store.DefaultHubSettings()
		if meta, err := st.GetHubMeta(ctx); err == nil {
			settings = meta.Settings
		}
		blobStore, err = blobs.NewS3Store(blobs.S3Config{
			Endpoint:        *s3Endpoint,
			Region:          *s3Region,
			Bucket:          *s3Bucket,
			AccessKeyID:     *s3AccessKey,
			SecretAccessKey: *s3SecretKey,
			PathStyle:       *s3PathStyle,
			CacheDir:        filepath.Join(*dataDir, "s3-cache"),
			CacheMaxBytes:   settings.S3LRUCacheBytes,
			ReservePolicy: blobs.ReservePolicy{
				Percent:  settings.DiskReservePercent,
				MinBytes: settings.DiskReserveMinBytes,
				MaxBytes: settings.DiskReserveMaxBytes,
			},
		})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "onno hub: configure s3 blob store: %v\n", err)
			return 1
		}
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           Version,
		ListenAddr:        *listen,
		DataDir:           *dataDir,
		Domain:            *domain,
		BehindProxy:       *behindProxy,
		TrustedProxies:    []string{*trustedProxies},
		AllowInsecureHTTP: *allowInsecure,
		LocalLoopbackHTTP: *localHTTP,
		Logger:            logger,
		BlobStore:         blobStore,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno hub: configure server: %v\n", err)
		return 1
	}

	if err := srv.Run(ctx); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno hub: %v\n", err)
		return 1
	}
	return 0
}

func runAdmin(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "reset-password" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno admin reset-password [--data-dir <dir>] [--username <user>] [--password <new-password>]")
		return 2
	}

	fs := flag.NewFlagSet("admin reset-password", flag.ContinueOnError)
	fs.SetOutput(stderr)

	dataDir := fs.String("data-dir", defaultDataDir(), "hub data directory")
	username := fs.String("username", "", "username to reset (defaults to primary admin)")
	password := fs.String("password", "", "new password (min 12 chars; if omitted, reads one line from stdin)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	newPassword := *password
	if newPassword == "" {
		_, _ = fmt.Fprint(stdout, "Enter new password (min 12 characters): ")
		reader := bufio.NewReader(os.Stdin)
		line, err := reader.ReadString('\n')
		if err != nil && line == "" {
			_, _ = fmt.Fprintf(stderr, "onno admin reset-password: read password: %v\n", err)
			return 1
		}
		newPassword = strings.TrimRight(line, "\r\n")
	}

	if err := auth.ValidatePassword(newPassword); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno admin reset-password: %v\n", err)
		return 1
	}

	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(*dataDir, "onno.db"))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno admin reset-password: open store: %v\n", err)
		return 1
	}
	defer func() { _ = st.Close() }()

	var user *store.User
	if strings.TrimSpace(*username) != "" {
		user, err = st.GetUserByUsername(ctx, strings.TrimSpace(*username))
	} else {
		user, err = st.GetFirstAdmin(ctx)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno admin reset-password: user not found: %v\n", err)
		return 1
	}

	authSvc := auth.NewService(st, auth.Options{
		MaxConcurrentHashes: defaultMaxConcurrentHashes(),
	})
	if err := authSvc.AdminResetPassword(ctx, nil, user.ID, newPassword, "127.0.0.1"); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno admin reset-password: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "Password reset for user %q; all active web sessions invalidated.\n", user.Username)
	return 0
}

func printHelp(w io.Writer) {
	_, _ = fmt.Fprintln(w, `Onno — open-source, self-hosted shared drive for machines and AI agents.

Usage:
  onno setup [--data-dir <dir>] [--listen 127.0.0.1:8443] [--no-open]
  onno open [--no-browser]
  onno share [status|off|lan|tailscale|domain]
  onno invite --name <person-or-pc> [--folder /] [--access read|write]
  onno invites [list|approve <id>|reject <id>]
  onno join <hub-url> --code <code> [--pin <sha256>] [--sync-dir <dir>]
  onno mcp [--agent <name>]
  onno sync | onno mount <mountpoint> | onno unmount | onno status | onno ignored
  onno ls | get | put | mv | rm | search | history | restore-file | resolve
  onno backup <dest> | onno restore <src>
  onno hub [--listen 127.0.0.1:8443] | onno hub install-service
  onno upgrade | onno uninstall [--purge-data]
  onno --version | --help`)
}
