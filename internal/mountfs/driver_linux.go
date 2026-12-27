//go:build linux

package mountfs

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"math"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	gofusefs "github.com/hanwen/go-fuse/v2/fs"
	"github.com/hanwen/go-fuse/v2/fuse"

	"github.com/onno-drive/onno/internal/drive"
)

type linuxDriver struct{}

func defaultOSDriver() OSDriver {
	return linuxDriver{}
}

func (linuxDriver) Probe() DriverProbeResult {
	setupHint := "Install FUSE3 with: sudo apt-get install -y fuse3 (Debian/Ubuntu) or sudo dnf install -y fuse3 (Fedora/RHEL), or use `onno sync`"

	f, err := os.OpenFile("/dev/fuse", os.O_RDWR, 0)
	if err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "FUSE3 (/dev/fuse)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("/dev/fuse not accessible: %v", err),
		}
	}
	_ = f.Close()

	out, err := exec.Command("fusermount3", "--version").CombinedOutput()
	if err != nil {
		return DriverProbeResult{
			OS:         runtime.GOOS,
			Arch:       runtime.GOARCH,
			Driver:     "FUSE3 (/dev/fuse)",
			Available:  false,
			CGOEnabled: false,
			SetupHint:  setupHint,
			Detail:     fmt.Sprintf("/dev/fuse accessible but fusermount3 missing: %v", err),
		}
	}

	return DriverProbeResult{
		OS:         runtime.GOOS,
		Arch:       runtime.GOARCH,
		Driver:     "FUSE3 (/dev/fuse)",
		Available:  true,
		CGOEnabled: false,
		Detail:     fmt.Sprintf("/dev/fuse accessible (O_RDWR); %s", strings.TrimSpace(string(out))),
	}
}

func (d linuxDriver) Mount(ctx context.Context, vd *VirtualDrive, mountpoint string) (ActiveDriverMount, error) {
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

	state := &linuxFuseState{
		vd:          vd,
		handleDir:   handleDir,
		uid:         clampUint32(os.Getuid()),
		gid:         clampUint32(os.Getgid()),
		openWriters: make(map[string]*linuxFileHandle),
	}
	root := &linuxFuseNode{state: state, relPath: "/"}

	entryTimeout := 1 * time.Second
	attrTimeout := 1 * time.Second
	opts := &gofusefs.Options{
		EntryTimeout: &entryTimeout,
		AttrTimeout:  &attrTimeout,
		MountOptions: fuse.MountOptions{
			FsName: "onno",
			Name:   "onno",
		},
	}

	srv, err := gofusefs.Mount(mountpoint, root, opts)
	if err != nil {
		return nil, fmt.Errorf("mountfs: FUSE3 mount at %s failed: %w", mountpoint, err)
	}

	// Wait briefly for the kernel mountpoint to become ready.
	readyDeadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(readyDeadline) {
		if err := verifyLiveMountpoint(mountpoint); err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		srv.Wait()
	}()

	m := &linuxActiveMount{
		srv:        srv,
		mountpoint: mountpoint,
		doneCh:     doneCh,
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

func (linuxDriver) Unmount(mountpoint string) error {
	if _, err := exec.LookPath("fusermount3"); err == nil {
		if out, err := exec.Command("fusermount3", "-u", mountpoint).CombinedOutput(); err != nil { //nolint:gosec // mountpoint is user-supplied CLI path.
			return fmt.Errorf("fusermount3 -u %s: %v (%s)", mountpoint, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return nil
}

type linuxActiveMount struct {
	srv        *fuse.Server
	mountpoint string
	doneCh     chan struct{}
	once       sync.Once
}

func (m *linuxActiveMount) Unmount() error {
	var unmountErr error
	m.once.Do(func() {
		if m.srv != nil {
			unmountErr = m.srv.Unmount()
		}
		select {
		case <-m.doneCh:
		case <-time.After(5 * time.Second):
		}
	})
	return unmountErr
}

func (m *linuxActiveMount) Wait() error {
	<-m.doneCh
	return nil
}

type linuxFuseState struct {
	vd        *VirtualDrive
	handleDir string
	uid       uint32
	gid       uint32

	mu          sync.Mutex
	openWriters map[string]*linuxFileHandle
}

func (s *linuxFuseState) inodeNumber(p string) uint64 {
	if p == "/" || p == "" {
		return 1
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(p))
	v := h.Sum64()
	if v < 2 {
		v += 2
	}
	return v
}

func (s *linuxFuseState) fillAttr(out *fuse.Attr, meta *drive.EntryMeta, p string) {
	out.Ino = s.inodeNumber(p)
	out.Uid = s.uid
	out.Gid = s.gid
	ts := time.Now()
	if meta != nil {
		if !meta.UpdatedAt.IsZero() {
			ts = meta.UpdatedAt
		} else if !meta.CreatedAt.IsZero() {
			ts = meta.CreatedAt
		}
	}
	out.SetTimes(&ts, &ts, &ts)

	if meta == nil || meta.IsDir || p == "/" {
		out.Mode = fuse.S_IFDIR | 0o755
		out.Nlink = 2
		out.Size = 4096
		return
	}
	out.Mode = fuse.S_IFREG | 0o644
	out.Nlink = 1
	out.Size = clampUint64(meta.Size)
	out.Blocks = (out.Size + 511) / 512

	// If a writer currently has staged bytes for this path, reflect the live size.
	s.mu.Lock()
	if h, ok := s.openWriters[p]; ok {
		if sz := h.stagedSize(); sz >= 0 {
			out.Size = clampUint64(sz)
			out.Blocks = (out.Size + 511) / 512
		}
	}
	s.mu.Unlock()
}

func clampUint32(v int) uint32 {
	if v <= 0 {
		return 0
	}
	if uint64(v) > math.MaxUint32 {
		return math.MaxUint32
	}
	return uint32(v) //nolint:gosec // bounds checked against [0, math.MaxUint32] above.
}

func clampUint64(v int64) uint64 {
	if v <= 0 {
		return 0
	}
	return uint64(v)
}

func clampInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

type linuxFuseNode struct {
	gofusefs.Inode
	state   *linuxFuseState
	relPath string
}

var (
	_ = (gofusefs.NodeGetattrer)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeSetattrer)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeLookuper)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeReaddirer)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeMkdirer)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeUnlinker)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeRmdirer)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeRenamer)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeCreater)((*linuxFuseNode)(nil))
	_ = (gofusefs.NodeOpener)((*linuxFuseNode)(nil))
)

