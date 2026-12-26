package blobs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"
)

// S3Config configures the S3-compatible proxy BlobStore backend.
type S3Config struct {
	Endpoint        string
	Region          string
	Bucket          string
	AccessKeyID     string
	SecretAccessKey string
	PathStyle       bool // true = endpoint/bucket/key; false = scheme://bucket.host/key
	Prefix          string
	CacheDir        string
	CacheMaxBytes   int64
	ReservePolicy   ReservePolicy
	DiskSpaceFn     DiskSpaceFunc
	HTTPClient      *http.Client
	Clock           func() time.Time
}

// S3Store implements BlobStore by proxying chunk operations to an S3-compatible server
// with AWS SigV4 signing, per-chunk SHA-256 verification, and a bounded local LRU disk cache.
type S3Store struct {
	cfg        S3Config
	baseURL    *url.URL
	client     *http.Client
	cache      *LRUCache
	policy     ReservePolicy
	diskSpace  DiskSpaceFunc
	now        func() time.Time
	keyPrefix  string
}

// NewS3Store creates a new S3-backed BlobStore with optional local LRU cache.
func NewS3Store(cfg S3Config) (*S3Store, error) {
	if strings.TrimSpace(cfg.Endpoint) == "" {
		return nil, fmt.Errorf("blobs: s3 endpoint is required")
	}
	if strings.TrimSpace(cfg.Bucket) == "" {
		return nil, fmt.Errorf("blobs: s3 bucket is required")
	}
	u, err := url.Parse(strings.TrimSpace(cfg.Endpoint))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("blobs: invalid s3 endpoint %q", cfg.Endpoint)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 60 * time.Second}
	}
	nowFn := cfg.Clock
	if nowFn == nil {
		nowFn = time.Now
	}
	policy := cfg.ReservePolicy
	if policy.Percent == 0 && policy.MinBytes == 0 && policy.MaxBytes == 0 {
		policy = DefaultReservePolicy()
	}

	var cache *LRUCache
	if cfg.CacheDir != "" {
		cache, err = NewLRUCache(cfg.CacheDir, cfg.CacheMaxBytes)
		if err != nil {
			return nil, err
		}
	}

	prefix := strings.Trim(cfg.Prefix, "/")
	if prefix == "" {
		prefix = "blobs"
	}

	return &S3Store{
		cfg:       cfg,
		baseURL:   u,
		client:    client,
		cache:     cache,
		policy:    policy,
		diskSpace: cfg.DiskSpaceFn,
		now:       nowFn,
		keyPrefix: prefix,
	}, nil
}

// Cache returns the underlying local LRU disk cache (may be nil if disabled).
func (s *S3Store) Cache() *LRUCache { return s.cache }

func (s *S3Store) objectURL(hashHex string) string {
	key := path.Join(s.keyPrefix, hashHex[:2], hashHex)
	u := *s.baseURL
	if s.cfg.PathStyle {
		u.Path = "/" + path.Join(strings.TrimPrefix(u.Path, "/"), s.cfg.Bucket, key)
	} else {
		u.Host = s.cfg.Bucket + "." + u.Host
		u.Path = "/" + path.Join(strings.TrimPrefix(u.Path, "/"), key)
	}
	return u.String()
}

// CheckSpace verifies local disk headroom on the cache directory (if configured).
func (s *S3Store) CheckSpace(_ context.Context, neededBytes int64) error {
	if s.cfg.CacheDir == "" {
		return nil
	}
	return CheckDiskReserve(s.cfg.CacheDir, neededBytes, s.policy, s.diskSpace)
}

// HasChunk checks the local LRU cache first, then issues an S3 HeadObject request.
func (s *S3Store) HasChunk(ctx context.Context, hashHex string) (bool, error) {
	norm, err := NormalizeHash(hashHex)
	if err != nil {
		return false, err
	}
	if s.cache != nil {
		if rc, _, ok := s.cache.Get(norm); ok {
			_ = rc.Close()
			return true, nil
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodHead, s.objectURL(norm), nil)
	if err != nil {
		return false, err
	}
	signAWSV4(req, s.cfg.AccessKeyID, s.cfg.SecretAccessKey, s.cfg.Region, emptyPayloadSHA256, s.now())

	resp, err := s.client.Do(req)
	if err != nil {
		return false, fmt.Errorf("blobs: s3 head %s: %w", norm, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusOK {
		return true, nil
	}
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return false, fmt.Errorf("blobs: s3 head %s: unexpected status %d", norm, resp.StatusCode)
}

// PutChunk verifies the chunk SHA-256 (<= 4 MiB), uploads it to S3 with SigV4, and populates the local LRU cache.
func (s *S3Store) PutChunk(ctx context.Context, expectedHash string, r io.Reader, expectedSize int64) (int64, error) {
	norm, err := NormalizeHash(expectedHash)
	if err != nil {
		return 0, err
	}
	if expectedSize > MaxChunkSize {
		return 0, ErrChunkTooLarge
	}

	// Spool single chunk (<= 4 MiB) to a temp file to verify SHA-256 and support S3 Content-Length without buffering in RAM.
	tmpDir := ""
	if s.cache != nil {
		tmpDir = s.cache.tmpDir
	}
	tmpFile, err := os.CreateTemp(tmpDir, "s3put-*")
	if err != nil {
		return 0, fmt.Errorf("blobs: s3 create temp: %w", err)
	}
	tmpPath := tmpFile.Name()
	defer func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}()

	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmpFile, h), io.LimitReader(r, MaxChunkSize+1))
	if err != nil {
		return 0, fmt.Errorf("blobs: s3 read chunk: %w", err)
	}
	if n > MaxChunkSize {
		return 0, ErrChunkTooLarge
	}
	if expectedSize >= 0 && n != expectedSize {
		return 0, fmt.Errorf("%w: expected %d bytes, got %d", ErrChecksumMismatch, expectedSize, n)
	}
	gotHash := hex.EncodeToString(h.Sum(nil))
	if gotHash != norm {
		return 0, fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, norm, gotHash)
	}

	if _, err := tmpFile.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, s.objectURL(norm), io.NopCloser(tmpFile))
	if err != nil {
		return 0, err
	}
	req.ContentLength = n
	req.Header.Set("Content-Type", "application/octet-stream")
	signAWSV4(req, s.cfg.AccessKeyID, s.cfg.SecretAccessKey, s.cfg.Region, norm, s.now())

	resp, err := s.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("blobs: s3 put %s: %w", norm, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, fmt.Errorf("blobs: s3 put %s: status %d", norm, resp.StatusCode)
	}

	// Warm local LRU cache if configured and disk reserve allows.
	if s.cache != nil && s.CheckSpace(ctx, n) == nil {
		if _, err := tmpFile.Seek(0, io.SeekStart); err == nil {
			_, _ = s.cache.PutFromReader(norm, tmpFile)
		}
	}
	return n, nil
}

