package mountfs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-billy/v5"

	"github.com/onno-drive/onno/internal/drive"
)

// onnoBillyFS adapts *VirtualDrive to go-billy's billy.Filesystem for loopback NFSv3.
// Read-only opens stream by range via VirtualDrive.ReadStreamAt / ReadRange with O(1) memory
// (never copying the entire file to a local temp file).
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

	// Read-only path: stream directly by range from VirtualDrive with O(1) memory.
	if !writable {
		meta, err := f.vd.Stat(f.ctx, remote)
		if err != nil {
			return nil, os.ErrNotExist
		}
		if meta.IsDir {
			return nil, os.ErrInvalid
		}
		return &onnoBillyFile{
			fs:       f,
			remote:   remote,
			writable: false,
			fileSize: meta.Size,
		}, nil
	}

	// Writable path: stage locally in handleDir and stream-upload on Close.
	stage, err := os.CreateTemp(f.handleDir, "onno-nfs-*.tmp")
	if err != nil {
		return nil, err
	}
	stagePath := stage.Name()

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
		writable:  true,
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

	// Streaming read-only state (O(1) memory, zero temp file).
	fileSize     int64
	readPos      int64
	readStream   io.ReadCloser
	streamOffset int64

	mu sync.Mutex
}

func (f *onnoBillyFile) Name() string { return f.remote }

func (f *onnoBillyFile) readAtStreamLocked(p []byte, off int64) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if off >= f.fileSize {
		return 0, io.EOF
	}
	if f.readStream == nil || f.streamOffset != off {
		if f.readStream != nil {
			_ = f.readStream.Close()
			f.readStream = nil
		}
		rc, _, err := f.fs.vd.ReadStreamAt(f.fs.ctx, f.remote, off)
		if err != nil {
			data, rErr := f.fs.vd.ReadRange(f.fs.ctx, f.remote, off, int64(len(p)))
			if rErr != nil {
				return 0, rErr
			}
			n := copy(p, data)
			if n == 0 {
				return 0, io.EOF
			}
			if n < len(p) {
				return n, io.EOF
			}
			return n, nil
		}
		f.readStream = rc
		f.streamOffset = off
	}

	n, err := io.ReadFull(f.readStream, p)
	f.streamOffset += int64(n)
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return n, io.EOF
	}
	if err != nil && !errors.Is(err, io.EOF) {
		_ = f.readStream.Close()
		f.readStream = nil
		return n, err
	}
	return n, err
}

func (f *onnoBillyFile) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stage != nil {
		return f.stage.Read(p)
	}
	n, err := f.readAtStreamLocked(p, f.readPos)
	f.readPos += int64(n)
	return n, err
}

func (f *onnoBillyFile) ReadAt(p []byte, off int64) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stage != nil {
		return f.stage.ReadAt(p, off)
	}
	return f.readAtStreamLocked(p, off)
}

func (f *onnoBillyFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.writable || f.stage == nil {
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
	if f.stage != nil {
		return f.stage.Seek(offset, whence)
	}
	var next int64
	switch whence {
	case io.SeekStart:
		next = offset
	case io.SeekCurrent:
		next = f.readPos + offset
	case io.SeekEnd:
		next = f.fileSize + offset
	default:
		return 0, os.ErrInvalid
	}
	if next < 0 {
		return 0, os.ErrInvalid
	}
	f.readPos = next
	return f.readPos, nil
}

func (f *onnoBillyFile) Truncate(size int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.writable || f.stage == nil {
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
	if f.readStream != nil {
		_ = f.readStream.Close()
		f.readStream = nil
	}
	var commitErr error
	if f.stage != nil {
		if f.dirty && f.writable {
			if _, err := f.stage.Seek(0, io.SeekStart); err == nil {
				_, commitErr = f.fs.vd.WriteFile(f.fs.ctx, f.remote, f.stage)
			} else {
				commitErr = err
			}
		}
		_ = f.stage.Close()
		_ = os.Remove(f.stagePath)
	}
	return commitErr
}
