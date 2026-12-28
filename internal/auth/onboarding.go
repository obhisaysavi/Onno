package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/onno-drive/onno/internal/store"
)

const (
	loginLinkTTL     = 5 * time.Minute
	joinInviteTTL    = 24 * time.Hour
	tokenDeliveryTTL = 15 * time.Minute
)

// Additional onboarding/sharing domain errors.
var (
	ErrLoginLinkInvalid   = errors.New("login link is invalid, expired, or already used")
	ErrJoinInviteInvalid  = errors.New("join invite is invalid, expired, or already used")
	ErrJoinInviteRejected = errors.New("join request was rejected by host")
)

// LoginLinkResult is returned when minting a single-use short-lived login link.
type LoginLinkResult struct {
	ID        string    `json:"id"`
	Code      string    `json:"code"`
	Purpose   string    `json:"purpose"`
	ExpiresAt time.Time `json:"expires_at"`
}

// JoinInviteCreated is returned once when the owner creates a 24h join invite.
type JoinInviteCreated struct {
	Invite store.JoinInvite `json:"invite"`
	Code   string           `json:"code"`
}

// JoinClaimResult is returned to a joining PC after submitting a join request.
type JoinClaimResult struct {
	InviteID    string `json:"invite_id"`
	Status      string `json:"status"`
	ClaimSecret string `json:"claim_secret"`
}

// JoinPollResult is returned when a joining PC polls for host approval.
type JoinPollResult struct {
	Status     string              `json:"status"`
	Token      string              `json:"token,omitempty"`
	TokenID    string              `json:"token_id,omitempty"`
	DeviceName string              `json:"device_name,omitempty"`
	Grants     []store.FolderGrant `json:"grants,omitempty"`
}

// EnsureOwner idempotently creates the default passwordless hub owner account if zero users exist,
// and ensures host_name is populated in hub_meta.
func (s *Service) EnsureOwner(ctx context.Context, hostName, ip string) (*store.User, error) {
	users, err := s.store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	if len(users) > 0 {
		for i := range users {
			if users[i].Role == store.RoleAdmin {
				u := users[i].User
				return &u, nil
			}
		}
		u := users[0].User
		return &u, nil
	}

	now := s.now().UTC()
	owner := store.User{
		ID:                uuid.NewString(),
		Username:          "owner",
		PasswordHash:      "", // passwordless: Login() always rejects empty hash
		Role:              store.RoleAdmin,
		PasswordChangedAt: now,
		CreatedAt:         now,
	}
	if err := s.store.CreateUser(ctx, owner, []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}); err != nil {
		return nil, err
	}

	// Ensure host_name is recorded in hub_meta.
	if meta, err := s.store.GetHubMeta(ctx); err == nil {
		if strings.TrimSpace(meta.Settings.HostName) == "" {
			hn := strings.TrimSpace(hostName)
			if hn == "" {
				hn, _ = os.Hostname()
			}
			if hn == "" {
				hn = "Onno Hub"
			}
			meta.Settings.HostName = hn
			_ = s.store.UpdateSettings(ctx, meta.Settings)
		}
	}

	s.setupMu.Lock()
	s.setupCodeHash = nil
	s.setupMu.Unlock()

	p := &Principal{User: owner, IsSession: true}
	s.audit(ctx, "owner_initialized", p, "user", owner.ID, ip, map[string]any{"passwordless": true})
	return &owner, nil
}

// CreateOwnerToken creates a local host owner credential (used by `onno setup` and stored in OS keychain).
func (s *Service) CreateOwnerToken(ctx context.Context, owner store.User, deviceName, ip string) (*store.Token, string, error) {
	deviceName = strings.TrimSpace(deviceName)
	if deviceName == "" {
		deviceName, _ = os.Hostname()
	}
	if deviceName == "" {
		deviceName = "host"
	}
	p := &Principal{User: owner, IsSession: true}
	return s.createTokenInternal(ctx, p, CreateTokenRequest{
		Label:      OwnerTokenLabel,
		TokenType:  store.TokenTypeDevice,
		ActorType:  store.ActorTypePerson,
		ActorName:  owner.Username,
		DeviceName: deviceName,
		Grants:     []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}},
		Never:      true,
	}, true, ip)
}

