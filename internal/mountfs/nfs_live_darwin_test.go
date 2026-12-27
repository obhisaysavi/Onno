//go:build darwin

package mountfs

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// TestDarwinLoopbackNFSLiveMountOperations proves real macOS loopback NFSv3 (/sbin/mount_nfs)
// kernel filesystem operations through a real mounted folder: read, write, rename, delete,
// mkdir, offline writeback, and reconnect flush.
func TestDarwinLoopbackNFSLiveMountOperations(t *testing.T) {
	probe := ProbeDriver()
	if !probe.Available {
		t.Skipf("macOS loopback NFS unavailable: %s", probe.Detail)
	}

	ctx := context.Background()
	hub := newTestMountHub(t)

	var offline atomic.Bool
	eng, _ := hub.connectDevice("darwin-nfs", &offline)
	verifyEng, _ := hub.connectDevice("darwin-verifier", nil)

	uploadHelper(t, verifyEng, "/welcome.txt", []byte("hello from macos nfs hub\n"), nil)

	mountpoint := filepath.Join(t.TempDir(), "mnt")
	stateDir := filepath.Join(t.TempDir(), "state")

	mounted, err := Mount(ctx, Options{
		Engine:        eng,
		Mountpoint:    mountpoint,
		StateDir:      stateDir,
		MaxCacheBytes: 32 * 1024 * 1024,
		FlushInterval: 1 * time.Hour,
	})
	if err != nil {
		t.Fatalf("Mount(%s): %v", mountpoint, err)
	}
	defer func() {
		if uErr := mounted.Unmount(); uErr != nil {
			t.Errorf("Unmount(%s): %v", mountpoint, uErr)
		}
	}()

	downloadFromHub := func(remotePath string) []byte {
		t.Helper()
		rc, _, err := verifyEng.Client().DownloadStream(ctx, remotePath, "", 0)
		if err != nil {
			t.Fatalf("DownloadStream(%s): %v", remotePath, err)
		}
		defer func() { _ = rc.Close() }()
		b, err := io.ReadAll(rc)
		if err != nil {
			t.Fatalf("ReadAll(%s): %v", remotePath, err)
		}
		return b
	}

	// 1. Read existing file.
	got, err := os.ReadFile(filepath.Join(mountpoint, "welcome.txt"))
	if err != nil {
		t.Fatalf("read mounted welcome.txt: %v", err)
	}
	if string(got) != "hello from macos nfs hub\n" {
		t.Fatalf("welcome.txt mismatch: %q", string(got))
	}

	// 2. Mkdir + Write + Rename + Delete.
	subDir := filepath.Join(mountpoint, "notes")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatalf("mkdir notes: %v", err)
	}
	notePath := filepath.Join(subDir, "todo.md")
	if err := os.WriteFile(notePath, []byte("macos nfs write\n"), 0o644); err != nil {
		t.Fatalf("write todo.md: %v", err)
	}
	if hubBytes := downloadFromHub("/notes/todo.md"); string(hubBytes) != "macos nfs write\n" {
		t.Fatalf("hub /notes/todo.md mismatch: %q", string(hubBytes))
	}

	renamedPath := filepath.Join(subDir, "renamed.md")
	if err := os.Rename(notePath, renamedPath); err != nil {
		t.Fatalf("rename: %v", err)
	}
	if hubBytes := downloadFromHub("/notes/renamed.md"); string(hubBytes) != "macos nfs write\n" {
		t.Fatalf("hub /notes/renamed.md mismatch: %q", string(hubBytes))
	}

	if err := os.Remove(renamedPath); err != nil {
		t.Fatalf("remove: %v", err)
	}

	// 3. Offline write + reconnect flush.
	offline.Store(true)
	if err := os.WriteFile(filepath.Join(subDir, "offline.txt"), []byte("offline macos\n"), 0o644); err != nil {
		t.Fatalf("offline write: %v", err)
	}
	offline.Store(false)
	if _, err := mounted.Drive.FlushWriteback(ctx); err != nil {
		t.Fatalf("FlushWriteback: %v", err)
	}
	if hubBytes := downloadFromHub("/notes/offline.txt"); !bytes.Equal(hubBytes, []byte("offline macos\n")) {
		t.Fatalf("hub offline.txt mismatch: %q", string(hubBytes))
	}
}
