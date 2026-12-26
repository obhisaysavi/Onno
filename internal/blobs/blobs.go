package blobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"strings"
)

// MaxChunkSize is the fixed 4 MiB chunk size (4,194,304 bytes).
const MaxChunkSize = 4 * 1024 * 1024

// Sentinel blob store errors.
var (
	ErrNotFound            = errors.New("blob not found")
	ErrChecksumMismatch    = errors.New("blob checksum mismatch")
	ErrChunkTooLarge       = errors.New("chunk exceeds maximum size of 4 MiB")
	ErrInvalidHash         = errors.New("invalid sha256 hash")
	ErrInsufficientStorage = errors.New("insufficient storage: disk safety reserve reached")
)

// BlobStore is the content-addressed 4 MiB chunk storage interface.
type BlobStore interface {
	PutChunk(ctx context.Context, expectedHash string, r io.Reader, expectedSize int64) (int64, error)
	GetChunk(ctx context.Context, hashHex string) (io.ReadCloser, int64, error)
	HasChunk(ctx context.Context, hashHex string) (bool, error)
	DeleteChunk(ctx context.Context, hashHex string) error
	CheckSpace(ctx context.Context, neededBytes int64) error
}

// ValidateHash verifies that h is a valid 64-character lowercase hexadecimal SHA-256 digest.
func ValidateHash(h string) error {
	if len(h) != 64 {
		return fmt.Errorf("%w: expected 64 hex chars", ErrInvalidHash)
	}
	for i := 0; i < len(h); i++ {
		c := h[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return fmt.Errorf("%w: must be lowercase hex", ErrInvalidHash)
		}
	}
	return nil
}

// NormalizeHash trims and lowercases a SHA-256 hex string and validates it.
func NormalizeHash(h string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(h))
	if err := ValidateHash(norm); err != nil {
		return "", err
	}
	return norm, nil
}

// verifyingReadCloser streams bytes from rc while computing SHA-256 and verifying the digest at EOF.
type verifyingReadCloser struct {
	rc       io.ReadCloser
	hasher   hash.Hash
	expected string
	verified bool
}

func newVerifyingReadCloser(rc io.ReadCloser, expectedHash string) *verifyingReadCloser {
	return &verifyingReadCloser{
		rc:       rc,
		hasher:   sha256.New(),
		expected: expectedHash,
	}
}

func (v *verifyingReadCloser) Read(p []byte) (int, error) {
	n, err := v.rc.Read(p)
	if n > 0 {
		_, _ = v.hasher.Write(p[:n])
	}
	if errors.Is(err, io.EOF) {
		if !v.verified {
			v.verified = true
			got := hex.EncodeToString(v.hasher.Sum(nil))
			if got != v.expected {
				return n, fmt.Errorf("%w: expected %s, got %s", ErrChecksumMismatch, v.expected, got)
			}
		}
		return n, io.EOF
	}
	return n, err
}

func (v *verifyingReadCloser) Close() error {
	return v.rc.Close()
}
