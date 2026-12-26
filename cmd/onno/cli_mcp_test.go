package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/httpapi"
	"github.com/onno-drive/onno/internal/mcp"
	"github.com/onno-drive/onno/internal/store"
)

func TestCLIMCPSubcommandEndToEnd(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	st, err := store.Open(ctx, filepath.Join(dir, "onno.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	authSvc := auth.NewService(st, auth.Options{MaxConcurrentHashes: 2})
	setupCode, _, err := authSvc.InitSetupCode(ctx)
	if err != nil {
		t.Fatalf("init setup code: %v", err)
	}
	adminUser, _, err := authSvc.SetupAdmin(ctx, setupCode, "admin", "correct-horse-battery-staple", "127.0.0.1")
	if err != nil {
		t.Fatalf("setup admin: %v", err)
	}

	srv, err := httpapi.NewServer(st, authSvc, httpapi.ServerConfig{
		Version:           "0.1.0-test",
		ListenAddr:        "127.0.0.1:0",
		DataDir:           dir,
		AllowInsecureHTTP: true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(func() { srv.Drive().Close() })

	httpSrv := httptest.NewServer(srv.Handler())
	t.Cleanup(httpSrv.Close)

	adminPrincipal := &auth.Principal{User: *adminUser, IsSession: true}
	_, tok, err := authSvc.CreateToken(ctx, adminPrincipal, auth.CreateTokenRequest{
		Label:     "cli-mcp-test",
		TokenType: store.TokenTypeAgent,
		ActorType: store.ActorTypeAgent,
		ActorName: "codex-cli",
		Grants:    []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
	}, "127.0.0.1")
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	stdin := strings.NewReader(strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"write_file","arguments":{"path":"/cli/hello.md","content":"hello from onno mcp","create_only":true}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"read_file","arguments":{"path":"/cli/hello.md"}}}`,
	}, "\n") + "\n")

	var stdout, stderr bytes.Buffer
	code := runMCP([]string{"--url", httpSrv.URL, "--token", tok}, stdin, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("runMCP exited %d, stderr=%s", code, stderr.String())
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 JSON-RPC response lines, got %d:\n%s", len(lines), stdout.String())
	}

	var readResp struct {
		Result mcp.CallToolResult `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[3]), &readResp); err != nil {
		t.Fatalf("unmarshal read_file response: %v", err)
	}
	if readResp.Result.IsError || !strings.Contains(readResp.Result.Content[0].Text, "hello from onno mcp") {
		t.Fatalf("unexpected read_file result: %+v", readResp.Result)
	}
}
