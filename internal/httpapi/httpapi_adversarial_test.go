package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/store"
)

func TestAdversarialSessionCSRFProxySpoofingAndPasswordRotation(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	_, _, srv, logBuf, setupCode := setupTestServer(t, ServerConfig{
		ListenAddr:     "127.0.0.1:8080",
		BehindProxy:    true,
		TrustedProxies: []string{"127.0.0.1/32"},
		Clock:          func() time.Time { return now },
	})
	h := srv.Handler()

	adminPass := "AdminPassPhrase!2026"
	res := doJSON(t, h, http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": setupCode,
		"username":   "admin",
		"password":   adminPass,
	}, map[string]string{
		"X-Forwarded-Proto": "https",
	}, nil, "203.0.113.99:44444") // Untrusted IP spoofing X-Forwarded-Proto!
	if res.Code != http.StatusCreated {
		t.Fatalf("setup status = %d body=%s", res.Code, res.Body.String())
	}
	sess1Cookies := res.Result().Cookies()
	if len(sess1Cookies) == 0 {
		t.Fatalf("expected session cookie")
	}
	if sess1Cookies[0].Secure {
		t.Fatalf("untrusted IP spoofed X-Forwarded-Proto: https and received Secure=true cookie")
	}

	var setupResp struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &setupResp); err != nil {
		t.Fatalf("decode setup resp: %v", err)
	}

	// Trusted proxy sending X-Forwarded-Proto: https MUST receive Secure=true cookie.
	res2 := doJSON(t, h, http.MethodPost, "/api/v1/auth/login", map[string]any{
		"username": "admin",
		"password": adminPass,
	}, map[string]string{
		"X-Forwarded-Proto": "https",
		"X-Forwarded-For":   "198.51.100.42",
	}, nil, "127.0.0.1:54321")
	if res2.Code != http.StatusOK {
		t.Fatalf("login2 status = %d", res2.Code)
	}
	sess2Cookies := res2.Result().Cookies()
	if len(sess2Cookies) == 0 || !sess2Cookies[0].Secure {
		t.Fatalf("trusted proxy with X-Forwarded-Proto: https must set Secure=true cookie")
	}
	var login2Resp struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(res2.Body.Bytes(), &login2Resp)

	// State-changing cookie request WITHOUT CSRF header -> 403.
	resNoCSRF := doJSON(t, h, http.MethodPost, "/api/v1/connect-codes", map[string]any{
		"device_name": "evil-device",
	}, nil, sess2Cookies, "127.0.0.1:54321")
	if resNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF header, got %d", resNoCSRF.Code)
	}

	// State-changing cookie request with WRONG CSRF header -> 403.
	resBadCSRF := doJSON(t, h, http.MethodPost, "/api/v1/connect-codes", map[string]any{
		"device_name": "evil-device",
	}, map[string]string{"X-Onno-CSRF": "forged-token"}, sess2Cookies, "127.0.0.1:54321")
	if resBadCSRF.Code != http.StatusForbidden {
		t.Fatalf("expected 403 with wrong CSRF header, got %d", resBadCSRF.Code)
	}

	// Password change on session 2 immediately invalidates session 1 while keeping session 2 valid.
	newPass := "RotatedAdminPass!2026"
	resChg := doJSON(t, h, http.MethodPost, "/api/v1/auth/change-password", map[string]any{
		"current_password": adminPass,
		"new_password":     newPass,
	}, map[string]string{"X-Onno-CSRF": login2Resp.CSRFToken}, sess2Cookies, "127.0.0.1:54321")
	if resChg.Code != http.StatusOK {
		t.Fatalf("change-password status = %d body=%s", resChg.Code, resChg.Body.String())
	}

	// Session 1 must now be rejected (401).
	resS1 := doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, nil, sess1Cookies, "127.0.0.1:54321")
	if resS1.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for invalidated session 1 after password change, got %d", resS1.Code)
	}
	// Session 2 must remain valid (200).
	resS2 := doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, nil, sess2Cookies, "127.0.0.1:54321")
	if resS2.Code != http.StatusOK {
		t.Fatalf("expected 200 for active session 2 after password change, got %d", resS2.Code)
	}

	// Zero secret leakage in logs.
	logs := logBuf.String()
	for _, sec := range []string{setupCode, adminPass, newPass, sess1Cookies[0].Value, sess2Cookies[0].Value} {
		if strings.Contains(logs, sec) {
			t.Fatalf("secret leaked in HTTP server logs: %q", sec)
		}
	}
}