// CreateLoginLink mints a single-use short-lived (5 min) web login link for `onno open` or phone QR.
// Both the hub owner and approved joined devices may mint a link; joined devices always produce
// a session strictly scoped to their own device token (never owner/admin). Agents are forbidden.
func (s *Service) CreateLoginLink(ctx context.Context, p *Principal, purpose, label, ip string) (*LoginLinkResult, error) {
	if p == nil {
		return nil, ErrUnauthorized
	}
	scopedTokenID := ""
	if !p.IsOwner() {
		if p.Token == nil || p.Token.TokenType != store.TokenTypeDevice {
			return nil, ErrForbidden
		}
		scopedTokenID = p.Token.ID
	}
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		purpose = "open"
	}
	if purpose != "open" && purpose != "phone" {
		return nil, fmt.Errorf("%w: purpose must be open or phone", ErrInvalidInput)
	}
	rawCode, err := randomBase64URL(24)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	linkLabel := strings.TrimSpace(label)
	if linkLabel == "" && scopedTokenID != "" && p.Token != nil {
		linkLabel = p.Token.Label
	}
	link := store.LoginLink{
		ID:        uuid.NewString(),
		CodeHash:  sha256Hex(rawCode),
		UserID:    p.User.ID,
		TokenID:   scopedTokenID,
		Purpose:   purpose,
		Label:     linkLabel,
		ExpiresAt: now.Add(loginLinkTTL),
		CreatedAt: now,
	}
	if err := s.store.CreateLoginLink(ctx, link); err != nil {
		return nil, err
	}
	s.audit(ctx, "login_link_created", p, "login_link", link.ID, ip, map[string]any{
		"purpose": purpose,
		"scoped":  scopedTokenID != "",
	})
	return &LoginLinkResult{
		ID:        link.ID,
		Code:      rawCode,
		Purpose:   purpose,
		ExpiresAt: link.ExpiresAt,
	}, nil
}

// RedeemLoginLink atomically consumes a single-use login link and establishes a revocable web session.
func (s *Service) RedeemLoginLink(ctx context.Context, rawCode, label, ip string) (*store.User, *SessionResult, error) {
	rawCode = strings.TrimSpace(rawCode)
	if rawCode == "" {
		return nil, nil, ErrLoginLinkInvalid
	}
	now := s.now().UTC()
	link, err := s.store.ConsumeLoginLink(ctx, sha256Hex(rawCode), now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrAlreadyUsed) {
			return nil, nil, ErrLoginLinkInvalid
		}
		return nil, nil, err
	}
	user, err := s.store.GetUserByID(ctx, link.UserID)
	if err != nil {
		return nil, nil, ErrLoginLinkInvalid
	}
	if user.DisabledAt != nil {
		return nil, nil, ErrUserDisabled
	}

	var scopedTok *store.Token
	if link.TokenID != "" {
		tok, err := s.store.GetTokenByID(ctx, link.TokenID)
		if err != nil || tok.RevokedAt != nil || (tok.ExpiresAt != nil && !now.Before(*tok.ExpiresAt)) {
			return nil, nil, ErrLoginLinkInvalid
		}
		scopedTok = tok
	}

	rawSess, err := randomBase64URL(32)
	if err != nil {
		return nil, nil, err
	}
	csrf, err := randomBase64URL(24)
	if err != nil {
		return nil, nil, err
	}
	sessLabel := strings.TrimSpace(label)
	if sessLabel == "" {
		sessLabel = link.Label
	}
	if sessLabel == "" {
		if scopedTok != nil {
			sessLabel = scopedTok.Label
		} else if link.Purpose == "phone" {
			sessLabel = "Phone browser"
		} else {
			sessLabel = "Host browser"
		}
	}
	sess := store.Session{
		ID:         uuid.NewString(),
		UserID:     user.ID,
		TokenID:    link.TokenID,
		TokenHash:  sha256Hex(rawSess),
		CSRFToken:  csrf,
		Label:      sessLabel,
		LastSeenAt: &now,
		ExpiresAt:  now.Add(sessionTTL),
		CreatedAt:  now,
	}
	if err := s.store.CreateSessionWithLabel(ctx, sess); err != nil {
		return nil, nil, err
	}
	p := &Principal{User: *user, IsSession: true, SessionID: sess.ID, Token: scopedTok}
	s.audit(ctx, "login_link_redeemed", p, "session", sess.ID, ip, map[string]any{
		"purpose": link.Purpose,
		"scoped":  scopedTok != nil,
	})

	respUser := *user
	if scopedTok != nil {
		respUser.Role = store.RoleMember
		if scopedTok.ActorName != "" {
			respUser.Username = scopedTok.ActorName
		} else if scopedTok.DeviceName != "" {
			respUser.Username = scopedTok.DeviceName
		}
	}
	return &respUser, &SessionResult{
		SessionID: sess.ID,
		RawToken:  rawSess,
		CSRFToken: csrf,
		ExpiresAt: sess.ExpiresAt,
	}, nil
}

