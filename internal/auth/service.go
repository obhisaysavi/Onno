package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/onno-drive/onno/internal/store"
)

// Auth domain errors.
var (
	ErrUnauthorized     = errors.New("unauthorized")
	ErrForbidden        = errors.New("forbidden")
	ErrInvalidInput     = errors.New("invalid input")
	ErrSetupNotNeeded   = errors.New("setup already completed")
	ErrInvalidSetupCode = errors.New("invalid setup code")
	ErrUserDisabled     = errors.New("user account is disabled")
	ErrInviteInvalid    = errors.New("invite is invalid, expired, or already used")
	ErrConnectInvalid   = errors.New("connect code is invalid, expired, or already used")
)

const (
	sessionTTL        = 7 * 24 * time.Hour
	inviteTTL         = 7 * 24 * time.Hour
	connectCodeTTL    = 10 * time.Minute
	defaultAgentTTL   = 30 * 24 * time.Hour
	bearerTokenPrefix = "onno_"
)

// Principal represents an authenticated web session or bearer token caller.
type Principal struct {
	User      store.User
	IsSession bool
	SessionID string
	CSRFToken string
	Token     *store.Token // nil for web session
}

// OwnerTokenLabel marks the local host owner CLI credential so CLI commands mirror Web UI owner capabilities.
const OwnerTokenLabel = "owner-host"

// IsAdminSession reports whether the caller is an authenticated owner/admin web session (not a bearer token or scoped device session).
func (p *Principal) IsAdminSession() bool {
	return p != nil && p.IsSession && p.Token == nil && p.User.Role == store.RoleAdmin
}

// IsOwner reports whether the caller is the hub owner (admin web session or local host owner-host credential).
// Note: Permanent trash deletion still requires IsAdminSession() or owner CLI; agents and joined devices NEVER satisfy IsOwner().
func (p *Principal) IsOwner() bool {
	if p == nil || p.User.Role != store.RoleAdmin {
		return false
	}
	if p.IsSession {
		return p.Token == nil
	}
	return p.Token != nil && p.Token.TokenType == store.TokenTypeDevice && p.Token.Label == OwnerTokenLabel
}

// SessionResult is returned on setup, login, and invite acceptance.
type SessionResult struct {
	SessionID string
	RawToken  string
	CSRFToken string
	ExpiresAt time.Time
}

// CreateTokenRequest specifies parameters for issuing a scoped bearer token.
type CreateTokenRequest struct {
	Label      string
	TokenType  string
	ActorType  string
	ActorName  string
	DeviceName string
	Grants     []store.FolderGrant
	TTL        *time.Duration // nil uses default per token_type; <=0 means never (for device)
	Never      bool
}

// Options configures AuthService.
type Options struct {
	MaxConcurrentHashes int
	Clock               func() time.Time
	Sleep               func(ctx context.Context, d time.Duration) error
	Logger              *slog.Logger
}

// Service implements authentication, account lifecycle, scoped tokens, privilege-ceiling
// authorization, and append-only audit logging.
type Service struct {
	store    *store.Store
	hasher   *PasswordHasher
	slowdown *SlowdownTracker
	now      func() time.Time
	logger   *slog.Logger

	setupMu       sync.Mutex
	setupCodeHash []byte

	hookMu         sync.RWMutex
	onTokenRevoked []func(tokenID string)
	onUserDisabled []func(userID string)

	deliveryMu        sync.Mutex
	pendingDeliveries map[string]pendingTokenDelivery
}

type pendingTokenDelivery struct {
	RawToken   string
	TokenID    string
	DeviceName string
	ExpiresAt  time.Time
}

// OnTokenRevoked registers a callback invoked immediately whenever a bearer token is revoked.
func (s *Service) OnTokenRevoked(fn func(tokenID string)) {
	if fn == nil {
		return
	}
	s.hookMu.Lock()
	s.onTokenRevoked = append(s.onTokenRevoked, fn)
	s.hookMu.Unlock()
}

// OnUserDisabled registers a callback invoked immediately whenever a user account is disabled.
func (s *Service) OnUserDisabled(fn func(userID string)) {
	if fn == nil {
		return
	}
	s.hookMu.Lock()
	s.onUserDisabled = append(s.onUserDisabled, fn)
	s.hookMu.Unlock()
}

func (s *Service) notifyTokenRevoked(tokenID string) {
	s.hookMu.RLock()
	hooks := append([]func(string){}, s.onTokenRevoked...)
	s.hookMu.RUnlock()
	for _, fn := range hooks {
		fn(tokenID)
	}
}

func (s *Service) notifyUserDisabled(userID string) {
	s.hookMu.RLock()
	hooks := append([]func(string){}, s.onUserDisabled...)
	s.hookMu.RUnlock()
	for _, fn := range hooks {
		fn(userID)
	}
}

