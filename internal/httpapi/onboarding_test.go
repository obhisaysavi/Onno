package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/store"
)

func TestOnboardingHealthAndConnectCodeExposeTLSPinAndLANURLs(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, filepath.Join(dataDir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer func() { _ = st.Close() }()

	authSvc := auth.NewService(st, auth.Options{MaxConcurrentHashes: 2})
	setupCode, _, err := authSvc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("init setup code: %v", err)
	}

	// 1. Self-signed hub listening on 0.0.0.0:8443 -> must expose tls_fingerprint_sha256, listen_is_loopback=false, lan_urls.
	srvLAN, err := NewServer(st, authSvc, ServerConfig{
		Version:    "0.1.0-test",
		ListenAddr: "0.0.0.0:8443",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatalf("NewServer LAN: %v", err)
	}

	fp := srvLAN.TLSFingerprintSHA256()
	if len(fp) != 64 {
		t.Fatalf("expected 64-char self-signed SPKI fingerprint, got %q", fp)
	}

	// Setup admin to obtain a session cookie + CSRF token.
	setupBody := `{"setup_code":"` + setupCode + `","username":"alice","password":"correct-horse-battery-staple"}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/setup", strings.NewReader(setupBody))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srvLAN.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup status=%d body=%s", rec.Code, rec.Body.String())
	}
	var setupRes struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &setupRes)
	cookies := rec.Result().Cookies()

	// Check GET /api/v1/health.
	hReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/health", nil)
	hRec := httptest.NewRecorder()
	srvLAN.Handler().ServeHTTP(hRec, hReq)
	if hRec.Code != http.StatusOK {
		t.Fatalf("health status=%d", hRec.Code)
	}
	var health struct {
		TLSMode             string   `json:"tls_mode"`
		TLSFingerprint      string   `json:"tls_fingerprint_sha256"`
		ListenIsLoopback    bool     `json:"listen_is_loopback"`
		LANURLs             []string `json:"lan_urls"`
	}
	if err := json.Unmarshal(hRec.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode health: %v", err)
	}
	if health.TLSMode != string(TLSModeSelfSigned) {
		t.Fatalf("expected tls_mode=self-signed, got %q", health.TLSMode)
	}
	if health.TLSFingerprint != fp {
		t.Fatalf("health fingerprint mismatch: got %q, want %q", health.TLSFingerprint, fp)
	}
	if health.ListenIsLoopback {
		t.Fatalf("expected listen_is_loopback=false for 0.0.0.0:8443")
	}
	for _, u := range health.LANURLs {
		if !strings.HasPrefix(u, "https://") || !strings.HasSuffix(u, ":8443") {
			t.Fatalf("unexpected LAN URL format: %q", u)
		}
	}

	// Check POST /api/v1/connect-codes returns the same TLS pin and loopback metadata.
	ccReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/connect-codes", bytes.NewBufferString(`{"device_name":"Laptop-2","grants":[{"path_prefix":"/","mode":"write"}]}`))
	ccReq.Header.Set("Content-Type", "application/json")
	ccReq.Header.Set("X-Onno-CSRF", setupRes.CSRFToken)
	for _, c := range cookies {
		ccReq.AddCookie(c)
	}
	ccRec := httptest.NewRecorder()
	srvLAN.Handler().ServeHTTP(ccRec, ccReq)
	if ccRec.Code != http.StatusCreated {
		t.Fatalf("create connect-code status=%d body=%s", ccRec.Code, ccRec.Body.String())
	}
	var ccRes struct {
		Code             string   `json:"code"`
		TLSMode          string   `json:"tls_mode"`
		TLSFingerprint   string   `json:"tls_fingerprint_sha256"`
		ListenIsLoopback bool     `json:"listen_is_loopback"`
		LANURLs          []string `json:"lan_urls"`
	}
	if err := json.Unmarshal(ccRec.Body.Bytes(), &ccRes); err != nil {
		t.Fatalf("decode connect-code: %v", err)
	}
	if ccRes.Code == "" || ccRes.TLSFingerprint != fp || ccRes.TLSMode != string(TLSModeSelfSigned) || ccRes.ListenIsLoopback {
		t.Fatalf("unexpected connect-code onboarding metadata: %+v", ccRes)
	}

	// 2. Loopback-bound hub -> listen_is_loopback=true and lan_urls must be empty.
	srvLoop, err := NewServer(st, authSvc, ServerConfig{
		Version:    "0.1.0-test",
		ListenAddr: "127.0.0.1:8443",
		DataDir:    dataDir,
	})
	if err != nil {
		t.Fatalf("NewServer loopback: %v", err)
	}
	if len(srvLoop.LANURLs()) != 0 {
		t.Fatalf("loopback hub must not advertise LAN URLs, got %v", srvLoop.LANURLs())
	}
	if !IsLoopbackListenAddr("127.0.0.1:8443") {
		t.Fatalf("expected 127.0.0.1:8443 to be loopback")
	}
}
