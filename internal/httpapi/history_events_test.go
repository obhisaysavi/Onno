package httpapi_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

type httpT05Fixture struct {
	t           *testing.T
	ts          *httptest.Server
	srv         *httpapi.Server
	store       *store.Store
	auth        *auth.Service
	adminCookie *http.Cookie
	adminCSRF   string
	adminToken  string
	adminTokID  string
	memberToken string
	memberTokID string
	memberID    string
	now         time.Time
}

func newHTTPT05Fixture(t *testing.T) *httpT05Fixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	fix := &httpT05Fixture{
		t:   t,
		now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC),
	}
	clock := func() time.Time { return fix.now }

	st, err := store.Open(ctx, filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	st.SetClock(clock)
	t.Cleanup(func() { _ = st.Close() })

	bs, err := blobs.NewLocalStore(dir, blobs.LocalOptions{
		ReservePolicy: blobs.ReservePolicy{Percent: 0, MinBytes: 0, MaxBytes: 0},
	})
	if err != nil {
		t.Fatalf("NewLocalStore: %v", err)
	}

	authSvc := auth.NewService(st, auth.Options{Clock: clock})
	setupCode, _, err := authSvc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("InitSetupCode: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		ListenAddr: "127.0.0.1:0",
		DataDir:    dir,
		Clock:      clock,
		BlobStore:  bs,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t.Cleanup(srv.Drive().Close)

	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	fix.ts = ts
	fix.srv = srv
	fix.store = st
	fix.auth = authSvc

	// Setup admin via HTTP to obtain admin session cookie + CSRF token.
	resp := fix.doJSON(http.MethodPost, "/api/v1/setup", map[string]any{
		"setup_code": setupCode,
		"username":   "admin",
		"password":   "StrongAdminPass123!",
	}, "", nil, "")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("setup status=%d", resp.StatusCode)
	}
	var setupOut struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&setupOut)
	_ = resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == "onno_session" {
			fix.adminCookie = c
		}
	}
	fix.adminCSRF = setupOut.CSRFToken

	// Mint admin-owned device bearer token.
	resp = fix.doJSON(http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":         "admin-dev",
		"token_type":    "device",
		"actor_type":    "person",
		"actor_name":    "admin",
		"device_name":   "macbook",
		"grants":        []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
		"never_expires": true,
	}, "", fix.adminCookie, fix.adminCSRF)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create admin token status=%d", resp.StatusCode)
	}
	var tokOut struct {
		Token struct {
			ID string `json:"id"`
		} `json:"token"`
		BearerToken string `json:"bearer_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&tokOut)
	_ = resp.Body.Close()
	fix.adminToken = tokOut.BearerToken
	fix.adminTokID = tokOut.Token.ID

	// Invite member bob restricted to /public and mint bob's bearer token.
	resp = fix.doJSON(http.MethodPost, "/api/v1/invites", map[string]any{
		"username_hint": "bob",
		"grants":        []store.FolderGrant{{PathPrefix: "/public", Mode: store.ModeWrite}},
	}, "", fix.adminCookie, fix.adminCSRF)
	var invOut struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&invOut)
	_ = resp.Body.Close()

	resp = fix.doJSON(http.MethodPost, "/api/v1/invites/accept", map[string]any{
		"token":    invOut.Token,
		"username": "bob",
		"password": "StrongMemberPass123!",
	}, "", nil, "")
	var bobOut struct {
		User struct {
			ID string `json:"id"`
		} `json:"user"`
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&bobOut)
	var bobCookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "onno_session" {
			bobCookie = c
		}
	}
	_ = resp.Body.Close()
	fix.memberID = bobOut.User.ID

	resp = fix.doJSON(http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":      "bob-agent",
		"token_type": "agent",
		"actor_type": "agent",
		"actor_name": "bob-bot",
		"grants":     []store.FolderGrant{{PathPrefix: "/public", Mode: store.ModeWrite}},
	}, "", bobCookie, bobOut.CSRFToken)
	var bobTokOut struct {
		Token struct {
			ID string `json:"id"`
		} `json:"token"`
		BearerToken string `json:"bearer_token"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&bobTokOut)
	_ = resp.Body.Close()
	fix.memberToken = bobTokOut.BearerToken
	fix.memberTokID = bobTokOut.Token.ID

	return fix
}