// NewService creates a new AuthService backed by st.
func NewService(st *store.Store, opts Options) *Service {
	nowFn := opts.Clock
	if nowFn == nil {
		nowFn = time.Now
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{
		store:             st,
		hasher:            NewPasswordHasher(opts.MaxConcurrentHashes),
		slowdown:          NewSlowdownTrackerWithClock(nowFn, opts.Sleep),
		now:               nowFn,
		logger:            logger,
		pendingDeliveries: make(map[string]pendingTokenDelivery),
	}
}

// Hasher returns the underlying Argon2id PasswordHasher (for inspection/testing).
func (s *Service) Hasher() *PasswordHasher { return s.hasher }

// Slowdown returns the progressive login slowdown tracker.
func (s *Service) Slowdown() *SlowdownTracker { return s.slowdown }

func sha256Hex(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func randomBase64URL(numBytes int) (string, error) {
	buf := make([]byte, numBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func (s *Service) audit(ctx context.Context, eventType string, p *Principal, targetType, targetID, ip string, details map[string]any) {
	entry := store.AuditEntry{
		EventType:  eventType,
		TargetType: targetType,
		TargetID:   targetID,
		IPAddress:  ip,
		CreatedAt:  s.now().UTC(),
	}
	if p != nil {
		entry.ActorUserID = p.User.ID
		if p.Token != nil {
			entry.ActorType = p.Token.ActorType
			entry.ActorName = p.Token.ActorName
		} else {
			entry.ActorType = store.ActorTypePerson
			entry.ActorName = p.User.Username
		}
	}
	if len(details) > 0 {
		if raw, err := json.Marshal(details); err == nil {
			entry.DetailsJSON = string(raw)
		}
	}
	if err := s.store.AppendAudit(ctx, entry); err != nil {
		s.logger.Error("failed to append audit log", "event_type", eventType, "err", err)
	}
}

// InitSetupCode generates a one-time high-entropy setup code if zero users exist in the database.
// The raw code is returned once to be printed to stdout; only its SHA-256 hash is kept in memory.
func (s *Service) InitSetupCode(ctx context.Context) (string, bool, error) {
	count, err := s.store.CountUsers(ctx)
	if err != nil {
		return "", false, err
	}
	if count > 0 {
		s.setupMu.Lock()
		s.setupCodeHash = nil
		s.setupMu.Unlock()
		return "", false, nil
	}

	raw, err := randomBase64URL(24)
	if err != nil {
		return "", false, fmt.Errorf("auth: generate setup code: %w", err)
	}
	sum := sha256.Sum256([]byte(raw))
	s.setupMu.Lock()
	s.setupCodeHash = sum[:]
	s.setupMu.Unlock()
	return raw, true, nil
}

// SetupRequired reports whether the hub still has zero users.
func (s *Service) SetupRequired(ctx context.Context) (bool, error) {
	count, err := s.store.CountUsers(ctx)
	if err != nil {
		return false, err
	}
	return count == 0, nil
}

// SetupAdmin validates the one-time setup code, creates the initial admin user, and returns a new web session.
func (s *Service) SetupAdmin(ctx context.Context, setupCode, username, password, ip string) (*store.User, *SessionResult, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, nil, fmt.Errorf("%w: username is required", ErrInvalidInput)
	}
	if err := ValidatePassword(password); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}

	count, err := s.store.CountUsers(ctx)
	if err != nil {
		return nil, nil, err
	}
	if count > 0 {
		return nil, nil, ErrSetupNotNeeded
	}

	s.setupMu.Lock()
	expectedHash := s.setupCodeHash
	s.setupMu.Unlock()

	providedSum := sha256.Sum256([]byte(strings.TrimSpace(setupCode)))
	if len(expectedHash) == 0 || subtle.ConstantTimeCompare(expectedHash, providedSum[:]) != 1 {
		s.audit(ctx, "setup_failed", nil, "setup", "", ip, map[string]any{"reason": "invalid_setup_code"})
		return nil, nil, ErrInvalidSetupCode
	}

	pwHash, err := s.hasher.Hash(ctx, password)
	if err != nil {
		return nil, nil, err
	}

	now := s.now().UTC()
	user := store.User{
		ID:                uuid.NewString(),
		Username:          username,
		PasswordHash:      pwHash,
		Role:              store.RoleAdmin,
		PasswordChangedAt: now,
		CreatedAt:         now,
	}
	if err := s.store.CreateInitialAdmin(ctx, user); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, nil, ErrSetupNotNeeded
		}
		return nil, nil, err
	}

	// Clear setup code immediately after successful setup.
	s.setupMu.Lock()
	s.setupCodeHash = nil
	s.setupMu.Unlock()

	sess, err := s.newSession(ctx, user.ID)
	if err != nil {
		return nil, nil, err
	}
	s.audit(ctx, "setup_completed", &Principal{User: user, IsSession: true}, "user", user.ID, ip, map[string]any{"username": user.Username})
	return &user, sess, nil
}