func (n *linuxFuseNode) childPath(name string) string {
	if n.relPath == "/" {
		return "/" + name
	}
	return path.Join(n.relPath, name)
}

func mapLinuxErr(err error) syscall.Errno {
	if err == nil {
		return 0
	}
	if errors.Is(err, ErrOfflineUncached) {
		return syscall.EIO
	}
	if errors.Is(err, os.ErrNotExist) {
		return syscall.ENOENT
	}
	if errors.Is(err, os.ErrExist) {
		return syscall.EEXIST
	}
	if errors.Is(err, os.ErrPermission) {
		return syscall.EACCES
	}
	if errors.Is(err, ErrNoSpace) {
		return syscall.ENOSPC
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "not_found") || strings.Contains(msg, "not found") || strings.Contains(msg, "no such file") {
		return syscall.ENOENT
	}
	if strings.Contains(msg, "already exists") || strings.Contains(msg, "conflict") {
		return syscall.EEXIST
	}
	if strings.Contains(msg, "not_empty") || strings.Contains(msg, "not empty") {
		return syscall.ENOTEMPTY
	}
	return syscall.EIO
}

// mapLinuxLookupErr maps Stat/Lookup errors: an unknown path while offline returns ENOENT
// so POSIX O_CREAT can create new offline files, while known uncached files still resolve via
// lookupOfflineKnownMeta and fail with EIO on Read.
func mapLinuxLookupErr(err error) syscall.Errno {
	if err == nil {
		return 0
	}
	if errors.Is(err, ErrOfflineUncached) || strings.Contains(strings.ToLower(err.Error()), "offline") {
		return syscall.ENOENT
	}
	return mapLinuxErr(err)
}

