package auth

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/store"
)

func setupAdversarialAuth(t *testing.T, nowFn func() time.Time) (*store.Store, *Service, *bytes.Buffer, *Principal) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	svc := NewService(st, Options{
		MaxConcurrentHashes: 2,
		Clock:               nowFn,
		Sleep:               func(context.Context, time.Duration) error { return nil },
		Logger:              logger,
	})
	code, needed, err := svc.InitSetupCode(ctx)
	if err != nil || !needed {
		t.Fatalf("InitSetupCode: needed=%v err=%v", needed, err)
	}
	adminUser, sess, err := svc.SetupAdmin(ctx, code, "admin", "AdminSecretPass#2026", "127.0.0.1")
	if err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}
	adminP := &Principal{
		User:      *adminUser,
		IsSession: true,
		SessionID: sess.SessionID,
		CSRFToken: sess.CSRFToken,
	}
	return st, svc, &logBuf, adminP
}

func TestAdversarialAuthorizePathTraversalAndPrefixBypass(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	_, svc, _, adminP := setupAdversarialAuth(t, func() time.Time { return now })
	ctx := context.Background()

	// Create member with write on /jobs/run-42 and read on /readonly and write on /café (NFC).
	_, invToken, err := svc.CreateInvite(ctx, adminP, "bob", []store.FolderGrant{
		{PathPrefix: "/jobs/run-42", Mode: store.ModeWrite},
		{PathPrefix: "/readonly", Mode: store.ModeRead},
		{PathPrefix: "/caf\u00e9", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	bobUser, bobSess, err := svc.AcceptInvite(ctx, invToken, "bob", "BobStrongPass!2026", "127.0.0.1")
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	bobP := &Principal{User: *bobUser, IsSession: true, SessionID: bobSess.SessionID, CSRFToken: bobSess.CSRFToken}

	_, rawTok, err := svc.CreateToken(ctx, bobP, CreateTokenRequest{
		Label:     "scoped-agent",
		TokenType: store.TokenTypeAgent,
		Grants: []store.FolderGrant{
			{PathPrefix: "/jobs/run-42", Mode: store.ModeWrite},
			{PathPrefix: "/readonly", Mode: store.ModeRead},
			{PathPrefix: "/caf\u00e9", Mode: store.ModeWrite},
		},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	tokP, err := svc.AuthenticateBearer(ctx, rawTok)
	if err != nil {
		t.Fatalf("AuthenticateBearer: %v", err)
	}

	// Allowed cases
	if err := svc.AuthorizePath(ctx, tokP, "/jobs/run-42", store.ModeWrite, "127.0.0.1"); err != nil {
		t.Fatalf("expected /jobs/run-42 write allowed, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokP, "/jobs/run-42/output.txt", store.ModeWrite, "127.0.0.1"); err != nil {
		t.Fatalf("expected /jobs/run-42/output.txt write allowed, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokP, "/readonly/file.txt", store.ModeRead, "127.0.0.1"); err != nil {
		t.Fatalf("expected /readonly/file.txt read allowed, got %v", err)
	}

	// Prefix bypass, traversal, backslash, NUL byte, read-only write attempt
	denied := []struct {
		name string
		path string
		mode string
	}{
		{"sibling prefix bypass", "/jobs/run-420", store.ModeRead},
		{"sibling prefix nested", "/jobs/run-420/secret.txt", store.ModeRead},
		{"dot-dot traversal", "/jobs/run-42/../secret", store.ModeRead},
		{"dot-dot to root", "/jobs/run-42/../../etc/passwd", store.ModeRead},
		{"backslash traversal", `/jobs/run-42\..\secret`, store.ModeRead},
		{"nul byte in path", "/jobs/run-42/file\x00.txt", store.ModeRead},
		{"read-only grant attempting write", "/readonly/file.txt", store.ModeWrite},
		{"ungranted root", "/", store.ModeRead},
		{"ungranted sibling", "/secret", store.ModeRead},
		{"empty path", "", store.ModeRead},
	}
	for _, tc := range denied {
		t.Run(tc.name, func(t *testing.T) {
			err := svc.AuthorizePath(ctx, tokP, tc.path, tc.mode, "127.0.0.1")
			if err == nil {
				t.Fatalf("expected denial for %q (%s), got nil", tc.path, tc.mode)
			}
		})
	}

	// Non-NFC path handling (spec/05-security.md §5: all incoming paths must be Unicode NFC-normalized).
	// NFD "/cafe\u0301/menu.txt" MUST normalize to NFC "/caf\u00e9/menu.txt" (not remain non-NFC).
	t.Run("non-NFC path normalization", func(t *testing.T) {
		nfd := "/cafe\u0301/menu.txt"
		normPath, err := NormalizePathPrefix(nfd)
		if err == nil && normPath != "/caf\u00e9/menu.txt" {
			t.Fatalf("NormalizePathPrefix(%q) = %q, want NFC %q (or rejection)", nfd, normPath, "/caf\u00e9/menu.txt")
		}
		// If normalized to NFC, it matches /café; if rejected, err != nil.
		// Either way, a non-NFC path must never pass through unnormalized.
		if err == nil {
			if authErr := svc.AuthorizePath(ctx, tokP, nfd, store.ModeRead, "127.0.0.1"); authErr != nil {
				t.Fatalf("expected NFC-normalized NFD path to match NFC grant /café, got %v", authErr)
			}
		}
	})
}

func TestAdversarialPrivilegeCeilingRevocationAndExpiry(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	_, svc, _, adminP := setupAdversarialAuth(t, func() time.Time { return now })
	ctx := context.Background()

	_, invToken, err := svc.CreateInvite(ctx, adminP, "carol", []store.FolderGrant{
		{PathPrefix: "/work", Mode: store.ModeWrite},
		{PathPrefix: "/shared", Mode: store.ModeRead},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	carol, carolSess, err := svc.AcceptInvite(ctx, invToken, "carol", "CarolSecretPass!2026", "127.0.0.1")
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	carolP := &Principal{User: *carol, IsSession: true, SessionID: carolSess.SessionID, CSRFToken: carolSess.CSRFToken}

	ttl := time.Hour
	tok, rawTok, err := svc.CreateToken(ctx, carolP, CreateTokenRequest{
		Label:     "carol-agent",
		TokenType: store.TokenTypeAgent,
		Grants: []store.FolderGrant{
			{PathPrefix: "/work", Mode: store.ModeWrite},
		},
		TTL: &ttl,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	tokP, err := svc.AuthenticateBearer(ctx, rawTok)
	if err != nil {
		t.Fatalf("AuthenticateBearer: %v", err)
	}

	// Initially allowed.
	if err := svc.AuthorizePath(ctx, tokP, "/work/doc.md", store.ModeWrite, "127.0.0.1"); err != nil {
		t.Fatalf("expected initial write allowed, got %v", err)
	}

	// Downgrade user grant from write to read -> active token immediately blocked for write, still allowed for read.
	if err := svc.SetUserGrants(ctx, adminP, carol.ID, []store.FolderGrant{
		{PathPrefix: "/work", Mode: store.ModeRead},
	}, "127.0.0.1"); err != nil {
		t.Fatalf("SetUserGrants: %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokP, "/work/doc.md", store.ModeWrite, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden after user grant downgraded to read, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokP, "/work/doc.md", store.ModeRead, "127.0.0.1"); err != nil {
		t.Fatalf("expected read still allowed, got %v", err)
	}

	// Remove user grant completely -> active token immediately blocked for read too.
	if err := svc.SetUserGrants(ctx, adminP, carol.ID, nil, "127.0.0.1"); err != nil {
		t.Fatalf("SetUserGrants empty: %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokP, "/work/doc.md", store.ModeRead, "127.0.0.1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden after user grants removed, got %v", err)
	}

	// Restore user grant, then disable user -> AuthenticateBearer and AuthorizePath immediately return ErrUnauthorized.
	if err := svc.SetUserGrants(ctx, adminP, carol.ID, []store.FolderGrant{{PathPrefix: "/work", Mode: store.ModeWrite}}, "127.0.0.1"); err != nil {
		t.Fatalf("restore grants: %v", err)
	}
	if err := svc.DisableUser(ctx, adminP, carol.ID, true, "127.0.0.1"); err != nil {
		t.Fatalf("DisableUser: %v", err)
	}
	if _, err := svc.AuthenticateBearer(ctx, rawTok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for disabled user's bearer token, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokP, "/work/doc.md", store.ModeRead, "127.0.0.1"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on AuthorizePath for disabled user, got %v", err)
	}

	// Re-enable user, test token expiry at +1h.
	if err := svc.DisableUser(ctx, adminP, carol.ID, false, "127.0.0.1"); err != nil {
		t.Fatalf("re-enable user: %v", err)
	}
	now = now.Add(time.Hour)
	if _, err := svc.AuthenticateBearer(ctx, rawTok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized for expired bearer token, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tokP, "/work/doc.md", store.ModeRead, "127.0.0.1"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on AuthorizePath for expired token, got %v", err)
	}

	// Create fresh non-expiring token and revoke it -> immediately blocked.
	now = now.Add(time.Minute)
	tok2, rawTok2, err := svc.CreateToken(ctx, carolP, CreateTokenRequest{
		Label:     "carol-dev",
		TokenType: store.TokenTypeDevice,
		Grants:    []store.FolderGrant{{PathPrefix: "/work", Mode: store.ModeWrite}},
		Never:     true,
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken 2: %v", err)
	}
	tok2P, err := svc.AuthenticateBearer(ctx, rawTok2)
	if err != nil {
		t.Fatalf("AuthenticateBearer 2: %v", err)
	}
	if err := svc.RevokeToken(ctx, carolP, tok2.ID, "127.0.0.1"); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, err := svc.AuthenticateBearer(ctx, rawTok2); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized after RevokeToken, got %v", err)
	}
	if err := svc.AuthorizePath(ctx, tok2P, "/work/doc.md", store.ModeRead, "127.0.0.1"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("expected ErrUnauthorized on AuthorizePath after RevokeToken, got %v", err)
	}
	_ = tok
}

func TestAdversarialConnectCodeAndInviteAbuse(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	_, svc, _, adminP := setupAdversarialAuth(t, func() time.Time { return now })
	ctx := context.Background()

	// 1. Connect code: second use rejected.
	_, rawCode1, err := svc.CreateConnectCode(ctx, adminP, "laptop-1", nil, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateConnectCode 1: %v", err)
	}
	if _, _, err := svc.ExchangeConnectCode(ctx, rawCode1, "127.0.0.1"); err != nil {
		t.Fatalf("first ExchangeConnectCode failed: %v", err)
	}
	if _, _, err := svc.ExchangeConnectCode(ctx, rawCode1, "127.0.0.1"); !errors.Is(err, ErrConnectInvalid) {
		t.Fatalf("expected ErrConnectInvalid on second use, got %v", err)
	}

	// 2. Connect code: expired at exactly 10m rejected.
	_, rawCode2, err := svc.CreateConnectCode(ctx, adminP, "laptop-2", nil, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateConnectCode 2: %v", err)
	}
	now = now.Add(10 * time.Minute)
	if _, _, err := svc.ExchangeConnectCode(ctx, rawCode2, "127.0.0.1"); !errors.Is(err, ErrConnectInvalid) {
		t.Fatalf("expected ErrConnectInvalid at 10m expiry, got %v", err)
	}

	// 3. Invite: second use rejected.
	_, inv1, err := svc.CreateInvite(ctx, adminP, "dave", []store.FolderGrant{{PathPrefix: "/dave", Mode: store.ModeWrite}}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite 1: %v", err)
	}
	if _, _, err := svc.AcceptInvite(ctx, inv1, "dave", "DavePassword!2026", "127.0.0.1"); err != nil {
		t.Fatalf("first AcceptInvite failed: %v", err)
	}
	if _, _, err := svc.AcceptInvite(ctx, inv1, "dave2", "Dave2Password!2026", "127.0.0.1"); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("expected ErrInviteInvalid on second use, got %v", err)
	}

	// 4. Invite: expired at exactly 7d rejected.
	_, inv2, err := svc.CreateInvite(ctx, adminP, "eve", []store.FolderGrant{{PathPrefix: "/eve", Mode: store.ModeRead}}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite 2: %v", err)
	}
	now = now.Add(7 * 24 * time.Hour)
	if _, _, err := svc.AcceptInvite(ctx, inv2, "eve", "EvePassword!!2026", "127.0.0.1"); !errors.Is(err, ErrInviteInvalid) {
		t.Fatalf("expected ErrInviteInvalid at 7d expiry, got %v", err)
	}
}

func TestAdversarialBruteForceSlowdownAndArgon2Semaphore(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	var slept []time.Duration
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	svc := NewService(st, Options{
		MaxConcurrentHashes: 2,
		Clock:               func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			slept = append(slept, d)
			return nil
		},
	})
	ctx := context.Background()
	code, _, err := svc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("InitSetupCode: %v", err)
	}
	if _, _, err := svc.SetupAdmin(ctx, code, "admin", "ValidAdminPass#2026", "127.0.0.1"); err != nil {
		t.Fatalf("SetupAdmin: %v", err)
	}

	// 7 consecutive failed logins -> delays trigger after 5th failure (attempts 6 and 7 sleep 1s, 2s).
	for i := 0; i < 7; i++ {
		if _, _, err := svc.Login(ctx, "admin", "WrongPassword1234", "203.0.113.5"); !errors.Is(err, ErrUnauthorized) {
			t.Fatalf("attempt %d: expected ErrUnauthorized, got %v", i+1, err)
		}
	}
	if len(slept) != 2 || slept[0] != time.Second || slept[1] != 2*time.Second {
		t.Fatalf("expected slowdown sleeps [1s, 2s], got %v", slept)
	}

	// Valid login MUST still succeed (no hard lockout) and reset the slowdown.
	if _, _, err := svc.Login(ctx, "admin", "ValidAdminPass#2026", "203.0.113.5"); err != nil {
		t.Fatalf("expected valid login to succeed without lockout, got %v", err)
	}
	if d := svc.Slowdown().CurrentDelay("203.0.113.5", "admin"); d != 0 {
		t.Fatalf("expected slowdown reset to 0 after valid login, got %v", d)
	}

	// Concurrent login burst respects Argon2id semaphore capacity (2).
	var inFlight int32
	var maxObserved int32
	var wg sync.WaitGroup
	h := svc.Hasher()
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.acquire(ctx); err != nil {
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
			h.release()
		}()
	}
	wg.Wait()
	if maxObserved > 2 {
		t.Fatalf("Argon2id semaphore exceeded cap 2: observed %d", maxObserved)
	}
}

func TestAdversarialScopedTokenCannotEscalateViaTokenOrAdminAPIs(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	_, svc, _, adminP := setupAdversarialAuth(t, func() time.Time { return now })
	ctx := context.Background()

	// Admin creates a read-only agent token scoped strictly to /jobs/run-42.
	_, rawAgentTok, err := svc.CreateToken(ctx, adminP, CreateTokenRequest{
		Label:     "sandbox-agent",
		TokenType: store.TokenTypeAgent,
		Grants:    []store.FolderGrant{{PathPrefix: "/jobs/run-42", Mode: store.ModeRead}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	agentP, err := svc.AuthenticateBearer(ctx, rawAgentTok)
	if err != nil {
		t.Fatalf("AuthenticateBearer: %v", err)
	}

	// A folder-scoped read-only agent token MUST NOT be able to mint a broader "/" write token!
	if _, _, err := svc.CreateToken(ctx, agentP, CreateTokenRequest{
		Label:     "escalated-root-token",
		TokenType: store.TokenTypeAPI,
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1"); err == nil {
		t.Fatalf("PRIVILEGE ESCALATION: read-only /jobs/run-42 agent token minted a full '/' write token")
	}

	// A folder-scoped read-only agent token MUST NOT be able to create a full-access connect code!
	if _, _, err := svc.CreateConnectCode(ctx, agentP, "rogue-device", []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}, "127.0.0.1"); err == nil {
		t.Fatalf("PRIVILEGE ESCALATION: read-only /jobs/run-42 agent token created a full '/' write connect code")
	}

	// A folder-scoped agent token owned by admin MUST NOT be able to perform admin account management.
	if _, _, err := svc.CreateInvite(ctx, agentP, "attacker", []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}, "127.0.0.1"); err == nil {
		t.Fatalf("PRIVILEGE ESCALATION: read-only /jobs/run-42 agent token created an admin invite with '/' write")
	}
	if err := svc.DisableUser(ctx, agentP, adminP.User.ID, true, "127.0.0.1"); err == nil {
		t.Fatalf("PRIVILEGE ESCALATION: read-only /jobs/run-42 agent token disabled admin user")
	}
}

func TestAdversarialZeroSecretLeakageInLogsAndAudit(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	st, svc, logBuf, adminP := setupAdversarialAuth(t, func() time.Time { return now })
	ctx := context.Background()

	secrets := []string{"AdminSecretPass#2026"}

	// Login (success & failure)
	badPass := "WrongSecretPass#9999"
	secrets = append(secrets, badPass)
	_, _, _ = svc.Login(ctx, "admin", badPass, "127.0.0.1")
	_, sess, err := svc.Login(ctx, "admin", "AdminSecretPass#2026", "127.0.0.1")
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	secrets = append(secrets, sess.RawToken, sess.CSRFToken)

	// Change password
	newPass := "NewAdminSecretPass#2026"
	secrets = append(secrets, newPass)
	if err := svc.ChangePassword(ctx, &Principal{User: adminP.User, IsSession: true, SessionID: sess.SessionID}, "AdminSecretPass#2026", newPass, "127.0.0.1"); err != nil {
		t.Fatalf("ChangePassword: %v", err)
	}

	// Invite
	_, invTok, err := svc.CreateInvite(ctx, adminP, "frank", []store.FolderGrant{{PathPrefix: "/frank", Mode: store.ModeWrite}}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateInvite: %v", err)
	}
	secrets = append(secrets, invTok)
	frankPass := "FrankSecretPass#2026"
	secrets = append(secrets, frankPass)
	_, frankSess, err := svc.AcceptInvite(ctx, invTok, "frank", frankPass, "127.0.0.1")
	if err != nil {
		t.Fatalf("AcceptInvite: %v", err)
	}
	secrets = append(secrets, frankSess.RawToken, frankSess.CSRFToken)

	// Token & Connect Code
	_, bearerTok, err := svc.CreateToken(ctx, adminP, CreateTokenRequest{
		Label:     "ci",
		TokenType: store.TokenTypeAPI,
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeRead}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	secrets = append(secrets, bearerTok)

	_, ccRaw, err := svc.CreateConnectCode(ctx, adminP, "macbook", nil, "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateConnectCode: %v", err)
	}
	secrets = append(secrets, ccRaw)
	_, devTok, err := svc.ExchangeConnectCode(ctx, ccRaw, "127.0.0.1")
	if err != nil {
		t.Fatalf("ExchangeConnectCode: %v", err)
	}
	secrets = append(secrets, devTok)

	logs := logBuf.String()
	entries, _, err := st.ListAudit(ctx, 0, 100)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, sec := range secrets {
		if strings.Contains(logs, sec) {
			t.Fatalf("secret leaked in logs: %q", sec)
		}
		for _, e := range entries {
			blob := e.EventType + e.ActorName + e.TargetID + e.DetailsJSON
			if strings.Contains(blob, sec) {
				t.Fatalf("secret leaked in audit_log row %d: %q", e.ID, sec)
			}
		}
	}
}
