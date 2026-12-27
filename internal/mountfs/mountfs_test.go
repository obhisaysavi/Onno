package mountfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/internal/syncengine"
)

type toggleableTransport struct {
	base    http.RoundTripper
	offline *atomic.Bool
}

func (t *toggleableTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.offline != nil && t.offline.Load() {
		return nil, errors.New("dial tcp 127.0.0.1: connect: connection refused")
	}
	return t.base.RoundTrip(req)
}

type testMountHub struct {
	t         *testing.T
	store     *store.Store
	auth      *auth.Service
	server    *httpapi.Server
	httpSrv   *httptest.Server
	adminPrin *auth.Principal
}

func newTestMountHub(t *testing.T) *testMountHub {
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
	adminPrin := &auth.Principal{User: *admin, IsSession: true}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           "0.1.0-test",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dataDir,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(hs.Close)

	return &testMountHub{
		t:         t,
		store:     st,
		auth:      authSvc,
		server:    srv,
		httpSrv:   hs,
		adminPrin: adminPrin,
	}
}

func (h *testMountHub) connectDevice(deviceName string, offline *atomic.Bool) (*syncengine.Engine, string) {
	h.t.Helper()
	ctx := context.Background()
	_, rawCode, err := h.auth.CreateConnectCode(ctx, h.adminPrin, deviceName, []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		h.t.Fatalf("create connect code: %v", err)
	}

	clientDir := h.t.TempDir()
	syncDir := filepath.Join(clientDir, "sync")
	if err := os.MkdirAll(syncDir, 0o750); err != nil {
		h.t.Fatalf("mkdir syncDir: %v", err)
	}

	cfg, err := syncengine.Connect(ctx, syncengine.ConnectOptions{
		HubURL:      h.httpSrv.URL,
		Code:        rawCode,
		ConfigPath:  filepath.Join(clientDir, "client.json"),
		SyncDir:     syncDir,
		StateDBPath: filepath.Join(clientDir, "state.db"),
	})
	if err != nil {
		h.t.Fatalf("connect %s: %v", deviceName, err)
	}

	var hc *http.Client
	if offline != nil {
		hc = &http.Client{
			Transport: &toggleableTransport{
				base:    http.DefaultTransport,
				offline: offline,
			},
		}
	}

	eng, err := syncengine.New(syncengine.EngineConfig{
		HubURL:      cfg.HubURL,
		BearerToken: cfg.BearerToken,
		TokenID:     cfg.TokenID,
		DeviceName:  cfg.DeviceName,
		SyncDir:     syncDir,
		StateDBPath: cfg.StateDBPath,
		ClientMode:  store.ClientModeMount,
		HTTPClient:  hc,
	})
	if err != nil {
		h.t.Fatalf("new engine: %v", err)
	}
	h.t.Cleanup(func() { _ = eng.Close() })
	return eng, syncDir
}

func uploadHelper(t *testing.T, eng *syncengine.Engine, remotePath string, content []byte, expectedRev *int) {
	t.Helper()
	tmp := filepath.Join(t.TempDir(), "upload.bin")
	if err := os.WriteFile(tmp, content, 0o600); err != nil {
		t.Fatalf("write temp upload: %v", err)
	}
	if _, err := eng.Client().UploadFile(context.Background(), tmp, remotePath, syncengine.UploadOptions{
		ExpectedRevision: expectedRev,
		ClientMode:       store.ClientModeSync,
	}); err != nil {
		t.Fatalf("upload %s: %v", remotePath, err)
	}
}

func readAllFromDrive(t *testing.T, vd *VirtualDrive, remotePath string) []byte {
	t.Helper()
	rc, _, err := vd.ReadFile(context.Background(), remotePath)
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", remotePath, err)
	}
	defer func() { _ = rc.Close() }()
	data, err := io.ReadAll(rc)
	if err != nil {
		t.Fatalf("ReadAll(%s): %v", remotePath, err)
	}
	return data
}

