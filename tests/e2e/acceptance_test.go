package e2e_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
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
	"github.com/onno-drive/onno/internal/syncengine"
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

type e2eHub struct {
	t         *testing.T
	dir       string
	clock     *fakeClock
	store     *store.Store
	auth      *auth.Service
	server    *httpapi.Server
	httpSrv   *httptest.Server
	admin     *store.User
	adminPrin *auth.Principal
}

func newE2EHub(t *testing.T, useFakeClock bool) *e2eHub {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()

	var clk *fakeClock
	var nowFn func() time.Time
	if useFakeClock {
		clk = newFakeClock(time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC))
		nowFn = clk.Now
	}

	st, err := store.Open(ctx, filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if nowFn != nil {
		st.SetClock(nowFn)
	}

	authSvc := auth.NewService(st, auth.Options{
		MaxConcurrentHashes: 2,
		Clock:               nowFn,
	})
	setupCode, needed, err := authSvc.InitSetupCode(ctx)
	if err != nil || !needed {
		_ = st.Close()
		t.Fatalf("init setup code: needed=%v err=%v", needed, err)
	}
	admin, _, err := authSvc.SetupAdmin(ctx, setupCode, "alice", "correct-horse-battery-staple", "127.0.0.1")
	if err != nil {
		_ = st.Close()
		t.Fatalf("setup admin: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           "0.1.0-e2e",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dir,
		AllowInsecureHTTP: true,
		Clock:             nowFn,
	})
	if err != nil {
		_ = st.Close()
		t.Fatalf("new server: %v", err)
	}

	hs := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		hs.Close()
		srv.Drive().Close()
		_ = st.Close()
	})

	return &e2eHub{
		t:         t,
		dir:       dir,
		clock:     clk,
		store:     st,
		auth:      authSvc,
		server:    srv,
		httpSrv:   hs,
		admin:     admin,
		adminPrin: &auth.Principal{User: *admin, IsSession: true},
	}
}

func (h *e2eHub) createAgentToken(label, actorName string, grants []store.FolderGrant, ttl *time.Duration) (string, string) {
	h.t.Helper()
	tok, raw, err := h.auth.CreateToken(context.Background(), h.adminPrin, auth.CreateTokenRequest{
		Label:     label,
		TokenType: store.TokenTypeAgent,
		ActorType: store.ActorTypeAgent,
		ActorName: actorName,
		Grants:    grants,
		TTL:       ttl,
	}, "127.0.0.1")
	if err != nil {
		h.t.Fatalf("create agent token %s: %v", label, err)
	}
	return tok.ID, raw
}

func (h *e2eHub) connectSyncDevice(deviceName string) (*syncengine.Engine, *syncengine.Config) {
	h.t.Helper()
	ctx := context.Background()
	_, rawCode, err := h.auth.CreateConnectCode(ctx, h.adminPrin, deviceName, []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, "127.0.0.1")
	if err != nil {
		h.t.Fatalf("create connect code for %s: %v", deviceName, err)
	}

	clientDir := h.t.TempDir()
	syncDir := filepath.Join(clientDir, "sync")
	if err := os.MkdirAll(syncDir, 0o750); err != nil {
		h.t.Fatalf("mkdir syncDir: %v", err)
	}
	cfg, err := syncengine.Connect(ctx, syncengine.ConnectOptions{
		HubURL:      h.httpSrv.URL,
		Code:        rawCode,
		ConfigPath:  filepath.Join(clientDir, "client.json"),
		SyncDir:     syncDir,
		StateDBPath: filepath.Join(clientDir, "state.db"),
	})
	if err != nil {
		h.t.Fatalf("connect %s: %v", deviceName, err)
	}

	eng, err := syncengine.New(syncengine.EngineConfig{
		HubURL:                 cfg.HubURL,
		BearerToken:            cfg.BearerToken,
		TokenID:                cfg.TokenID,
		DeviceName:             cfg.DeviceName,
		SyncDir:                cfg.SyncDir,
		StateDBPath:            cfg.StateDBPath,
		DebounceInterval:       100 * time.Millisecond,
		DeltaPollInterval:      2 * time.Second,
		FullRescanInterval:     10 * time.Minute,
		MaxConcurrentTransfers: 8,
	})
	if err != nil {
		h.t.Fatalf("new syncengine %s: %v", deviceName, err)
	}
	h.t.Cleanup(func() { _ = eng.Close() })
	return eng, cfg
}

