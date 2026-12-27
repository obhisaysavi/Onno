package mcp_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/mcp"
	"github.com/onno-drive/onno/internal/store"
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock(t time.Time) *fakeClock {
	return &fakeClock{now: t.UTC()}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type testEnv struct {
	t          *testing.T
	dir        string
	clock      *fakeClock
	store      *store.Store
	auth       *auth.Service
	server     *httpapi.Server
	httpSrv    *httptest.Server
	adminUser  *store.User
	adminToken string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	clk := newFakeClock(time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC))

	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}

	authSvc := auth.NewService(st, auth.Options{
		MaxConcurrentHashes: 2,
		Clock:               clk.Now,
	})
	setupCode, needed, err := authSvc.InitSetupCode(ctx)
	if err != nil || !needed {
		_ = st.Close()
		t.Fatalf("init setup code: needed=%v err=%v", needed, err)
	}
	adminUser, _, err := authSvc.SetupAdmin(ctx, setupCode, "admin", "correct-horse-battery-staple", "127.0.0.1")
	if err != nil {
		_ = st.Close()
		t.Fatalf("setup admin: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           "0.1.0-test",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dir,
		AllowInsecureHTTP: true,
		Clock:             clk.Now,
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("new server: %v", err)
	}

	httpSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		httpSrv.Close()
		srv.Drive().Close()
		_ = st.Close()
	})

	adminPrincipal := &auth.Principal{User: *adminUser, IsSession: true}
	_, rawToken, err := authSvc.CreateToken(ctx, adminPrincipal, auth.CreateTokenRequest{
		Label:     "agent-full",
		TokenType: store.TokenTypeAgent,
		ActorType: store.ActorTypeAgent,
		ActorName: "claude-code",
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create admin agent token: %v", err)
	}

	return &testEnv{
		t:          t,
		dir:        dir,
		clock:      clk,
		store:      st,
		auth:       authSvc,
		server:     srv,
		httpSrv:    httpSrv,
		adminUser:  adminUser,
		adminToken: rawToken,
	}
}

func (e *testEnv) postMCP(token string, body any) (int, http.Header, []byte) {
	e.t.Helper()
	var raw []byte
	switch v := body.(type) {
	case string:
		raw = []byte(v)
	default:
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			e.t.Fatalf("marshal body: %v", err)
		}
	}
	req, err := http.NewRequest(http.MethodPost, e.httpSrv.URL+"/mcp", bytes.NewReader(raw))
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("post /mcp: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read response: %v", err)
	}
	return resp.StatusCode, resp.Header.Clone(), data
}

func (e *testEnv) callToolHTTP(token, toolName string, args map[string]any) (mcp.CallToolResult, map[string]any) {
	e.t.Helper()
	status, _, data := e.postMCP(token, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})
	if status != http.StatusOK {
		e.t.Fatalf("tool %s: unexpected HTTP %d: %s", toolName, status, string(data))
	}
	var rpcResp struct {
		JSONRPC string            `json:"jsonrpc"`
		Result  mcp.CallToolResult `json:"result"`
		Error   *mcp.JSONRPCError  `json:"error"`
	}
	if err := json.Unmarshal(data, &rpcResp); err != nil {
		e.t.Fatalf("unmarshal rpc response for %s: %v (raw=%s)", toolName, err, string(data))
	}
	if rpcResp.Error != nil {
		e.t.Fatalf("tool %s returned jsonrpc error %+v", toolName, rpcResp.Error)
	}
	if len(rpcResp.Result.Content) == 0 {
		e.t.Fatalf("tool %s returned empty content", toolName)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(rpcResp.Result.Content[0].Text), &parsed); err != nil {
		e.t.Fatalf("tool %s content not JSON: %v (text=%s)", toolName, err, rpcResp.Result.Content[0].Text)
	}
	return rpcResp.Result, parsed
}

func assertToolError(t *testing.T, res mcp.CallToolResult, payload map[string]any, wantStatus int, wantCode string) map[string]any {
	t.Helper()
	if !res.IsError {
		t.Fatalf("expected isError=true, got success: %+v", payload)
	}
	errObj, ok := payload["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error object in %+v", payload)
	}
	if int(errObj["status"].(float64)) != wantStatus {
		t.Fatalf("got status %v, want %d (payload=%+v)", errObj["status"], wantStatus, payload)
	}
	if wantCode != "" && errObj["code"].(string) != wantCode {
		t.Fatalf("got code %q, want %q (payload=%+v)", errObj["code"], wantCode, payload)
	}
	return errObj
}

