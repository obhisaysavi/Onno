package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, s)
}

func parseNullTime(ns sql.NullString) (*time.Time, error) {
	if !ns.Valid || ns.String == "" {
		return nil, nil
	}
	t, err := parseTime(ns.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func isUniqueConstraintErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "constraint failed: UNIQUE")
}

// GetHubMeta returns the singleton hub metadata row.
func (s *Store) GetHubMeta(ctx context.Context) (*HubMeta, error) {
	var meta HubMeta
	var settingsJSON, createdStr, updatedStr string
	err := s.reader.QueryRowContext(ctx, `
		SELECT instance_id, schema_version, settings_json, created_at, updated_at
		FROM hub_meta WHERE id = 1`).Scan(
		&meta.InstanceID, &meta.SchemaVersion, &settingsJSON, &createdStr, &updatedStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get hub_meta: %w", err)
	}
	if err := json.Unmarshal([]byte(settingsJSON), &meta.Settings); err != nil {
		return nil, fmt.Errorf("store: decode hub settings: %w", err)
	}
	if meta.CreatedAt, err = parseTime(createdStr); err != nil {
		return nil, err
	}
	if meta.UpdatedAt, err = parseTime(updatedStr); err != nil {
		return nil, err
	}
	return &meta, nil
}

// UpdateSettings updates the persisted hub settings JSON.
func (s *Store) UpdateSettings(ctx context.Context, settings HubSettings) error {
	raw, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("store: marshal settings: %w", err)
	}
	_, err = s.writer.ExecContext(ctx,
		`UPDATE hub_meta SET settings_json = ?, updated_at = ? WHERE id = 1`,
		string(raw), formatTime(s.now()))
	if err != nil {
		return fmt.Errorf("store: update settings: %w", err)
	}
	return nil
}

// CountUsers returns the total number of user accounts.
func (s *Store) CountUsers(ctx context.Context) (int, error) {
	var n int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count users: %w", err)
	}
	return n, nil
}

// CreateUser inserts a new user and optional initial folder grants atomically.
func (s *Store) CreateUser(ctx context.Context, u User, grants []FolderGrant) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin create user: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO users (id, username, password_hash, role, disabled_at, password_changed_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		u.ID, u.Username, u.PasswordHash, u.Role, nil, formatTime(u.PasswordChangedAt), formatTime(u.CreatedAt))
	if err != nil {
		if isUniqueConstraintErr(err) {
			return ErrConflict
		}
		return fmt.Errorf("store: insert user: %w", err)
	}

	for _, g := range grants {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO user_folder_grants (user_id, path_prefix, mode) VALUES (?, ?, ?)`,
			u.ID, g.PathPrefix, g.Mode); err != nil {
			return fmt.Errorf("store: insert user grant: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit create user: %w", err)
	}
	return nil
}

// CreateInitialAdmin atomically creates the first admin user only if zero users currently exist.
func (s *Store) CreateInitialAdmin(ctx context.Context, u User) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin create initial admin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return fmt.Errorf("store: count users in tx: %w", err)
	}
	if count > 0 {
		return ErrConflict
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO users (id, username, password_hash, role, disabled_at, password_changed_at, created_at)
		VALUES (?, ?, ?, ?, NULL, ?, ?)`,
		u.ID, u.Username, u.PasswordHash, RoleAdmin, formatTime(u.PasswordChangedAt), formatTime(u.CreatedAt))
	if err != nil {
		if isUniqueConstraintErr(err) {
			return ErrConflict
		}
		return fmt.Errorf("store: insert initial admin: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit initial admin: %w", err)
	}
	return nil
}

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	var disabledAt sql.NullString
	var pwChanged, created string
	if err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &disabledAt, &pwChanged, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var err error
	if u.DisabledAt, err = parseNullTime(disabledAt); err != nil {
		return nil, err
	}
	if u.PasswordChangedAt, err = parseTime(pwChanged); err != nil {
		return nil, err
	}
	if u.CreatedAt, err = parseTime(created); err != nil {
		return nil, err
	}
	return &u, nil
}

