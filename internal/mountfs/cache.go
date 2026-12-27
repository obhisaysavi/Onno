package mountfs

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/onno-drive/onno/internal/drive"
)

// DefaultMaxCacheBytes is the default bounded local LRU disk read cache size (2 GiB, spec/02 §7).
const DefaultMaxCacheBytes int64 = 2 << 30

// cacheEntry represents a single cached file payload on disk.
type cacheEntry struct {
	PathNFC    string          `json:"path_nfc"`
	FileName   string          `json:"file_name"`
	SizeBytes  int64           `json:"size_bytes"`
	SHA256     string          `json:"sha256"`
	Revision   int             `json:"revision"`
	EntryID    string          `json:"entry_id"`
	Meta       drive.EntryMeta `json:"meta"`
	LastAccess time.Time       `json:"last_access"`
}

// diskLRUCache is a bounded local disk LRU read cache storing verified file payloads
// on disk and persisting its index atomically so cached files survive process restarts.
type diskLRUCache struct {
	mu       sync.Mutex
	dir      string
	idxPath  string
	maxBytes int64
	curBytes int64
	lru      *list.List
	byPath   map[string]*list.Element
	hits     int64
	misses   int64
}

func newDiskLRUCache(dir string, maxBytes int64) (*diskLRUCache, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxCacheBytes
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("mountfs: create cache dir: %w", err)
	}
	c := &diskLRUCache{
		dir:      dir,
		idxPath:  filepath.Join(dir, "cache_index.json"),
		maxBytes: maxBytes,
		lru:      list.New(),
		byPath:   make(map[string]*list.Element),
	}
	if err := c.loadIndex(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *diskLRUCache) loadIndex() error {
	raw, err := os.ReadFile(c.idxPath) //nolint:gosec // idxPath is inside configured mount state directory.
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("mountfs: read cache index: %w", err)
	}
	var entries []*cacheEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		// Corrupted index: start clean without failing mount startup.
		return nil
	}
	for _, en := range entries {
		if en == nil || en.PathNFC == "" || en.FileName == "" {
			continue
		}
		fullPath := filepath.Join(c.dir, filepath.Base(en.FileName))
		info, err := os.Stat(fullPath)
		if err != nil || info.IsDir() {
			continue
		}
		en.FileName = filepath.Base(en.FileName)
		en.SizeBytes = info.Size()
		elem := c.lru.PushBack(en)
		c.byPath[en.PathNFC] = elem
		c.curBytes += en.SizeBytes
	}
	c.evictLocked(nil)
	return nil
}

func (c *diskLRUCache) saveIndexLocked() error {
	entries := make([]*cacheEntry, 0, c.lru.Len())
	for e := c.lru.Front(); e != nil; e = e.Next() {
		entries = append(entries, e.Value.(*cacheEntry))
	}
	raw, err := json.MarshalIndent(entries, "", "  ")
	if err != nil {
		return fmt.Errorf("mountfs: marshal cache index: %w", err)
	}
	return writeFileAtomic(c.idxPath, raw)
}

func (c *diskLRUCache) filePath(en *cacheEntry) string {
	return filepath.Join(c.dir, filepath.Base(en.FileName))
}

// GetMeta returns cached metadata if pathNFC is present in cache without modifying LRU order.
func (c *diskLRUCache) GetMeta(pathNFC string) (*drive.EntryMeta, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.byPath[pathNFC]
	if !ok {
		return nil, false
	}
	en := elem.Value.(*cacheEntry)
	cp := en.Meta
	return &cp, true
}

