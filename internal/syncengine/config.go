package syncengine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/onno-drive/onno/internal/keychain"
)

// ErrTLSPinMismatch is returned when the hub's TLS public-key SHA-256 fingerprint does not match the configured pin.
var ErrTLSPinMismatch = errors.New("hub TLS public-key pin mismatch")

// KeychainStore abstracts OS keychain secret storage (Windows Credential Manager,
// macOS Keychain, Linux Secret Service) with a 0600 file fallback on headless hosts.
type KeychainStore interface {
	Get(key string) (string, error)
	Set(key, secret string) error
	Delete(key string) error
}

// DefaultKeychain uses the host OS keychain (Windows Credential Manager, macOS Keychain,
// Linux Secret Service) and automatically falls back to the 0600 config file on headless hosts.
// Tests or callers can override DefaultKeychain with a custom KeychainStore.
var DefaultKeychain KeychainStore = defaultKeychainAdapter{}

type defaultKeychainAdapter struct{}

func (defaultKeychainAdapter) Get(key string) (string, error) { return keychain.Default().Get(key) }
func (defaultKeychainAdapter) Set(key, secret string) error   { return keychain.Default().Set(key, secret) }
func (defaultKeychainAdapter) Delete(key string) error        { return keychain.Default().Delete(key) }

// Config holds persisted client connection settings for onno sync / onno mount / onno mcp.
type Config struct {
	HubURL                 string `json:"hub_url"`
	Role                   string `json:"role,omitempty"` // "host" or "joined"
	TokenID                string `json:"token_id"`
	DeviceName             string `json:"device_name,omitempty"`
	PinSHA256              string `json:"pin_sha256,omitempty"`
	SyncDir                string `json:"sync_dir,omitempty"`
	StateDBPath            string `json:"state_db_path,omitempty"`
	MaxConcurrentTransfers int    `json:"max_concurrent_transfers,omitempty"`
	// BearerToken is stored in the OS keychain when available; otherwise persisted in the 0600 config file.
	BearerToken string `json:"bearer_token,omitempty"`
	// TokenInKeychain indicates that BearerToken is stored in the OS keychain under KeychainKey().
	TokenInKeychain bool `json:"token_in_keychain,omitempty"`
}

// Redacted returns a copy of Config safe for logging (bearer token stripped).
func (c Config) Redacted() Config {
	c.BearerToken = ""
	return c
}

// KeychainKey returns the deterministic keychain entry key for this device connection.
func (c Config) KeychainKey() string {
	return "onno:device:" + c.TokenID
}

// ConnectOptions configures Connect (exchanging a 10-minute connect code for a device token).
type ConnectOptions struct {
	HubURL      string
	Code        string
	PinSHA256   string
	ConfigPath  string
	SyncDir     string
	StateDBPath string
	Keychain    KeychainStore
	HTTPClient  *http.Client
}

// NormalizePin normalizes a SHA-256 public-key fingerprint pin (strips optional "sha256:" prefix and whitespace).
func NormalizePin(pin string) (string, error) {
	p := strings.TrimSpace(pin)
	if p == "" {
		return "", nil
	}
	p = strings.TrimPrefix(strings.ToLower(p), "sha256:")
	p = strings.ReplaceAll(p, ":", "")
	if len(p) != 64 {
		return "", fmt.Errorf("invalid SHA-256 pin length %d (expected 64 hex chars)", len(p))
	}
	if _, err := hex.DecodeString(p); err != nil {
		return "", fmt.Errorf("invalid SHA-256 pin hex: %w", err)
	}
	return p, nil
}

// NewPinnedHTTPClient constructs an http.Client that verifies the hub's TLS SPKI public-key SHA-256
// fingerprint when pinSHA256 is non-empty. Mismatched pins are rejected with ErrTLSPinMismatch.
func NewPinnedHTTPClient(pinSHA256 string) (*http.Client, error) {
	normPin, err := NormalizePin(pinSHA256)
	if err != nil {
		return nil, err
	}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if normPin != "" {
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
			// Self-signed LAN hubs are authenticated via SPKI public-key pin below.
			InsecureSkipVerify: true, //nolint:gosec // Explicitly verified in VerifyConnection against SPKI SHA-256 pin.
			VerifyConnection: func(cs tls.ConnectionState) error {
				if len(cs.PeerCertificates) == 0 {
					return fmt.Errorf("%w: server presented no TLS certificate", ErrTLSPinMismatch)
				}
				der, err := x509.MarshalPKIXPublicKey(cs.PeerCertificates[0].PublicKey)
				if err != nil {
					return fmt.Errorf("%w: marshal peer public key: %v", ErrTLSPinMismatch, err)
				}
				sum := sha256.Sum256(der)
				got := hex.EncodeToString(sum[:])
				if got != normPin {
					return fmt.Errorf("%w: expected %s, got %s", ErrTLSPinMismatch, normPin, got)
				}
				return nil
			},
		}
	} else {
		tr.TLSClientConfig = &tls.Config{
			MinVersion: tls.VersionTLS12,
		}
	}
	return &http.Client{
		Transport: tr,
		Timeout:   0, // Streaming transfers and SSE streams use request contexts rather than a fixed client timeout.
	}, nil
}

