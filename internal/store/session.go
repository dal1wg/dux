package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Session stores only the SHA-256 digest of the opaque session token.
type Session struct {
	TokenHash     string
	AccountID     string
	RoleID        string
	AuthVersion   int64
	CreatedAt     time.Time
	LastSeenAt    time.Time
	IdleExpiresAt time.Time
	ExpiresAt     time.Time
	RevokedAt     *time.Time
}

// SessionAuth is the joined view used to authenticate a request.
type SessionAuth struct {
	Session Session
	Account Account
	Role    RoleBinding
}

// CreateSession inserts a new session row.
func CreateSession(ctx context.Context, q DBTX, driver Driver, s *Session) error {
	s.CreatedAt = normalizeMicro(s.CreatedAt)
	s.LastSeenAt = normalizeMicro(s.LastSeenAt)
	s.IdleExpiresAt = normalizeMicro(s.IdleExpiresAt)
	s.ExpiresAt = normalizeMicro(s.ExpiresAt)
	query := Rebind(driver, `INSERT INTO session (token_hash, account_id, role_id, auth_version, created_at, last_seen_at, idle_expires_at, expires_at, revoked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL)`)
	if _, err := q.ExecContext(ctx, query, s.TokenHash, s.AccountID, s.RoleID, s.AuthVersion, s.CreatedAt, s.LastSeenAt, s.IdleExpiresAt, s.ExpiresAt); err != nil {
		return fmt.Errorf("store: create session: %w", err)
	}
	return nil
}

// GetSessionAuth loads a session and its account and role binding.
func GetSessionAuth(ctx context.Context, q DBTX, driver Driver, tokenHash string) (*SessionAuth, error) {
	query := Rebind(driver, `SELECT s.token_hash, s.account_id, s.role_id, s.auth_version, s.created_at, s.last_seen_at, s.idle_expires_at, s.expires_at, s.revoked_at,
		a.id, a.username, a.username_norm, a.password_hash, a.disabled, a.must_change_password, a.created_at, a.updated_at,
		r.id, r.account_id, r.name, r.auth_version, r.created_at, r.updated_at
		FROM session s
		JOIN account a ON a.id = s.account_id
		JOIN role r ON r.id = s.role_id
		WHERE s.token_hash = ?`)
	var (
		sa            SessionAuth
		revokedAt     sql.NullTime
		accountDis    int
		mustChange    int
	)
	err := q.QueryRowContext(ctx, query, tokenHash).Scan(
		&sa.Session.TokenHash, &sa.Session.AccountID, &sa.Session.RoleID, &sa.Session.AuthVersion,
		&sa.Session.CreatedAt, &sa.Session.LastSeenAt, &sa.Session.IdleExpiresAt, &sa.Session.ExpiresAt, &revokedAt,
		&sa.Account.ID, &sa.Account.Username, &sa.Account.UsernameNorm, &sa.Account.PasswordHash,
		&accountDis, &mustChange, &sa.Account.CreatedAt, &sa.Account.UpdatedAt,
		&sa.Role.ID, &sa.Role.AccountID, &sa.Role.Name, &sa.Role.AuthVersion, &sa.Role.CreatedAt, &sa.Role.UpdatedAt,
	)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get session: %w", err)
	}
	if revokedAt.Valid {
		t := revokedAt.Time.UTC()
		sa.Session.RevokedAt = &t
	}
	sa.Account.Disabled = accountDis != 0
	sa.Account.MustChangePassword = mustChange != 0
	sa.Session.CreatedAt = sa.Session.CreatedAt.UTC()
	sa.Session.LastSeenAt = sa.Session.LastSeenAt.UTC()
	sa.Session.IdleExpiresAt = sa.Session.IdleExpiresAt.UTC()
	sa.Session.ExpiresAt = sa.Session.ExpiresAt.UTC()
	sa.Account.CreatedAt = sa.Account.CreatedAt.UTC()
	sa.Account.UpdatedAt = sa.Account.UpdatedAt.UTC()
	sa.Role.CreatedAt = sa.Role.CreatedAt.UTC()
	sa.Role.UpdatedAt = sa.Role.UpdatedAt.UTC()
	return &sa, nil
}

// TouchSession updates last-seen and idle expiry for an active session.
func TouchSession(ctx context.Context, q DBTX, driver Driver, tokenHash string, now, idleExpiresAt time.Time) error {
	query := Rebind(driver, `UPDATE session SET last_seen_at = ?, idle_expires_at = ? WHERE token_hash = ? AND revoked_at IS NULL`)
	res, err := q.ExecContext(ctx, query, normalizeMicro(now), normalizeMicro(idleExpiresAt), tokenHash)
	if err != nil {
		return fmt.Errorf("store: touch session: %w", err)
	}
	return exactlyOneRow(res, ErrNotFound)
}

// RevokeSession marks a session revoked. Revoking an already-revoked session is
// idempotent.
func RevokeSession(ctx context.Context, q DBTX, driver Driver, tokenHash string, now time.Time) error {
	query := Rebind(driver, `UPDATE session SET revoked_at = ? WHERE token_hash = ? AND revoked_at IS NULL`)
	if _, err := q.ExecContext(ctx, query, normalizeMicro(now), tokenHash); err != nil {
		return fmt.Errorf("store: revoke session: %w", err)
	}
	return nil
}

// RevokeSessionsByAccount revokes all active sessions for an account.
func RevokeSessionsByAccount(ctx context.Context, q DBTX, driver Driver, accountID string, now time.Time) error {
	query := Rebind(driver, `UPDATE session SET revoked_at = ? WHERE account_id = ? AND revoked_at IS NULL`)
	if _, err := q.ExecContext(ctx, query, normalizeMicro(now), accountID); err != nil {
		return fmt.Errorf("store: revoke account sessions: %w", err)
	}
	return nil
}
