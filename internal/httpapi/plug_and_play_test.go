package httpapi_test

import (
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
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/store"
)

func newPlugAndPlayEnv(t *testing.T, clockFn func() time.Time) (*httpapi.Server, *auth.Service, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	authSvc := auth.NewService(st, auth.Options{Clock: clockFn})
	owner, err := authSvc.EnsureOwner(context.Background(), "TestHost", "127.0.0.1")
	if err != nil {
		t.Fatalf("EnsureOwner: %v", err)
	}
	_, ownerTok, err := authSvc.CreateOwnerToken(context.Background(), *owner, "TestHost", "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateOwnerToken: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		ListenAddr:        "127.0.0.1:8443",
		DataDir:           dir,
		LocalLoopbackHTTP: true,
		Clock:             clockFn,
	})
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return srv, authSvc, ownerTok
}

func doJSON(t *testing.T, srv *httpapi.Server, method, path string, body any, headers map[string]string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	var rBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		rBody = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, "http://127.0.0.1:8443"+path, rBody)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	return rec
}

func TestPlugAndPlayPromptMDAndHostOriginProtection(t *testing.T) {
	srv, _, ownerTok := newPlugAndPlayEnv(t, nil)

	// 1. GET /prompt.md works on loopback, contains version and zero secrets.
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8443/prompt.md", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /prompt.md status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"Version:", "OpenCode", "Claude Code", "Codex", "Cursor", "Antigravity", "mcp_config.json", "onno setup", "onno mcp"} {
		if !strings.Contains(body, want) {
			t.Errorf("prompt.md missing %q", want)
		}
	}
	if strings.Contains(body, "onno_") {
		t.Fatalf("prompt.md must not contain any secret token")
	}

	// 2. DNS rebinding Host rejected with 403.
	evilHost := httptest.NewRequest(http.MethodGet, "http://evil.attacker.test/api/v1/health", nil)
	recEvil := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recEvil, evilHost)
	if recEvil.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Host, got %d", recEvil.Code)
	}

	// 3. Cross-origin Origin header rejected with 403.
	evilOrigin := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8443/api/v1/onboarding/status", nil)
	evilOrigin.Header.Set("Authorization", "Bearer "+ownerTok)
	evilOrigin.Header.Set("Origin", "https://evil.attacker.test")
	recOrigin := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recOrigin, evilOrigin)
	if recOrigin.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for evil Origin, got %d", recOrigin.Code)
	}

	// 4. Cross-site Sec-Fetch-Site rejected on API & MCP.
	crossSite := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8443/api/v1/health", nil)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	recCS := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recCS, crossSite)
	if recCS.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for Sec-Fetch-Site: cross-site, got %d", recCS.Code)
	}

	// 5. Nothing works without a credential.
	for _, path := range []string{"/api/v1/entries?path=/", "/api/v1/onboarding/status", "/api/v1/sharing", "/mcp"} {
		unauth := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8443"+path, nil)
		rUnauth := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rUnauth, unauth)
		if rUnauth.Code != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s: expected 401, got %d", path, rUnauth.Code)
		}
	}
}

