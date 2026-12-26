package blobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func sha256Of(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func TestDiskReservePolicyClamping(t *testing.T) {
	policy := DefaultReservePolicy()

	// Small 10 GiB disk -> 5% is 512 MiB, clamped up to 1 GiB min.
	if got := ComputeReserve(10<<30, policy); got != 1<<30 {
		t.Fatalf("10 GiB reserve = %d, want %d", got, uint64(1<<30))
	}
	// Medium 100 GiB disk -> 5% is 5 GiB.
	if got := ComputeReserve(100<<30, policy); got != 5<<30 {
		t.Fatalf("100 GiB reserve = %d, want %d", got, uint64(5<<30))
	}
	// Large 1 TiB disk -> 5% is ~51.2 GiB, clamped down to 10 GiB max.
	if got := ComputeReserve(1024<<30, policy); got != 10<<30 {
		t.Fatalf("1 TiB reserve = %d, want %d", got, uint64(10<<30))
	}
}

func TestLocalStorePutGetCorruptionAndReserve(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	freeBytes := uint64(50 << 30)
	ls, err := NewLocalStore(dir, LocalOptions{
		DiskSpaceFn: func(string) (DiskStats, error) {
			return DiskStats{TotalBytes: 100 << 30, FreeBytes: freeBytes}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	payload := bytes.Repeat([]byte("hello-onno-blob-"), 1024)
	hash := sha256Of(payload)

	// Put succeeds with matching hash.
	n, err := ls.PutChunk(ctx, hash, bytes.NewReader(payload), int64(len(payload)))
	if err != nil {
		t.Fatalf("PutChunk: %v", err)
	}
	if n != int64(len(payload)) {
		t.Fatalf("PutChunk wrote %d, want %d", n, len(payload))
	}

	// HasChunk returns true.
	ok, err := ls.HasChunk(ctx, hash)
	if err != nil || !ok {
		t.Fatalf("HasChunk = (%v, %v), want (true, nil)", ok, err)
	}

	// GetChunk reads back identical bytes.
	rc, size, err := ls.GetChunk(ctx, hash)
	if err != nil {
		t.Fatalf("GetChunk: %v", err)
	}
	if size != int64(len(payload)) {
		t.Fatalf("GetChunk size = %d, want %d", size, len(payload))
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("payload mismatch")
	}

	// Put rejects mismatched hash.
	wrongHash := sha256Of([]byte("different"))
	if _, err := ls.PutChunk(ctx, wrongHash, bytes.NewReader(payload), int64(len(payload))); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch, got %v", err)
	}

	// Put rejects > 4 MiB chunk.
	tooLarge := bytes.Repeat([]byte("A"), MaxChunkSize+1)
	if _, err := ls.PutChunk(ctx, sha256Of(tooLarge), bytes.NewReader(tooLarge), int64(len(tooLarge))); !errors.Is(err, ErrChunkTooLarge) {
		t.Fatalf("expected ErrChunkTooLarge, got %v", err)
	}

	// Corrupt blob on disk -> GetChunk detects corruption on read!
	p := ls.ChunkPath(hash)
	corrupted := append([]byte(nil), payload...)
	corrupted[0] ^= 0xFF
	if err := os.WriteFile(p, corrupted, 0o600); err != nil {
		t.Fatalf("corrupt file: %v", err)
	}
	rc2, _, err := ls.GetChunk(ctx, hash)
	if err != nil {
		t.Fatalf("GetChunk open corrupted: %v", err)
	}
	_, readErr := io.ReadAll(rc2)
	_ = rc2.Close()
	if !errors.Is(readErr, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch reading corrupted blob, got %v", readErr)
	}

	// Disk safety reserve guard triggers ErrInsufficientStorage (5% of 100 GiB = 5 GiB).
	freeBytes = 4 << 30
	if err := ls.CheckSpace(ctx, 1024); !errors.Is(err, ErrInsufficientStorage) {
		t.Fatalf("expected ErrInsufficientStorage, got %v", err)
	}
	if _, err := ls.PutChunk(ctx, sha256Of([]byte("new")), bytes.NewReader([]byte("new")), 3); !errors.Is(err, ErrInsufficientStorage) {
		t.Fatalf("expected PutChunk ErrInsufficientStorage, got %v", err)
	}

	// DeleteChunk removes chunk.
	if err := ls.DeleteChunk(ctx, hash); err != nil {
		t.Fatalf("DeleteChunk: %v", err)
	}
	if ok, _ := ls.HasChunk(ctx, hash); ok {
		t.Fatalf("expected HasChunk=false after delete")
	}
}

type mockS3Server struct {
	mu          sync.Mutex
	objects     map[string][]byte
	getCounts   map[string]int
	lastAuthHdr string
	lastHost    string
	server      *httptest.Server
}

func newMockS3Server(t *testing.T) *mockS3Server {
	t.Helper()
	m := &mockS3Server{
		objects:   make(map[string][]byte),
		getCounts: make(map[string]int),
	}
	m.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHdr := r.Header.Get("Authorization")
		if !strings.HasPrefix(authHdr, "AWS4-HMAC-SHA256 Credential=") ||
			!strings.Contains(authHdr, "SignedHeaders=host;x-amz-content-sha256;x-amz-date") ||
			!strings.Contains(authHdr, "Signature=") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("X-Amz-Date") == "" || r.Header.Get("X-Amz-Content-Sha256") == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}

		m.mu.Lock()
		m.lastAuthHdr = authHdr
		m.lastHost = r.Host
		key := r.URL.Path
		switch r.Method {
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			m.objects[key] = data
			m.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodHead:
			_, ok := m.objects[key]
			m.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			m.getCounts[key]++
			data, ok := m.objects[key]
			m.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(data)
		case http.MethodDelete:
			delete(m.objects, key)
			m.mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			m.mu.Unlock()
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func TestS3StoreProxyLRUEvictionAndCorruptionDetection(t *testing.T) {
	ctx := context.Background()
	mockS3 := newMockS3Server(t)

	cacheDir := t.TempDir()
	// Set LRU cache max to 250 bytes so storing three 100-byte chunks forces eviction of the oldest.
	s3, err := NewS3Store(S3Config{
		Endpoint:        mockS3.server.URL,
		Region:          "us-east-1",
		Bucket:          "onno-test",
		AccessKeyID:     "AKIAONNO",
		SecretAccessKey: "supersecretkey",
		PathStyle:       true,
		CacheDir:        cacheDir,
		CacheMaxBytes:   250,
		DiskSpaceFn: func(string) (DiskStats, error) {
			return DiskStats{TotalBytes: 100 << 30, FreeBytes: 50 << 30}, nil
		},
		Clock: func() time.Time { return time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}

	c1 := bytes.Repeat([]byte("1"), 100)
	c2 := bytes.Repeat([]byte("2"), 100)
	c3 := bytes.Repeat([]byte("3"), 100)
	h1, h2, h3 := sha256Of(c1), sha256Of(c2), sha256Of(c3)

	if _, err := s3.PutChunk(ctx, h1, bytes.NewReader(c1), 100); err != nil {
		t.Fatalf("put c1: %v", err)
	}
	if _, err := s3.PutChunk(ctx, h2, bytes.NewReader(c2), 100); err != nil {
		t.Fatalf("put c2: %v", err)
	}

	// Reading c1 should hit the local LRU cache (0 S3 GETs).
	rc, _, err := s3.GetChunk(ctx, h1)
	if err != nil {
		t.Fatalf("get c1 cached: %v", err)
	}
	got1, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got1, c1) {
		t.Fatalf("c1 mismatch: err=%v", err)
	}
	key1 := "/onno-test/blobs/" + h1[:2] + "/" + h1
	mockS3.mu.Lock()
	gets1 := mockS3.getCounts[key1]
	mockS3.mu.Unlock()
	if gets1 != 0 {
		t.Fatalf("expected 0 S3 GETs for cached c1, got %d", gets1)
	}

	// Put c3 (100 bytes): cache cap is 250 bytes, c1 was touched most recently so c2 is evicted!
	if _, err := s3.PutChunk(ctx, h3, bytes.NewReader(c3), 100); err != nil {
		t.Fatalf("put c3: %v", err)
	}
	if cur := s3.Cache().CurrentBytes(); cur > 250 {
		t.Fatalf("LRU cache exceeded cap: %d > 250", cur)
	}
	if s3.Cache().EntryCount() != 2 {
		t.Fatalf("expected 2 entries in LRU cache, got %d", s3.Cache().EntryCount())
	}

	// Reading c2 now misses LRU cache and fetches from S3 (1 S3 GET).
	rc2, _, err := s3.GetChunk(ctx, h2)
	if err != nil {
		t.Fatalf("get c2 after eviction: %v", err)
	}
	got2, err := io.ReadAll(rc2)
	_ = rc2.Close()
	if err != nil || !bytes.Equal(got2, c2) {
		t.Fatalf("c2 mismatch: err=%v", err)
	}
	key2 := "/onno-test/blobs/" + h2[:2] + "/" + h2
	mockS3.mu.Lock()
	gets2 := mockS3.getCounts[key2]
	mockS3.mu.Unlock()
	if gets2 != 1 {
		t.Fatalf("expected 1 S3 GET for evicted c2, got %d", gets2)
	}

	// Corrupt c3 directly in S3 and evict from local cache -> GetChunk MUST fail with ErrChecksumMismatch!
	s3.Cache().Delete(h3)
	key3 := "/onno-test/blobs/" + h3[:2] + "/" + h3
	mockS3.mu.Lock()
	mockS3.objects[key3] = bytes.Repeat([]byte("X"), 100)
	mockS3.mu.Unlock()

	if _, _, err := s3.GetChunk(ctx, h3); !errors.Is(err, ErrChecksumMismatch) {
		t.Fatalf("expected ErrChecksumMismatch on corrupted S3 object, got %v", err)
	}

	// DeleteChunk removes from S3 and cache.
	if err := s3.DeleteChunk(ctx, h1); err != nil {
		t.Fatalf("DeleteChunk: %v", err)
	}
	if ok, err := s3.HasChunk(ctx, h1); err != nil || ok {
		t.Fatalf("HasChunk after delete = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestS3VirtualHostURLConstruction(t *testing.T) {
	s3, err := NewS3Store(S3Config{
		Endpoint:        "https://s3.example.com",
		Bucket:          "my-bucket",
		AccessKeyID:     "k",
		SecretAccessKey: "s",
		PathStyle:       false,
	})
	if err != nil {
		t.Fatalf("NewS3Store: %v", err)
	}
	h := sha256Of([]byte("x"))
	got := s3.objectURL(h)
	want := "https://my-bucket.s3.example.com/blobs/" + h[:2] + "/" + h
	if got != want {
		t.Fatalf("virtual-host URL = %q, want %q", got, want)
	}
}
