package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/onno-drive/onno/internal/store"
)

// SharingStatus summarizes the hub's current sharing configuration and active reachability URLs.
type SharingStatus struct {
	Mode                 string   `json:"mode"`
	HostName             string   `json:"host_name"`
	LocalURL             string   `json:"local_url"`
	ShareURLs            []string `json:"share_urls"`
	Domain               string   `json:"domain,omitempty"`
	PublicURL            string   `json:"public_url,omitempty"`
	ListenAddr           string   `json:"listen_addr,omitempty"`
	TLSFingerprintSHA256 string   `json:"tls_fingerprint_sha256,omitempty"`
	SelfSignedWarning    bool     `json:"self_signed_warning"`
	FirewallConfirmed    bool     `json:"firewall_confirmed"`
	Active               bool     `json:"active"`
}

// CurrentSharingConfig returns a copy of the hub's current sharing configuration.
func (s *Server) CurrentSharingConfig() store.SharingConfig {
	s.sharingMu.RLock()
	defer s.sharingMu.RUnlock()
	cfg := s.sharingCfg
	if cfg.Mode == "" {
		cfg.Mode = store.SharingModeOff
	}
	return cfg
}

// LocalURL returns the host's loopback URL (e.g. http://127.0.0.1:8443).
func (s *Server) LocalURL() string {
	s.sharingMu.RLock()
	addr := s.actualListenAddr
	s.sharingMu.RUnlock()
	if addr == "" {
		addr = s.cfg.ListenAddr
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		port = "8443"
		host = "127.0.0.1"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "127.0.0.1"
	}
	scheme := "https"
	if s.tlsMode == TLSModeProxy || s.tlsMode == TLSModeInsecure || (IsLoopbackListenAddr(addr) && s.cfg.LocalLoopbackHTTP) {
		scheme = "http"
	}
	return fmt.Sprintf("%s://%s:%s", scheme, host, port)
}

// HostName returns the hub's configured human-friendly host name.
func (s *Server) HostName(ctx context.Context) string {
	if meta, err := s.store.GetHubMeta(ctx); err == nil && strings.TrimSpace(meta.Settings.HostName) != "" {
		return strings.TrimSpace(meta.Settings.HostName)
	}
	if hn, err := os.Hostname(); err == nil && strings.TrimSpace(hn) != "" {
		return strings.TrimSpace(hn)
	}
	return "Onno Hub"
}

// SharingStatusSnapshot builds the current SharingStatus payload.
func (s *Server) SharingStatusSnapshot(ctx context.Context) SharingStatus {
	cfg := s.CurrentSharingConfig()
	s.sharingMu.RLock()
	active := s.sharingSrv != nil
	actualShareAddr := s.actualShareAddr
	s.sharingMu.RUnlock()

	shareURLs := make([]string, 0)
	if cfg.Mode != store.SharingModeOff {
		if cfg.PublicURL != "" {
			shareURLs = append(shareURLs, strings.TrimRight(cfg.PublicURL, "/"))
		} else if cfg.Mode == store.SharingModeDomain && cfg.Domain != "" {
			shareURLs = append(shareURLs, "https://"+strings.TrimSpace(cfg.Domain))
		} else {
			listen := actualShareAddr
			if listen == "" {
				listen = cfg.ListenAddr
			}
			if listen == "" {
				listen = "0.0.0.0:8444"
			}
			urls := AdvertisedLANURLs(listen, TLSModeSelfSigned, cfg.Domain)
			if len(urls) == 0 && IsLoopbackListenAddr(listen) {
				if host, port, err := net.SplitHostPort(listen); err == nil && port != "" {
					if host == "" {
						host = "127.0.0.1"
					}
					urls = []string{"https://" + net.JoinHostPort(host, port)}
				}
			}
			shareURLs = append(shareURLs, urls...)
		}
	} else if !IsLoopbackListenAddr(s.cfg.ListenAddr) {
		shareURLs = append(shareURLs, s.LANURLs()...)
		active = true
	}

	fp := s.TLSFingerprintSHA256()
	selfSigned := cfg.Mode == store.SharingModeLAN || (cfg.Mode == store.SharingModeTailscale && cfg.PublicURL == "") || (cfg.Mode == store.SharingModeOff && s.tlsMode == TLSModeSelfSigned)

	return SharingStatus{
		Mode:                 cfg.Mode,
		HostName:             s.HostName(ctx),
		LocalURL:             s.LocalURL(),
		ShareURLs:            shareURLs,
		Domain:               cfg.Domain,
		PublicURL:            cfg.PublicURL,
		ListenAddr:           cfg.ListenAddr,
		TLSFingerprintSHA256: fp,
		SelfSignedWarning:    selfSigned,
		FirewallConfirmed:    cfg.FirewallConfirmed,
		Active:               active,
	}
}