func TestMCPProtocolAndPromptInjectionWarnings(t *testing.T) {
	env := newTestEnv(t)

	// Unauthenticated request must return 401.
	status, _, _ := env.postMCP("", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if status != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", status)
	}

	// initialize
	status, hdr, body := env.postMCP(env.adminToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": mcp.ProtocolVersion,
			"clientInfo":      map[string]any{"name": "test-client", "version": "1.0"},
		},
	})
	if status != http.StatusOK {
		t.Fatalf("initialize failed: HTTP %d: %s", status, string(body))
	}
	if hdr.Get("Mcp-Session-Id") == "" {
		t.Fatalf("expected Mcp-Session-Id header from initialize")
	}

	// notifications/initialized -> 202 Accepted
	status, _, _ = env.postMCP(env.adminToken, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	})
	if status != http.StatusAccepted {
		t.Fatalf("notifications/initialized: got HTTP %d, want 202", status)
	}

	// ping
	status, _, _ = env.postMCP(env.adminToken, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "ping"})
	if status != http.StatusOK {
		t.Fatalf("ping failed: HTTP %d", status)
	}

	// tools/list -> verify all 11 tools and verbatim prompt-injection warning in EVERY tool description.
	status, _, body = env.postMCP(env.adminToken, map[string]any{"jsonrpc": "2.0", "id": 3, "method": "tools/list"})
	if status != http.StatusOK {
		t.Fatalf("tools/list failed: HTTP %d: %s", status, string(body))
	}
	var listResp struct {
		Result mcp.ListToolsResult `json:"result"`
	}
	if err := json.Unmarshal(body, &listResp); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	expectedTools := map[string]bool{
		"get_skill": false, "list_dir": false, "read_file": false, "write_file": false, "patch_file": false,
		"move_file": false, "delete_file": false, "search_files": false, "file_history": false,
		"restore_version": false, "list_conflicts": false, "resolve_conflict": false,
	}
	if len(listResp.Result.Tools) != len(expectedTools) {
		t.Fatalf("expected %d tools, got %d", len(expectedTools), len(listResp.Result.Tools))
	}
	for _, tool := range listResp.Result.Tools {
		if _, ok := expectedTools[tool.Name]; !ok {
			t.Fatalf("unexpected tool %q", tool.Name)
		}
		expectedTools[tool.Name] = true
		if !strings.Contains(tool.Description, mcp.UntrustedDataWarning) {
			t.Fatalf("tool %q description missing verbatim prompt-injection warning: %q", tool.Name, tool.Description)
		}
	}
	for name, seen := range expectedTools {
		if !seen {
			t.Fatalf("missing expected tool %q", name)
		}
	}
}

