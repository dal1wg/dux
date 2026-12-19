package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// RoleBinding assigns one of the three built-in roles to an account and
// carries the authorization version that sessions must match.
type RoleBinding struct {
	ID          string
	AccountID   string
	Name        string
	AuthVersion int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// GrantScope is a scoped action grant for an account.
type GrantScope struct {
	ID        string
	AccountID string
	Action    string
	ProjectID string
	IDCID     string
	TargetID  string
	ExpiresAt *time.Time
	CreatedAt time.Time
}

// RoleView joins a role binding with account identity and grants.
type RoleView struct {
	RoleBinding
	Username        string
	AccountDisabled bool
	Grants          []GrantScope
}

// CreateRoleBinding inserts a role assignment for an account.
func CreateRoleBinding(ctx context.Context, q DBTX, driver Driver, rb *RoleBinding) error {
	if rb.ID == "" {
		rb.ID = uuid.NewString()
	}
	if rb.AuthVersion == 0 {
		rb.AuthVersion = 1
	}
	now := time.Now().UTC()
	if rb.CreatedAt.IsZero() {
		rb.CreatedAt = now
	}
	if rb.UpdatedAt.IsZero() {
		rb.UpdatedAt = rb.CreatedAt
	}
	rb.CreatedAt = normalizeMicro(rb.CreatedAt)
	rb.UpdatedAt = normalizeMicro(rb.UpdatedAt)
	query := Rebind(driver, `INSERT INTO role (id, account_id, name, auth_version, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, rb.ID, rb.AccountID, rb.Name, rb.AuthVersion, rb.CreatedAt, rb.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: account already has a role binding", ErrConflict)
		}
		return fmt.Errorf("store: create role binding: %w", err)
	}
	return nil
}

const roleColumns = `id, account_id, name, auth_version, created_at, updated_at`

func scanRole(row rowScanner) (*RoleBinding, error) {
	var rb RoleBinding
	if err := row.Scan(&rb.ID, &rb.AccountID, &rb.Name, &rb.AuthVersion, &rb.CreatedAt, &rb.UpdatedAt); err != nil {
		return nil, err
	}
	rb.CreatedAt = rb.CreatedAt.UTC()
	rb.UpdatedAt = rb.UpdatedAt.UTC()
	return &rb, nil
}

// GetRoleBinding loads a role binding by ID.
func GetRoleBinding(ctx context.Context, q DBTX, driver Driver, id string) (*RoleBinding, error) {
	query := Rebind(driver, `SELECT `+roleColumns+` FROM role WHERE id = ?`)
	rb, err := scanRole(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get role binding: %w", err)
	}
	return rb, nil
}

// GetRoleBindingByAccountID loads the role binding for an account.
func GetRoleBindingByAccountID(ctx context.Context, q DBTX, driver Driver, accountID string) (*RoleBinding, error) {
	query := Rebind(driver, `SELECT `+roleColumns+` FROM role WHERE account_id = ?`)
	rb, err := scanRole(q.QueryRowContext(ctx, query, accountID))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get role binding by account: %w", err)
	}
	return rb, nil
}

// BumpRoleAuthVersion increments the role binding authorization version
// inside a transaction and returns the new version. Existing sessions bound to
// the previous auth_version become invalid.
func BumpRoleAuthVersion(ctx context.Context, q DBTX, driver Driver, id string, now time.Time) (int64, error) {
	now = normalizeMicro(now)
	update := Rebind(driver, `UPDATE role SET auth_version = auth_version + 1, updated_at = ? WHERE id = ?`)
	res, err := q.ExecContext(ctx, update, now, id)
	if err != nil {
		return 0, fmt.Errorf("store: bump role auth version: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, ErrNotFound
	}
	var v int64
	sel := Rebind(driver, `SELECT auth_version FROM role WHERE id = ?`)
	if err := q.QueryRowContext(ctx, sel, id).Scan(&v); err != nil {
		return 0, fmt.Errorf("store: read role auth version: %w", err)
	}
	return v, nil
}

// UpdateRoleBindingVersioned updates the role name and increments auth_version
// only when expectedVersion matches. Zero rows updated yields ErrConflict.
func UpdateRoleBindingVersioned(ctx context.Context, q DBTX, driver Driver, id, name string, expectedVersion int64, now time.Time) (*RoleBinding, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE role SET name = ?, auth_version = auth_version + 1, updated_at = ? WHERE id = ? AND auth_version = ?`)
	res, err := q.ExecContext(ctx, query, name, now, id, expectedVersion)
	if err != nil {
		return nil, fmt.Errorf("store: update role binding: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return nil, err
	}
	if n != 1 {
		return nil, fmt.Errorf("%w: role binding was modified or does not exist", ErrConflict)
	}
	return GetRoleBinding(ctx, q, driver, id)
}

// ListRoleBindings returns all role bindings with account usernames and grants,
// ordered by normalized username then id.
func ListRoleBindings(ctx context.Context, q DBTX, driver Driver) ([]RoleView, error) {
	query := Rebind(driver, `SELECT r.id, r.account_id, r.name, r.auth_version, r.created_at, r.updated_at,
		a.username, a.disabled
		FROM role r JOIN account a ON a.id = r.account_id
		ORDER BY a.username_norm ASC, r.id ASC`)
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store: list roles: %w", err)
	}
	defer rows.Close()
	var out []RoleView
	for rows.Next() {
		var (
			rv       RoleView
			disabled int
		)
		if err := rows.Scan(&rv.ID, &rv.AccountID, &rv.Name, &rv.AuthVersion, &rv.CreatedAt, &rv.UpdatedAt, &rv.Username, &disabled); err != nil {
			return nil, fmt.Errorf("store: scan role: %w", err)
		}
		rv.CreatedAt = rv.CreatedAt.UTC()
		rv.UpdatedAt = rv.UpdatedAt.UTC()
		rv.AccountDisabled = disabled != 0
		rv.Grants = []GrantScope{}
		out = append(out, rv)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate roles: %w", err)
	}
	if len(out) == 0 {
		return out, nil
	}
	grants, err := listAllGrants(ctx, q, driver)
	if err != nil {
		return nil, err
	}
	byAccount := map[string][]GrantScope{}
	for _, g := range grants {
		byAccount[g.AccountID] = append(byAccount[g.AccountID], g)
	}
	for i := range out {
		if gs, ok := byAccount[out[i].AccountID]; ok {
			out[i].Grants = gs
		}
	}
	return out, nil
}

const grantColumns = `id, account_id, action, project_id, idc_id, target_id, expires_at, created_at`

func scanGrants(rows *sql.Rows) ([]GrantScope, error) {
	defer rows.Close()
	var out []GrantScope
	for rows.Next() {
		var (
			g         GrantScope
			expiresAt sql.NullTime
		)
		if err := rows.Scan(&g.ID, &g.AccountID, &g.Action, &g.ProjectID, &g.IDCID, &g.TargetID, &expiresAt, &g.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan grant: %w", err)
		}
		if expiresAt.Valid {
			t := expiresAt.Time.UTC()
			g.ExpiresAt = &t
		}
		g.CreatedAt = g.CreatedAt.UTC()
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate grants: %w", err)
	}
	return out, nil
}

// ListGrantsByAccount returns grants for one account in stable order.
func ListGrantsByAccount(ctx context.Context, q DBTX, driver Driver, accountID string) ([]GrantScope, error) {
	query := Rebind(driver, `SELECT `+grantColumns+` FROM grant_scope WHERE account_id = ? ORDER BY created_at ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, accountID)
	if err != nil {
		return nil, fmt.Errorf("store: list grants: %w", err)
	}
	return scanGrants(rows)
}

func listAllGrants(ctx context.Context, q DBTX, driver Driver) ([]GrantScope, error) {
	query := Rebind(driver, `SELECT `+grantColumns+` FROM grant_scope ORDER BY created_at ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store: list all grants: %w", err)
	}
	return scanGrants(rows)
}

// ReplaceGrants replaces all grants for an account. It must run inside the
// caller's transaction together with any audit write.
func ReplaceGrants(ctx context.Context, q DBTX, driver Driver, accountID string, grants []GrantScope, now time.Time) error {
	del := Rebind(driver, `DELETE FROM grant_scope WHERE account_id = ?`)
	if _, err := q.ExecContext(ctx, del, accountID); err != nil {
		return fmt.Errorf("store: clear grants: %w", err)
	}
	now = normalizeMicro(now)
	insert := Rebind(driver, `INSERT INTO grant_scope (id, account_id, action, project_id, idc_id, target_id, expires_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	for _, g := range grants {
		if g.ID == "" {
			g.ID = uuid.NewString()
		}
		if g.CreatedAt.IsZero() {
			g.CreatedAt = now
		}
		var expires any
		if g.ExpiresAt != nil {
			t := normalizeMicro(*g.ExpiresAt)
			expires = t
		}
		if _, err := q.ExecContext(ctx, insert, g.ID, accountID, g.Action, g.ProjectID, g.IDCID, g.TargetID, expires, normalizeMicro(g.CreatedAt)); err != nil {
			return fmt.Errorf("store: insert grant: %w", err)
		}
	}
	return nil
}
