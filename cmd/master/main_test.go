package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHelpOutputsDualDatabaseBootstrap(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"help"}, &out, &errOut); code != 0 {
		t.Fatalf("help exit code = %d", code)
	}
	text := out.String()
	for _, want := range []string{
		"MySQL 8.0+", "PostgreSQL 14+", "master migrate", "master server",
		"/livez", "/readyz", "/api/v1/system/status",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("help output missing %q", want)
		}
	}
}

func TestVersionAndUnknownCommand(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, &out, &errOut); code != 0 || strings.TrimSpace(out.String()) == "" {
		t.Fatalf("version code=%d out=%q", code, out.String())
	}
	out.Reset()
	errOut.Reset()
	if code := run([]string{"nope"}, &out, &errOut); code != 2 {
		t.Fatalf("unknown command code = %d, want 2", code)
	}
}

func TestServerRejectsInvalidRoleAndUnknownConfigField(t *testing.T) {
	dir := t.TempDir()
	dsn := filepath.Join(dir, "master.dsn")
	if err := os.WriteFile(dsn, []byte("user:pass@tcp(127.0.0.1:1)/dux"), 0o600); err != nil {
		t.Fatal(err)
	}
	validCfg := filepath.Join(dir, "master.json")
	if err := os.WriteFile(validCfg, []byte(`{"database":{"driver":"mysql","dsn_file":"`+strings.ReplaceAll(dsn, `\`, `/`)+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"server", "--role=admin", "--config=" + validCfg}, &out, &errOut); code != 1 {
		t.Fatalf("invalid role exit code = %d, want 1 (stderr=%s)", code, errOut.String())
	}
	if !strings.Contains(errOut.String(), "unknown role") {
		t.Fatalf("stderr = %s", errOut.String())
	}

	badCfg := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(badCfg, []byte(`{"database":{"driver":"mysql","dsn_file":"`+strings.ReplaceAll(dsn, `\`, `/`)+`"},"surprise":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	errOut.Reset()
	if code := run([]string{"server", "--config=" + badCfg}, &out, &errOut); code != 1 {
		t.Fatalf("unknown field exit code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "unknown field") {
		t.Fatalf("stderr = %s", errOut.String())
	}
}

func TestMigrateMissingConfigFailsCleanly(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"migrate", "--config=" + filepath.Join(t.TempDir(), "missing.json")}, &out, &errOut); code != 1 {
		t.Fatalf("migrate missing config code = %d, want 1", code)
	}
	if !strings.Contains(errOut.String(), "read config") {
		t.Fatalf("stderr = %s", errOut.String())
	}
}