func (s *Service) newSession(ctx context.Context, userID string) (*SessionResult, error) {
	rawToken, err := randomBase64URL(32)
	if err != nil {
		return nil, fmt.Errorf("auth: generate session token: %w", err)
	}
	csrfToken, err := randomBase64URL(24)
	if err != nil {
		return nil, fmt.Errorf("auth: generate csrf token: %w", err)
	}
	now := s.now().UTC()
	sess := store.Session{
		ID:        uuid.NewString(),
		UserID:    userID,
		TokenHash: sha256Hex(rawToken),
		CSRFToken: csrfToken,
		ExpiresAt: now.Add(sessionTTL),
		CreatedAt: now,
	}
	if err := s.store.CreateSession(ctx, sess); err != nil {
		return nil, err
	}
	return &SessionResult{
		SessionID: sess.ID,
		RawToken:  rawToken,
		CSRFToken: csrfToken,
		ExpiresAt: sess.ExpiresAt,
	}, nil
}

// Login authenticates username/password with progressive brute-force slowdown and creates a web session.
func (s *Service) Login(ctx context.Context, username, password, ip string) (*store.User, *SessionResult, error) {
	username = strings.TrimSpace(username)
	if _, err := s.slowdown.Wait(ctx, ip, username); err != nil {
		return nil, nil, err
	}

	user, err := s.store.GetUserByUsername(ctx, username)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			s.slowdown.RecordFailure(ip, username)
			s.audit(ctx, "login_failed", nil, "user", "", ip, map[string]any{"username": username, "reason": "not_found"})
			return nil, nil, ErrUnauthorized
		}
		return nil, nil, err
	}
	if user.DisabledAt != nil {
		s.slowdown.RecordFailure(ip, username)
		s.audit(ctx, "login_failed", &Principal{User: *user, IsSession: true}, "user", user.ID, ip, map[string]any{"reason": "disabled"})
		return nil, nil, ErrUserDisabled
	}

	ok, err := s.hasher.Verify(ctx, password, user.PasswordHash)
	if err != nil || !ok {
		s.slowdown.RecordFailure(ip, username)
		s.audit(ctx, "login_failed", nil, "user", user.ID, ip, map[string]any{"username": user.Username, "reason": "invalid_password"})
		return nil, nil, ErrUnauthorized
	}

	s.slowdown.RecordSuccess(ip, username)
	sess, err := s.newSession(ctx, user.ID)
	if err != nil {
		return nil, nil, err
	}
	s.audit(ctx, "login_succeeded", &Principal{User: *user, IsSession: true}, "user", user.ID, ip, nil)
	return user, sess, nil
}

// Logout revokes the current web session.
func (s *Service) Logout(ctx context.Context, p *Principal, ip string) error {
	if p == nil || !p.IsSession || p.SessionID == "" {
		return ErrUnauthorized
	}
	if err := s.store.RevokeSession(ctx, p.SessionID); err != nil {
		return err
	}
	s.audit(ctx, "logout", p, "session", p.SessionID, ip, nil)
	return nil
}

// ChangePassword verifies currentPassword, updates the user's password, and invalidates all other active sessions.
func (s *Service) ChangePassword(ctx context.Context, p *Principal, currentPassword, newPassword, ip string) error {
	if p == nil || !p.IsSession {
		return ErrUnauthorized
	}
	if err := ValidatePassword(newPassword); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	user, err := s.store.GetUserByID(ctx, p.User.ID)
	if err != nil {
		return ErrUnauthorized
	}
	ok, err := s.hasher.Verify(ctx, currentPassword, user.PasswordHash)
	if err != nil || !ok {
		return ErrUnauthorized
	}
	newHash, err := s.hasher.Hash(ctx, newPassword)
	if err != nil {
		return err
	}
	if err := s.store.UpdateUserPassword(ctx, user.ID, newHash, s.now().UTC()); err != nil {
		return err
	}
	if err := s.store.RevokeOtherUserSessions(ctx, user.ID, p.SessionID); err != nil {
		return err
	}
	s.audit(ctx, "password_changed", p, "user", user.ID, ip, nil)
	return nil
}

// AdminResetPassword resets a target user's password and revokes all of their active web sessions.
// If adminActor is nil, this represents a local host CLI recovery (`onno admin reset-password`).
func (s *Service) AdminResetPassword(ctx context.Context, adminActor *Principal, targetUserID, newPassword, ip string) error {
	if adminActor != nil && !adminActor.IsAdminSession() {
		return ErrForbidden
	}
	if err := ValidatePassword(newPassword); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	newHash, err := s.hasher.Hash(ctx, newPassword)
	if err != nil {
		return err
	}
	if err := s.store.UpdateUserPassword(ctx, targetUserID, newHash, s.now().UTC()); err != nil {
		return err
	}
	if err := s.store.RevokeAllUserSessions(ctx, targetUserID); err != nil {
		return err
	}
	actor := adminActor
	if actor == nil {
		actor = &Principal{User: store.User{Username: "cli-admin"}}
	}
	s.audit(ctx, "password_reset", actor, "user", targetUserID, ip, map[string]any{"via_cli": adminActor == nil})
	return nil
}

