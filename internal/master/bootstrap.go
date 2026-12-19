package master

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"dux/internal/config"
	"dux/internal/domain/access"
	"dux/internal/store"
)

// ErrAlreadyBootstrapped is returned when an administrator already exists.
var ErrAlreadyBootstrapped = errors.New("master: platform already has an administrator")

// AccountSeed describes an account to provision together with its role and
// initial grants.
type AccountSeed struct {
	Username           string
	Password           string
	Role               string
	Grants             []store.GrantScope
	MustChangePassword bool
	Hasher             access.PasswordHasher
}

// ProvisionAccount creates an account, its role binding and grants on q. Use a
// transaction for atomic provisioning.
func ProvisionAccount(ctx context.Context, q store.DBTX, driver store.Driver, seed AccountSeed) (*store.Account, *store.RoleBinding, error) {
	username := strings.TrimSpace(seed.Username)
	if username == "" || seed.Password == "" {
		return nil, nil, fmt.Errorf("master: username and password are required")
	}
	if !access.IsKnownRole(seed.Role) {
		return nil, nil, fmt.Errorf("master: unknown role %q", seed.Role)
	}
	hasher := seed.Hasher
	encoded, err := hasher.Hash(seed.Password)
	if err != nil {
		return nil, nil, err
	}
	now := time.Now().UTC()
	account := &store.Account{
		Username:           username,
		PasswordHash:       encoded,
		MustChangePassword: seed.MustChangePassword,
		CreatedAt:          now,
		UpdatedAt:          now,
	}
	if err := store.CreateAccount(ctx, q, driver, account); err != nil {
		return nil, nil, err
	}
	role := &store.RoleBinding{
		AccountID:   account.ID,
		Name:        seed.Role,
		AuthVersion: 1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := store.CreateRoleBinding(ctx, q, driver, role); err != nil {
		return nil, nil, err
	}
	if len(seed.Grants) > 0 {
		if err := store.ReplaceGrants(ctx, q, driver, account.ID, seed.Grants, now); err != nil {
			return nil, nil, err
		}
	}
	return account, role, nil
}

// BootstrapAdmin creates the one-time initial administrator from a restricted
// file containing {"username":"...","password":"..."}. It fails if any account
// already exists.
func BootstrapAdminFromFile(ctx context.Context, cfg config.Config, filePath string) error {
	raw, err := config.ReadSecretFile(filePath)
	if err != nil {
		return err
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := config.DecodeStrict([]byte(raw), &req); err != nil {
		return fmt.Errorf("parse bootstrap admin file: %w", err)
	}
	return BootstrapAdmin(ctx, cfg, strings.TrimSpace(req.Username), req.Password)
}

// BootstrapAdmin creates the initial admin account with a wildcard grant. The
// caller must have applied migrations first.
func BootstrapAdmin(ctx context.Context, cfg config.Config, username, password string) error {
	storeCfg, err := cfg.Database.StoreConfig()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	db, err := store.Open(ctx, storeCfg)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := store.VerifyMigrations(ctx, db, storeCfg.Driver); err != nil {
		return fmt.Errorf("schema is not ready: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	count, err := store.CountAccounts(ctx, tx, storeCfg.Driver)
	if err != nil {
		return err
	}
	if count > 0 {
		return ErrAlreadyBootstrapped
	}
	now := time.Now().UTC()
	seed := AccountSeed{
		Username:           username,
		Password:           password,
		Role:               access.RoleAdmin,
		MustChangePassword: true,
		Grants: []store.GrantScope{{
			Action:    "*",
			IDCID:     "*",
			CreatedAt: now,
		}},
	}
	account, _, err := ProvisionAccount(ctx, tx, storeCfg.Driver, seed)
	if err != nil {
		return err
	}
	if err := store.InsertAuditEvent(ctx, tx, storeCfg.Driver, &store.AuditEvent{
		RequestID:  "bootstrap",
		ActorID:    "system",
		ActorName:  "system",
		Action:     "account.bootstrap",
		TargetID:   account.ID,
		TargetType: "account",
		Result:     store.AuditSuccess,
		OccurredAt: now,
	}); err != nil {
		return err
	}
	return tx.Commit()
}
