package httpapi

import (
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

func TestAutoTLSHTTP01HandlerWired(t *testing.T) {
	acmeDir := filepath.Join(t.TempDir(), "acme")
	tlsCfg, acmeMgr, err := BuildAutoTLSConfig("drive.example.com", acmeDir)
	if err != nil {
		t.Fatalf("BuildAutoTLSConfig: %v", err)
	}
	if tlsCfg == nil || acmeMgr == nil {
		t.Fatalf("expected non-nil tlsCfg and acmeMgr")
	}

	h := acmeMgr.HTTPHandler(nil)
	if h == nil {
		t.Fatalf("expected non-nil HTTP-01 handler")
	}

	// Non-ACME HTTP request must redirect to HTTPS.
	req := httptest.NewRequest(http.MethodGet, "http://drive.example.com/files", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound && rec.Code != http.StatusMovedPermanently {
		t.Fatalf("expected HTTP->HTTPS redirect for non-ACME path, got status=%d", rec.Code)
	}
	if loc := rec.Header().Get("Location"); !strings.HasPrefix(loc, "https://drive.example.com") {
		t.Fatalf("expected https redirect Location, got %q", loc)
	}
}

func TestDeviceActivityAndIgnoredReportingAPI(t *testing.T) {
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

	srv, err := NewServer(st, authSvc, ServerConfig{
		Version:           "0.1.0-test",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dataDir,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}

	// 1. Setup admin.
	setupReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/setup", strings.NewReader(
		`{"setup_code":"`+setupCode+`","username":"alice","password":"correct-horse-battery-staple"}`,
	))
	setupReq.Header.Set("Content-Type", "application/json")
	setupRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(setupRec, setupReq)
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup status=%d body=%s", setupRec.Code, setupRec.Body.String())
	}
	var setupRes struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.Unmarshal(setupRec.Body.Bytes(), &setupRes)
	cookies := setupRec.Result().Cookies()

	// 2. Create two device tokens.
	createDevice := func(name string) (id, secret string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/tokens", strings.NewReader(
			`{"label":"`+name+`","token_type":"device","device_name":"`+name+`","grants":[{"path_prefix":"/","mode":"write"}]}`,
		))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Onno-CSRF", setupRes.CSRFToken)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create token %s: status=%d body=%s", name, rec.Code, rec.Body.String())
		}
		var out struct {
			Token struct {
				ID string `json:"id"`
			} `json:"token"`
			BearerToken string `json:"bearer_token"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode token: %v", err)
		}
		return out.Token.ID, out.BearerToken
	}

	dev1ID, dev1Tok := createDevice("Laptop A")
	_, dev2Tok := createDevice("Laptop B")

	// 3. Before any device activity, GET /api/v1/tokens must show online=false and empty last_seen_at/client_mode.
	listTokens := func() []map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/tokens", nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("list tokens status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out struct {
			Tokens []map[string]any `json:"tokens"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode tokens: %v", err)
		}
		return out.Tokens
	}

	for _, tok := range listTokens() {
		if tok["id"] == dev1ID {
			if tok["online"] != false {
				t.Fatalf("expected online=false before first sync, got %v", tok["online"])
			}
			if tok["last_seen_at"] != nil && tok["last_seen_at"] != "" {
				t.Fatalf("expected empty last_seen_at before first sync, got %v", tok["last_seen_at"])
			}
		}
	}

	// 4. Device 1 reports ignored paths + client_mode="sync".
	putIgnored := func(deviceID, bearer, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPut, "http://127.0.0.1/api/v1/devices/"+deviceID+"/ignored", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	rec := putIgnored(dev1ID, dev1Tok, `{"client_mode":"sync","ignored":[{"path":"/node_modules","reason":"onnoignore"},{"path":"/tmp.part","reason":"temp_file"}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT ignored status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 5. Device 2 cannot overwrite Device 1's ignored items.
	recForbidden := putIgnored(dev1ID, dev2Tok, `{"client_mode":"sync","ignored":[]}`)
	if recForbidden.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-device PUT ignored, got %d", recForbidden.Code)
	}

	// 6. GET /api/v1/tokens now reflects real online=true, client_mode="sync", non-empty last_seen_at.
	var found bool
	for _, tok := range listTokens() {
		if tok["id"] == dev1ID {
			found = true
			if tok["online"] != true {
				t.Fatalf("expected online=true after activity, got %v", tok["online"])
			}
			if tok["client_mode"] != "sync" {
				t.Fatalf("expected client_mode=sync, got %v", tok["client_mode"])
			}
			if s, ok := tok["last_seen_at"].(string); !ok || s == "" {
				t.Fatalf("expected non-empty last_seen_at, got %v", tok["last_seen_at"])
			}
		}
	}
	if !found {
		t.Fatalf("device %s not found in tokens list", dev1ID)
	}

	// 7. GET /api/v1/ignored returns the reported items.
	igReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/v1/ignored", nil)
	for _, c := range cookies {
		igReq.AddCookie(c)
	}
	igRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(igRec, igReq)
	if igRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/ignored status=%d body=%s", igRec.Code, igRec.Body.String())
	}
	var igOut struct {
		Items []struct {
			DeviceID   string `json:"device_id"`
			DeviceName string `json:"device_name"`
			Path       string `json:"path"`
			Reason     string `json:"reason"`
		} `json:"items"`
	}
	if err := json.Unmarshal(igRec.Body.Bytes(), &igOut); err != nil {
		t.Fatalf("decode ignored: %v", err)
	}
	if len(igOut.Items) != 2 {
		t.Fatalf("expected 2 ignored items, got %d (%s)", len(igOut.Items), igRec.Body.String())
	}
	if igOut.Items[0].DeviceID != dev1ID || igOut.Items[0].DeviceName != "Laptop A" {
		t.Fatalf("unexpected device metadata in ignored item: %+v", igOut.Items[0])
	}
}