// ListSessions returns all web sessions for the authenticated owner.
func (s *Service) ListSessions(ctx context.Context, p *Principal) ([]store.Session, error) {
	if p == nil {
		return nil, ErrUnauthorized
	}
	if !p.IsOwner() {
		return nil, ErrForbidden
	}
	return s.store.ListSessionsByUser(ctx, p.User.ID)
}

// RevokeSession revokes a specific web session immediately (hub owner, or a scoped session revoking itself).
func (s *Service) RevokeSession(ctx context.Context, p *Principal, sessionID, ip string) error {
	if p == nil {
		return ErrUnauthorized
	}
	if !p.IsOwner() && (!p.IsSession || p.SessionID != sessionID) {
		return ErrForbidden
	}
	if err := s.store.RevokeSessionByID(ctx, p.User.ID, sessionID, s.now().UTC()); err != nil {
		return err
	}
	s.audit(ctx, "session_revoked", p, "session", sessionID, ip, nil)
	return nil
}

// BootstrapAgentToken creates a scoped, revocable per-agent token for the caller (owner or joined device).
// Agents can never mint new tokens or exceed the caller's grants, and can never permanently delete.
func (s *Service) BootstrapAgentToken(ctx context.Context, p *Principal, agentName string, grants []store.FolderGrant, ip string) (*store.Token, string, error) {
	if p == nil {
		return nil, "", ErrUnauthorized
	}
	// Agents cannot self-mint or escalate tokens.
	if p.Token != nil && p.Token.TokenType != store.TokenTypeDevice {
		return nil, "", ErrForbidden
	}
	agentName = strings.TrimSpace(agentName)
	if agentName == "" {
		agentName = "AI Agent"
	}
	effectiveGrants := grants
	if len(effectiveGrants) == 0 {
		if p.Token != nil && len(p.Token.Grants) > 0 {
			effectiveGrants = p.Token.Grants
		} else {
			effectiveGrants = []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}
		}
	}
	// Enforce privilege ceiling against caller's device token grants if called from a joined PC.
	if p.Token != nil {
		for _, g := range effectiveGrants {
			if !GrantsAllow(p.Token.Grants, g.PathPrefix, g.Mode) {
				return nil, "", fmt.Errorf("%w: requested grant %s (%s) exceeds device permissions", ErrForbidden, g.PathPrefix, g.Mode)
			}
		}
	}
	createActor := &Principal{User: p.User, IsSession: true}
	return s.CreateToken(ctx, createActor, CreateTokenRequest{
		Label:      agentName,
		TokenType:  store.TokenTypeAgent,
		ActorType:  store.ActorTypeAgent,
		ActorName:  agentName,
		DeviceName: "",
		Grants:     effectiveGrants,
	}, ip)
}

// CreateJoinInvite creates a 24-hour single-use invite (owner only) with zero long-lived token in the invite.
func (s *Service) CreateJoinInvite(ctx context.Context, p *Principal, name string, grants []store.FolderGrant, ip string) (*JoinInviteCreated, error) {
	if !p.IsOwner() {
		return nil, ErrForbidden
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalidInput)
	}
	if strings.EqualFold(name, OwnerTokenLabel) {
		return nil, fmt.Errorf("%w: name %q is reserved", ErrInvalidInput, OwnerTokenLabel)
	}
	normGrants, err := ValidateGrants(grants)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if len(normGrants) == 0 {
		normGrants = []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeRead}}
	}
	rawCode, err := randomBase64URL(24)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	inv := store.JoinInvite{
		ID:        uuid.NewString(),
		CodeHash:  sha256Hex(rawCode),
		Name:      name,
		Grants:    normGrants,
		Status:    store.JoinStatusPendingClaim,
		ExpiresAt: now.Add(joinInviteTTL),
		CreatedAt: now,
	}
	if err := s.store.CreateJoinInvite(ctx, inv); err != nil {
		return nil, err
	}
	s.audit(ctx, "join_invite_created", p, "join_invite", inv.ID, ip, map[string]any{"name": name})
	return &JoinInviteCreated{Invite: inv, Code: rawCode}, nil
}

