package mountfs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/internal/syncengine"
)

// Sentinel errors returned by VirtualDrive and Mount/Unmount operations.
var (
	// ErrOfflineUncached is returned when reading an uncached file while the hub is unreachable.
	// It wraps syscall.EIO so OS filesystem adapters surface a standard I/O error.
	ErrOfflineUncached = fmt.Errorf("onno mount: file is not cached while hub is offline: %w", syscall.EIO)

	// ErrNotMounted is returned when operating on a closed/unmounted VirtualDrive or unmounting an unknown mountpoint.
	ErrNotMounted = errors.New("onno mount: virtual drive is not mounted")

	// ErrNoSpace is returned when a local write would breach the configured disk safety reserve.
	// It wraps syscall.ENOSPC.
	ErrNoSpace = fmt.Errorf("onno mount: local disk safety reserve reached: %w", syscall.ENOSPC)
)

// Options configures Open / Mount for a VirtualDrive.
type Options struct {
	Engine        *syncengine.Engine
	Mountpoint    string
	StateDir      string
	MaxCacheBytes int64
	ReservePolicy blobs.ReservePolicy
	DiskSpaceFn   blobs.DiskSpaceFunc
	FlushInterval time.Duration
	Logger        *slog.Logger
	// Driver optionally overrides the OS mount driver (used in tests or custom hosts).
	Driver OSDriver
}

// DriveStatus summarizes the live state of a VirtualDrive.
type DriveStatus struct {
	Mounted           bool              `json:"mounted"`
	Mountpoint        string            `json:"mountpoint,omitempty"`
	State             string            `json:"state"`
	Driver            DriverProbeResult `json:"driver"`
	CacheBytes        int64             `json:"cache_bytes"`
	CacheMaxBytes     int64             `json:"cache_max_bytes"`
	CacheEntries      int               `json:"cache_entries"`
	CacheHits         int64             `json:"cache_hits"`
	CacheMisses       int64             `json:"cache_misses"`
	PendingWritebacks int               `json:"pending_writebacks"`
	LastError         string            `json:"last_error,omitempty"`
}

// FlushResult records the outcome of flushing a single queued offline mutation.
type FlushResult struct {
	ItemID     string           `json:"item_id"`
	Op         string           `json:"op"`
	Path       string           `json:"path"`
	ResultPath string           `json:"result_path,omitempty"`
	Merged     bool             `json:"merged,omitempty"`
	Conflict   bool             `json:"conflict,omitempty"`
	Meta       *drive.EntryMeta `json:"meta,omitempty"`
}

// FlushReport summarizes a FlushWriteback run.
type FlushReport struct {
	Flushed   int           `json:"flushed"`
	Remaining int           `json:"remaining"`
	Merged    int           `json:"merged"`
	Conflicts int           `json:"conflicts"`
	Results   []FlushResult `json:"results,omitempty"`
}

// VirtualDrive provides on-demand virtual filesystem operations backed by a shared syncengine.Engine,
// a bounded local LRU disk read cache, and a persistent offline writeback queue.
type VirtualDrive struct {
	engine        *syncengine.Engine
	opts          Options
	stateDir      string
	cache         *diskLRUCache
	wb            *writebackQueue
	reservePolicy blobs.ReservePolicy
	diskSpaceFn   blobs.DiskSpaceFunc
	logger        *slog.Logger
	driverProbe   DriverProbeResult

	flushMu   sync.Mutex
	mu        sync.RWMutex
	mounted   bool
	state     string
	lastError string
	knownMeta map[string]drive.EntryMeta
}

