package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/service"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/internal/syncengine"
)

func runSetup(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dataDir := fs.String("data-dir", defaultDataDir(), "hub data directory")
	listen := fs.String("listen", "127.0.0.1:8443", "local loopback address for hub (host:port)")
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	syncDir := fs.String("sync-dir", syncengine.DefaultSyncDir(), "default local sync folder")
	noOpen := fs.Bool("no-open", false, "do not open browser automatically")
	noService := fs.Bool("no-service", false, "do not register background auto-start service")
	noStart := fs.Bool("no-start", false, "initialize owner and credentials without spawning background hub")
	asJSON := fs.Bool("json", false, "output machine-readable JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	// If this PC is already a joined PC, do NOT start a local hub.
	if existing, err := syncengine.LoadConfig(*configPath, nil); err == nil && existing.Role == "joined" && existing.HubURL != "" {
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(map[string]any{
				"role":    "joined",
				"hub_url": existing.HubURL,
				"reused":  true,
			})
			return 0
		}
		_, _ = fmt.Fprintf(stdout, "This PC is already joined to %s (not running a local hub).\n", existing.HubURL)
		_, _ = fmt.Fprintln(stdout, "Run `onno status` to inspect sync status or `onno mcp` to connect an AI agent.")
		return 0
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := os.MkdirAll(*dataDir, 0o700); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno setup: create data dir: %v\n", err)
		return 1
	}

	dbPath := filepath.Join(*dataDir, "onno.db")
	st, err := store.Open(ctx, dbPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno setup: open store: %v\n", err)
		return 1
	}
	authSvc := auth.NewService(st, auth.Options{})
	hostName, _ := os.Hostname()
	owner, err := authSvc.EnsureOwner(ctx, hostName, "127.0.0.1")
	if err != nil {
		_ = st.Close()
		_, _ = fmt.Fprintf(stderr, "onno setup: ensure owner: %v\n", err)
		return 1
	}

	localURL := "http://" + *listen
	cfg, cfgErr := syncengine.LoadConfig(*configPath, nil)
	needNewCred := cfgErr != nil || cfg.BearerToken == "" || cfg.Role != "host"
	if !needNewCred {
		// Verify existing token is still valid in DB.
		if _, authErr := authSvc.AuthenticateBearer(ctx, cfg.BearerToken); authErr != nil {
			needNewCred = true
		}
	}
	if needNewCred {
		tok, rawTok, err := authSvc.CreateOwnerToken(ctx, *owner, hostName, "127.0.0.1")
		if err != nil {
			_ = st.Close()
			_, _ = fmt.Fprintf(stderr, "onno setup: create owner credential: %v\n", err)
			return 1
		}
		cfg = &syncengine.Config{
			HubURL:      localURL,
			Role:        "host",
			TokenID:     tok.ID,
			DeviceName:  tok.DeviceName,
			SyncDir:     *syncDir,
			StateDBPath: filepath.Join(filepath.Dir(*configPath), "sync-state.db"),
			BearerToken: rawTok,
		}
		if err := syncengine.SaveConfig(*configPath, cfg, syncengine.DefaultKeychain); err != nil {
			_ = st.Close()
			_, _ = fmt.Fprintf(stderr, "onno setup: save owner credential: %v\n", err)
			return 1
		}
	} else if cfg.HubURL != localURL {
		cfg.HubURL = localURL
		_ = syncengine.SaveConfig(*configPath, cfg, syncengine.DefaultKeychain)
	}
	_ = st.Close()

	// Optionally register auto-start service surviving reboot.
	serviceInstalled := false
	if !*noService {
		if mgr, err := service.NewManager(service.ManagerOptions{}); err == nil {
			if _, err := mgr.Install(ctx, service.Spec{
				Role: service.RoleHub,
				Args: []string{"hub", "--listen", *listen, "--data-dir", *dataDir, "--local-http"},
			}); err == nil {
				serviceInstalled = true
			}
		}
	}

	hubRunning := probeHubHealth(localURL)
	if !hubRunning && !*noStart {
		if exe, err := os.Executable(); err == nil {
			cmd := exec.Command(exe, "hub", "--listen", *listen, "--data-dir", *dataDir, "--local-http")
			cmd.Stdout = io.Discard
			cmd.Stderr = io.Discard
			if err := cmd.Start(); err == nil {
				_ = cmd.Process.Release()
				deadline := time.Now().Add(10 * time.Second)
				for time.Now().Before(deadline) {
					if probeHubHealth(localURL) {
						hubRunning = true
						break
					}
					time.Sleep(200 * time.Millisecond)
				}
			}
		}
	}

	openURL := ""
	if hubRunning {
		if linkURL, err := mintLoginLink(ctx, cfg, "open", "Host browser"); err == nil {
			openURL = linkURL
			if !*noOpen {
				_ = openBrowser(openURL)
			}
		}
	}

	promptURL := localURL + "/prompt.md"
	if *asJSON {
		_ = json.NewEncoder(stdout).Encode(map[string]any{
			"role":              "host",
			"hub_url":           localURL,
			"prompt_url":        promptURL,
			"prompt_line":       fmt.Sprintf("Read %s and follow it to connect to Onno.", promptURL),
			"hub_running":       hubRunning,
			"service_installed": serviceInstalled,
			"opened_browser":    openURL != "" && !*noOpen,
		})
		return 0
	}

	_, _ = fmt.Fprintf(stdout, "Onno host ready at %s (loopback-only until you turn sharing on)\n", localURL)
	if serviceInstalled {
		_, _ = fmt.Fprintln(stdout, "Background hub service registered to survive reboot.")
	}
	_, _ = fmt.Fprintf(stdout, "Agent prompt: Read %s and follow it to connect to Onno.\n", promptURL)
	if openURL != "" && !*noOpen {
		_, _ = fmt.Fprintln(stdout, "Opened the Onno web UI in your browser with a single-use link.")
	} else if !hubRunning && !*noStart {
		_, _ = fmt.Fprintf(stderr, "Note: could not confirm hub at %s yet; run `onno hub --listen %s --data-dir %s --local-http` to inspect logs.\n", localURL, *listen, *dataDir)
	}
	return 0
}