// ListJoinInvites returns all join invites (owner only).
func (s *Service) ListJoinInvites(ctx context.Context, p *Principal) ([]store.JoinInvite, error) {
	if !p.IsOwner() {
		return nil, ErrForbidden
	}
	return s.store.ListJoinInvites(ctx)
}

// InspectJoinInvite validates a pending_claim invite code without consuming it so the joining PC can confirm the host.
func (s *Service) InspectJoinInvite(ctx context.Context, rawCode string) (*store.JoinInvite, error) {
	rawCode = strings.TrimSpace(rawCode)
	if rawCode == "" {
		return nil, ErrJoinInviteInvalid
	}
	inv, err := s.store.GetJoinInviteByCodeHash(ctx, sha256Hex(rawCode))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrJoinInviteInvalid
		}
		return nil, err
	}
	if inv.Status != store.JoinStatusPendingClaim || !s.now().UTC().Before(inv.ExpiresAt) {
		return nil, ErrJoinInviteInvalid
	}
	return &inv, nil
}

// ClaimJoinInvite transitions an unexpired pending_claim invite to pending_approval (no access granted yet).
func (s *Service) ClaimJoinInvite(ctx context.Context, rawCode, deviceName, deviceOS, ip string) (*JoinClaimResult, error) {
	rawCode = strings.TrimSpace(rawCode)
	if rawCode == "" {
		return nil, ErrJoinInviteInvalid
	}
	deviceName = strings.TrimSpace(deviceName)
	if deviceName == "" {
		deviceName = "PC"
	}
	deviceOS = strings.TrimSpace(deviceOS)
	claimSecret, err := randomBase64URL(24)
	if err != nil {
		return nil, err
	}
	inv, err := s.store.ClaimJoinInvite(ctx, sha256Hex(rawCode), deviceName, deviceOS, sha256Hex(claimSecret), s.now().UTC())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrAlreadyUsed) {
			return nil, ErrJoinInviteInvalid
		}
		return nil, err
	}
	s.audit(ctx, "join_invite_claimed", nil, "join_invite", inv.ID, ip, map[string]any{
		"device_name": deviceName,
		"device_os":   deviceOS,
	})
	return &JoinClaimResult{
		InviteID:    inv.ID,
		Status:      inv.Status,
		ClaimSecret: claimSecret,
	}, nil
}

// ApproveJoinInvite lets the host approve a pending_approval request and mints the scoped device token once.
func (s *Service) ApproveJoinInvite(ctx context.Context, p *Principal, inviteID, ip string) (*store.JoinInvite, *store.Token, error) {
	if !p.IsOwner() {
		return nil, nil, ErrForbidden
	}
	inv, err := s.store.GetJoinInviteByID(ctx, inviteID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, ErrJoinInviteInvalid
		}
		return nil, nil, err
	}
	now := s.now().UTC()
	if inv.Status != store.JoinStatusPendingApproval || !now.Before(inv.ExpiresAt) {
		return nil, nil, ErrJoinInviteInvalid
	}

	deviceLabel := inv.Name
	if inv.DeviceName != "" && !strings.EqualFold(inv.DeviceName, inv.Name) {
		deviceLabel = fmt.Sprintf("%s (%s)", inv.Name, inv.DeviceName)
	}
	createActor := &Principal{User: p.User, IsSession: true}
	tok, rawTok, err := s.CreateToken(ctx, createActor, CreateTokenRequest{
		Label:      deviceLabel,
		TokenType:  store.TokenTypeDevice,
		ActorType:  store.ActorTypePerson,
		ActorName:  inv.Name,
		DeviceName: inv.DeviceName,
		Grants:     inv.Grants,
		Never:      true,
	}, ip)
	if err != nil {
		return nil, nil, err
	}

	decided, err := s.store.DecideJoinInvite(ctx, inv.ID, store.JoinStatusApproved, tok.ID, now)
	if err != nil {
		_ = s.store.RevokeToken(ctx, tok.ID)
		return nil, nil, ErrJoinInviteInvalid
	}

	s.deliveryMu.Lock()
	s.pruneDeliveriesLocked(now)
	s.pendingDeliveries[inv.ID] = pendingTokenDelivery{
		RawToken:   rawTok,
		TokenID:    tok.ID,
		DeviceName: tok.DeviceName,
		ExpiresAt:  now.Add(tokenDeliveryTTL),
	}
	s.deliveryMu.Unlock()

	s.audit(ctx, "join_invite_approved", p, "join_invite", inv.ID, ip, map[string]any{
		"name":        inv.Name,
		"device_name": inv.DeviceName,
		"token_id":    tok.ID,
	})
	return &decided, tok, nil
}

