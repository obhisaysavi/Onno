package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// CreateLoginLink persists a single-use short-lived login link.
func (s *Store) CreateLoginLink(ctx context.Context, link LoginLink) error {
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO login_links (id, code_hash, user_id, token_id, purpose, label, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		link.ID, link.CodeHash, link.UserID, link.TokenID, link.Purpose, link.Label,
		formatTime(link.ExpiresAt), formatTime(link.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: create login link: %w", err)
	}
	return nil
}

// ConsumeLoginLink atomically validates and marks a login link as used.
func (s *Store) ConsumeLoginLink(ctx context.Context, codeHash string, now time.Time) (LoginLink, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return LoginLink{}, fmt.Errorf("store: begin consume login link: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var link LoginLink
	var expStr, createdStr string
	var usedStr sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT id, code_hash, user_id, token_id, purpose, label, expires_at, used_at, created_at
		 FROM login_links WHERE code_hash = ?`,
		codeHash,
	).Scan(&link.ID, &link.CodeHash, &link.UserID, &link.TokenID, &link.Purpose, &link.Label, &expStr, &usedStr, &createdStr)
	if errors.Is(err, sql.ErrNoRows) {
		return LoginLink{}, ErrNotFound
	}
	if err != nil {
		return LoginLink{}, fmt.Errorf("store: select login link: %w", err)
	}
	if link.ExpiresAt, err = parseTime(expStr); err != nil {
		return LoginLink{}, err
	}
	if link.CreatedAt, err = parseTime(createdStr); err != nil {
		return LoginLink{}, err
	}
	if link.UsedAt, err = parseNullTime(usedStr); err != nil {
		return LoginLink{}, err
	}

	if link.UsedAt != nil || !now.Before(link.ExpiresAt) {
		return LoginLink{}, ErrAlreadyUsed
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE login_links SET used_at = ? WHERE id = ? AND used_at IS NULL`,
		formatTime(now), link.ID,
	)
	if err != nil {
		return LoginLink{}, fmt.Errorf("store: mark login link used: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return LoginLink{}, ErrAlreadyUsed
	}
	if err := tx.Commit(); err != nil {
		return LoginLink{}, fmt.Errorf("store: commit consume login link: %w", err)
	}
	nowUTC := now.UTC()
	link.UsedAt = &nowUTC
	return link, nil
}

// CreateSessionWithLabel inserts a new web session with an optional human-readable label.
func (s *Store) CreateSessionWithLabel(ctx context.Context, sess Session) error {
	lastSeen := formatTime(sess.CreatedAt)
	if sess.LastSeenAt != nil {
		lastSeen = formatTime(*sess.LastSeenAt)
	}
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO sessions (id, user_id, token_id, token_hash, csrf_token, label, last_seen_at, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sess.ID, sess.UserID, sess.TokenID, sess.TokenHash, sess.CSRFToken, sess.Label, lastSeen,
		formatTime(sess.ExpiresAt), formatTime(sess.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: create session: %w", err)
	}
	return nil
}

// ListSessionsByUser returns active and recent web sessions for userID.
func (s *Store) ListSessionsByUser(ctx context.Context, userID string) ([]Session, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT id, user_id, token_id, label, last_seen_at, expires_at, revoked_at, created_at
		 FROM sessions WHERE user_id = ? ORDER BY created_at DESC`,
		userID,
	)
	if err != nil {
		return nil, fmt.Errorf("store: list sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]Session, 0)
	for rows.Next() {
		var sess Session
		var lastSeenStr, expStr, createdStr string
		var revokedStr sql.NullString
		if err := rows.Scan(&sess.ID, &sess.UserID, &sess.TokenID, &sess.Label, &lastSeenStr, &expStr, &revokedStr, &createdStr); err != nil {
			return nil, fmt.Errorf("store: scan session: %w", err)
		}
		var err error
		if sess.ExpiresAt, err = parseTime(expStr); err != nil {
			return nil, err
		}
		if sess.CreatedAt, err = parseTime(createdStr); err != nil {
			return nil, err
		}
		if sess.RevokedAt, err = parseNullTime(revokedStr); err != nil {
			return nil, err
		}
		if lastSeenStr != "" {
			if t, tErr := parseTime(lastSeenStr); tErr == nil {
				sess.LastSeenAt = &t
			}
		}
		out = append(out, sess)
	}
	return out, rows.Err()
}

// RevokeSessionByID revokes a single web session belonging to userID.
func (s *Store) RevokeSessionByID(ctx context.Context, userID, sessionID string, now time.Time) error {
	res, err := s.writer.ExecContext(ctx,
		`UPDATE sessions SET revoked_at = ? WHERE id = ? AND user_id = ? AND revoked_at IS NULL`,
		formatTime(now), sessionID, userID,
	)
	if err != nil {
		return fmt.Errorf("store: revoke session by id: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateJoinInvite inserts a new 24h single-use join invite.
func (s *Store) CreateJoinInvite(ctx context.Context, inv JoinInvite) error {
	grantsRaw, err := json.Marshal(inv.Grants)
	if err != nil {
		return fmt.Errorf("store: marshal join invite grants: %w", err)
	}
	_, err = s.writer.ExecContext(ctx,
		`INSERT INTO join_invites (id, code_hash, name, grants_json, status, expires_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		inv.ID, inv.CodeHash, inv.Name, string(grantsRaw), JoinStatusPendingClaim,
		formatTime(inv.ExpiresAt), formatTime(inv.CreatedAt),
	)
	if err != nil {
		return fmt.Errorf("store: create join invite: %w", err)
	}
	return nil
}

func scanJoinInvite(row interface{ Scan(dest ...any) error }) (JoinInvite, error) {
	var inv JoinInvite
	var grantsJSON, expStr, createdStr string
	var claimedStr, decidedStr sql.NullString
	err := row.Scan(
		&inv.ID, &inv.CodeHash, &inv.Name, &grantsJSON, &inv.Status,
		&inv.DeviceName, &inv.DeviceOS, &inv.ClaimSecretHash, &inv.IssuedTokenID,
		&expStr, &claimedStr, &decidedStr, &createdStr,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return JoinInvite{}, ErrNotFound
	}
	if err != nil {
		return JoinInvite{}, err
	}
	_ = json.Unmarshal([]byte(grantsJSON), &inv.Grants)
	if inv.ExpiresAt, err = parseTime(expStr); err != nil {
		return JoinInvite{}, err
	}
	if inv.CreatedAt, err = parseTime(createdStr); err != nil {
		return JoinInvite{}, err
	}
	if inv.ClaimedAt, err = parseNullTime(claimedStr); err != nil {
		return JoinInvite{}, err
	}
	if inv.DecidedAt, err = parseNullTime(decidedStr); err != nil {
		return JoinInvite{}, err
	}
	return inv, nil
}

// ListJoinInvites returns all join invites ordered newest first.
func (s *Store) ListJoinInvites(ctx context.Context) ([]JoinInvite, error) {
	rows, err := s.reader.QueryContext(ctx,
		`SELECT id, code_hash, name, grants_json, status, device_name, device_os,
		        claim_secret_hash, issued_token_id, expires_at, claimed_at, decided_at, created_at
		 FROM join_invites ORDER BY created_at DESC`,
	)
	if err != nil {
		return nil, fmt.Errorf("store: list join invites: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make([]JoinInvite, 0)
	for rows.Next() {
		inv, err := scanJoinInvite(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan join invite: %w", err)
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// GetJoinInviteByCodeHash fetches a join invite by SHA-256 hash of its single-use code.
func (s *Store) GetJoinInviteByCodeHash(ctx context.Context, codeHash string) (JoinInvite, error) {
	row := s.reader.QueryRowContext(ctx,
		`SELECT id, code_hash, name, grants_json, status, device_name, device_os,
		        claim_secret_hash, issued_token_id, expires_at, claimed_at, decided_at, created_at
		 FROM join_invites WHERE code_hash = ?`,
		codeHash,
	)
	return scanJoinInvite(row)
}

// GetJoinInviteByClaimSecretHash fetches a join invite by SHA-256 hash of its claim poll secret.
func (s *Store) GetJoinInviteByClaimSecretHash(ctx context.Context, secretHash string) (JoinInvite, error) {
	row := s.reader.QueryRowContext(ctx,
		`SELECT id, code_hash, name, grants_json, status, device_name, device_os,
		        claim_secret_hash, issued_token_id, expires_at, claimed_at, decided_at, created_at
		 FROM join_invites WHERE claim_secret_hash = ?`,
		secretHash,
	)
	return scanJoinInvite(row)
}

// GetJoinInviteByID fetches a join invite by ID.
func (s *Store) GetJoinInviteByID(ctx context.Context, id string) (JoinInvite, error) {
	row := s.reader.QueryRowContext(ctx,
		`SELECT id, code_hash, name, grants_json, status, device_name, device_os,
		        claim_secret_hash, issued_token_id, expires_at, claimed_at, decided_at, created_at
		 FROM join_invites WHERE id = ?`,
		id,
	)
	return scanJoinInvite(row)
}

// ClaimJoinInvite atomically transitions a pending_claim invite to pending_approval.
func (s *Store) ClaimJoinInvite(ctx context.Context, codeHash, deviceName, deviceOS, claimSecretHash string, now time.Time) (JoinInvite, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return JoinInvite{}, fmt.Errorf("store: begin claim join invite: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx,
		`SELECT id, code_hash, name, grants_json, status, device_name, device_os,
		        claim_secret_hash, issued_token_id, expires_at, claimed_at, decided_at, created_at
		 FROM join_invites WHERE code_hash = ?`,
		codeHash,
	)
	inv, err := scanJoinInvite(row)
	if err != nil {
		return JoinInvite{}, err
	}
	if inv.Status != JoinStatusPendingClaim || !now.Before(inv.ExpiresAt) {
		return JoinInvite{}, ErrAlreadyUsed
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE join_invites
		 SET status = ?, device_name = ?, device_os = ?, claim_secret_hash = ?, claimed_at = ?
		 WHERE id = ? AND status = ?`,
		JoinStatusPendingApproval, deviceName, deviceOS, claimSecretHash, formatTime(now),
		inv.ID, JoinStatusPendingClaim,
	)
	if err != nil {
		return JoinInvite{}, fmt.Errorf("store: update claim join invite: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return JoinInvite{}, ErrAlreadyUsed
	}
	if err := tx.Commit(); err != nil {
		return JoinInvite{}, fmt.Errorf("store: commit claim join invite: %w", err)
	}
	nowUTC := now.UTC()
	inv.Status = JoinStatusPendingApproval
	inv.DeviceName = deviceName
	inv.DeviceOS = deviceOS
	inv.ClaimSecretHash = claimSecretHash
	inv.ClaimedAt = &nowUTC
	return inv, nil
}

// DecideJoinInvite atomically approves or rejects a pending_approval join invite.
func (s *Store) DecideJoinInvite(ctx context.Context, id, newStatus, issuedTokenID string, now time.Time) (JoinInvite, error) {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return JoinInvite{}, fmt.Errorf("store: begin decide join invite: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	row := tx.QueryRowContext(ctx,
		`SELECT id, code_hash, name, grants_json, status, device_name, device_os,
		        claim_secret_hash, issued_token_id, expires_at, claimed_at, decided_at, created_at
		 FROM join_invites WHERE id = ?`,
		id,
	)
	inv, err := scanJoinInvite(row)
	if err != nil {
		return JoinInvite{}, err
	}
	canDecide := inv.Status == JoinStatusPendingApproval ||
		(newStatus == JoinStatusRejected && inv.Status == JoinStatusPendingClaim)
	if !canDecide {
		return JoinInvite{}, ErrAlreadyUsed
	}
	res, err := tx.ExecContext(ctx,
		`UPDATE join_invites SET status = ?, issued_token_id = ?, decided_at = ?
		 WHERE id = ? AND status = ?`,
		newStatus, issuedTokenID, formatTime(now), id, inv.Status,
	)
	if err != nil {
		return JoinInvite{}, fmt.Errorf("store: update decide join invite: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return JoinInvite{}, ErrAlreadyUsed
	}
	if err := tx.Commit(); err != nil {
		return JoinInvite{}, fmt.Errorf("store: commit decide join invite: %w", err)
	}
	nowUTC := now.UTC()
	inv.Status = newStatus
	inv.IssuedTokenID = issuedTokenID
	inv.DecidedAt = &nowUTC
	return inv, nil
}

// SetTokenGrants atomically replaces the folder grants for a token.
func (s *Store) SetTokenGrants(ctx context.Context, tokenID string, grants []FolderGrant) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: begin set token grants: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT 1 FROM tokens WHERE id = ?`, tokenID).Scan(&exists); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return fmt.Errorf("store: check token exists: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM token_folder_grants WHERE token_id = ?`, tokenID); err != nil {
		return fmt.Errorf("store: delete old token grants: %w", err)
	}
	for _, g := range grants {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO token_folder_grants (token_id, path_prefix, mode) VALUES (?, ?, ?)`,
			tokenID, g.PathPrefix, g.Mode,
		); err != nil {
			return fmt.Errorf("store: insert token grant: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: commit set token grants: %w", err)
	}
	return nil
}

// CountLiveEntries returns the count of non-deleted files (excluding directories) in the drive.
func (s *Store) CountLiveFiles(ctx context.Context) (int, error) {
	var n int
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM entries WHERE deleted_at IS NULL AND is_dir = 0`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count live files: %w", err)
	}
	return n, nil
}