// GetUserByID fetches a user by ID.
func (s *Store) GetUserByID(ctx context.Context, id string) (*User, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, disabled_at, password_changed_at, created_at
		FROM users WHERE id = ?`, id)
	return scanUser(row)
}

// GetUserByUsername fetches a user by case-insensitive username.
func (s *Store) GetUserByUsername(ctx context.Context, username string) (*User, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, disabled_at, password_changed_at, created_at
		FROM users WHERE username = ?`, username)
	return scanUser(row)
}

// GetFirstAdmin returns the earliest created admin user (used by CLI password recovery).
func (s *Store) GetFirstAdmin(ctx context.Context) (*User, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, username, password_hash, role, disabled_at, password_changed_at, created_at
		FROM users WHERE role = 'admin' ORDER BY created_at ASC LIMIT 1`)
	return scanUser(row)
}

// ListUsers returns all users along with their folder grants.
func (s *Store) ListUsers(ctx context.Context) ([]UserWithGrants, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, username, password_hash, role, disabled_at, password_changed_at, created_at
		FROM users ORDER BY created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list users: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []UserWithGrants
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan user: %w", err)
		}
		out = append(out, UserWithGrants{User: *u, Grants: []FolderGrant{}})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		grants, err := s.GetUserGrants(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Grants = grants
	}
	return out, nil
}

// SetUserDisabled enables or disables a user account.
func (s *Store) SetUserDisabled(ctx context.Context, userID string, disabled bool) error {
	var val any
	if disabled {
		val = formatTime(s.now())
	}
	res, err := s.writer.ExecContext(ctx, `UPDATE users SET disabled_at = ? WHERE id = ?`, val, userID)
	if err != nil {
		return fmt.Errorf("store: set user disabled: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// UpdateUserPassword updates a user's password hash and timestamp.
func (s *Store) UpdateUserPassword(ctx context.Context, userID, passwordHash string, changedAt time.Time) error {
	res, err := s.writer.ExecContext(ctx,
		`UPDATE users SET password_hash = ?, password_changed_at = ? WHERE id = ?`,
		passwordHash, formatTime(changedAt), userID)
	if err != nil {
		return fmt.Errorf("store: update user password: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// GetUserGrants returns all folder grants for a user.
func (s *Store) GetUserGrants(ctx context.Context, userID string) ([]FolderGrant, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT path_prefix, mode FROM user_folder_grants WHERE user_id = ? ORDER BY path_prefix ASC`, userID)
	if err != nil {
		return nil, fmt.Errorf("store: get user grants: %w", err)
	}
	defer func() { _ = rows.Close() }()

	grants := []FolderGrant{}
	for rows.Next() {
		var g FolderGrant
		if err := rows.Scan(&g.PathPrefix, &g.Mode); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// SetUserGrants replaces all folder grants for a user atomically.
func (s *Store) SetUserGrants(ctx context.Context, userID string, grants []FolderGrant) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin set user grants: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM users WHERE id = ?`, userID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM user_folder_grants WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("store: clear user grants: %w", err)
	}
	for _, g := range grants {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO user_folder_grants (user_id, path_prefix, mode) VALUES (?, ?, ?)`,
			userID, g.PathPrefix, g.Mode); err != nil {
			return fmt.Errorf("store: insert user grant: %w", err)
		}
	}
	return tx.Commit()
}

