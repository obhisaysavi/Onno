package auth

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/store"
)

func newTestService(t *testing.T, clock func() time.Time, sleep func(context.Context, time.Duration) error) (*store.Store, *Service) {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := NewService(st, Options{
		MaxConcurrentHashes: 2,
		Clock:               clock,
		Sleep:               sleep,
	})
	return st, svc
}

func TestPasswordArgon2idAndSemaphore(t *testing.T) {
	ctx := context.Background()
	h := NewPasswordHasher(2)

	if _, err := h.Hash(ctx, "short11char"); !errors.Is(err, ErrPasswordTooShort) {
		t.Fatalf("expected ErrPasswordTooShort, got %v", err)
	}

	encoded, err := h.Hash(ctx, "correct-horse-battery-staple")
	if err != nil {
		t.Fatalf("Hash failed: %v", err)
	}
	if !strings.HasPrefix(encoded, "$argon2id$v=19$m=65536,t=3,p=4$") {
		t.Fatalf("unexpected argon2id header: %s", encoded)
	}

	ok, err := h.Verify(ctx, "correct-horse-battery-staple", encoded)
	if err != nil || !ok {
		t.Fatalf("expected Verify=true, got ok=%v err=%v", ok, err)
	}
	ok, err = h.Verify(ctx, "wrong-password-1234", encoded)
	if err != nil || ok {
		t.Fatalf("expected Verify=false, got ok=%v err=%v", ok, err)
	}

	// Verify semaphore enforces concurrency cap of 1 when configured to 1.
	h1 := NewPasswordHasher(1)
	var inFlight int32
	var maxObserved int32
	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h1.acquire(ctx); err != nil {
				return
			}
			cur := atomic.AddInt32(&inFlight, 1)
			for {
				prev := atomic.LoadInt32(&maxObserved)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxObserved, prev, cur) {
					break
				}
			}
			time.Sleep(15 * time.Millisecond)
			atomic.AddInt32(&inFlight, -1)
			h1.release()
		}()
	}
	wg.Wait()
	if maxObserved != 1 {
		t.Fatalf("expected max concurrency 1, got %d", maxObserved)
	}
}

func TestProgressiveSlowdownScheduleAndReset(t *testing.T) {
	now := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	var slept []time.Duration
	tracker := NewSlowdownTrackerWithClock(
		func() time.Time { return now },
		func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
	)

	// Failures 1..4 -> 0 delay
	for i := 0; i < 4; i++ {
		tracker.RecordFailure("10.0.0.1", "alice")
		if d := tracker.CurrentDelay("10.0.0.1", "alice"); d != 0 {
			t.Fatalf("after %d failures expected 0 delay, got %v", i+1, d)
		}
	}

	expected := []time.Duration{
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		8 * time.Second,
		16 * time.Second,
		30 * time.Second,
		30 * time.Second,
	}
	for i, want := range expected {
		tracker.RecordFailure("10.0.0.1", "alice")
		got, err := tracker.Wait(context.Background(), "10.0.0.1", "alice")
		if err != nil {
			t.Fatalf("Wait err: %v", err)
		}
		if got != want {
			t.Fatalf("step %d: expected delay %v, got %v", i, want, got)
		}
	}
	if len(slept) != len(expected) {
		t.Fatalf("expected %d sleep calls, got %d", len(expected), len(slept))
	}

	// Success resets counters immediately.
	tracker.RecordSuccess("10.0.0.1", "alice")
	if d := tracker.CurrentDelay("10.0.0.1", "alice"); d != 0 {
		t.Fatalf("expected 0 delay after success, got %v", d)
	}

	// 15-minute idle window resets counters.
	for i := 0; i < 6; i++ {
		tracker.RecordFailure("10.0.0.2", "bob")
	}
	if d := tracker.CurrentDelay("10.0.0.2", "bob"); d != 2*time.Second {
		t.Fatalf("expected 2s delay, got %v", d)
	}
	now = now.Add(15 * time.Minute)
	if d := tracker.CurrentDelay("10.0.0.2", "bob"); d != 0 {
		t.Fatalf("expected 0 delay after 15m reset, got %v", d)
	}
}