func (f *httpT05Fixture) doJSON(method, path string, payload any, bearer string, cookie *http.Cookie, csrf string) *http.Response {
	f.t.Helper()
	var body io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, f.ts.URL+path, body)
	if err != nil {
		f.t.Fatalf("NewRequest: %v", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if csrf != "" {
		req.Header.Set("X-Onno-CSRF", csrf)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("Do(%s %s): %v", method, path, err)
	}
	return resp
}

func (f *httpT05Fixture) uploadFile(bearer, path, clientMode string, expectedRev *int, data []byte) (int, []byte) {
	f.t.Helper()
	reqBody := map[string]any{
		"path":        path,
		"total_size":  len(data),
		"client_mode": clientMode,
	}
	if expectedRev != nil {
		reqBody["expected_revision"] = *expectedRev
	}
	initResp := f.doJSON(http.MethodPost, "/api/v1/uploads", reqBody, bearer, nil, "")
	if initResp.StatusCode != http.StatusCreated {
		b, _ := io.ReadAll(initResp.Body)
		_ = initResp.Body.Close()
		f.t.Fatalf("init upload failed (%d): %s", initResp.StatusCode, string(b))
	}
	var initOut drive.InitUploadResult
	_ = json.NewDecoder(initResp.Body).Decode(&initOut)
	_ = initResp.Body.Close()

	if len(data) > 0 {
		sum := sha256.Sum256(data)
		req, _ := http.NewRequest(http.MethodPut, f.ts.URL+"/api/v1/uploads/"+initOut.UploadID+"/chunks/0", bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("X-Chunk-SHA256", hex.EncodeToString(sum[:]))
		cResp, err := http.DefaultClient.Do(req)
		if err != nil || cResp.StatusCode != http.StatusOK {
			f.t.Fatalf("put chunk failed: err=%v status=%d", err, cResp.StatusCode)
		}
		_ = cResp.Body.Close()
	}

	commitResp := f.doJSON(http.MethodPost, "/api/v1/uploads/"+initOut.UploadID+"/commit", map[string]any{}, bearer, nil, "")
	b, _ := io.ReadAll(commitResp.Body)
	_ = commitResp.Body.Close()
	return commitResp.StatusCode, b
}

func TestHTTPTrashPermanentDeleteAdminSessionOnly(t *testing.T) {
	fix := newHTTPT05Fixture(t)

	status, body := fix.uploadFile(fix.adminToken, "/public/del.txt", "api", nil, []byte("bye"))
	if status != http.StatusOK {
		t.Fatalf("upload failed: %s", string(body))
	}
	var meta drive.EntryMeta
	_ = json.Unmarshal(body, &meta)

	// Soft-delete to trash.
	delResp := fix.doJSON(http.MethodDelete, "/api/v1/files?path=/public/del.txt", nil, fix.adminToken, nil, "")
	if delResp.StatusCode != http.StatusOK {
		t.Fatalf("soft-delete failed: %d", delResp.StatusCode)
	}
	_ = delResp.Body.Close()

	// Permanent delete via ADMIN-OWNED bearer token -> MUST return 403 Forbidden!
	tokDel := fix.doJSON(http.MethodDelete, "/api/v1/trash/"+meta.EntryID, nil, fix.adminToken, nil, "")
	if tokDel.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bearer token on permanent trash delete, got %d", tokDel.StatusCode)
	}
	_ = tokDel.Body.Close()

	// Empty trash via ADMIN-OWNED bearer token -> MUST return 403 Forbidden!
	tokEmpty := fix.doJSON(http.MethodPost, "/api/v1/trash/empty", nil, fix.adminToken, nil, "")
	if tokEmpty.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bearer token on empty trash, got %d", tokEmpty.StatusCode)
	}
	_ = tokEmpty.Body.Close()

	// Permanent delete via admin human web session + CSRF -> 200 OK!
	sessDel := fix.doJSON(http.MethodDelete, "/api/v1/trash/"+meta.EntryID, nil, "", fix.adminCookie, fix.adminCSRF)
	if sessDel.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for admin session permanent trash delete, got %d", sessDel.StatusCode)
	}
	_ = sessDel.Body.Close()
}