// OpenVerified opens a cached file for streaming read, verifying its SHA-256 on disk.
// If wantSHA256 is non-empty and differs from the cached entry, returns (nil, nil, false, nil) as a cache miss.
func (c *diskLRUCache) OpenVerified(pathNFC, wantSHA256 string) (*os.File, *drive.EntryMeta, bool, error) {
	c.mu.Lock()
	elem, ok := c.byPath[pathNFC]
	if !ok {
		c.misses++
		c.mu.Unlock()
		return nil, nil, false, nil
	}
	en := elem.Value.(*cacheEntry)
	want := strings.ToLower(strings.TrimSpace(wantSHA256))
	if want != "" && strings.ToLower(en.SHA256) != want {
		c.misses++
		c.mu.Unlock()
		return nil, nil, false, nil
	}
	fullPath := c.filePath(en)
	expectedSHA := strings.ToLower(en.SHA256)
	metaCopy := en.Meta
	c.lru.MoveToFront(elem)
	en.LastAccess = time.Now().UTC()
	c.hits++
	c.mu.Unlock()

	if err := verifyFileSHA256(fullPath, expectedSHA); err != nil {
		// Evict corrupted/missing cache file and treat as cache miss.
		c.Remove(pathNFC)
		return nil, nil, false, nil
	}
	f, err := os.Open(fullPath) //nolint:gosec // fullPath is inside controlled mount cache dir.
	if err != nil {
		c.Remove(pathNFC)
		return nil, nil, false, nil
	}
	return f, &metaCopy, true, nil
}

