package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/onno-drive/onno/internal/service"
	"github.com/onno-drive/onno/internal/syncengine"
)

func runConnect(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(stderr)
	code := fs.String("code", "", "10-minute single-use connect code from hub")
	pin := fs.String("pin", "", "hub TLS public-key SHA-256 fingerprint pin")
	syncDir := fs.String("sync-dir", syncengine.DefaultSyncDir(), "local folder to sync")
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	installService := fs.Bool("install-service", false, "register an auto-start OS service for onno sync")
	serviceDir := fs.String("service-dir", "", "override OS service definition directory (used with --install-service)")
	reordered := reorderFlagsFirst(args, map[string]bool{
		"code":        true,
		"pin":         true,
		"sync-dir":    true,
		"config":      true,
		"service-dir": true,
	})
	if err := fs.Parse(reordered); err != nil {
		return 2
	}
	if fs.NArg() < 1 || strings.TrimSpace(*code) == "" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno connect <hub-url> --code <code> [--pin <sha256>] [--sync-dir <dir>] [--config <path>] [--install-service]")
		return 2
	}

	hubURL := fs.Arg(0)
	stateDB := filepath.Join(filepath.Dir(*configPath), "sync-state.db")

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cfg, err := syncengine.Connect(ctx, syncengine.ConnectOptions{
		HubURL:      hubURL,
		Code:        *code,
		PinSHA256:   *pin,
		ConfigPath:  *configPath,
		SyncDir:     *syncDir,
		StateDBPath: stateDB,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno connect: %s\n", formatConnectError(hubURL, *pin, err))
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "Connected device %q to %s\n", cfg.DeviceName, cfg.HubURL)
	_, _ = fmt.Fprintf(stdout, "Sync folder: %s\n", cfg.SyncDir)
	_, _ = fmt.Fprintln(stdout, "Note: Onno provides eventual file-level sync (not POSIX file locking or live database hosting).")

	if *installService {
		mgr, err := service.NewManager(service.ManagerOptions{
			ServiceRoot: *serviceDir,
		})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "onno connect: init service manager: %v\n", err)
			return 1
		}
		svcPath, err := mgr.Install(ctx, service.Spec{
			Role: service.RoleSync,
			Args: []string{"sync", "--config", *configPath, "--sync-dir", cfg.SyncDir},
		})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "onno connect: install sync service: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "Installed Onno sync auto-start service: %s\n", svcPath)
		return 0
	}

	_, _ = fmt.Fprintln(stdout, "Next: Run `onno sync` to start syncing now (or re-run with --install-service to auto-start on login).")
	return 0
}

func formatConnectError(hubURL, pin string, err error) string {
	msg := err.Error()
	lower := strings.ToLower(msg)
	if strings.TrimSpace(pin) == "" && (strings.Contains(lower, "unknown authority") || strings.Contains(lower, "x509:") || strings.Contains(lower, "certificate")) {
		return msg + "\nHint: This hub uses a self-signed TLS certificate. Copy the full command including --pin <sha256> from Devices & Agents -> Connect device in the hub Web UI."
	}
	isConnErr := strings.Contains(lower, "connection refused") || strings.Contains(lower, "connectex") || strings.Contains(lower, "i/o timeout") || strings.Contains(lower, "no route to host")
	if isConnErr {
		if u, uerr := url.Parse(hubURL); uerr == nil {
			host := strings.ToLower(u.Hostname())
			if host == "localhost" || host == "127.0.0.1" || host == "::1" {
				return msg + "\nHint: localhost/127.0.0.1 points to THIS machine, not your hub. Use your hub's LAN IP and ensure the hub was started with `onno hub --listen 0.0.0.0:8443`."
			}
		}
		return msg + "\nHint: Verify the hub is running with `--listen 0.0.0.0:8443` and that your local firewall allows the hub port."
	}
	return msg
}

