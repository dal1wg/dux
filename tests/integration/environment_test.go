package integration

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"dux/internal/store"
)

// databaseTarget is one configured metadata database from the F1 matrix.
type databaseTarget struct {
	Label   string
	Driver  store.Driver
	RawURL  string
	Version string
}

// requiredDatabaseTargets reads TEST_DATABASE_URL. Multiple comma-separated
// URLs may be provided to exercise the MySQL 8.0/8.4 and PostgreSQL 14/16
// matrix in a single run. Missing fixtures fail explicitly as required by the
// verification design (SQLite is never an acceptable substitute).
func requiredDatabaseTargets(t *testing.T) []databaseTarget {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv("TEST_DATABASE_URL"))
	if raw == "" {
		t.Fatal("TEST_DATABASE_URL is required for integration tests; provide a mysql:// or postgres:// URL " +
			"(comma-separated for the 4-database F1 matrix). Missing fixtures must fail explicitly, not skip.")
	}
	targets, err := parseDatabaseTargets(raw)
	if err != nil {
		// Never include the raw value or parser error text: either may contain
		// credentials or a full DSN.
		t.Fatalf("TEST_DATABASE_URL: %v", err)
	}
	return targets
}

// parseDatabaseTargets parses a comma-separated database URL list without ever
// echoing raw entries, credentials or parser error text that could contain
// secret material. Errors report only the 1-based entry index and a safe
// reason category.
func parseDatabaseTargets(raw string) ([]databaseTarget, error) {
	parts := strings.Split(raw, ",")
	var targets []databaseTarget
	for i, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		target, err := parseDatabaseTarget(part)
		if err != nil {
			return nil, fmt.Errorf("entry %d is invalid: %v", i+1, err)
		}
		targets = append(targets, target)
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("no usable database URLs were provided")
	}
	return targets, nil
}

func parseDatabaseTarget(raw string) (databaseTarget, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return databaseTarget{}, fmt.Errorf("invalid URL syntax")
	}
	if u.Host == "" {
		return databaseTarget{}, fmt.Errorf("URL is missing a host")
	}
	var driver store.Driver
	switch strings.ToLower(u.Scheme) {
	case "mysql":
		driver = store.DriverMySQL
	case "postgres", "postgresql":
		driver = store.DriverPostgres
	default:
		return databaseTarget{}, fmt.Errorf("unsupported scheme (use mysql:// or postgres://)")
	}
	host := u.Host
	if host == "" {
		host = "localhost"
	}
	return databaseTarget{
		Label:  fmt.Sprintf("%s@%s", driver, host),
		Driver: driver,
		RawURL: raw,
	}, nil
}

// isolatedDatabase creates a fresh empty database on the target server and
// returns a store.Config pointing at it. The database is dropped on cleanup.
func isolatedDatabase(t *testing.T, target databaseTarget) store.Config {
	t.Helper()
	name := "dux_it_" + randomSuffix(t)
	var (
		adminDSN  string
		targetDSN string
		createSQL string
		dropSQL   string
		err       error
	)
	switch target.Driver {
	case store.DriverMySQL:
		adminDSN, err = mysqlDSN(target.RawURL, "")
		if err != nil {
			t.Fatalf("mysql admin dsn: %v", err)
		}
		targetDSN, err = mysqlDSN(target.RawURL, name)
		if err != nil {
			t.Fatalf("mysql target dsn: %v", err)
		}
		createSQL = "CREATE DATABASE `" + name + "` CHARACTER SET utf8mb4 COLLATE utf8mb4_bin"
		dropSQL = "DROP DATABASE IF EXISTS `" + name + "`"
	case store.DriverPostgres:
		adminDSN, targetDSN, err = postgresDSNs(target.RawURL, name)
		if err != nil {
			t.Fatalf("postgres dsn: %v", err)
		}
		createSQL = `CREATE DATABASE "` + name + `"`
		dropSQL = `DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`
	default:
		t.Fatalf("unsupported driver %q", target.Driver)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	admin, err := store.Open(ctx, store.Config{Driver: target.Driver, DSN: adminDSN})
	if err != nil {
		t.Fatalf("connect admin database for %s: %v", target.Label, err)
	}
	if _, err := admin.ExecContext(ctx, createSQL); err != nil {
		admin.Close()
		t.Fatalf("create isolated database %s: %v", name, err)
	}
	t.Cleanup(func() {
		dropCtx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(dropCtx, dropSQL); err != nil {
			t.Logf("warning: drop isolated database %s failed: %v", name, err)
		}
		_ = admin.Close()
	})
	return store.Config{Driver: target.Driver, DSN: targetDSN}
}

func randomSuffix(t *testing.T) string {
	t.Helper()
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		t.Fatalf("random suffix: %v", err)
	}
	return hex.EncodeToString(buf[:])
}

func mysqlDSN(rawURL, dbName string) (string, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	cfg := mysql.NewConfig()
	if u.User != nil {
		cfg.User = u.User.Username()
		if pass, ok := u.User.Password(); ok {
			cfg.Passwd = pass
		}
	}
	host := u.Host
	if host == "" {
		host = "127.0.0.1:3306"
	}
	if !strings.Contains(host, ":") {
		host += ":3306"
	}
	cfg.Net = "tcp"
	cfg.Addr = host
	cfg.DBName = dbName
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Params = map[string]string{}
	for k, vals := range u.Query() {
		if len(vals) == 0 {
			continue
		}
		v := vals[len(vals)-1]
		switch k {
		case "timeout":
			d, err := time.ParseDuration(v)
			if err != nil {
				return "", fmt.Errorf("mysql timeout param: %w", err)
			}
			cfg.Timeout = d
		case "readTimeout":
			d, err := time.ParseDuration(v)
			if err != nil {
				return "", fmt.Errorf("mysql readTimeout param: %w", err)
			}
			cfg.ReadTimeout = d
		case "writeTimeout":
			d, err := time.ParseDuration(v)
			if err != nil {
				return "", fmt.Errorf("mysql writeTimeout param: %w", err)
			}
			cfg.WriteTimeout = d
		case "tls":
			cfg.TLSConfig = v
		default:
			cfg.Params[k] = v
		}
	}
	if _, ok := cfg.Params["charset"]; !ok {
		cfg.Params["charset"] = "utf8mb4"
	}
	return cfg.FormatDSN(), nil
}

func postgresDSNs(rawURL, dbName string) (adminDSN, targetDSN string, err error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", "", err
	}
	admin := *u
	if admin.Path == "" || admin.Path == "/" {
		admin.Path = "/postgres"
	}
	target := *u
	target.Path = "/" + dbName
	return admin.String(), target.String(), nil
}

// sqlDB opens a store connection for a config and registers cleanup.
func sqlDB(t *testing.T, cfg store.Config) *sql.DB {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := store.Open(ctx, cfg)
	if err != nil {
		t.Fatalf("open isolated database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}