// CreateInvite inserts a new member invite.
func (s *Store) CreateInvite(ctx context.Context, inv Invite) error {
	grantsRaw, err := json.Marshal(inv.Grants)
	if err != nil {
		return fmt.Errorf("store: marshal invite grants: %w", err)
	}
	_, err = s.writer.ExecContext(ctx, `
		INSERT INTO invites (id, token_hash, username_hint, grants_json, created_by, expires_at, used_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, NULL, ?)`,
		inv.ID, inv.TokenHash, inv.UsernameHint, string(grantsRaw), inv.CreatedBy,
		formatTime(inv.ExpiresAt), formatTime(inv.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: create invite: %w", err)
	}
	return nil
}

// ConsumeInviteAndCreateUser atomically validates an invite token hash, marks it used,
// and creates the member user with the invite's folder grants.
func (s *Store) ConsumeInviteAndCreateUser(ctx context.Context, tokenHash string, now time.Time, u User) (*Invite, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin consume invite: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var inv Invite
	var grantsJSON, expiresStr, createdStr string
	var usedAt sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT id, token_hash, username_hint, grants_json, created_by, expires_at, used_at, created_at
		FROM invites WHERE token_hash = ?`, tokenHash).Scan(
		&inv.ID, &inv.TokenHash, &inv.UsernameHint, &grantsJSON, &inv.CreatedBy, &expiresStr, &usedAt, &createdStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: query invite: %w", err)
	}
	if inv.ExpiresAt, err = parseTime(expiresStr); err != nil {
		return nil, err
	}
	if inv.CreatedAt, err = parseTime(createdStr); err != nil {
		return nil, err
	}
	if inv.UsedAt, err = parseNullTime(usedAt); err != nil {
		return nil, err
	}
	if inv.UsedAt != nil {
		return nil, ErrAlreadyUsed
	}
	if !now.Before(inv.ExpiresAt) {
		return nil, ErrNotFound
	}
	if err := json.Unmarshal([]byte(grantsJSON), &inv.Grants); err != nil {
		return nil, fmt.Errorf("store: decode invite grants: %w", err)
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE invites SET used_at = ? WHERE id = ? AND used_at IS NULL`,
		formatTime(now), inv.ID)
	if err != nil {
		return nil, fmt.Errorf("store: mark invite used: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrAlreadyUsed
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO users (id, username, password_hash, role, disabled_at, password_changed_at, created_at)
		VALUES (?, ?, ?, ?, NULL, ?, ?)`,
		u.ID, u.Username, u.PasswordHash, RoleMember, formatTime(u.PasswordChangedAt), formatTime(u.CreatedAt))
	if err != nil {
		if isUniqueConstraintErr(err) {
			return nil, ErrConflict
		}
		return nil, fmt.Errorf("store: insert invited user: %w", err)
	}

	for _, g := range inv.Grants {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO user_folder_grants (user_id, path_prefix, mode) VALUES (?, ?, ?)`,
			u.ID, g.PathPrefix, g.Mode); err != nil {
			return nil, fmt.Errorf("store: insert invited user grant: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit consume invite: %w", err)
	}
	return &inv, nil
}

// CreateSession persists a new web session.
func (s *Store) CreateSession(ctx context.Context, sess Session) error {
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO sessions (id, user_id, token_hash, csrf_token, expires_at, revoked_at, created_at)
		VALUES (?, ?, ?, ?, ?, NULL, ?)`,
		sess.ID, sess.UserID, sess.TokenHash, sess.CSRFToken, formatTime(sess.ExpiresAt), formatTime(sess.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: create session: %w", err)
	}
	return nil
}

// GetSessionByHash looks up a session by SHA-256 token hash.
func (s *Store) GetSessionByHash(ctx context.Context, tokenHash string) (*Session, error) {
	var sess Session
	var expiresStr, createdStr string
	var revokedAt sql.NullString
	err := s.reader.QueryRowContext(ctx, `
		SELECT id, user_id, token_id, token_hash, csrf_token, expires_at, revoked_at, created_at
		FROM sessions WHERE token_hash = ?`, tokenHash).Scan(
		&sess.ID, &sess.UserID, &sess.TokenID, &sess.TokenHash, &sess.CSRFToken, &expiresStr, &revokedAt, &createdStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get session: %w", err)
	}
	if sess.ExpiresAt, err = parseTime(expiresStr); err != nil {
		return nil, err
	}
	if sess.CreatedAt, err = parseTime(createdStr); err != nil {
		return nil, err
	}
	if sess.RevokedAt, err = parseNullTime(revokedAt); err != nil {
		return nil, err
	}
	return &sess, nil
}

// RevokeSession revokes a single session by ID.
func (s *Store) RevokeSession(ctx context.Context, sessionID string) error {
	_, err := s.writer.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		formatTime(s.now()), sessionID)
	return err
}

// RevokeOtherUserSessions revokes all active sessions for userID except keepSessionID.
func (s *Store) RevokeOtherUserSessions(ctx context.Context, userID, keepSessionID string) error {
	_, err := s.writer.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE user_id = ? AND id != ? AND revoked_at IS NULL`,
		formatTime(s.now()), userID, keepSessionID)
	return err
}