func runOpen(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	noBrowser := fs.Bool("no-browser", false, "print the single-use link without launching a browser")
	purpose := fs.String("purpose", "open", "link purpose (open or phone)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := syncengine.LoadConfig(*configPath, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno open: %v (run `onno setup` first)\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	label := "CLI onno open"
	if cfg.Role == "joined" && cfg.DeviceName != "" {
		label = cfg.DeviceName + " browser"
	}
	linkURL, err := mintLoginLink(ctx, cfg, *purpose, label)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno open: %v\n", err)
		return 1
	}
	if *noBrowser {
		_, _ = fmt.Fprintln(stdout, linkURL)
		return 0
	}
	if err := openBrowser(linkURL); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno open: could not launch browser (%v). Open this single-use link (expires in 5m):\n%s\n", err, linkURL)
		return 0
	}
	_, _ = fmt.Fprintln(stdout, "Opened Onno web UI with a single-use, short-lived link.")
	return 0
}

func runShare(args []string, stdout, stderr io.Writer) int {
	sub := "status"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = strings.ToLower(args[0])
		rest = args[1:]
	}

	fs := flag.NewFlagSet("share", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	domain := fs.String("domain", "", "domain name for 'domain' mode")
	publicURL := fs.String("public-url", "", "optional Tailscale or custom HTTPS URL")
	listenAddr := fs.String("listen", "0.0.0.0:8444", "network listen address for sharing")
	yes := fs.Bool("yes", false, "confirm firewall/network exposure without interactive prompt")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(rest); err != nil {
		return 2
	}

	cfg, err := syncengine.LoadConfig(*configPath, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno share: %v (run `onno setup` first)\n", err)
		return 1
	}
	client, err := syncengine.NewPinnedHTTPClient(cfg.PinSHA256)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno share: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	if sub == "status" {
		var resp map[string]any
		if err := doAuthedJSON(ctx, client, cfg, http.MethodGet, "/api/v1/sharing", nil, &resp); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno share: %v\n", err)
			return 1
		}
		if *asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(resp)
			return 0
		}
		_, _ = fmt.Fprintf(stdout, "Sharing mode: %v\nHost: %v\nLocal URL: %v\n", resp["mode"], resp["host_name"], resp["local_url"])
		if urls, ok := resp["share_urls"].([]any); ok && len(urls) > 0 {
			for _, u := range urls {
				_, _ = fmt.Fprintf(stdout, "Share URL: %v\n", u)
			}
		}
		return 0
	}

	switch sub {
	case "off", "lan", "tailscale", "domain":
	default:
		_, _ = fmt.Fprintln(stderr, "Usage: onno share [status|off|lan|tailscale|domain] [--domain <host>] [--public-url <url>] [--listen 0.0.0.0:8444] [--yes]")
		return 2
	}

	if sub != "off" && !*yes {
		switch sub {
		case "lan":
			_, _ = fmt.Fprintln(stdout, "Same network (LAN): reachable by devices on your local Wi-Fi/Ethernet using pinned self-signed TLS.")
		case "tailscale":
			_, _ = fmt.Fprintln(stdout, "Tailscale: reachable by devices on your private Tailscale tailnet.")
		case "domain":
			_, _ = fmt.Fprintln(stdout, "My own domain: reachable over the internet at your domain using automatic Let's Encrypt HTTPS.")
		}
		_, _ = fmt.Fprintf(stdout, "Enabling sharing binds %s and may require allowing it through your OS firewall. Continue? [y/N]: ", *listenAddr)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			_, _ = fmt.Fprintln(stdout, "Canceled. Sharing remains unchanged.")
			return 0
		}
	}

	body := map[string]any{
		"mode":               sub,
		"listen_addr":        *listenAddr,
		"domain":             *domain,
		"public_url":         *publicURL,
		"firewall_confirmed": sub != "off",
	}
	var resp map[string]any
	if err := doAuthedJSON(ctx, client, cfg, http.MethodPut, "/api/v1/sharing", body, &resp); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno share %s: %v\n", sub, err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp)
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "Sharing updated: mode=%v\n", resp["mode"])
	if urls, ok := resp["share_urls"].([]any); ok {
		for _, u := range urls {
			_, _ = fmt.Fprintf(stdout, "Share URL: %v\n", u)
		}
	}
	return 0
}