// Open initializes a VirtualDrive backed by engine with its bounded LRU read cache
// and persistent writeback queue inside opts.StateDir.
func Open(engine *syncengine.Engine, opts Options) (*VirtualDrive, error) {
	if engine == nil {
		return nil, errors.New("mountfs: syncengine.Engine is required")
	}
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = DefaultMountStateDir()
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, fmt.Errorf("mountfs: create state dir: %w", err)
	}
	maxCache := opts.MaxCacheBytes
	if maxCache <= 0 {
		maxCache = DefaultMaxCacheBytes
	}
	policy := opts.ReservePolicy
	if policy.Percent == 0 && policy.MinBytes == 0 && policy.MaxBytes == 0 {
		policy = blobs.DefaultReservePolicy()
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}

	cache, err := newDiskLRUCache(filepath.Join(stateDir, "cache"), maxCache)
	if err != nil {
		return nil, err
	}
	wb, err := newWritebackQueue(stateDir)
	if err != nil {
		return nil, err
	}

	drv := opts.Driver
	if drv == nil {
		drv = defaultOSDriver()
	}

	return &VirtualDrive{
		engine:        engine,
		opts:          opts,
		stateDir:      stateDir,
		cache:         cache,
		wb:            wb,
		reservePolicy: policy,
		diskSpaceFn:   opts.DiskSpaceFn,
		logger:        logger,
		driverProbe:   drv.Probe(),
		mounted:       true,
		state:         "synced",
		knownMeta:     make(map[string]drive.EntryMeta),
	}, nil
}

// DefaultMountStateDir returns ~/.onno/mount-state (or $ONNO_DATA_DIR/mount-state).
func DefaultMountStateDir() string {
	if env := strings.TrimSpace(os.Getenv("ONNO_DATA_DIR")); env != "" {
		return filepath.Join(env, "mount-state")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".onno", "mount-state")
	}
	return filepath.Join(home, ".onno", "mount-state")
}

func (v *VirtualDrive) ensureMounted() error {
	v.mu.RLock()
	ok := v.mounted
	v.mu.RUnlock()
	if !ok {
		return ErrNotMounted
	}
	return nil
}

func (v *VirtualDrive) setStatus(state, lastErr string) {
	v.mu.Lock()
	v.state = state
	v.lastError = lastErr
	v.mu.Unlock()
}

// Status returns a consistent snapshot of the virtual drive's cache, queue, and connectivity state.
func (v *VirtualDrive) Status() DriveStatus {
	v.mu.RLock()
	mounted := v.mounted
	state := v.state
	lastErr := v.lastError
	v.mu.RUnlock()

	curBytes, maxBytes, count, hits, misses := v.cache.Stats()
	return DriveStatus{
		Mounted:           mounted,
		Mountpoint:        v.opts.Mountpoint,
		State:             state,
		Driver:            v.driverProbe,
		CacheBytes:        curBytes,
		CacheMaxBytes:     maxBytes,
		CacheEntries:      count,
		CacheHits:         hits,
		CacheMisses:       misses,
		PendingWritebacks: v.wb.Len(),
		LastError:         lastErr,
	}
}

// Close unmounts the VirtualDrive in-process, flushing metadata indices cleanly.
// Subsequent operations return ErrNotMounted.
func (v *VirtualDrive) Close() error {
	v.mu.Lock()
	if !v.mounted {
		v.mu.Unlock()
		return nil
	}
	v.mounted = false
	v.mu.Unlock()

	err1 := v.cache.Save()
	err2 := v.wb.Save()
	return errors.Join(err1, err2)
}

// ReadDir lists all permitted entries in remotePath directly from the hub — including
// folders outside the device's selective sync allowlist — and overlays any pending offline mutations.
func (v *VirtualDrive) ReadDir(ctx context.Context, remotePath string) ([]drive.EntryMeta, error) {
	if err := v.ensureMounted(); err != nil {
		return nil, err
	}
	normPath, err := normalizeMountPath(remotePath)
	if err != nil {
		return nil, err
	}

	entries, err := v.engine.ListRemoteDir(ctx, normPath)
	if err != nil {
		if isHubUnreachable(err) {
			v.setStatus("offline", err.Error())
			return nil, fmt.Errorf("%s: %w", normPath, ErrOfflineUncached)
		}
		return nil, translateAPIError(err)
	}
	v.setStatus("synced", "")

	byPath := make(map[string]drive.EntryMeta, len(entries))
	v.mu.Lock()
	for _, e := range entries {
		byPath[e.PathNFC] = e
		v.knownMeta[e.PathNFC] = e
	}
	v.mu.Unlock()

	// Overlay pending offline writeback items belonging to normPath.
	for _, it := range v.wb.Snapshot() {
		switch it.Op {
		case wbOpWrite:
			if parentDir(it.Path) == normPath {
				meta := byPath[it.Path]
				meta.PathNFC = it.Path
				meta.Name = path.Base(it.Path)
				meta.IsDir = false
				meta.Size = it.SizeBytes
				meta.SHA256 = it.SHA256
				if it.EntryID != "" {
					meta.EntryID = it.EntryID
				}
				if it.BaseRevision != nil {
					meta.Revision = *it.BaseRevision
				}
				byPath[it.Path] = meta
			}
		case wbOpDelete:
			delete(byPath, it.Path)
		case wbOpRename:
			prev, had := byPath[it.Path]
			delete(byPath, it.Path)
			if parentDir(it.NewPath) == normPath {
				if !had {
					prev = drive.EntryMeta{EntryID: it.EntryID}
				}
				prev.PathNFC = it.NewPath
				prev.Name = path.Base(it.NewPath)
				byPath[it.NewPath] = prev
			}
		}
	}

	out := make([]drive.EntryMeta, 0, len(byPath))
	for _, e := range byPath {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsDir != out[j].IsDir {
			return out[i].IsDir
		}
		return out[i].PathNFC < out[j].PathNFC
	})
	return out, nil
}

