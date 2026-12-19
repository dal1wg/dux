package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Account is a local platform identity. Only the Argon2id hash is stored.
type Account struct {
	ID                 string
	Username           string
	UsernameNorm       string
	PasswordHash       string
	Disabled           bool
	MustChangePassword bool
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// NormalizeUsername applies the case-folding used by the unique login key.
func NormalizeUsername(username string) string {
	return strings.ToLower(strings.TrimSpace(username))
}

func normalizeMicro(t time.Time) time.Time {
	return t.UTC().Truncate(time.Microsecond)
}

// CreateAccount inserts an account. An empty ID is generated; duplicate
// normalized usernames return ErrConflict.
func CreateAccount(ctx context.Context, q DBTX, driver Driver, a *Account) error {
	if a.ID == "" {
		a.ID = uuid.NewString()
	}
	a.Username = strings.TrimSpace(a.Username)
	if a.UsernameNorm == "" {
		a.UsernameNorm = NormalizeUsername(a.Username)
	}
	now := time.Now().UTC()
	if a.CreatedAt.IsZero() {
		a.CreatedAt = now
	}
	if a.UpdatedAt.IsZero() {
		a.UpdatedAt = a.CreatedAt
	}
	a.CreatedAt = normalizeMicro(a.CreatedAt)
	a.UpdatedAt = normalizeMicro(a.UpdatedAt)
	disabled := 0
	if a.Disabled {
		disabled = 1
	}
	mustChange := 0
	if a.MustChangePassword {
		mustChange = 1
	}
	query := Rebind(driver, `INSERT INTO account (id, username, username_norm, password_hash, disabled, must_change_password, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	_, err := q.ExecContext(ctx, query, a.ID, a.Username, a.UsernameNorm, a.PasswordHash, disabled, mustChange, a.CreatedAt, a.UpdatedAt)
	if err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: account username already exists", ErrConflict)
		}
		return fmt.Errorf("store: create account: %w", err)
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

const accountColumns = `id, username, username_norm, password_hash, disabled, must_change_password, created_at, updated_at`

func scanAccount(row rowScanner) (*Account, error) {
	var (
		a        Account
		disabled int
		mustChg  int
	)
	if err := row.Scan(&a.ID, &a.Username, &a.UsernameNorm, &a.PasswordHash, &disabled, &mustChg, &a.CreatedAt, &a.UpdatedAt); err != nil {
		return nil, err
	}
	a.Disabled = disabled != 0
	a.MustChangePassword = mustChg != 0
	a.CreatedAt = a.CreatedAt.UTC()
	a.UpdatedAt = a.UpdatedAt.UTC()
	return &a, nil
}

// GetAccountByUsername loads an account by normalized login name.
func GetAccountByUsername(ctx context.Context, q DBTX, driver Driver, usernameNorm string) (*Account, error) {
	query := Rebind(driver, `SELECT `+accountColumns+` FROM account WHERE username_norm = ?`)
	a, err := scanAccount(q.QueryRowContext(ctx, query, usernameNorm))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get account by username: %w", err)
	}
	return a, nil
}

// GetAccountByID loads an account by ID.
func GetAccountByID(ctx context.Context, q DBTX, driver Driver, id string) (*Account, error) {
	query := Rebind(driver, `SELECT `+accountColumns+` FROM account WHERE id = ?`)
	a, err := scanAccount(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get account by id: %w", err)
	}
	return a, nil
}

// GetAccountByIDForUpdate loads and row-locks an account inside a transaction.
func GetAccountByIDForUpdate(ctx context.Context, q DBTX, driver Driver, id string) (*Account, error) {
	query := Rebind(driver, `SELECT `+accountColumns+` FROM account WHERE id = ? FOR UPDATE`)
	a, err := scanAccount(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: lock account: %w", err)
	}
	return a, nil
}

// SetAccountDisabled toggles the disabled flag.
func SetAccountDisabled(ctx context.Context, q DBTX, driver Driver, id string, disabled bool, now time.Time) error {
	flag := 0
	if disabled {
		flag = 1
	}
	query := Rebind(driver, `UPDATE account SET disabled = ?, updated_at = ? WHERE id = ?`)
	res, err := q.ExecContext(ctx, query, flag, normalizeMicro(now), id)
	if err != nil {
		return fmt.Errorf("store: update account disabled: %w", err)
	}
	return exactlyOneRow(res, ErrNotFound)
}

// UpdateAccountPassword replaces the password hash and rotation flag.
func UpdateAccountPassword(ctx context.Context, q DBTX, driver Driver, id, hash string, mustChange bool, now time.Time) error {
	flag := 0
	if mustChange {
		flag = 1
	}
	query := Rebind(driver, `UPDATE account SET password_hash = ?, must_change_password = ?, updated_at = ? WHERE id = ?`)
	res, err := q.ExecContext(ctx, query, hash, flag, normalizeMicro(now), id)
	if err != nil {
		return fmt.Errorf("store: update account password: %w", err)
	}
	return exactlyOneRow(res, ErrNotFound)
}

func exactlyOneRow(res sql.Result, notFound error) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return notFound
	}
	return nil
}

// CountAccounts returns the number of accounts (used to keep bootstrap
// one-time).
func CountAccounts(ctx context.Context, q DBTX, driver Driver) (int, error) {
	query := Rebind(driver, `SELECT COUNT(*) FROM account`)
	var n int
	if err := q.QueryRowContext(ctx, query).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count accounts: %w", err)
	}
	return n, nil
}