func runInvite(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("invite", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	name := fs.String("name", "", "person or PC name (e.g. 'Alex Laptop')")
	folder := fs.String("folder", "/", "comma-separated folder prefixes to share (e.g. / or /shared,/notes)")
	access := fs.String("access", "write", "access level: read or write")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if strings.TrimSpace(*name) == "" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno invite --name <person-or-pc> [--folder /path] [--access read|write] [--json]")
		return 2
	}

	grants := make([]store.FolderGrant, 0)
	for _, p := range strings.Split(*folder, ",") {
		p = strings.TrimSpace(p)
		if p != "" {
			grants = append(grants, store.FolderGrant{PathPrefix: p, Mode: strings.ToLower(strings.TrimSpace(*access))})
		}
	}

	cfg, err := syncengine.LoadConfig(*configPath, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno invite: %v\n", err)
		return 1
	}
	client, err := syncengine.NewPinnedHTTPClient(cfg.PinSHA256)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno invite: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	var resp map[string]any
	if err := doAuthedJSON(ctx, client, cfg, http.MethodPost, "/api/v1/join-invites", map[string]any{
		"name":   *name,
		"grants": grants,
	}, &resp); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno invite: %v\n", err)
		return 1
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(resp)
		return 0
	}
	_, _ = fmt.Fprintf(stdout, "Invite created for %s (single-use, expires in 24 hours, requires host approval).\n", *name)
	if warn, ok := resp["warning"].(string); ok && strings.TrimSpace(warn) != "" {
		_, _ = fmt.Fprintf(stderr, "Warning: %s\n", warn)
	}
	_, _ = fmt.Fprintf(stdout, "\nWindows (PowerShell):\n  %v\n\n", resp["windows_command"])
	_, _ = fmt.Fprintf(stdout, "macOS & Linux:\n  %v\n", resp["unix_command"])
	return 0
}

