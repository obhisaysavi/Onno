package store

import (
	"errors"
	"time"
)

// Sentinel repository errors.
var (
	ErrNotFound       = errors.New("not found")
	ErrConflict       = errors.New("conflict")
	ErrAlreadyUsed    = errors.New("already used")
	ErrResyncRequired = errors.New("resync required")
)

// Role constants for users.
const (
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// Grant mode constants for folder permissions.
const (
	ModeRead  = "read"
	ModeWrite = "write"
)

// Token type constants.
const (
	TokenTypeDevice = "device"
	TokenTypeAgent  = "agent"
	TokenTypeAPI    = "api"
)

// Actor type constants.
const (
	ActorTypePerson = "person"
	ActorTypeAgent  = "agent"
)

// Sharing mode constants.
const (
	SharingModeOff       = "off"
	SharingModeLAN       = "lan"
	SharingModeTailscale = "tailscale"
	SharingModeDomain    = "domain"
)

// JoinInvite status constants.
const (
	JoinStatusPendingClaim    = "pending_claim"
	JoinStatusPendingApproval = "pending_approval"
	JoinStatusApproved        = "approved"
	JoinStatusRejected        = "rejected"
)

// SharingConfig stores the owner's sharing configuration in hub_meta.
type SharingConfig struct {
	Mode              string `json:"mode"`
	ListenAddr        string `json:"listen_addr,omitempty"`
	Domain            string `json:"domain,omitempty"`
	PublicURL         string `json:"public_url,omitempty"`
	FirewallConfirmed bool   `json:"firewall_confirmed,omitempty"`
}

// HubSettings holds admin-configurable hub settings stored in hub_meta.
type HubSettings struct {
	HostName                     string        `json:"host_name,omitempty"`
	Sharing                      SharingConfig `json:"sharing,omitempty"`
	RetentionDays                int           `json:"retention_days"`
	MaxFileSizeBytes             int64         `json:"max_file_size_bytes"`
	DiskReservePercent           float64       `json:"disk_reserve_percent"`
	DiskReserveMinBytes          int64         `json:"disk_reserve_min_bytes"`
	DiskReserveMaxBytes          int64         `json:"disk_reserve_max_bytes"`
	AgentReadsPerMin             int           `json:"agent_reads_per_min"`
	AgentWritesPerMin            int           `json:"agent_writes_per_min"`
	DeviceMaxConcurrentTransfers int           `json:"device_max_concurrent_transfers"`
	S3LRUCacheBytes              int64         `json:"s3_lru_cache_bytes"`
}

// DefaultHubSettings returns the spec-defined default hub settings.
func DefaultHubSettings() HubSettings {
	return HubSettings{
		Sharing: SharingConfig{
			Mode:       SharingModeOff,
			ListenAddr: "0.0.0.0:8444",
		},
		RetentionDays:                90,
		MaxFileSizeBytes:             0,
		DiskReservePercent:           5.0,
		DiskReserveMinBytes:          1 << 30,  // 1 GiB
		DiskReserveMaxBytes:          10 << 30, // 10 GiB
		AgentReadsPerMin:             600,
		AgentWritesPerMin:            120,
		DeviceMaxConcurrentTransfers: 8,
		S3LRUCacheBytes:              2 << 30, // 2 GiB
	}
}

// HubMeta represents singleton hub metadata stored in hub_meta.
type HubMeta struct {
	InstanceID    string      `json:"instance_id"`
	SchemaVersion int         `json:"schema_version"`
	Settings      HubSettings `json:"settings"`
	CreatedAt     time.Time   `json:"created_at"`
	UpdatedAt     time.Time   `json:"updated_at"`
}

// User represents an Onno user account.
type User struct {
	ID                string     `json:"id"`
	Username          string     `json:"username"`
	PasswordHash      string     `json:"-"`
	Role              string     `json:"role"`
	DisabledAt        *time.Time `json:"disabled_at,omitempty"`
	PasswordChangedAt time.Time  `json:"password_changed_at"`
	CreatedAt         time.Time  `json:"created_at"`
}

// FolderGrant represents a read or write permission on a normalized folder prefix.
type FolderGrant struct {
	PathPrefix string `json:"path_prefix"`
	Mode       string `json:"mode"`
}

// UserWithGrants pairs a user with their assigned folder grants.
type UserWithGrants struct {
	User
	Grants []FolderGrant `json:"grants"`
}

// Invite represents a single-use 7-day member invite.
type Invite struct {
	ID           string        `json:"id"`
	TokenHash    string        `json:"-"`
	UsernameHint string        `json:"username_hint,omitempty"`
	Grants       []FolderGrant `json:"grants"`
	CreatedBy    string        `json:"created_by"`
	ExpiresAt    time.Time     `json:"expires_at"`
	UsedAt       *time.Time    `json:"used_at,omitempty"`
	CreatedAt    time.Time     `json:"created_at"`
}

// Session represents a web UI cookie session.
type Session struct {
	ID         string     `json:"id"`
	UserID     string     `json:"user_id"`
	TokenID    string     `json:"token_id,omitempty"`
	TokenHash  string     `json:"-"`
	CSRFToken  string     `json:"-"`
	Label      string     `json:"label,omitempty"`
	LastSeenAt *time.Time `json:"last_seen_at,omitempty"`
	ExpiresAt  time.Time  `json:"expires_at"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

// LoginLink represents a single-use, short-lived web login link (onno open / phone QR).
type LoginLink struct {
	ID        string     `json:"id"`
	CodeHash  string     `json:"-"`
	UserID    string     `json:"user_id"`
	TokenID   string     `json:"token_id,omitempty"`
	Purpose   string     `json:"purpose"`
	Label     string     `json:"label,omitempty"`
	ExpiresAt time.Time  `json:"expires_at"`
	UsedAt    *time.Time `json:"used_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
}

// JoinInvite represents a 24-hour single-use invite with host Approve/Reject workflow.
type JoinInvite struct {
	ID              string        `json:"id"`
	CodeHash        string        `json:"-"`
	Name            string        `json:"name"`
	Grants          []FolderGrant `json:"grants"`
	Status          string        `json:"status"`
	DeviceName      string        `json:"device_name,omitempty"`
	DeviceOS        string        `json:"device_os,omitempty"`
	ClaimSecretHash string        `json:"-"`
	IssuedTokenID   string        `json:"issued_token_id,omitempty"`
	ExpiresAt       time.Time     `json:"expires_at"`
	ClaimedAt       *time.Time    `json:"claimed_at,omitempty"`
	DecidedAt       *time.Time    `json:"decided_at,omitempty"`
	CreatedAt       time.Time     `json:"created_at"`
}

// Token represents an opaque bearer token (stored as SHA-256 hash only).
type Token struct {
	ID         string        `json:"id"`
	UserID     string        `json:"user_id"`
	Label      string        `json:"label"`
	TokenType  string        `json:"token_type"`
	ActorType  string        `json:"actor_type"`
	ActorName  string        `json:"actor_name"`
	DeviceName string        `json:"device_name,omitempty"`
	TokenHash  string        `json:"-"`
	Grants     []FolderGrant `json:"grants"`
	ExpiresAt  *time.Time    `json:"expires_at,omitempty"`
	RevokedAt  *time.Time    `json:"revoked_at,omitempty"`
	CreatedAt  time.Time     `json:"created_at"`
}

// ConnectCode represents a single-use 10-minute device pairing code.
type ConnectCode struct {
	ID         string        `json:"id"`
	CodeHash   string        `json:"-"`
	UserID     string        `json:"user_id"`
	DeviceName string        `json:"device_name"`
	Grants     []FolderGrant `json:"grants"`
	ExpiresAt  time.Time     `json:"expires_at"`
	UsedAt     *time.Time    `json:"used_at,omitempty"`
	CreatedAt  time.Time     `json:"created_at"`
}

// AuditEntry represents an append-only security/admin audit log row.
type AuditEntry struct {
	ID          int64     `json:"id"`
	EventType   string    `json:"event_type"`
	ActorUserID string    `json:"actor_user_id,omitempty"`
	ActorType   string    `json:"actor_type,omitempty"`
	ActorName   string    `json:"actor_name,omitempty"`
	TargetType  string    `json:"target_type,omitempty"`
	TargetID    string    `json:"target_id,omitempty"`
	IPAddress   string    `json:"ip_address,omitempty"`
	DetailsJSON string    `json:"details_json,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}
