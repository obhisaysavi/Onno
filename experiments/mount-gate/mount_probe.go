package mountgate

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
)

// Sentinel errors matching FR-4 and spec/02 §7 mount semantics.
var (
	ErrNotMounted      = errors.New("virtual drive is not mounted")
	ErrOfflineUncached = fmt.Errorf("file is not cached and hub is offline: %w", syscall.EIO)
	ErrDiskReserve     = fmt.Errorf("local disk safety reserve exceeded: %w", syscall.ENOSPC)
	ErrNotFound        = os.ErrNotExist
)

// DriverProbeResult records OS-specific mount driver availability on the current host.
type DriverProbeResult struct {
	OS         string `json:"os"`
	Arch       string `json:"arch"`
	Driver     string `json:"driver"`
	Available  bool   `json:"available"`
	CGOEnabled bool   `json:"cgo_enabled"`
	Detail     string `json:"detail"`
}

// RemoteHub simulates the authoritative hub blob/file store with an online/offline toggle.
type RemoteHub struct {
	mu     sync.RWMutex
	online bool
	files  map[string][]byte
}

// NewRemoteHub returns an online in-memory RemoteHub for harness testing.
func NewRemoteHub() *RemoteHub {
	return &RemoteHub{
		online: true,
		files:  make(map[string][]byte),
	}
}

// SetOnline toggles hub reachability to test offline mount behaviour.
func (h *RemoteHub) SetOnline(online bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.online = online
}

// IsOnline reports whether the simulated hub is currently reachable.
func (h *RemoteHub) IsOnline() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.online
}

// Seed writes initial file bytes directly to the simulated hub.
func (h *RemoteHub) Seed(path string, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	cp := make([]byte, len(data))
	copy(cp, data)
	h.files[path] = cp
}

// Get retrieves file bytes from the hub or returns EIO when offline.
func (h *RemoteHub) Get(path string) ([]byte, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if !h.online {
		return nil, syscall.EIO
	}
	b, ok := h.files[path]
	if !ok {
		return nil, ErrNotFound
	}
	cp := make([]byte, len(b))
	copy(cp, b)
	return cp, nil
}

// Put stores file bytes on the hub or returns EIO when offline.
func (h *RemoteHub) Put(path string, data []byte) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.online {
		return syscall.EIO
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	h.files[path] = cp
	return nil
}

