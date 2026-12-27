package mcp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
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

const (
	maxStdioLineBytes = 10 * 1024 * 1024 // 10 MiB to accommodate 4 MiB JSON-escaped writes
)

// StdioConfig configures the local stdio-to-Streamable-HTTP MCP bridge (`onno mcp`).
type StdioConfig struct {
	HubURL     string
	Token      string
	TLSPin     string
	ConfigPath string
	HTTPClient *http.Client
}

// StoredCredentials is the 0600 JSON config format for headless / local MCP bridge configuration.
// When an OS keychain is available, Token is stored in the OS keychain and omitted from disk.
type StoredCredentials struct {
	URL             string `json:"url"`
	Token           string `json:"token,omitempty"`
	TokenInKeychain bool   `json:"token_in_keychain,omitempty"`
	TLSPin          string `json:"tls_pin,omitempty"`
}

// KeychainKey returns the deterministic OS keychain key for this MCP bridge config.
func (c StoredCredentials) KeychainKey() string {
	return "onno:mcp:" + strings.TrimRight(strings.TrimSpace(c.URL), "/")
}

// DefaultKeychain is the OS keychain store used by WriteStdioConfig/LoadStdioConfig.
// Falls back cleanly to 0600 file storage when unavailable.
var DefaultKeychain keychain.Store = mcpDefaultKeychain{}

type mcpDefaultKeychain struct{}

func (mcpDefaultKeychain) Get(key string) (string, error) { return keychain.Default().Get(key) }
func (mcpDefaultKeychain) Set(key, secret string) error   { return keychain.Default().Set(key, secret) }
func (mcpDefaultKeychain) Delete(key string) error        { return keychain.Default().Delete(key) }

// DefaultConfigPath returns the default 0600 config file path (~/.onno/mcp.json).
func DefaultConfigPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".onno", "mcp.json")
	}
	return filepath.Join(home, ".onno", "mcp.json")
}

// WriteStdioConfig writes credentials to path with 0600 file permissions (0700 parent dir).
// If the OS keychain succeeds, the bearer token is stored in the keychain and omitted from disk.
func WriteStdioConfig(path string, creds StoredCredentials) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	toWrite := creds
	if DefaultKeychain != nil && strings.TrimSpace(toWrite.Token) != "" && strings.TrimSpace(toWrite.URL) != "" {
		if err := DefaultKeychain.Set(toWrite.KeychainKey(), toWrite.Token); err == nil {
			toWrite.Token = ""
			toWrite.TokenInKeychain = true
		}
	}
	raw, err := json.MarshalIndent(toWrite, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return fmt.Errorf("write config file: %w", err)
	}
	return nil
}

// LoadStdioConfig resolves HubURL, Token, and TLSPin from explicit flags, environment variables
// (ONNO_URL, ONNO_TOKEN, ONNO_TLS_PIN), and the 0600 JSON config file.
func LoadStdioConfig(cfg StdioConfig) (StdioConfig, error) {
	resolved := cfg

	// Load config file fallback if any field is still empty.
	cfgPath := strings.TrimSpace(resolved.ConfigPath)
	if cfgPath == "" {
		cfgPath = strings.TrimSpace(os.Getenv("ONNO_CONFIG"))
	}
	if cfgPath == "" {
		cfgPath = DefaultConfigPath()
	}

	var fileCreds StoredCredentials
	if raw, err := os.ReadFile(cfgPath); err == nil { //nolint:gosec // cfgPath is user-configured or ~/.onno/mcp.json.
		_ = json.Unmarshal(raw, &fileCreds)
	}

	if strings.TrimSpace(resolved.HubURL) == "" {
		resolved.HubURL = strings.TrimSpace(os.Getenv("ONNO_URL"))
	}
	if strings.TrimSpace(resolved.HubURL) == "" {
		resolved.HubURL = strings.TrimSpace(fileCreds.URL)
	}

	if strings.TrimSpace(resolved.Token) == "" {
		resolved.Token = strings.TrimSpace(os.Getenv("ONNO_TOKEN"))
	}
	if strings.TrimSpace(resolved.Token) == "" && fileCreds.TokenInKeychain && DefaultKeychain != nil {
		if tok, err := DefaultKeychain.Get(fileCreds.KeychainKey()); err == nil && strings.TrimSpace(tok) != "" {
			resolved.Token = strings.TrimSpace(tok)
		}
	}
	if strings.TrimSpace(resolved.Token) == "" {
		resolved.Token = strings.TrimSpace(fileCreds.Token)
	}

	if strings.TrimSpace(resolved.TLSPin) == "" {
		resolved.TLSPin = strings.TrimSpace(os.Getenv("ONNO_TLS_PIN"))
	}
	if strings.TrimSpace(resolved.TLSPin) == "" {
		resolved.TLSPin = strings.TrimSpace(fileCreds.TLSPin)
	}

	if resolved.HubURL == "" {
		return resolved, errors.New("hub URL required (set --url, ONNO_URL, or config file)")
	}
	if resolved.Token == "" {
		return resolved, errors.New("bearer token required (set --token, ONNO_TOKEN, or config file)")
	}
	resolved.HubURL = strings.TrimRight(resolved.HubURL, "/")
	return resolved, nil
}