// Stat returns metadata for remotePath, reflecting pending offline writes or cached metadata when offline.
func (v *VirtualDrive) Stat(ctx context.Context, remotePath string) (*drive.EntryMeta, error) {
	if err := v.ensureMounted(); err != nil {
		return nil, err
	}
	normPath, err := normalizeMountPath(remotePath)
	if err != nil {
		return nil, err
	}
	if normPath == "/" {
		return &drive.EntryMeta{PathNFC: "/", Name: "/", IsDir: true}, nil
	}

	if pending, ok := v.wb.LatestForPath(normPath); ok {
		if pending.Op == wbOpDelete && pending.Path == normPath {
			return nil, os.ErrNotExist
		}
		if pending.Op == wbOpWrite && pending.Path == normPath {
			meta := drive.EntryMeta{
				EntryID:   pending.EntryID,
				PathNFC:   normPath,
				Name:      path.Base(normPath),
				Size:      pending.SizeBytes,
				SHA256:    pending.SHA256,
				UpdatedAt: pending.QueuedAt,
			}
			if pending.BaseRevision != nil {
				meta.Revision = *pending.BaseRevision
			}
			return &meta, nil
		}
	}

	meta, err := v.engine.Client().GetMeta(ctx, normPath, "")
	if err != nil {
		if isHubUnreachable(err) {
			v.setStatus("offline", err.Error())
			if cachedMeta, ok := v.cache.GetMeta(normPath); ok {
				return cachedMeta, nil
			}
			if km, ok := v.lookupOfflineKnownMeta(normPath); ok {
				return km, nil
			}
			return nil, fmt.Errorf("%s: %w", normPath, ErrOfflineUncached)
		}
		return nil, translateAPIError(err)
	}
	v.setStatus("synced", "")
	v.recordKnownMeta(*meta)
	return meta, nil
}

func (v *VirtualDrive) recordKnownMeta(meta drive.EntryMeta) {
	v.mu.Lock()
	v.knownMeta[meta.PathNFC] = meta
	// Also record ancestor directories so offline path traversal (e.g. Windows Getattr on parent dir) succeeds.
	for dir := parentDir(meta.PathNFC); dir != "" && dir != "/"; dir = parentDir(dir) {
		if _, exists := v.knownMeta[dir]; !exists {
			v.knownMeta[dir] = drive.EntryMeta{
				PathNFC: dir,
				Name:    path.Base(dir),
				IsDir:   true,
			}
		}
	}
	v.mu.Unlock()
}

func (v *VirtualDrive) lookupOfflineKnownMeta(normPath string) (*drive.EntryMeta, bool) {
	v.mu.RLock()
	if m, ok := v.knownMeta[normPath]; ok {
		v.mu.RUnlock()
		return &m, true
	}
	v.mu.RUnlock()

	prefix := normPath + "/"
	for p := range v.wb.PinnedPaths() {
		if strings.HasPrefix(p, prefix) {
			return &drive.EntryMeta{
				PathNFC: normPath,
				Name:    path.Base(normPath),
				IsDir:   true,
			}, true
		}
	}
	return nil, false
}