func (n *linuxFuseNode) Getattr(ctx context.Context, fh gofusefs.FileHandle, out *fuse.AttrOut) syscall.Errno {
	if n.relPath == "/" {
		n.state.fillAttr(&out.Attr, nil, "/")
		return 0
	}
	if h, ok := fh.(*linuxFileHandle); ok && h != nil {
		meta, err := n.state.vd.Stat(ctx, n.relPath)
		if err != nil {
			// Newly created offline/uncommitted file handle still exists locally.
			n.state.fillAttr(&out.Attr, &drive.EntryMeta{PathNFC: n.relPath, IsDir: false, Size: max(h.stagedSize(), 0), UpdatedAt: time.Now()}, n.relPath)
			return 0
		}
		n.state.fillAttr(&out.Attr, meta, n.relPath)
		return 0
	}
	meta, err := n.state.vd.Stat(ctx, n.relPath)
	if err != nil {
		// Check if an uncommitted writer holds this path.
		n.state.mu.Lock()
		h, hasWriter := n.state.openWriters[n.relPath]
		n.state.mu.Unlock()
		if hasWriter {
			n.state.fillAttr(&out.Attr, &drive.EntryMeta{PathNFC: n.relPath, IsDir: false, Size: max(h.stagedSize(), 0), UpdatedAt: time.Now()}, n.relPath)
			return 0
		}
		return mapLinuxLookupErr(err)
	}
	n.state.fillAttr(&out.Attr, meta, n.relPath)
	return 0
}

func (n *linuxFuseNode) Setattr(ctx context.Context, fh gofusefs.FileHandle, in *fuse.SetAttrIn, out *fuse.AttrOut) syscall.Errno {
	if sz, ok := in.GetSize(); ok {
		szSigned := clampInt64(sz)
		if h, ok := fh.(*linuxFileHandle); ok && h != nil {
			if err := h.truncate(ctx, szSigned); err != nil {
				return mapLinuxErr(err)
			}
		} else {
			if szSigned == 0 {
				if _, err := n.state.vd.WriteFile(ctx, n.relPath, strings.NewReader("")); err != nil {
					return mapLinuxErr(err)
				}
			} else {
				rc, _, err := n.state.vd.ReadFile(ctx, n.relPath)
				if err != nil {
					return mapLinuxErr(err)
				}
				data, readErr := io.ReadAll(io.LimitReader(rc, szSigned))
				_ = rc.Close()
				if readErr != nil {
					return mapLinuxErr(readErr)
				}
				if int64(len(data)) < szSigned {
					padded := make([]byte, szSigned)
					copy(padded, data)
					data = padded
				}
				if _, err := n.state.vd.WriteFile(ctx, n.relPath, strings.NewReader(string(data))); err != nil {
					return mapLinuxErr(err)
				}
			}
		}
	}
	return n.Getattr(ctx, fh, out)
}

func (n *linuxFuseNode) Lookup(ctx context.Context, name string, out *fuse.EntryOut) (*gofusefs.Inode, syscall.Errno) {
	cp := n.childPath(name)
	meta, err := n.state.vd.Stat(ctx, cp)
	if err != nil {
		n.state.mu.Lock()
		h, hasWriter := n.state.openWriters[cp]
		n.state.mu.Unlock()
		if !hasWriter {
			return nil, mapLinuxLookupErr(err)
		}
		meta = &drive.EntryMeta{PathNFC: cp, IsDir: false, Size: max(h.stagedSize(), 0), UpdatedAt: time.Now()}
	}
	n.state.fillAttr(&out.Attr, meta, cp)
	mode := uint32(fuse.S_IFREG)
	if meta.IsDir {
		mode = fuse.S_IFDIR
	}
	child := &linuxFuseNode{state: n.state, relPath: cp}
	return n.NewInode(ctx, child, gofusefs.StableAttr{
		Mode: mode,
		Ino:  n.state.inodeNumber(cp),
	}), 0
}

func (n *linuxFuseNode) Readdir(ctx context.Context) (gofusefs.DirStream, syscall.Errno) {
	entries, err := n.state.vd.ReadDir(ctx, n.relPath)
	if err != nil {
		return nil, mapLinuxErr(err)
	}
	out := make([]fuse.DirEntry, 0, len(entries))
	for _, e := range entries {
		name := e.Name
		if name == "" {
			name = path.Base(e.PathNFC)
		}
		if name == "" || name == "/" || name == "." {
			continue
		}
		mode := uint32(fuse.S_IFREG)
		if e.IsDir {
			mode = fuse.S_IFDIR
		}
		out = append(out, fuse.DirEntry{
			Name: name,
			Mode: mode,
			Ino:  n.state.inodeNumber(e.PathNFC),
		})
	}
	return gofusefs.NewListDirStream(out), 0
}

