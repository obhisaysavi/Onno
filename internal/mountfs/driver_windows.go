//go:build windows

package mountfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/winfsp/cgofuse/fuse"

	"github.com/onno-drive/onno/internal/drive"
)

type windowsDriver struct{}

func defaultOSDriver() OSDriver {
	return windowsDriver{}
}

func (windowsDriver) Probe() DriverProbeResult {
	dllName := "winfsp-x64.dll"
	if runtime.GOARCH == "arm64" {
		dllName = "winfsp-a64.dll"
	}

	candidates := []string{
		`C:\Program Files (x86)\WinFsp\bin\` + dllName,
		`C:\Program Files\WinFsp\bin\` + dllName,
	}

	var foundPath string
	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			foundPath = p
			break
		}
	}

	setupHint := "Install WinFsp with: winget install -e --id WinFsp.WinFsp (or use `onno sync` for local folder sync)"
	if foundPath == "" {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "WinFsp (" + dllName + ")",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("WinFsp runtime DLL not installed (checked %v)", candidates),
		}
	}

	// Dynamic pure-Go CGO_ENABLED=0 load of WinFsp DLL under WinFsp FLOSS exception.
	dll := syscall.NewLazyDLL(foundPath)
	if err := dll.Load(); err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "WinFsp (" + dllName + ")",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("found %s but Load() failed: %v", foundPath, err),
		}
	}

	proc := dll.NewProc("FspFileSystemCreate")
	if err := proc.Find(); err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "WinFsp (" + dllName + ")",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("loaded %s but FspFileSystemCreate lookup failed: %v", foundPath, err),
		}
	}

	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "WinFsp (" + dllName + ")",
		Available:  true,
		CGOEnabled: false,
		Detail:     fmt.Sprintf("loaded %s via cgofuse nocgo (CGO_ENABLED=0)", foundPath),
	}
}

func normalizeWindowsMountpoint(mp string) string {
	s := strings.TrimSpace(mp)
	// WinFsp expects bare drive letters as "Z:" (without trailing backslash).
	if len(s) == 3 && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return s[:2]
	}
	return s
}

func (d windowsDriver) Mount(ctx context.Context, vd *VirtualDrive, mountpoint string) (ActiveDriverMount, error) {
	probe := d.Probe()
	if !probe.Available {
		return nil, driverUnavailableError(probe)
	}
	if vd == nil {
		return nil, errors.New("mountfs: VirtualDrive is required")
	}

	handleDir := filepath.Join(vd.stateDir, "open-handles")
	if err := os.MkdirAll(handleDir, 0o700); err != nil {
		return nil, fmt.Errorf("mountfs: create open-handles dir: %w", err)
	}

	winFS := newWinFspFS(ctx, vd, handleDir)
	host := fuse.NewFileSystemHost(winFS)
	host.SetCapReaddirPlus(true)

	mp := normalizeWindowsMountpoint(mountpoint)
	doneCh := make(chan bool, 1)
	go func() {
		ok := host.Mount(mp, []string{"-o", "volname=Onno", "-o", "uid=-1", "-o", "gid=-1"})
		doneCh <- ok
		close(doneCh)
	}()

	// Wait until WinFsp invokes Init() or host.Mount fails early.
	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()

	select {
	case <-winFS.initCh:
		// Filesystem initialized in WinFsp; wait briefly for Windows kernel drive symlink to become live.
		readyDeadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(readyDeadline) {
			if err := verifyLiveMountpoint(mp); err == nil {
				break
			}
			select {
			case ok := <-doneCh:
				return nil, fmt.Errorf("mountfs: WinFsp mount at %s exited during startup (ok=%v)", mp, ok)
			case <-ctx.Done():
				host.Unmount()
				return nil, ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
	case ok := <-doneCh:
		return nil, fmt.Errorf("mountfs: WinFsp mount at %s exited before initialization (ok=%v)", mp, ok)
	case <-timer.C:
		host.Unmount()
		return nil, fmt.Errorf("mountfs: timed out waiting for WinFsp mount at %s", mp)
	case <-ctx.Done():
		host.Unmount()
		return nil, ctx.Err()
	}

	m := &winFspActiveMount{
		host:   host,
		fs:     winFS,
		doneCh: doneCh,
	}

	go func() {
		select {
		case <-ctx.Done():
			_ = m.Unmount()
		case <-doneCh:
		}
	}()

	return m, nil
}

func (windowsDriver) Unmount(_ string) error {
	return nil
}

type winFspActiveMount struct {
	host        *fuse.FileSystemHost
	fs          *winFspFS
	doneCh      <-chan bool
	unmountOnce sync.Once
}

func (m *winFspActiveMount) Unmount() error {
	m.unmountOnce.Do(func() {
		m.host.Unmount()
		<-m.doneCh
		m.fs.closeAllHandles()
	})
	return nil
}

func (m *winFspActiveMount) Wait() error {
	<-m.doneCh
	return nil
}

// --- WinFsp cgofuse FileSystemInterface implementation backed by VirtualDrive ---

type winFileHandle struct {
	mu           sync.Mutex
	path         string
	writable     bool
	dirty        bool
	tmpFile      *os.File
	tmpPath      string
	size         int64
	readFile     *os.File
	readStream   io.ReadCloser
	streamOffset int64
}

func (h *winFileHandle) closeStreams() {
	if h.readStream != nil {
		_ = h.readStream.Close()
		h.readStream = nil
	}
	if h.readFile != nil {
		_ = h.readFile.Close()
		h.readFile = nil
	}
}

func (h *winFileHandle) cleanup() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closeStreams()
	if h.tmpFile != nil {
		_ = h.tmpFile.Close()
		h.tmpFile = nil
	}
	if h.tmpPath != "" {
		_ = os.Remove(h.tmpPath)
		h.tmpPath = ""
	}
}

type winFspFS struct {
	fuse.FileSystemBase
	ctx       context.Context
	vd        *VirtualDrive
	handleDir string

	initOnce sync.Once
	initCh   chan struct{}

	mu      sync.Mutex
	nextFH  uint64
	handles map[uint64]*winFileHandle
}

func newWinFspFS(ctx context.Context, vd *VirtualDrive, handleDir string) *winFspFS {
	return &winFspFS{
		ctx:       ctx,
		vd:        vd,
		handleDir: handleDir,
		initCh:    make(chan struct{}),
		nextFH:    1,
		handles:   make(map[uint64]*winFileHandle),
	}
}

func (fs *winFspFS) Init() {
	fs.initOnce.Do(func() { close(fs.initCh) })
}

func (fs *winFspFS) closeAllHandles() {
	fs.mu.Lock()
	all := make([]*winFileHandle, 0, len(fs.handles))
	for id, h := range fs.handles {
		all = append(all, h)
		delete(fs.handles, id)
	}
	fs.mu.Unlock()
	for _, h := range all {
		h.cleanup()
	}
}

func (fs *winFspFS) allocHandle(h *winFileHandle) uint64 {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	id := fs.nextFH
	fs.nextFH++
	fs.handles[id] = h
	return id
}

func (fs *winFspFS) getHandle(fh uint64) *winFileHandle {
	if fh == ^uint64(0) || fh == 0 {
		return nil
	}
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.handles[fh]
}

func (fs *winFspFS) findDirtyHandleByPath(p string) *winFileHandle {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	for _, h := range fs.handles {
		if h.path == p && h.writable {
			return h
		}
	}
	return nil
}

func (fs *winFspFS) removeHandle(fh uint64) *winFileHandle {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	h := fs.handles[fh]
	delete(fs.handles, fh)
	return h
}

func (fs *winFspFS) Statfs(_ string, stat *fuse.Statfs_t) int {
	const blockSize = 4096
	const totalBlocks = (1 << 40) / blockSize // 1 TiB virtual capacity
	const freeBlocks = (512 << 30) / blockSize
	stat.Bsize = blockSize
	stat.Frsize = blockSize
	stat.Blocks = totalBlocks
	stat.Bfree = freeBlocks
	stat.Bavail = freeBlocks
	stat.Files = 1000000
	stat.Ffree = 900000
	stat.Favail = 900000
	stat.Namemax = 255
	return 0
}

func fillStatFromMeta(stat *fuse.Stat_t, meta *drive.EntryMeta) {
	now := fuse.Now()
	mt := now
	ct := now
	if !meta.UpdatedAt.IsZero() {
		mt = fuse.NewTimespec(meta.UpdatedAt)
	}
	if !meta.CreatedAt.IsZero() {
		ct = fuse.NewTimespec(meta.CreatedAt)
	}
	if meta.IsDir {
		stat.Mode = fuse.S_IFDIR | 0o777
		stat.Nlink = 2
		stat.Size = 0
	} else {
		stat.Mode = fuse.S_IFREG | 0o666
		stat.Nlink = 1
		stat.Size = meta.Size
	}
	stat.Atim = mt
	stat.Mtim = mt
	stat.Ctim = ct
	stat.Birthtim = ct
	stat.Blksize = 4096
	stat.Blocks = (stat.Size + 511) / 512
}

func (fs *winFspFS) Getattr(p string, stat *fuse.Stat_t, fh uint64) int {
	if p == "/" {
		now := fuse.Now()
		stat.Mode = fuse.S_IFDIR | 0o777
		stat.Nlink = 2
		stat.Atim = now
		stat.Mtim = now
		stat.Ctim = now
		stat.Birthtim = now
		return 0
	}

	// If an open writable handle exists for this path, report its live staged size immediately.
	h := fs.getHandle(fh)
	if h == nil {
		h = fs.findDirtyHandleByPath(p)
	}
	if h != nil {
		h.mu.Lock()
		if h.writable && h.tmpFile != nil {
			now := fuse.Now()
			stat.Mode = fuse.S_IFREG | 0o644
			stat.Nlink = 1
			stat.Size = h.size
			stat.Atim = now
			stat.Mtim = now
			stat.Ctim = now
			stat.Birthtim = now
			h.mu.Unlock()
			return 0
		}
		h.mu.Unlock()
	}

	meta, err := fs.vd.Stat(fs.ctx, p)
	if err != nil {
		if errors.Is(err, ErrOfflineUncached) {
			// Unknown path while offline: return ENOENT so Windows allows Create() of new offline files.
			// Known uncached files return metadata from Stat() and then fail Open()/ReadFile() with -EIO.
			return -fuse.ENOENT
		}
		return mapErrToFuse(err)
	}
	fillStatFromMeta(stat, meta)
	return 0
}

func (fs *winFspFS) Readdir(p string, fill func(name string, stat *fuse.Stat_t, ofst int64) bool, _ int64, _ uint64) int {
	fill(".", nil, 0)
	fill("..", nil, 0)

	entries, err := fs.vd.ReadDir(fs.ctx, p)
	if err != nil {
		return mapErrToFuse(err)
	}
	for i := range entries {
		var st fuse.Stat_t
		fillStatFromMeta(&st, &entries[i])
		if !fill(entries[i].Name, &st, 0) {
			break
		}
	}
	return 0
}

func (fs *winFspFS) Mkdir(p string, _ uint32) int {
	if _, err := fs.vd.Mkdir(fs.ctx, p); err != nil {
		return mapErrToFuse(err)
	}
	return 0
}

func (fs *winFspFS) Rmdir(p string) int {
	if err := fs.vd.DeleteFile(fs.ctx, p); err != nil {
		return mapErrToFuse(err)
	}
	return 0
}

func (fs *winFspFS) Unlink(p string) int {
	if err := fs.vd.DeleteFile(fs.ctx, p); err != nil {
		return mapErrToFuse(err)
	}
	return 0
}

func (fs *winFspFS) Rename(oldpath, newpath string) int {
	if h := fs.findDirtyHandleByPath(oldpath); h != nil {
		if rc := fs.flushHandle(h); rc != 0 {
			return rc
		}
	}
	if _, err := fs.vd.RenameFile(fs.ctx, oldpath, newpath); err != nil {
		// Windows editors/Explorer often rename a temp file over an existing target file.
		// If destination exists (conflict), delete destination first and retry rename.
		if strings.Contains(strings.ToLower(err.Error()), "already exists") ||
			strings.Contains(strings.ToLower(err.Error()), "conflict") {
			if delErr := fs.vd.DeleteFile(fs.ctx, newpath); delErr == nil {
				if _, retryErr := fs.vd.RenameFile(fs.ctx, oldpath, newpath); retryErr == nil {
					return 0
				}
			}
		}
		return mapErrToFuse(err)
	}
	return 0
}

func (fs *winFspFS) createTempWriteHandle(p string, populateExisting bool) (*winFileHandle, int) {
	tmp, err := os.CreateTemp(fs.handleDir, "fh-*")
	if err != nil {
		return nil, mapErrToFuse(err)
	}
	h := &winFileHandle{
		path:     p,
		writable: true,
		tmpFile:  tmp,
		tmpPath:  tmp.Name(),
	}
	if populateExisting {
		rc, _, err := fs.vd.ReadFile(fs.ctx, p)
		if err == nil {
			n, copyErr := io.Copy(tmp, rc)
			_ = rc.Close()
			if copyErr != nil {
				h.cleanup()
				return nil, mapErrToFuse(copyErr)
			}
			h.size = n
		} else if !errors.Is(err, os.ErrNotExist) {
			h.cleanup()
			return nil, mapErrToFuse(err)
		}
	}
	return h, 0
}

func (fs *winFspFS) Create(p string, _ int, _ uint32) (int, uint64) {
	if _, err := normalizeMountPath(p); err != nil {
		return -fuse.EINVAL, ^uint64(0)
	}
	h, rc := fs.createTempWriteHandle(p, false)
	if rc != 0 {
		return rc, ^uint64(0)
	}
	h.dirty = true
	return 0, fs.allocHandle(h)
}

func (fs *winFspFS) Open(p string, flags int) (int, uint64) {
	isWrite := flags&(fuse.O_WRONLY|fuse.O_RDWR|fuse.O_APPEND|fuse.O_TRUNC) != 0
	if isWrite {
		populate := flags&fuse.O_TRUNC == 0
		h, rc := fs.createTempWriteHandle(p, populate)
		if rc != 0 {
			return rc, ^uint64(0)
		}
		if flags&fuse.O_TRUNC != 0 {
			h.dirty = true
		}
		return 0, fs.allocHandle(h)
	}

	// Read-only open: open immediately so offline uncached reads return -EIO cleanly.
	rc, meta, err := fs.vd.ReadFile(fs.ctx, p)
	if err != nil {
		return mapErrToFuse(err), ^uint64(0)
	}
	h := &winFileHandle{
		path: p,
		size: meta.Size,
	}
	if f, ok := rc.(*os.File); ok {
		h.readFile = f
	} else {
		h.readStream = rc
		h.streamOffset = 0
	}
	return 0, fs.allocHandle(h)
}

func (fs *winFspFS) Read(p string, buff []byte, ofst int64, fh uint64) int {
	if len(buff) == 0 {
		return 0
	}
	h := fs.getHandle(fh)
	if h == nil {
		data, err := fs.vd.ReadRange(fs.ctx, p, ofst, int64(len(buff)))
		if err != nil {
			return mapErrToFuse(err)
		}
		return copy(buff, data)
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if h.tmpFile != nil {
		n, err := h.tmpFile.ReadAt(buff, ofst)
		if err != nil && !errors.Is(err, io.EOF) {
			return mapErrToFuse(err)
		}
		return n
	}

	if h.readFile != nil {
		n, err := h.readFile.ReadAt(buff, ofst)
		if err != nil && !errors.Is(err, io.EOF) {
			return mapErrToFuse(err)
		}
		return n
	}

	// Streaming read for files larger than the local LRU cache (> 2 GiB):
	// sequential reads reuse the open HTTP stream with O(1) RAM; seeks reopen via HTTP Range.
	if h.readStream == nil || h.streamOffset != ofst {
		if h.readStream != nil {
			_ = h.readStream.Close()
			h.readStream = nil
		}
		stream, _, err := fs.vd.ReadStreamAt(fs.ctx, h.path, ofst)
		if err != nil {
			return mapErrToFuse(err)
		}
		if f, ok := stream.(*os.File); ok {
			h.readFile = f
			n, rerr := f.ReadAt(buff, ofst)
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return mapErrToFuse(rerr)
			}
			return n
		}
		h.readStream = stream
		h.streamOffset = ofst
	}

	n, err := io.ReadFull(h.readStream, buff)
	h.streamOffset += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		_ = h.readStream.Close()
		h.readStream = nil
		return mapErrToFuse(err)
	}
	return n
}

func (fs *winFspFS) Write(_ string, buff []byte, ofst int64, fh uint64) int {
	h := fs.getHandle(fh)
	if h == nil {
		return -fuse.EBADF
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.writable || h.tmpFile == nil {
		return -fuse.EACCES
	}
	n, err := h.tmpFile.WriteAt(buff, ofst)
	if err != nil {
		return mapErrToFuse(err)
	}
	if end := ofst + int64(n); end > h.size {
		h.size = end
	}
	h.dirty = true
	return n
}

func (fs *winFspFS) Truncate(p string, size int64, fh uint64) int {
	h := fs.getHandle(fh)
	if h != nil {
		h.mu.Lock()
		defer h.mu.Unlock()
		if !h.writable || h.tmpFile == nil {
			return -fuse.EACCES
		}
		if err := h.tmpFile.Truncate(size); err != nil {
			return mapErrToFuse(err)
		}
		h.size = size
		h.dirty = true
		return 0
	}
	if size == 0 {
		if _, err := fs.vd.WriteFile(fs.ctx, p, bytes.NewReader(nil)); err != nil {
			return mapErrToFuse(err)
		}
		return 0
	}
	data, err := fs.vd.ReadRange(fs.ctx, p, 0, size)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return mapErrToFuse(err)
	}
	if int64(len(data)) < size {
		padded := make([]byte, size)
		copy(padded, data)
		data = padded
	}
	if _, err := fs.vd.WriteFile(fs.ctx, p, bytes.NewReader(data)); err != nil {
		return mapErrToFuse(err)
	}
	return 0
}

func (fs *winFspFS) flushHandle(h *winFileHandle) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.writable || !h.dirty || h.tmpFile == nil {
		return 0
	}
	if err := h.tmpFile.Sync(); err != nil {
		return mapErrToFuse(err)
	}
	if _, err := h.tmpFile.Seek(0, io.SeekStart); err != nil {
		return mapErrToFuse(err)
	}
	if _, err := fs.vd.WriteFile(fs.ctx, h.path, h.tmpFile); err != nil {
		return mapErrToFuse(err)
	}
	h.dirty = false
	return 0
}

func (fs *winFspFS) Flush(_ string, fh uint64) int {
	h := fs.getHandle(fh)
	if h == nil {
		return 0
	}
	return fs.flushHandle(h)
}

func (fs *winFspFS) Fsync(_ string, _ bool, fh uint64) int {
	h := fs.getHandle(fh)
	if h == nil {
		return 0
	}
	return fs.flushHandle(h)
}

func (fs *winFspFS) Release(_ string, fh uint64) int {
	h := fs.removeHandle(fh)
	if h == nil {
		return 0
	}
	rc := fs.flushHandle(h)
	h.cleanup()
	return rc
}

func (fs *winFspFS) Chmod(_ string, _ uint32) int { return 0 }

func (fs *winFspFS) Utimens(_ string, _ []fuse.Timespec) int { return 0 }

func mapErrToFuse(err error) int {
	if err == nil {
		return 0
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return -fuse.ENOENT
	case errors.Is(err, os.ErrPermission):
		return -fuse.EACCES
	case errors.Is(err, ErrNoSpace), errors.Is(err, syscall.ENOSPC):
		return -fuse.ENOSPC
	case errors.Is(err, ErrOfflineUncached), errors.Is(err, syscall.EIO):
		return -fuse.EIO
	case errors.Is(err, drive.ErrInvalidPath):
		return -fuse.EINVAL
	default:
		return -fuse.EIO
	}
}