func TestAll11ToolsOverStreamableHTTP(t *testing.T) {
	env := newTestEnv(t)

	// 1. write_file: requires expected_revision OR create_only
	res, payload := env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":    "/work/notes/research.md",
		"content": "line1\nline2\nline3\n",
	})
	assertToolError(t, res, payload, http.StatusBadRequest, "invalid_request")

	// 1b. write_file create_only auto-creates missing parent folders
	res, payload = env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":        "/work/notes/research.md",
		"content":     "alpha\nbeta\ngamma\n",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("write_file create_only failed: %+v", payload)
	}
	if int(payload["revision"].(float64)) != 1 {
		t.Fatalf("expected rev 1, got %v", payload["revision"])
	}
	entryID := payload["entry_id"].(string)

	// 1c. create_only collision returns 409
	res, payload = env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":        "/work/notes/research.md",
		"content":     "overwrite",
		"create_only": true,
	})
	assertToolError(t, res, payload, http.StatusConflict, "conflict")

	// 1d. > 4 MiB inline write rejected with 413
	tooBig := strings.Repeat("A", mcp.MaxInlineWriteBytes+1)
	res, payload = env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":        "/work/notes/huge.txt",
		"content":     tooBig,
		"create_only": true,
	})
	assertToolError(t, res, payload, http.StatusRequestEntityTooLarge, "file_too_large")

	// 2. patch_file: fails on 0 matches and >1 matches
	res, payload = env.callToolHTTP(env.adminToken, "patch_file", map[string]any{
		"path":              "/work/notes/research.md",
		"search":            "does-not-exist",
		"replace":           "x",
		"expected_revision": 1,
	})
	assertToolError(t, res, payload, http.StatusBadRequest, "patch_no_match")

	res, payload = env.callToolHTTP(env.adminToken, "patch_file", map[string]any{
		"path":              "/work/notes/research.md",
		"search":            "a",
		"replace":           "X",
		"expected_revision": 1,
	})
	assertToolError(t, res, payload, http.StatusBadRequest, "patch_multiple_matches")

	// 2b. patch_file exact-once succeeds -> rev 2
	res, payload = env.callToolHTTP(env.adminToken, "patch_file", map[string]any{
		"path":              "/work/notes/research.md",
		"search":            "beta",
		"replace":           "BETA_UPDATED",
		"expected_revision": 1,
	})
	if res.IsError || int(payload["revision"].(float64)) != 2 {
		t.Fatalf("patch_file failed: isError=%v payload=%+v", res.IsError, payload)
	}

	// 2c. patch_file stale expected_revision -> 409 + diff (never auto-merges)
	res, payload = env.callToolHTTP(env.adminToken, "patch_file", map[string]any{
		"path":              "/work/notes/research.md",
		"search":            "gamma",
		"replace":           "GAMMA",
		"expected_revision": 1,
	})
	errObj := assertToolError(t, res, payload, http.StatusConflict, "conflict")
	details := errObj["details"].(map[string]any)
	if int(details["current_revision"].(float64)) != 2 {
		t.Fatalf("expected current_revision=2, got %+v", details)
	}
	if details["diff"] == "" {
		t.Fatalf("expected diff in 409 conflict details, got %+v", details)
	}

	// 3. write_file stale revision -> 409 + diff; then force_conflict_copy=true creates conflict entry
	res, payload = env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":              "/work/notes/research.md",
		"content":           "stale write\n",
		"expected_revision": 1,
	})
	errObj = assertToolError(t, res, payload, http.StatusConflict, "conflict")
	if errObj["details"].(map[string]any)["diff"] == "" {
		t.Fatalf("expected diff in write_file 409 conflict")
	}

	res, payload = env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":                "/work/notes/research.md",
		"content":             "forced conflict copy\n",
		"expected_revision":   1,
		"force_conflict_copy": true,
	})
	if res.IsError || !payload["is_conflict"].(bool) {
		t.Fatalf("expected conflict copy with is_conflict=true, got isError=%v payload=%+v", res.IsError, payload)
	}
	conflictPath := payload["path_nfc"].(string)

	// 4. list_conflicts & 5. resolve_conflict
	res, payload = env.callToolHTTP(env.adminToken, "list_conflicts", map[string]any{"path_prefix": "/work"})
	if res.IsError {
		t.Fatalf("list_conflicts failed: %+v", payload)
	}
	entries := payload["entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("expected 1 conflict entry, got %d", len(entries))
	}

	res, payload = env.callToolHTTP(env.adminToken, "resolve_conflict", map[string]any{"path": conflictPath})
	if res.IsError || payload["is_conflict"].(bool) {
		t.Fatalf("resolve_conflict failed: isError=%v payload=%+v", res.IsError, payload)
	}

	res, payload = env.callToolHTTP(env.adminToken, "list_conflicts", map[string]any{"path_prefix": "/work"})
	if res.IsError || len(payload["entries"].([]any)) != 0 {
		t.Fatalf("expected 0 conflicts after resolve, got %+v", payload)
	}

	// 6. read_file: text, line range, revision=1, 256 KiB cap, and binary guard (<=1MiB vs >1MiB)
	res, payload = env.callToolHTTP(env.adminToken, "read_file", map[string]any{
		"path":       "/work/notes/research.md",
		"start_line": 2,
		"end_line":   2,
	})
	if res.IsError || payload["content"].(string) != "BETA_UPDATED\n" {
		t.Fatalf("read_file line range failed: %+v", payload)
	}

	res, payload = env.callToolHTTP(env.adminToken, "read_file", map[string]any{
		"path":     "/work/notes/research.md",
		"revision": 1,
	})
	if res.IsError || !strings.Contains(payload["content"].(string), "beta") {
		t.Fatalf("read_file rev 1 failed: %+v", payload)
	}

	// 300 KiB text file -> read_file clamps to 256 KiB with truncated=true + next_offset_bytes
	largeText := strings.Repeat("0123456789abcdef", 19*1024) // 304 KiB
	res, payload = env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":        "/work/notes/large.txt",
		"content":     largeText,
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("write large.txt failed: %+v", payload)
	}
	res, payload = env.callToolHTTP(env.adminToken, "read_file", map[string]any{
		"path":      "/work/notes/large.txt",
		"max_bytes": 500000, // exceeds 256 KiB, must be clamped
	})
	if res.IsError {
		t.Fatalf("read large.txt failed: %+v", payload)
	}
	if len(payload["content"].(string)) != mcp.MaxReadResponseBytes || !payload["truncated"].(bool) {
		t.Fatalf("expected 256 KiB clamped truncated read, got len=%d truncated=%v", len(payload["content"].(string)), payload["truncated"])
	}
	nextOff := int64(payload["next_offset_bytes"].(float64))
	if nextOff != mcp.MaxReadResponseBytes {
		t.Fatalf("expected next_offset_bytes=%d, got %d", mcp.MaxReadResponseBytes, nextOff)
	}
	res, payload = env.callToolHTTP(env.adminToken, "read_file", map[string]any{
		"path":         "/work/notes/large.txt",
		"offset_bytes": nextOff,
	})
	if res.IsError || payload["truncated"].(bool) || len(payload["content"].(string)) != len(largeText)-mcp.MaxReadResponseBytes {
		t.Fatalf("second chunk read failed: %+v", payload)
	}

	// Binary file <= 1 MiB and > 1 MiB
	smallBin := append([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0x00}, bytes.Repeat([]byte{0xFF, 0x00}, 64)...)
	uploadRawViaDrive(t, env, "/work/notes/icon.png", smallBin)

	res, payload = env.callToolHTTP(env.adminToken, "read_file", map[string]any{"path": "/work/notes/icon.png"})
	if res.IsError || !payload["is_binary"].(bool) {
		t.Fatalf("expected binary metadata response, got %+v", payload)
	}
	if _, hasContent := payload["content"]; hasContent {
		t.Fatalf("binary read without encoding=base64 must not dump raw bytes")
	}

	res, payload = env.callToolHTTP(env.adminToken, "read_file", map[string]any{
		"path":     "/work/notes/icon.png",
		"encoding": "base64",
	})
	if res.IsError {
		t.Fatalf("binary base64 read <=1MiB failed: %+v", payload)
	}
	decoded, err := base64.StdEncoding.DecodeString(payload["content"].(string))
	if err != nil || !bytes.Equal(decoded, smallBin) {
		t.Fatalf("base64 content mismatch")
	}

	bigBin := bytes.Repeat([]byte{0x00, 0xFE, 0xED, 0xFA}, (mcp.MaxBinaryBase64Bytes/4)+10)
	uploadRawViaDrive(t, env, "/work/notes/big.bin", bigBin)
	res, payload = env.callToolHTTP(env.adminToken, "read_file", map[string]any{
		"path":     "/work/notes/big.bin",
		"encoding": "base64",
	})
	assertToolError(t, res, payload, http.StatusRequestEntityTooLarge, "file_too_large")

	// 7. list_dir with pagination (limit=2)
	res, payload = env.callToolHTTP(env.adminToken, "list_dir", map[string]any{
		"path":  "/work/notes",
		"limit": 2,
	})
	if res.IsError || len(payload["entries"].([]any)) != 2 || payload["next_cursor"].(string) == "" {
		t.Fatalf("list_dir page 1 failed: %+v", payload)
	}
	cursor := payload["next_cursor"].(string)
	res, payload = env.callToolHTTP(env.adminToken, "list_dir", map[string]any{
		"path":   "/work/notes",
		"cursor": cursor,
		"limit":  2,
	})
	if res.IsError || len(payload["entries"].([]any)) == 0 {
		t.Fatalf("list_dir page 2 failed: %+v", payload)
	}

	// 8. search_files (wait briefly for async FTS5 indexer)
	deadline := time.Now().Add(3 * time.Second)
	foundSearch := false
	for time.Now().Before(deadline) {
		res, payload = env.callToolHTTP(env.adminToken, "search_files", map[string]any{
			"query":       "BETA_UPDATED",
			"path_prefix": "/work",
		})
		if !res.IsError && len(payload["results"].([]any)) > 0 {
			foundSearch = true
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !foundSearch {
		t.Fatalf("search_files did not find BETA_UPDATED")
	}

	// 9. file_history
	res, payload = env.callToolHTTP(env.adminToken, "file_history", map[string]any{
		"path": "/work/notes/research.md",
	})
	if res.IsError || len(payload["revisions"].([]any)) != 2 {
		t.Fatalf("expected 2 revisions in file_history, got %+v", payload)
	}

	// 10. move_file (stale -> 409, valid -> succeeds)
	res, payload = env.callToolHTTP(env.adminToken, "move_file", map[string]any{
		"source_path":       "/work/notes/research.md",
		"dest_path":         "/work/notes/research-moved.md",
		"expected_revision": 1,
	})
	assertToolError(t, res, payload, http.StatusConflict, "conflict")

	res, payload = env.callToolHTTP(env.adminToken, "move_file", map[string]any{
		"source_path":       "/work/notes/research.md",
		"dest_path":         "/work/notes/research-moved.md",
		"expected_revision": 2,
	})
	if res.IsError || payload["path_nfc"].(string) != "/work/notes/research-moved.md" {
		t.Fatalf("move_file failed: %+v", payload)
	}

	// 11. delete_file & restore_version (both live revision restore & trash restore + 409 occupied)
	res, payload = env.callToolHTTP(env.adminToken, "restore_version", map[string]any{
		"path":              "/work/notes/research-moved.md",
		"target_revision":   1,
		"expected_revision": 2,
	})
	if res.IsError || int(payload["revision"].(float64)) != 3 {
		t.Fatalf("live restore_version failed: %+v", payload)
	}

	res, payload = env.callToolHTTP(env.adminToken, "delete_file", map[string]any{
		"path":              "/work/notes/research-moved.md",
		"expected_revision": 2,
	})
	assertToolError(t, res, payload, http.StatusConflict, "conflict")

	res, payload = env.callToolHTTP(env.adminToken, "delete_file", map[string]any{
		"path":              "/work/notes/research-moved.md",
		"expected_revision": 3,
	})
	if res.IsError || !payload["deleted"].(bool) {
		t.Fatalf("delete_file failed: %+v", payload)
	}

	// Create a new file occupying /work/notes/research-moved.md to verify 409 on trash restore unless target_path set.
	res, payload = env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":        "/work/notes/research-moved.md",
		"content":     "occupier\n",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("write occupier failed: %+v", payload)
	}

	res, payload = env.callToolHTTP(env.adminToken, "restore_version", map[string]any{
		"path":            "/work/notes/research-moved.md",
		"entry_id":        entryID,
		"target_revision": 3,
	})
	assertToolError(t, res, payload, http.StatusConflict, "conflict")

	res, payload = env.callToolHTTP(env.adminToken, "restore_version", map[string]any{
		"path":            "/work/notes/research-moved.md",
		"entry_id":        entryID,
		"target_revision": 3,
		"target_path":     "/work/notes/research-restored.md",
	})
	if res.IsError || payload["path_nfc"].(string) != "/work/notes/research-restored.md" {
		t.Fatalf("trash restore_version with target_path failed: %+v", payload)
	}
}

