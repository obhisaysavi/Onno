package main

import (
	"context"
	"errors"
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
	"time"

	"github.com/onno-drive/onno/internal/mountfs"
	"github.com/onno-drive/onno/internal/service"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/internal/syncengine"
)

func runMount(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mount", flag.ContinueOnError)
	fs.SetOutput(stderr)

	cacheMaxBytes := fs.Int64("cache-max-bytes", mountfs.DefaultMaxCacheBytes, "maximum local LRU read cache size in bytes")
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	stateDir := fs.String("state-dir", mountfs.DefaultMountStateDir(), "directory for mount cache, writeback queue, and mount registry")
	installService := fs.Bool("install-service", false, "register an auto-start OS service for this mount")
	serviceDir := fs.String("service-dir", "", "override OS service definition directory (used with --install-service)")

	reordered := reorderFlagsFirst(args, map[string]bool{
		"cache-max-bytes": true,
		"config":          true,
		"state-dir":       true,
		"service-dir":     true,
	})
	if err := fs.Parse(reordered); err != nil {
		return 2
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno mount <mountpoint> [--cache-max-bytes <bytes>] [--config <path>] [--state-dir <dir>] [--install-service]")
		return 2
	}
	mountpoint := fs.Arg(0)

	if *installService {
		mgr, err := service.NewManager(service.ManagerOptions{
			ServiceRoot: *serviceDir,
		})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "onno mount: %v\n", err)
			return 1
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		svcPath, err := mgr.Install(ctx, service.Spec{
			Role: service.RoleMount,
			Args: []string{
				"mount", mountpoint,
				"--config", *configPath,
				"--state-dir", *stateDir,
				"--cache-max-bytes", strconv.FormatInt(*cacheMaxBytes, 10),
			},
		})
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "onno mount: install service: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintf(stdout, "Installed Onno mount auto-start service: %s\n", svcPath)
		return 0
	}

	eng, err := openMountEngineFromConfig(*configPath, stderr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno mount: %v\n", err)
		return 1
	}
	defer func() { _ = eng.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	mounted, err := mountfs.Mount(ctx, mountfs.Options{
		Engine:        eng,
		Mountpoint:    mountpoint,
		StateDir:      *stateDir,
		MaxCacheBytes: *cacheMaxBytes,
		Logger:        logger,
	})
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno mount: %v\n", err)
		return 1
	}
	defer func() { _ = mounted.Unmount() }()

	st := mounted.Drive.Status()
	_, _ = fmt.Fprintf(stdout, "Mounted Onno virtual drive at %s (%s, cache limit %d bytes)\n",
		mounted.Mountpoint, st.Driver.Driver, st.CacheMaxBytes)
	_, _ = fmt.Fprintln(stdout, "Press Ctrl+C or run `onno unmount <mountpoint>` to unmount cleanly.")

	if err := mounted.Wait(); err != nil && !errors.Is(err, context.Canceled) {
		_, _ = fmt.Fprintf(stderr, "onno mount: %v\n", err)
		return 1
	}
	return 0
}

func runUnmount(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("unmount", flag.ContinueOnError)
	fs.SetOutput(stderr)

	stateDir := fs.String("state-dir", mountfs.DefaultMountStateDir(), "directory for mount state and mount registry")
	reordered := reorderFlagsFirst(args, map[string]bool{
		"state-dir": true,
	})
	if err := fs.Parse(reordered); err != nil {
		return 2
	}
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno unmount <mountpoint> [--state-dir <dir>]")
		return 2
	}
	mountpoint := fs.Arg(0)

	if err := mountfs.Unmount(mountpoint, *stateDir); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno unmount: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "Unmounted %s\n", filepath.Clean(mountpoint))
	return 0
}

func openMountEngineFromConfig(configPath string, logOut io.Writer) (*syncengine.Engine, error) {
	cfg, err := syncengine.LoadConfig(configPath, nil)
	if err != nil {
		return nil, fmt.Errorf("load client config %q (run `onno connect` first): %w", configPath, err)
	}
	syncDir := cfg.SyncDir
	if syncDir == "" {
		syncDir = syncengine.DefaultSyncDir()
	}
	stateDB := cfg.StateDBPath
	if stateDB == "" {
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
		ClientMode:             store.ClientModeMount,
		MaxConcurrentTransfers: cfg.MaxConcurrentTransfers,
		Logger:                 logger,
	})
}
