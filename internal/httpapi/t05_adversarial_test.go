package httpapi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/store"
)

func advMustUploadHTTP(t *testing.T, fix *httpT05Fixture, bearer, path, mode string, expectedRev *int, data []byte) drive.EntryMeta {
	t.Helper()
	status, body := fix.uploadFile(bearer, path, mode, expectedRev, data)
	if status != http.StatusOK {
		t.Fatalf("upload %s status=%d body=%s", path, status, string(body))
	}
	var meta drive.EntryMeta
	if err := json.Unmarshal(body, &meta); err != nil {
		t.Fatalf("unmarshal upload meta %s: %v", path, err)
	}
	return meta
}

func advReadSSE(t *testing.T, r *bufio.Reader) (string, string) {
	t.Helper()
	var evName, evData string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE line: %v", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if line == "" {
			if evName != "" || evData != "" {
				return evName, evData
			}
			continue
		}
		if strings.HasPrefix(line, "event:") {
			evName = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			evData = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
	}
}

func TestHTTPAdversarialT05_PermanentTrashDeleteAdminSessionOnly(t *testing.T) {
	fix := newHTTPT05Fixture(t)

	// Upload and soft-delete two files so trash is non-empty.
	meta1 := advMustUploadHTTP(t, fix, fix.adminToken, "/trash-sec/one.txt", "api", nil, []byte("one"))
	meta2 := advMustUploadHTTP(t, fix, fix.adminToken, "/trash-sec/two.txt", "api", nil, []byte("two"))
	for _, p := range []string{"/trash-sec/one.txt", "/trash-sec/two.txt"} {
		resp := fix.doJSON(http.MethodDelete, "/api/v1/files", map[string]any{"path": p}, fix.adminToken, nil, "")
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("soft-delete %s status=%d", p, resp.StatusCode)
		}
	}

	// Mint admin's own API token and Agent token (admin's device token is fix.adminToken).
	mintAdminTok := func(tokType, label string) string {
		resp := fix.doJSON(http.MethodPost, "/api/v1/tokens", map[string]any{
			"label":         label,
			"token_type":    tokType,
			"actor_type":    "person",
			"actor_name":    "admin",
			"grants":        []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
			"never_expires": true,
		}, "", fix.adminCookie, fix.adminCSRF)
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("mint %s token status=%d", tokType, resp.StatusCode)
		}
		var out struct {
			BearerToken string `json:"bearer_token"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out.BearerToken
	}
	adminAPITok := mintAdminTok(store.TokenTypeAPI, "admin-api")
	adminAgentTok := mintAdminTok(store.TokenTypeAgent, "admin-agent")

	// Create a member web session (with root write grant) to prove member sessions also get 403.
	invResp := fix.doJSON(http.MethodPost, "/api/v1/invites", map[string]any{
		"username_hint": "member-web",
		"grants":        []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "", fix.adminCookie, fix.adminCSRF)
	var invOut struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(invResp.Body).Decode(&invOut)
	_ = invResp.Body.Close()

	accResp := fix.doJSON(http.MethodPost, "/api/v1/invites/accept", map[string]any{
		"token":    invOut.Token,
		"username": "member-web",
		"password": "StrongMemberWeb123!",
	}, "", nil, "")
	var accOut struct {
		CSRFToken string `json:"csrf_token"`
	}
	_ = json.NewDecoder(accResp.Body).Decode(&accOut)
	var memberCookie *http.Cookie
	for _, c := range accResp.Cookies() {
		if c.Name == "onno_session" {
			memberCookie = c
		}
	}
	_ = accResp.Body.Close()

	// ALL bearer tokens (including admin's own device, api, agent tokens) + member web session + admin without CSRF MUST get 403!
	forbiddenCases := []struct {
		name   string
		bearer string
		cookie *http.Cookie
		csrf   string
	}{
		{"admin_device_token", fix.adminToken, nil, ""},
		{"admin_api_token", adminAPITok, nil, ""},
		{"admin_agent_token", adminAgentTok, nil, ""},
		{"member_bearer_token", fix.memberToken, nil, ""},
		{"member_web_session", "", memberCookie, accOut.CSRFToken},
		{"admin_session_missing_csrf", "", fix.adminCookie, ""},
	}
	for _, tc := range forbiddenCases {
		r1 := fix.doJSON(http.MethodDelete, "/api/v1/trash/"+meta1.EntryID, nil, tc.bearer, tc.cookie, tc.csrf)
		_ = r1.Body.Close()
		if r1.StatusCode != http.StatusForbidden {
			t.Fatalf("%s DELETE /api/v1/trash/{id}: want 403, got %d", tc.name, r1.StatusCode)
		}
		r2 := fix.doJSON(http.MethodPost, "/api/v1/trash/empty", nil, tc.bearer, tc.cookie, tc.csrf)
		_ = r2.Body.Close()
		if r2.StatusCode != http.StatusForbidden {
			t.Fatalf("%s POST /api/v1/trash/empty: want 403, got %d", tc.name, r2.StatusCode)
		}
	}

	// Admin web session WITH valid CSRF MUST succeed for both endpoints.
	okDel := fix.doJSON(http.MethodDelete, "/api/v1/trash/"+meta1.EntryID, nil, "", fix.adminCookie, fix.adminCSRF)
	_ = okDel.Body.Close()
	if okDel.StatusCode != http.StatusOK {
		t.Fatalf("admin web session DELETE /api/v1/trash/{id}: want 200, got %d", okDel.StatusCode)
	}

	okEmpty := fix.doJSON(http.MethodPost, "/api/v1/trash/empty", nil, "", fix.adminCookie, fix.adminCSRF)
	defer func() { _ = okEmpty.Body.Close() }()
	if okEmpty.StatusCode != http.StatusOK {
		t.Fatalf("admin web session POST /api/v1/trash/empty: want 200, got %d", okEmpty.StatusCode)
	}
	var emptyOut struct {
		Emptied      bool  `json:"emptied"`
		DeletedCount int64 `json:"deleted_count"`
	}
	_ = json.NewDecoder(okEmpty.Body).Decode(&emptyOut)
	if !emptyOut.Emptied || emptyOut.DeletedCount != 1 {
		t.Fatalf("expected 1 remaining trashed entry (%s) emptied, got %+v", meta2.EntryID, emptyOut)
	}
}

func TestHTTPAdversarialT05_API409DiffAndRestoreOccupied(t *testing.T) {
	fix := newHTTPT05Fixture(t)

	tokResp := fix.doJSON(http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":         "api-409",
		"token_type":    "api",
		"actor_type":    "person",
		"actor_name":    "admin-api",
		"grants":        []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
		"never_expires": true,
	}, "", fix.adminCookie, fix.adminCSRF)
	var tokOut struct {
		BearerToken string `json:"bearer_token"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&tokOut)
	_ = tokResp.Body.Close()

	base := []byte("alpha\nbeta\ngamma\ndelta\nepsilon\n")
	head := []byte("ALPHA\nbeta\ngamma\ndelta\nepsilon\n")
	inc := []byte("alpha\nbeta\ngamma\ndelta\nEPSILON\n")

	advMustUploadHTTP(t, fix, tokOut.BearerToken, "/http-409/note.txt", "api", nil, base)
	r1 := 1
	advMustUploadHTTP(t, fix, tokOut.BearerToken, "/http-409/note.txt", "api", &r1, head)

	// Stale API upload on non-overlapping line 5 MUST return 409 + diff (<= 64 KiB), NEVER auto-merge.
	status, body := fix.uploadFile(tokOut.BearerToken, "/http-409/note.txt", "api", &r1, inc)
	if status != http.StatusConflict {
		t.Fatalf("API stale non-overlapping commit: want 409, got %d (%s)", status, string(body))
	}
	var errEnv struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	_ = json.Unmarshal(body, &errEnv)
	diffStr, _ := errEnv.Error.Details["diff"].(string)
	if diffStr == "" || len(diffStr) > drive.MaxConflictDiffBytes {
		t.Fatalf("expected non-empty diff <= 64 KiB, got len=%d", len(diffStr))
	}

	// Trash restore into occupied path -> 409; force_conflict_copy=true -> 400; target_path -> 200.
	orig := advMustUploadHTTP(t, fix, tokOut.BearerToken, "/http-409/restore.txt", "api", nil, []byte("orig"))
	delResp := fix.doJSON(http.MethodDelete, "/api/v1/files", map[string]any{"path": "/http-409/restore.txt"}, tokOut.BearerToken, nil, "")
	_ = delResp.Body.Close()
	advMustUploadHTTP(t, fix, tokOut.BearerToken, "/http-409/restore.txt", "api", nil, []byte("occupant"))

	r409 := fix.doJSON(http.MethodPost, "/api/v1/files/restore", map[string]any{"entry_id": orig.EntryID}, tokOut.BearerToken, nil, "")
	_ = r409.Body.Close()
	if r409.StatusCode != http.StatusConflict {
		t.Fatalf("restore into occupied path: want 409, got %d", r409.StatusCode)
	}
	r400 := fix.doJSON(http.MethodPost, "/api/v1/files/restore", map[string]any{"entry_id": orig.EntryID, "force_conflict_copy": true}, tokOut.BearerToken, nil, "")
	_ = r400.Body.Close()
	if r400.StatusCode != http.StatusBadRequest {
		t.Fatalf("restore with force_conflict_copy=true: want 400, got %d", r400.StatusCode)
	}
	r200 := fix.doJSON(http.MethodPost, "/api/v1/files/restore", map[string]any{"entry_id": orig.EntryID, "target_path": "/http-409/restored.txt"}, tokOut.BearerToken, nil, "")
	_ = r200.Body.Close()
	if r200.StatusCode != http.StatusOK {
		t.Fatalf("restore with target_path: want 200, got %d", r200.StatusCode)
	}
}