// CreateInvite creates a 7-day single-use member invite link token (admin only).
func (s *Service) CreateInvite(ctx context.Context, adminActor *Principal, usernameHint string, grants []store.FolderGrant, ip string) (*store.Invite, string, error) {
	if !adminActor.IsAdminSession() {
		return nil, "", ErrForbidden
	}
	normGrants, err := ValidateGrants(grants)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	rawToken, err := randomBase64URL(24)
	if err != nil {
		return nil, "", fmt.Errorf("auth: generate invite token: %w", err)
	}
	now := s.now().UTC()
	inv := store.Invite{
		ID:           uuid.NewString(),
		TokenHash:    sha256Hex(rawToken),
		UsernameHint: strings.TrimSpace(usernameHint),
		Grants:       normGrants,
		CreatedBy:    adminActor.User.ID,
		ExpiresAt:    now.Add(inviteTTL),
		CreatedAt:    now,
	}
	if err := s.store.CreateInvite(ctx, inv); err != nil {
		return nil, "", err
	}
	s.audit(ctx, "invite_created", adminActor, "invite", inv.ID, ip, map[string]any{"username_hint": inv.UsernameHint})
	return &inv, rawToken, nil
}

// AcceptInvite consumes a single-use 7-day invite token, creates the member user, and opens a web session.
func (s *Service) AcceptInvite(ctx context.Context, rawToken, username, password, ip string) (*store.User, *SessionResult, error) {
	username = strings.TrimSpace(username)
	if rawToken == "" || username == "" {
		return nil, nil, fmt.Errorf("%w: token and username are required", ErrInvalidInput)
	}
	if err := ValidatePassword(password); err != nil {
		return nil, nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	pwHash, err := s.hasher.Hash(ctx, password)
	if err != nil {
		return nil, nil, err
	}
	now := s.now().UTC()
	user := store.User{
		ID:                uuid.NewString(),
		Username:          username,
		PasswordHash:      pwHash,
		Role:              store.RoleMember,
		PasswordChangedAt: now,
		CreatedAt:         now,
	}
	inv, err := s.store.ConsumeInviteAndCreateUser(ctx, sha256Hex(strings.TrimSpace(rawToken)), now, user)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrAlreadyUsed) {
			return nil, nil, ErrInviteInvalid
		}
		return nil, nil, err
	}
	sess, err := s.newSession(ctx, user.ID)
	if err != nil {
		return nil, nil, err
	}
	s.audit(ctx, "invite_accepted", &Principal{User: user, IsSession: true}, "invite", inv.ID, ip, map[string]any{"username": user.Username})
	return &user, sess, nil
}

// CreateToken issues a new opaque bearer token (`onno_...`), returning the raw token once.
func (s *Service) CreateToken(ctx context.Context, actor *Principal, req CreateTokenRequest, ip string) (*store.Token, string, error) {
	return s.createTokenInternal(ctx, actor, req, false, ip)
}

func (s *Service) createTokenInternal(ctx context.Context, actor *Principal, req CreateTokenRequest, allowOwnerLabel bool, ip string) (*store.Token, string, error) {
	if actor == nil {
		return nil, "", ErrUnauthorized
	}
	if !actor.IsSession {
		return nil, "", ErrForbidden
	}
	if !allowOwnerLabel && strings.EqualFold(strings.TrimSpace(req.Label), OwnerTokenLabel) {
		return nil, "", fmt.Errorf("%w: label %q is reserved", ErrInvalidInput, OwnerTokenLabel)
	}
	if req.TokenType != store.TokenTypeDevice && req.TokenType != store.TokenTypeAgent && req.TokenType != store.TokenTypeAPI {
		return nil, "", fmt.Errorf("%w: token_type must be device, agent, or api", ErrInvalidInput)
	}
	actorType := req.ActorType
	if actorType == "" {
		if req.TokenType == store.TokenTypeAgent {
			actorType = store.ActorTypeAgent
		} else {
			actorType = store.ActorTypePerson
		}
	}
	if actorType != store.ActorTypePerson && actorType != store.ActorTypeAgent {
		return nil, "", fmt.Errorf("%w: actor_type must be person or agent", ErrInvalidInput)
	}
	actorName := strings.TrimSpace(req.ActorName)
	if actorName == "" {
		actorName = actor.User.Username
	}
	grants, err := ValidateGrants(req.Grants)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if len(grants) == 0 {
		return nil, "", fmt.Errorf("%w: at least one folder grant is required", ErrInvalidInput)
	}

	rawSecret, err := randomBase64URL(32)
	if err != nil {
		return nil, "", fmt.Errorf("auth: generate bearer token: %w", err)
	}
	rawToken := bearerTokenPrefix + rawSecret

	now := s.now().UTC()
	var expiresAt *time.Time
	if !req.Never {
		if req.TTL != nil && *req.TTL > 0 {
			t := now.Add(*req.TTL)
			expiresAt = &t
		} else if req.TokenType != store.TokenTypeDevice {
			t := now.Add(defaultAgentTTL)
			expiresAt = &t
		}
	}

	tok := store.Token{
		ID:         uuid.NewString(),
		UserID:     actor.User.ID,
		Label:      strings.TrimSpace(req.Label),
		TokenType:  req.TokenType,
		ActorType:  actorType,
		ActorName:  actorName,
		DeviceName: strings.TrimSpace(req.DeviceName),
		TokenHash:  sha256Hex(rawToken),
		Grants:     grants,
		ExpiresAt:  expiresAt,
		CreatedAt:  now,
	}
	if err := s.store.CreateToken(ctx, tok); err != nil {
		return nil, "", err
	}
	s.audit(ctx, "token_created", actor, "token", tok.ID, ip, map[string]any{
		"token_type": tok.TokenType,
		"actor_type": tok.ActorType,
		"label":      tok.Label,
	})
	return &tok, rawToken, nil
}

