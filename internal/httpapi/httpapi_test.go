package httpapi

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/store"
)

func setupTestServer(t *testing.T, cfg ServerConfig) (*store.Store, *auth.Service, *Server, *bytes.Buffer, string) {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	authSvc := auth.NewService(st, auth.Options{
		MaxConcurrentHashes: 2,
		Clock:               cfg.Clock,
		Sleep:               func(context.Context, time.Duration) error { return nil },
		Logger:              logger,
	})
	setupCode, needed, err := authSvc.InitSetupCode(ctx)
	if err != nil || !needed {
		t.Fatalf("InitSetupCode: needed=%v err=%v", needed, err)
	}

	cfg.DataDir = dataDir
	cfg.Logger = logger
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:8080"
	}
	srv, err := NewServer(st, authSvc, cfg)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return st, authSvc, srv, &logBuf, setupCode
}

func doJSON(t *testing.T, h http.Handler, method, path string, body any, headers map[string]string, cookies []*http.Cookie, remoteAddr string) *httptest.ResponseRecorder {
	t.Helper()
	var rBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rBody = bytes.NewReader(raw)
	}
	if strings.HasPrefix(path, "/") {
		path = "http://127.0.0.1" + path
	}
	req := httptest.NewRequest(method, path, rBody)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	if remoteAddr != "" {
		req.RemoteAddr = remoteAddr
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHTTPAuthFlowCSRFAndZeroSecretLeakage(t *testing.T) {
	st, _, srv, logBuf, setupCode := setupTestServer(t, ServerConfig{AllowInsecureHTTP: true})
	h := srv.Handler()

	// 1. Health endpoint
	res := doJSON(t, h, http.MethodGet, "/api/v1/health", nil, nil, nil, "")
	if res.Code != http.StatusOK {
		t.Fatalf("health status = %d", res.Code)
	}

	// 2. Setup rejects wrong code
	adminPass := "MySuperSecretAdminPass!2026"
	res = doJSON(t, h, http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": "bad-code",
		"username":   "admin",
		"password":   adminPass,
	}, nil, nil, "")
	if res.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for bad setup code, got %d", res.Code)
	}

	// 3. Setup succeeds with valid code
	res = doJSON(t, h, http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": setupCode,
		"username":   "admin",
		"password":   adminPass,
	}, nil, nil, "")
	if res.Code != http.StatusCreated {
		t.Fatalf("expected 201 for setup, got %d (%s)", res.Code, res.Body.String())
	}
	adminCookies := res.Result().Cookies()
	if len(adminCookies) == 0 || !adminCookies[0].HttpOnly || adminCookies[0].SameSite != http.SameSiteLaxMode {
		t.Fatalf("unexpected session cookie: %+v", adminCookies)
	}
	rawSessionCookie := adminCookies[0].Value

	var setupResp struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &setupResp)

	// 4. CSRF check: state-changing cookie request without X-Onno-CSRF must return 403
	res = doJSON(t, h, http.MethodPatch, "/api/v1/admin/settings", map[string]any{
		"retention_days": 60,
	}, nil, adminCookies, "")
	if res.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when CSRF header missing, got %d", res.Code)
	}

	// With valid X-Onno-CSRF header -> 200
	csrfHeaders := map[string]string{csrfHeaderName: setupResp.CSRFToken}
	res = doJSON(t, h, http.MethodPatch, "/api/v1/admin/settings", map[string]any{
		"retention_days": 60,
	}, csrfHeaders, adminCookies, "")
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200 for settings patch with CSRF, got %d (%s)", res.Code, res.Body.String())
	}

	// 5. Create invite & accept invite
	res = doJSON(t, h, http.MethodPost, "/api/v1/invites", map[string]any{
		"username_hint": "alice",
		"grants":        []map[string]string{{"path_prefix": "/shared", "mode": "write"}},
	}, csrfHeaders, adminCookies, "")
	if res.Code != http.StatusCreated {
		t.Fatalf("create invite status = %d (%s)", res.Code, res.Body.String())
	}
	var invResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &invResp)

	alicePass := "AliceUltraSecretPassword!99"
	res = doJSON(t, h, http.MethodPost, "/api/v1/invites/accept", map[string]any{
		"token":    invResp.Token,
		"username": "alice",
		"password": alicePass,
	}, nil, nil, "")
	if res.Code != http.StatusCreated {
		t.Fatalf("accept invite status = %d (%s)", res.Code, res.Body.String())
	}

	// 6. Create & exchange connect code
	res = doJSON(t, h, http.MethodPost, "/api/v1/connect-codes", map[string]any{
		"device_name": "workstation-1",
	}, csrfHeaders, adminCookies, "")
	if res.Code != http.StatusCreated {
		t.Fatalf("create connect code status = %d", res.Code)
	}
	var ccResp struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &ccResp)

	res = doJSON(t, h, http.MethodPost, "/api/v1/connect-codes/exchange", map[string]any{
		"code": ccResp.Code,
	}, nil, nil, "")
	if res.Code != http.StatusOK {
		t.Fatalf("exchange connect code status = %d", res.Code)
	}
	var exResp struct {
		BearerToken string `json:"bearer_token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &exResp)

	// 7. Create agent token, use it, revoke it immediately
	res = doJSON(t, h, http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":      "claude-agent",
		"token_type": "agent",
		"grants":     []map[string]string{{"path_prefix": "/shared", "mode": "read"}},
	}, csrfHeaders, adminCookies, "")
	if res.Code != http.StatusCreated {
		t.Fatalf("create token status = %d (%s)", res.Code, res.Body.String())
	}
	var tokResp struct {
		Token       struct{ ID string `json:"id"` } `json:"token"`
		BearerToken string                          `json:"bearer_token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &tokResp)

	res = doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, map[string]string{
		"Authorization": "Bearer " + tokResp.BearerToken,
	}, nil, "")
	if res.Code != http.StatusOK {
		t.Fatalf("list tokens with bearer status = %d", res.Code)
	}

	// Revoke token -> immediate 401
	res = doJSON(t, h, http.MethodDelete, "/api/v1/tokens/"+tokResp.Token.ID, nil, csrfHeaders, adminCookies, "")
	if res.Code != http.StatusOK {
		t.Fatalf("revoke token status = %d", res.Code)
	}
	res = doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, map[string]string{
		"Authorization": "Bearer " + tokResp.BearerToken,
	}, nil, "")
	if res.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 immediately after revoke, got %d", res.Code)
	}

	// 8. Embedded Web UI served on / and JSON 404 on unknown /api/*
	res = doJSON(t, h, http.MethodGet, "/", nil, nil, nil, "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "<div id=\"root\">") {
		t.Fatalf("expected embedded index.html on /, got %d", res.Code)
	}
	res = doJSON(t, h, http.MethodGet, "/api/v1/nonexistent", nil, nil, nil, "")
	if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"code":"not_found"`) {
		t.Fatalf("expected JSON 404 envelope, got %d %s", res.Code, res.Body.String())
	}

	// 9. Log-leakage & audit_log secret scan: ZERO secrets in logs or audit_log!
	secrets := []string{
		setupCode,
		adminPass,
		alicePass,
		rawSessionCookie,
		invResp.Token,
		ccResp.Code,
		exResp.BearerToken,
		tokResp.BearerToken,
	}
	logsText := logBuf.String()
	for _, secret := range secrets {
		if secret == "" {
			t.Fatalf("test bug: empty secret")
		}
		if strings.Contains(logsText, secret) {
			t.Fatalf("SECRET LEAKED IN HUB LOGS: %q", secret)
		}
	}

	auditEntries, _, err := st.ListAudit(context.Background(), 0, 100)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(auditEntries) == 0 {
		t.Fatalf("expected audit log entries to be recorded")
	}
	auditJSON, _ := json.Marshal(auditEntries)
	auditText := string(auditJSON)
	for _, secret := range secrets {
		if strings.Contains(auditText, secret) {
			t.Fatalf("SECRET LEAKED IN AUDIT_LOG: %q", secret)
		}
	}
}

func TestRateLimiterAgentVsDevice(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	_, _, srv, _, setupCode := setupTestServer(t, ServerConfig{
		AllowInsecureHTTP: true,
		Clock:             func() time.Time { return now },
	})
	h := srv.Handler()

	// Setup admin
	res := doJSON(t, h, http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": setupCode,
		"username":   "admin",
		"password":   "AdminPassword1234!",
	}, nil, nil, "")
	cookies := res.Result().Cookies()
	var setupResp struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &setupResp)
	csrf := map[string]string{csrfHeaderName: setupResp.CSRFToken}

	// Lower limits to 3 reads/min and 2 writes/min for fast deterministic test.
	res = doJSON(t, h, http.MethodPatch, "/api/v1/admin/settings", map[string]any{
		"agent_reads_per_min":  3,
		"agent_writes_per_min": 2,
	}, csrf, cookies, "")
	if res.Code != http.StatusOK {
		t.Fatalf("patch settings: %d", res.Code)
	}

	// Create an agent token and a device token.
	createTok := func(tokType string) string {
		r := doJSON(t, h, http.MethodPost, "/api/v1/tokens", map[string]any{
			"label":      tokType + "-tok",
			"token_type": tokType,
			"grants":     []map[string]string{{"path_prefix": "/", "mode": "write"}},
		}, csrf, cookies, "")
		if r.Code != http.StatusCreated {
			t.Fatalf("create %s token: %d %s", tokType, r.Code, r.Body.String())
		}
		var out struct {
			BearerToken string `json:"bearer_token"`
		}
		_ = json.Unmarshal(r.Body.Bytes(), &out)
		return out.BearerToken
	}

	agentBearer := createTok("agent")
	deviceBearer := createTok("device")

	// Agent token hits 429 on 4th read in same minute.
	for i := 0; i < 3; i++ {
		r := doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, map[string]string{"Authorization": "Bearer " + agentBearer}, nil, "")
		if r.Code != http.StatusOK {
			t.Fatalf("agent read %d expected 200, got %d", i+1, r.Code)
		}
	}
	r4 := doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, map[string]string{"Authorization": "Bearer " + agentBearer}, nil, "")
	if r4.Code != http.StatusTooManyRequests {
		t.Fatalf("agent 4th read expected 429, got %d", r4.Code)
	}

	// Device token is NEVER rate-limited per minute (10 reads all succeed).
	for i := 0; i < 10; i++ {
		r := doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, map[string]string{"Authorization": "Bearer " + deviceBearer}, nil, "")
		if r.Code != http.StatusOK {
			t.Fatalf("device read %d expected 200, got %d", i+1, r.Code)
		}
	}
}

func TestTLSModesKeyReuseAndTrustedProxy(t *testing.T) {
	// 1. Plaintext refusal on non-loopback address without --allow-insecure-http
	if err := ValidatePlaintextAllowed("0.0.0.0:8080", false); !errors.Is(err, ErrPlaintextRefused) {
		t.Fatalf("expected ErrPlaintextRefused on 0.0.0.0:8080, got %v", err)
	}
	if err := ValidatePlaintextAllowed("127.0.0.1:8080", false); err != nil {
		t.Fatalf("expected loopback allowed, got %v", err)
	}
	if err := ValidatePlaintextAllowed("0.0.0.0:8080", true); err != nil {
		t.Fatalf("expected --allow-insecure-http allowed, got %v", err)
	}

	// Behind-proxy on non-loopback without --allow-insecure-http must fail.
	if _, err := ResolveTLSMode(TLSConfig{
		ListenAddr:  "0.0.0.0:8080",
		BehindProxy: true,
	}); !errors.Is(err, ErrPlaintextRefused) {
		t.Fatalf("expected ErrPlaintextRefused for non-loopback behind-proxy, got %v", err)
	}

	// 2. Self-signed cert renewal MUST reuse the exact same private key (same SPKI SHA-256 fingerprint).
	certDir := filepath.Join(t.TempDir(), "certs")
	t1 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tlsCert1, fp1, err := EnsureSelfSignedCert(certDir, func() time.Time { return t1 })
	if err != nil {
		t.Fatalf("EnsureSelfSignedCert initial: %v", err)
	}
	leaf1, err := x509.ParseCertificate(tlsCert1.Certificate[0])
	if err != nil {
		t.Fatalf("parse cert 1: %v", err)
	}

	// Advance clock past cert expiry (400 days) -> forces renewal.
	t2 := t1.Add(400 * 24 * time.Hour)
	tlsCert2, fp2, err := EnsureSelfSignedCert(certDir, func() time.Time { return t2 })
	if err != nil {
		t.Fatalf("EnsureSelfSignedCert renewal: %v", err)
	}
	leaf2, err := x509.ParseCertificate(tlsCert2.Certificate[0])
	if err != nil {
		t.Fatalf("parse cert 2: %v", err)
	}

	if leaf1.SerialNumber.Cmp(leaf2.SerialNumber) == 0 {
		t.Fatalf("expected renewed certificate to have a new serial number")
	}
	if fp1 != fp2 {
		t.Fatalf("expected public key fingerprint to remain identical across renewal: %s != %s", fp1, fp2)
	}

	// 3. Trusted proxy Secure cookie flag & X-Forwarded-Proto spoofing protection.
	_, _, srv, _, setupCode := setupTestServer(t, ServerConfig{
		ListenAddr:     "127.0.0.1:8080",
		BehindProxy:    true,
		TrustedProxies: []string{"127.0.0.1/32"},
	})
	h := srv.Handler()

	// From trusted proxy with X-Forwarded-Proto: https -> Secure cookie MUST be true.
	res := doJSON(t, h, http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": setupCode,
		"username":   "admin",
		"password":   "AdminPassword1234!",
	}, map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-For":   "203.0.113.42",
	}, nil, "127.0.0.1:54321")
	if res.Code != http.StatusCreated {
		t.Fatalf("setup behind trusted proxy failed: %d", res.Code)
	}
	if !res.Result().Cookies()[0].Secure {
		t.Fatalf("expected Secure=true when behind trusted proxy with X-Forwarded-Proto: https")
	}

	// From UNTRUSTED remote IP spoofing X-Forwarded-Proto: https -> Secure cookie MUST be false.
	res2 := doJSON(t, h, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "admin",
		"password": "AdminPassword1234!",
	}, map[string]string{
		"X-Forwarded-Proto": "https",
	}, nil, "198.51.100.99:54321")
	if res2.Code != http.StatusOK {
		t.Fatalf("login failed: %d", res2.Code)
	}
	if res2.Result().Cookies()[0].Secure {
		t.Fatalf("expected Secure=false when X-Forwarded-Proto comes from untrusted IP")
	}
}
