package blobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// LocalOptions configures a local-disk BlobStore.
type LocalOptions struct {
	ReservePolicy ReservePolicy
	DiskSpaceFn   DiskSpaceFunc
}

// LocalStore stores 4 MiB content-addressed chunks on local disk under <root>/blobs/<2-hex>/<sha256>.
type LocalStore struct {
	rootDir   string
	blobsDir  string
	tmpDir    string
	policy    ReservePolicy
	diskSpace DiskSpaceFunc
}

// NewLocalStore initializes a LocalStore under rootDir.
func NewLocalStore(rootDir string, opts LocalOptions) (*LocalStore, error) {
	if rootDir == "" {
		return nil, fmt.Errorf("blobs: rootDir is required")
	}
	blobsDir := filepath.Join(rootDir, "blobs")
	tmpDir := filepath.Join(blobsDir, ".tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("blobs: create blobs dir: %w", err)
	}
	policy := opts.ReservePolicy
	if policy.Percent == 0 && policy.MinBytes == 0 && policy.MaxBytes == 0 {
		policy = DefaultReservePolicy()
	}
	return &LocalStore{
		rootDir:   rootDir,
		blobsDir:  blobsDir,
		tmpDir:    tmpDir,
		policy:    policy,
		diskSpace: opts.DiskSpaceFn,
	}, nil
}

// SetReservePolicy updates the disk reserve policy (e.g. after admin settings change).
func (l *LocalStore) SetReservePolicy(p ReservePolicy) {
	l.policy = p
}

// ChunkPath returns the on-disk path for a validated SHA-256 chunk hash.
func (l *LocalStore) ChunkPath(hashHex string) string {
	return filepath.Join(l.blobsDir, hashHex[:2], hashHex)
}

// CheckSpace verifies available disk space against the safety reserve.
func (l *LocalStore) CheckSpace(_ context.Context, neededBytes int64) error {
	return CheckDiskReserve(l.blobsDir, neededBytes, l.policy, l.diskSpace)
}

// HasChunk reports whether a chunk exists on disk.
func (l *LocalStore) HasChunk(_ context.Context, hashHex string) (bool, error) {
	norm, err := NormalizeHash(hashHex)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(l.ChunkPath(norm))
	if err == nil {
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, err
}

// PutChunk streams a chunk (<= 4 MiB) to a temp file, verifies SHA-256, and atomically moves it into place.
func (l *LocalStore) PutChunk(ctx context.Context, expectedHash string, r io.Reader, expectedSize int64) (int64, error) {
	norm, err := NormalizeHash(expectedHash)
	if err != nil {
		return 0, err
	}
	if expectedSize > MaxChunkSize {
		return 0, ErrChunkTooLarge
	}

	needed := expectedSize
	if needed <= 0 {
		needed = MaxChunkSize
	}
	if err := l.CheckSpace(ctx, needed); err != nil {
		return 0, err
	}

	tmpFile, err := os.CreateTemp(l.tmpDir, "chunk-*")
	if err != nil {
		return 0, fmt.Errorf("blobs: create temp file: %w", err)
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
	limited := io.LimitReader(r, MaxChunkSize+1)
	n, err := io.Copy(io.MultiWriter(tmpFile, h), limited)
	if err != nil {
		return 0, fmt.Errorf("blobs: write temp chunk: %w", err)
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

	if err := tmpFile.Sync(); err != nil {
		return 0, fmt.Errorf("blobs: sync temp chunk: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return 0, fmt.Errorf("blobs: close temp chunk: %w", err)
	}

	dstPath := l.ChunkPath(norm)
	if err := os.MkdirAll(filepath.Dir(dstPath), 0o700); err != nil {
		return 0, fmt.Errorf("blobs: mkdir shard: %w", err)
	}
	if _, statErr := os.Stat(dstPath); statErr == nil {
		// Content-addressed chunk already exists; discard temp file.
		_ = os.Remove(tmpPath)
		cleanup = false
		return n, nil
	}
	if err := os.Rename(tmpPath, dstPath); err != nil {
		// Handle concurrent writer race cleanly.
		if _, statErr := os.Stat(dstPath); statErr == nil {
			_ = os.Remove(tmpPath)
			cleanup = false
			return n, nil
		}
		return 0, fmt.Errorf("blobs: rename chunk: %w", err)
	}
	cleanup = false
	return n, nil
}

// GetChunk opens a chunk for streaming read, verifying its SHA-256 digest before returning any bytes.
func (l *LocalStore) GetChunk(_ context.Context, hashHex string) (io.ReadCloser, int64, error) {
	norm, err := NormalizeHash(hashHex)
	if err != nil {
		return nil, 0, err
	}
	p := l.ChunkPath(norm)
	f, err := os.Open(p) //nolint:gosec // p is validated content-addressed path under blobsDir.
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, ErrNotFound
		}
		return nil, 0, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, 0, err
	}

	// Stream-verify SHA-256 before returning any bytes so callers (including io.CopyN / http.ServeContent)
	// can never observe corrupted data even on exact-length or Range reads.
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	gotHash := hex.EncodeToString(h.Sum(nil))
	if gotHash != norm {
		_ = f.Close()
		return nil, 0, fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, norm, gotHash)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, 0, err
	}
	return newVerifyingReadCloser(f, norm), info.Size(), nil
}

// DeleteChunk removes a chunk from disk (no-op if already absent).
func (l *LocalStore) DeleteChunk(_ context.Context, hashHex string) error {
	norm, err := NormalizeHash(hashHex)
	if err != nil {
		return err
	}
	if err := os.Remove(l.ChunkPath(norm)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