func runSync(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "folders" {
		return runSyncFolders(args[1:], stdout, stderr)
	}

	fs := flag.NewFlagSet("sync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	syncDir := fs.String("sync-dir", "", "override local sync folder")
	once := fs.Bool("once", false, "run one sync cycle and exit")
	resumeDeletes := fs.Bool("resume-deletes", false, "approve and propagate paused mass deletions")
	abortDeletes := fs.Bool("abort-deletes", false, "abort paused mass deletions and restore missing local files")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	eng, err := openEngineFromConfig(*configPath, *syncDir, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno sync: %v\n", err)
		return 1
	}
	defer func() { _ = eng.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if *resumeDeletes || *abortDeletes {
		if *resumeDeletes && *abortDeletes {
			_, _ = fmt.Fprintln(stderr, "onno sync: cannot combine --resume-deletes and --abort-deletes")
			return 2
		}
		if err := eng.ResolveMassDelete(ctx, *resumeDeletes); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno sync: resolve mass-delete: %v\n", err)
			return 1
		}
		if *resumeDeletes {
			_, _ = fmt.Fprintln(stdout, "Approved and propagated paused deletions.")
		} else {
			_, _ = fmt.Fprintln(stdout, "Aborted paused deletions and restored missing files from hub.")
		}
		return 0
	}

	if *once {
		if err := eng.SyncOnce(ctx); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno sync: %v\n", err)
			return 1
		}
		st := eng.Status(ctx)
		_, _ = fmt.Fprintf(stdout, "Sync complete (%s): %d files synced, %d ignored\n", st.State, st.SyncedFileCount, st.IgnoredCount)
		return 0
	}

	_, _ = fmt.Fprintf(stdout, "Starting Onno sync daemon for %s...\n", eng.Status(ctx).SyncDir)
	if err := eng.RunSync(ctx); err != nil && !errors.Is(err, context.Canceled) {
		_, _ = fmt.Fprintf(stderr, "onno sync: %v\n", err)
		return 1
	}
	return 0
}

func runSyncFolders(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "Usage: onno sync folders <list|add|remove> [flags] [<folder-path>]")
		return 2
	}
	sub := args[0]
	fs := flag.NewFlagSet("sync folders "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	eng, err := openEngineFromConfig(*configPath, "", stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno sync folders %s: %v\n", sub, err)
		return 1
	}
	defer func() { _ = eng.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var folders []string
	switch sub {
	case "list":
		folders, err = eng.SyncFolders(ctx)
	case "add":
		if fs.NArg() != 1 {
			_, _ = fmt.Fprintln(stderr, "Usage: onno sync folders add [--config <path>] <folder-path>")
			return 2
		}
		folders, err = eng.AddSyncFolder(ctx, fs.Arg(0))
	case "remove":
		if fs.NArg() != 1 {
			_, _ = fmt.Fprintln(stderr, "Usage: onno sync folders remove [--config <path>] <folder-path>")
			return 2
		}
		folders, err = eng.RemoveSyncFolder(ctx, fs.Arg(0))
	default:
		_, _ = fmt.Fprintf(stderr, "unknown subcommand %q (expected list, add, or remove)\n", sub)
		return 2
	}

	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno sync folders %s: %v\n", sub, err)
		return 1
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"folders": folders})
		return 0
	}
	if len(folders) == 0 {
		_, _ = fmt.Fprintln(stdout, "/ (all permitted folders)")
		return 0
	}
	for _, f := range folders {
		_, _ = fmt.Fprintln(stdout, f)
	}
	return 0
}