// PutStream streams r into a temp file inside cache dir, verifies SHA-256 against meta.SHA256
// (if provided), commits it to the LRU cache, evicts oldest unpinned entries beyond maxBytes,
// and returns an open *os.File positioned at offset 0.
func (c *diskLRUCache) PutStream(meta drive.EntryMeta, r io.Reader, pinned map[string]bool) (*os.File, error) {
	tmp, err := os.CreateTemp(c.dir, ".cache-tmp-*")
	if err != nil {
		return nil, fmt.Errorf("mountfs: create temp cache file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, h), r)
	if err != nil {
		return nil, fmt.Errorf("mountfs: stream to cache: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return nil, fmt.Errorf("mountfs: sync cache file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("mountfs: close cache file: %w", err)
	}

	gotSHA := hex.EncodeToString(h.Sum(nil))
	if meta.SHA256 != "" && !strings.EqualFold(meta.SHA256, gotSHA) {
		return nil, fmt.Errorf("mountfs: cache SHA-256 mismatch for %s: expected %s, got %s", meta.PathNFC, meta.SHA256, gotSHA)
	}
	meta.SHA256 = gotSHA
	meta.Size = written

	finalName := cacheFileName(meta.PathNFC, gotSHA)
	finalPath := filepath.Join(c.dir, finalName)

	c.mu.Lock()
	reuseExisting := false
	if _, statErr := os.Stat(finalPath); statErr == nil && verifyFileSHA256(finalPath, gotSHA) == nil {
		reuseExisting = true
	}
	if reuseExisting {
		_ = os.Remove(tmpPath)
		cleanup = false
	} else {
		if err := os.Rename(tmpPath, finalPath); err != nil {
			// On Windows, another concurrent reader may have already committed and opened finalPath.
			if verifyFileSHA256(finalPath, gotSHA) == nil {
				_ = os.Remove(tmpPath)
				cleanup = false
			} else {
				c.mu.Unlock()
				return nil, fmt.Errorf("mountfs: commit cache file: %w", err)
			}
		} else {
			cleanup = false
		}
	}

	if prev, ok := c.byPath[meta.PathNFC]; ok {
		oldEn := prev.Value.(*cacheEntry)
		c.curBytes -= oldEn.SizeBytes
		if oldEn.FileName != finalName {
			_ = os.Remove(c.filePath(oldEn))
		}
		c.lru.Remove(prev)
		delete(c.byPath, meta.PathNFC)
	}
	en := &cacheEntry{
		PathNFC:    meta.PathNFC,
		FileName:   finalName,
		SizeBytes:  written,
		SHA256:     gotSHA,
		Revision:   meta.Revision,
		EntryID:    meta.EntryID,
		Meta:       meta,
		LastAccess: time.Now().UTC(),
	}
	elem := c.lru.PushFront(en)
	c.byPath[meta.PathNFC] = elem
	c.curBytes += written
	c.evictLocked(pinned)
	_ = c.saveIndexLocked()
	c.mu.Unlock()

	f, err := os.Open(finalPath) //nolint:gosec // finalPath is inside controlled mount cache dir.
	if err != nil {
		return nil, fmt.Errorf("mountfs: reopen cached file: %w", err)
	}
	return f, nil
}

// PutFromFile copies an existing local file into the LRU cache (streaming, zero full-file RAM buffer).
func (c *diskLRUCache) PutFromFile(meta drive.EntryMeta, srcPath string, pinned map[string]bool) error {
	f, err := os.Open(srcPath) //nolint:gosec // srcPath is staged file inside mount state dir.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	cached, err := c.PutStream(meta, f, pinned)
	if err != nil {
		return err
	}
	return cached.Close()
}

// Rename updates a cached entry's path key if present.
func (c *diskLRUCache) Rename(oldPath, newPath string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.byPath[oldPath]
	if !ok {
		return
	}
	if prev, exists := c.byPath[newPath]; exists {
		oldEn := prev.Value.(*cacheEntry)
		c.curBytes -= oldEn.SizeBytes
		_ = os.Remove(c.filePath(oldEn))
		c.lru.Remove(prev)
		delete(c.byPath, newPath)
	}
	en := elem.Value.(*cacheEntry)
	delete(c.byPath, oldPath)
	en.PathNFC = newPath
	en.Meta.PathNFC = newPath
	en.Meta.Name = filepath.Base(newPath)
	c.byPath[newPath] = elem
	c.lru.MoveToFront(elem)
	_ = c.saveIndexLocked()
}

// Remove deletes a cached entry from the index and disk.
func (c *diskLRUCache) Remove(pathNFC string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.byPath[pathNFC]
	if !ok {
		return
	}
	en := elem.Value.(*cacheEntry)
	c.curBytes -= en.SizeBytes
	_ = os.Remove(c.filePath(en))
	c.lru.Remove(elem)
	delete(c.byPath, pathNFC)
	_ = c.saveIndexLocked()
}

// Stats returns (curBytes, maxBytes, entryCount, hits, misses).
func (c *diskLRUCache) Stats() (int64, int64, int, int64, int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.curBytes, c.maxBytes, c.lru.Len(), c.hits, c.misses
}

// Save persists the cache index atomically.
func (c *diskLRUCache) Save() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.saveIndexLocked()
}

func (c *diskLRUCache) evictLocked(pinned map[string]bool) {
	for c.curBytes > c.maxBytes && c.lru.Len() > 0 {
		// Walk from oldest (back) toward newest, skipping pinned entries.
		var victim *list.Element
		for e := c.lru.Back(); e != nil; e = e.Prev() {
			en := e.Value.(*cacheEntry)
			if pinned != nil && pinned[en.PathNFC] {
				continue
			}
			victim = e
			break
		}
		if victim == nil {
			break
		}
		en := victim.Value.(*cacheEntry)
		c.curBytes -= en.SizeBytes
		_ = os.Remove(c.filePath(en))
		c.lru.Remove(victim)
		delete(c.byPath, en.PathNFC)
	}
}

func cacheFileName(pathNFC, sha string) string {
	sum := sha256.Sum256([]byte(pathNFC))
	prefix := hex.EncodeToString(sum[:8])
	shortSHA := sha
	if len(shortSHA) > 16 {
		shortSHA = shortSHA[:16]
	}
	return fmt.Sprintf("c-%s-%s.blob", prefix, shortSHA)
}

func verifyFileSHA256(path, expectedSHA string) error {
	f, err := os.Open(path) //nolint:gosec // Controlled cache/staging path.
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if expectedSHA == "" {
		return nil
	}
	got := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(got, expectedSHA) {
		return fmt.Errorf("sha256 mismatch: expected %s, got %s", expectedSHA, got)
	}
	return nil
}

func writeFileAtomic(dest string, data []byte) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".onno-atomic-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return err
	}
	cleanup = false
	return nil
}