// ListTokens lists tokens owned by the caller (or all tokens if caller is admin and all=true).
func (s *Service) ListTokens(ctx context.Context, actor *Principal, all bool) ([]store.Token, error) {
	if actor == nil {
		return nil, ErrUnauthorized
	}
	userID := actor.User.ID
	if all && actor.User.Role == store.RoleAdmin {
		userID = ""
	}
	return s.store.ListTokensByUser(ctx, userID)
}

// RevokeToken immediately revokes a token (owner or admin).
func (s *Service) RevokeToken(ctx context.Context, actor *Principal, tokenID, ip string) error {
	if actor == nil {
		return ErrUnauthorized
	}
	if !actor.IsSession && !actor.IsOwner() {
		return ErrForbidden
	}
	tok, err := s.store.GetTokenByID(ctx, tokenID)
	if err != nil {
		return err
	}
	if tok.UserID != actor.User.ID && actor.User.Role != store.RoleAdmin {
		return ErrForbidden
	}
	if err := s.store.RevokeToken(ctx, tokenID); err != nil {
		return err
	}
	s.notifyTokenRevoked(tokenID)
	s.audit(ctx, "token_revoked", actor, "token", tokenID, ip, map[string]any{"token_type": tok.TokenType})
	return nil
}

// CreateConnectCode creates a single-use 10-minute device pairing code.
func (s *Service) CreateConnectCode(ctx context.Context, actor *Principal, deviceName string, grants []store.FolderGrant, ip string) (*store.ConnectCode, string, error) {
	if actor == nil {
		return nil, "", ErrUnauthorized
	}
	if !actor.IsSession {
		return nil, "", ErrForbidden
	}
	deviceName = strings.TrimSpace(deviceName)
	if deviceName == "" {
		return nil, "", fmt.Errorf("%w: device_name is required", ErrInvalidInput)
	}
	if len(grants) == 0 {
		grants = []store.FolderGrant{{PathPrefix: "/", Mode: store.ModeWrite}}
	}
	normGrants, err := ValidateGrants(grants)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	rawCode, err := randomBase64URL(24)
	if err != nil {
		return nil, "", fmt.Errorf("auth: generate connect code: %w", err)
	}
	now := s.now().UTC()
	cc := store.ConnectCode{
		ID:         uuid.NewString(),
		CodeHash:   sha256Hex(rawCode),
		UserID:     actor.User.ID,
		DeviceName: deviceName,
		Grants:     normGrants,
		ExpiresAt:  now.Add(connectCodeTTL),
		CreatedAt:  now,
	}
	if err := s.store.CreateConnectCode(ctx, cc); err != nil {
		return nil, "", err
	}
	s.audit(ctx, "connect_code_created", actor, "connect_code", cc.ID, ip, map[string]any{"device_name": deviceName})
	return &cc, rawCode, nil
}