// Connect exchanges a 10-minute single-use connect code for a device bearer token and persists the client config.
// Neither the connect code nor the returned bearer token is ever logged.
func Connect(ctx context.Context, opts ConnectOptions) (*Config, error) {
	hubURL := strings.TrimRight(strings.TrimSpace(opts.HubURL), "/")
	if hubURL == "" {
		return nil, errors.New("hub URL is required")
	}
	code := strings.TrimSpace(opts.Code)
	if code == "" {
		return nil, errors.New("connect code is required")
	}
	normPin, err := NormalizePin(opts.PinSHA256)
	if err != nil {
		return nil, err
	}

	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient, err = NewPinnedHTTPClient(normPin)
		if err != nil {
			return nil, err
		}
	}

	payload, err := json.Marshal(map[string]string{"code": code})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, hubURL+"/api/v1/connect-codes/exchange", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("read exchange response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, parseAPIError(resp.StatusCode, body)
	}

	var res struct {
		Token struct {
			ID         string `json:"id"`
			DeviceName string `json:"device_name"`
		} `json:"token"`
		BearerToken string `json:"bearer_token"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, fmt.Errorf("decode exchange response: %w", err)
	}
	if res.BearerToken == "" || res.Token.ID == "" {
		return nil, errors.New("hub returned empty device token")
	}

	cfg := &Config{
		HubURL:                 hubURL,
		TokenID:                res.Token.ID,
		DeviceName:             res.Token.DeviceName,
		PinSHA256:              normPin,
		SyncDir:                opts.SyncDir,
		StateDBPath:            opts.StateDBPath,
		MaxConcurrentTransfers: DefaultMaxConcurrentTransfers,
		BearerToken:            res.BearerToken,
	}

	if opts.ConfigPath != "" {
		kc := opts.Keychain
		if kc == nil {
			kc = DefaultKeychain
		}
		if err := SaveConfig(opts.ConfigPath, cfg, kc); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// SaveConfig writes cfg to path with 0600 permissions (0700 parent directory).
// If kc is non-nil and Set succeeds, the bearer token is stored in the keychain and omitted from disk.
func SaveConfig(path string, cfg *Config, kc KeychainStore) error {
	if cfg == nil {
		return errors.New("nil config")
	}
	toWrite := *cfg
	if kc != nil && toWrite.BearerToken != "" {
		if err := kc.Set(toWrite.KeychainKey(), toWrite.BearerToken); err == nil {
			toWrite.BearerToken = ""
			toWrite.TokenInKeychain = true
		}
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	raw, err := json.MarshalIndent(&toWrite, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config: %w", err)
	}
	raw = append(raw, '\n')

	tmp, err := os.CreateTemp(dir, ".onno-config-*")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		// On Windows Chmod may be a no-op for group/other bits; ignore only if unsupported.
		_ = err
	}
	if _, err := tmp.Write(raw); err != nil {
		return fmt.Errorf("write config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close config: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("rename config: %w", err)
	}
	_ = os.Chmod(path, 0o600)
	cleanup = false
	return nil
}

// LoadConfig reads a saved Config from path and resolves the bearer token from kc or ONNO_TOKEN.
func LoadConfig(path string, kc KeychainStore) (*Config, error) {
	raw, err := os.ReadFile(path) //nolint:gosec // Config path is provided by caller or default ~/.onno/client.json.
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if cfg.BearerToken == "" && cfg.TokenInKeychain {
		if kc == nil {
			kc = DefaultKeychain
		}
		if kc != nil {
			if tok, err := kc.Get(cfg.KeychainKey()); err == nil && tok != "" {
				cfg.BearerToken = tok
			}
		}
	}
	if envTok := strings.TrimSpace(os.Getenv("ONNO_TOKEN")); envTok != "" && cfg.BearerToken == "" {
		cfg.BearerToken = envTok
	}
	if envURL := strings.TrimSpace(os.Getenv("ONNO_URL")); envURL != "" && cfg.HubURL == "" {
		cfg.HubURL = strings.TrimRight(envURL, "/")
	}
	return &cfg, nil
}

// DefaultConfigPath returns $ONNO_CONFIG when set, else $ONNO_DATA_DIR/client.json or ~/.onno/client.json.
func DefaultConfigPath() string {
	if env := strings.TrimSpace(os.Getenv("ONNO_CONFIG")); env != "" {
		return env
	}
	return filepath.Join(defaultClientDir(), "client.json")
}

// DefaultStateDBPath returns ~/.onno/sync-state.db (or $ONNO_DATA_DIR/sync-state.db).
func DefaultStateDBPath() string {
	return filepath.Join(defaultClientDir(), "sync-state.db")
}

// DefaultSyncDir returns ~/Onno.
func DefaultSyncDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "Onno"
	}
	return filepath.Join(home, "Onno")
}

func defaultClientDir() string {
	if env := strings.TrimSpace(os.Getenv("ONNO_DATA_DIR")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".onno"
	}
	return filepath.Join(home, ".onno")
}