func runInvites(args []string, stdout, stderr io.Writer) int {
	sub := "list"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = strings.ToLower(args[0])
		rest = args[1:]
	}
	fs := flag.NewFlagSet("invites "+sub, flag.ContinueOnError)
	fs.SetOutput(stderr)
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	asJSON := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(rest); err != nil {
		return 2
	}

	cfg, err := syncengine.LoadConfig(*configPath, nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno invites: %v\n", err)
		return 1
	}
	client, err := syncengine.NewPinnedHTTPClient(cfg.PinSHA256)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno invites: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	switch sub {
	case "list":
		var resp struct {
			Invites []store.JoinInvite `json:"invites"`
		}
		if err := doAuthedJSON(ctx, client, cfg, http.MethodGet, "/api/v1/join-invites", nil, &resp); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno invites list: %v\n", err)
			return 1
		}
		if *asJSON {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(resp)
			return 0
		}
		if len(resp.Invites) == 0 {
			_, _ = fmt.Fprintln(stdout, "No invites.")
			return 0
		}
		for _, inv := range resp.Invites {
			dev := inv.DeviceName
			if dev == "" {
				dev = "-"
			}
			_, _ = fmt.Fprintf(stdout, "%s  %-16s  name=%q  device=%q  expires=%s\n",
				inv.ID, inv.Status, inv.Name, dev, inv.ExpiresAt.Format(time.RFC3339))
		}
		return 0
	case "approve", "reject":
		if fs.NArg() != 1 {
			_, _ = fmt.Fprintf(stderr, "Usage: onno invites %s <invite-id>\n", sub)
			return 2
		}
		id := fs.Arg(0)
		var resp map[string]any
		if err := doAuthedJSON(ctx, client, cfg, http.MethodPost, "/api/v1/join-invites/"+id+"/"+sub, nil, &resp); err != nil {
			_, _ = fmt.Fprintf(stderr, "onno invites %s: %v\n", sub, err)
			return 1
		}
		if *asJSON {
			_ = json.NewEncoder(stdout).Encode(resp)
			return 0
		}
		actionPast := "approved"
		if sub == "reject" {
			actionPast = "rejected"
		}
		_, _ = fmt.Fprintf(stdout, "Invite %s %s.\n", id, actionPast)
		return 0
	default:
		_, _ = fmt.Fprintln(stderr, "Usage: onno invites [list|approve <id>|reject <id>]")
		return 2
	}
}

func runJoin(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("join", flag.ContinueOnError)
	fs.SetOutput(stderr)
	code := fs.String("code", "", "24-hour single-use invite code from host")
	pin := fs.String("pin", "", "host TLS public-key SHA-256 pin")
	deviceName := fs.String("name", "", "this PC's name (defaults to OS hostname)")
	syncDir := fs.String("sync-dir", syncengine.DefaultSyncDir(), "local folder to sync")
	configPath := fs.String("config", syncengine.DefaultConfigPath(), "path to client config file")
	yes := fs.Bool("yes", false, "skip interactive host-name confirmation")
	timeoutSec := fs.Int("timeout", 300, "seconds to wait for host approval")
	reordered := reorderFlagsFirst(args, map[string]bool{
		"code":     true,
		"pin":      true,
		"name":     true,
		"sync-dir": true,
		"config":   true,
		"timeout":  true,
	})
	if err := fs.Parse(reordered); err != nil {
		return 2
	}
	if fs.NArg() < 1 || strings.TrimSpace(*code) == "" {
		_, _ = fmt.Fprintln(stderr, "Usage: onno join <hub-url> --code <code> [--pin <sha256>] [--name <pc-name>] [--sync-dir <dir>] [--yes]")
		return 2
	}

	hubURL := strings.TrimRight(fs.Arg(0), "/")
	normPin, err := syncengine.NormalizePin(*pin)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno join: %v\n", err)
		return 2
	}
	client, err := syncengine.NewPinnedHTTPClient(normPin)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onno join: %v\n", err)
		return 1
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutSec)*time.Second)
	defer cancel()

	// Step 1: Inspect invite to display host name and ask user to confirm.
	var info struct {
		HostName string              `json:"host_name"`
		Name     string              `json:"name"`
		Grants   []store.FolderGrant `json:"grants"`
	}
	if err := doPublicJSON(ctx, client, hubURL+"/api/v1/join-invites/info", map[string]any{"code": *code}, &info); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno join: %s\n", formatConnectError(hubURL, normPin, err))
		return 1
	}

	if !*yes {
		_, _ = fmt.Fprintf(stdout, "Join Onno host %q as %q?\n", info.HostName, info.Name)
		for _, g := range info.Grants {
			_, _ = fmt.Fprintf(stdout, "  Folder: %s (%s)\n", g.PathPrefix, g.Mode)
		}
		_, _ = fmt.Fprint(stdout, "Confirm and request host approval? [y/N]: ")
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			_, _ = fmt.Fprintln(stdout, "Join canceled.")
			return 0
		}
	}

	devName := strings.TrimSpace(*deviceName)
	if devName == "" {
		devName, _ = os.Hostname()
	}
	if devName == "" {
		devName = "PC"
	}

	// Step 2: Claim invite -> pending_approval (no access yet).
	var claim struct {
		InviteID    string `json:"invite_id"`
		Status      string `json:"status"`
		ClaimSecret string `json:"claim_secret"`
	}
	if err := doPublicJSON(ctx, client, hubURL+"/api/v1/join-invites/claim", map[string]any{
		"code":        *code,
		"device_name": devName,
		"device_os":   runtime.GOOS + "/" + runtime.GOARCH,
	}, &claim); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno join: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintf(stdout, "Waiting for %s to approve %q...\n", info.HostName, devName)

	// Step 3: Poll until host clicks Approve or Reject.
	var pollResp struct {
		Status     string              `json:"status"`
		Token      string              `json:"token"`
		TokenID    string              `json:"token_id"`
		DeviceName string              `json:"device_name"`
		Grants     []store.FolderGrant `json:"grants"`
	}
	for {
		err := doPublicJSON(ctx, client, hubURL+"/api/v1/join-invites/poll", map[string]any{
			"claim_secret": claim.ClaimSecret,
		}, &pollResp)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "onno join: %v\n", err)
			return 1
		}
		if pollResp.Status == store.JoinStatusApproved && pollResp.Token != "" {
			break
		}
		select {
		case <-ctx.Done():
			_, _ = fmt.Fprintln(stderr, "onno join: timed out waiting for host approval")
			return 1
		case <-time.After(1 * time.Second):
		}
	}

	// Step 4: Store scoped device credential in OS keychain (0600 fallback) as a joined PC (no local hub).
	cfg := &syncengine.Config{
		HubURL:      hubURL,
		Role:        "joined",
		TokenID:     pollResp.TokenID,
		DeviceName:  pollResp.DeviceName,
		PinSHA256:   normPin,
		SyncDir:     *syncDir,
		StateDBPath: filepath.Join(filepath.Dir(*configPath), "sync-state.db"),
		BearerToken: pollResp.Token,
	}
	if err := syncengine.SaveConfig(*configPath, cfg, syncengine.DefaultKeychain); err != nil {
		_, _ = fmt.Fprintf(stderr, "onno join: save config: %v\n", err)
		return 1
	}

	cfgFlag := ""
	if *configPath != syncengine.DefaultConfigPath() {
		cfgFlag = fmt.Sprintf(" --config %q", *configPath)
	}
	_, _ = fmt.Fprintf(stdout, "Approved! Joined %s as %q (this PC does not run its own hub).\n", info.HostName, cfg.DeviceName)
	_, _ = fmt.Fprintln(stdout, "What would you like to do next?")
	_, _ = fmt.Fprintf(stdout, "  1. Open web UI:   onno open%s\n", cfgFlag)
	_, _ = fmt.Fprintf(stdout, "  2. Sync folders:  onno sync%s --sync-dir %s\n", cfgFlag, cfg.SyncDir)
	_, _ = fmt.Fprintf(stdout, "  3. Mount drive:   onno mount <mountpoint>%s\n", cfgFlag)
	_, _ = fmt.Fprintf(stdout, "  4. Connect agent: Read %s/prompt.md and follow it to connect to Onno.\n", hubURL)
	return 0
}

