package auth

import (
	"context"
	"strings"
	"sync"
	"time"
)

const (
	slowdownThreshold   = 5
	slowdownResetWindow = 15 * time.Minute
	slowdownMaxDelay    = 30 * time.Second
)

type failBucket struct {
	failures int
	lastFail time.Time
}

// SlowdownTracker enforces progressive login delays (1s, 2s, 4s, 8s, 16s, capped at 30s)
// after 5 consecutive failures tracked per IP and per account, resetting after 15 minutes
// without failures or upon a successful login.
type SlowdownTracker struct {
	mu    sync.Mutex
	byIP  map[string]*failBucket
	byAcc map[string]*failBucket
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
}

// NewSlowdownTracker creates a SlowdownTracker using the real clock and timer.
func NewSlowdownTracker() *SlowdownTracker {
	return NewSlowdownTrackerWithClock(time.Now, defaultSleep)
}

// NewSlowdownTrackerWithClock creates a SlowdownTracker with injectable clock and sleep functions for testing.
func NewSlowdownTrackerWithClock(nowFn func() time.Time, sleepFn func(ctx context.Context, d time.Duration) error) *SlowdownTracker {
	if nowFn == nil {
		nowFn = time.Now
	}
	if sleepFn == nil {
		sleepFn = defaultSleep
	}
	return &SlowdownTracker{
		byIP:  make(map[string]*failBucket),
		byAcc: make(map[string]*failBucket),
		now:   nowFn,
		sleep: sleepFn,
	}
}

func defaultSleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// CurrentDelay returns the delay required before processing a login attempt for (ip, username).
func (t *SlowdownTracker) CurrentDelay(ip, username string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.now()
	dIP := t.delayForLocked(t.byIP, strings.TrimSpace(ip), now)
	dAcc := t.delayForLocked(t.byAcc, strings.ToLower(strings.TrimSpace(username)), now)
	if dIP > dAcc {
		return dIP
	}
	return dAcc
}

// Wait blocks for the progressive delay applicable to (ip, username).
func (t *SlowdownTracker) Wait(ctx context.Context, ip, username string) (time.Duration, error) {
	d := t.CurrentDelay(ip, username)
	if d <= 0 {
		return 0, nil
	}
	if err := t.sleep(ctx, d); err != nil {
		return d, err
	}
	return d, nil
}

// RecordFailure increments consecutive failure counters for both ip and username.
func (t *SlowdownTracker) RecordFailure(ip, username string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := t.now()
	t.incLocked(t.byIP, strings.TrimSpace(ip), now)
	t.incLocked(t.byAcc, strings.ToLower(strings.TrimSpace(username)), now)
}

// RecordSuccess clears failure counters for both ip and username.
func (t *SlowdownTracker) RecordSuccess(ip, username string) {
	t.mu.Lock()
	defer t.mu.Unlock()

	delete(t.byIP, strings.TrimSpace(ip))
	delete(t.byAcc, strings.ToLower(strings.TrimSpace(username)))
}

func (t *SlowdownTracker) incLocked(m map[string]*failBucket, key string, now time.Time) {
	if key == "" {
		return
	}
	b, ok := m[key]
	if !ok || now.Sub(b.lastFail) >= slowdownResetWindow {
		m[key] = &failBucket{failures: 1, lastFail: now}
		return
	}
	b.failures++
	b.lastFail = now
}

func (t *SlowdownTracker) delayForLocked(m map[string]*failBucket, key string, now time.Time) time.Duration {
	if key == "" {
		return 0
	}
	b, ok := m[key]
	if !ok {
		return 0
	}
	if now.Sub(b.lastFail) >= slowdownResetWindow {
		delete(m, key)
		return 0
	}
	return delayForFailureCount(b.failures)
}

func delayForFailureCount(failures int) time.Duration {
	if failures < slowdownThreshold {
		return 0
	}
	shift := failures - slowdownThreshold
	if shift >= 5 {
		return slowdownMaxDelay
	}
	d := time.Second << shift
	if d > slowdownMaxDelay {
		return slowdownMaxDelay
	}
	return d
}