func runStatus(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	syncDir := fs.String("sync-dir", "", "override local sync folder")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	eng, err := openEngineFromConfig(*configPath, *syncDir, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno status: %v\n", err)
		return 1
	}
	defer func() { _ = eng.Close() }()

	cfg, _ := syncengine.LoadConfig(*configPath, nil)
	st := eng.Status(context.Background())
	if st.IgnoredCount == 0 {
		st.IgnoredCount = len(eng.ListIgnored())
	}
	role := "host"
	if cfg != nil && cfg.Role != "" {
		role = cfg.Role
	}
	hubRunning := probeHubHealth(st.HubURL)
	if !hubRunning && st.State != syncengine.StatePausedMassDelete {
		st.State = syncengine.StateOffline
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{
			"role":               role,
			"hub_url":            st.HubURL,
			"local_url":          st.HubURL,
			"hub_running":        hubRunning,
			"state":              st.State,
			"device_name":        st.DeviceName,
			"sync_dir":           st.SyncDir,
			"synced_file_count":  st.SyncedFileCount,
			"ignored_count":      st.IgnoredCount,
			"sync_folders":       st.SyncFolders,
			"mass_delete_alert":  st.MassDeleteAlert,
			"pending_retries":    st.PendingRetries,
		})
		return 0
	}

	_, _ = fmt.Fprintf(stdout, "Role:        %s\n", role)
	_, _ = fmt.Fprintf(stdout, "State:       %s\n", st.State)
	_, _ = fmt.Fprintf(stdout, "Hub:         %s (reachable=%v)\n", st.HubURL, hubRunning)
	if st.DeviceName != "" {
		_, _ = fmt.Fprintf(stdout, "Device:      %s\n", st.DeviceName)
	}
	_, _ = fmt.Fprintf(stdout, "Sync dir:    %s\n", st.SyncDir)
	_, _ = fmt.Fprintf(stdout, "Synced:      %d files\n", st.SyncedFileCount)
	_, _ = fmt.Fprintf(stdout, "Ignored:     %d paths\n", st.IgnoredCount)
	if len(st.SyncFolders) > 0 {
		_, _ = fmt.Fprintf(stdout, "Folders:     %s\n", strings.Join(st.SyncFolders, ", "))
	} else {
		_, _ = fmt.Fprintln(stdout, "Folders:     / (all permitted folders)")
	}
	if st.MassDeleteAlert != nil {
		_, _ = fmt.Fprintf(stdout, "WARNING:     Mass-delete guard active: %s (%d pending deletions)\n",
			st.MassDeleteAlert.Reason, len(st.MassDeleteAlert.PendingPaths))
		_, _ = fmt.Fprintln(stdout, "             Run `onno sync --resume-deletes` to confirm or `onno sync --abort-deletes` to restore.")
	}
	for _, r := range st.PendingRetries {
		warn := ""
		if r.Warned {
			warn = " [WARN >=5m]"
		}
		_, _ = fmt.Fprintf(stdout, "Retry:       %s (attempts=%d%s): %s\n", r.PathNFC, r.Attempts, warn, r.Reason)
	}
	return 0
}

func runIgnored(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ignored", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	syncDir := fs.String("sync-dir", "", "override local sync folder")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	eng, err := openEngineFromConfig(*configPath, *syncDir, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno ignored: %v\n", err)
		return 1
	}
	defer func() { _ = eng.Close() }()

	items := eng.ListIgnored()
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"ignored": items})
		return 0
	}
	if len(items) == 0 {
		_, _ = fmt.Fprintln(stdout, "No ignored or skipped paths.")
		return 0
	}
	for _, it := range items {
		_, _ = fmt.Fprintf(stdout, "%s  [%s]  %s\n", it.Path, it.Rule, it.Reason)
	}
	return 0
}

func openEngineFromConfig(configPath, syncDirOverride string, logOut io.Writer) (*syncengine.Engine, error) {
	cfg, err := syncengine.LoadConfig(configPath, nil)
	if err != nil {
		return nil, fmt.Errorf("load client config %q (run `onno connect` first): %w", configPath, err)
	}
	syncDir := cfg.SyncDir
	if strings.TrimSpace(syncDirOverride) != "" {
		syncDir = syncDirOverride
	}
	if syncDir == "" {
		syncDir = syncengine.DefaultSyncDir()
	}
	stateDB := cfg.StateDBPath
	syncDirChanged := strings.TrimSpace(syncDirOverride) != "" &&
		(strings.TrimSpace(cfg.SyncDir) == "" || filepath.Clean(syncDir) != filepath.Clean(cfg.SyncDir))
	if stateDB == "" || syncDirChanged {
		stateDB = filepath.Join(syncDir, syncengine.InternalSyncMetaDir, "state.db")
	}
	logger := slog.New(slog.NewTextHandler(logOut, &slog.HandlerOptions{Level: slog.LevelInfo}))
	return syncengine.New(syncengine.EngineConfig{
		HubURL:                 cfg.HubURL,
		BearerToken:            cfg.BearerToken,
		TokenID:                cfg.TokenID,
		DeviceName:             cfg.DeviceName,
		PinSHA256:              cfg.PinSHA256,
		SyncDir:                syncDir,
		StateDBPath:            stateDB,
		MaxConcurrentTransfers: cfg.MaxConcurrentTransfers,
		Logger:                 logger,
	})
}

// reorderFlagsFirst moves flags ahead of positional arguments so documented forms like
// `onno connect <url> --code <code>` parse cleanly with Go's stdlib flag.FlagSet.
func reorderFlagsFirst(args []string, valueFlags map[string]bool) []string {
	flags := make([]string, 0, len(args))
	pos := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && valueFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(flags, pos...)
}