func (n *linuxFuseNode) Mkdir(ctx context.Context, name string, _ uint32, out *fuse.EntryOut) (*gofusefs.Inode, syscall.Errno) {
	cp := n.childPath(name)
	meta, err := n.state.vd.Mkdir(ctx, cp)
	if err != nil {
		return nil, mapLinuxErr(err)
	}
	n.state.fillAttr(&out.Attr, meta, cp)
	child := &linuxFuseNode{state: n.state, relPath: cp}
	return n.NewInode(ctx, child, gofusefs.StableAttr{
		Mode: fuse.S_IFDIR,
		Ino:  n.state.inodeNumber(cp),
	}), 0
}

func (n *linuxFuseNode) Unlink(ctx context.Context, name string) syscall.Errno {
	cp := n.childPath(name)
	if err := n.state.vd.DeleteFile(ctx, cp); err != nil {
		return mapLinuxErr(err)
	}
	return 0
}

func (n *linuxFuseNode) Rmdir(ctx context.Context, name string) syscall.Errno {
	cp := n.childPath(name)
	if err := n.state.vd.DeleteFile(ctx, cp); err != nil {
		return mapLinuxErr(err)
	}
	return 0
}

func (n *linuxFuseNode) Rename(ctx context.Context, name string, newParent gofusefs.InodeEmbedder, newName string, _ uint32) syscall.Errno {
	dstParent, ok := newParent.(*linuxFuseNode)
	if !ok {
		return syscall.EIO
	}
	oldPath := n.childPath(name)
	newPath := dstParent.childPath(newName)
	if _, err := n.state.vd.RenameFile(ctx, oldPath, newPath); err != nil {
		return mapLinuxErr(err)
	}
	return 0
}

func (n *linuxFuseNode) Create(ctx context.Context, name string, flags uint32, _ uint32, out *fuse.EntryOut) (*gofusefs.Inode, gofusefs.FileHandle, uint32, syscall.Errno) {
	cp := n.childPath(name)
	fh, err := n.state.openHandle(ctx, cp, flags|syscall.O_CREAT|syscall.O_RDWR, true)
	if err != nil {
		return nil, nil, 0, mapLinuxErr(err)
	}
	n.state.fillAttr(&out.Attr, &drive.EntryMeta{PathNFC: cp, IsDir: false, Size: 0, UpdatedAt: time.Now()}, cp)
	child := &linuxFuseNode{state: n.state, relPath: cp}
	inode := n.NewInode(ctx, child, gofusefs.StableAttr{
		Mode: fuse.S_IFREG,
		Ino:  n.state.inodeNumber(cp),
	})
	return inode, fh, fuse.FOPEN_DIRECT_IO, 0
}

func (n *linuxFuseNode) Open(ctx context.Context, flags uint32) (gofusefs.FileHandle, uint32, syscall.Errno) {
	fh, err := n.state.openHandle(ctx, n.relPath, flags, false)
	if err != nil {
		return nil, 0, mapLinuxErr(err)
	}
	return fh, fuse.FOPEN_DIRECT_IO, 0
}

type linuxFileHandle struct {
	state   *linuxFuseState
	relPath string

	mu         sync.Mutex
	writable   bool
	dirty      bool
	stagePath  string
	stageFile  *os.File
	readStream io.ReadCloser
	readOffset int64
	closed     bool
}

var (
	_ = (gofusefs.FileReader)((*linuxFileHandle)(nil))
	_ = (gofusefs.FileWriter)((*linuxFileHandle)(nil))
	_ = (gofusefs.FileFlusher)((*linuxFileHandle)(nil))
	_ = (gofusefs.FileFsyncer)((*linuxFileHandle)(nil))
	_ = (gofusefs.FileReleaser)((*linuxFileHandle)(nil))
)

func (s *linuxFuseState) openHandle(ctx context.Context, relPath string, flags uint32, created bool) (*linuxFileHandle, error) {
	acc := flags & syscall.O_ACCMODE
	writable := created || acc == syscall.O_WRONLY || acc == syscall.O_RDWR || (flags&syscall.O_TRUNC) != 0
	h := &linuxFileHandle{
		state:    s,
		relPath:  relPath,
		writable: writable,
		dirty:    created || (flags&syscall.O_TRUNC) != 0,
	}
	if writable {
		f, err := os.CreateTemp(s.handleDir, "onno-linux-*.tmp")
		if err != nil {
			return nil, err
		}
		h.stagePath = f.Name()
		h.stageFile = f

		// If opening an existing file without O_TRUNC and not freshly created, copy current bytes into stage.
		if !created && (flags&syscall.O_TRUNC) == 0 {
			if rc, _, err := s.vd.ReadFile(ctx, relPath); err == nil {
				_, copyErr := io.Copy(f, rc)
				_ = rc.Close()
				if copyErr != nil {
					_ = f.Close()
					_ = os.Remove(h.stagePath)
					return nil, copyErr
				}
			}
		}
		s.mu.Lock()
		s.openWriters[relPath] = h
		s.mu.Unlock()
	}
	return h, nil
}