// RevokeAllUserSessions revokes all active sessions for userID.
func (s *Store) RevokeAllUserSessions(ctx context.Context, userID string) error {
	_, err := s.writer.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`,
		formatTime(s.now()), userID)
	return err
}

// CreateToken inserts a bearer token and its folder grants atomically.
func (s *Store) CreateToken(ctx context.Context, tok Token) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin create token: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var expiresVal any
	if tok.ExpiresAt != nil {
		expiresVal = formatTime(*tok.ExpiresAt)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO tokens (id, user_id, label, token_type, actor_type, actor_name, device_name, token_hash, expires_at, revoked_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)`,
		tok.ID, tok.UserID, tok.Label, tok.TokenType, tok.ActorType, tok.ActorName, tok.DeviceName,
		tok.TokenHash, expiresVal, formatTime(tok.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: insert token: %w", err)
	}

	for _, g := range tok.Grants {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO token_folder_grants (token_id, path_prefix, mode) VALUES (?, ?, ?)`,
			tok.ID, g.PathPrefix, g.Mode); err != nil {
			return fmt.Errorf("store: insert token grant: %w", err)
		}
	}

	return tx.Commit()
}

func scanToken(row interface{ Scan(...any) error }) (*Token, error) {
	var tok Token
	var expiresAt, revokedAt sql.NullString
	var createdStr string
	if err := row.Scan(&tok.ID, &tok.UserID, &tok.Label, &tok.TokenType, &tok.ActorType,
		&tok.ActorName, &tok.DeviceName, &tok.TokenHash, &expiresAt, &revokedAt, &createdStr); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var err error
	if tok.ExpiresAt, err = parseNullTime(expiresAt); err != nil {
		return nil, err
	}
	if tok.RevokedAt, err = parseNullTime(revokedAt); err != nil {
		return nil, err
	}
	if tok.CreatedAt, err = parseTime(createdStr); err != nil {
		return nil, err
	}
	return &tok, nil
}

// GetTokenByHash looks up a bearer token by SHA-256 hash and loads its folder grants.
func (s *Store) GetTokenByHash(ctx context.Context, tokenHash string) (*Token, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, user_id, label, token_type, actor_type, actor_name, device_name, token_hash, expires_at, revoked_at, created_at
		FROM tokens WHERE token_hash = ?`, tokenHash)
	tok, err := scanToken(row)
	if err != nil {
		return nil, err
	}
	tok.Grants, err = s.GetTokenGrants(ctx, tok.ID)
	if err != nil {
		return nil, err
	}
	return tok, nil
}

// GetTokenByID looks up a bearer token by ID.
func (s *Store) GetTokenByID(ctx context.Context, tokenID string) (*Token, error) {
	row := s.reader.QueryRowContext(ctx, `
		SELECT id, user_id, label, token_type, actor_type, actor_name, device_name, token_hash, expires_at, revoked_at, created_at
		FROM tokens WHERE id = ?`, tokenID)
	tok, err := scanToken(row)
	if err != nil {
		return nil, err
	}
	tok.Grants, err = s.GetTokenGrants(ctx, tok.ID)
	if err != nil {
		return nil, err
	}
	return tok, nil
}