// ReadFile opens a streaming reader for remotePath.
// - Pending offline writes are served immediately from the staged writeback payload.
// - Online reads consult the bounded local LRU disk cache (verifying SHA-256) and stream on miss.
// - Offline reads serve cached files from disk, or return ErrOfflineUncached (wrapping syscall.EIO) if uncached.
func (v *VirtualDrive) ReadFile(ctx context.Context, remotePath string) (io.ReadCloser, *drive.EntryMeta, error) {
	if err := v.ensureMounted(); err != nil {
		return nil, nil, err
	}
	normPath, err := normalizeMountPath(remotePath)
	if err != nil {
		return nil, nil, err
	}

	// Serve pending offline writes/deletes directly.
	if pending, ok := v.wb.LatestForPath(normPath); ok {
		if pending.Op == wbOpDelete && pending.Path == normPath {
			return nil, nil, os.ErrNotExist
		}
		if pending.Op == wbOpWrite && pending.Path == normPath && pending.PayloadFile != "" {
			staged := v.wb.stagedPath(pending.PayloadFile)
			f, err := os.Open(staged) //nolint:gosec // staged file is inside controlled mount writeback dir.
			if err != nil {
				return nil, nil, fmt.Errorf("mountfs: open staged writeback %s: %w", normPath, err)
			}
			meta := &drive.EntryMeta{
				EntryID:   pending.EntryID,
				PathNFC:   normPath,
				Name:      path.Base(normPath),
				Size:      pending.SizeBytes,
				SHA256:    pending.SHA256,
				UpdatedAt: pending.QueuedAt,
			}
			if pending.BaseRevision != nil {
				meta.Revision = *pending.BaseRevision
			}
			return f, meta, nil
		}
	}

	meta, err := v.engine.Client().GetMeta(ctx, normPath, "")
	if err != nil {
		if isHubUnreachable(err) {
			v.setStatus("offline", err.Error())
			f, cachedMeta, hit, cerr := v.cache.OpenVerified(normPath, "")
			if cerr != nil {
				return nil, nil, cerr
			}
			if hit {
				return f, cachedMeta, nil
			}
			return nil, nil, fmt.Errorf("%s: %w", normPath, ErrOfflineUncached)
		}
		return nil, nil, translateAPIError(err)
	}
	v.setStatus("synced", "")

	if meta.IsDir {
		return nil, nil, fmt.Errorf("mountfs: %s is a directory", normPath)
	}

	// Check local LRU cache for matching SHA-256.
	if f, _, hit, cerr := v.cache.OpenVerified(normPath, meta.SHA256); cerr == nil && hit {
		return f, meta, nil
	}

	// Cache miss: stream from hub.
	stream, _, err := v.engine.Client().DownloadStream(ctx, normPath, meta.EntryID, 0)
	if err != nil {
		if isHubUnreachable(err) {
			v.setStatus("offline", err.Error())
			return nil, nil, fmt.Errorf("%s: %w", normPath, ErrOfflineUncached)
		}
		return nil, nil, translateAPIError(err)
	}

	// If file fits within the bounded cache capacity, stream into cache and return open disk file.
	_, maxBytes, _, _, _ := v.cache.Stats()
	if meta.Size <= maxBytes {
		defer func() { _ = stream.Close() }()
		f, err := v.cache.PutStream(*meta, stream, v.wb.PinnedPaths())
		if err != nil {
			return nil, nil, err
		}
		return f, meta, nil
	}

	// File exceeds max cache capacity: stream directly from hub so RSS stays bounded (<= 256 MiB).
	return stream, meta, nil
}