func TestSetupInviteConnectCodeAndPrivilegeCeiling(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	noSleep := func(context.Context, time.Duration) error { return nil }

	_, svc := newTestService(t, clock, noSleep)

	code, needed, err := svc.InitSetupCode(ctx)
	if err != nil || !needed || code == "" {
		t.Fatalf("InitSetupCode failed: needed=%v err=%v", needed, err)
	}

	// Wrong setup code must be rejected.
	if _, _, err := svc.SetupAdmin(ctx, "wrong-code", "admin", "super-secret-password", "127.0.0.1"); !errors.Is(err, ErrInvalidSetupCode) {
		t.Fatalf("expected ErrInvalidSetupCode, got %v", err)
	}

	// Valid setup creates admin and session.
	adminUser, adminSess, err := svc.SetupAdmin(ctx, code, "admin", "super-secret-password", "127.0.0.1")
	if err != nil {
		t.Fatalf("SetupAdmin failed: %v", err)
	}
	adminPrincipal, err := svc.AuthenticateSession(ctx, adminSess.RawToken)
	if err != nil || adminPrincipal.User.ID != adminUser.ID {
		t.Fatalf("AuthenticateSession failed: %v", err)
	}

	// Second setup attempt must fail.
	if _, _, err := svc.SetupAdmin(ctx, code, "admin2", "super-secret-password", "127.0.0.1"); !errors.Is(err, ErrSetupNotNeeded) {
		t.Fatalf("expected ErrSetupNotNeeded, got %v", err)
	}

	// Password change invalidates other sessions while keeping current session valid.
	_, adminSess2, err := svc.Login(ctx, "admin", "super-secret-password", "127.0.0.1")
	if err != nil {
		t.Fatalf("second Login failed: %v", err)
	}
	if err := svc.ChangePassword(ctx, adminPrincipal, "super-secret-password", "brand-new-password-123", "127.0.0.1"); err != nil {
		t.Fatalf("ChangePassword failed: %v", err)
	}
	if _, err := svc.AuthenticateSession(ctx, adminSess.RawToken); err != nil {
		t.Fatalf("current session should remain valid: %v", err)
	}
	if _, err := svc.AuthenticateSession(ctx, adminSess2.RawToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("other session must be invalidated immediately, got %v", err)
	}

	// 7-day single-use invite.
	_, inviteTok, err := svc.CreateInvite(ctx, adminPrincipal, "alice", []store.FolderGrant{
		{PathPrefix: "/projects", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite failed: %v", err)
	}
	aliceUser, aliceSess, err := svc.AcceptInvite(ctx, inviteTok, "alice", "alice-password-1234", "127.0.0.1")
	if err != nil {
		t.Fatalf("AcceptInvite failed: %v", err)
	}
	// Second use of same invite must fail.
	if _, _, err := svc.AcceptInvite(ctx, inviteTok, "alice2", "alice-password-1234", "127.0.0.1"); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("expected ErrInviteInvalid on reuse, got %v", err)
	}

	// Expired invite after 7 days must fail (and 7-day sessions created earlier also expire).
	_, expiredInvTok, err := svc.CreateInvite(ctx, adminPrincipal, "bob", []store.FolderGrant{{PathPrefix: "/docs", Mode: store.ModeRead}}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite 2 failed: %v", err)
	}
	now = now.Add(7*24*time.Hour + time.Minute)
	if _, _, err := svc.AcceptInvite(ctx, expiredInvTok, "bob", "bob-password-12345", "127.0.0.1"); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("expected ErrInviteInvalid after 7d, got %v", err)
	}
	if _, err := svc.AuthenticateSession(ctx, aliceSess.RawToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected 7-day session expired after advancing clock 7d+1m, got %v", err)
	}

	// Re-login Alice to test privilege ceiling with a fresh session.
	_, aliceSess2, err := svc.Login(ctx, "alice", "alice-password-1234", "127.0.0.1")
	if err != nil {
		t.Fatalf("Login alice: %v", err)
	}
	alicePrincipal, err := svc.AuthenticateSession(ctx, aliceSess2.RawToken)
	if err != nil {
		t.Fatalf("AuthenticateSession alice: %v", err)
	}
	ttl := time.Hour
	aliceTok, rawAliceTok, err := svc.CreateToken(ctx, alicePrincipal, CreateTokenRequest{
		Label:     "ci-agent",
		TokenType: store.TokenTypeAgent,
		Grants: []store.FolderGrant{
			{PathPrefix: "/projects", Mode: store.ModeWrite},
			{PathPrefix: "/secret", Mode: store.ModeWrite},
		},
		TTL: &ttl,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if !strings.HasPrefix(rawAliceTok, "onno_") {
		t.Fatalf("expected onno_ prefix on bearer token")
	}
	tokPrincipal, err := svc.AuthenticateBearer(ctx, rawAliceTok)
	if err != nil {
		t.Fatalf("AuthenticateBearer: %v", err)
	}

	if err := svc.AuthorizePath(ctx, tokPrincipal, "/projects/spec.md", store.ModeWrite, "127.0.0.1"); err != nil {
		t.Fatalf("expected /projects write allowed, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokPrincipal, "/secret/plan.md", store.ModeRead, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected /secret blocked by user privilege ceiling, got %v", err)
	}
	// Path traversal must be rejected.
	if err := svc.AuthorizePath(ctx, tokPrincipal, "/projects/../secret/plan.md", store.ModeRead, "127.0.0.1"); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("expected ErrInvalidPath for traversal, got %v", err)
	}

	// Downgrading Alice's grant to read immediately blocks token write!
	if err := svc.SetUserGrants(ctx, adminPrincipal, aliceUser.ID, []store.FolderGrant{
		{PathPrefix: "/projects", Mode: store.ModeRead},
	}, "127.0.0.1"); err != nil {
		t.Fatalf("SetUserGrants: %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokPrincipal, "/projects/spec.md", store.ModeWrite, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected write immediately blocked after user grant downgrade, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokPrincipal, "/projects/spec.md", store.ModeRead, "127.0.0.1"); err != nil {
		t.Fatalf("expected read still allowed, got %v", err)
	}

	// Disabling Alice immediately blocks her token!
	if err := svc.DisableUser(ctx, adminPrincipal, aliceUser.ID, true, "127.0.0.1"); err != nil {
		t.Fatalf("DisableUser: %v", err)
	}
	if _, err := svc.AuthenticateBearer(ctx, rawAliceTok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected disabled user token rejected, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokPrincipal, "/projects/spec.md", store.ModeRead, "127.0.0.1"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected AuthorizePath to reject disabled user immediately, got %v", err)
	}

	// Re-enable Alice, verify token TTL expiry after 1 hour.
	if err := svc.DisableUser(ctx, adminPrincipal, aliceUser.ID, false, "127.0.0.1"); err != nil {
		t.Fatalf("re-enable user: %v", err)
	}
	now = now.Add(time.Hour + time.Second)
	if _, err := svc.AuthenticateBearer(ctx, rawAliceTok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected expired token rejected, got %v", err)
	}
	_ = aliceTok

	// 10-minute single-use connect code.
	_, rawCC, err := svc.CreateConnectCode(ctx, adminPrincipal, "my-laptop", nil, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateConnectCode: %v", err)
	}
	devTok, rawDevTok, err := svc.ExchangeConnectCode(ctx, rawCC, "127.0.0.1")
	if err != nil || devTok.TokenType != store.TokenTypeDevice || !strings.HasPrefix(rawDevTok, "onno_") {
		t.Fatalf("ExchangeConnectCode failed: tok=%+v err=%v", devTok, err)
	}
	// Second exchange must fail.
	if _, _, err := svc.ExchangeConnectCode(ctx, rawCC, "127.0.0.1"); !errors.Is(err, ErrConnectInvalid) {
		t.Fatalf("expected ErrConnectInvalid on reuse, got %v", err)
	}

	// Expired connect code after 10m must fail.
	_, rawCCExp, err := svc.CreateConnectCode(ctx, adminPrincipal, "old-laptop", nil, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateConnectCode 2: %v", err)
	}
	now = now.Add(10*time.Minute + time.Second)
	if _, _, err := svc.ExchangeConnectCode(ctx, rawCCExp, "127.0.0.1"); !errors.Is(err, ErrConnectInvalid) {
		t.Fatalf("expected ErrConnectInvalid after 10m, got %v", err)
	}
}
