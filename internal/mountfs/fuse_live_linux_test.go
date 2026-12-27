//go:build linux

package mountfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// TestLinuxFUSE3LiveMountOperations proves real Linux FUSE3 (/dev/fuse + fusermount3)
// kernel filesystem operations through a real mounted folder: read, write, rename, delete,
// mkdir, shell cp/cat/ls, offline writeback, and reconnect flush.
func TestLinuxFUSE3LiveMountOperations(t *testing.T) {
	probe := ProbeDriver()
	if !probe.Available {
		t.Skipf("Linux FUSE3 unavailable: %s", probe.Detail)
	}

	ctx := context.Background()
	hub := newTestMountHub(t)

	var offline atomic.Bool
	eng, _ := hub.connectDevice("linux-fuse3", &offline)
	verifyEng, _ := hub.connectDevice("linux-verifier", nil)

	// Seed files on the hub before mounting: one will be read online (cached),
	// one will stay uncached to test offline EIO.
	uploadHelper(t, verifyEng, "/welcome.txt", []byte("hello from linux fuse3 hub\n"), nil)
	uploadHelper(t, verifyEng, "/uncached.txt", []byte("never cached before offline\n"), nil)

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

	// 1. Read existing hub file through real mounted folder.
	got, err := os.ReadFile(filepath.Join(mountpoint, "welcome.txt"))
	if err != nil {
		t.Fatalf("read mounted welcome.txt: %v", err)
	}
	if string(got) != "hello from linux fuse3 hub\n" {
		t.Fatalf("welcome.txt mismatch: %q", string(got))
	}

	// 2. Mkdir + Write via POSIX os.WriteFile and shell cp.
	subDir := filepath.Join(mountpoint, "notes")
	if err := os.Mkdir(subDir, 0o755); err != nil {
		t.Fatalf("mkdir notes: %v", err)
	}
	notePath := filepath.Join(subDir, "todo.md")
	if err := os.WriteFile(notePath, []byte("line 1\nline 2\n"), 0o644); err != nil {
		t.Fatalf("write todo.md: %v", err)
	}
	if hubBytes := downloadFromHub("/notes/todo.md"); string(hubBytes) != "line 1\nline 2\n" {
		t.Fatalf("hub /notes/todo.md mismatch: %q", string(hubBytes))
	}

	// Shell cp + cat verification through real VFS.
	srcTmp := filepath.Join(t.TempDir(), "copied.txt")
	if err := os.WriteFile(srcTmp, []byte("copied via linux cp\n"), 0o644); err != nil {
		t.Fatalf("write srcTmp: %v", err)
	}
	if out, err := exec.Command("cp", srcTmp, filepath.Join(subDir, "copied.txt")).CombinedOutput(); err != nil {
		t.Fatalf("cp into mount failed: %v (%s)", err, string(out))
	}
	catOut, err := exec.Command("cat", filepath.Join(subDir, "copied.txt")).CombinedOutput()
	if err != nil {
		t.Fatalf("cat from mount failed: %v (%s)", err, string(catOut))
	}
	if string(catOut) != "copied via linux cp\n" {
		t.Fatalf("cat mismatch: %q", string(catOut))
	}

	// 3. Rename through real mounted folder.
	renamedPath := filepath.Join(subDir, "renamed.md")
	if err := os.Rename(notePath, renamedPath); err != nil {
		t.Fatalf("rename todo.md -> renamed.md: %v", err)
	}
	if hubBytes := downloadFromHub("/notes/renamed.md"); string(hubBytes) != "line 1\nline 2\n" {
		t.Fatalf("hub /notes/renamed.md mismatch: %q", string(hubBytes))
	}

	// 4. Delete through real mounted folder.
	if err := os.Remove(filepath.Join(subDir, "copied.txt")); err != nil {
		t.Fatalf("remove copied.txt: %v", err)
	}
	entries, err := os.ReadDir(subDir)
	if err != nil {
		t.Fatalf("readdir notes: %v", err)
	}
	for _, e := range entries {
		if e.Name() == "copied.txt" {
			t.Fatalf("copied.txt still present after delete")
		}
	}

	// List root while online so /uncached.txt metadata is known, without reading its body.
	if _, err := os.ReadDir(mountpoint); err != nil {
		t.Fatalf("readdir mountpoint before offline: %v", err)
	}

	// 5. Offline uncached read MUST return EIO (not ENOENT), while cached read & offline write succeed.
	offline.Store(true)
	if _, err := os.ReadFile(filepath.Join(mountpoint, "uncached.txt")); err == nil {
		t.Fatalf("expected offline uncached read to fail with EIO, got nil")
	} else if !errors.Is(err, syscall.EIO) {
		t.Fatalf("expected syscall.EIO for offline uncached read, got: %v", err)
	}
	if cachedBytes, err := os.ReadFile(filepath.Join(mountpoint, "welcome.txt")); err != nil || string(cachedBytes) != "hello from linux fuse3 hub\n" {
		t.Fatalf("expected cached offline read of welcome.txt to succeed, err=%v got=%q", err, string(cachedBytes))
	}
	offlineFile := filepath.Join(subDir, "offline-edit.txt")
	if err := os.WriteFile(offlineFile, []byte("written while offline on linux\n"), 0o644); err != nil {
		t.Fatalf("offline write failed: %v", err)
	}
	if st := mounted.Drive.Status(); st.PendingWritebacks == 0 {
		t.Fatalf("expected queued writeback while offline, got 0")
	}

	// Reconnect and flush.
	offline.Store(false)
	report, err := mounted.Drive.FlushWriteback(ctx)
	if err != nil {
		t.Fatalf("FlushWriteback: %v", err)
	}
	if report.Flushed == 0 {
		t.Fatalf("expected >=1 flushed writeback, got %+v", report)
	}
	if hubBytes := downloadFromHub("/notes/offline-edit.txt"); !bytes.Equal(hubBytes, []byte("written while offline on linux\n")) {
		t.Fatalf("hub offline-edit.txt mismatch: %q", string(hubBytes))
	}

	// Verify ls output through mountpoint.
	lsOut, err := exec.Command("ls", "-1", mountpoint).CombinedOutput()
	if err != nil {
		t.Fatalf("ls mountpoint failed: %v (%s)", err, string(lsOut))
	}
	if !strings.Contains(string(lsOut), "welcome.txt") || !strings.Contains(string(lsOut), "notes") {
		t.Fatalf("unexpected ls output: %q", string(lsOut))
	}
}