func TestHTTP409DiffTruncationAndChanges410Gone(t *testing.T) {
	fix := newHTTPT05Fixture(t)

	// Upload rev 1 and rev 2 with large diff > 64 KiB.
	bigHead := bytes.Repeat([]byte("old-line-0123456789abcdef\n"), 4000)
	bigInc := bytes.Repeat([]byte("new-line-fedcba9876543210\n"), 4000)

	rStatus, _ := fix.uploadFile(fix.adminToken, "/public/big.txt", "api", nil, []byte("v1\n"))
	if rStatus != http.StatusOK {
		t.Fatalf("rev 1 failed")
	}
	r1 := 1
	rStatus, _ = fix.uploadFile(fix.adminToken, "/public/big.txt", "api", &r1, bigHead)
	if rStatus != http.StatusOK {
		t.Fatalf("rev 2 failed")
	}

	// Stale API commit with expected_revision=1 -> 409 with diff <= 64 KiB and diff_truncated=true.
	cStatus, cBody := fix.uploadFile(fix.adminToken, "/public/big.txt", "api", &r1, bigInc)
	if cStatus != http.StatusConflict {
		t.Fatalf("expected 409, got %d: %s", cStatus, string(cBody))
	}
	var errEnv struct {
		Error struct {
			Details struct {
				CurrentRevision int    `json:"current_revision"`
				Diff            string `json:"diff"`
				DiffTruncated   bool   `json:"diff_truncated"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(cBody, &errEnv); err != nil {
		t.Fatalf("decode 409: %v", err)
	}
	if errEnv.Error.Details.CurrentRevision != 2 || !errEnv.Error.Details.DiffTruncated || len(errEnv.Error.Details.Diff) > drive.MaxConflictDiffBytes {
		t.Fatalf("unexpected 409 diff details: rev=%d trunc=%v len=%d",
			errEnv.Error.Details.CurrentRevision, errEnv.Error.Details.DiffTruncated, len(errEnv.Error.Details.Diff))
	}

	// GET /api/v1/changes with mismatched instance_id -> 410 Gone (resync_required).
	chResp := fix.doJSON(http.MethodGet, "/api/v1/changes?since=0&instance_id=wrong-instance-id", nil, fix.adminToken, nil, "")
	if chResp.StatusCode != http.StatusGone {
		t.Fatalf("expected 410 Gone on instance_id mismatch, got %d", chResp.StatusCode)
	}
	_ = chResp.Body.Close()
}

func TestHTTPSSEEventsResyncRequiredAndImmediateRevokeDisconnect(t *testing.T) {
	fix := newHTTPT05Fixture(t)

	// 1. SSE with wrong instance_id -> emits `event: resync_required` and closes stream cleanly.
	req, _ := http.NewRequest(http.MethodGet, fix.ts.URL+"/api/v1/events?since=0&instance_id=stale-id", nil)
	req.Header.Set("Authorization", "Bearer "+fix.memberToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("SSE resync request: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if !strings.Contains(string(body), "event: resync_required") {
		t.Fatalf("expected resync_required SSE event, got %q", string(body))
	}

	// 2. Live SSE stream for bob (restricted to /public): receives /public change, ignores /secret,
	//    and closes IMMEDIATELY when bob's token is revoked!
	meta, _ := fix.store.GetHubMeta(context.Background())
	streamCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sseReq, _ := http.NewRequestWithContext(streamCtx, http.MethodGet,
		fix.ts.URL+"/api/v1/events?since=0&instance_id="+meta.InstanceID, nil)
	sseReq.Header.Set("Authorization", "Bearer "+fix.memberToken)
	sseResp, err := http.DefaultClient.Do(sseReq)
	if err != nil {
		t.Fatalf("SSE live connect: %v", err)
	}
	defer func() { _ = sseResp.Body.Close() }()

	linesCh := make(chan string, 32)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		sc := bufio.NewScanner(sseResp.Body)
		for sc.Scan() {
			linesCh <- sc.Text()
		}
	}()

	// Wait for initial `event: connected`.
	waitForLine := func(substr string) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case line := <-linesCh:
				if strings.Contains(line, substr) {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for SSE line containing %q", substr)
			}
		}
	}
	waitForLine("event: connected")

	// Upload a secret file (should NOT be delivered to bob) and a public file (SHOULD be delivered).
	fix.uploadFile(fix.adminToken, "/secret/hidden.txt", "api", nil, []byte("top-secret"))
	fix.uploadFile(fix.adminToken, "/public/visible.txt", "api", nil, []byte("hello-bob"))

	waitForLine(`"/public/visible.txt"`)

	// Revoke bob's bearer token -> active SSE stream MUST close immediately!
	revResp := fix.doJSON(http.MethodDelete, "/api/v1/tokens/"+fix.memberTokID, nil, "", fix.adminCookie, fix.adminCSRF)
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("revoke token failed: %d", revResp.StatusCode)
	}
	_ = revResp.Body.Close()

	select {
	case <-doneCh:
		// Stream closed immediately on revoke!
	case <-time.After(2 * time.Second):
		t.Fatalf("expected active SSE stream to close immediately after token revocation")
	}
}