// List returns all sorted file paths on the hub or EIO when offline.
func (h *RemoteHub) List() ([]string, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if !h.online {
		return nil, syscall.EIO
	}
	out := make([]string, 0, len(h.files))
	for k := range h.files {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

type writebackEntry struct {
	Path string `json:"path"`
	Data []byte `json:"data"`
}

type cacheEntry struct {
	data []byte
	seq  uint64
}

// VirtualMount is a pure-Go (CGO_ENABLED=0) virtual filesystem model implementing
// bounded LRU read caching, persistent offline writeback queueing with disk
// reserve guard, offline uncached EIO errors, and clean mount/unmount lifecycle.
type VirtualMount struct {
	mu               sync.Mutex
	hub              *RemoteHub
	mounted          bool
	cacheDir         string
	queuePath        string
	maxCacheBytes    int64
	curCacheBytes    int64
	maxQueueBytes    int64
	accessSeq        uint64
	cache            map[string]*cacheEntry
	writebackQueue   []writebackEntry
	cacheHits        int
	cacheMisses      int
	offlineReadErrs  int
	offlineQueuedOps int
	flushedOps       int
}

// NewVirtualMount constructs a VirtualMount backed by workDir for persistent writeback state.
func NewVirtualMount(hub *RemoteHub, workDir string, maxCacheBytes, maxQueueBytes int64) (*VirtualMount, error) {
	vm := &VirtualMount{
		hub:           hub,
		cacheDir:      workDir,
		queuePath:     filepath.Join(workDir, "writeback_queue.json"),
		maxCacheBytes: maxCacheBytes,
		maxQueueBytes: maxQueueBytes,
		cache:         make(map[string]*cacheEntry),
	}
	if err := vm.loadQueueLocked(); err != nil {
		return nil, err
	}
	return vm, nil
}

// Mount activates the virtual filesystem adapter.
func (vm *VirtualMount) Mount() error {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	vm.mounted = true
	return nil
}

// Unmount flushes queue metadata and deactivates the virtual filesystem.
func (vm *VirtualMount) Unmount() error {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if !vm.mounted {
		return nil
	}
	if err := vm.persistQueueLocked(); err != nil {
		return err
	}
	vm.mounted = false
	return nil
}

// ReadFile serves cached bytes or fetches from the hub; returns EIO if offline and uncached.
func (vm *VirtualMount) ReadFile(path string) ([]byte, error) {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if !vm.mounted {
		return nil, ErrNotMounted
	}
	if entry, ok := vm.cache[path]; ok {
		vm.accessSeq++
		entry.seq = vm.accessSeq
		vm.cacheHits++
		cp := make([]byte, len(entry.data))
		copy(cp, entry.data)
		return cp, nil
	}

	vm.cacheMisses++
	if !vm.hub.IsOnline() {
		vm.offlineReadErrs++
		return nil, ErrOfflineUncached
	}

	data, err := vm.hub.Get(path)
	if err != nil {
		return nil, err
	}
	vm.putCacheLocked(path, data)
	return data, nil
}

// WriteFile writes through when online or appends to the persistent offline writeback queue.
func (vm *VirtualMount) WriteFile(path string, data []byte) error {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if !vm.mounted {
		return ErrNotMounted
	}
	if vm.hub.IsOnline() {
		if err := vm.hub.Put(path, data); err != nil {
			return err
		}
		vm.putCacheLocked(path, data)
		return nil
	}

	// Offline mode: allow write to cached files into persistent writeback queue,
	// enforcing local disk reserve cap (maxQueueBytes).
	if _, cached := vm.cache[path]; !cached {
		return ErrOfflineUncached
	}
	var queuedBytes int64
	for _, q := range vm.writebackQueue {
		queuedBytes += int64(len(q.Data))
	}
	if queuedBytes+int64(len(data)) > vm.maxQueueBytes {
		return ErrDiskReserve
	}

	cp := make([]byte, len(data))
	copy(cp, data)
	vm.writebackQueue = append(vm.writebackQueue, writebackEntry{Path: path, Data: cp})
	vm.offlineQueuedOps++
	vm.putCacheLocked(path, cp)
	return vm.persistQueueLocked()
}

// StatSize returns the byte length of path through the virtual mount.
func (vm *VirtualMount) StatSize(path string) (int64, error) {
	b, err := vm.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return int64(len(b)), nil
}

// ListDir returns visible paths from the hub (online) or local cache (offline).
func (vm *VirtualMount) ListDir() ([]string, error) {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if !vm.mounted {
		return nil, ErrNotMounted
	}
	if vm.hub.IsOnline() {
		return vm.hub.List()
	}
	out := make([]string, 0, len(vm.cache))
	for k := range vm.cache {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}

// ReconnectAndFlush flushes the persistent writeback queue to the hub in FIFO order.
func (vm *VirtualMount) ReconnectAndFlush() (int, error) {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if !vm.mounted {
		return 0, ErrNotMounted
	}
	if !vm.hub.IsOnline() {
		return 0, ErrOfflineUncached
	}
	flushed := 0
	for len(vm.writebackQueue) > 0 {
		item := vm.writebackQueue[0]
		if err := vm.hub.Put(item.Path, item.Data); err != nil {
			return flushed, err
		}
		vm.writebackQueue = vm.writebackQueue[1:]
		flushed++
		vm.flushedOps++
	}
	if err := vm.persistQueueLocked(); err != nil {
		return flushed, err
	}
	return flushed, nil
}

// PendingWritebacks returns the count of queued offline writes not yet flushed.
func (vm *VirtualMount) PendingWritebacks() int {
	vm.mu.Lock()
	defer vm.mu.Unlock()
	return len(vm.writebackQueue)
}

func (vm *VirtualMount) putCacheLocked(path string, data []byte) {
	cp := make([]byte, len(data))
	copy(cp, data)
	if old, ok := vm.cache[path]; ok {
		vm.curCacheBytes -= int64(len(old.data))
	}
	vm.accessSeq++
	vm.cache[path] = &cacheEntry{data: cp, seq: vm.accessSeq}
	vm.curCacheBytes += int64(len(cp))

	// Evict least-recently-used entries if over maxCacheBytes.
	for vm.curCacheBytes > vm.maxCacheBytes && len(vm.cache) > 1 {
		var oldestKey string
		oldestSeq := ^uint64(0)
		for k, v := range vm.cache {
			if k == path {
				continue
			}
			if v.seq < oldestSeq {
				oldestSeq = v.seq
				oldestKey = k
			}
		}
		if oldestKey == "" {
			break
		}
		vm.curCacheBytes -= int64(len(vm.cache[oldestKey].data))
		delete(vm.cache, oldestKey)
	}
}

func (vm *VirtualMount) persistQueueLocked() error {
	raw, err := json.Marshal(vm.writebackQueue)
	if err != nil {
		return err
	}
	tmp := vm.queuePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, vm.queuePath)
}

func (vm *VirtualMount) loadQueueLocked() error {
	raw, err := os.ReadFile(vm.queuePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	return json.Unmarshal(raw, &vm.writebackQueue)
}

// HarnessReport summarizes the 100-op sequential virtual filesystem test run.
type HarnessReport struct {
	OS                string            `json:"os"`
	Arch              string            `json:"arch"`
	TotalOps          int               `json:"total_ops"`
	CacheHits         int               `json:"cache_hits"`
	CacheMisses       int               `json:"cache_misses"`
	OfflineReadErrors int               `json:"offline_read_errors"`
	OfflineQueued     int               `json:"offline_queued"`
	WritebacksFlushed int               `json:"writebacks_flushed"`
	CleanUnmount      bool              `json:"clean_unmount"`
	DriverProbe       DriverProbeResult `json:"driver_probe"`
}

// Run100OpHarness executes 100 sequential filesystem operations covering mount,
// cached/uncached reads, offline EIO error, persistent offline writeback +
// reload + reconnect flush, and clean unmount.
func Run100OpHarness(workDir string) (HarnessReport, error) {
	hub := NewRemoteHub()
	for i := 0; i < 20; i++ {
		hub.Seed(fmt.Sprintf("/drive/file_%02d.txt", i), []byte(fmt.Sprintf("initial content %02d\n", i)))
	}

	vm, err := NewVirtualMount(hub, workDir, 2*1024*1024, 512*1024)
	if err != nil {
		return HarnessReport{}, err
	}

	ops := 0
	// Op 1: Mount open.
	if err := vm.Mount(); err != nil {
		return HarnessReport{}, fmt.Errorf("op 1 mount: %w", err)
	}
	ops++

	// Ops 2..11 (10 ops): Online uncached reads populating LRU cache for files 0..9.
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/drive/file_%02d.txt", i)
		b, err := vm.ReadFile(p)
		if err != nil {
			return HarnessReport{}, fmt.Errorf("op %d online read %s: %w", ops+1, p, err)
		}
		if !strings.Contains(string(b), fmt.Sprintf("initial content %02d", i)) {
			return HarnessReport{}, fmt.Errorf("unexpected content for %s", p)
		}
		ops++
	}

	// Ops 12..21 (10 ops): Online cached reads for files 0..9.
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/drive/file_%02d.txt", i)
		if _, err := vm.ReadFile(p); err != nil {
			return HarnessReport{}, fmt.Errorf("op %d cached read %s: %w", ops+1, p, err)
		}
		ops++
	}

	// Switch hub offline.
	hub.SetOnline(false)

	// Ops 22..31 (10 ops): Offline reads of uncached files 10..19 MUST return EIO.
	for i := 10; i < 20; i++ {
		p := fmt.Sprintf("/drive/file_%02d.txt", i)
		_, err := vm.ReadFile(p)
		if !errors.Is(err, syscall.EIO) {
			return HarnessReport{}, fmt.Errorf("op %d expected EIO for uncached offline %s, got %v", ops+1, p, err)
		}
		ops++
	}

	// Ops 32..41 (10 ops): Offline reads of cached files 0..9 MUST succeed.
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/drive/file_%02d.txt", i)
		if _, err := vm.ReadFile(p); err != nil {
			return HarnessReport{}, fmt.Errorf("op %d offline cached read %s: %w", ops+1, p, err)
		}
		ops++
	}

	// Ops 42..51 (10 ops): Offline writes to cached files 0..9 -> persisted to writeback queue.
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/drive/file_%02d.txt", i)
		payload := []byte(fmt.Sprintf("offline edit %02d\n", i))
		if err := vm.WriteFile(p, payload); err != nil {
			return HarnessReport{}, fmt.Errorf("op %d offline write %s: %w", ops+1, p, err)
		}
		ops++
	}

	// Verify writeback queue persisted on disk by instantiating a fresh VirtualMount over workDir.
	reloaded, err := NewVirtualMount(hub, workDir, 2*1024*1024, 512*1024)
	if err != nil {
		return HarnessReport{}, fmt.Errorf("reload writeback queue: %w", err)
	}
	if reloaded.PendingWritebacks() != 10 {
		return HarnessReport{}, fmt.Errorf("expected 10 persisted writebacks on disk, got %d", reloaded.PendingWritebacks())
	}

	// Reconnect hub and flush writeback queue.
	hub.SetOnline(true)
	flushed, err := vm.ReconnectAndFlush()
	if err != nil {
		return HarnessReport{}, fmt.Errorf("reconnect flush: %w", err)
	}
	if flushed != 10 {
		return HarnessReport{}, fmt.Errorf("expected 10 flushed writebacks, got %d", flushed)
	}

	// Ops 52..61 (10 ops): Verify hub received all 10 offline edits byte-for-byte.
	for i := 0; i < 10; i++ {
		p := fmt.Sprintf("/drive/file_%02d.txt", i)
		got, err := hub.Get(p)
		if err != nil {
			return HarnessReport{}, fmt.Errorf("op %d verify hub %s: %w", ops+1, p, err)
		}
		want := fmt.Sprintf("offline edit %02d\n", i)
		if string(got) != want {
			return HarnessReport{}, fmt.Errorf("hub mismatch on %s: got %q want %q", p, string(got), want)
		}
		ops++
	}

	// Ops 62..99 (38 ops): Sequential mixed online list, stat, write, and read ops.
	for i := 0; i < 38; i++ {
		idx := i % 20
		p := fmt.Sprintf("/drive/file_%02d.txt", idx)
		switch i % 4 {
		case 0:
			if _, err := vm.ListDir(); err != nil {
				return HarnessReport{}, fmt.Errorf("op %d listdir: %w", ops+1, err)
			}
		case 1:
			if _, err := vm.StatSize(p); err != nil {
				return HarnessReport{}, fmt.Errorf("op %d stat %s: %w", ops+1, p, err)
			}
		case 2:
			if err := vm.WriteFile(p, []byte(fmt.Sprintf("online update %02d op %d\n", idx, i))); err != nil {
				return HarnessReport{}, fmt.Errorf("op %d write %s: %w", ops+1, p, err)
			}
		default:
			if _, err := vm.ReadFile(p); err != nil {
				return HarnessReport{}, fmt.Errorf("op %d read %s: %w", ops+1, p, err)
			}
		}
		ops++
	}

	// Op 100: Clean unmount and confirm subsequent read returns ErrNotMounted.
	if err := vm.Unmount(); err != nil {
		return HarnessReport{}, fmt.Errorf("op 100 unmount: %w", err)
	}
	ops++

	cleanUnmount := errors.Is(func() error {
		_, rErr := vm.ReadFile("/drive/file_00.txt")
		return rErr
	}(), ErrNotMounted)

	if !cleanUnmount {
		return HarnessReport{}, fmt.Errorf("expected ErrNotMounted after unmount")
	}

	return HarnessReport{
		OS:                runtime.GOOS,
		Arch:              runtime.GOARCH,
		TotalOps:          ops,
		CacheHits:         vm.cacheHits,
		CacheMisses:       vm.cacheMisses,
		OfflineReadErrors: vm.offlineReadErrs,
		OfflineQueued:     vm.offlineQueuedOps,
		WritebacksFlushed: vm.flushedOps,
		CleanUnmount:      cleanUnmount,
		DriverProbe:       ProbeHostDriver(),
	}, nil
}