// ReadStreamAt opens a streaming reader for remotePath starting at byte offset.
// Cached/staged files return a seeked *os.File; files larger than the LRU cache stream directly
// from the hub via HTTP Range requests in O(1) RAM.
func (v *VirtualDrive) ReadStreamAt(ctx context.Context, remotePath string, offset int64) (io.ReadCloser, *drive.EntryMeta, error) {
	if err := v.ensureMounted(); err != nil {
		return nil, nil, err
	}
	normPath, err := normalizeMountPath(remotePath)
	if err != nil {
		return nil, nil, err
	}
	if offset <= 0 {
		return v.ReadFile(ctx, normPath)
	}

	// Serve pending offline writes directly.
	if pending, ok := v.wb.LatestForPath(normPath); ok {
		if pending.Op == wbOpDelete && pending.Path == normPath {
			return nil, nil, os.ErrNotExist
		}
		if pending.Op == wbOpWrite && pending.Path == normPath && pending.PayloadFile != "" {
			f, err := os.Open(v.wb.stagedPath(pending.PayloadFile)) //nolint:gosec // controlled writeback dir.
			if err != nil {
				return nil, nil, err
			}
			if _, err := f.Seek(offset, io.SeekStart); err != nil {
				_ = f.Close()
				return nil, nil, err
			}
			meta := &drive.EntryMeta{
				EntryID:   pending.EntryID,
				PathNFC:   normPath,
				Name:      path.Base(normPath),
				Size:      pending.SizeBytes,
				SHA256:    pending.SHA256,
				UpdatedAt: pending.QueuedAt,
			}
			return f, meta, nil
		}
	}

	meta, err := v.engine.Client().GetMeta(ctx, normPath, "")
	if err != nil {
		if isHubUnreachable(err) {
			v.setStatus("offline", err.Error())
			f, cachedMeta, hit, cerr := v.cache.OpenVerified(normPath, "")
			if cerr != nil {
				return nil, nil, cerr
			}
			if hit {
				if _, err := f.Seek(offset, io.SeekStart); err != nil {
					_ = f.Close()
					return nil, nil, err
				}
				return f, cachedMeta, nil
			}
			return nil, nil, fmt.Errorf("%s: %w", normPath, ErrOfflineUncached)
		}
		return nil, nil, translateAPIError(err)
	}
	v.setStatus("synced", "")

	if meta.IsDir {
		return nil, nil, fmt.Errorf("mountfs: %s is a directory", normPath)
	}
	if f, _, hit, cerr := v.cache.OpenVerified(normPath, meta.SHA256); cerr == nil && hit {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			_ = f.Close()
			return nil, nil, err
		}
		return f, meta, nil
	}

	stream, _, err := v.engine.Client().DownloadStreamRange(ctx, normPath, meta.EntryID, 0, offset)
	if err != nil {
		if isHubUnreachable(err) {
			v.setStatus("offline", err.Error())
			return nil, nil, fmt.Errorf("%s: %w", normPath, ErrOfflineUncached)
		}
		return nil, nil, translateAPIError(err)
	}
	return stream, meta, nil
}

// Mkdir creates a directory on the hub.
func (v *VirtualDrive) Mkdir(ctx context.Context, remotePath string) (*drive.EntryMeta, error) {
	if err := v.ensureMounted(); err != nil {
		return nil, err
	}
	normPath, err := normalizeMountPath(remotePath)
	if err != nil {
		return nil, err
	}
	meta, err := v.engine.Client().CreateFolder(ctx, normPath)
	if err != nil {
		if isHubUnreachable(err) {
			v.setStatus("offline", err.Error())
			return nil, fmt.Errorf("%s: %w", normPath, ErrOfflineUncached)
		}
		return nil, translateAPIError(err)
	}
	v.setStatus("synced", "")
	return meta, nil
}

