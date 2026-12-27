//go:build darwin

package mountfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-billy/v5"
	nfs "github.com/willscott/go-nfs"
	nfshelper "github.com/willscott/go-nfs/helpers"

	"github.com/onno-drive/onno/internal/drive"
)

type darwinDriver struct{}

func defaultOSDriver() OSDriver {
	return darwinDriver{}
}

func (darwinDriver) Probe() DriverProbeResult {
	setupHint := "Ensure macOS loopback networking and /sbin/mount_nfs are available, or use `onno sync`"

	if _, err := os.Stat("/sbin/mount_nfs"); err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "Loopback NFSv3 (no kext)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("/sbin/mount_nfs not found: %v", err),
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "Loopback NFSv3 (no kext)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("loopback bind 127.0.0.1:0 failed: %v", err),
		}
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "Loopback NFSv3 (no kext)",
		Available:  true,
		CGOEnabled: false,
		Detail:     fmt.Sprintf("loopback NFS bind verified on %s (/sbin/mount_nfs present, no kext)", addr),
	}
}

func (d darwinDriver) Mount(ctx context.Context, vd *VirtualDrive, mountpoint string) (ActiveDriverMount, error) {
	probe := d.Probe()
	if !probe.Available {
		return nil, driverUnavailableError(probe)
	}
	if vd == nil {
		return nil, errors.New("mountfs: VirtualDrive is required")
	}
	if err := os.MkdirAll(mountpoint, 0o750); err != nil {
		return nil, fmt.Errorf("mountfs: create mountpoint %s: %w", mountpoint, err)
	}
	handleDir := filepath.Join(vd.stateDir, "open-handles")
	if err := os.MkdirAll(handleDir, 0o700); err != nil {
		return nil, fmt.Errorf("mountfs: create open-handles dir: %w", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("mountfs: listen loopback NFS: %w", err)
	}
	tcpAddr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, errors.New("mountfs: unexpected loopback listener address")
	}

	bfs := newOnnoBillyFS(ctx, vd, handleDir)
	handler := nfshelper.NewCachingHandler(nfshelper.NewNullAuthHandler(bfs), 1024)

	serveDone := make(chan struct{})
	go func() {
		defer close(serveDone)
		_ = nfs.Serve(ln, handler)
	}()

	// Mount loopback NFSv3 without kernel extensions.
	mountOpts := fmt.Sprintf("nolocks,vers=3,tcp,rsize=131072,wsize=131072,port=%d,mountport=%d", tcpAddr.Port, tcpAddr.Port)
	cmd := exec.CommandContext(ctx, "/sbin/mount_nfs", "-o", mountOpts, "127.0.0.1:/", mountpoint) //nolint:gosec // local loopback NFSv3 mount.
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("mountfs: /sbin/mount_nfs failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}

	m := &darwinActiveMount{
		listener:   ln,
		mountpoint: mountpoint,
		doneCh:     serveDone,
	}

	go func() {
		select {
		case <-ctx.Done():
			_ = m.Unmount()
		case <-serveDone:
		}
	}()

	return m, nil
}

func (darwinDriver) Unmount(mountpoint string) error {
	if _, err := os.Stat("/sbin/umount"); err == nil {
		if out, err := exec.Command("/sbin/umount", mountpoint).CombinedOutput(); err != nil { //nolint:gosec // mountpoint is user-supplied CLI path.
			return fmt.Errorf("umount %s: %v (%s)", mountpoint, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

type darwinActiveMount struct {
	listener   net.Listener
	mountpoint string
	doneCh     chan struct{}
	once       sync.Once
}

func (m *darwinActiveMount) Unmount() error {
	var unmountErr error
	m.once.Do(func() {
		if _, err := os.Stat("/sbin/umount"); err == nil {
			if out, err := exec.Command("/sbin/umount", m.mountpoint).CombinedOutput(); err != nil { //nolint:gosec // mountpoint is user-supplied CLI path.
				unmountErr = fmt.Errorf("umount %s: %v (%s)", m.mountpoint, err, strings.TrimSpace(string(out)))
			}
		}
		if m.listener != nil {
			_ = m.listener.Close()
		}
		select {
		case <-m.doneCh:
		case <-time.After(5 * time.Second):
		}
	})
	return unmountErr
}

func (m *darwinActiveMount) Wait() error {
	<-m.doneCh
	return nil
}

// onnoBillyFS adapts *VirtualDrive to go-billy's billy.Filesystem for loopback NFSv3.
type onnoBillyFS struct {
	ctx       context.Context
	vd        *VirtualDrive
	handleDir string
	root      string
}

func newOnnoBillyFS(ctx context.Context, vd *VirtualDrive, handleDir string) billy.Filesystem {
	return &onnoBillyFS{ctx: ctx, vd: vd, handleDir: handleDir, root: "/"}
}

func (f *onnoBillyFS) abs(p string) string {
	cleaned := path.Clean("/" + strings.TrimPrefix(strings.ReplaceAll(p, "\\", "/"), "/"))
	if f.root == "/" || f.root == "" {
		return cleaned
	}
	return path.Clean(path.Join(f.root, cleaned))
}

func (f *onnoBillyFS) Create(filename string) (billy.File, error) {
	return f.OpenFile(filename, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
}

func (f *onnoBillyFS) Open(filename string) (billy.File, error) {
	return f.OpenFile(filename, os.O_RDONLY, 0)
}

func (f *onnoBillyFS) OpenFile(filename string, flag int, _ os.FileMode) (billy.File, error) {
	remote := f.abs(filename)
	acc := flag & (os.O_RDONLY | os.O_WRONLY | os.O_RDWR)
	writable := acc == os.O_WRONLY || acc == os.O_RDWR || (flag&os.O_CREATE) != 0 || (flag&os.O_TRUNC) != 0

	stage, err := os.CreateTemp(f.handleDir, "onno-nfs-*.tmp")
	if err != nil {
		return nil, err
	}
	stagePath := stage.Name()

	// Populate existing bytes unless truncating.
	if (flag & os.O_TRUNC) == 0 {
		if rc, _, err := f.vd.ReadFile(f.ctx, remote); err == nil {
			_, copyErr := io.Copy(stage, rc)
			_ = rc.Close()
			if copyErr != nil {
				_ = stage.Close()
				_ = os.Remove(stagePath)
				return nil, copyErr
			}
			_, _ = stage.Seek(0, io.SeekStart)
		} else if !writable {
			_ = stage.Close()
			_ = os.Remove(stagePath)
			return nil, os.ErrNotExist
		}
	}

	if (flag & os.O_APPEND) != 0 {
		_, _ = stage.Seek(0, io.SeekEnd)
	}

	return &onnoBillyFile{
		fs:        f,
		remote:    remote,
		stage:     stage,
		stagePath: stagePath,
		writable:  writable,
		dirty:     (flag&os.O_CREATE) != 0 || (flag&os.O_TRUNC) != 0,
	}, nil
}

func (f *onnoBillyFS) Stat(filename string) (os.FileInfo, error) {
	remote := f.abs(filename)
	if remote == "/" {
		return onnoFileInfo{name: "/", isDir: true, modTime: time.Now()}, nil
	}
	meta, err := f.vd.Stat(f.ctx, remote)
	if err != nil {
		return nil, os.ErrNotExist
	}
	return fileInfoFromMeta(meta), nil
}

func (f *onnoBillyFS) Lstat(filename string) (os.FileInfo, error) {
	return f.Stat(filename)
}

func (f *onnoBillyFS) Rename(oldpath, newpath string) error {
	_, err := f.vd.RenameFile(f.ctx, f.abs(oldpath), f.abs(newpath))
	return err
}

func (f *onnoBillyFS) Remove(filename string) error {
	return f.vd.DeleteFile(f.ctx, f.abs(filename))
}

func (f *onnoBillyFS) Join(elem ...string) string {
	return path.Join(elem...)
}

func (f *onnoBillyFS) TempFile(dir, prefix string) (billy.File, error) {
	name := path.Join(dir, fmt.Sprintf("%s%d", prefix, time.Now().UnixNano()))
	return f.Create(name)
}

func (f *onnoBillyFS) ReadDir(p string) ([]os.FileInfo, error) {
	entries, err := f.vd.ReadDir(f.ctx, f.abs(p))
	if err != nil {
		return nil, err
	}
	out := make([]os.FileInfo, 0, len(entries))
	for i := range entries {
		out = append(out, fileInfoFromMeta(&entries[i]))
	}
	return out, nil
}

func (f *onnoBillyFS) MkdirAll(filename string, _ os.FileMode) error {
	remote := f.abs(filename)
	if remote == "/" {
		return nil
	}
	parts := strings.Split(strings.Trim(remote, "/"), "/")
	cur := ""
	for _, part := range parts {
		cur += "/" + part
		if _, err := f.vd.Stat(f.ctx, cur); err == nil {
			continue
		}
		if _, err := f.vd.Mkdir(f.ctx, cur); err != nil {
			return err
		}
	}
	return nil
}

func (f *onnoBillyFS) Symlink(_, _ string) error { return billy.ErrNotSupported }
func (f *onnoBillyFS) Readlink(_ string) (string, error) {
	return "", billy.ErrNotSupported
}

func (f *onnoBillyFS) Chroot(p string) (billy.Filesystem, error) {
	return &onnoBillyFS{ctx: f.ctx, vd: f.vd, handleDir: f.handleDir, root: f.abs(p)}, nil
}

func (f *onnoBillyFS) Root() string { return f.root }

func (f *onnoBillyFS) Capabilities() billy.Capability {
	return billy.ReadCapability | billy.WriteCapability | billy.ReadAndWriteCapability | billy.TruncateCapability
}

type onnoFileInfo struct {
	name    string
	size    int64
	isDir   bool
	modTime time.Time
}

func fileInfoFromMeta(meta *drive.EntryMeta) os.FileInfo {
	ts := meta.UpdatedAt
	if ts.IsZero() {
		ts = meta.CreatedAt
	}
	if ts.IsZero() {
		ts = time.Now()
	}
	name := meta.Name
	if name == "" {
		name = path.Base(meta.PathNFC)
	}
	return onnoFileInfo{
		name:    name,
		size:    meta.Size,
		isDir:   meta.IsDir,
		modTime: ts,
	}
}

func (i onnoFileInfo) Name() string { return i.name }
func (i onnoFileInfo) Size() int64  { return i.size }
func (i onnoFileInfo) Mode() fs.FileMode {
	if i.isDir {
		return fs.ModeDir | 0o755
	}
	return 0o644
}
func (i onnoFileInfo) ModTime() time.Time { return i.modTime }
func (i onnoFileInfo) IsDir() bool        { return i.isDir }
func (i onnoFileInfo) Sys() any           { return nil }

type onnoBillyFile struct {
	fs        *onnoBillyFS
	remote    string
	stage     *os.File
	stagePath string
	writable  bool
	dirty     bool
	closed    bool
	mu        sync.Mutex
}

func (f *onnoBillyFile) Name() string { return f.remote }

func (f *onnoBillyFile) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stage.Read(p)
}

func (f *onnoBillyFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stage.ReadAt(p, off)
}

func (f *onnoBillyFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.writable {
		return 0, os.ErrPermission
	}
	n, err := f.stage.Write(p)
	if n > 0 {
		f.dirty = true
	}
	return n, err
}

func (f *onnoBillyFile) Seek(offset int64, whence int) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stage.Seek(offset, whence)
}

func (f *onnoBillyFile) Truncate(size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.writable {
		return os.ErrPermission
	}
	if err := f.stage.Truncate(size); err != nil {
		return err
	}
	f.dirty = true
	return nil
}

func (f *onnoBillyFile) Lock() error   { return nil }
func (f *onnoBillyFile) Unlock() error { return nil }

func (f *onnoBillyFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return nil
	}
	f.closed = true
	var commitErr error
	if f.dirty && f.writable {
		if _, err := f.stage.Seek(0, io.SeekStart); err == nil {
			_, commitErr = f.fs.vd.WriteFile(f.fs.ctx, f.remote, f.stage)
		} else {
			commitErr = err
		}
	}
	_ = f.stage.Close()
	_ = os.Remove(f.stagePath)
	return commitErr
}