func TestVirtualDriveUnselectedCloudFolderReadableOnDemand(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	peer, _ := hub.connectDevice("peer-uploader", nil)
	uploadHelper(t, peer, "/synced/local.txt", []byte("in-allowlist"), nil)
	uploadHelper(t, peer, "/archive/cloud-only.txt", []byte("cloud-only-secret-data"), nil)

	eng, syncDir := hub.connectDevice("mount-laptop", nil)
	// Restrict selective sync allowlist to /synced ONLY.
	if _, err := eng.AddSyncFolder(ctx, "/synced"); err != nil {
		t.Fatalf("AddSyncFolder: %v", err)
	}
	if err := eng.SyncOnce(ctx); err != nil {
		t.Fatalf("SyncOnce: %v", err)
	}

	// Confirm /archive does NOT exist in local sync folder.
	if _, err := os.Stat(filepath.Join(syncDir, "archive")); !os.IsNotExist(err) {
		t.Fatalf("expected /archive to be absent from local sync dir, got err=%v", err)
	}

	// VirtualDrive MUST list and read /archive/cloud-only.txt on demand!
	vd, err := Open(eng, Options{
		StateDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Open VirtualDrive: %v", err)
	}
	defer func() { _ = vd.Close() }()

	rootEntries, err := vd.ReadDir(ctx, "/")
	if err != nil {
		t.Fatalf("ReadDir(/): %v", err)
	}
	foundArchive := false
	for _, e := range rootEntries {
		if e.PathNFC == "/archive" && e.IsDir {
			foundArchive = true
		}
	}
	if !foundArchive {
		t.Fatalf("expected /archive directory in ReadDir(/), got %+v", rootEntries)
	}

	got := readAllFromDrive(t, vd, "/archive/cloud-only.txt")
	if string(got) != "cloud-only-secret-data" {
		t.Fatalf("unexpected cloud-only content: %q", string(got))
	}

	// Still must not appear in local sync folder.
	if _, err := os.Stat(filepath.Join(syncDir, "archive")); !os.IsNotExist(err) {
		t.Fatalf("on-demand mount read should not materialize /archive in local sync dir")
	}
}

func TestVirtualDriveBoundedLRUCacheEviction(t *testing.T) {
	hub := newTestMountHub(t)

	peer, _ := hub.connectDevice("peer", nil)
	dataA := bytes.Repeat([]byte("A"), 4096)
	dataB := bytes.Repeat([]byte("B"), 4096)
	dataC := bytes.Repeat([]byte("C"), 4096)
	uploadHelper(t, peer, "/lru/a.bin", dataA, nil)
	uploadHelper(t, peer, "/lru/b.bin", dataB, nil)
	uploadHelper(t, peer, "/lru/c.bin", dataC, nil)

	eng, _ := hub.connectDevice("mount-lru", nil)
	// Cap cache at 9000 bytes (fits 2 files of 4096 bytes, must evict oldest on 3rd).
	vd, err := Open(eng, Options{
		StateDir:      t.TempDir(),
		MaxCacheBytes: 9000,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	if !bytes.Equal(readAllFromDrive(t, vd, "/lru/a.bin"), dataA) {
		t.Fatal("a.bin mismatch")
	}
	if !bytes.Equal(readAllFromDrive(t, vd, "/lru/b.bin"), dataB) {
		t.Fatal("b.bin mismatch")
	}
	// Touch a.bin so b.bin becomes the oldest (LRU victim).
	if !bytes.Equal(readAllFromDrive(t, vd, "/lru/a.bin"), dataA) {
		t.Fatal("a.bin hit mismatch")
	}
	stBefore := vd.Status()
	if stBefore.CacheHits < 1 {
		t.Fatalf("expected cache hit on second a.bin read, got hits=%d", stBefore.CacheHits)
	}

	// Reading c.bin should evict b.bin, keeping cache <= 9000 bytes.
	if !bytes.Equal(readAllFromDrive(t, vd, "/lru/c.bin"), dataC) {
		t.Fatal("c.bin mismatch")
	}
	stAfter := vd.Status()
	if stAfter.CacheBytes > 9000 {
		t.Fatalf("cache exceeded cap: %d > 9000", stAfter.CacheBytes)
	}
	if _, ok := vd.cache.GetMeta("/lru/b.bin"); ok {
		t.Fatal("expected oldest entry /lru/b.bin to be evicted")
	}
	if _, ok := vd.cache.GetMeta("/lru/a.bin"); !ok {
		t.Fatal("expected recently touched /lru/a.bin to remain cached")
	}

	// Evicted b.bin re-fetches cleanly from hub.
	if !bytes.Equal(readAllFromDrive(t, vd, "/lru/b.bin"), dataB) {
		t.Fatal("b.bin re-fetch mismatch")
	}
}

func TestVirtualDriveOfflineUncachedReturnsEIO(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	peer, _ := hub.connectDevice("peer", nil)
	uploadHelper(t, peer, "/docs/cached.txt", []byte("cached-ok"), nil)
	uploadHelper(t, peer, "/docs/uncached.txt", []byte("never-read-online"), nil)

	var offline atomic.Bool
	eng, _ := hub.connectDevice("mount-offline", &offline)
	vd, err := Open(eng, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	// Warm cache for cached.txt only.
	if got := string(readAllFromDrive(t, vd, "/docs/cached.txt")); got != "cached-ok" {
		t.Fatalf("unexpected cached.txt: %q", got)
	}

	// Go offline.
	offline.Store(true)

	// Cached file still readable offline.
	if got := string(readAllFromDrive(t, vd, "/docs/cached.txt")); got != "cached-ok" {
		t.Fatalf("expected cached file readable offline, got %q", got)
	}

	// Uncached file MUST return ErrOfflineUncached wrapping syscall.EIO.
	_, _, err = vd.ReadFile(ctx, "/docs/uncached.txt")
	if err == nil {
		t.Fatal("expected error reading uncached file while offline")
	}
	if !errors.Is(err, ErrOfflineUncached) {
		t.Fatalf("expected ErrOfflineUncached, got %v", err)
	}
	if !errors.Is(err, syscall.EIO) {
		t.Fatalf("expected error wrapping syscall.EIO, got %v", err)
	}
}

func TestVirtualDriveOfflineWritebackPersistenceMergeAndConflict(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	peer, _ := hub.connectDevice("peer-web", nil)
	mergeBase := "line 1\nline 2\nline 3\nline 4\nline 5\n"
	conflictBase := "alpha\nbeta\ngamma\n"
	uploadHelper(t, peer, "/notes/merge.txt", []byte(mergeBase), nil)
	uploadHelper(t, peer, "/notes/conflict.txt", []byte(conflictBase), nil)

	var offline atomic.Bool
	eng, _ := hub.connectDevice("mount-travel", &offline)
	stateDir := t.TempDir()

	vd, err := Open(eng, Options{StateDir: stateDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Warm cache for both files at revision 1.
	if got := string(readAllFromDrive(t, vd, "/notes/merge.txt")); got != mergeBase {
		t.Fatalf("mergeBase mismatch: %q", got)
	}
	if got := string(readAllFromDrive(t, vd, "/notes/conflict.txt")); got != conflictBase {
		t.Fatalf("conflictBase mismatch: %q", got)
	}

	// Go offline on mount client.
	offline.Store(true)

	// Edit merge.txt at bottom (line 5) and conflict.txt at middle (beta -> beta-mount) while offline.
	mountMergeEdit := "line 1\nline 2\nline 3\nline 4\nline 5 edited by mount\n"
	mountConflictEdit := "alpha\nbeta-mount\ngamma\n"
	if _, err := vd.WriteFile(ctx, "/notes/merge.txt", strings.NewReader(mountMergeEdit)); err != nil {
		t.Fatalf("offline WriteFile merge.txt: %v", err)
	}
	if _, err := vd.WriteFile(ctx, "/notes/conflict.txt", strings.NewReader(mountConflictEdit)); err != nil {
		t.Fatalf("offline WriteFile conflict.txt: %v", err)
	}

	// Verify local edits are served immediately while offline.
	if got := string(readAllFromDrive(t, vd, "/notes/merge.txt")); got != mountMergeEdit {
		t.Fatalf("offline local read merge.txt mismatch: %q", got)
	}
	if got := string(readAllFromDrive(t, vd, "/notes/conflict.txt")); got != mountConflictEdit {
		t.Fatalf("offline local read conflict.txt mismatch: %q", got)
	}
	if vd.Status().PendingWritebacks != 2 {
		t.Fatalf("expected 2 pending writebacks, got %d", vd.Status().PendingWritebacks)
	}

	// Simulate process restart: Close() and reopen VirtualDrive on the same stateDir while still offline!
	if err := vd.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	vd2, err := Open(eng, Options{StateDir: stateDir})
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = vd2.Close() }()

	if vd2.Status().PendingWritebacks != 2 {
		t.Fatalf("expected 2 persisted writebacks after restart, got %d", vd2.Status().PendingWritebacks)
	}
	if got := string(readAllFromDrive(t, vd2, "/notes/merge.txt")); got != mountMergeEdit {
		t.Fatalf("persisted offline read merge.txt mismatch: %q", got)
	}

	// Meanwhile, peer edits merge.txt at top (non-overlapping: line 1) and conflict.txt at middle (overlapping: beta -> beta-peer).
	rev1 := 1
	peerMergeEdit := "line 1 edited by peer\nline 2\nline 3\nline 4\nline 5\n"
	peerConflictEdit := "alpha\nbeta-peer\ngamma\n"
	uploadHelper(t, peer, "/notes/merge.txt", []byte(peerMergeEdit), &rev1)
	uploadHelper(t, peer, "/notes/conflict.txt", []byte(peerConflictEdit), &rev1)

	// Reconnect mount client and flush writeback queue with client_mode="mount".
	offline.Store(false)
	report, err := vd2.FlushWriteback(ctx)
	if err != nil {
		t.Fatalf("FlushWriteback: %v", err)
	}
	if report.Flushed != 2 || report.Remaining != 0 {
		t.Fatalf("unexpected flush report: %+v", report)
	}
	if report.Merged != 1 || report.Conflicts != 1 {
		t.Fatalf("expected 1 clean merge + 1 conflict copy, got %+v", report)
	}

	// Verify 3-way auto-merged result contains BOTH non-overlapping edits!
	mergedGot := string(readAllFromDrive(t, vd2, "/notes/merge.txt"))
	expectedMerged := "line 1 edited by peer\nline 2\nline 3\nline 4\nline 5 edited by mount\n"
	if mergedGot != expectedMerged {
		t.Fatalf("3-way auto-merge mismatch:\ngot:  %q\nwant: %q", mergedGot, expectedMerged)
	}

	// Verify overlapping conflict preserved hub head at canonical path AND saved mount edit as conflict copy!
	canonicalConflict := string(readAllFromDrive(t, vd2, "/notes/conflict.txt"))
	if canonicalConflict != peerConflictEdit {
		t.Fatalf("expected hub head at canonical path, got %q", canonicalConflict)
	}
	entries, err := vd2.ReadDir(ctx, "/notes")
	if err != nil {
		t.Fatalf("ReadDir(/notes): %v", err)
	}
	var conflictCopyPath string
	for _, e := range entries {
		if e.IsConflict && strings.HasPrefix(e.PathNFC, "/notes/conflict.conflict-") {
			conflictCopyPath = e.PathNFC
		}
	}
	if conflictCopyPath == "" {
		t.Fatalf("expected flagged conflict copy in /notes, got %+v", entries)
	}
	if got := string(readAllFromDrive(t, vd2, conflictCopyPath)); got != mountConflictEdit {
		t.Fatalf("conflict copy content mismatch: got %q, want %q", got, mountConflictEdit)
	}
}

func TestVirtualDriveDiskReserveENOSPC(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	var offline atomic.Bool
	offline.Store(true)
	eng, _ := hub.connectDevice("mount-enospc", &offline)

	// Simulate 100 GiB disk with only 2 GiB free (reserve = clamp(5% of 100 GiB = 5 GiB, 1 GiB, 10 GiB) = 5 GiB).
	lowSpaceFn := func(_ string) (blobs.DiskStats, error) {
		return blobs.DiskStats{
			TotalBytes: 100 << 30,
			FreeBytes:  2 << 30,
		}, nil
	}

	vd, err := Open(eng, Options{
		StateDir:    t.TempDir(),
		DiskSpaceFn: lowSpaceFn,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	_, err = vd.WriteFile(ctx, "/docs/blocked.txt", strings.NewReader("must-fail-enospc"))
	if err == nil {
		t.Fatal("expected ENOSPC error when disk free space is below reserve")
	}
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("expected error wrapping syscall.ENOSPC, got %v", err)
	}
	if !errors.Is(err, ErrNoSpace) {
		t.Fatalf("expected ErrNoSpace, got %v", err)
	}
}

func TestVirtualDriveLargeMultiChunkStreamingSHA256(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	eng, _ := hub.connectDevice("mount-large", nil)
	vd, err := Open(eng, Options{
		StateDir:      t.TempDir(),
		MaxCacheBytes: 16 << 20,
	})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = vd.Close() }()

	// Build a deterministic 5.2 MiB (> 4 MiB chunk boundary) payload.
	const totalSize = 5*1024*1024 + 200*1024
	payload := make([]byte, totalSize)
	for i := range payload {
		payload[i] = byte((i*31 + 17) & 0xff)
	}
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	meta, err := vd.WriteFile(ctx, "/big/stream-5mb.bin", bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("WriteFile 5.2MiB: %v", err)
	}
	if meta.Size != totalSize || !strings.EqualFold(meta.SHA256, wantHex) {
		t.Fatalf("upload meta mismatch: size=%d sha=%s want=%s", meta.Size, meta.SHA256, wantHex)
	}

	// Evict from cache so ReadFile streams directly from hub across multiple chunks.
	vd.cache.Remove("/big/stream-5mb.bin")

	rc, readMeta, err := vd.ReadFile(ctx, "/big/stream-5mb.bin")
	if err != nil {
		t.Fatalf("ReadFile 5.2MiB: %v", err)
	}
	h := sha256.New()
	n, err := io.Copy(h, rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("stream copy: %v", err)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if n != totalSize || gotHex != wantHex || !strings.EqualFold(readMeta.SHA256, wantHex) {
		t.Fatalf("streaming read mismatch: n=%d got=%s want=%s", n, gotHex, wantHex)
	}

	// Verify ReadRange across the 4 MiB chunk boundary.
	rangeOff := int64(4*1024*1024 - 128)
	rangeLen := int64(256)
	slice, err := vd.ReadRange(ctx, "/big/stream-5mb.bin", rangeOff, rangeLen)
	if err != nil {
		t.Fatalf("ReadRange: %v", err)
	}
	if !bytes.Equal(slice, payload[rangeOff:rangeOff+rangeLen]) {
		t.Fatal("ReadRange bytes across 4 MiB chunk boundary did not match")
	}
}

func TestVirtualDriveCleanUnmountRejectsOperations(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()

	eng, _ := hub.connectDevice("mount-close", nil)
	vd, err := Open(eng, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	if err := vd.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, err := vd.ReadDir(ctx, "/"); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("ReadDir after Close: want ErrNotMounted, got %v", err)
	}
	if _, err := vd.Stat(ctx, "/a.txt"); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("Stat after Close: want ErrNotMounted, got %v", err)
	}
	if _, _, err := vd.ReadFile(ctx, "/a.txt"); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("ReadFile after Close: want ErrNotMounted, got %v", err)
	}
	if _, err := vd.ReadRange(ctx, "/a.txt", 0, 10); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("ReadRange after Close: want ErrNotMounted, got %v", err)
	}
	if _, err := vd.WriteFile(ctx, "/a.txt", strings.NewReader("x")); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("WriteFile after Close: want ErrNotMounted, got %v", err)
	}
	if err := vd.DeleteFile(ctx, "/a.txt"); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("DeleteFile after Close: want ErrNotMounted, got %v", err)
	}
	if _, err := vd.RenameFile(ctx, "/a.txt", "/b.txt"); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("RenameFile after Close: want ErrNotMounted, got %v", err)
	}
	if _, err := vd.FlushWriteback(ctx); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("FlushWriteback after Close: want ErrNotMounted, got %v", err)
	}
}