func probeHubHealth(baseURL string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/api/v1/health", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func mintLoginLink(ctx context.Context, cfg *syncengine.Config, purpose, label string) (string, error) {
	client, err := syncengine.NewPinnedHTTPClient(cfg.PinSHA256)
	if err != nil {
		return "", err
	}
	var resp struct {
		URL string `json:"url"`
	}
	if err := doAuthedJSON(ctx, client, cfg, http.MethodPost, "/api/v1/auth/link", map[string]any{
		"purpose": purpose,
		"label":   label,
	}, &resp); err != nil {
		return "", err
	}
	if resp.URL == "" {
		return "", errors.New("hub returned empty login link URL")
	}
	return resp.URL, nil
}

func doAuthedJSON(ctx context.Context, client *http.Client, cfg *syncengine.Config, method, path string, body any, dst any) error {
	var rBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rBody = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(cfg.HubURL, "/")+path, rBody)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.BearerToken)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errEnv struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(raw, &errEnv) == nil && errEnv.Error.Message != "" {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errEnv.Error.Message)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if dst != nil && len(raw) > 0 {
		return json.Unmarshal(raw, dst)
	}
	return nil
}

func doPublicJSON(ctx context.Context, client *http.Client, fullURL string, body any, dst any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, fullURL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	respRaw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var errEnv struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(respRaw, &errEnv) == nil && errEnv.Error.Message != "" {
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, errEnv.Error.Message)
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respRaw)))
	}
	if dst != nil && len(respRaw) > 0 {
		return json.Unmarshal(respRaw, dst)
	}
	return nil
}

func openBrowser(targetURL string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL)
	case "darwin":
		cmd = exec.Command("open", targetURL)
	default:
		cmd = exec.Command("xdg-open", targetURL)
	}
	return cmd.Start()
}