func TestAdversarialRateLimitsAgentAPIVsDevice(t *testing.T) {
	now := time.Date(2026, 5, 1, 12, 0, 0, 0, time.UTC)
	_, _, srv, _, setupCode := setupTestServer(t, ServerConfig{
		AllowInsecureHTTP: true,
		Clock:             func() time.Time { return now },
	})
	h := srv.Handler()

	res := doJSON(t, h, http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": setupCode,
		"username":   "admin",
		"password":   "AdminPassPhrase!2026",
	}, nil, nil, "127.0.0.1:1000")
	if res.Code != http.StatusCreated {
		t.Fatalf("setup status = %d", res.Code)
	}
	cookies := res.Result().Cookies()
	var setupResp struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &setupResp)

	// Create agent token
	resTok := doJSON(t, h, http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":      "agent-1",
		"token_type": store.TokenTypeAgent,
		"grants":     []store.FolderGrant{{PathPrefix: "/jobs/run-42", Mode: store.ModeWrite}},
	}, map[string]string{"X-Onno-CSRF": setupResp.CSRFToken}, cookies, "127.0.0.1:1000")
	if resTok.Code != http.StatusCreated {
		t.Fatalf("create agent token status = %d", resTok.Code)
	}
	var agentResp struct {
		BearerToken string `json:"bearer_token"`
	}
	_ = json.Unmarshal(resTok.Body.Bytes(), &agentResp)

	// Create device token via connect code
	resCC := doJSON(t, h, http.MethodPost, "/api/v1/connect-codes", map[string]any{
		"device_name": "desktop-1",
	}, map[string]string{"X-Onno-CSRF": setupResp.CSRFToken}, cookies, "127.0.0.1:1000")
	if resCC.Code != http.StatusCreated {
		t.Fatalf("create connect code status = %d", resCC.Code)
	}
	var ccResp struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(resCC.Body.Bytes(), &ccResp)
	resEx := doJSON(t, h, http.MethodPost, "/api/v1/connect-codes/exchange", map[string]any{
		"code": ccResp.Code,
	}, nil, nil, "127.0.0.1:1000")
	if resEx.Code != http.StatusOK {
		t.Fatalf("exchange connect code status = %d", resEx.Code)
	}
	var devResp struct {
		BearerToken string `json:"bearer_token"`
	}
	_ = json.Unmarshal(resEx.Body.Bytes(), &devResp)

	// Agent token hits 429 on 601st read within 1 minute.
	agentHeaders := map[string]string{"Authorization": "Bearer " + agentResp.BearerToken}
	for i := 0; i < 600; i++ {
		r := doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, agentHeaders, nil, "127.0.0.1:1000")
		if r.Code != http.StatusOK {
			t.Fatalf("agent read %d failed unexpectedly: status=%d", i+1, r.Code)
		}
	}
	r601 := doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, agentHeaders, nil, "127.0.0.1:1000")
	if r601.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 601st agent read, got %d", r601.Code)
	}

	// Agent token hits 429 on 121st write within 1 minute (tested via limiter directly to avoid creating 120 tokens).
	for i := 0; i < 120; i++ {
		if ok, _ := srv.RateLimiter().Allow("api-tok-write", store.TokenTypeAPI, true); !ok {
			t.Fatalf("api write %d rejected prematurely", i+1)
		}
	}
	if ok, _ := srv.RateLimiter().Allow("api-tok-write", store.TokenTypeAPI, true); ok {
		t.Fatalf("expected 121st api write to be rate-limited")
	}

	// Device token is NOT rate limited beyond 600 reads/min.
	devHeaders := map[string]string{"Authorization": "Bearer " + devResp.BearerToken}
	for i := 0; i < 650; i++ {
		r := doJSON(t, h, http.MethodGet, "/api/v1/tokens", nil, devHeaders, nil, "127.0.0.1:1000")
		if r.Code != http.StatusOK {
			t.Fatalf("device read %d failed unexpectedly: status=%d", i+1, r.Code)
		}
	}
}

func TestAdversarialHTTPScopedBearerTokenCannotAccessAdminEndpoints(t *testing.T) {
	_, _, srv, _, setupCode := setupTestServer(t, ServerConfig{AllowInsecureHTTP: true})
	h := srv.Handler()

	res := doJSON(t, h, http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": setupCode,
		"username":   "admin",
		"password":   "AdminPassPhrase!2026",
	}, nil, nil, "127.0.0.1:1000")
	if res.Code != http.StatusCreated {
		t.Fatalf("setup status = %d", res.Code)
	}
	cookies := res.Result().Cookies()
	var setupResp struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &setupResp)

	// Admin creates a read-only agent token scoped strictly to /jobs/run-42.
	resTok := doJSON(t, h, http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":      "scoped-agent",
		"token_type": store.TokenTypeAgent,
		"grants":     []store.FolderGrant{{PathPrefix: "/jobs/run-42", Mode: store.ModeRead}},
	}, map[string]string{"X-Onno-CSRF": setupResp.CSRFToken}, cookies, "127.0.0.1:1000")
	if resTok.Code != http.StatusCreated {
		t.Fatalf("create agent token status = %d", resTok.Code)
	}
	var agentResp struct {
		BearerToken string `json:"bearer_token"`
	}
	_ = json.Unmarshal(resTok.Body.Bytes(), &agentResp)
	agentHeaders := map[string]string{"Authorization": "Bearer " + agentResp.BearerToken}

	// Read-only /jobs/run-42 agent token MUST NOT be able to hit admin-only endpoints or mint wider tokens.
	cases := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"create invite", http.MethodPost, "/api/v1/invites", map[string]any{"username_hint": "rogue", "grants": []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}}},
		{"update admin settings", http.MethodPatch, "/api/v1/admin/settings", map[string]any{"agent_reads_per_min": 999999}},
		{"mint root write token", http.MethodPost, "/api/v1/tokens", map[string]any{"label": "pwn", "token_type": store.TokenTypeAPI, "grants": []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}}},
		{"mint root connect code", http.MethodPost, "/api/v1/connect-codes", map[string]any{"device_name": "pwn-dev", "grants": []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}}},
		{"read audit log", http.MethodGet, "/api/v1/audit", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := doJSON(t, h, tc.method, tc.path, tc.body, agentHeaders, nil, "127.0.0.1:1000")
			if r.Code != http.StatusForbidden {
				t.Fatalf("PRIVILEGE ESCALATION: scoped read-only agent token got status %d on %s %s (expected 403); body=%s",
					r.Code, tc.method, tc.path, r.Body.String())
			}
		})
	}
}