func TestScopedOneHourTokenIsolationAndExpiry(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Seed a secret file outside /jobs/run-42 and an input file inside /jobs/run-42.
	res, _ := env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":        "/secret/credentials.txt",
		"content":     "needle-top-secret-value\n",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("seed secret failed")
	}
	res, _ = env.callToolHTTP(env.adminToken, "write_file", map[string]any{
		"path":        "/jobs/run-42/input.txt",
		"content":     "needle-allowed-input\n",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("seed input failed")
	}

	// Create 1-hour scoped agent token for /jobs/run-42 (Scenario 3).
	ttl := time.Hour
	adminPrincipal := &auth.Principal{User: *env.adminUser, IsSession: true}
	_, scopedTok, err := env.auth.CreateToken(ctx, adminPrincipal, auth.CreateTokenRequest{
		Label:     "sandbox-run-42",
		TokenType: store.TokenTypeAgent,
		ActorType: store.ActorTypeAgent,
		ActorName: "cloud-sandbox",
		TTL:       &ttl,
		Grants:    []store.FolderGrant{{PathPrefix: "/jobs/run-42", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create scoped token: %v", err)
	}

	// Allowed inside /jobs/run-42: read, write, list, search.
	res, payload := env.callToolHTTP(scopedTok, "read_file", map[string]any{"path": "/jobs/run-42/input.txt"})
	if res.IsError || !strings.Contains(payload["content"].(string), "needle-allowed-input") {
		t.Fatalf("scoped read inside /jobs/run-42 failed: %+v", payload)
	}
	res, payload = env.callToolHTTP(scopedTok, "write_file", map[string]any{
		"path":        "/jobs/run-42/output/result.md",
		"content":     "done\n",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("scoped write inside /jobs/run-42 failed: %+v", payload)
	}

	// Denied outside /jobs/run-42.
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"list_dir", map[string]any{"path": "/"}},
		{"list_dir", map[string]any{"path": "/secret"}},
		{"read_file", map[string]any{"path": "/secret/credentials.txt"}},
		{"write_file", map[string]any{"path": "/secret/pwn.txt", "content": "x", "create_only": true}},
		{"move_file", map[string]any{"source_path": "/jobs/run-42/input.txt", "dest_path": "/secret/exfil.txt", "expected_revision": 1}},
	} {
		r, p := env.callToolHTTP(scopedTok, tc.tool, tc.args)
		assertToolError(t, r, p, http.StatusForbidden, "forbidden")
	}

	// Search must NEVER return /secret/credentials.txt.
	time.Sleep(100 * time.Millisecond)
	res, payload = env.callToolHTTP(scopedTok, "search_files", map[string]any{"query": "needle"})
	if res.IsError {
		t.Fatalf("scoped search failed: %+v", payload)
	}
	for _, item := range payload["results"].([]any) {
		p := item.(map[string]any)["path_nfc"].(string)
		if !strings.HasPrefix(p, "/jobs/run-42/") {
			t.Fatalf("scoped search leaked out-of-scope path %q", p)
		}
	}

	// Advance clock past 1 hour -> token immediately rejected with 401.
	env.clock.Advance(61 * time.Minute)
	status, _, _ := env.postMCP(scopedTok, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "ping"})
	if status != http.StatusUnauthorized {
		t.Fatalf("expected 401 after 1h expiry, got %d", status)
	}
}

func TestMCPSSEStreamImmediateTerminationOnRevokeAndExpiry(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	adminPrincipal := &auth.Principal{User: *env.adminUser, IsSession: true}

	// 1. Revocation closes live GET /mcp SSE stream immediately.
	tokMeta, rawTok, err := env.auth.CreateToken(ctx, adminPrincipal, auth.CreateTokenRequest{
		Label:     "sse-revoke-test",
		TokenType: store.TokenTypeAgent,
		ActorType: store.ActorTypeAgent,
		ActorName: "sse-agent",
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeRead}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	req, _ := http.NewRequest(http.MethodGet, env.httpSrv.URL+"/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+rawTok)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /mcp: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for GET /mcp SSE, got %d", resp.StatusCode)
	}
	br := bufio.NewReader(resp.Body)
	line, err := br.ReadString('\n')
	if err != nil || !strings.Contains(line, "connected") {
		t.Fatalf("expected initial connected comment, got %q err=%v", line, err)
	}

	closedCh := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, br)
		_ = resp.Body.Close()
		close(closedCh)
	}()

	if err := env.auth.RevokeToken(ctx, adminPrincipal, tokMeta.ID, "127.0.0.1"); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	select {
	case <-closedCh:
	case <-time.After(2 * time.Second):
		t.Fatalf("SSE stream did not close immediately upon token revocation")
	}

	// 2. Short TTL expiry closes live GET /mcp SSE stream immediately.
	shortTTL := 150 * time.Millisecond
	_, expTok, err := env.auth.CreateToken(ctx, adminPrincipal, auth.CreateTokenRequest{
		Label:     "sse-expiry-test",
		TokenType: store.TokenTypeAgent,
		ActorType: store.ActorTypeAgent,
		ActorName: "sse-agent-exp",
		TTL:       &shortTTL,
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeRead}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create short-ttl token: %v", err)
	}
	req2, _ := http.NewRequest(http.MethodGet, env.httpSrv.URL+"/mcp", nil)
	req2.Header.Set("Authorization", "Bearer "+expTok)
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("GET /mcp (expiry): %v", err)
	}
	defer func() { _ = resp2.Body.Close() }()
	closedCh2 := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, resp2.Body)
		_ = resp2.Body.Close()
		close(closedCh2)
	}()
	select {
	case <-closedCh2:
	case <-time.After(2 * time.Second):
		t.Fatalf("SSE stream did not close upon token TTL expiry")
	}
}