// ReadRange reads up to length bytes starting at offset from remotePath.
func (v *VirtualDrive) ReadRange(ctx context.Context, remotePath string, offset, length int64) ([]byte, error) {
	if err := v.ensureMounted(); err != nil {
		return nil, err
	}
	if offset < 0 || length < 0 {
		return nil, errors.New("mountfs: negative offset or length")
	}
	if length == 0 {
		return []byte{}, nil
	}

	rc, _, err := v.ReadFile(ctx, remotePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	if ra, ok := rc.(io.ReaderAt); ok {
		buf := make([]byte, length)
		n, err := ra.ReadAt(buf, offset)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return buf[:n], nil
	}

	if offset > 0 {
		if _, err := io.CopyN(io.Discard, rc, offset); err != nil {
			if errors.Is(err, io.EOF) {
				return []byte{}, nil
			}
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(rc, length))
}

// WriteFile streams r to a staged file (checking the local disk safety reserve before and after staging),
// uploads immediately to the hub using client_mode="mount" when online, or persists into the
// durable offline writeback queue when the hub is unreachable.
func (v *VirtualDrive) WriteFile(ctx context.Context, remotePath string, r io.Reader) (*drive.EntryMeta, error) {
	if err := v.ensureMounted(); err != nil {
		return nil, err
	}
	normPath, err := normalizeMountPath(remotePath)
	if err != nil {
		return nil, err
	}

	// Pre-check local disk safety reserve before creating staged payload.
	if err := v.checkDiskReserve(0); err != nil {
		return nil, err
	}

	tmp, err := os.CreateTemp(v.wb.stagedDir, "wb-*")
	if err != nil {
		return nil, fmt.Errorf("mountfs: create staged write file: %w", err)
	}
	stagedPath := tmp.Name()
	keepStaged := false
	defer func() {
		if !keepStaged {
			_ = tmp.Close()
			_ = os.Remove(stagedPath)
		}
	}()

	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		return nil, fmt.Errorf("mountfs: stage write %s: %w", normPath, err)
	}
	if err := tmp.Sync(); err != nil {
		return nil, fmt.Errorf("mountfs: sync staged write %s: %w", normPath, err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("mountfs: close staged write %s: %w", normPath, err)
	}

	// Re-check local disk safety reserve accounting for written size.
	if err := v.checkDiskReserve(written); err != nil {
		return nil, err
	}

	sha := hex.EncodeToString(h.Sum(nil))
	entryID, baseRev := v.resolveBaseState(normPath)
	if baseRev == nil {
		// Uncached path with no known common ancestor (spec/03 §3, §5, §6):
		// pass ExpectedRevision=0 so hub keeps its canonical version and saves ours as a flagged conflict copy
		// if a file already exists at normPath.
		zero := 0
		baseRev = &zero
	}

	// If there are no earlier pending ops blocking this path, attempt immediate hub upload.
	if v.wb.Len() == 0 {
		meta, err := v.engine.Client().UploadFile(ctx, stagedPath, normPath, syncengine.UploadOptions{
			EntryID:          entryID,
			ExpectedRevision: baseRev,
			ClientMode:       store.ClientModeMount,
		})
		if err == nil {
			v.setStatus("synced", "")
			v.updateCacheAfterUpload(normPath, stagedPath, sha, meta)
			return meta, nil
		}
		if !isHubUnreachable(err) {
			return nil, translateAPIError(err)
		}
		v.setStatus("offline", err.Error())
	}

	// Hub is unreachable (or earlier ops are queued): persist durably in writeback queue.
	keepStaged = true
	item, err := v.wb.EnqueueWrite(normPath, entryID, baseRev, stagedPath, written, sha)
	if err != nil {
		keepStaged = false
		return nil, err
	}

	synth := drive.EntryMeta{
		EntryID:   item.EntryID,
		PathNFC:   normPath,
		Name:      path.Base(normPath),
		Size:      written,
		SHA256:    sha,
		UpdatedAt: item.QueuedAt,
	}
	if item.BaseRevision != nil {
		synth.Revision = *item.BaseRevision
	}
	// Update local cache so offline reads & metadata checks see the latest local version.
	_ = v.cache.PutFromFile(synth, stagedPath, v.wb.PinnedPaths())
	return &synth, nil
}

// DeleteFile soft-deletes remotePath on the hub, or queues the deletion offline if unreachable.
func (v *VirtualDrive) DeleteFile(ctx context.Context, remotePath string) error {
	if err := v.ensureMounted(); err != nil {
		return err
	}
	normPath, err := normalizeMountPath(remotePath)
	if err != nil {
		return err
	}

	entryID, baseRev := v.resolveBaseState(normPath)
	if v.wb.Len() == 0 {
		err := v.engine.Client().Delete(ctx, drive.DeleteRequest{
			Path:             normPath,
			EntryID:          entryID,
			ExpectedRevision: baseRev,
		})
		if err == nil {
			v.setStatus("synced", "")
			v.cache.Remove(normPath)
			return nil
		}
		if !isHubUnreachable(err) {
			return translateAPIError(err)
		}
		v.setStatus("offline", err.Error())
	}

	if _, err := v.wb.EnqueueDelete(normPath, entryID, baseRev); err != nil {
		return err
	}
	v.cache.Remove(normPath)
	return nil
}

// RenameFile renames/moves oldPath to newPath on the hub, or queues the rename offline if unreachable.
func (v *VirtualDrive) RenameFile(ctx context.Context, oldPath, newPath string) (*drive.EntryMeta, error) {
	if err := v.ensureMounted(); err != nil {
		return nil, err
	}
	normOld, err := normalizeMountPath(oldPath)
	if err != nil {
		return nil, err
	}
	normNew, err := normalizeMountPath(newPath)
	if err != nil {
		return nil, err
	}

	entryID, baseRev := v.resolveBaseState(normOld)
	if v.wb.Len() == 0 {
		meta, err := v.engine.Client().Move(ctx, drive.MoveRequest{
			SourcePath:       normOld,
			DestPath:         normNew,
			EntryID:          entryID,
			ExpectedRevision: baseRev,
		})
		if err == nil {
			v.setStatus("synced", "")
			v.cache.Rename(normOld, normNew)
			return meta, nil
		}
		if !isHubUnreachable(err) {
			return nil, translateAPIError(err)
		}
		v.setStatus("offline", err.Error())
	}

	if _, err := v.wb.EnqueueRename(normOld, normNew, entryID, baseRev); err != nil {
		return nil, err
	}
	v.cache.Rename(normOld, normNew)
	synth := &drive.EntryMeta{
		EntryID: entryID,
		PathNFC: normNew,
		Name:    path.Base(normNew),
	}
	if baseRev != nil {
		synth.Revision = *baseRev
	}
	return synth, nil
}

// FlushWriteback replays all durably queued offline operations to the hub in FIFO order
// using client_mode="mount" so hub-side 3-way auto-merge and conflict-copy rules apply cleanly.
func (v *VirtualDrive) FlushWriteback(ctx context.Context) (FlushReport, error) {
	v.flushMu.Lock()
	defer v.flushMu.Unlock()

	if err := v.ensureMounted(); err != nil {
		return FlushReport{}, err
	}

	items := v.wb.Snapshot()
	report := FlushReport{Remaining: len(items)}
	if len(items) == 0 {
		return report, nil
	}

	v.setStatus("syncing", "")
	for _, it := range items {
		switch it.Op {
		case wbOpWrite:
			v.wb.MarkInFlight(it.ID)
			staged := v.wb.stagedPath(it.PayloadFile)
			meta, err := v.engine.Client().UploadFile(ctx, staged, it.Path, syncengine.UploadOptions{
				EntryID:          it.EntryID,
				ExpectedRevision: it.BaseRevision,
				ClientMode:       store.ClientModeMount,
			})
			if err != nil {
				v.wb.ClearInFlight(it.ID)
				if isHubUnreachable(err) {
					v.setStatus("offline", err.Error())
				} else {
					v.setStatus("error", err.Error())
				}
				report.Remaining = v.wb.Len()
				return report, err
			}

			res := FlushResult{
				ItemID:     it.ID,
				Op:         it.Op,
				Path:       it.Path,
				ResultPath: meta.PathNFC,
				Meta:       meta,
			}
			cleanCanonical := false
			if meta.IsConflict || meta.PathNFC != it.Path {
				res.Conflict = true
				report.Conflicts++
				// Canonical path on hub still has hub head; evict local conflicting cached bytes.
				v.cache.Remove(it.Path)
			} else if !strings.EqualFold(meta.SHA256, it.SHA256) {
				res.Merged = true
				report.Merged++
				cleanCanonical = true
				// Hub auto-merged: evict pre-merge cached bytes so next read fetches merged content.
				v.cache.Remove(it.Path)
			} else {
				cleanCanonical = true
				// Only refresh cache with this flushed payload if no newer write for the same path superseded it.
				if latest, ok := v.wb.LatestForPath(it.Path); !ok || latest.ID == it.ID {
					_ = v.cache.PutFromFile(*meta, staged, v.wb.PinnedPaths())
				}
			}

			if err := v.wb.CompleteWrite(it.ID, it.PayloadFile, it.Path, meta.EntryID, meta.Revision, cleanCanonical); err != nil {
				report.Remaining = v.wb.Len()
				return report, err
			}
			report.Flushed++
			report.Results = append(report.Results, res)

		case wbOpDelete:
			err := v.engine.Client().Delete(ctx, drive.DeleteRequest{
				Path:             it.Path,
				EntryID:          it.EntryID,
				ExpectedRevision: it.BaseRevision,
			})
			deleteConflict := false
			if err != nil {
				var apiErr *syncengine.APIError
				if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict {
					// Delete vs. Edit: hub has a newer edit, so Edit wins (spec/03 §6).
					// Drop the obsolete local delete so subsequent queued mutations are never blocked.
					deleteConflict = true
					report.Conflicts++
					v.cache.Remove(it.Path)
				} else if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusNotFound {
					if isHubUnreachable(err) {
						v.setStatus("offline", err.Error())
					} else {
						v.setStatus("error", err.Error())
					}
					report.Remaining = v.wb.Len()
					return report, err
				}
			}
			if err := v.wb.RemoveByID(it.ID); err != nil {
				report.Remaining = v.wb.Len()
				return report, err
			}
			report.Flushed++
			report.Results = append(report.Results, FlushResult{
				ItemID:   it.ID,
				Op:       it.Op,
				Path:     it.Path,
				Conflict: deleteConflict,
			})

		case wbOpRename:
			meta, err := v.engine.Client().Move(ctx, drive.MoveRequest{
				SourcePath:       it.Path,
				DestPath:         it.NewPath,
				EntryID:          it.EntryID,
				ExpectedRevision: it.BaseRevision,
			})
			if err != nil {
				if isHubUnreachable(err) {
					v.setStatus("offline", err.Error())
				} else {
					v.setStatus("error", err.Error())
				}
				report.Remaining = v.wb.Len()
				return report, err
			}
			if err := v.wb.RemoveByID(it.ID); err != nil {
				report.Remaining = v.wb.Len()
				return report, err
			}
			report.Flushed++
			report.Results = append(report.Results, FlushResult{
				ItemID:     it.ID,
				Op:         it.Op,
				Path:       it.Path,
				ResultPath: meta.PathNFC,
				Conflict:   meta.IsConflict,
				Meta:       meta,
			})
		}
	}

	report.Remaining = v.wb.Len()
	v.setStatus("synced", "")
	return report, nil
}

func (v *VirtualDrive) updateCacheAfterUpload(normPath, stagedPath, writtenSHA string, meta *drive.EntryMeta) {
	if meta == nil {
		return
	}
	if meta.IsConflict || meta.PathNFC != normPath || !strings.EqualFold(meta.SHA256, writtenSHA) {
		v.cache.Remove(normPath)
		return
	}
	_ = v.cache.PutFromFile(*meta, stagedPath, v.wb.PinnedPaths())
}

func (v *VirtualDrive) resolveBaseState(normPath string) (string, *int) {
	if pending, ok := v.wb.LatestForPath(normPath); ok && pending.Op == wbOpWrite {
		return pending.EntryID, copyIntPtr(pending.BaseRevision)
	}
	if cached, ok := v.cache.GetMeta(normPath); ok {
		var revPtr *int
		if cached.Revision > 0 {
			r := cached.Revision
			revPtr = &r
		}
		return cached.EntryID, revPtr
	}
	return "", nil
}

func (v *VirtualDrive) checkDiskReserve(neededBytes int64) error {
	if err := blobs.CheckDiskReserve(v.stateDir, neededBytes, v.reservePolicy, v.diskSpaceFn); err != nil {
		if errors.Is(err, blobs.ErrInsufficientStorage) {
			return fmt.Errorf("%w: %v", ErrNoSpace, err)
		}
		return err
	}
	return nil
}

func normalizeMountPath(raw string) (string, error) {
	if raw == "" || raw == "/" {
		return "/", nil
	}
	norm, _, err := drive.NormalizeAndValidatePath(raw)
	if err != nil {
		return "", err
	}
	return norm, nil
}

func parentDir(p string) string {
	d := path.Dir(p)
	if d == "." || d == "" {
		return "/"
	}
	return d
}

func isHubUnreachable(err error) bool {
	if err == nil {
		return false
	}
	// API errors mean the hub responded with an HTTP status code (reachable).
	var apiErr *syncengine.APIError
	if errors.As(err, &apiErr) {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	return true
}

func translateAPIError(err error) error {
	var apiErr *syncengine.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case http.StatusNotFound:
			return fmt.Errorf("%w: %s", os.ErrNotExist, apiErr.Message)
		case http.StatusForbidden, http.StatusUnauthorized:
			return fmt.Errorf("%w: %s", os.ErrPermission, apiErr.Message)
		}
	}
	return err
}