type mockOSDriver struct {
	available  bool
	createLive bool
}

func (d mockOSDriver) Probe() DriverProbeResult {
	return DriverProbeResult{
		OS:         "testos",
		Arch:       "amd64",
		Driver:     "mock-driver",
		Available:  d.available,
		CGOEnabled: false,
		SetupHint:  "Install mock-driver to mount",
		Detail:     fmt.Sprintf("available=%v", d.available),
	}
}

func (d mockOSDriver) Mount(ctx context.Context, _ *VirtualDrive, mountpoint string) (ActiveDriverMount, error) {
	if !d.available {
		return nil, driverUnavailableError(d.Probe())
	}
	if d.createLive {
		if err := os.MkdirAll(mountpoint, 0o750); err != nil {
			return nil, err
		}
	}
	return newContextDriverMount(ctx, mountpoint), nil
}

func (mockOSDriver) Unmount(_ string) error { return nil }

func TestMountFailsIfDriverDoesNotExposeWorkingFilesystem(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()
	eng, _ := hub.connectDevice("mount-nostub", nil)
	stateDir := t.TempDir()
	mp := filepath.Join(t.TempDir(), "nonexistent-mount")

	// A stub driver that reports success without actually exposing a readable filesystem at mp MUST FAIL!
	if _, err := Mount(ctx, Options{
		Engine:     eng,
		Mountpoint: mp,
		StateDir:   stateDir,
		Driver:     mockOSDriver{available: true, createLive: false},
	}); !errors.Is(err, ErrMountVerificationFailed) {
		t.Fatalf("expected ErrMountVerificationFailed when driver does not expose a working filesystem, got %v", err)
	}
}