func (h *e2eHub) postMCP(token string, body any) (int, []byte) {
	h.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		h.t.Fatalf("marshal mcp body: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, h.httpSrv.URL+"/mcp", bytes.NewReader(raw))
	if err != nil {
		h.t.Fatalf("new mcp req: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("do mcp req: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read mcp resp: %v", err)
	}
	return resp.StatusCode, data
}

func (h *e2eHub) callMCPTool(token, toolName string, args map[string]any) (mcp.CallToolResult, map[string]any) {
	h.t.Helper()
	status, data := h.postMCP(token, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      toolName,
			"arguments": args,
		},
	})
	if status != http.StatusOK {
		h.t.Fatalf("mcp %s HTTP %d: %s", toolName, status, string(data))
	}
	var rpcResp struct {
		Result mcp.CallToolResult `json:"result"`
		Error  *mcp.JSONRPCError  `json:"error"`
	}
	if err := json.Unmarshal(data, &rpcResp); err != nil {
		h.t.Fatalf("unmarshal mcp %s: %v (raw=%s)", toolName, err, string(data))
	}
	if rpcResp.Error != nil {
		h.t.Fatalf("mcp %s jsonrpc error: %+v", toolName, rpcResp.Error)
	}
	if len(rpcResp.Result.Content) == 0 {
		h.t.Fatalf("mcp %s empty content", toolName)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(rpcResp.Result.Content[0].Text), &parsed); err != nil {
		h.t.Fatalf("mcp %s content not json: %v (text=%s)", toolName, err, rpcResp.Result.Content[0].Text)
	}
	return rpcResp.Result, parsed
}

