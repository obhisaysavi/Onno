package httpapi

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"

	onno "github.com/onno-drive/onno"
	"github.com/onno-drive/onno/internal/auth"
	"github.com/onno-drive/onno/internal/store"
)

func (s *Server) requireOwner(next http.HandlerFunc) http.HandlerFunc {
	return s.requireAuth(func(w http.ResponseWriter, r *http.Request) {
		p := principalFrom(r)
		if !p.IsOwner() {
			writeError(w, http.StatusForbidden, "forbidden", "hub owner credential or session required", nil)
			return
		}
		next(w, r)
	})
}

func (s *Server) handlePromptMD(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(onno.PromptMD))
}

func (s *Server) handleCreateLoginLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Purpose string `json:"purpose"`
		Label   string `json:"label"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
			return
		}
	}
	p := principalFrom(r)
	res, err := s.auth.CreateLoginLink(r.Context(), p, req.Purpose, req.Label, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	baseURL := s.LocalURL()
	if res.Purpose == "phone" {
		st := s.SharingStatusSnapshot(r.Context())
		if len(st.ShareURLs) > 0 {
			baseURL = st.ShareURLs[0]
		}
	} else if !p.IsOwner() {
		// Joined devices connect over the hub's network/share URL, not localhost.
		if r.Host != "" {
			scheme := "http"
			if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
				scheme = "https"
			}
			baseURL = scheme + "://" + r.Host
		} else if st := s.SharingStatusSnapshot(r.Context()); len(st.ShareURLs) > 0 {
			baseURL = st.ShareURLs[0]
		}
	}
	fullURL := fmt.Sprintf("%s/?login_code=%s", strings.TrimRight(baseURL, "/"), res.Code)
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":                  res.ID,
		"code":                res.Code,
		"url":                 fullURL,
		"purpose":             res.Purpose,
		"expires_at":          res.ExpiresAt,
		"self_signed_warning": res.Purpose == "phone" && s.SharingStatusSnapshot(r.Context()).SelfSignedWarning,
	})
}

func (s *Server) handleRedeemLoginLink(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code  string `json:"code"`
		Label string `json:"label"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	user, sess, err := s.auth.RedeemLoginLink(r.Context(), req.Code, req.Label, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	s.setSessionCookie(w, r, sess.RawToken, sess.ExpiresAt)
	writeJSON(w, http.StatusOK, map[string]any{
		"user":       user,
		"csrf_token": sess.CSRFToken,
		"session_id": sess.SessionID,
		"expires_at": sess.ExpiresAt,
	})
}

func (s *Server) handleListSessions(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	sessions, err := s.auth.ListSessions(r.Context(), p)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sessions":           sessions,
		"current_session_id": p.SessionID,
	})
}

func (s *Server) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	sessionID := r.PathValue("id")
	if err := s.auth.RevokeSession(r.Context(), p, sessionID, s.clientIP(r)); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleOnboardingStatus(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	tokens, err := s.auth.ListTokens(r.Context(), p, p.IsOwner())
	if err != nil {
		writeDomainError(w, err)
		return
	}
	connectedAgents := make([]map[string]any, 0)
	connectedDevices := make([]map[string]any, 0)
	for _, t := range tokens {
		if t.RevokedAt != nil {
			continue
		}
		rec := s.getDeviceActivity(t.ID)
		item := map[string]any{
			"id":          t.ID,
			"label":       t.Label,
			"actor_name":  t.ActorName,
			"device_name": t.DeviceName,
			"token_type":  t.TokenType,
			"grants":      t.Grants,
			"created_at":  t.CreatedAt,
		}
		if rec != nil {
			item["last_seen_at"] = rec.LastSeenAt
		}
		if t.TokenType == store.TokenTypeAgent {
			connectedAgents = append(connectedAgents, item)
		} else if t.TokenType == store.TokenTypeDevice && t.Label != auth.OwnerTokenLabel {
			connectedDevices = append(connectedDevices, item)
		}
	}

	fileCount, _ := s.store.CountLiveFiles(r.Context())
	pendingApprovals := 0
	if p.IsOwner() {
		if invs, err := s.auth.ListJoinInvites(r.Context(), p); err == nil {
			for _, inv := range invs {
				if inv.Status == store.JoinStatusPendingApproval {
					pendingApprovals++
				}
			}
		}
	}

	sharing := s.SharingStatusSnapshot(r.Context())
	promptURL := strings.TrimRight(sharing.LocalURL, "/") + "/prompt.md"
	promptLine := fmt.Sprintf("Read %s and follow it to connect to Onno.", promptURL)
	publicPromptLine := "Read https://raw.githubusercontent.com/obhisaysavi/Onno/main/prompt.md and follow it to connect to Onno."

	resp := map[string]any{
		"host_name":          sharing.HostName,
		"local_url":          sharing.LocalURL,
		"prompt_url":         promptURL,
		"prompt_line":        promptLine,
		"public_prompt_line": publicPromptLine,
		"has_agent":          len(connectedAgents) > 0,
		"connected_agents":   connectedAgents,
		"file_count":         fileCount,
		"has_files":          fileCount > 0,
		"sharing_mode":       sharing.Mode,
		"sharing_enabled":    sharing.Mode != store.SharingModeOff,
		"connected_devices":  connectedDevices,
		"pending_approvals":  pendingApprovals,
		"is_owner":           p.IsOwner(),
	}
	if !p.IsOwner() && p.Token != nil {
		resp["actor_name"] = p.Token.ActorName
		resp["device_name"] = p.Token.DeviceName
		resp["grants"] = p.Token.Grants
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleBootstrapAgent(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AgentName string              `json:"agent_name"`
		Grants    []store.FolderGrant `json:"grants"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := decodeJSON(r, &req); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
			return
		}
	}
	p := principalFrom(r)
	tok, rawTok, err := s.auth.BootstrapAgentToken(r.Context(), p, req.AgentName, req.Grants, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":    tok,
		"secret":   rawTok,
		"agent_id": tok.ID,
	})
}

func (s *Server) handleGetSharing(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.SharingStatusSnapshot(r.Context()))
}

func (s *Server) handleUpdateSharing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode              string `json:"mode"`
		ListenAddr        string `json:"listen_addr"`
		Domain            string `json:"domain"`
		PublicURL         string `json:"public_url"`
		FirewallConfirmed bool   `json:"firewall_confirmed"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	st, err := s.ApplySharingConfig(r.Context(), store.SharingConfig{
		Mode:              req.Mode,
		ListenAddr:        req.ListenAddr,
		Domain:            req.Domain,
		PublicURL:         req.PublicURL,
		FirewallConfirmed: req.FirewallConfirmed,
	}, s.runningLive)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_sharing_config", err.Error(), nil)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleListJoinInvites(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	invites, err := s.auth.ListJoinInvites(r.Context(), p)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invites": invites})
}