func (h *linuxFileHandle) stagedSize() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stageFile == nil {
		return -1
	}
	fi, err := h.stageFile.Stat()
	if err != nil {
		return -1
	}
	return fi.Size()
}

func (h *linuxFileHandle) truncate(ctx context.Context, sz int64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stageFile == nil {
		f, err := os.CreateTemp(h.state.handleDir, "onno-linux-*.tmp")
		if err != nil {
			return err
		}
		h.stagePath = f.Name()
		h.stageFile = f
		h.writable = true
		if sz > 0 {
			if rc, _, err := h.state.vd.ReadFile(ctx, h.relPath); err == nil {
				_, _ = io.Copy(f, io.LimitReader(rc, sz))
				_ = rc.Close()
			}
		}
	}
	if err := h.stageFile.Truncate(sz); err != nil {
		return err
	}
	h.dirty = true
	return nil
}

func (h *linuxFileHandle) Read(ctx context.Context, dest []byte, off int64) (fuse.ReadResult, syscall.Errno) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.stageFile != nil {
		n, err := h.stageFile.ReadAt(dest, off)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, mapLinuxErr(err)
		}
		return fuse.ReadResultData(dest[:n]), 0
	}

	// Sequential streaming read (O(1) memory for multi-GB files).
	if h.readStream == nil || h.readOffset != off {
		if h.readStream != nil {
			_ = h.readStream.Close()
			h.readStream = nil
		}
		rc, _, err := h.state.vd.ReadStreamAt(ctx, h.relPath, off)
		if err != nil {
			// Fallback to ReadRange if stream open fails.
			data, rErr := h.state.vd.ReadRange(ctx, h.relPath, off, int64(len(dest)))
			if rErr != nil {
				return nil, mapLinuxErr(rErr)
			}
			return fuse.ReadResultData(data), 0
		}
		h.readStream = rc
		h.readOffset = off
	}

	n, err := io.ReadFull(h.readStream, dest)
	h.readOffset += int64(n)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		_ = h.readStream.Close()
		h.readStream = nil
		return nil, mapLinuxErr(err)
	}
	return fuse.ReadResultData(dest[:n]), 0
}

func (h *linuxFileHandle) Write(_ context.Context, data []byte, off int64) (uint32, syscall.Errno) {
	h.mu.Lock()
	defer h.mu.Unlock()

	if h.stageFile == nil {
		return 0, syscall.EBADF
	}
	n, err := h.stageFile.WriteAt(data, off)
	if err != nil {
		return 0, mapLinuxErr(err)
	}
	h.dirty = true
	return clampUint32(n), 0
}

func (h *linuxFileHandle) commitLocked(ctx context.Context) error {
	if !h.dirty || h.stageFile == nil {
		return nil
	}
	if _, err := h.stageFile.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := h.state.vd.WriteFile(ctx, h.relPath, h.stageFile); err != nil {
		return err
	}
	h.dirty = false
	return nil
}

func (h *linuxFileHandle) Flush(ctx context.Context) syscall.Errno {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.commitLocked(ctx); err != nil {
		return mapLinuxErr(err)
	}
	return 0
}

func (h *linuxFileHandle) Fsync(ctx context.Context, _ uint32) syscall.Errno {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.commitLocked(ctx); err != nil {
		return mapLinuxErr(err)
	}
	return 0
}

func (h *linuxFileHandle) Release(ctx context.Context) syscall.Errno {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0
	}
	h.closed = true
	var commitErr error
	if h.dirty {
		commitErr = h.commitLocked(ctx)
	}
	if h.readStream != nil {
		_ = h.readStream.Close()
		h.readStream = nil
	}
	if h.stageFile != nil {
		_ = h.stageFile.Close()
		h.stageFile = nil
		_ = os.Remove(h.stagePath)
	}
	h.state.mu.Lock()
	if cur, ok := h.state.openWriters[h.relPath]; ok && cur == h {
		delete(h.state.openWriters, h.relPath)
	}
	h.state.mu.Unlock()
	if commitErr != nil {
		return mapLinuxErr(commitErr)
	}
	return 0
}
