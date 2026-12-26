package httpapi

import (
	"sync"
	"time"

	"github.com/onno-drive/onno/internal/store"
)

const rateWindow = time.Minute

type tokenWindow struct {
	windowStart time.Time
	count       int
}

// TokenRateLimiter enforces per-token per-minute read and write limits for agent/api tokens,
// while allowing unlimited requests per minute for device tokens.
type TokenRateLimiter struct {
	mu           sync.Mutex
	readsPerMin  int
	writesPerMin int
	reads        map[string]*tokenWindow
	writes       map[string]*tokenWindow
	now          func() time.Time
}

// NewTokenRateLimiter creates a rate limiter with the given per-minute read and write caps.
func NewTokenRateLimiter(readsPerMin, writesPerMin int, nowFn func() time.Time) *TokenRateLimiter {
	if readsPerMin <= 0 {
		readsPerMin = 600
	}
	if writesPerMin <= 0 {
		writesPerMin = 120
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &TokenRateLimiter{
		readsPerMin:  readsPerMin,
		writesPerMin: writesPerMin,
		reads:        make(map[string]*tokenWindow),
		writes:       make(map[string]*tokenWindow),
		now:          nowFn,
	}
}

// UpdateLimits updates the per-minute read and write limits dynamically.
func (l *TokenRateLimiter) UpdateLimits(readsPerMin, writesPerMin int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if readsPerMin > 0 {
		l.readsPerMin = readsPerMin
	}
	if writesPerMin > 0 {
		l.writesPerMin = writesPerMin
	}
}

// Allow checks whether tokenID (of tokenType) is allowed to perform a read or write request.
// Returns (allowed, retryAfter).
func (l *TokenRateLimiter) Allow(tokenID, tokenType string, isWrite bool) (bool, time.Duration) {
	// Device tokens have no per-minute request cap (spec/05-security.md §3).
	if tokenType == store.TokenTypeDevice {
		return true, 0
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	limit := l.readsPerMin
	buckets := l.reads
	if isWrite {
		limit = l.writesPerMin
		buckets = l.writes
	}

	b, ok := buckets[tokenID]
	if !ok || now.Sub(b.windowStart) >= rateWindow {
		buckets[tokenID] = &tokenWindow{windowStart: now, count: 1}
		return true, 0
	}
	if b.count >= limit {
		retryAfter := rateWindow - now.Sub(b.windowStart)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return false, retryAfter
	}
	b.count++
	return true, 0
}