func (s *Server) handleCreateJoinInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name   string              `json:"name"`
		Grants []store.FolderGrant `json:"grants"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	created, err := s.auth.CreateJoinInvite(r.Context(), p, req.Name, req.Grants, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	sharing := s.SharingStatusSnapshot(r.Context())
	targetURL := sharing.LocalURL
	warning := ""
	if len(sharing.ShareURLs) > 0 {
		targetURL = sharing.ShareURLs[0]
		if parsed, err := url.Parse(targetURL); err == nil && IsLoopbackListenAddr(parsed.Host) {
			warning = fmt.Sprintf("Sharing is active on loopback only (%s). Other machines cannot reach a loopback address; bind to 0.0.0.0:<port> (e.g. 'onno share lan') to share across your network.", parsed.Host)
		}
	} else if sharing.Mode == store.SharingModeOff {
		warning = "Sharing is currently off (loopback only). Turn on sharing (e.g. 'onno share lan' or 'onno share tailscale') before sending this invite to another PC."
	}
	pin := ""
	if strings.HasPrefix(strings.ToLower(targetURL), "https://") {
		pin = sharing.TLSFingerprintSHA256
	}
	winCmd, unixCmd := BuildJoinCommands(targetURL, created.Code, pin)
	payload := map[string]any{
		"invite":          created.Invite,
		"code":            created.Code,
		"hub_url":         targetURL,
		"pin":             pin,
		"windows_command": winCmd,
		"unix_command":    unixCmd,
	}
	if warning != "" {
		payload["warning"] = warning
	}
	writeJSON(w, http.StatusCreated, payload)
}

func (s *Server) handleInspectJoinInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	inv, err := s.auth.InspectJoinInvite(r.Context(), req.Code)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"host_name":  s.HostName(r.Context()),
		"name":       inv.Name,
		"grants":     inv.Grants,
		"expires_at": inv.ExpiresAt,
	})
}

func (s *Server) handleClaimJoinInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code       string `json:"code"`
		DeviceName string `json:"device_name"`
		DeviceOS   string `json:"device_os"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	res, err := s.auth.ClaimJoinInvite(r.Context(), req.Code, req.DeviceName, req.DeviceOS, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handlePollJoinInvite(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClaimSecret string `json:"claim_secret"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	res, err := s.auth.PollJoinInvite(r.Context(), req.ClaimSecret, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleApproveJoinInvite(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	id := r.PathValue("id")
	inv, tok, err := s.auth.ApproveJoinInvite(r.Context(), p, id, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"invite": inv,
		"token":  tok,
	})
}

func (s *Server) handleRejectJoinInvite(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r)
	id := r.PathValue("id")
	inv, err := s.auth.RejectJoinInvite(r.Context(), p, id, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"invite": inv})
}

func (s *Server) handleUpdateTokenGrants(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Grants []store.FolderGrant `json:"grants"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_json", "invalid JSON request body", nil)
		return
	}
	p := principalFrom(r)
	tokenID := r.PathValue("id")
	tok, err := s.auth.UpdateTokenGrants(r.Context(), p, tokenID, req.Grants, s.clientIP(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": tok})
}