// GetChunk serves a chunk from the local LRU cache on hit, or fetches it from S3 on miss,
// verifying SHA-256 on every read to detect silent S3 corruption.
func (s *S3Store) GetChunk(ctx context.Context, hashHex string) (io.ReadCloser, int64, error) {
	norm, err := NormalizeHash(hashHex)
	if err != nil {
		return nil, 0, err
	}
	if s.cache != nil {
		if rc, size, ok := s.cache.Get(norm); ok {
			return rc, size, nil
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.objectURL(norm), nil)
	if err != nil {
		return nil, 0, err
	}
	signAWSV4(req, s.cfg.AccessKeyID, s.cfg.SecretAccessKey, s.cfg.Region, emptyPayloadSHA256, s.now())

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("blobs: s3 get %s: %w", norm, err)
	}
	if resp.StatusCode == http.StatusNotFound {
		_ = resp.Body.Close()
		return nil, 0, ErrNotFound
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("blobs: s3 get %s: status %d", norm, resp.StatusCode)
	}

	if s.cache != nil {
		defer func() { _ = resp.Body.Close() }()
		n, err := s.cache.PutFromReader(norm, resp.Body)
		if err != nil {
			return nil, 0, err
		}
		if rc, size, ok := s.cache.Get(norm); ok {
			return rc, size, nil
		}
		// Chunk exceeded cache maxBytes (rare, e.g. tiny test cache cap); re-fetch and stream with verification.
		return s.streamUnbufferedFromS3(ctx, norm, n)
	}

	// No local cache configured: verify the single <= 4 MiB chunk before returning any bytes
	// so callers (including io.CopyN / http.ServeContent) can never observe corrupted data.
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxChunkSize+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > MaxChunkSize {
		return nil, 0, ErrChunkTooLarge
	}
	sum := sha256.Sum256(data)
	gotHash := hex.EncodeToString(sum[:])
	if gotHash != norm {
		return nil, 0, fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, norm, gotHash)
	}
	return io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
}

func (s *S3Store) streamUnbufferedFromS3(ctx context.Context, norm string, _ int64) (io.ReadCloser, int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.objectURL(norm), nil)
	if err != nil {
		return nil, 0, err
	}
	signAWSV4(req, s.cfg.AccessKeyID, s.cfg.SecretAccessKey, s.cfg.Region, emptyPayloadSHA256, s.now())

	resp, err := s.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, 0, fmt.Errorf("blobs: s3 get %s: status %d", norm, resp.StatusCode)
	}
	// Verify before returning bytes by reading into a bounded 4 MiB buffer only when uncached.
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxChunkSize+1))
	if err != nil {
		return nil, 0, err
	}
	if len(data) > MaxChunkSize {
		return nil, 0, ErrChunkTooLarge
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != norm {
		return nil, 0, ErrChecksumMismatch
	}
	return io.NopCloser(bytes.NewReader(data)), int64(len(data)), nil
}

// DeleteChunk deletes a chunk from both the local LRU cache and S3.
func (s *S3Store) DeleteChunk(ctx context.Context, hashHex string) error {
	norm, err := NormalizeHash(hashHex)
	if err != nil {
		return err
	}
	if s.cache != nil {
		s.cache.Delete(norm)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.objectURL(norm), nil)
	if err != nil {
		return err
	}
	signAWSV4(req, s.cfg.AccessKeyID, s.cfg.SecretAccessKey, s.cfg.Region, emptyPayloadSHA256, s.now())

	resp, err := s.client.Do(req)
	if err != nil {
		return fmt.Errorf("blobs: s3 delete %s: %w", norm, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusNotFound {
		return nil
	}
	return errors.New("blobs: s3 delete failed with status " + resp.Status)
}
