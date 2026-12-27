package httpapi

import (
	"net/http"
	"strconv"
	"time"

	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/store"
)

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	meta, err := s.store.GetHubMeta(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to read hub metadata", nil)
		return
	}
	setupReq, err := s.auth.SetupRequired(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "store_error", "failed to check setup state", nil)
		return
	}
	sharing := s.SharingStatusSnapshot(r.Context())
	resp := map[string]any{
		"status":                "ok",
		"version":               s.cfg.Version,
		"instance_id":           meta.InstanceID,
		"host_name":             sharing.HostName,
		"setup_required":        setupReq,
		"tls_mode":              string(s.tlsMode),
		"sharing_mode":          sharing.Mode,
		"local_url":             sharing.LocalURL,
		"share_urls":            sharing.ShareURLs,
		"insecure_http_warning": s.tlsMode == TLSModeInsecure,
		"listen_is_loopback":    IsLoopbackListenAddr(s.cfg.ListenAddr),
	}
	if fp := s.TLSFingerprintSHA256(); fp != "" {
		resp["tls_fingerprint_sha256"] = fp
	}
	if lanURLs := s.LANURLs(); len(lanURLs) > 0 {
		resp["lan_urls"] = lanURLs
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) getDeviceActivity(tokenID string) *deviceActivityRecord {
	s.activityMu.RLock()
	defer s.activityMu.RUnlock()
	if rec, ok := s.deviceActivity[tokenID]; ok {
		cp := *rec
		return &cp
	}
	return nil
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SetupCode string `json:"setup_code"`
		Username  string `json:"username"`
		Password  string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	user, sess, err := s.auth.SetupAdmin(r.Context(), req.SetupCode, req.Username, req.Password, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.setSessionCookie(w, r, sess.RawToken, sess.ExpiresAt)
	writeJSON(w, http.StatusCreated, map[string]any{
		"user":       user,
		"csrf_token": sess.CSRFToken,
	})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	user, sess, err := s.auth.Login(r.Context(), req.Username, req.Password, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.setSessionCookie(w, r, sess.RawToken, sess.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"user":       user,
		"csrf_token": sess.CSRFToken,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	if err := s.auth.Logout(r.Context(), p, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	s.clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	if err := s.auth.ChangePassword(r.Context(), p, req.CurrentPassword, req.NewPassword, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleCreateInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		UsernameHint string              `json:"username_hint"`
		Grants       []store.FolderGrant `json:"grants"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	inv, rawToken, err := s.auth.CreateInvite(r.Context(), p, req.UsernameHint, req.Grants, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"invite": inv,
		"token":  rawToken,
	})
}

func (s *Server) handleAcceptInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token    string `json:"token"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	user, sess, err := s.auth.AcceptInvite(r.Context(), req.Token, req.Username, req.Password, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.setSessionCookie(w, r, sess.RawToken, sess.ExpiresAt)
	writeJSON(w, http.StatusCreated, map[string]any{
		"user":       user,
		"csrf_token": sess.CSRFToken,
	})
}

func (s *Server) handleCreateConnectCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceName string              `json:"device_name"`
		Grants     []store.FolderGrant `json:"grants"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	cc, rawCode, err := s.auth.CreateConnectCode(r.Context(), p, req.DeviceName, req.Grants, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	resp := map[string]any{
		"connect_code":       cc,
		"code":               rawCode,
		"tls_mode":           string(s.tlsMode),
		"listen_is_loopback": IsLoopbackListenAddr(s.cfg.ListenAddr),
	}
	if fp := s.TLSFingerprintSHA256(); fp != "" {
		resp["tls_fingerprint_sha256"] = fp
	}
	if lanURLs := s.LANURLs(); len(lanURLs) > 0 {
		resp["lan_urls"] = lanURLs
	}
	writeJSON(w, http.StatusCreated, resp)
}

func (s *Server) handleExchangeConnectCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	tok, rawToken, err := s.auth.ExchangeConnectCode(r.Context(), req.Code, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":        tok,
		"bearer_token": rawToken,
	})
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	all := r.URL.Query().Get("all") == "true"
	tokens, err := s.auth.ListTokens(r.Context(), p, all)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	type tokenView struct {
		store.Token
		LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
		ClientMode string     `json:"client_mode,omitempty"`
		Online     bool       `json:"online"`
	}
	now := s.now()
	views := make([]tokenView, 0, len(tokens))
	s.activityMu.RLock()
	for _, t := range tokens {
		v := tokenView{Token: t}
		if act, ok := s.deviceActivity[t.ID]; ok && !act.LastSeenAt.IsZero() {
			ts := act.LastSeenAt
			v.LastSeenAt = &ts
			v.ClientMode = act.ClientMode
			v.Online = now.Sub(ts) <= 2*time.Minute
		}
		views = append(views, v)
	}
	s.activityMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"tokens": views})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Label          string              `json:"label"`
		TokenType      string              `json:"token_type"`
		ActorType      string              `json:"actor_type"`
		ActorName      string              `json:"actor_name"`
		DeviceName     string              `json:"device_name"`
		Grants         []store.FolderGrant `json:"grants"`
		ExpiresInSec   *int64              `json:"expires_in_seconds"`
		NeverExpires   bool                `json:"never_expires"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	var ttl *time.Duration
	if req.ExpiresInSec != nil && *req.ExpiresInSec > 0 {
		d := time.Duration(*req.ExpiresInSec) * time.Second
		ttl = &d
	}
	p := principalFrom(r)
	tok, rawToken, err := s.auth.CreateToken(r.Context(), p, auth.CreateTokenRequest{
		Label:      req.Label,
		TokenType:  req.TokenType,
		ActorType:  req.ActorType,
		ActorName:  req.ActorName,
		DeviceName: req.DeviceName,
		Grants:     req.Grants,
		TTL:        ttl,
		Never:      req.NeverExpires,
	}, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":        tok,
		"bearer_token": rawToken,
	})
}

func (s *Server) handleRevokeToken(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	tokenID := r.PathValue("id")
	if err := s.auth.RevokeToken(r.Context(), p, tokenID, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleGetDeviceSyncFolders(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	folders, err := s.auth.GetDeviceSyncFolders(r.Context(), p, r.PathValue("id"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": folders})
}

func (s *Server) handleSetDeviceSyncFolders(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Folders []string `json:"folders"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	folders, err := s.auth.SetDeviceSyncFolders(r.Context(), p, r.PathValue("id"), req.Folders)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"folders": folders})
}

func (s *Server) now() time.Time {
	if s.cfg.Clock != nil {
		return s.cfg.Clock().UTC()
	}
	return time.Now().UTC()
}

func (s *Server) recordDeviceSeen(p *auth.Principal, clientMode string) {
	if p == nil || p.Token == nil || p.Token.TokenType != store.TokenTypeDevice {
		return
	}
	s.activityMu.Lock()
	defer s.activityMu.Unlock()
	rec, ok := s.deviceActivity[p.Token.ID]
	if !ok {
		rec = &deviceActivityRecord{
			TokenID:    p.Token.ID,
			UserID:     p.User.ID,
			DeviceName: p.Token.DeviceName,
		}
		s.deviceActivity[p.Token.ID] = rec
	}
	rec.LastSeenAt = s.now()
	if clientMode != "" {
		rec.ClientMode = clientMode
	}
}

func (s *Server) handleSetDeviceIgnored(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	deviceID := r.PathValue("id")
	if p.Token == nil || p.Token.TokenType != store.TokenTypeDevice || p.Token.ID != deviceID {
		if !p.IsAdminSession() {
			writeError(w, http.StatusForbidden, "forbidden", "only the owning device or admin may update ignored paths", nil)
			return
		}
	}
	var req struct {
		ClientMode string              `json:"client_mode,omitempty"`
		Ignored    []DeviceIgnoredItem `json:"ignored"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	if len(req.Ignored) > 500 {
		req.Ignored = req.Ignored[:500]
	}
	s.activityMu.Lock()
	rec, ok := s.deviceActivity[deviceID]
	if !ok {
		devName := ""
		if p.Token != nil {
			devName = p.Token.DeviceName
		}
		rec = &deviceActivityRecord{
			TokenID:    deviceID,
			UserID:     p.User.ID,
			DeviceName: devName,
		}
		s.deviceActivity[deviceID] = rec
	}
	rec.LastSeenAt = s.now()
	if req.ClientMode != "" {
		rec.ClientMode = req.ClientMode
	}
	rec.Ignored = append([]DeviceIgnoredItem(nil), req.Ignored...)
	s.activityMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"count": len(req.Ignored)})
}

func (s *Server) handleListIgnored(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	type reportedIgnored struct {
		DeviceID   string `json:"device_id"`
		DeviceName string `json:"device_name"`
		Path       string `json:"path"`
		Rule       string `json:"rule"`
		Reason     string `json:"reason"`
	}
	out := make([]reportedIgnored, 0)
	s.activityMu.RLock()
	for _, rec := range s.deviceActivity {
		if rec.UserID != p.User.ID && !p.IsAdminSession() {
			continue
		}
		for _, it := range rec.Ignored {
			out = append(out, reportedIgnored{
				DeviceID:   rec.TokenID,
				DeviceName: rec.DeviceName,
				Path:       it.Path,
				Rule:       it.Rule,
				Reason:     it.Reason,
			})
		}
	}
	s.activityMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	settings, err := s.auth.GetSettings(r.Context(), p)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"settings": settings})
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	current, err := s.auth.GetSettings(r.Context(), p)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	var req struct {
		RetentionDays                *int     `json:"retention_days"`
		MaxFileSizeBytes             *int64   `json:"max_file_size_bytes"`
		DiskReservePercent           *float64 `json:"disk_reserve_percent"`
		DiskReserveMinBytes          *int64   `json:"disk_reserve_min_bytes"`
		DiskReserveMaxBytes          *int64   `json:"disk_reserve_max_bytes"`
		AgentReadsPerMin             *int     `json:"agent_reads_per_min"`
		AgentWritesPerMin            *int     `json:"agent_writes_per_min"`
		DeviceMaxConcurrentTransfers *int     `json:"device_max_concurrent_transfers"`
		S3LRUCacheBytes              *int64   `json:"s3_lru_cache_bytes"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	if req.RetentionDays != nil {
		current.RetentionDays = *req.RetentionDays
	}
	if req.MaxFileSizeBytes != nil {
		current.MaxFileSizeBytes = *req.MaxFileSizeBytes
	}
	if req.DiskReservePercent != nil {
		current.DiskReservePercent = *req.DiskReservePercent
	}
	if req.DiskReserveMinBytes != nil {
		current.DiskReserveMinBytes = *req.DiskReserveMinBytes
	}
	if req.DiskReserveMaxBytes != nil {
		current.DiskReserveMaxBytes = *req.DiskReserveMaxBytes
	}
	if req.AgentReadsPerMin != nil {
		current.AgentReadsPerMin = *req.AgentReadsPerMin
	}
	if req.AgentWritesPerMin != nil {
		current.AgentWritesPerMin = *req.AgentWritesPerMin
	}
	if req.DeviceMaxConcurrentTransfers != nil {
		current.DeviceMaxConcurrentTransfers = *req.DeviceMaxConcurrentTransfers
	}
	if req.S3LRUCacheBytes != nil {
		current.S3LRUCacheBytes = *req.S3LRUCacheBytes
	}

	updated, err := s.auth.UpdateSettings(r.Context(), p, current, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.limiter.UpdateLimits(updated.AgentReadsPerMin, updated.AgentWritesPerMin)
	writeJSON(w, http.StatusOK, map[string]any{"settings": updated})
}

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	users, err := s.auth.ListUsers(r.Context(), p)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": users})
}

func (s *Server) handleDisableUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Disabled bool `json:"disabled"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	if err := s.auth.DisableUser(r.Context(), p, r.PathValue("id"), req.Disabled, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleResetUserPassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		NewPassword string `json:"new_password"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	if err := s.auth.AdminResetPassword(r.Context(), p, r.PathValue("id"), req.NewPassword, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleSetUserGrants(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Grants []store.FolderGrant `json:"grants"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	if err := s.auth.SetUserGrants(r.Context(), p, r.PathValue("id"), req.Grants, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleListAudit(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	var cursor int64
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		v, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || v < 0 {
			writeError(w, http.StatusBadRequest, "invalid_cursor", "cursor must be a non-negative integer", nil)
			return
		}
		cursor = v
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v <= 0 {
			writeError(w, http.StatusBadRequest, "invalid_limit", "limit must be a positive integer", nil)
			return
		}
		limit = v
	}
	entries, nextCursor, err := s.auth.ListAudit(r.Context(), p, cursor, limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	resp := map[string]any{"entries": entries}
	if nextCursor > 0 {
		resp["next_cursor"] = strconv.FormatInt(nextCursor, 10)
	}
	writeJSON(w, http.StatusOK, resp)
}