func TestHTTPAdversarialT05_SearchInjectionAndPrefixIsolation(t *testing.T) {
	fix := newHTTPT05Fixture(t)

	for i := 1; i <= 5; i++ {
		advMustUploadHTTP(t, fix, fix.adminToken, fmt.Sprintf("/secret/f%d.txt", i), "api", nil, []byte("httpneedle httpneedle secret"))
	}
	for i := 1; i <= 2; i++ {
		advMustUploadHTTP(t, fix, fix.adminToken, fmt.Sprintf("/public/f%d.txt", i), "api", nil, []byte("httpneedle public"))
	}
	advMustUploadHTTP(t, fix, fix.adminToken, "/docs/ok.txt", "api", nil, []byte("docsprefix xy"))
	advMustUploadHTTP(t, fix, fix.adminToken, "/docs-private/secret.txt", "api", nil, []byte("docsprefix xy"))

	if err := fix.srv.Drive().Indexer().WaitIdle(context.Background()); err != nil {
		t.Fatalf("WaitIdle: %v", err)
	}

	// 1. FTS5 syntax injection over HTTP -> NEVER 500!
	badQueries := []string{`"`, `""`, `"""`, `*`, `OR`, `NEAR`, `(`, `)`, `-`, `:`, `%`, `_`, `"a" OR (b* -c:d) NEAR/3 %_`}
	for _, q := range badQueries {
		resp := fix.doJSON(http.MethodGet, "/api/v1/search?q="+url.QueryEscape(q), nil, fix.adminToken, nil, "")
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("HTTP search %q returned status=%d body=%s", q, resp.StatusCode, string(body))
		}
	}

	// 2. Member with /public grant asking limit=2 MUST get both /public files on page 1, zero /secret leakage.
	resp := fix.doJSON(http.MethodGet, "/api/v1/search?q=httpneedle&limit=2", nil, fix.memberToken, nil, "")
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("member search status=%d", resp.StatusCode)
	}
	var sOut drive.SearchResult
	_ = json.NewDecoder(resp.Body).Decode(&sOut)
	if len(sOut.Results) != 2 || sOut.NextCursor != "" {
		t.Fatalf("expected 2 /public results with empty next_cursor, got len=%d next=%q", len(sOut.Results), sOut.NextCursor)
	}
	for _, r := range sOut.Results {
		if !strings.HasPrefix(r.PathNFC, "/public/") {
			t.Fatalf("leaked restricted hit: %s", r.PathNFC)
		}
	}

	// 3. /docs grant MUST NOT match /docs-private/secret.txt!
	tokResp := fix.doJSON(http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":         "docs-http",
		"token_type":    "api",
		"actor_type":    "agent",
		"actor_name":    "docs-agent",
		"grants":        []store.FolderGrant{{PathPrefix: "/docs", Mode: store.ModeRead}},
		"never_expires": true,
	}, "", fix.adminCookie, fix.adminCSRF)
	var tokOut struct {
		BearerToken string `json:"bearer_token"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&tokOut)
	_ = tokResp.Body.Close()

	for _, q := range []string{"docsprefix", "xy"} {
		r := fix.doJSON(http.MethodGet, "/api/v1/search?q="+url.QueryEscape(q), nil, tokOut.BearerToken, nil, "")
		var out drive.SearchResult
		_ = json.NewDecoder(r.Body).Decode(&out)
		_ = r.Body.Close()
		if len(out.Results) != 1 || out.Results[0].PathNFC != "/docs/ok.txt" {
			t.Fatalf("HTTP prefix collision for %q: want only /docs/ok.txt, got %+v", q, out.Results)
		}
	}
}

func TestHTTPAdversarialT05_SSEScopeRevocationDisableAndResync(t *testing.T) {
	fix := newHTTPT05Fixture(t)

	// Mint /docs-scoped token to verify SSE never emits /docs-private or /secret events.
	tokResp := fix.doJSON(http.MethodPost, "/api/v1/tokens", map[string]any{
		"label":         "sse-docs",
		"token_type":    "device",
		"actor_type":    "person",
		"actor_name":    "admin",
		"device_name":   "docs-laptop",
		"grants":        []store.FolderGrant{{PathPrefix: "/docs", Mode: store.ModeRead}},
		"never_expires": true,
	}, "", fix.adminCookie, fix.adminCSRF)
	var docsTok struct {
		Token       struct{ ID string `json:"id"` } `json:"token"`
		BearerToken string                         `json:"bearer_token"`
	}
	_ = json.NewDecoder(tokResp.Body).Decode(&docsTok)
	_ = tokResp.Body.Close()

	// 1. Open SSE stream for /docs token.
	ctx1, cancel1 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel1()
	req1, _ := http.NewRequestWithContext(ctx1, http.MethodGet, fix.ts.URL+"/api/v1/events", nil)
	req1.Header.Set("Authorization", "Bearer "+docsTok.BearerToken)
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("open SSE 1: %v", err)
	}
	defer func() { _ = resp1.Body.Close() }()
	reader1 := bufio.NewReader(resp1.Body)
	if evName, _ := advReadSSE(t, reader1); evName != "connected" {
		t.Fatalf("expected connected event, got %q", evName)
	}

	// Publish out-of-scope writes (/docs-private and /secret) followed by in-scope write (/docs).
	advMustUploadHTTP(t, fix, fix.adminToken, "/docs-private/leak.txt", "api", nil, []byte("secret"))
	advMustUploadHTTP(t, fix, fix.adminToken, "/secret/leak.txt", "api", nil, []byte("secret"))
	advMustUploadHTTP(t, fix, fix.adminToken, "/docs/allowed.txt", "api", nil, []byte("ok"))

	evName, evData := advReadSSE(t, reader1)
	if evName != "change" || !strings.Contains(evData, "/docs/allowed.txt") {
		t.Fatalf("SSE scope violation or missed event: name=%q data=%q", evName, evData)
	}
	if strings.Contains(evData, "leak.txt") {
		t.Fatalf("SSE leaked out-of-scope event: %s", evData)
	}

	// 2. Revoking the token MUST terminate the live SSE stream immediately!
	closedCh := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, reader1)
		closedCh <- err
	}()
	revResp := fix.doJSON(http.MethodDelete, "/api/v1/tokens/"+docsTok.Token.ID, nil, "", fix.adminCookie, fix.adminCSRF)
	_ = revResp.Body.Close()
	if revResp.StatusCode != http.StatusOK {
		t.Fatalf("revoke docsTok status=%d", revResp.StatusCode)
	}
	select {
	case <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("SSE stream did not terminate immediately on token revocation")
	}

	// 3. Disabling the user MUST terminate their live SSE stream immediately!
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	req2, _ := http.NewRequestWithContext(ctx2, http.MethodGet, fix.ts.URL+"/api/v1/events", nil)
	req2.Header.Set("Authorization", "Bearer "+fix.memberToken)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("open SSE 2: %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	reader2 := bufio.NewReader(resp2.Body)
	if evName, _ := advReadSSE(t, reader2); evName != "connected" {
		t.Fatalf("expected connected event for member, got %q", evName)
	}
	closedCh2 := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, reader2)
		closedCh2 <- err
	}()

	disResp := fix.doJSON(http.MethodPost, "/api/v1/admin/users/"+fix.memberID+"/disable", map[string]any{"disabled": true}, "", fix.adminCookie, fix.adminCSRF)
	_ = disResp.Body.Close()
	if disResp.StatusCode != http.StatusOK {
		t.Fatalf("disable member status=%d", disResp.StatusCode)
	}
	select {
	case <-closedCh2:
	case <-time.After(2 * time.Second):
		t.Fatalf("SSE stream did not terminate immediately on user disable")
	}

	// 4. Instance ID rotation (simulating restore) -> GET /changes returns 410 Gone, GET /events emits resync_required.
	metaBefore, err := fix.store.GetHubMeta(context.Background())
	if err != nil {
		t.Fatalf("GetHubMeta: %v", err)
	}
	if _, err := fix.store.RotateInstanceID(context.Background()); err != nil {
		t.Fatalf("RotateInstanceID: %v", err)
	}

	chgResp := fix.doJSON(http.MethodGet, "/api/v1/changes?since=0&instance_id="+metaBefore.InstanceID, nil, fix.adminToken, nil, "")
	_ = chgResp.Body.Close()
	if chgResp.StatusCode != http.StatusGone {
		t.Fatalf("GET /changes with old instance_id: want 410 Gone, got %d", chgResp.StatusCode)
	}

	ctx3, cancel3 := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel3()
	req3, _ := http.NewRequestWithContext(ctx3, http.MethodGet, fix.ts.URL+"/api/v1/events?since=0&instance_id="+metaBefore.InstanceID, nil)
	req3.Header.Set("Authorization", "Bearer "+fix.adminToken)
	resp3, err := http.DefaultClient.Do(req3)
	if err != nil {
		t.Fatalf("open SSE 3: %v", err)
	}
	defer func() { _ = resp3.Body.Close() }()
	reader3 := bufio.NewReader(resp3.Body)
	if evName, _ := advReadSSE(t, reader3); evName != "resync_required" {
		t.Fatalf("GET /events with old instance_id: want event: resync_required, got %q", evName)
	}
}
