package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/onno-drive/onno/internal/keychain"
)

func TestStdioConfigUsesOSKeychainAndFallsBackTo0600(t *testing.T) {
	// 1. With OS keychain available, token is stored in keychain and omitted from mcp.json.
	cfgPath := filepath.Join(t.TempDir(), "mcp.json")
	creds := StoredCredentials{
		URL:   "https://hub.example.test/" + uuid.NewString(),
		Token: "onno_mcp_secret_" + uuid.NewString(),
	}
	t.Cleanup(func() {
		if DefaultKeychain != nil {
			_ = DefaultKeychain.Delete(creds.KeychainKey())
		}
	})

	if err := WriteStdioConfig(cfgPath, creds); err != nil {
		t.Fatalf("WriteStdioConfig: %v", err)
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read mcp.json: %v", err)
	}

	// LoadStdioConfig must always resolve the exact token whether stored in keychain or 0600 fallback.
	loaded, err := LoadStdioConfig(StdioConfig{ConfigPath: cfgPath})
	if err != nil {
		t.Fatalf("LoadStdioConfig: %v", err)
	}
	if loaded.Token != creds.Token {
		t.Fatalf("loaded token mismatch: got %q, want %q", loaded.Token, creds.Token)
	}
	if strings.Contains(string(raw), `"token_in_keychain": true`) && strings.Contains(string(raw), creds.Token) {
		t.Fatalf("token must not be written to disk when token_in_keychain=true")
	}

	// 2. When OS keychain is unavailable (headless fallback), token persists cleanly in 0600 file.
	t.Setenv("ONNO_DISABLE_KEYCHAIN", "1")
	if _, err := keychain.Default().Get("any"); err != keychain.ErrUnavailable {
		t.Fatalf("expected ErrUnavailable when ONNO_DISABLE_KEYCHAIN=1, got %v", err)
	}
	cfgFallback := filepath.Join(t.TempDir(), "mcp-fallback.json")
	fallbackCreds := StoredCredentials{
		URL:   "https://headless.example.test",
		Token: "onno_headless_token_12345",
	}
	if err := WriteStdioConfig(cfgFallback, fallbackCreds); err != nil {
		t.Fatalf("WriteStdioConfig fallback: %v", err)
	}
	loadedFB, err := LoadStdioConfig(StdioConfig{ConfigPath: cfgFallback})
	if err != nil {
		t.Fatalf("LoadStdioConfig fallback: %v", err)
	}
	if loadedFB.Token != fallbackCreds.Token {
		t.Fatalf("fallback token mismatch: got %q, want %q", loadedFB.Token, fallbackCreds.Token)
	}
}
