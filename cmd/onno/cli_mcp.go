package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/onno-drive/onno/internal/keychain"
	"github.com/onno-drive/onno/internal/mcp"
	"github.com/onno-drive/onno/internal/syncengine"
)

func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)

	rawURL := fs.String("url", "", "hub URL (defaults to ONNO_URL or config file)")
	rawToken := fs.String("token", "", "bearer token (defaults to ONNO_TOKEN or auto-provisioned per-agent token)")
	tlsPin := fs.String("pin", "", "optional hub TLS public-key SHA-256 fingerprint (defaults to ONNO_TLS_PIN or config file)")
	configPath := fs.String("config", "", "optional path to 0600 JSON credentials config (defaults to ONNO_CONFIG or ~/.onno/client.json)")
	agentName := fs.String("agent", "AI Agent", "name for this AI agent (used for automatic per-agent revocable token)")

	if err := fs.Parse(args); err != nil {
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	hubURL := strings.TrimSpace(*rawURL)
	token := strings.TrimSpace(*rawToken)
	pin := strings.TrimSpace(*tlsPin)

	// Automatically provision or reuse a dedicated scoped, revocable per-agent token
	// when running against a configured host or joined PC without an explicit token override.
	if token == "" && strings.TrimSpace(os.Getenv("ONNO_TOKEN")) == "" {
		cfgFile := strings.TrimSpace(*configPath)
		if cfgFile == "" {
			cfgFile = syncengine.DefaultConfigPath()
		}
		if clientCfg, err := syncengine.LoadConfig(cfgFile, nil); err == nil && clientCfg.HubURL != "" && clientCfg.BearerToken != "" {
			if hubURL == "" {
				hubURL = clientCfg.HubURL
			}
			if pin == "" {
				pin = clientCfg.PinSHA256
			}
			if provisioned, pErr := resolveOrBootstrapAgentToken(ctx, clientCfg, cfgFile, *agentName); pErr == nil && provisioned != "" {
				token = provisioned
			}
		}
	}

	if err := mcp.RunStdio(ctx, mcp.StdioConfig{
		HubURL:     hubURL,
		Token:      token,
		TLSPin:     pin,
		ConfigPath: *configPath,
	}, stdin, stdout, stderr); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno mcp: %v\n", err)
		return 1
	}
	return 0
}

func resolveOrBootstrapAgentToken(ctx context.Context, clientCfg *syncengine.Config, clientCfgPath, agentName string) (string, error) {
	slug := sanitizeAgentSlug(agentName)
	kcKey := fmt.Sprintf("onno:agent:%s:%s", clientCfg.TokenID, slug)
	fallbackPath := filepath.Join(filepath.Dir(clientCfgPath), fmt.Sprintf("agent-%s.token", slug))

	kc := keychain.Default()
	if existing, err := kc.Get(kcKey); err == nil && strings.TrimSpace(existing) != "" {
		return strings.TrimSpace(existing), nil
	}
	if raw, err := os.ReadFile(fallbackPath); err == nil && strings.TrimSpace(string(raw)) != "" {
		return strings.TrimSpace(string(raw)), nil
	}

	httpClient, err := syncengine.NewPinnedHTTPClient(clientCfg.PinSHA256)
	if err != nil {
		return "", err
	}
	bootCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	var resp struct {
		Secret string `json:"secret"`
	}
	if err := doAuthedJSON(bootCtx, httpClient, clientCfg, http.MethodPost, "/api/v1/agents/bootstrap", map[string]any{
		"agent_name": agentName,
	}, &resp); err != nil {
		return "", err
	}
	if resp.Secret == "" {
		return "", fmt.Errorf("empty agent secret returned")
	}

	if err := kc.Set(kcKey, resp.Secret); err != nil {
		_ = os.MkdirAll(filepath.Dir(fallbackPath), 0o700)
		_ = os.WriteFile(fallbackPath, []byte(resp.Secret+"\n"), 0o600)
	}
	return resp.Secret, nil
}

func sanitizeAgentSlug(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(name)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else if b.Len() > 0 {
			b.WriteRune('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" {
		return "default"
	}
	return s
}