// ApplySharingConfig validates, persists, and dynamically starts/stops the network sharing listener.
func (s *Server) ApplySharingConfig(ctx context.Context, cfg store.SharingConfig, startListener bool) (SharingStatus, error) {
	cfg.Mode = strings.ToLower(strings.TrimSpace(cfg.Mode))
	if cfg.Mode == "" {
		cfg.Mode = store.SharingModeOff
	}
	switch cfg.Mode {
	case store.SharingModeOff, store.SharingModeLAN, store.SharingModeTailscale, store.SharingModeDomain:
	default:
		return SharingStatus{}, fmt.Errorf("invalid sharing mode %q (expected off, lan, tailscale, or domain)", cfg.Mode)
	}

	cfg.Domain = strings.TrimSpace(cfg.Domain)
	cfg.PublicURL = strings.TrimRight(strings.TrimSpace(cfg.PublicURL), "/")
	cfg.ListenAddr = strings.TrimSpace(cfg.ListenAddr)
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "0.0.0.0:8444"
	}
	if cfg.Mode == store.SharingModeDomain && cfg.Domain == "" && cfg.PublicURL == "" {
		return SharingStatus{}, errors.New("domain mode requires a domain name")
	}

	// Ensure self-signed cert exists when LAN or Tailscale sharing is enabled.
	if (cfg.Mode == store.SharingModeLAN || cfg.Mode == store.SharingModeTailscale) && s.cfg.DataDir != "" {
		if err := s.ensureSelfSignedCertLoaded(); err != nil {
			return SharingStatus{}, err
		}
	}

	// Persist in hub_meta.
	meta, err := s.store.GetHubMeta(ctx)
	if err != nil {
		return SharingStatus{}, err
	}
	meta.Settings.Sharing = cfg
	if err := s.store.UpdateSettings(ctx, meta.Settings); err != nil {
		return SharingStatus{}, err
	}

	s.sharingMu.Lock()
	s.sharingCfg = cfg
	oldSrv := s.sharingSrv
	s.sharingSrv = nil
	s.actualShareAddr = ""
	s.sharingMu.Unlock()

	if oldSrv != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = oldSrv.Shutdown(shutCtx)
		cancel()
	}

	if startListener && cfg.Mode != store.SharingModeOff {
		if err := s.startSharingListener(cfg); err != nil {
			return SharingStatus{}, err
		}
	}

	return s.SharingStatusSnapshot(ctx), nil
}

func (s *Server) ensureSelfSignedCertLoaded() error {
	s.tlsMu.RLock()
	hasCert := s.tlsCert != nil && s.tlsFingerprint != ""
	s.tlsMu.RUnlock()
	if hasCert {
		return nil
	}
	certDir := filepath.Join(s.cfg.DataDir, "certs")
	tlsCert, fp, err := EnsureSelfSignedCert(certDir, s.cfg.Clock)
	if err != nil {
		return err
	}
	s.tlsMu.Lock()
	s.tlsCert = &tlsCert
	s.tlsFingerprint = fp
	s.tlsMu.Unlock()
	return nil
}

func (s *Server) startSharingListener(cfg store.SharingConfig) error {
	if err := s.ensureSelfSignedCertLoaded(); err != nil && cfg.Mode != store.SharingModeDomain {
		return err
	}

	var tlsCfg *tls.Config
	if cfg.Mode == store.SharingModeDomain && cfg.Domain != "" {
		acmeDir := filepath.Join(s.cfg.DataDir, "certs", "acme")
		acTLS, _, err := BuildAutoTLSConfig(cfg.Domain, acmeDir)
		if err != nil {
			return err
		}
		tlsCfg = acTLS
	} else {
		s.tlsMu.RLock()
		cert := s.tlsCert
		s.tlsMu.RUnlock()
		if cert == nil {
			return errors.New("self-signed TLS certificate unavailable")
		}
		tlsCfg = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{*cert},
		}
	}

	ln, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("bind sharing listener %s: %w", cfg.ListenAddr, err)
	}
	tlsLn := tls.NewListener(ln, tlsCfg)
	srv := &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	s.sharingMu.Lock()
	s.sharingSrv = srv
	s.actualShareAddr = ln.Addr().String()
	s.sharingMu.Unlock()

	s.logger.Info("started sharing TLS listener", "mode", cfg.Mode, "addr", ln.Addr().String())
	go func() {
		if err := srv.Serve(tlsLn); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.logger.Warn("sharing listener exited", "err", err)
		}
	}()
	return nil
}

// BuildJoinCommands generates copy-paste Windows and macOS/Linux commands for a 24h single-use join invite.
// Zero long-lived tokens are embedded in the commands.
func BuildJoinCommands(hubURL, code, pin string) (winCmd, unixCmd string) {
	joinArgs := fmt.Sprintf("join %s --code %s", hubURL, code)
	if strings.TrimSpace(pin) != "" {
		joinArgs += fmt.Sprintf(" --pin %s", strings.TrimSpace(pin))
	}
	winCmd = fmt.Sprintf(
		`if (-not (Get-Command onno -ErrorAction SilentlyContinue)) { irm https://raw.githubusercontent.com/obhisaysavi/Onno/main/scripts/install.ps1 | iex }; onno %s`,
		joinArgs,
	)
	unixCmd = fmt.Sprintf(
		`command -v onno >/dev/null 2>&1 || (curl -fsSL https://raw.githubusercontent.com/obhisaysavi/Onno/main/scripts/install.sh | sh); onno %s`,
		joinArgs,
	)
	return winCmd, unixCmd
}
