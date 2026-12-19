package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"dux/migrations"
)

func TestLoadMigrationsParityAndChecksums(t *testing.T) {
	if err := CheckMigrationParity(); err != nil {
		t.Fatalf("migration parity: %v", err)
	}
	for _, driver := range []Driver{DriverMySQL, DriverPostgres} {
		list, err := LoadMigrations(driver)
		if err != nil {
			t.Fatalf("LoadMigrations(%s): %v", driver, err)
		}
		if len(list) == 0 {
			t.Fatalf("LoadMigrations(%s): empty", driver)
		}
		if list[0].Version != 1 || list[0].Name != "0001_core" {
			t.Fatalf("LoadMigrations(%s): unexpected first migration %+v", driver, list[0])
		}
		dir, _ := migrationDir(driver)
		raw, err := migrations.FS.ReadFile(dir + "/" + list[0].File)
		if err != nil {
			t.Fatalf("read embedded %s: %v", driver, err)
		}
		sum := sha256.Sum256(raw)
		if list[0].Checksum != hex.EncodeToString(sum[:]) {
			t.Fatalf("LoadMigrations(%s): checksum mismatch", driver)
		}
		if !strings.Contains(list[0].SQL, "schema_migrations") {
			t.Fatalf("LoadMigrations(%s): core migration does not create schema_migrations", driver)
		}
	}
}

func TestParseDriver(t *testing.T) {
	cases := map[string]Driver{
		"mysql":       DriverMySQL,
		"MySQL":       DriverMySQL,
		" postgres ":  DriverPostgres,
		"postgresql":  DriverPostgres,
		"PostgreSQL":  DriverPostgres,
	}
	for in, want := range cases {
		got, err := ParseDriver(in)
		if err != nil {
			t.Fatalf("ParseDriver(%q): %v", in, err)
		}
		if got != want {
			t.Fatalf("ParseDriver(%q) = %q, want %q", in, got, want)
		}
	}
	if _, err := ParseDriver("sqlite"); !errors.Is(err, ErrUnsupportedDriver) {
		t.Fatalf("ParseDriver(sqlite) error = %v, want ErrUnsupportedDriver", err)
	}
	if _, err := ParseDriver(""); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("ParseDriver(empty) error = %v, want ErrInvalidConfig", err)
	}
}

func TestConfigValidateAndDefaults(t *testing.T) {
	if err := (Config{Driver: DriverMySQL, DSN: "user:pass@tcp(localhost:3306)/dux"}).Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
	if err := (Config{Driver: DriverMySQL}).Validate(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("missing dsn error = %v", err)
	}
	if err := (Config{Driver: DriverMySQL, DSN: "x", MaxOpenConns: -1}).Validate(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("negative pool error = %v", err)
	}
	c := Config{Driver: DriverMySQL, DSN: "x"}.withDefaults()
	if c.MaxOpenConns != 25 || c.MaxIdleConns != 5 || c.ConnMaxLifetime != 30*time.Minute {
		t.Fatalf("unexpected defaults: %+v", c)
	}
}

func TestCheckServerVersion(t *testing.T) {
	mysqlOK := []string{"8.0.36", "8.4.2-0ubuntu0.24.04.1", "8.0.36-log", "9.1.0"}
	for _, v := range mysqlOK {
		if err := CheckServerVersion(DriverMySQL, v); err != nil {
			t.Errorf("mysql %q rejected: %v", v, err)
		}
	}
	mysqlBad := []string{"5.7.44", "5.6.51-log", "10.11.6-MariaDB", "", "garbage"}
	for _, v := range mysqlBad {
		if err := CheckServerVersion(DriverMySQL, v); !errors.Is(err, ErrUnsupportedVersion) {
			t.Errorf("mysql %q error = %v, want ErrUnsupportedVersion", v, err)
		}
	}
	pgOK := []string{"140000", "140012", "160004", "170000"}
	for _, v := range pgOK {
		if err := CheckServerVersion(DriverPostgres, v); err != nil {
			t.Errorf("postgres %q rejected: %v", v, err)
		}
	}
	pgBad := []string{"130007", "120000", "", "abc"}
	for _, v := range pgBad {
		if err := CheckServerVersion(DriverPostgres, v); !errors.Is(err, ErrUnsupportedVersion) {
			t.Errorf("postgres %q error = %v, want ErrUnsupportedVersion", v, err)
		}
	}
}

func TestOpenRejectsInvalidConfigBeforeNetwork(t *testing.T) {
	if _, err := Open(context.Background(), Config{Driver: "sqlite", DSN: "x"}); !errors.Is(err, ErrUnsupportedDriver) {
		t.Fatalf("Open(sqlite) error = %v", err)
	}
	if _, err := Open(context.Background(), Config{Driver: DriverMySQL}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("Open(empty dsn) error = %v", err)
	}
	if _, err := Open(context.Background(), Config{Driver: DriverPostgres, DSN: "://bad"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("Open(bad dsn) error = %v", err)
	}
}

func TestSplitStatements(t *testing.T) {
	input := `
-- leading comment
CREATE TABLE a (id INT); -- trailing comment

/* block ; comment */
INSERT INTO a VALUES ('semi;colon', 'escaped''quote', 'back\\slash');
INSERT INTO a VALUES ("double;quote", ` + "`back;tick`" + `);
CREATE FUNCTION f() RETURNS void AS $body$
BEGIN
  PERFORM 1;
END
$body$ LANGUAGE plpgsql;
-- final comment only
`
	got := SplitStatements(input)
	if len(got) != 4 {
		t.Fatalf("SplitStatements got %d statements: %#v", len(got), got)
	}
	if !strings.HasPrefix(got[0], "CREATE TABLE a") {
		t.Errorf("stmt 0 = %q", got[0])
	}
	if !strings.Contains(got[1], "'semi;colon'") || !strings.Contains(got[1], `'back\\slash'`) {
		t.Errorf("stmt 1 = %q", got[1])
	}
	if !strings.Contains(got[2], "`back;tick`") {
		t.Errorf("stmt 2 = %q", got[2])
	}
	if !strings.Contains(got[3], "PERFORM 1;") || !strings.HasSuffix(got[3], "LANGUAGE plpgsql") {
		t.Errorf("stmt 3 = %q", got[3])
	}
	if len(SplitStatements("  ; ; -- nothing\n")) != 0 {
		t.Fatalf("empty statements should be dropped")
	}
}

func TestSplitStatementsDollarTag(t *testing.T) {
	in := `CREATE FUNCTION g() RETURNS int AS $fn$
SELECT $not_a_tag$ || 1;
$fn$ LANGUAGE sql; SELECT 2;`
	got := SplitStatements(in)
	if len(got) != 2 {
		t.Fatalf("got %d statements: %#v", len(got), got)
	}
	if !strings.Contains(got[0], "$not_a_tag$") || got[1] != "SELECT 2" {
		t.Fatalf("unexpected statements: %#v", got)
	}
}