// NewPinnedHTTPClient returns an http.Client enforcing SPKI SHA-256 public-key pinning when tlsPin is non-empty.
func NewPinnedHTTPClient(tlsPin string) (*http.Client, error) {
	pin := normalizeTLSPin(tlsPin)
	if pin == "" {
		return &http.Client{Timeout: 0}, nil
	}
	if len(pin) != 64 {
		return nil, fmt.Errorf("invalid TLS pin: expected 64 hex characters (SHA-256), got %d", len(pin))
	}
	if _, err := hex.DecodeString(pin); err != nil {
		return nil, fmt.Errorf("invalid TLS pin hex: %w", err)
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: true, //nolint:gosec // Self-signed hub cert verified via SPKI SHA-256 pin in VerifyConnection.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("tls pin verification failed: server presented no certificate")
			}
			fp, err := spkiFingerprintSHA256(cs.PeerCertificates[0])
			if err != nil {
				return fmt.Errorf("tls pin verification failed: %w", err)
			}
			if subtle.ConstantTimeCompare([]byte(fp), []byte(pin)) != 1 {
				return fmt.Errorf("tls public key pin mismatch: got %s, want %s", fp, pin)
			}
			return nil
		},
	}
	return &http.Client{Transport: transport, Timeout: 0}, nil
}

func normalizeTLSPin(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	s = strings.TrimPrefix(s, "sha256:")
	s = strings.ReplaceAll(s, ":", "")
	return s
}

func spkiFingerprintSHA256(cert *x509.Certificate) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// RunStdio reads newline-delimited JSON-RPC 2.0 messages from stdin, forwards them to the hub's
// Streamable HTTP /mcp endpoint, and writes JSON-RPC responses to stdout. Never logs tokens.
func RunStdio(ctx context.Context, cfg StdioConfig, stdin io.Reader, stdout, stderr io.Writer) error {
	resolved, err := LoadStdioConfig(cfg)
	if err != nil {
		return err
	}
	client := resolved.HTTPClient
	if client == nil {
		client, err = NewPinnedHTTPClient(resolved.TLSPin)
		if err != nil {
			return err
		}
	}

	endpoint := resolved.HubURL + "/mcp"
	scanner := bufio.NewScanner(stdin)
	scanner.Buffer(make([]byte, 64*1024), maxStdioLineBytes)

	var sessionID string

	for scanner.Scan() {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}

		// Extract ID (if any) so transport/HTTP errors can still return a valid JSON-RPC error response.
		var envelope struct {
			ID json.RawMessage `json:"id"`
		}
		_ = json.Unmarshal(line, &envelope)
		hasID := len(envelope.ID) > 0 && string(envelope.ID) != "null"

		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(line))
		if err != nil {
			if hasID {
				writeStdioError(stdout, envelope.ID, CodeInternalError, "failed to construct hub request")
			}
			continue
		}
		req.Header.Set("Authorization", "Bearer "+resolved.Token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if sessionID != "" {
			req.Header.Set("Mcp-Session-Id", sessionID)
		}

		resp, err := client.Do(req)
		if err != nil {
			if hasID {
				writeStdioError(stdout, envelope.ID, CodeInternalError, fmt.Sprintf("hub request failed: %v", err))
			} else if stderr != nil {
				_, _ = fmt.Fprintf(stderr, "onno mcp: hub request failed: %v\n", err)
			}
			continue
		}

		if sid := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); sid != "" {
			sessionID = sid
		}

		if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusNoContent {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			continue
		}

		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if strings.Contains(ct, "text/event-stream") {
				forwardSSEToStdout(resp.Body, stdout)
				_ = resp.Body.Close()
				continue
			}
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxStdioLineBytes))
			_ = resp.Body.Close()
			if readErr != nil {
				if hasID {
					writeStdioError(stdout, envelope.ID, CodeInternalError, "failed to read hub response")
				}
				continue
			}
			compact := bytes.TrimSpace(body)
			if len(compact) > 0 {
				var buf bytes.Buffer
				if err := json.Compact(&buf, compact); err == nil {
					_, _ = stdout.Write(buf.Bytes())
					_, _ = stdout.Write([]byte("\n"))
				} else {
					_, _ = stdout.Write(compact)
					_, _ = stdout.Write([]byte("\n"))
				}
			}
			continue
		}

		// Non-2xx HTTP response (e.g. 401 unauthorized, 429 rate limited).
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		_ = resp.Body.Close()
		if hasID {
			msg := fmt.Sprintf("hub returned HTTP %d", resp.StatusCode)
			var apiErr struct {
				Error struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if json.Unmarshal(errBody, &apiErr) == nil && apiErr.Error.Message != "" {
				msg = fmt.Sprintf("HTTP %d (%s): %s", resp.StatusCode, apiErr.Error.Code, apiErr.Error.Message)
			}
			writeStdioError(stdout, envelope.ID, -32000-resp.StatusCode, msg)
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	return nil
}

func forwardSSEToStdout(r io.Reader, stdout io.Writer) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), maxStdioLineBytes)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "data:") {
			data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
			if data != "" {
				_, _ = io.WriteString(stdout, data+"\n")
			}
		}
	}
}

func writeStdioError(stdout io.Writer, id json.RawMessage, code int, message string) {
	resp := JSONRPCResponse{
		JSONRPC: "2.0",
		ID:      id,
		Error: &JSONRPCError{
			Code:    code,
			Message: message,
		},
	}
	raw, err := json.Marshal(resp)
	if err != nil {
		return
	}
	_, _ = stdout.Write(raw)
	_, _ = stdout.Write([]byte("\n"))
}