// GetTokenGrants returns folder grants attached to a token.
func (s *Store) GetTokenGrants(ctx context.Context, tokenID string) ([]FolderGrant, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT path_prefix, mode FROM token_folder_grants WHERE token_id = ? ORDER BY path_prefix ASC`, tokenID)
	if err != nil {
		return nil, fmt.Errorf("store: get token grants: %w", err)
	}
	defer func() { _ = rows.Close() }()

	grants := []FolderGrant{}
	for rows.Next() {
		var g FolderGrant
		if err := rows.Scan(&g.PathPrefix, &g.Mode); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

// ListTokensByUser lists all tokens owned by userID (or all tokens if userID is empty).
func (s *Store) ListTokensByUser(ctx context.Context, userID string) ([]Token, error) {
	var rows *sql.Rows
	var err error
	if userID == "" {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, user_id, label, token_type, actor_type, actor_name, device_name, token_hash, expires_at, revoked_at, created_at
			FROM tokens ORDER BY created_at DESC`)
	} else {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, user_id, label, token_type, actor_type, actor_name, device_name, token_hash, expires_at, revoked_at, created_at
			FROM tokens WHERE user_id = ? ORDER BY created_at DESC`, userID)
	}
	if err != nil {
		return nil, fmt.Errorf("store: list tokens: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []Token{}
	for rows.Next() {
		tok, err := scanToken(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *tok)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range out {
		grants, err := s.GetTokenGrants(ctx, out[i].ID)
		if err != nil {
			return nil, err
		}
		out[i].Grants = grants
	}
	return out, nil
}

// RevokeToken marks a token as revoked immediately.
func (s *Store) RevokeToken(ctx context.Context, tokenID string) error {
	res, err := s.writer.ExecContext(ctx,
		`UPDATE tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		formatTime(s.now()), tokenID)
	if err != nil {
		return fmt.Errorf("store: revoke token: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Check if token exists at all.
		var exists int
		if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM tokens WHERE id = ?`, tokenID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrNotFound
		}
	}
	return nil
}

// GetDeviceSyncFolders returns the per-device selective sync folder allowlist.
func (s *Store) GetDeviceSyncFolders(ctx context.Context, tokenID string) ([]string, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT path_prefix FROM device_sync_folders WHERE token_id = ? ORDER BY path_prefix ASC`, tokenID)
	if err != nil {
		return nil, fmt.Errorf("store: get device sync folders: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := []string{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// SetDeviceSyncFolders replaces the per-device selective sync folder allowlist atomically.
func (s *Store) SetDeviceSyncFolders(ctx context.Context, tokenID string, folders []string) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin set sync folders: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM device_sync_folders WHERE token_id = ?`, tokenID); err != nil {
		return err
	}
	for _, f := range folders {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO device_sync_folders (token_id, path_prefix) VALUES (?, ?)`, tokenID, f); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CreateConnectCode stores a hashed 10-minute single-use connect code.
func (s *Store) CreateConnectCode(ctx context.Context, cc ConnectCode) error {
	grantsRaw, err := json.Marshal(cc.Grants)
	if err != nil {
		return fmt.Errorf("store: marshal connect code grants: %w", err)
	}
	_, err = s.writer.ExecContext(ctx, `
		INSERT INTO connect_codes (id, code_hash, user_id, device_name, grants_json, expires_at, used_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, NULL, ?)`,
		cc.ID, cc.CodeHash, cc.UserID, cc.DeviceName, string(grantsRaw), formatTime(cc.ExpiresAt), formatTime(cc.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: create connect code: %w", err)
	}
	return nil
}

// ConsumeConnectCode atomically marks a connect code as used if valid and unexpired.
func (s *Store) ConsumeConnectCode(ctx context.Context, codeHash string, now time.Time) (*ConnectCode, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store: begin consume connect code: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var cc ConnectCode
	var grantsJSON, expiresStr, createdStr string
	var usedAt sql.NullString
	err = tx.QueryRowContext(ctx, `
		SELECT id, code_hash, user_id, device_name, grants_json, expires_at, used_at, created_at
		FROM connect_codes WHERE code_hash = ?`, codeHash).Scan(
		&cc.ID, &cc.CodeHash, &cc.UserID, &cc.DeviceName, &grantsJSON, &expiresStr, &usedAt, &createdStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: query connect code: %w", err)
	}
	if cc.ExpiresAt, err = parseTime(expiresStr); err != nil {
		return nil, err
	}
	if cc.CreatedAt, err = parseTime(createdStr); err != nil {
		return nil, err
	}
	if cc.UsedAt, err = parseNullTime(usedAt); err != nil {
		return nil, err
	}
	if cc.UsedAt != nil {
		return nil, ErrAlreadyUsed
	}
	if !now.Before(cc.ExpiresAt) {
		return nil, ErrNotFound
	}
	if err := json.Unmarshal([]byte(grantsJSON), &cc.Grants); err != nil {
		return nil, fmt.Errorf("store: decode connect code grants: %w", err)
	}

	res, err := tx.ExecContext(ctx,
		`UPDATE connect_codes SET used_at = ? WHERE id = ? AND used_at IS NULL`,
		formatTime(now), cc.ID)
	if err != nil {
		return nil, fmt.Errorf("store: mark connect code used: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrAlreadyUsed
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store: commit consume connect code: %w", err)
	}
	return &cc, nil
}

// AppendAudit inserts an entry into the append-only audit_log table.
func (s *Store) AppendAudit(ctx context.Context, entry AuditEntry) error {
	if entry.DetailsJSON == "" {
		entry.DetailsJSON = "{}"
	}
	if entry.CreatedAt.IsZero() {
		entry.CreatedAt = s.now().UTC()
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO audit_log (event_type, actor_user_id, actor_type, actor_name, target_type, target_id, ip_address, details_json, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		entry.EventType, entry.ActorUserID, entry.ActorType, entry.ActorName,
		entry.TargetType, entry.TargetID, entry.IPAddress, entry.DetailsJSON, formatTime(entry.CreatedAt))
	if err != nil {
		return fmt.Errorf("store: append audit: %w", err)
	}
	return nil
}

// ListAudit returns paginated audit entries in reverse chronological order (newest first).
// cursor is the exclusive upper bound on audit_log.id (0 means start from latest).
func (s *Store) ListAudit(ctx context.Context, cursor int64, limit int) ([]AuditEntry, int64, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}

	var rows *sql.Rows
	var err error
	if cursor > 0 {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, event_type, actor_user_id, actor_type, actor_name, target_type, target_id, ip_address, details_json, created_at
			FROM audit_log WHERE id < ? ORDER BY id DESC LIMIT ?`, cursor, limit+1)
	} else {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, event_type, actor_user_id, actor_type, actor_name, target_type, target_id, ip_address, details_json, created_at
			FROM audit_log ORDER BY id DESC LIMIT ?`, limit+1)
	}
	if err != nil {
		return nil, 0, fmt.Errorf("store: list audit: %w", err)
	}
	defer func() { _ = rows.Close() }()

	entries := []AuditEntry{}
	for rows.Next() {
		var e AuditEntry
		var createdStr string
		if err := rows.Scan(&e.ID, &e.EventType, &e.ActorUserID, &e.ActorType, &e.ActorName,
			&e.TargetType, &e.TargetID, &e.IPAddress, &e.DetailsJSON, &createdStr); err != nil {
			return nil, 0, err
		}
		if e.CreatedAt, err = parseTime(createdStr); err != nil {
			return nil, 0, err
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	var nextCursor int64
	if len(entries) > limit {
		entries = entries[:limit]
		nextCursor = entries[len(entries)-1].ID
	}
	return entries, nextCursor, nil
}