// ExchangeConnectCode consumes a single-use 10-minute connect code and returns a new device bearer token.
func (s *Service) ExchangeConnectCode(ctx context.Context, rawCode, ip string) (*store.Token, string, error) {
	rawCode = strings.TrimSpace(rawCode)
	if rawCode == "" {
		return nil, "", ErrConnectInvalid
	}
	now := s.now().UTC()
	cc, err := s.store.ConsumeConnectCode(ctx, sha256Hex(rawCode), now)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrAlreadyUsed) {
			return nil, "", ErrConnectInvalid
		}
		return nil, "", err
	}
	user, err := s.store.GetUserByID(ctx, cc.UserID)
	if err != nil || user.DisabledAt != nil {
		return nil, "", ErrUserDisabled
	}

	rawSecret, err := randomBase64URL(32)
	if err != nil {
		return nil, "", fmt.Errorf("auth: generate device token: %w", err)
	}
	rawToken := bearerTokenPrefix + rawSecret

	tok := store.Token{
		ID:         uuid.NewString(),
		UserID:     user.ID,
		Label:      cc.DeviceName,
		TokenType:  store.TokenTypeDevice,
		ActorType:  store.ActorTypePerson,
		ActorName:  user.Username,
		DeviceName: cc.DeviceName,
		TokenHash:  sha256Hex(rawToken),
		Grants:     cc.Grants,
		ExpiresAt:  nil, // Devices default to never expire.
		CreatedAt:  now,
	}
	if err := s.store.CreateToken(ctx, tok); err != nil {
		return nil, "", err
	}
	s.audit(ctx, "connect_code_exchanged", &Principal{User: *user, Token: &tok}, "token", tok.ID, ip, map[string]any{"device_name": cc.DeviceName})
	return &tok, rawToken, nil
}

// AuthenticateSession validates a raw session cookie token and returns the active Principal.
func (s *Service) AuthenticateSession(ctx context.Context, rawSessionToken string) (*Principal, error) {
	if rawSessionToken == "" {
		return nil, ErrUnauthorized
	}
	sess, err := s.store.GetSessionByHash(ctx, sha256Hex(rawSessionToken))
	if err != nil {
		return nil, ErrUnauthorized
	}
	now := s.now().UTC()
	if sess.RevokedAt != nil || !now.Before(sess.ExpiresAt) {
		return nil, ErrUnauthorized
	}
	user, err := s.store.GetUserByID(ctx, sess.UserID)
	if err != nil || user.DisabledAt != nil {
		return nil, ErrUnauthorized
	}
	var scopedTok *store.Token
	if sess.TokenID != "" {
		tok, err := s.store.GetTokenByID(ctx, sess.TokenID)
		if err != nil || tok.RevokedAt != nil || (tok.ExpiresAt != nil && !now.Before(*tok.ExpiresAt)) {
			return nil, ErrUnauthorized
		}
		scopedTok = tok
	}
	return &Principal{
		User:      *user,
		IsSession: true,
		SessionID: sess.ID,
		CSRFToken: sess.CSRFToken,
		Token:     scopedTok,
	}, nil
}

// AuthenticateBearer validates a raw `onno_...` bearer token and returns the active Principal.
func (s *Service) AuthenticateBearer(ctx context.Context, rawBearerToken string) (*Principal, error) {
	if !strings.HasPrefix(rawBearerToken, bearerTokenPrefix) {
		return nil, ErrUnauthorized
	}
	tok, err := s.store.GetTokenByHash(ctx, sha256Hex(rawBearerToken))
	if err != nil {
		return nil, ErrUnauthorized
	}
	now := s.now().UTC()
	if tok.RevokedAt != nil {
		return nil, ErrUnauthorized
	}
	if tok.ExpiresAt != nil && !now.Before(*tok.ExpiresAt) {
		return nil, ErrUnauthorized
	}
	user, err := s.store.GetUserByID(ctx, tok.UserID)
	if err != nil || user.DisabledAt != nil {
		return nil, ErrUnauthorized
	}
	return &Principal{
		User:      *user,
		IsSession: false,
		Token:     tok,
	}, nil
}

// AuthorizePath enforces the privilege-ceiling invariant:
//   - Disabled users are immediately rejected.
//   - Admin web sessions have full read/write access.
//   - Member web sessions are checked against their current user_folder_grants.
//   - Bearer tokens must be active, non-expired, and allowed by BOTH their own token_folder_grants
//     AND their owning user's current user_folder_grants (unless the owner is an admin).
func (s *Service) AuthorizePath(ctx context.Context, p *Principal, rawPath, requiredMode, ip string) error {
	if p == nil {
		return ErrUnauthorized
	}
	normPath, err := NormalizePathPrefix(rawPath)
	if err != nil {
		return ErrInvalidPath
	}

	// Re-fetch user to ensure disabled status and grants take effect immediately.
	user, err := s.store.GetUserByID(ctx, p.User.ID)
	if err != nil || user.DisabledAt != nil {
		s.audit(ctx, "permission_denied", p, "path", normPath, ip, map[string]any{"mode": requiredMode, "reason": "user_disabled"})
		return ErrUnauthorized
	}

	if p.Token != nil {
		// Re-fetch token to ensure immediate revocation and expiry checks.
		tok, err := s.store.GetTokenByID(ctx, p.Token.ID)
		if err != nil || tok.RevokedAt != nil || (tok.ExpiresAt != nil && !s.now().UTC().Before(*tok.ExpiresAt)) {
			s.audit(ctx, "permission_denied", p, "path", normPath, ip, map[string]any{"mode": requiredMode, "reason": "token_inactive"})
			return ErrUnauthorized
		}
		if !GrantsAllow(tok.Grants, normPath, requiredMode) {
			s.audit(ctx, "permission_denied", p, "path", normPath, ip, map[string]any{"mode": requiredMode, "reason": "token_scope"})
			return ErrForbidden
		}
	}

	// Privilege ceiling check against owning user's current grants.
	if user.Role == store.RoleAdmin {
		return nil
	}
	userGrants, err := s.store.GetUserGrants(ctx, user.ID)
	if err != nil {
		return err
	}
	if !GrantsAllow(userGrants, normPath, requiredMode) {
		s.audit(ctx, "permission_denied", p, "path", normPath, ip, map[string]any{"mode": requiredMode, "reason": "user_ceiling"})
		return ErrForbidden
	}
	return nil
}