// RejectJoinInvite lets the host reject a pending_approval request.
func (s *Service) RejectJoinInvite(ctx context.Context, p *Principal, inviteID, ip string) (*store.JoinInvite, error) {
	if !p.IsOwner() {
		return nil, ErrForbidden
	}
	now := s.now().UTC()
	decided, err := s.store.DecideJoinInvite(ctx, inviteID, store.JoinStatusRejected, "", now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrAlreadyUsed) {
			return nil, ErrJoinInviteInvalid
		}
		return nil, err
	}
	s.audit(ctx, "join_invite_rejected", p, "join_invite", inviteID, ip, map[string]any{"name": decided.Name})
	return &decided, nil
}

// PollJoinInvite lets a claimed PC check approval status and collect its scoped token exactly once.
func (s *Service) PollJoinInvite(ctx context.Context, claimSecret, ip string) (*JoinPollResult, error) {
	claimSecret = strings.TrimSpace(claimSecret)
	if claimSecret == "" {
		return nil, ErrJoinInviteInvalid
	}
	inv, err := s.store.GetJoinInviteByClaimSecretHash(ctx, sha256Hex(claimSecret))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrJoinInviteInvalid
		}
		return nil, err
	}
	now := s.now().UTC()
	switch inv.Status {
	case store.JoinStatusPendingApproval:
		if !now.Before(inv.ExpiresAt) {
			return nil, ErrJoinInviteInvalid
		}
		return &JoinPollResult{Status: store.JoinStatusPendingApproval}, nil
	case store.JoinStatusRejected:
		return nil, ErrJoinInviteRejected
	case store.JoinStatusApproved:
		s.deliveryMu.Lock()
		s.pruneDeliveriesLocked(now)
		del, ok := s.pendingDeliveries[inv.ID]
		if ok {
			delete(s.pendingDeliveries, inv.ID)
		}
		s.deliveryMu.Unlock()
		if !ok || !now.Before(del.ExpiresAt) {
			return nil, ErrJoinInviteInvalid
		}
		s.audit(ctx, "join_invite_token_collected", nil, "token", del.TokenID, ip, nil)
		return &JoinPollResult{
			Status:     store.JoinStatusApproved,
			Token:      del.RawToken,
			TokenID:    del.TokenID,
			DeviceName: del.DeviceName,
			Grants:     inv.Grants,
		}, nil
	default:
		return nil, ErrJoinInviteInvalid
	}
}

func (s *Service) pruneDeliveriesLocked(now time.Time) {
	for id, d := range s.pendingDeliveries {
		if !now.Before(d.ExpiresAt) {
			delete(s.pendingDeliveries, id)
		}
	}
}

// UpdateTokenGrants replaces the folder grants for an existing token immediately (owner only).
func (s *Service) UpdateTokenGrants(ctx context.Context, p *Principal, tokenID string, grants []store.FolderGrant, ip string) (*store.Token, error) {
	if !p.IsOwner() {
		return nil, ErrForbidden
	}
	normGrants, err := ValidateGrants(grants)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if len(normGrants) == 0 {
		return nil, fmt.Errorf("%w: at least one folder grant is required", ErrInvalidInput)
	}
	if err := s.store.SetTokenGrants(ctx, tokenID, normGrants); err != nil {
		return nil, err
	}
	tok, err := s.store.GetTokenByID(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, "token_grants_updated", p, "token", tokenID, ip, map[string]any{"grant_count": len(normGrants)})
	return tok, nil
}
