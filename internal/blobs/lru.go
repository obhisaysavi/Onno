package blobs

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// DefaultS3LRUCacheBytes is the spec-defined 2 GiB default local LRU cache size for S3 chunks.
const DefaultS3LRUCacheBytes = 2 << 30

type lruEntry struct {
	hash string
	size int64
}

// LRUCache is a bounded on-disk LRU cache for content-addressed chunks.
type LRUCache struct {
	dir      string
	tmpDir   string
	maxBytes int64

	mu      sync.Mutex
	curSize int64
	ll      *list.List
	items   map[string]*list.Element
}

// NewLRUCache creates or opens a bounded disk LRU cache at dir with capacity maxBytes.
func NewLRUCache(dir string, maxBytes int64) (*LRUCache, error) {
	if dir == "" {
		return nil, fmt.Errorf("blobs: cache dir is required")
	}
	if maxBytes <= 0 {
		maxBytes = DefaultS3LRUCacheBytes
	}
	tmpDir := filepath.Join(dir, ".tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("blobs: create lru dir: %w", err)
	}
	c := &LRUCache{
		dir:      dir,
		tmpDir:   tmpDir,
		maxBytes: maxBytes,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
	}
	_ = c.loadExisting()
	return c, nil
}

func (c *LRUCache) chunkPath(hashHex string) string {
	return filepath.Join(c.dir, hashHex[:2], hashHex)
}

func (c *LRUCache) loadExisting() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	shards, err := os.ReadDir(c.dir)
	if err != nil {
		return err
	}
	for _, shard := range shards {
		if !shard.IsDir() || shard.Name() == ".tmp" || len(shard.Name()) != 2 {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(c.dir, shard.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			if err := ValidateHash(e.Name()); err != nil {
				continue
			}
			info, err := e.Info()
			if err != nil {
				continue
			}
			el := c.ll.PushBack(&lruEntry{hash: e.Name(), size: info.Size()})
			c.items[e.Name()] = el
			c.curSize += info.Size()
		}
	}
	c.evictLocked()
	return nil
}

// CurrentBytes returns the current total cached bytes.
func (c *LRUCache) CurrentBytes() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.curSize
}

// EntryCount returns the number of cached chunks.
func (c *LRUCache) EntryCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// Get opens a cached chunk if present, marks it most-recently-used, and verifies SHA-256 on read.
func (c *LRUCache) Get(hashHex string) (io.ReadCloser, int64, bool) {
	c.mu.Lock()
	el, ok := c.items[hashHex]
	if !ok {
		c.mu.Unlock()
		return nil, 0, false
	}
	c.ll.MoveToFront(el)
	c.mu.Unlock()

	p := c.chunkPath(hashHex)
	f, err := os.Open(p) //nolint:gosec // p is validated content-addressed path under cache dir.
	if err != nil {
		c.Delete(hashHex)
		return nil, 0, false
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		c.Delete(hashHex)
		return nil, 0, false
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		_ = f.Close()
		c.Delete(hashHex)
		return nil, 0, false
	}
	if hex.EncodeToString(h.Sum(nil)) != hashHex {
		_ = f.Close()
		c.Delete(hashHex)
		return nil, 0, false
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		c.Delete(hashHex)
		return nil, 0, false
	}
	return newVerifyingReadCloser(f, hashHex), info.Size(), true
}

// PutFromReader streams r into a temp file, verifies expectedHash, moves it into the LRU cache,
// and evicts least-recently-used entries until CurrentBytes <= maxBytes.
func (c *LRUCache) PutFromReader(expectedHash string, r io.Reader) (int64, error) {
	tmpFile, err := os.CreateTemp(c.tmpDir, "lru-*")
	if err != nil {
		return 0, fmt.Errorf("blobs: create lru temp: %w", err)
	}
	tmpPath := tmpFile.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(r, MaxChunkSize+1))
	if err != nil {
		return 0, err
	}
	if n > MaxChunkSize {
		return 0, ErrChunkTooLarge
	}
	gotHash := hex.EncodeToString(h.Sum(nil))
	if gotHash != expectedHash {
		return 0, fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, expectedHash, gotHash)
	}
	if err := tmpFile.Close(); err != nil {
		return 0, err
	}

	// If a single chunk exceeds maxBytes, skip caching it (still verified and valid).
	if n > c.maxBytes {
		return n, nil
	}

	dstPath := c.chunkPath(expectedHash)
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return 0, err
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if err := os.Rename(tmpPath, dstPath); err != nil {
		if _, statErr := os.Stat(dstPath); statErr != nil {
			return 0, err
		}
		_ = os.Remove(tmpPath)
	}
	cleanup = false

	if el, exists := c.items[expectedHash]; exists {
		ent := el.Value.(*lruEntry)
		c.curSize -= ent.size
		ent.size = n
		c.curSize += n
		c.ll.MoveToFront(el)
	} else {
		el := c.ll.PushFront(&lruEntry{hash: expectedHash, size: n})
		c.items[expectedHash] = el
		c.curSize += n
	}
	c.evictLocked()
	return n, nil
}

// Delete removes hashHex from the LRU cache and disk.
func (c *LRUCache) Delete(hashHex string) {
	c.mu.Lock()
	if el, ok := c.items[hashHex]; ok {
		ent := el.Value.(*lruEntry)
		c.curSize -= ent.size
		c.ll.Remove(el)
		delete(c.items, hashHex)
	}
	c.mu.Unlock()
	_ = os.Remove(c.chunkPath(hashHex))
}

func (c *LRUCache) evictLocked() {
	for c.curSize > c.maxBytes && c.ll.Len() > 0 {
		back := c.ll.Back()
		if back == nil {
			break
		}
		ent := back.Value.(*lruEntry)
		c.ll.Remove(back)
		delete(c.items, ent.hash)
		c.curSize -= ent.size
		_ = os.Remove(c.chunkPath(ent.hash))
	}
}
