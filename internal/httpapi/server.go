package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/blobs"
	"github.com/onno-drive/onno/internal/drive"
	"github.com/onno-drive/onno/internal/mcp"
	"github.com/onno-drive/onno/internal/store"
	"github.com/onno-drive/onno/web"
)

// ServerConfig configures the HTTP API & embedded Web UI server.
type ServerConfig struct {
	Version           string
	ListenAddr        string
	ACMEHTTPAddr      string
	DataDir           string
	Domain            string
	BehindProxy       bool
	TrustedProxies    []string
	AllowInsecureHTTP bool
	LocalLoopbackHTTP bool
	Logger            *slog.Logger
	Clock             func() time.Time
	BlobStore         blobs.BlobStore
	Drive             *drive.Service
}

// Server serves the /api/v1 REST API and the embedded React Web UI.
type Server struct {
	cfg            ServerConfig
	store          *store.Store
	auth           *auth.Service
	blobs          blobs.BlobStore
	drive          *drive.Service
	mcpHandler     *mcp.Handler
	limiter        *TokenRateLimiter
	trustedProxies []netip.Prefix
	behindProxy    bool
	tlsMode        TLSMode
	tlsMu          sync.RWMutex
	tlsFingerprint string
	tlsCert        *tls.Certificate
	activityMu       sync.RWMutex
	deviceActivity   map[string]*deviceActivityRecord
	sharingMu        sync.RWMutex
	sharingCfg       store.SharingConfig
	sharingSrv       *http.Server
	actualListenAddr string
	actualShareAddr  string
	runningLive      bool
	logger           *slog.Logger
	handler          http.Handler
}

// DeviceIgnoredItem represents a single local ignored/skipped path reported by a connected sync device.
type DeviceIgnoredItem struct {
	Path   string `json:"path"`
	Rule   string `json:"rule"`
	Reason string `json:"reason"`
}

type deviceActivityRecord struct {
	TokenID    string
	UserID     string
	DeviceName string
	ClientMode string
	LastSeenAt time.Time
	Ignored    []DeviceIgnoredItem
}

// NewServer constructs a configured Server ready to serve requests or be tested via httptest.
func NewServer(st *store.Store, authSvc *auth.Service, cfg ServerConfig) (*Server, error) {
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	if cfg.Version == "" {
		cfg.Version = "0.1.0-dev"
	}
	if cfg.ListenAddr == "" {
		cfg.ListenAddr = "127.0.0.1:8080"
	}

	trusted, err := ParseTrustedProxies(cfg.TrustedProxies)
	if err != nil {
		return nil, err
	}
	mode, err := ResolveTLSMode(TLSConfig{
		ListenAddr:        cfg.ListenAddr,
		DataDir:           cfg.DataDir,
		Domain:            cfg.Domain,
		BehindProxy:       cfg.BehindProxy,
		TrustedProxies:    cfg.TrustedProxies,
		AllowInsecureHTTP: cfg.AllowInsecureHTTP,
		Now:               cfg.Clock,
	})
	if err != nil {
		return nil, err
	}

	settings := store.DefaultHubSettings()
	if meta, err := st.GetHubMeta(context.Background()); err == nil {
		settings = meta.Settings
	}

	bs := cfg.BlobStore
	if bs == nil {
		dataDir := cfg.DataDir
		if dataDir == "" {
			dataDir = "."
		}
		var err error
		bs, err = blobs.NewLocalStore(dataDir, blobs.LocalOptions{
			ReservePolicy: blobs.ReservePolicy{
				Percent:  settings.DiskReservePercent,
				MinBytes: settings.DiskReserveMinBytes,
				MaxBytes: settings.DiskReserveMaxBytes,
			},
		})
		if err != nil {
			return nil, err
		}
	}
	drv := cfg.Drive
	if drv == nil {
		drv = drive.NewService(st, bs, authSvc, drive.Options{Clock: cfg.Clock})
	}
	// Wire immediate SSE stream disconnection on token revocation or user disable.
	authSvc.OnTokenRevoked(drv.Events().RevokeToken)
	authSvc.OnUserDisabled(drv.Events().RevokeUser)

	s := &Server{
		cfg:            cfg,
		store:          st,
		auth:           authSvc,
		blobs:          bs,
		drive:          drv,
		limiter:        NewTokenRateLimiter(settings.AgentReadsPerMin, settings.AgentWritesPerMin, cfg.Clock),
		trustedProxies: trusted,
		behindProxy:    cfg.BehindProxy,
		tlsMode:        mode,
		deviceActivity: make(map[string]*deviceActivityRecord),
		sharingCfg:     settings.Sharing,
		logger:         cfg.Logger,
	}
	s.mcpHandler = mcp.NewHandler(authSvc, drv, mcp.HandlerOptions{
		Version:     cfg.Version,
		RateLimiter: s.limiter,
		Clock:       cfg.Clock,
		ClientIPFn:  s.clientIP,
	})
	authSvc.OnTokenRevoked(s.mcpHandler.RevokeToken)
	authSvc.OnUserDisabled(s.mcpHandler.RevokeUser)
	if mode == TLSModeSelfSigned && cfg.DataDir != "" {
		certDir := filepath.Join(cfg.DataDir, "certs")
		if tlsCert, fp, certErr := EnsureSelfSignedCert(certDir, cfg.Clock); certErr == nil {
			s.tlsCert = &tlsCert
			s.tlsFingerprint = fp
		}
	}
	s.handler = s.buildHandler()
	return s, nil
}