func TestMCPRateLimit(t *testing.T) {
	env := newTestEnv(t)
	env.server.RateLimiter().UpdateLimits(3, 2)

	for i := 0; i < 3; i++ {
		status, _, _ := env.postMCP(env.adminToken, map[string]any{"jsonrpc": "2.0", "id": i + 1, "method": "ping"})
		if status != http.StatusOK {
			t.Fatalf("ping %d: expected 200, got %d", i, status)
		}
	}
	status, _, _ := env.postMCP(env.adminToken, map[string]any{"jsonrpc": "2.0", "id": 99, "method": "ping"})
	if status != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after exceeding rate limit, got %d", status)
	}
}

func TestStdioBridgeAll11ToolsAndTLSPinning(t *testing.T) {
	env := newTestEnv(t)

	// Build a full stdio session calling initialize, notifications/initialized, tools/list, and all 11 tools.
	requests := []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"write_file","arguments":{"path":"/stdio/a.txt","content":"hello world\n","create_only":true}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"/stdio/a.txt"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"patch_file","arguments":{"path":"/stdio/a.txt","search":"world","replace":"onno","expected_revision":1}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"write_file","arguments":{"path":"/stdio/a.txt","content":"conflict version\n","expected_revision":1,"force_conflict_copy":true}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"list_dir","arguments":{"path":"/stdio"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"search_files","arguments":{"query":"stdio"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"file_history","arguments":{"path":"/stdio/a.txt"}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"list_conflicts","arguments":{"path_prefix":"/stdio"}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"move_file","arguments":{"source_path":"/stdio/a.txt","dest_path":"/stdio/b.txt","expected_revision":2}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"delete_file","arguments":{"path":"/stdio/b.txt","expected_revision":2}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"restore_version","arguments":{"path":"/stdio/b.txt","target_revision":2}}}`,
	}

	// Write credentials to 0600 config file to verify config loading.
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	if err := mcp.WriteStdioConfig(cfgPath, mcp.StoredCredentials{
		URL:   env.httpSrv.URL,
		Token: env.adminToken,
	}); err != nil {
		t.Fatalf("WriteStdioConfig: %v", err)
	}

	var stdout, stderr bytes.Buffer
	err := mcp.RunStdio(context.Background(), mcp.StdioConfig{
		ConfigPath: cfgPath,
	}, strings.NewReader(strings.Join(requests, "\n")+"\n"), &stdout, &stderr)
	if err != nil {
		t.Fatalf("RunStdio failed: %v (stderr=%s)", err, stderr.String())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	// 13 requests with IDs + 1 notification (no output) => 13 response lines.
	if len(lines) != 13 {
		t.Fatalf("expected 13 stdio response lines, got %d:\n%s", len(lines), stdout.String())
	}

	// Verify resolve_conflict via stdio as well using the conflict path returned in id=10.
	var listConfResp struct {
		Result mcp.CallToolResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[9]), &listConfResp); err != nil {
		t.Fatalf("unmarshal list_conflicts stdio response: %v", err)
	}
	var confPayload struct {
		Entries []struct {
			PathNFC string `json:"path_nfc"`
		} `json:"entries"`
	}
	if err := json.Unmarshal([]byte(listConfResp.Result.Content[0].Text), &confPayload); err != nil || len(confPayload.Entries) != 1 {
		t.Fatalf("expected 1 conflict from stdio list_conflicts, got %+v err=%v", confPayload, err)
	}

	resolveReq := fmt.Sprintf(`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"resolve_conflict","arguments":{"path":%q}}}`+"\n", confPayload.Entries[0].PathNFC)
	stdout.Reset()
	if err := mcp.RunStdio(context.Background(), mcp.StdioConfig{ConfigPath: cfgPath}, strings.NewReader(resolveReq), &stdout, &stderr); err != nil {
		t.Fatalf("RunStdio resolve_conflict failed: %v", err)
	}
	if strings.Contains(stdout.String(), `"isError":true`) {
		t.Fatalf("resolve_conflict over stdio failed: %s", stdout.String())
	}
	if strings.Contains(stdout.String(), env.adminToken) || strings.Contains(stderr.String(), env.adminToken) {
		t.Fatalf("bearer token leaked in stdio output")
	}

	// Test TLS SPKI public-key pinning against a self-signed TLS test server.
	tlsSrv := httptest.NewTLSServer(env.server.Handler())
	defer tlsSrv.Close()
	certDER := tlsSrv.TLS.Certificates[0].Certificate[0]
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		t.Fatalf("parse tls server cert: %v", err)
	}
	spki, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		t.Fatalf("marshal spki: %v", err)
	}
	sum := sha256.Sum256(spki)
	goodPin := hex.EncodeToString(sum[:])
	badPin := strings.Repeat("0", 64)

	pingReq := `{"jsonrpc":"2.0","id":1,"method":"ping"}` + "\n"

	// Good pin succeeds.
	stdout.Reset()
	if err := mcp.RunStdio(context.Background(), mcp.StdioConfig{
		HubURL: tlsSrv.URL,
		Token:  env.adminToken,
		TLSPin: goodPin,
	}, strings.NewReader(pingReq), &stdout, &stderr); err != nil {
		t.Fatalf("RunStdio with matching TLS pin failed: %v", err)
	}
	if strings.Contains(stdout.String(), `"error"`) {
		t.Fatalf("expected ping success with matching TLS pin, got: %s", stdout.String())
	}

	// Wrong pin fails with pin mismatch error.
	stdout.Reset()
	if err := mcp.RunStdio(context.Background(), mcp.StdioConfig{
		HubURL: tlsSrv.URL,
		Token:  env.adminToken,
		TLSPin: badPin,
	}, strings.NewReader(pingReq), &stdout, &stderr); err != nil {
		t.Fatalf("RunStdio unexpected fatal error: %v", err)
	}
	if !strings.Contains(stdout.String(), "pin mismatch") {
		t.Fatalf("expected TLS pin mismatch error, got: %s", stdout.String())
	}
}

func uploadRawViaDrive(t *testing.T, env *testEnv, path string, data []byte) {
	t.Helper()
	ctx := context.Background()
	p := &auth.Principal{User: *env.adminUser, IsSession: true}
	sum := sha256.Sum256(data)
	hashHex := hex.EncodeToString(sum[:])
	initRes, err := env.server.Drive().InitUpload(ctx, p, drive.InitUploadRequest{
		Path:        path,
		TotalSize:   int64(len(data)),
		CreateOnly:  true,
		ClientMode:  store.ClientModeAPI,
		ChunkHashes: []string{hashHex},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("uploadRaw InitUpload %s: %v", path, err)
	}
	for _, idx := range initRes.MissingChunks {
		if err := env.server.Drive().PutUploadChunk(ctx, p, initRes.UploadID, idx, hashHex, bytes.NewReader(data), "127.0.0.1"); err != nil {
			t.Fatalf("uploadRaw PutUploadChunk %s: %v", path, err)
		}
	}
	if _, err := env.server.Drive().CommitUpload(ctx, p, initRes.UploadID, "", "127.0.0.1"); err != nil {
		t.Fatalf("uploadRaw CommitUpload %s: %v", path, err)
	}
}