func TestMountAndUnmountRegistryLifecycle(t *testing.T) {
	hub := newTestMountHub(t)
	ctx := context.Background()
	eng, _ := hub.connectDevice("mount-reg", nil)
	stateDir := t.TempDir()
	mp := filepath.Join(t.TempDir(), "mnt")

	// Unavailable driver returns actionable error.
	if _, err := Mount(ctx, Options{
		Engine:     eng,
		Mountpoint: mp,
		StateDir:   stateDir,
		Driver:     mockOSDriver{available: false},
	}); !errors.Is(err, ErrDriverUnavailable) {
		t.Fatalf("expected ErrDriverUnavailable, got %v", err)
	}

	// Available driver that exposes a live mountpoint registers in mounts.json and unmounts cleanly.
	mounted, err := Mount(ctx, Options{
		Engine:        eng,
		Mountpoint:    mp,
		StateDir:      stateDir,
		FlushInterval: 50 * time.Millisecond,
		Driver:        mockOSDriver{available: true, createLive: true},
	})
	if err != nil {
		t.Fatalf("Mount: %v", err)
	}

	list, err := ListMounts(stateDir)
	if err != nil || len(list) != 1 {
		t.Fatalf("expected 1 active mount in registry, got len=%d err=%v", len(list), err)
	}

	if err := mounted.Unmount(); err != nil {
		t.Fatalf("Unmount: %v", err)
	}

	listAfter, err := ListMounts(stateDir)
	if err != nil || len(listAfter) != 0 {
		t.Fatalf("expected 0 active mounts after unmount, got len=%d err=%v", len(listAfter), err)
	}
	if _, err := mounted.Drive.ReadDir(ctx, "/"); !errors.Is(err, ErrNotMounted) {
		t.Fatalf("expected ErrNotMounted after Unmount, got %v", err)
	}
}