// TLSFingerprintSHA256 returns the hub's self-signed SPKI public-key SHA-256 fingerprint (empty unless self-signed TLS).
func (s *Server) TLSFingerprintSHA256() string {
	s.tlsMu.RLock()
	defer s.tlsMu.RUnlock()
	return s.tlsFingerprint
}

// LANURLs returns reachable non-loopback hub URLs for pairing second devices (empty if listening strictly on loopback).
func (s *Server) LANURLs() []string {
	return AdvertisedLANURLs(s.cfg.ListenAddr, s.tlsMode, s.cfg.Domain)
}

// Handler returns the root http.Handler (useful for httptest).
func (s *Server) Handler() http.Handler { return s.handler }

// TLSMode returns the resolved TLS mode.
func (s *Server) TLSMode() TLSMode { return s.tlsMode }

// RateLimiter returns the per-token rate limiter.
func (s *Server) RateLimiter() *TokenRateLimiter { return s.limiter }

// Drive returns the underlying DriveService.
func (s *Server) Drive() *drive.Service { return s.drive }

func (s *Server) buildHandler() http.Handler {
	mux := http.NewServeMux()

	// Public, Prompt & Passwordless Onboarding endpoints
	mux.HandleFunc("GET /prompt.md", s.handlePromptMD)
	mux.HandleFunc("GET /api/v1/health", s.handleHealth)
	mux.HandleFunc("POST /api/v1/setup", s.handleSetup)
	mux.HandleFunc("POST /api/v1/auth/login", s.handleLogin)
	mux.HandleFunc("POST /api/v1/auth/logout", s.requireAuth(s.handleLogout))
	mux.HandleFunc("POST /api/v1/auth/change-password", s.requireAuth(s.handleChangePassword))
	mux.HandleFunc("POST /api/v1/auth/link", s.requireOwner(s.handleCreateLoginLink))
	mux.HandleFunc("POST /api/v1/auth/link/redeem", s.handleRedeemLoginLink)
	mux.HandleFunc("GET /api/v1/sessions", s.requireAuth(s.handleListSessions))
	mux.HandleFunc("DELETE /api/v1/sessions/{id}", s.requireAuth(s.handleRevokeSession))
	mux.HandleFunc("GET /api/v1/onboarding/status", s.requireAuth(s.handleOnboardingStatus))
	mux.HandleFunc("POST /api/v1/agents/bootstrap", s.requireAuth(s.handleBootstrapAgent))

	// Sharing & Approval-Based Join Invites
	mux.HandleFunc("GET /api/v1/sharing", s.requireOwner(s.handleGetSharing))
	mux.HandleFunc("PUT /api/v1/sharing", s.requireOwner(s.handleUpdateSharing))
	mux.HandleFunc("GET /api/v1/join-invites", s.requireOwner(s.handleListJoinInvites))
	mux.HandleFunc("POST /api/v1/join-invites", s.requireOwner(s.handleCreateJoinInvite))
	mux.HandleFunc("POST /api/v1/join-invites/info", s.handleInspectJoinInvite)
	mux.HandleFunc("POST /api/v1/join-invites/claim", s.handleClaimJoinInvite)
	mux.HandleFunc("POST /api/v1/join-invites/poll", s.handlePollJoinInvite)
	mux.HandleFunc("POST /api/v1/join-invites/{id}/approve", s.requireOwner(s.handleApproveJoinInvite))
	mux.HandleFunc("POST /api/v1/join-invites/{id}/reject", s.requireOwner(s.handleRejectJoinInvite))

	// Legacy member invites & connect codes
	mux.HandleFunc("POST /api/v1/invites", s.requireAdmin(s.handleCreateInvite))
	mux.HandleFunc("POST /api/v1/invites/accept", s.handleAcceptInvite)
	mux.HandleFunc("POST /api/v1/connect-codes", s.requireSession(s.handleCreateConnectCode))
	mux.HandleFunc("POST /api/v1/connect-codes/exchange", s.handleExchangeConnectCode)

	// Tokens & Device selective sync folders
	mux.HandleFunc("GET /api/v1/tokens", s.requireAuth(s.handleListTokens))
	mux.HandleFunc("POST /api/v1/tokens", s.requireSession(s.handleCreateToken))
	mux.HandleFunc("DELETE /api/v1/tokens/{id}", s.requireAuth(s.handleRevokeToken))
	mux.HandleFunc("PUT /api/v1/tokens/{id}/grants", s.requireOwner(s.handleUpdateTokenGrants))
	mux.HandleFunc("GET /api/v1/devices/{id}/sync-folders", s.requireAuth(s.handleGetDeviceSyncFolders))
	mux.HandleFunc("PUT /api/v1/devices/{id}/sync-folders", s.requireAuth(s.handleSetDeviceSyncFolders))
	mux.HandleFunc("PUT /api/v1/devices/{id}/ignored", s.requireAuth(s.handleSetDeviceIgnored))
	mux.HandleFunc("GET /api/v1/ignored", s.requireAuth(s.handleListIgnored))

	// Files, Folders & Chunked Uploads
	mux.HandleFunc("GET /api/v1/entries", s.requireAuth(s.handleListEntries))
	mux.HandleFunc("GET /api/v1/files/meta", s.requireAuth(s.handleGetFileMeta))
	mux.HandleFunc("PATCH /api/v1/files/meta", s.requireAuth(s.handlePatchFileMeta))
	mux.HandleFunc("GET /api/v1/files/content", s.requireAuth(s.handleGetFileContent))
	mux.HandleFunc("POST /api/v1/folders", s.requireAuth(s.handleCreateFolder))
	mux.HandleFunc("POST /api/v1/files/move", s.requireAuth(s.handleMoveFile))
	mux.HandleFunc("DELETE /api/v1/files", s.requireAuth(s.handleDeleteFile))
	mux.HandleFunc("POST /api/v1/uploads", s.requireAuth(s.handleInitUpload))
	mux.HandleFunc("PUT /api/v1/uploads/{id}/chunks/{index}", s.requireAuth(s.handlePutUploadChunk))
	mux.HandleFunc("POST /api/v1/uploads/{id}/commit", s.requireAuth(s.handleCommitUpload))

	// History, Trash, Conflicts, Search & Real-Time Events (T-05)
	mux.HandleFunc("GET /api/v1/files/history", s.requireAuth(s.handleFileHistory))
	mux.HandleFunc("POST /api/v1/files/restore", s.requireAuth(s.handleFileRestore))
	mux.HandleFunc("GET /api/v1/trash", s.requireAuth(s.handleListTrash))
	mux.HandleFunc("DELETE /api/v1/trash/{entry_id}", s.requireAdmin(s.handlePermanentDeleteTrash))
	mux.HandleFunc("POST /api/v1/trash/empty", s.requireAdmin(s.handleEmptyTrash))
	mux.HandleFunc("GET /api/v1/conflicts", s.requireAuth(s.handleListConflicts))
	mux.HandleFunc("POST /api/v1/conflicts/{entry_id}/resolve", s.requireAuth(s.handleResolveConflict))
	mux.HandleFunc("GET /api/v1/search", s.requireAuth(s.handleSearch))
	mux.HandleFunc("GET /api/v1/changes", s.requireAuth(s.handleListChanges))
	mux.HandleFunc("GET /api/v1/events", s.requireAuth(s.handleEventsSSE))

	// MCP Streamable HTTP endpoint (T-06)
	mux.Handle("/mcp", s.mcpHandler)

	// Admin endpoints
	mux.HandleFunc("GET /api/v1/admin/settings", s.requireAdmin(s.handleGetSettings))
	mux.HandleFunc("PATCH /api/v1/admin/settings", s.requireAdmin(s.handleUpdateSettings))
	mux.HandleFunc("GET /api/v1/admin/users", s.requireAdmin(s.handleListUsers))
	mux.HandleFunc("POST /api/v1/admin/users/{id}/disable", s.requireAdmin(s.handleDisableUser))
	mux.HandleFunc("POST /api/v1/admin/users/{id}/reset-password", s.requireAdmin(s.handleResetUserPassword))
	mux.HandleFunc("PUT /api/v1/admin/users/{id}/grants", s.requireAdmin(s.handleSetUserGrants))
	mux.HandleFunc("GET /api/v1/audit", s.requireAdmin(s.handleListAudit))

	// Fallback: JSON 404 for unknown /api/* paths; embedded Web UI SPA otherwise.
	distSub, _ := fs.Sub(web.DistFS, "dist")
	fileServer := http.FileServer(http.FS(distSub))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeError(w, http.StatusNotFound, "not_found", "API endpoint not found", nil)
			return
		}
		// Serve static asset if present, otherwise SPA index.html.
		rel := strings.TrimPrefix(r.URL.Path, "/")
		if rel != "" {
			if f, err := distSub.Open(rel); err == nil {
				_ = f.Close()
				fileServer.ServeHTTP(w, r)
				return
			}
		}
		indexBytes, err := fs.ReadFile(distSub, "index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(indexBytes)
	})

	return s.loggingMiddleware(s.hostOriginMiddleware(mux))
}