func (h *e2eHub) doAPI(method, token, path string, body any) (int, []byte) {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("marshal api body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, h.httpSrv.URL+path, reader)
	if err != nil {
		h.t.Fatalf("new api req: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("do api req %s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read api resp: %v", err)
	}
	return resp.StatusCode, data
}

func waitForContent(t *testing.T, path string, want []byte, timeout time.Duration) time.Duration {
	t.Helper()
	start := time.Now()
	deadline := start.Add(timeout)
	for time.Now().Before(deadline) {
		if got, err := os.ReadFile(path); err == nil && bytes.Equal(got, want) {
			return time.Since(start)
		}
		time.Sleep(40 * time.Millisecond)
	}
	got, err := os.ReadFile(path)
	t.Fatalf("timed out after %v waiting for %s (%d bytes); err=%v got=%d bytes", timeout, path, len(want), err, len(got))
	return 0
}

// Scenario 1 (spec/01-product.md §2):
// Agent-to-agent-to-human handoff:
// Claude Code writes /handoff/research.md via MCP -> Codex reads it and writes /handoff/draft.md via MCP ->
// Human edits /handoff/draft.md from sync folder (ThinkPad) -> history shows exact actors & device.
func TestScenario1_AgentToAgentToHumanHandoff(t *testing.T) {
	hub := newE2EHub(t, false)
	ctx := context.Background()

	_, claudeToken := hub.createAgentToken("claude-agent", "Claude Code", []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, nil)
	_, codexToken := hub.createAgentToken("codex-agent", "Codex", []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, nil)
	thinkpadEng, thinkpadCfg := hub.connectSyncDevice("ThinkPad")

	// 1. Claude Code writes /handoff/research.md via MCP.
	res, payload := hub.callMCPTool(claudeToken, "write_file", map[string]any{
		"path":        "/handoff/research.md",
		"content":     "# Research Notes\n\nKey finding: Onno keeps human + agent history intact.\n",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("claude write_file failed: %+v", payload)
	}

	// 2. Codex reads /handoff/research.md and writes /handoff/draft.md via MCP.
	res, readPayload := hub.callMCPTool(codexToken, "read_file", map[string]any{
		"path": "/handoff/research.md",
	})
	if res.IsError {
		t.Fatalf("codex read_file failed: %+v", readPayload)
	}
	if !strings.Contains(readPayload["content"].(string), "Key finding: Onno") {
		t.Fatalf("codex read unexpected content: %+v", readPayload)
	}

	res, draftPayload := hub.callMCPTool(codexToken, "write_file", map[string]any{
		"path":        "/handoff/draft.md",
		"content":     "# Draft Report\n\nBased on research.md: Onno unifies sync + MCP.\n",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("codex write_file draft.md failed: %+v", draftPayload)
	}

	// 3. Human sync client (ThinkPad) pulls /handoff/draft.md, edits it locally, and syncs.
	if err := thinkpadEng.SyncOnce(ctx); err != nil {
		t.Fatalf("ThinkPad initial pull: %v", err)
	}
	localDraft := filepath.Join(thinkpadCfg.SyncDir, "handoff", "draft.md")
	gotDraft, err := os.ReadFile(localDraft)
	if err != nil {
		t.Fatalf("read local draft.md on ThinkPad: %v", err)
	}
	humanEdited := string(gotDraft) + "\n## Human Review\nApproved on ThinkPad.\n"
	if err := os.WriteFile(localDraft, []byte(humanEdited), 0o644); err != nil {
		t.Fatalf("write human edit on ThinkPad: %v", err)
	}
	if err := thinkpadEng.SyncOnce(ctx); err != nil {
		t.Fatalf("ThinkPad push edit: %v", err)
	}

	// 4. Assert history shows all 3 revisions with exact actors (Claude Code, Codex, alice) and device (ThinkPad).
	researchHist, err := hub.server.Drive().GetHistory(ctx, hub.adminPrin, "/handoff/research.md", "", "", 20, "127.0.0.1")
	if err != nil {
		t.Fatalf("get research.md history: %v", err)
	}
	if len(researchHist.Revisions) != 1 {
		t.Fatalf("expected 1 revision on research.md, got %d", len(researchHist.Revisions))
	}
	r0 := researchHist.Revisions[0]
	if r0.AuthorType != store.ActorTypeAgent || r0.AuthorName != "Claude Code" {
		t.Fatalf("research.md rev 1 author = (%s, %q), want (agent, Claude Code)", r0.AuthorType, r0.AuthorName)
	}

	draftHist, err := hub.server.Drive().GetHistory(ctx, hub.adminPrin, "/handoff/draft.md", "", "", 20, "127.0.0.1")
	if err != nil {
		t.Fatalf("get draft.md history: %v", err)
	}
	if len(draftHist.Revisions) != 2 {
		t.Fatalf("expected 2 revisions on draft.md, got %d", len(draftHist.Revisions))
	}
	// History is returned newest-first (rev 2 = human ThinkPad, rev 1 = Codex).
	latest := draftHist.Revisions[0]
	initial := draftHist.Revisions[1]
	if latest.Revision != 2 || latest.AuthorType != store.ActorTypePerson || latest.AuthorName != "alice" || latest.DeviceName != "ThinkPad" {
		t.Fatalf("draft.md rev 2 = %+v, want (rev=2, person, alice, ThinkPad)", latest)
	}
	if initial.Revision != 1 || initial.AuthorType != store.ActorTypeAgent || initial.AuthorName != "Codex" {
		t.Fatalf("draft.md rev 1 = %+v, want (rev=1, agent, Codex)", initial)
	}
	t.Logf("Scenario 1 PASS: research.md rev1=%s/%s; draft.md rev1=%s/%s, rev2=%s/%s@%s",
		r0.AuthorType, r0.AuthorName, initial.AuthorType, initial.AuthorName, latest.AuthorType, latest.AuthorName, latest.DeviceName)
}

// Scenario 2 (spec/01-product.md §2 & spec/07-testing.md §5):
// Saving a <= 100 KiB file on Client A propagates to Client B on loopback/LAN in <= 5 seconds.
func TestScenario2_CrossOSLANMachineSyncUnder5s(t *testing.T) {
	hub := newE2EHub(t, false)
	engA, cfgA := hub.connectSyncDevice("win-workstation")
	engB, cfgB := hub.connectSyncDevice("linux-box")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = engA.RunSync(ctx) }()
	go func() { _ = engB.RunSync(ctx) }()

	// Allow initial SSE subscriptions to connect.
	time.Sleep(300 * time.Millisecond)

	// 80 KiB file (<= 100 KiB) saved on Client A -> must arrive on Client B in <= 5s.
	payload := bytes.Repeat([]byte("onno-scenario2-lan-propagation-payload-0123456789abcdef\n"), 1460) // ~81.7 KiB
	if len(payload) > 100*1024 {
		t.Fatalf("test payload exceeds 100 KiB: %d", len(payload))
	}
	fileA := filepath.Join(cfgA.SyncDir, "shared", "sync-check.txt")
	if err := os.MkdirAll(filepath.Dir(fileA), 0o750); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(fileA, payload, 0o644); err != nil {
		t.Fatalf("write A: %v", err)
	}

	fileB := filepath.Join(cfgB.SyncDir, "shared", "sync-check.txt")
	elapsedAB := waitForContent(t, fileB, payload, 5*time.Second)
	if elapsedAB > 5*time.Second {
		t.Fatalf("A -> B propagation exceeded 5s SLA: %v", elapsedAB)
	}

	// Reverse direction edit B -> A <= 5s.
	updated := append([]byte("edited-on-linux-box\n"), payload[:4096]...)
	if err := os.WriteFile(fileB, updated, 0o644); err != nil {
		t.Fatalf("write B: %v", err)
	}
	elapsedBA := waitForContent(t, fileA, updated, 5*time.Second)
	if elapsedBA > 5*time.Second {
		t.Fatalf("B -> A propagation exceeded 5s SLA: %v", elapsedBA)
	}

	t.Logf("Scenario 2 PASS: %d-byte file A->B=%v, B->A=%v (SLA <= 5s)", len(payload), elapsedAB, elapsedBA)
}

// Scenario 3 (spec/01-product.md §2):
// Scoped cloud agent with 1h RW token on /jobs/run-42:
// reads/writes inside scope, denied outside scope (list/read/search), loses access after expiry and revocation.
func TestScenario3_ScopedCloudAgent(t *testing.T) {
	hub := newE2EHub(t, true)
	ctx := context.Background()

	_, adminAgent := hub.createAgentToken("admin-seed", "Seeder", []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, nil)

	// Seed files inside and outside /jobs/run-42.
	res, payload := hub.callMCPTool(adminAgent, "write_file", map[string]any{
		"path":        "/jobs/run-42/input.txt",
		"content":     "job-42-payload-alpha",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("seed input.txt: %+v", payload)
	}
	res, payload = hub.callMCPTool(adminAgent, "write_file", map[string]any{
		"path":        "/secrets/private.txt",
		"content":     "top-secret-canary-xyz999",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("seed private.txt: %+v", payload)
	}

	// Mint 1-hour RW token scoped strictly to /jobs/run-42.
	oneHour := time.Hour
	_, scopedToken := hub.createAgentToken("cloud-job-42", "CloudSandbox42", []store.FolderGrant{
		{PathPrefix: "/jobs/run-42", Mode: store.ModeWrite},
	}, &oneHour)

	// Allowed: read input & write output inside /jobs/run-42.
	res, readOut := hub.callMCPTool(scopedToken, "read_file", map[string]any{"path": "/jobs/run-42/input.txt"})
	if res.IsError || readOut["content"] != "job-42-payload-alpha" {
		t.Fatalf("scoped read_file failed: isErr=%v payload=%+v", res.IsError, readOut)
	}
	res, writeOut := hub.callMCPTool(scopedToken, "write_file", map[string]any{
		"path":        "/jobs/run-42/output.md",
		"content":     "# Job 42 Output\nCompleted.\n",
		"create_only": true,
	})
	if res.IsError {
		t.Fatalf("scoped write_file failed: %+v", writeOut)
	}

	// Denied: list_dir outside /jobs/run-42, read_file outside /jobs/run-42.
	res, listErr := hub.callMCPTool(scopedToken, "list_dir", map[string]any{"path": "/secrets"})
	if !res.IsError {
		t.Fatalf("expected error listing /secrets, got: %+v", listErr)
	}
	res, readErr := hub.callMCPTool(scopedToken, "read_file", map[string]any{"path": "/secrets/private.txt"})
	if !res.IsError {
		t.Fatalf("expected error reading /secrets/private.txt, got: %+v", readErr)
	}

	// Denied: search_files must never leak /secrets/private.txt.
	res, searchOut := hub.callMCPTool(scopedToken, "search_files", map[string]any{"query": "canary-xyz999"})
	if res.IsError {
		t.Fatalf("search_files returned error: %+v", searchOut)
	}
	if results, ok := searchOut["results"].([]any); ok && len(results) != 0 {
		t.Fatalf("scoped search leaked out-of-scope file: %+v", results)
	}

	// Expiry: advance clock past 1 hour -> immediate 401 Unauthorized on /mcp.
	hub.clock.Advance(61 * time.Minute)
	status, body := hub.postMCP(scopedToken, map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "read_file",
			"arguments": map[string]any{"path": "/jobs/run-42/input.txt"},
		},
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("expected 401 after 1h token expiry, got HTTP %d: %s", status, string(body))
	}

	// Revocation: mint another scoped token, revoke immediately -> immediate 401 Unauthorized.
	tokID2, scopedToken2 := hub.createAgentToken("cloud-job-42-rev", "CloudSandbox42", []store.FolderGrant{
		{PathPrefix: "/jobs/run-42", Mode: store.ModeWrite},
	}, &oneHour)
	if err := hub.auth.RevokeToken(ctx, hub.adminPrin, tokID2, "127.0.0.1"); err != nil {
		t.Fatalf("revoke token: %v", err)
	}
	status, body = hub.postMCP(scopedToken2, map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "read_file",
			"arguments": map[string]any{"path": "/jobs/run-42/input.txt"},
		},
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("expected 401 after immediate revocation, got HTTP %d: %s", status, string(body))
	}

	t.Logf("Scenario 3 PASS: /jobs/run-42 scoped RW allowed, /secrets list/read/search denied, 1h expiry & revocation -> HTTP 401")
}

// Scenario 4 (spec/01-product.md §2):
// Offline conflict survival:
// (a) Non-overlapping text edits auto-merge cleanly while preserving BOTH pre-merge revisions in history;
// (b) Overlapping edits keep BOTH copies with zero silent data loss.
func TestScenario4_OfflineConflictSurvival(t *testing.T) {
	hub := newE2EHub(t, false)
	ctx := context.Background()
	engA, cfgA := hub.connectSyncDevice("offline-a")
	engB, cfgB := hub.connectSyncDevice("offline-b")

	// Seed 20-line base file and sync to both clients.
	var baseLines []string
	for i := 1; i <= 20; i++ {
		baseLines = append(baseLines, fmt.Sprintf("line %02d base", i))
	}
	fileA := filepath.Join(cfgA.SyncDir, "doc.txt")
	fileB := filepath.Join(cfgB.SyncDir, "doc.txt")
	if err := os.WriteFile(fileA, []byte(strings.Join(baseLines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write base: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A base: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B base: %v", err)
	}

	// (a) Non-overlapping offline edits (line 1 vs line 20).
	editA := append([]string(nil), baseLines...)
	editA[0] = "line 01 edited-by-A"
	editB := append([]string(nil), baseLines...)
	editB[19] = "line 20 edited-by-B"

	if err := os.WriteFile(fileA, []byte(strings.Join(editA, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write editA: %v", err)
	}
	if err := os.WriteFile(fileB, []byte(strings.Join(editB, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write editB: %v", err)
	}

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A non-overlap: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B non-overlap: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A pull merge: %v", err)
	}

	mergedA, _ := os.ReadFile(fileA)
	mergedB, _ := os.ReadFile(fileB)
	if !bytes.Equal(mergedA, mergedB) {
		t.Fatalf("auto-merged files differ between clients")
	}
	if !strings.Contains(string(mergedA), "line 01 edited-by-A") || !strings.Contains(string(mergedA), "line 20 edited-by-B") {
		t.Fatalf("auto-merge dropped an edit:\n%s", string(mergedA))
	}

	hist, err := hub.server.Drive().GetHistory(ctx, hub.adminPrin, "/doc.txt", "", "", 50, "127.0.0.1")
	if err != nil {
		t.Fatalf("get history: %v", err)
	}
	if len(hist.Revisions) < 3 {
		t.Fatalf("expected >= 3 revisions preserving both pre-merge edits, got %d", len(hist.Revisions))
	}

	// (b) Overlapping offline edits (both edit line 10 differently).
	curLines := strings.Split(strings.TrimSuffix(string(mergedA), "\n"), "\n")
	ovA := append([]string(nil), curLines...)
	ovA[9] = "line 10 OVERLAP-A"
	ovB := append([]string(nil), curLines...)
	ovB[9] = "line 10 OVERLAP-B"

	if err := os.WriteFile(fileA, []byte(strings.Join(ovA, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write ovA: %v", err)
	}
	if err := os.WriteFile(fileB, []byte(strings.Join(ovB, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write ovB: %v", err)
	}

	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A overlap: %v", err)
	}
	if err := engB.SyncOnce(ctx); err != nil {
		t.Fatalf("sync B overlap: %v", err)
	}
	if err := engA.SyncOnce(ctx); err != nil {
		t.Fatalf("sync A pull conflict: %v", err)
	}

	finalA, _ := os.ReadFile(fileA)
	if !strings.Contains(string(finalA), "OVERLAP-A") {
		t.Fatalf("expected canonical doc.txt to preserve OVERLAP-A, got:\n%s", string(finalA))
	}
	matches, err := filepath.Glob(filepath.Join(cfgB.SyncDir, "doc.conflict-*.txt"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("expected conflict copy in B sync dir, got %v (err=%v)", matches, err)
	}
	conflictBytes, _ := os.ReadFile(matches[0])
	if !strings.Contains(string(conflictBytes), "OVERLAP-B") {
		t.Fatalf("expected conflict copy to preserve OVERLAP-B, got:\n%s", string(conflictBytes))
	}

	conflicts, err := hub.server.Drive().ListConflicts(ctx, hub.adminPrin, "/", "", 20, "127.0.0.1")
	if err != nil || len(conflicts.Entries) == 0 {
		t.Fatalf("expected hub to flag unresolved conflict, got %+v (err=%v)", conflicts, err)
	}

	t.Logf("Scenario 4 PASS: auto-merge preserved %d revisions; overlapping conflict preserved both copies (%s)",
		len(hist.Revisions), filepath.Base(matches[0]))
}

// Scenario 5 (spec/01-product.md §2):
// Agent overwrites and deletes a file via MCP -> human restores previous revision and restores from trash via HTTP API.
func TestScenario5_AgentOverwriteAndDeleteRecovery(t *testing.T) {
	hub := newE2EHub(t, false)
	ctx := context.Background()

	_, agentToken := hub.createAgentToken("overwrite-agent", "RogueAgent", []store.FolderGrant{
		{PathPrefix: "/", Mode: store.ModeWrite},
	}, nil)
	_, humanToken, err := hub.auth.CreateToken(ctx, hub.adminPrin, auth.CreateTokenRequest{
		Label:     "human-api",
		TokenType: store.TokenTypeAPI,
		ActorType: store.ActorTypePerson,
		ActorName: "alice",
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create human api token: %v", err)
	}

	// 1. Human creates /reports/q4.md (rev 1) via HTTP chunked upload API.
	original := "# Q4 Report\nRevenue: $4.2M\n"
	origBytes := []byte(original)
	origSum := sha256.Sum256(origBytes)
	origHash := hex.EncodeToString(origSum[:])
	status, initRaw := hub.doAPI(http.MethodPost, humanToken, "/api/v1/uploads", drive.InitUploadRequest{
		Path:        "/reports/q4.md",
		TotalSize:   int64(len(origBytes)),
		ChunkHashes: []string{origHash},
	})
	if status != http.StatusCreated {
		t.Fatalf("init q4.md HTTP %d: %s", status, string(initRaw))
	}
	var initRes drive.InitUploadResult
	if err := json.Unmarshal(initRaw, &initRes); err != nil {
		t.Fatalf("unmarshal initRes: %v", err)
	}
	putReq, err := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/v1/uploads/%s/chunks/0", hub.httpSrv.URL, initRes.UploadID), bytes.NewReader(origBytes))
	if err != nil {
		t.Fatalf("new put req: %v", err)
	}
	putReq.Header.Set("Authorization", "Bearer "+humanToken)
	putReq.Header.Set("X-Chunk-SHA256", origHash)
	putResp, err := http.DefaultClient.Do(putReq)
	if err != nil {
		t.Fatalf("put chunk: %v", err)
	}
	_ = putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("put chunk HTTP %d", putResp.StatusCode)
	}
	status, commitRaw := hub.doAPI(http.MethodPost, humanToken, fmt.Sprintf("/api/v1/uploads/%s/commit", initRes.UploadID), map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("commit q4.md HTTP %d: %s", status, string(commitRaw))
	}

	// 2. Agent overwrites /reports/q4.md via MCP (rev 2).
	res, payload := hub.callMCPTool(agentToken, "write_file", map[string]any{
		"path":              "/reports/q4.md",
		"content":           "CORRUPTED BY AGENT",
		"expected_revision": 1,
	})
	if res.IsError {
		t.Fatalf("agent overwrite failed: %+v", payload)
	}

	// 3. Human restores rev 1 via HTTP API POST /api/v1/files/restore.
	status, body := hub.doAPI(http.MethodPost, humanToken, "/api/v1/files/restore", drive.RestoreFileRequest{
		Path:           "/reports/q4.md",
		TargetRevision: 1,
	})
	if status != http.StatusOK {
		t.Fatalf("restore rev 1 HTTP %d: %s", status, string(body))
	}
	status, content := hub.doAPI(http.MethodGet, humanToken, "/api/v1/files/content?path="+url.QueryEscape("/reports/q4.md"), nil)
	if status != http.StatusOK || string(content) != original {
		t.Fatalf("after rev 1 restore: status=%d content=%q, want %q", status, string(content), original)
	}

	// 4. Agent deletes /reports/q4.md via MCP (current revision is 3 after restore).
	res, delPayload := hub.callMCPTool(agentToken, "delete_file", map[string]any{
		"path":              "/reports/q4.md",
		"expected_revision": 3,
	})
	if res.IsError {
		t.Fatalf("agent delete failed: %+v", delPayload)
	}

	// 5. Verify file appears in GET /api/v1/trash and human restores it from trash via HTTP API.
	status, trashBody := hub.doAPI(http.MethodGet, humanToken, "/api/v1/trash", nil)
	if status != http.StatusOK {
		t.Fatalf("list trash HTTP %d: %s", status, string(trashBody))
	}
	var trashResp drive.TrashListResult
	if err := json.Unmarshal(trashBody, &trashResp); err != nil {
		t.Fatalf("unmarshal trash: %v", err)
	}
	var trashedID string
	for _, it := range trashResp.Entries {
		if it.PathNFC == "/reports/q4.md" {
			trashedID = it.EntryID
			break
		}
	}
	if trashedID == "" {
		t.Fatalf("expected /reports/q4.md in trash, got: %s", string(trashBody))
	}

	status, body = hub.doAPI(http.MethodPost, humanToken, "/api/v1/files/restore", drive.RestoreFileRequest{
		EntryID: trashedID,
	})
	if status != http.StatusOK {
		t.Fatalf("restore from trash HTTP %d: %s", status, string(body))
	}

	status, content = hub.doAPI(http.MethodGet, humanToken, "/api/v1/files/content?path="+url.QueryEscape("/reports/q4.md"), nil)
	if status != http.StatusOK || string(content) != original {
		t.Fatalf("after trash restore: status=%d content=%q, want %q", status, string(content), original)
	}
	t.Logf("Scenario 5 PASS: agent overwrite restored to rev 1 and agent delete restored from trash cleanly")
}