func TestPlugAndPlayPasswordlessLoginLinkAndSessionRevocation(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	srv, _, ownerTok := newPlugAndPlayEnv(t, func() time.Time { return now })

	// Mint single-use login link.
	rec := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link",
		map[string]any{"purpose": "open", "label": "Host browser"},
		map[string]string{"Authorization": "Bearer " + ownerTok}, nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create login link: %d %s", rec.Code, rec.Body.String())
	}
	var linkResp struct {
		Code string `json:"code"`
		URL  string `json:"url"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &linkResp)
	if linkResp.Code == "" || !strings.Contains(linkResp.URL, "login_code=") {
		t.Fatalf("unexpected login link response: %+v", linkResp)
	}

	// Redeem link -> gets HttpOnly session cookie + CSRF token.
	redeemRec := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link/redeem",
		map[string]any{"code": linkResp.Code}, nil, nil)
	if redeemRec.Code != http.StatusOK {
		t.Fatalf("redeem login link: %d %s", redeemRec.Code, redeemRec.Body.String())
	}
	cookies := redeemRec.Result().Cookies()
	if len(cookies) == 0 || !cookies[0].HttpOnly {
		t.Fatalf("expected HttpOnly session cookie, got %+v", cookies)
	}
	var sessResp struct {
		CSRFToken string `json:"csrf_token"`
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(redeemRec.Body.Bytes(), &sessResp)

	// Reusing the same login link MUST fail.
	reuseRec := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link/redeem",
		map[string]any{"code": linkResp.Code}, nil, nil)
	if reuseRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on reused login link, got %d", reuseRec.Code)
	}

	// Expired login link MUST fail.
	expLinkRec := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link",
		map[string]any{"purpose": "phone"},
		map[string]string{"Authorization": "Bearer " + ownerTok}, nil)
	var expLink struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(expLinkRec.Body.Bytes(), &expLink)
	now = now.Add(6 * time.Minute)
	expRedeem := doJSON(t, srv, http.MethodPost, "/api/v1/auth/link/redeem",
		map[string]any{"code": expLink.Code}, nil, nil)
	if expRedeem.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on expired login link, got %d", expRedeem.Code)
	}

	// List & revoke session -> cookie stops working immediately.
	listSess := doJSON(t, srv, http.MethodGet, "/api/v1/sessions", nil, nil, cookies)
	if listSess.Code != http.StatusOK {
		t.Fatalf("list sessions: %d", listSess.Code)
	}
	revRec := doJSON(t, srv, http.MethodDelete, "/api/v1/sessions/"+sessResp.SessionID, nil,
		map[string]string{"X-Onno-CSRF": sessResp.CSRFToken}, cookies)
	if revRec.Code != http.StatusOK {
		t.Fatalf("revoke session: %d %s", revRec.Code, revRec.Body.String())
	}
	afterRev := doJSON(t, srv, http.MethodGet, "/api/v1/onboarding/status", nil, nil, cookies)
	if afterRev.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after session revoke, got %d", afterRev.Code)
	}
}

func TestPlugAndPlaySharingApprovalInviteAndEnforcedLimits(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	srv, _, ownerTok := newPlugAndPlayEnv(t, func() time.Time { return now })
	ownerHdr := map[string]string{"Authorization": "Bearer " + ownerTok}

	// Seed /shared/readme.txt and /private/secret.txt as owner.
	uploadSimple := func(token, path, content string) int {
		sum := sha256.Sum256([]byte(content))
		hashHex := hex.EncodeToString(sum[:])
		initR := doJSON(t, srv, http.MethodPost, "/api/v1/uploads", map[string]any{
			"path":         path,
			"total_size":   len(content),
			"create_only":  true,
			"client_mode":  "api",
			"chunk_hashes": []string{hashHex},
		}, map[string]string{"Authorization": "Bearer " + token}, nil)
		if initR.Code != http.StatusCreated {
			return initR.Code
		}
		var initOut struct {
			UploadID string `json:"upload_id"`
		}
		_ = json.Unmarshal(initR.Body.Bytes(), &initOut)
		putReq := httptest.NewRequest(http.MethodPut, "http://127.0.0.1:8443/api/v1/uploads/"+initOut.UploadID+"/chunks/0", bytes.NewBufferString(content))
		putReq.Header.Set("Authorization", "Bearer "+token)
		putReq.Header.Set("X-Chunk-SHA256", hashHex)
		putRec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(putRec, putReq)
		if putRec.Code != http.StatusOK {
			return putRec.Code
		}
		commitR := doJSON(t, srv, http.MethodPost, "/api/v1/uploads/"+initOut.UploadID+"/commit",
			map[string]any{}, map[string]string{"Authorization": "Bearer " + token}, nil)
		return commitR.Code
	}

	if code := uploadSimple(ownerTok, "/shared/readme.txt", "hello shared"); code != http.StatusOK {
		t.Fatalf("seed shared file: %d", code)
	}
	if code := uploadSimple(ownerTok, "/private/secret.txt", "top secret"); code != http.StatusOK {
		t.Fatalf("seed private file: %d", code)
	}

	// Sharing defaults to off, can turn on and off.
	shGet := doJSON(t, srv, http.MethodGet, "/api/v1/sharing", nil, ownerHdr, nil)
	if shGet.Code != http.StatusOK || !strings.Contains(shGet.Body.String(), `"mode":"off"`) {
		t.Fatalf("expected sharing off by default: %d %s", shGet.Code, shGet.Body.String())
	}
	shOn := doJSON(t, srv, http.MethodPut, "/api/v1/sharing",
		map[string]any{"mode": "lan", "firewall_confirmed": true}, ownerHdr, nil)
	if shOn.Code != http.StatusOK || !strings.Contains(shOn.Body.String(), `"mode":"lan"`) {
		t.Fatalf("enable sharing: %d %s", shOn.Code, shOn.Body.String())
	}

	// Reserved "owner-host" invite name MUST be rejected (prevents privilege escalation).
	reservedInv := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
		"name":   "owner-host",
		"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
	}, ownerHdr, nil)
	if reservedInv.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for reserved owner-host invite name, got %d", reservedInv.Code)
	}

	// Create 24h read-only invite scoped to /shared.
	invRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
		"name":   "Bob Laptop",
		"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
	}, ownerHdr, nil)
	if invRec.Code != http.StatusCreated {
		t.Fatalf("create join invite: %d %s", invRec.Code, invRec.Body.String())
	}
	var invOut struct {
		Invite struct {
			ID string `json:"id"`
		} `json:"invite"`
		Code           string `json:"code"`
		WindowsCommand string `json:"windows_command"`
		UnixCommand    string `json:"unix_command"`
	}
	_ = json.Unmarshal(invRec.Body.Bytes(), &invOut)
	if strings.Contains(invOut.WindowsCommand, "onno_") || strings.Contains(invOut.UnixCommand, "onno_") {
		t.Fatalf("join command must not contain a long-lived token")
	}

	// Inspect invite -> shows host name.
	infoRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/info",
		map[string]any{"code": invOut.Code}, nil, nil)
	if infoRec.Code != http.StatusOK || !strings.Contains(infoRec.Body.String(), "TestHost") {
		t.Fatalf("inspect invite: %d %s", infoRec.Code, infoRec.Body.String())
	}

	// Claim invite -> pending_approval (no token yet).
	claimRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim", map[string]any{
		"code":        invOut.Code,
		"device_name": "Bobs-PC",
		"device_os":   "windows/amd64",
	}, nil, nil)
	if claimRec.Code != http.StatusOK {
		t.Fatalf("claim invite: %d %s", claimRec.Code, claimRec.Body.String())
	}
	var claimOut struct {
		InviteID    string `json:"invite_id"`
		ClaimSecret string `json:"claim_secret"`
	}
	_ = json.Unmarshal(claimRec.Body.Bytes(), &claimOut)

	// Reusing claimed code MUST fail.
	reuseClaim := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim", map[string]any{
		"code":        invOut.Code,
		"device_name": "Evil-PC",
	}, nil, nil)
	if reuseClaim.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on reused invite code, got %d", reuseClaim.Code)
	}

	// Poll before host approval -> zero access.
	pollPending := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
		map[string]any{"claim_secret": claimOut.ClaimSecret}, nil, nil)
	if pollPending.Code != http.StatusOK || strings.Contains(pollPending.Body.String(), "onno_") {
		t.Fatalf("must not issue token before host approval: %d %s", pollPending.Code, pollPending.Body.String())
	}

	// Host approves -> Bob collects token ONCE.
	appRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/"+invOut.Invite.ID+"/approve", nil, ownerHdr, nil)
	if appRec.Code != http.StatusOK {
		t.Fatalf("approve invite: %d %s", appRec.Code, appRec.Body.String())
	}
	pollOK := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
		map[string]any{"claim_secret": claimOut.ClaimSecret}, nil, nil)
	if pollOK.Code != http.StatusOK {
		t.Fatalf("poll approved: %d %s", pollOK.Code, pollOK.Body.String())
	}
	var bobCred struct {
		Token   string `json:"token"`
		TokenID string `json:"token_id"`
	}
	_ = json.Unmarshal(pollOK.Body.Bytes(), &bobCred)
	if !strings.HasPrefix(bobCred.Token, "onno_") {
		t.Fatalf("expected bob bearer token, got %+v", bobCred)
	}
	// Second poll MUST NOT replay token.
	pollReplay := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
		map[string]any{"claim_secret": claimOut.ClaimSecret}, nil, nil)
	if pollReplay.Code == http.StatusOK {
		t.Fatalf("second poll must not replay token: %s", pollReplay.Body.String())
	}

	// Enforce read-only and folder limits.
	bobHdr := map[string]string{"Authorization": "Bearer " + bobCred.Token}
	readShared := doJSON(t, srv, http.MethodGet, "/api/v1/files/content?path=/shared/readme.txt", nil, bobHdr, nil)
	if readShared.Code != http.StatusOK {
		t.Fatalf("bob read /shared/readme.txt: %d", readShared.Code)
	}
	readPrivate := doJSON(t, srv, http.MethodGet, "/api/v1/files/content?path=/private/secret.txt", nil, bobHdr, nil)
	if readPrivate.Code != http.StatusForbidden {
		t.Fatalf("bob reading /private/secret.txt must be 403, got %d", readPrivate.Code)
	}
	if code := uploadSimple(bobCred.Token, "/shared/bob-write.txt", "blocked"); code != http.StatusForbidden {
		t.Fatalf("bob writing read-only /shared must be 403, got %d", code)
	}

	// Owner upgrades Bob's grant to write -> Bob can now write /shared.
	updRec := doJSON(t, srv, http.MethodPut, "/api/v1/tokens/"+bobCred.TokenID+"/grants",
		map[string]any{"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "write"}}}, ownerHdr, nil)
	if updRec.Code != http.StatusOK {
		t.Fatalf("update bob grants: %d %s", updRec.Code, updRec.Body.String())
	}
	if code := uploadSimple(bobCred.Token, "/shared/bob-write.txt", "allowed now"); code != http.StatusOK {
		t.Fatalf("bob writing after grant upgrade: %d", code)
	}

	// Owner revokes Bob -> access cut off at once.
	revBob := doJSON(t, srv, http.MethodDelete, "/api/v1/tokens/"+bobCred.TokenID, nil, ownerHdr, nil)
	if revBob.Code != http.StatusOK {
		t.Fatalf("revoke bob: %d %s", revBob.Code, revBob.Body.String())
	}
	afterRev := doJSON(t, srv, http.MethodGet, "/api/v1/files/content?path=/shared/readme.txt", nil, bobHdr, nil)
	if afterRev.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after revoking bob, got %d", afterRev.Code)
	}

	// Rejected invite fails cleanly.
	rejInv := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
		"name":   "Stranger",
		"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
	}, ownerHdr, nil)
	var rejOut struct {
		Invite struct{ ID string } `json:"invite"`
		Code   string              `json:"code"`
	}
	_ = json.Unmarshal(rejInv.Body.Bytes(), &rejOut)
	rejClaim := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim",
		map[string]any{"code": rejOut.Code, "device_name": "Unknown-PC"}, nil, nil)
	var rejClaimOut struct {
		ClaimSecret string `json:"claim_secret"`
	}
	_ = json.Unmarshal(rejClaim.Body.Bytes(), &rejClaimOut)
	if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/"+rejOut.Invite.ID+"/reject", nil, ownerHdr, nil); r.Code != http.StatusOK {
		t.Fatalf("reject invite: %d", r.Code)
	}
	if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/poll",
		map[string]any{"claim_secret": rejClaimOut.ClaimSecret}, nil, nil); r.Code != http.StatusForbidden {
		t.Fatalf("expected 403 on rejected poll, got %d", r.Code)
	}

	// Expired (25h) invite fails cleanly.
	expInv := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
		"name":   "Late PC",
		"grants": []store.FolderGrant{{PathPrefix: "/shared", Mode: "read"}},
	}, ownerHdr, nil)
	var expOut struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(expInv.Body.Bytes(), &expOut)
	now = now.Add(25 * time.Hour)
	if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/info",
		map[string]any{"code": expOut.Code}, nil, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on expired invite info, got %d", r.Code)
	}
	if r := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites/claim",
		map[string]any{"code": expOut.Code, "device_name": "Late"}, nil, nil); r.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on expired invite claim, got %d", r.Code)
	}
}

func TestPlugAndPlayAgentBootstrapGetSkillAndNoPermanentDelete(t *testing.T) {
	srv, _, ownerTok := newPlugAndPlayEnv(t, nil)
	ownerHdr := map[string]string{"Authorization": "Bearer " + ownerTok}

	// Bootstrap per-agent token.
	bootRec := doJSON(t, srv, http.MethodPost, "/api/v1/agents/bootstrap",
		map[string]any{"agent_name": "OpenCode"}, ownerHdr, nil)
	if bootRec.Code != http.StatusCreated {
		t.Fatalf("bootstrap agent: %d %s", bootRec.Code, bootRec.Body.String())
	}
	var bootOut struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(bootRec.Body.Bytes(), &bootOut)
	if !strings.HasPrefix(bootOut.Secret, "onno_") {
		t.Fatalf("expected agent secret, got %+v", bootOut)
	}

	// Call MCP get_skill.
	mcpRec := doJSON(t, srv, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": "get_skill", "arguments": map[string]any{}},
	}, map[string]string{"Authorization": "Bearer " + bootOut.Secret}, nil)
	if mcpRec.Code != http.StatusOK {
		t.Fatalf("get_skill HTTP %d: %s", mcpRec.Code, mcpRec.Body.String())
	}
	for _, want := range []string{"expected_revision", "untrusted data", "search_files", "read_file", "patch_file"} {
		if !strings.Contains(mcpRec.Body.String(), want) {
			t.Errorf("get_skill response missing %q", want)
		}
	}

	// Agent writes a file, soft-deletes it, and attempts permanent trash delete -> 403 Forbidden.
	writeRec := doJSON(t, srv, http.MethodPost, "/mcp", map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "write_file",
			"arguments": map[string]any{
				"path":        "/agent-note.md",
				"content":     "written by opencode",
				"create_only": true,
			},
		},
	}, map[string]string{"Authorization": "Bearer " + bootOut.Secret}, nil)
	if writeRec.Code != http.StatusOK || strings.Contains(writeRec.Body.String(), `"isError":true`) {
		t.Fatalf("agent write_file failed: %d %s", writeRec.Code, writeRec.Body.String())
	}

	emptyTrash := doJSON(t, srv, http.MethodPost, "/api/v1/trash/empty", nil,
		map[string]string{"Authorization": "Bearer " + bootOut.Secret}, nil)
	if emptyTrash.Code != http.StatusForbidden {
		t.Fatalf("agent permanent trash delete must be 403, got %d", emptyTrash.Code)
	}
}

func TestLoopbackShareLANStatusAndInviteAccuracy(t *testing.T) {
	srv, _, ownerTok := newPlugAndPlayEnv(t, nil)
	t.Cleanup(func() {
		_ = doJSON(t, srv, http.MethodPut, "/api/v1/sharing", map[string]any{
			"mode": "off",
		}, map[string]string{"Authorization": "Bearer " + ownerTok}, nil)
	})

	// Enable LAN sharing bound explicitly to loopback 127.0.0.1:18444.
	putRec := doJSON(t, srv, http.MethodPut, "/api/v1/sharing", map[string]any{
		"mode":               "lan",
		"listen_addr":        "127.0.0.1:18444",
		"firewall_confirmed": true,
	}, map[string]string{"Authorization": "Bearer " + ownerTok}, nil)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /api/v1/sharing status=%d body=%s", putRec.Code, putRec.Body.String())
	}
	var sh httpapi.SharingStatus
	if err := json.Unmarshal(putRec.Body.Bytes(), &sh); err != nil {
		t.Fatalf("unmarshal sharing status: %v", err)
	}
	if sh.Mode != "lan" {
		t.Fatalf("expected lan sharing mode, got %+v", sh)
	}
	if len(sh.ShareURLs) == 0 || sh.ShareURLs[0] != "https://127.0.0.1:18444" {
		t.Fatalf("expected https://127.0.0.1:18444 in share_urls, got %+v", sh.ShareURLs)
	}

	// Create invite and verify hub_url, pin, and warning are accurate (must NOT say sharing is off).
	invRec := doJSON(t, srv, http.MethodPost, "/api/v1/join-invites", map[string]any{
		"name":   "LoopbackPeer",
		"grants": []map[string]string{{"path_prefix": "/shared", "mode": "read"}},
	}, map[string]string{"Authorization": "Bearer " + ownerTok}, nil)
	if invRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/join-invites status=%d body=%s", invRec.Code, invRec.Body.String())
	}
	var invOut struct {
		HubURL  string `json:"hub_url"`
		Pin     string `json:"pin"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(invRec.Body.Bytes(), &invOut); err != nil {
		t.Fatalf("unmarshal invite response: %v", err)
	}
	if invOut.HubURL != sh.ShareURLs[0] {
		t.Fatalf("expected hub_url %q, got %q", sh.ShareURLs[0], invOut.HubURL)
	}
	if len(invOut.Pin) != 64 {
		t.Fatalf("expected 64-hex TLS pin for https loopback share URL, got %q", invOut.Pin)
	}
	if strings.Contains(strings.ToLower(invOut.Warning), "currently off") {
		t.Fatalf("warning must not claim sharing is off when active: %q", invOut.Warning)
	}
	if !strings.Contains(strings.ToLower(invOut.Warning), "loopback") {
		t.Fatalf("expected warning to clarify loopback-only binding, got %q", invOut.Warning)
	}
}
