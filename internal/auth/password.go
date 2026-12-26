package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Spec-defined Argon2id parameters (spec/05-security.md §2).
const (
	Argon2MemoryKiB     uint32 = 64 * 1024 // 64 MiB
	Argon2Iterations    uint32 = 3
	Argon2Threads       uint8  = 4
	Argon2SaltBytes            = 16
	Argon2KeyBytes             = 32
	MinPasswordLength          = 12
	DefaultMaxHashConns        = 2
)

// ErrPasswordTooShort is returned when a password has fewer than 12 characters.
var ErrPasswordTooShort = errors.New("password must be at least 12 characters")

// ValidatePassword checks that password meets the minimum length policy.
func ValidatePassword(password string) error {
	if utf8.RuneCountInString(password) < MinPasswordLength {
		return ErrPasswordTooShort
	}
	return nil
}

// PasswordHasher performs Argon2id hashing and verification gated by a bounded concurrency semaphore.
type PasswordHasher struct {
	sem chan struct{}
}

// NewPasswordHasher creates a PasswordHasher allowing at most maxConcurrent concurrent Argon2id operations.
func NewPasswordHasher(maxConcurrent int) *PasswordHasher {
	if maxConcurrent <= 0 {
		maxConcurrent = DefaultMaxHashConns
	}
	return &PasswordHasher{
		sem: make(chan struct{}, maxConcurrent),
	}
}

// MaxConcurrent returns the semaphore capacity.
func (h *PasswordHasher) MaxConcurrent() int {
	return cap(h.sem)
}

func (h *PasswordHasher) acquire(ctx context.Context) error {
	select {
	case h.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *PasswordHasher) release() {
	<-h.sem
}

// Hash encodes password using Argon2id (64 MiB, 3 iterations, 4 threads).
func (h *PasswordHasher) Hash(ctx context.Context, password string) (string, error) {
	if err := ValidatePassword(password); err != nil {
		return "", err
	}
	if err := h.acquire(ctx); err != nil {
		return "", err
	}
	defer h.release()

	salt := make([]byte, Argon2SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, Argon2Iterations, Argon2MemoryKiB, Argon2Threads, Argon2KeyBytes)

	encoded := fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version,
		Argon2MemoryKiB,
		Argon2Iterations,
		Argon2Threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key),
	)
	return encoded, nil
}

// Verify checks password against an encoded Argon2id hash in constant time.
func (h *PasswordHasher) Verify(ctx context.Context, password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, errors.New("auth: invalid argon2id hash format")
	}

	var mem uint32
	var iter uint32
	var threads uint8
	for _, kv := range strings.Split(parts[3], ",") {
		pair := strings.SplitN(kv, "=", 2)
		if len(pair) != 2 {
			return false, errors.New("auth: malformed argon2id params")
		}
		v, err := strconv.ParseUint(pair[1], 10, 32)
		if err != nil {
			return false, errors.New("auth: invalid argon2id param")
		}
		switch pair[0] {
		case "m":
			mem = uint32(v)
		case "t":
			iter = uint32(v)
		case "p":
			if v > 255 {
				return false, errors.New("auth: invalid argon2id parallelism")
			}
			threads = uint8(v)
		}
	}
	if mem == 0 || iter == 0 || threads == 0 {
		return false, errors.New("auth: incomplete argon2id params")
	}

	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return false, fmt.Errorf("auth: decode salt: %w", err)
	}
	expectedKey, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil || len(expectedKey) == 0 {
		return false, errors.New("auth: decode key")
	}

	if err := h.acquire(ctx); err != nil {
		return false, err
	}
	defer h.release()

	keyLen := uint32(len(expectedKey)) //nolint:gosec // Argon2id key length is small (32 bytes).
	actualKey := argon2.IDKey([]byte(password), salt, iter, mem, threads, keyLen)
	return subtle.ConstantTimeCompare(actualKey, expectedKey) == 1, nil
}