// Run starts the HTTP/HTTPS server according to the configured TLS mode and blocks until ctx is canceled.
func (s *Server) Run(ctx context.Context) error {
	s.sharingMu.Lock()
	s.runningLive = true
	s.actualListenAddr = s.cfg.ListenAddr
	sharingCfg := s.sharingCfg
	s.sharingMu.Unlock()

	// If sharing was previously enabled, start the sharing TLS listener automatically.
	if sharingCfg.Mode != "" && sharingCfg.Mode != store.SharingModeOff {
		if err := s.startSharingListener(sharingCfg); err != nil {
			s.logger.Warn("failed to restore sharing listener on startup", "mode", sharingCfg.Mode, "err", err)
		}
	}

	httpSrv := &http.Server{
		Addr:              s.cfg.ListenAddr,
		Handler:           s.handler,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)

	var acmeHTTPServer *http.Server

	if s.cfg.LocalLoopbackHTTP && IsLoopbackListenAddr(s.cfg.ListenAddr) {
		s.logger.Info("starting local loopback hub", "url", s.LocalURL())
		go func() {
			errCh <- httpSrv.ListenAndServe()
		}()
	} else {
		switch s.tlsMode {
	case TLSModeAuto:
		acmeDir := filepath.Join(s.cfg.DataDir, "certs", "acme")
		tlsCfg, acmeMgr, err := BuildAutoTLSConfig(s.cfg.Domain, acmeDir)
		if err != nil {
			return err
		}
		httpSrv.TLSConfig = tlsCfg
		acmeAddr := strings.TrimSpace(s.cfg.ACMEHTTPAddr)
		if acmeAddr == "" {
			acmeAddr = ":80"
		}
		if acmeAddr != "off" {
			acmeHTTPServer = &http.Server{
				Addr:              acmeAddr,
				Handler:           acmeMgr.HTTPHandler(nil),
				ReadHeaderTimeout: 15 * time.Second,
			}
			s.logger.Info("starting ACME HTTP-01 challenge & HTTPS redirect listener", "addr", acmeAddr, "domain", s.cfg.Domain)
			go func() {
				if err := acmeHTTPServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
					s.logger.Warn("ACME HTTP-01 listener exited", "addr", acmeAddr, "err", err)
				}
			}()
		}
		s.logger.Info("starting hub with auto-TLS", "addr", s.cfg.ListenAddr, "domain", s.cfg.Domain)
		go func() {
			errCh <- httpSrv.ListenAndServeTLS("", "")
		}()
	case TLSModeSelfSigned:
		var (
			tlsCert tls.Certificate
			fp      string
			err     error
		)
		s.tlsMu.RLock()
		if s.tlsCert != nil && s.tlsFingerprint != "" {
			tlsCert = *s.tlsCert
			fp = s.tlsFingerprint
		}
		s.tlsMu.RUnlock()
		if fp == "" {
			certDir := filepath.Join(s.cfg.DataDir, "certs")
			tlsCert, fp, err = EnsureSelfSignedCert(certDir, s.cfg.Clock)
			if err != nil {
				return err
			}
			s.tlsMu.Lock()
			s.tlsCert = &tlsCert
			s.tlsFingerprint = fp
			s.tlsMu.Unlock()
		}
		httpSrv.TLSConfig = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{tlsCert},
		}
		lanURLs := s.LANURLs()
		s.logger.Info("starting hub with self-signed TLS (browsers/phones will show a certificate warning; use --domain or Tailscale for trusted HTTPS)",
			"addr", s.cfg.ListenAddr,
			"pubkey_sha256", fp,
			"lan_urls", strings.Join(lanURLs, ", "),
		)
		if IsLoopbackListenAddr(s.cfg.ListenAddr) {
			s.logger.Info("hub is bound to loopback only; restart with --listen 0.0.0.0:8443 to connect a second device on your LAN")
		}
		go func() {
			errCh <- httpSrv.ListenAndServeTLS("", "")
		}()
	case TLSModeProxy:
		s.logger.Info("starting hub behind reverse proxy", "addr", s.cfg.ListenAddr)
		go func() {
			errCh <- httpSrv.ListenAndServe()
		}()
	case TLSModeInsecure:
		if err := ValidatePlaintextAllowed(s.cfg.ListenAddr, s.cfg.AllowInsecureHTTP); err != nil {
			return err
		}
		s.logger.Warn("WARNING: starting hub in INSECURE plaintext HTTP mode (--allow-insecure-http)", "addr", s.cfg.ListenAddr)
		go func() {
			errCh <- httpSrv.ListenAndServe()
		}()
		default:
			return fmt.Errorf("unsupported TLS mode %q", s.tlsMode)
		}
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if acmeHTTPServer != nil {
			_ = acmeHTTPServer.Shutdown(shutdownCtx)
		}
		s.sharingMu.Lock()
		shareSrv := s.sharingSrv
		s.sharingSrv = nil
		s.sharingMu.Unlock()
		if shareSrv != nil {
			_ = shareSrv.Shutdown(shutdownCtx)
		}
		return httpSrv.Shutdown(shutdownCtx)
	case err := <-errCh:
		if acmeHTTPServer != nil {
			_ = acmeHTTPServer.Close()
		}
		s.sharingMu.Lock()
		shareSrv := s.sharingSrv
		s.sharingSrv = nil
		s.sharingMu.Unlock()
		if shareSrv != nil {
			_ = shareSrv.Close()
		}
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}