// CanAccessPath performs the exact same privilege-ceiling check as AuthorizePath without writing
// an audit_log entry on denial. Used for filtering listings and access-controlled deduplication.
func (s *Service) CanAccessPath(ctx context.Context, p *Principal, rawPath, requiredMode string) bool {
	if p == nil {
		return false
	}
	normPath, err := NormalizePathPrefix(rawPath)
	if err != nil {
		return false
	}
	user, err := s.store.GetUserByID(ctx, p.User.ID)
	if err != nil || user.DisabledAt != nil {
		return false
	}
	if p.Token != nil {
		tok, err := s.store.GetTokenByID(ctx, p.Token.ID)
		if err != nil || tok.RevokedAt != nil || (tok.ExpiresAt != nil && !s.now().UTC().Before(*tok.ExpiresAt)) {
			return false
		}
		if !GrantsAllow(tok.Grants, normPath, requiredMode) {
			return false
		}
	}
	if user.Role == store.RoleAdmin {
		return true
	}
	userGrants, err := s.store.GetUserGrants(ctx, user.ID)
	if err != nil {
		return false
	}
	return GrantsAllow(userGrants, normPath, requiredMode)
}

// EffectiveReadPrefixes returns the normalized lowercase folder prefixes the principal is currently
// authorized to read (applying the privilege ceiling between token grants and user grants).
// Returns []string{"/"} if the caller has full read access, or an empty slice if none.
func (s *Service) EffectiveReadPrefixes(ctx context.Context, p *Principal) ([]string, error) {
	if p == nil {
		return nil, ErrUnauthorized
	}
	user, err := s.store.GetUserByID(ctx, p.User.ID)
	if err != nil || user.DisabledAt != nil {
		return nil, ErrUnauthorized
	}

	var tokenPrefixes []string
	hasToken := p.Token != nil
	if hasToken {
		tok, err := s.store.GetTokenByID(ctx, p.Token.ID)
		if err != nil || tok.RevokedAt != nil || (tok.ExpiresAt != nil && !s.now().UTC().Before(*tok.ExpiresAt)) {
			return nil, ErrUnauthorized
		}
		for _, g := range tok.Grants {
			if ModeSatisfies(g.Mode, store.ModeRead) {
				tokenPrefixes = append(tokenPrefixes, strings.ToLower(g.PathPrefix))
			}
		}
		if len(tokenPrefixes) == 0 {
			return nil, nil
		}
	}

	if user.Role == store.RoleAdmin {
		if !hasToken {
			return []string{"/"}, nil
		}
		return dedupePrefixes(tokenPrefixes), nil
	}

	userGrants, err := s.store.GetUserGrants(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	var userPrefixes []string
	for _, g := range userGrants {
		if ModeSatisfies(g.Mode, store.ModeRead) {
			userPrefixes = append(userPrefixes, strings.ToLower(g.PathPrefix))
		}
	}
	if len(userPrefixes) == 0 {
		return nil, nil
	}
	if !hasToken {
		return dedupePrefixes(userPrefixes), nil
	}

	// Intersect tokenPrefixes and userPrefixes under the privilege ceiling.
	var intersected []string
	for _, tp := range tokenPrefixes {
		for _, up := range userPrefixes {
			if PathMatchesPrefix(tp, up) {
				intersected = append(intersected, tp)
			} else if PathMatchesPrefix(up, tp) {
				intersected = append(intersected, up)
			}
		}
	}
	return dedupePrefixes(intersected), nil
}

func dedupePrefixes(prefixes []string) []string {
	if len(prefixes) == 0 {
		return nil
	}
	for _, p := range prefixes {
		if p == "/" {
			return []string{"/"}
		}
	}
	seen := make(map[string]struct{}, len(prefixes))
	out := make([]string, 0, len(prefixes))
	for _, p := range prefixes {
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

// DisableUser enables or disables a user account (admin only). Disabling also revokes all active sessions.
func (s *Service) DisableUser(ctx context.Context, adminActor *Principal, userID string, disabled bool, ip string) error {
	if !adminActor.IsAdminSession() {
		return ErrForbidden
	}
	if err := s.store.SetUserDisabled(ctx, userID, disabled); err != nil {
		return err
	}
	if disabled {
		if err := s.store.RevokeAllUserSessions(ctx, userID); err != nil {
			return err
		}
		s.notifyUserDisabled(userID)
	}
	eventType := "user_enabled"
	if disabled {
		eventType = "user_disabled"
	}
	s.audit(ctx, eventType, adminActor, "user", userID, ip, nil)
	return nil
}

// SetUserGrants replaces a member's folder grants (admin only). Takes effect immediately for all their tokens.
func (s *Service) SetUserGrants(ctx context.Context, adminActor *Principal, userID string, grants []store.FolderGrant, ip string) error {
	if !adminActor.IsAdminSession() {
		return ErrForbidden
	}
	normGrants, err := ValidateGrants(grants)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := s.store.SetUserGrants(ctx, userID, normGrants); err != nil {
		return err
	}
	s.audit(ctx, "user_grants_updated", adminActor, "user", userID, ip, map[string]any{"grant_count": len(normGrants)})
	return nil
}

// ListUsers returns all users with their folder grants (admin only).
func (s *Service) ListUsers(ctx context.Context, adminActor *Principal) ([]store.UserWithGrants, error) {
	if !adminActor.IsAdminSession() {
		return nil, ErrForbidden
	}
	return s.store.ListUsers(ctx)
}

// GetSettings returns the hub settings (admin only).
func (s *Service) GetSettings(ctx context.Context, adminActor *Principal) (store.HubSettings, error) {
	if !adminActor.IsAdminSession() {
		return store.HubSettings{}, ErrForbidden
	}
	meta, err := s.store.GetHubMeta(ctx)
	if err != nil {
		return store.HubSettings{}, err
	}
	return meta.Settings, nil
}

// UpdateSettings validates and persists hub settings (admin only).
func (s *Service) UpdateSettings(ctx context.Context, adminActor *Principal, settings store.HubSettings, ip string) (store.HubSettings, error) {
	if !adminActor.IsAdminSession() {
		return store.HubSettings{}, ErrForbidden
	}
	if settings.RetentionDays < 1 || settings.AgentReadsPerMin < 1 || settings.AgentWritesPerMin < 1 || settings.DeviceMaxConcurrentTransfers < 1 {
		return store.HubSettings{}, fmt.Errorf("%w: positive limits required", ErrInvalidInput)
	}
	if settings.DiskReservePercent < 0 || settings.DiskReservePercent > 90 || settings.DiskReserveMinBytes < 0 || settings.DiskReserveMaxBytes < settings.DiskReserveMinBytes {
		return store.HubSettings{}, fmt.Errorf("%w: invalid disk reserve bounds", ErrInvalidInput)
	}
	if err := s.store.UpdateSettings(ctx, settings); err != nil {
		return store.HubSettings{}, err
	}
	s.audit(ctx, "settings_updated", adminActor, "hub_settings", "1", ip, nil)
	return settings, nil
}

// ListAudit returns paginated audit log entries (admin only).
func (s *Service) ListAudit(ctx context.Context, adminActor *Principal, cursor int64, limit int) ([]store.AuditEntry, int64, error) {
	if !adminActor.IsAdminSession() {
		return nil, 0, ErrForbidden
	}
	return s.store.ListAudit(ctx, cursor, limit)
}

// GetDeviceSyncFolders returns the selective sync folders for a device token (owner or admin).
func (s *Service) GetDeviceSyncFolders(ctx context.Context, actor *Principal, tokenID string) ([]string, error) {
	if actor == nil {
		return nil, ErrUnauthorized
	}
	tok, err := s.store.GetTokenByID(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	if tok.UserID != actor.User.ID && actor.User.Role != store.RoleAdmin {
		return nil, ErrForbidden
	}
	return s.store.GetDeviceSyncFolders(ctx, tokenID)
}

// SetDeviceSyncFolders updates the selective sync folders for a device token (owner or admin).
func (s *Service) SetDeviceSyncFolders(ctx context.Context, actor *Principal, tokenID string, folders []string) ([]string, error) {
	if actor == nil {
		return nil, ErrUnauthorized
	}
	tok, err := s.store.GetTokenByID(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	if tok.UserID != actor.User.ID && actor.User.Role != store.RoleAdmin {
		return nil, ErrForbidden
	}
	norm := make([]string, 0, len(folders))
	seen := make(map[string]struct{}, len(folders))
	for _, f := range folders {
		p, err := NormalizePathPrefix(f)
		if err != nil {
			return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
		}
		key := strings.ToLower(p)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		norm = append(norm, p)
	}
	if err := s.store.SetDeviceSyncFolders(ctx, tokenID, norm); err != nil {
		return nil, err
	}
	return norm, nil
}
