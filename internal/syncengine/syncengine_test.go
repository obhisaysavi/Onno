package syncengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

type testHubEnv struct {
	t         *testing.T
	store     *store.Store
	auth      *auth.Service
	server    *httpapi.Server
	httpSrv   *httptest.Server
	admin     *store.User
	adminPrin *auth.Principal
}

func newTestHub(t *testing.T, useTLS bool) *testHubEnv {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()

	st, err := store.Open(ctx, filepath.Join(dataDir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	authSvc := auth.NewService(st, auth.Options{MaxConcurrentHashes: 2})
	setupCode, needed, err := authSvc.InitSetupCode(ctx)
	if err != nil || !needed {
		t.Fatalf("init setup code: needed=%v err=%v", needed, err)
	}
	admin, _, err := authSvc.SetupAdmin(ctx, setupCode, "alice", "super-secret-password-123", "127.0.0.1")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}
	adminPrin := &auth.Principal{
		User:      *admin,
		IsSession: true,
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           "0.1.0-test",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dataDir,
		AllowInsecureHTTP: !useTLS,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	var hs *httptest.Server
	if useTLS {
		hs = httptest.NewTLSServer(srv.Handler())
	} else {
		hs = httptest.NewServer(srv.Handler())
	}
	t.Cleanup(hs.Close)

	return &testHubEnv{
		t:         t,
		store:     st,
		auth:      authSvc,
		server:    srv,
		httpSrv:   hs,
		admin:     admin,
		adminPrin: adminPrin,
	}
}

func (h *testHubEnv) connectDevice(deviceName string, cfgMut func(*EngineConfig)) (*Engine, *Config) {
	h.t.Helper()
	ctx := context.Background()
	_, rawCode, err := h.auth.CreateConnectCode(ctx, h.adminPrin, deviceName, []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		h.t.Fatalf("create connect code for %s: %v", deviceName, err)
	}

	clientDir := h.t.TempDir()
	syncDir := filepath.Join(clientDir, "sync")
	if err := os.MkdirAll(syncDir, 0o750); err != nil {
		h.t.Fatalf("mkdir syncDir: %v", err)
	}
	cfgPath := filepath.Join(clientDir, "client.json")
	stateDB := filepath.Join(clientDir, "state.db")

	cfg, err := Connect(ctx, ConnectOptions{
		HubURL:      h.httpSrv.URL,
		Code:        rawCode,
		ConfigPath:  cfgPath,
		SyncDir:     syncDir,
		StateDBPath: stateDB,
	})
	if err != nil {
		h.t.Fatalf("connect %s: %v", deviceName, err)
	}

	engCfg := EngineConfig{
		HubURL:                 cfg.HubURL,
		BearerToken:            cfg.BearerToken,
		TokenID:                cfg.TokenID,
		DeviceName:             cfg.DeviceName,
		SyncDir:                cfg.SyncDir,
		StateDBPath:            cfg.StateDBPath,
		DebounceInterval:       100 * time.Millisecond,
		DeltaPollInterval:      5 * time.Second,
		FullRescanInterval:     10 * time.Minute,
		MaxConcurrentTransfers: 8,
	}
	if cfgMut != nil {
		cfgMut(&engCfg)
	}

	eng, err := New(engCfg)
	if err != nil {
		h.t.Fatalf("new engine %s: %v", deviceName, err)
	}
	h.t.Cleanup(func() { _ = eng.Close() })
	return eng, cfg
}

func waitForFileContent(t *testing.T, path string, want []byte, timeout time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	deadline := start.Add(timeout)
	for time.Now().Before(deadline) {
		if got, err := os.ReadFile(path); err == nil && bytes.Equal(got, want) {
			return time.Since(start)
		}
		time.Sleep(50 * time.Millisecond)
	}
	got, err := os.ReadFile(path)
	t.Fatalf("timed out after %v waiting for %s to match (%d bytes); err=%v got=%d bytes", timeout, path, len(want), err, len(got))
	return 0
}

func TestTwoClientsLivePropagationUnder5Seconds(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("laptop-a", nil)
	engB, cfgB := hub.connectDevice("desktop-b", nil)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() { _ = engA.RunSync(ctx) }()
	go func() { _ = engB.RunSync(ctx) }()

	// Allow initial startup sync & SSE connect to settle.
	time.Sleep(250 * time.Millisecond)

	// Write a 64 KiB file (<= 100 KiB) on Device A and verify propagation to Device B in < 5s.
	payload := bytes.Repeat([]byte("onno-sync-lan-sla-test-line-0123456789\n"), 1600) // ~62.4 KiB
	pathA := filepath.Join(cfgA.SyncDir, "docs", "report.txt")
	if err := os.MkdirAll(filepath.Dir(pathA), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(pathA, payload, 0o644); err != nil {
		t.Fatalf("write A: %v", err)
	}

	pathB := filepath.Join(cfgB.SyncDir, "docs", "report.txt")
	elapsed := waitForFileContent(t, pathB, payload, 5*time.Second)
	t.Logf("A -> B 62 KiB propagation elapsed: %v", elapsed)
	if elapsed >= 5*time.Second {
		t.Fatalf("expected propagation < 5s, got %v", elapsed)
	}

	// Edit on Device B and verify propagation back to Device A in < 5s.
	updated := append([]byte("edited-on-b\n"), payload...)
	if err := os.WriteFile(pathB, updated, 0o644); err != nil {
		t.Fatalf("write B: %v", err)
	}
	elapsedBack := waitForFileContent(t, pathA, updated, 5*time.Second)
	t.Logf("B -> A propagation elapsed: %v", elapsedBack)
	if elapsedBack >= 5*time.Second {
		t.Fatalf("expected reverse propagation < 5s, got %v", elapsedBack)
	}
}

func TestOfflineAutoMergeAndOverlappingConflict(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("laptop-a", nil)
	engB, cfgB := hub.connectDevice("laptop-b", nil)
	ctx := context.Background()

	// Seed base file on A and sync to both A and B.
	var baseLines []string
	for i := 1; i <= 20; i++ {
		baseLines = append(baseLines, fmt.Sprintf("line %02d original", i))
	}
	baseContent := strings.Join(baseLines, "\n") + "\n"
	fileA := filepath.Join(cfgA.SyncDir, "notes.txt")
	fileB := filepath.Join(cfgB.SyncDir, "notes.txt")

	if err := os.WriteFile(fileA, []byte(baseContent), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A initial: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B initial: %v", err)
	}

	// 1. Non-overlapping offline edits: A edits line 1, B edits line 20.
	linesA := append([]string(nil), baseLines...)
	linesA[0] = "line 01 edited-by-A"
	linesB := append([]string(nil), baseLines...)
	linesB[19] = "line 20 edited-by-B"

	if err := os.WriteFile(fileA, []byte(strings.Join(linesA, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write A edit: %v", err)
	}
	if err := os.WriteFile(fileB, []byte(strings.Join(linesB, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write B edit: %v", err)
	}

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A non-overlap: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B non-overlap: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A pull merge: %v", err)
	}

	gotA, _ := os.ReadFile(fileA)
	gotB, _ := os.ReadFile(fileB)
	if !bytes.Equal(gotA, gotB) {
		t.Fatalf("auto-merged files differ:\nA=%s\nB=%s", gotA, gotB)
	}
	if !strings.Contains(string(gotA), "line 01 edited-by-A") || !strings.Contains(string(gotA), "line 20 edited-by-B") {
		t.Fatalf("auto-merge lost one of the edits:\n%s", gotA)
	}

	// Verify both pre-merge revisions are preserved in hub history (>= 3 revisions).
	hist, err := hub.server.Drive().GetHistory(ctx, hub.adminPrin, "/notes.txt", "", "", 50, "127.0.0.1")
	if err != nil {
		t.Fatalf("get history: %v", err)
	}
	if len(hist.Revisions) < 3 {
		t.Fatalf("expected >= 3 revisions preserved in history after auto-merge, got %d", len(hist.Revisions))
	}

	// 2. Overlapping offline edits: both A and B edit line 10 differently.
	curLines := strings.Split(strings.TrimSuffix(string(gotA), "\n"), "\n")
	overlapA := append([]string(nil), curLines...)
	overlapA[9] = "line 10 CONFLICT-FROM-A"
	overlapB := append([]string(nil), curLines...)
	overlapB[9] = "line 10 CONFLICT-FROM-B"

	if err := os.WriteFile(fileA, []byte(strings.Join(overlapA, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write overlap A: %v", err)
	}
	if err := os.WriteFile(fileB, []byte(strings.Join(overlapB, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write overlap B: %v", err)
	}

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A overlap: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B overlap: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A pull conflict copy: %v", err)
	}

	// Canonical notes.txt must have A's version, and a conflict copy must exist with B's version.
	finalA, _ := os.ReadFile(fileA)
	finalB, _ := os.ReadFile(fileB)
	if !strings.Contains(string(finalA), "CONFLICT-FROM-A") || !strings.Contains(string(finalB), "CONFLICT-FROM-A") {
		t.Fatalf("expected canonical notes.txt to hold A's edit on both devices")
	}

	matches, err := filepath.Glob(filepath.Join(cfgB.SyncDir, "notes.conflict-*.txt"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("expected conflict copy file in B's sync dir, got %v (err=%v)", matches, err)
	}
	conflictContent, _ := os.ReadFile(matches[0])
	if !strings.Contains(string(conflictContent), "CONFLICT-FROM-B") {
		t.Fatalf("expected conflict copy to preserve B's edit, got: %s", conflictContent)
	}
}

func TestSelectiveSyncZeroPlaceholders(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("uploader", nil)
	engB, cfgB := hub.connectDevice("selective-laptop", nil)
	ctx := context.Background()

	// Seed files in /docs, /media, /archive via Device A.
	files := map[string]string{
		"docs/guide.md":    "# Guide\n",
		"media/clip.bin":   "binary-video-bytes",
		"archive/old.txt":  "archived content",
	}
	for rel, body := range files {
		p := filepath.Join(cfgA.SyncDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A: %v", err)
	}

	// Configure Device B selective sync allowlist to ONLY "/docs".
	folders, err := engB.AddSyncFolder(ctx, "/docs")
	if err != nil {
		t.Fatalf("AddSyncFolder: %v", err)
	}
	if len(folders) != 1 || folders[0] != "/docs" {
		t.Fatalf("unexpected sync folders: %v", folders)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B: %v", err)
	}

	// /docs/guide.md must exist; /media and /archive must NOT exist at all (zero placeholders).
	if got, err := os.ReadFile(filepath.Join(cfgB.SyncDir, "docs", "guide.md")); err != nil || string(got) != "# Guide\n" {
		t.Fatalf("expected /docs/guide.md materialized, got %q err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(cfgB.SyncDir, "media")); !os.IsNotExist(err) {
		t.Fatalf("expected zero placeholder for unselected /media, stat err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(cfgB.SyncDir, "archive")); !os.IsNotExist(err) {
		t.Fatalf("expected zero placeholder for unselected /archive, stat err=%v", err)
	}

	// Add /media, sync -> materializes; remove /media -> hub file MUST NOT be deleted!
	if _, err := engB.AddSyncFolder(ctx, "/media"); err != nil {
		t.Fatalf("add /media: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B with /media: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfgB.SyncDir, "media", "clip.bin")); err != nil {
		t.Fatalf("expected /media/clip.bin materialized: %v", err)
	}
	if _, err := engB.RemoveSyncFolder(ctx, "/media"); err != nil {
		t.Fatalf("remove /media: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B after remove /media: %v", err)
	}
	// Verify /media/clip.bin is still intact on hub.
	if _, err := engA.Client().GetMeta(ctx, "/media/clip.bin", ""); err != nil {
		t.Fatalf("removing selective sync folder must NEVER delete hub file: %v", err)
	}
}

func TestIgnoreRulesOptInSymlinkAndInvalidNames(t *testing.T) {
	hub := newTestHub(t, false)
	eng, cfg := hub.connectDevice("ignore-dev", func(ec *EngineConfig) {
		ec.OptInOverrides = []string{"/proj/.git"}
	})
	ctx := context.Background()

	// Create .onnoignore + default ignored + opt-in + normal file.
	toWrite := map[string]string{
		".onnoignore":                "*.bak\nbuild/\n",
		".DS_Store":                  "mac",
		"Thumbs.db":                  "win",
		"draft.tmp":                  "tmp",
		"~$report.docx":              "lock",
		".git/config":                "root-git-ignored",
		"node_modules/pkg/index.js":  "nm-ignored",
		"backup.bak":                 "custom-ignored",
		"build/out.bin":              "dir-ignored",
		"proj/.git/config":           "opted-in-git-config",
		"keep.txt":                   "synced-ok",
	}
	for rel, body := range toWrite {
		p := filepath.Join(cfg.SyncDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	// Attempt symlink pointing outside sync root (if OS permits unprivileged symlinks).
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	_ = os.WriteFile(outsideFile, []byte("outside-secret"), 0o644)
	symlinkCreated := os.Symlink(outsideFile, filepath.Join(cfg.SyncDir, "escape-link.txt")) == nil

	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync once: %v", err)
	}

	// keep.txt and opted-in /proj/.git/config MUST exist on hub.
	if _, err := eng.Client().GetMeta(ctx, "/keep.txt", ""); err != nil {
		t.Fatalf("expected /keep.txt on hub: %v", err)
	}
	if _, err := eng.Client().GetMeta(ctx, "/proj/.git/config", ""); err != nil {
		t.Fatalf("expected opted-in /proj/.git/config on hub: %v", err)
	}

	// Ignored files MUST NOT exist on hub.
	for _, remote := range []string{"/.DS_Store", "/Thumbs.db", "/draft.tmp", "/~$report.docx", "/.git/config", "/node_modules/pkg/index.js", "/backup.bak", "/build/out.bin", "/escape-link.txt"} {
		if _, err := eng.Client().GetMeta(ctx, remote, ""); err == nil {
			t.Fatalf("ignored path %s must NOT be uploaded to hub", remote)
		}
	}

	// ListIgnored() MUST report every ignored path with a plain-language reason.
	ignored := eng.ListIgnored()
	ignMap := make(map[string]IgnoredEntry)
	for _, it := range ignored {
		ignMap[it.Path] = it
	}
	for _, want := range []string{"/.DS_Store", "/Thumbs.db", "/draft.tmp", "/~$report.docx", "/.git", "/node_modules", "/backup.bak", "/build"} {
		entry, ok := ignMap[want]
		if !ok {
			t.Errorf("expected %s in ListIgnored(), got %v", want, ignored)
			continue
		}
		if entry.Reason == "" || entry.Rule == "" {
			t.Errorf("expected non-empty rule and reason for %s, got %+v", want, entry)
		}
	}
	if symlinkCreated {
		entry, ok := ignMap["/escape-link.txt"]
		if !ok || entry.Rule != "symlink" {
			t.Fatalf("expected symlink /escape-link.txt in ListIgnored(), got %+v", entry)
		}
	}

	// Verify cross-OS invalid filename validation skips with plain-language reason.
	for _, bad := range []string{"CON", "NUL.txt", "COM1", "trailing.", "trailing ", "bad:name", "ctrl\x01char"} {
		_, reason, ok := ValidateLocalRelPath(bad)
		if ok || reason == "" {
			t.Errorf("expected ValidateLocalRelPath(%q) to reject with reason, got ok=%v reason=%q", bad, ok, reason)
		}
	}
}

func TestAtomicDownloadCrashSafety(t *testing.T) {
	// Serve truncated/corrupted bytes whose SHA-256 does not match expectedSHA256.
	badServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial-corrupt-stream"))
	}))
	defer badServer.Close()

	client, err := NewHubClient(badServer.URL, "tok", "id", "", 4, nil)
	if err != nil {
		t.Fatalf("new client: %v", err)
	}

	dir := t.TempDir()
	staging := filepath.Join(dir, ".onno-sync", "staging")
	dest := filepath.Join(dir, "important.txt")
	if err := os.WriteFile(dest, []byte("original-good-content"), 0o644); err != nil {
		t.Fatalf("write original: %v", err)
	}

	goodSum := sha256.Sum256([]byte("expected-new-content"))
	_, _, err = client.DownloadToFile(context.Background(), "/important.txt", "", 0, staging, dest, hex.EncodeToString(goodSum[:]), false)
	if err == nil {
		t.Fatalf("expected DownloadToFile to fail on SHA-256 mismatch")
	}

	// Target file MUST remain completely untouched.
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != "original-good-content" {
		t.Fatalf("atomic download safety violated! target=%q err=%v", got, err)
	}
	// Staging dir should have no leftover temp files.
	entries, _ := os.ReadDir(staging)
	if len(entries) != 0 {
		t.Fatalf("expected empty staging dir after failed download, found %d files", len(entries))
	}
}

func TestLockedFileExponentialBackoffAndWarning(t *testing.T) {
	hub := newTestHub(t, false)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	var locked atomic.Bool
	locked.Store(true)

	eng, cfg := hub.connectDevice("backoff-dev", func(ec *EngineConfig) {
		ec.Now = func() time.Time { return now }
		ec.RetryBaseDelay = 2 * time.Second
		ec.RetryMaxDelay = 60 * time.Second
		ec.RetryWarnAfter = 5 * time.Minute
		ec.OpenFileForRead = func(p string) (*os.File, error) {
			if locked.Load() && filepath.Base(p) == "locked.txt" {
				return nil, fmt.Errorf("%w: file is used by another process", os.ErrPermission)
			}
			return os.Open(p)
		}
	})
	ctx := context.Background()

	lockedPath := filepath.Join(cfg.SyncDir, "locked.txt")
	if err := os.WriteFile(lockedPath, []byte("precious-unsaved-edit"), 0o644); err != nil {
		t.Fatalf("write locked file: %v", err)
	}

	// Attempt 1 -> next retry +2s
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync 1: %v", err)
	}
	st := eng.Status(ctx)
	if len(st.PendingRetries) != 1 || st.PendingRetries[0].Attempts != 1 || st.PendingRetries[0].Warned {
		t.Fatalf("unexpected retry state after attempt 1: %+v", st.PendingRetries)
	}
	if d := st.PendingRetries[0].NextRetryAt.Sub(now); d != 2*time.Second {
		t.Fatalf("expected 2s backoff on attempt 1, got %v", d)
	}

	// Advance +2s -> Attempt 2 -> +4s backoff
	now = now.Add(2 * time.Second)
	_ = eng.SyncOnce(ctx)
	st = eng.Status(ctx)
	if st.PendingRetries[0].Attempts != 2 || st.PendingRetries[0].NextRetryAt.Sub(now) != 4*time.Second {
		t.Fatalf("expected 4s backoff on attempt 2, got %+v", st.PendingRetries[0])
	}

	// Advance through several attempts past 5 minutes -> verify 60s cap and Warned == true.
	for i := 0; i < 6; i++ {
		now = now.Add(61 * time.Second)
		_ = eng.SyncOnce(ctx)
	}
	st = eng.Status(ctx)
	if len(st.PendingRetries) != 1 {
		t.Fatalf("locked file retry must NEVER be discarded: %+v", st.PendingRetries)
	}
	if d := st.PendingRetries[0].NextRetryAt.Sub(now); d != 60*time.Second {
		t.Fatalf("expected backoff capped at 60s, got %v", d)
	}
	if !st.PendingRetries[0].Warned {
		t.Fatalf("expected Warned=true after >= 5 minutes of lock retries")
	}

	// Release lock, advance past next retry -> uploads cleanly and clears retry!
	locked.Store(false)
	now = now.Add(61 * time.Second)
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync after unlock: %v", err)
	}
	st = eng.Status(ctx)
	if len(st.PendingRetries) != 0 {
		t.Fatalf("expected retries cleared after unlock, got %+v", st.PendingRetries)
	}
	if _, err := eng.Client().GetMeta(ctx, "/locked.txt", ""); err != nil {
		t.Fatalf("expected /locked.txt uploaded to hub after unlock: %v", err)
	}
}

func TestInstanceIDRotationForcesFullRescan(t *testing.T) {
	hub := newTestHub(t, false)
	eng, cfg := hub.connectDevice("rescan-dev", nil)
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(cfg.SyncDir, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatalf("write a: %v", err)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("initial sync: %v", err)
	}
	oldInst, _, _ := eng.StateDB().GetCursor(ctx)

	// Rotate hub instance_id (simulating `onno restore`) and create a new folder on hub.
	newInst, err := hub.store.RotateInstanceID(ctx)
	if err != nil {
		t.Fatalf("rotate instance_id: %v", err)
	}
	if _, _, err := hub.server.Drive().CreateFolder(ctx, hub.adminPrin, "/restored-folder", "127.0.0.1"); err != nil {
		t.Fatalf("create folder: %v", err)
	}

	// SyncOnce detects 410 Gone / instance_id mismatch and runs full rescan.
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync after rotation: %v", err)
	}
	gotInst, _, _ := eng.StateDB().GetCursor(ctx)
	if gotInst != newInst || gotInst == oldInst {
		t.Fatalf("expected updated instance_id %q, got %q (old %q)", newInst, gotInst, oldInst)
	}
	if _, err := os.Stat(filepath.Join(cfg.SyncDir, "restored-folder")); err != nil {
		t.Fatalf("expected /restored-folder materialized after full rescan: %v", err)
	}
}

func TestTLSPinVerificationAndRejection(t *testing.T) {
	hub := newTestHub(t, true)
	ctx := context.Background()

	cert := hub.httpSrv.Certificate()
	goodPin, err := httpapi.PublicKeyFingerprintSHA256(cert)
	if err != nil {
		t.Fatalf("fingerprint: %v", err)
	}
	badPin := strings.Repeat("0", 64)

	_, code1, err := hub.auth.CreateConnectCode(ctx, hub.adminPrin, "pin-bad", []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create code 1: %v", err)
	}

	// Wrong pin MUST fail with ErrTLSPinMismatch (and must not consume the code!).
	_, err = Connect(ctx, ConnectOptions{
		HubURL:    hub.httpSrv.URL,
		Code:      code1,
		PinSHA256: badPin,
	})
	if !errors.Is(err, ErrTLSPinMismatch) {
		t.Fatalf("expected ErrTLSPinMismatch for wrong pin, got %v", err)
	}

	// Matching pin MUST succeed, persist 0600 config, and never log code or token.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	cfgPath := filepath.Join(t.TempDir(), "client.json")
	cfg, err := Connect(ctx, ConnectOptions{
		HubURL:     hub.httpSrv.URL,
		Code:       code1,
		PinSHA256:  goodPin,
		ConfigPath: cfgPath,
		SyncDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatalf("connect with valid pin failed: %v", err)
	}
	if cfg.BearerToken == "" || cfg.PinSHA256 != goodPin {
		t.Fatalf("unexpected connected config: %+v", cfg.Redacted())
	}

	// Verify Engine can communicate with pinned TLS hub and logs contain zero secrets.
	eng, err := New(EngineConfig{
		HubURL:      cfg.HubURL,
		BearerToken: cfg.BearerToken,
		TokenID:     cfg.TokenID,
		PinSHA256:   cfg.PinSHA256,
		SyncDir:     cfg.SyncDir,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("new pinned engine: %v", err)
	}
	defer func() { _ = eng.Close() }()
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("pinned sync failed: %v", err)
	}
	if strings.Contains(logBuf.String(), cfg.BearerToken) || strings.Contains(logBuf.String(), code1) {
		t.Fatalf("secret leaked into client logs!")
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(cfgPath); err == nil && info.Mode().Perm() != 0o600 {
			t.Fatalf("expected 0600 config permissions, got %o", info.Mode().Perm())
		}
	}
}

func TestMassDeleteGuardAllFourTriggersAndNoFalsePositive(t *testing.T) {
	hub := newTestHub(t, false)
	eng, cfg := hub.connectDevice("guard-dev", nil)
	ctx := context.Background()

	// --- Case 0: Deleting 1 of 3 files MUST NOT false-trigger! ---
	for i := 1; i <= 3; i++ {
		p := filepath.Join(cfg.SyncDir, "trio", fmt.Sprintf("f%d.txt", i))
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		_ = os.WriteFile(p, []byte("hello"), 0o644)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync trio: %v", err)
	}
	_ = os.Remove(filepath.Join(cfg.SyncDir, "trio", "f1.txt"))
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync 1-of-3 delete: %v", err)
	}
	if st := eng.Status(ctx); st.MassDeleteAlert != nil {
		t.Fatalf("1-of-3 delete must NOT false-trigger mass-delete guard: %+v", st.MassDeleteAlert)
	}
	if _, err := eng.Client().GetMeta(ctx, "/trio/f1.txt", ""); err == nil {
		t.Fatalf("expected /trio/f1.txt deleted on hub")
	}

	// --- Trigger 4: Deleting every file in a folder with >= 2 files at once ---
	_ = os.Remove(filepath.Join(cfg.SyncDir, "trio", "f2.txt"))
	_ = os.Remove(filepath.Join(cfg.SyncDir, "trio", "f3.txt"))
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync trigger 4: %v", err)
	}
	st := eng.Status(ctx)
	if st.State != StatePausedMassDelete || st.MassDeleteAlert == nil {
		t.Fatalf("expected Trigger 4 mass-delete pause, got state=%s alert=%+v", st.State, st.MassDeleteAlert)
	}
	// Hub must still have both files!
	if _, err := eng.Client().GetMeta(ctx, "/trio/f2.txt", ""); err != nil {
		t.Fatalf("Trigger 4 failed to pause deletion of /trio/f2.txt: %v", err)
	}
	// Abort restores missing files from hub.
	if err := eng.ResolveMassDelete(ctx, false); err != nil {
		t.Fatalf("abort mass delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cfg.SyncDir, "trio", "f2.txt")); err != nil {
		t.Fatalf("expected /trio/f2.txt restored after abort: %v", err)
	}

	// --- Trigger 2: >= 10 deletes AND > 25% of synced folder ---
	for i := 1; i <= 20; i++ {
		p := filepath.Join(cfg.SyncDir, "quarter", fmt.Sprintf("q%02d.txt", i))
		_ = os.MkdirAll(filepath.Dir(p), 0o750)
		_ = os.WriteFile(p, []byte("q"), 0o644)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync quarter: %v", err)
	}
	for i := 1; i <= 10; i++ {
		_ = os.Remove(filepath.Join(cfg.SyncDir, "quarter", fmt.Sprintf("q%02d.txt", i)))
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync trigger 2: %v", err)
	}
	st = eng.Status(ctx)
	if st.State != StatePausedMassDelete || st.MassDeleteAlert == nil {
		t.Fatalf("expected Trigger 2 mass-delete pause, got state=%s", st.State)
	}
	// Approve resumes and propagates the 10 deletions.
	if err := eng.ResolveMassDelete(ctx, true); err != nil {
		t.Fatalf("approve mass delete: %v", err)
	}
	if _, err := eng.Client().GetMeta(ctx, "/quarter/q01.txt", ""); err == nil {
		t.Fatalf("expected /quarter/q01.txt deleted on hub after approval")
	}
	if _, err := eng.Client().GetMeta(ctx, "/quarter/q20.txt", ""); err != nil {
		t.Fatalf("expected untouched /quarter/q20.txt still on hub: %v", err)
	}

	// --- Trigger 1: > 50 deletes (even when <= 25% of total) ---
	var manySynced []SyncedEntry
	var manyDeleted []string
	for i := 1; i <= 250; i++ {
		p := fmt.Sprintf("/bulk/file-%03d.txt", i)
		manySynced = append(manySynced, SyncedEntry{PathNFC: p})
		if i <= 51 {
			manyDeleted = append(manyDeleted, p)
		}
	}
	dec1 := EvaluateMassDelete(false, manySynced, manyDeleted, nil)
	if !dec1.Triggered {
		t.Fatalf("expected Trigger 1 (> 50 deletes) to trigger")
	}

	// --- Trigger 3: Sync root missing or unreadable (any count) ---
	if err := os.RemoveAll(cfg.SyncDir); err != nil {
		t.Fatalf("remove sync root: %v", err)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("sync trigger 3: %v", err)
	}
	st = eng.Status(ctx)
	if st.State != StatePausedMassDelete || st.MassDeleteAlert == nil {
		t.Fatalf("expected Trigger 3 (missing root) pause, got state=%s", st.State)
	}
	if _, err := eng.Client().GetMeta(ctx, "/quarter/q20.txt", ""); err != nil {
		t.Fatalf("Trigger 3 must preserve hub files when root is missing: %v", err)
	}
}

func TestEmptyDirsAndLinuxCaseCollisionHelper(t *testing.T) {
	hub := newTestHub(t, false)
	engA, cfgA := hub.connectDevice("dir-a", nil)
	engB, cfgB := hub.connectDevice("dir-b", nil)
	ctx := context.Background()

	// Empty directory created locally on A must sync to B.
	emptyDirA := filepath.Join(cfgA.SyncDir, "empty-folder")
	if err := os.MkdirAll(emptyDirA, 0o750); err != nil {
		t.Fatalf("mkdir empty: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A empty dir: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B empty dir: %v", err)
	}
	info, err := os.Stat(filepath.Join(cfgB.SyncDir, "empty-folder"))
	if err != nil || !info.IsDir() {
		t.Fatalf("expected empty-folder materialized on B, err=%v", err)
	}

	// Verify Linux case-collision detector selects canonical tracked entry and flags duplicate.
	items := []localItem{
		{pathNFC: "/docs/Readme.md", pathCI: "/docs/readme.md"},
		{pathNFC: "/docs/readme.md", pathCI: "/docs/readme.md"},
	}
	tracked := map[string]SyncedEntry{
		"/docs/Readme.md": {PathNFC: "/docs/Readme.md", EntryID: "e1"},
	}
	canon, collisions := detectCaseCollisions(items, tracked)
	if canon["/docs/readme.md"] != "/docs/Readme.md" {
		t.Fatalf("expected canonical /docs/Readme.md, got %q", canon["/docs/readme.md"])
	}
	if !collisions["/docs/readme.md"] || collisions["/docs/Readme.md"] {
		t.Fatalf("unexpected collision set: %+v", collisions)
	}
}
