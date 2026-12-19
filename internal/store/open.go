// Package store owns the metadata database connection, dialect handling and
// schema migrations for the DUX control plane.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Driver selects one of the two supported metadata database backends.
type Driver string

const (
	DriverMySQL    Driver = "mysql"
	DriverPostgres Driver = "postgres"
)

// Sentinel errors returned by this package. Callers can use errors.Is.
var (
	ErrInvalidConfig      = errors.New("store: invalid configuration")
	ErrUnsupportedDriver  = errors.New("store: unsupported database driver")
	ErrUnsupportedVersion = errors.New("store: unsupported database version")
	ErrUnavailable        = errors.New("store: database unavailable")
)

// Supported version floors from the design baseline.
const (
	MinMySQLMajor    = 8
	MinPostgresMajor = 14
)

// Config describes how to reach a single metadata database. Production
// deployments use a file reference for the DSN (handled by internal/config);
// store.Config carries the resolved value only in memory.
type Config struct {
	Driver Driver
	DSN    string

	MaxOpenConns    int
	MaxIdleConns    int
	ConnMaxLifetime time.Duration
	ConnMaxIdleTime time.Duration
}

// ParseDriver normalizes a configured driver name.
func ParseDriver(raw string) (Driver, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "mysql":
		return DriverMySQL, nil
	case "postgres", "postgresql":
		return DriverPostgres, nil
	case "":
		return "", fmt.Errorf("%w: database.driver is required (mysql|postgres)", ErrInvalidConfig)
	default:
		return "", fmt.Errorf("%w: %q (expected mysql or postgres)", ErrUnsupportedDriver, raw)
	}
}

// Validate checks configuration without opening a network connection.
func (c Config) Validate() error {
	if _, err := ParseDriver(string(c.Driver)); err != nil {
		return err
	}
	if strings.TrimSpace(c.DSN) == "" {
		return fmt.Errorf("%w: database dsn is required", ErrInvalidConfig)
	}
	if c.MaxOpenConns < 0 || c.MaxIdleConns < 0 || c.ConnMaxLifetime < 0 || c.ConnMaxIdleTime < 0 {
		return fmt.Errorf("%w: connection pool settings must not be negative", ErrInvalidConfig)
	}
	return nil
}

// withDefaults fills unset pool settings with safe development defaults.
func (c Config) withDefaults() Config {
	if c.MaxOpenConns == 0 {
		c.MaxOpenConns = 25
	}
	if c.MaxIdleConns == 0 {
		c.MaxIdleConns = 5
	}
	if c.ConnMaxLifetime == 0 {
		c.ConnMaxLifetime = 30 * time.Minute
	}
	if c.ConnMaxIdleTime == 0 {
		c.ConnMaxIdleTime = 5 * time.Minute
	}
	return c
}

// Open connects to the configured metadata database, verifies the server is
// reachable, enforces the supported version floor (MySQL 8.0+, PostgreSQL 14+)
// and normalizes session time handling to UTC where the driver allows it.
//
// Open does not run migrations; schema compatibility is checked separately via
// VerifyMigrations so that a server can report readiness without mutating DDL.
func Open(ctx context.Context, cfg Config) (*sql.DB, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	cfg = cfg.withDefaults()

	var (
		db  *sql.DB
		err error
	)
	switch cfg.Driver {
	case DriverMySQL:
		db, err = openMySQL(cfg.DSN)
	case DriverPostgres:
		db, err = openPostgres(cfg.DSN)
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedDriver, cfg.Driver)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidConfig, err)
	}

	db.SetMaxOpenConns(cfg.MaxOpenConns)
	db.SetMaxIdleConns(cfg.MaxIdleConns)
	db.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	db.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)

	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}

	version, err := ServerVersion(ctx, db, cfg.Driver)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := CheckServerVersion(cfg.Driver, version); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func openMySQL(dsn string) (*sql.DB, error) {
	cfg, err := mysql.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse mysql dsn: %w", err)
	}
	// Metadata timestamps are stored as UTC microseconds and scanned into
	// time.Time directly.
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.MultiStatements = false
	cfg.ClientFoundRows = true
	if cfg.Params == nil {
		cfg.Params = map[string]string{}
	}
	if _, ok := cfg.Params["time_zone"]; !ok {
		// Session time zone UTC, quoted as required by MySQL.
		cfg.Params["time_zone"] = "'+00:00'"
	}
	connector, err := mysql.NewConnector(cfg)
	if err != nil {
		return nil, fmt.Errorf("configure mysql connector: %w", err)
	}
	return sql.OpenDB(connector), nil
}

func openPostgres(dsn string) (*sql.DB, error) {
	connCfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	if connCfg.RuntimeParams == nil {
		connCfg.RuntimeParams = map[string]string{}
	}
	if _, ok := connCfg.RuntimeParams["timezone"]; !ok {
		connCfg.RuntimeParams["timezone"] = "UTC"
	}
	return stdlib.OpenDB(*connCfg), nil
}

// ServerVersion returns the raw version string reported by the server.
func ServerVersion(ctx context.Context, db *sql.DB, driver Driver) (string, error) {
	switch driver {
	case DriverMySQL:
		var version string
		if err := db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&version); err != nil {
			return "", fmt.Errorf("%w: read mysql version: %v", ErrUnavailable, err)
		}
		return version, nil
	case DriverPostgres:
		var version string
		if err := db.QueryRowContext(ctx, "SHOW server_version_num").Scan(&version); err != nil {
			return "", fmt.Errorf("%w: read postgres version: %v", ErrUnavailable, err)
		}
		return version, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedDriver, driver)
	}
}

// CheckServerVersion enforces the supported database matrix.
func CheckServerVersion(driver Driver, version string) error {
	switch driver {
	case DriverMySQL:
		major, minor, err := parseMySQLVersion(version)
		if err != nil {
			return fmt.Errorf("%w: mysql version %q: %v", ErrUnsupportedVersion, version, err)
		}
		if major < MinMySQLMajor {
			return fmt.Errorf("%w: MySQL %s is not supported; MySQL 8.0+ is required", ErrUnsupportedVersion, version)
		}
		_ = minor // any 8.x is accepted; 8.0/8.4 are the validated matrix
		return nil
	case DriverPostgres:
		num, err := strconv.Atoi(strings.TrimSpace(version))
		if err != nil {
			return fmt.Errorf("%w: postgres version %q: %v", ErrUnsupportedVersion, version, err)
		}
		major := num / 10000
		if major < MinPostgresMajor {
			return fmt.Errorf("%w: PostgreSQL %d is not supported; PostgreSQL 14+ is required", ErrUnsupportedVersion, major)
		}
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrUnsupportedDriver, driver)
	}
}

// parseMySQLVersion extracts major/minor from strings such as "8.0.36",
// "8.4.2-0ubuntu0.24.04.1" or "8.0.36-log". MariaDB is rejected because the
// design baseline targets MySQL 8.0+ only.
func parseMySQLVersion(version string) (int, int, error) {
	v := strings.TrimSpace(version)
	if v == "" {
		return 0, 0, errors.New("empty version")
	}
	if strings.Contains(strings.ToLower(v), "mariadb") {
		return 0, 0, errors.New("MariaDB is not a supported metadata backend")
	}
	// Drop distribution suffixes before the numeric prefix.
	if i := strings.IndexAny(v, "-+~ "); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	if len(parts) < 2 {
		return 0, 0, fmt.Errorf("unexpected version format")
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid major version: %w", err)
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, 0, fmt.Errorf("invalid minor version: %w", err)
	}
	return major, minor, nil
}
