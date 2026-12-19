package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", name, err)
	}
	return p
}

func TestLoadDefaultsAndEnvOverrides(t *testing.T) {
	dir := t.TempDir()
	dsnFile := writeFile(t, dir, "master.dsn", "user:pass@tcp(127.0.0.1:3306)/dux\n")
	cfgPath := writeFile(t, dir, "master.json", `{
		"database": {"driver": "mysql", "dsn_file": "`+filepath.ToSlash(dsnFile)+`"},
		"features": {"discovery": true}
	}`)
	env := map[string]string{
		"DUX_SERVER_ROLE":            "api",
		"DUX_SERVER_LISTEN":          "127.0.0.1:9090",
		"DUX_FEATURES_MONITORING":    "true",
		"DUX_DATABASE_DRIVER":        "postgres",
	}
	cfg, err := Load(LoadOptions{
		Path: cfgPath,
		LookupEnv: func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Server.Role != "api" || cfg.Server.Listen != "127.0.0.1:9090" {
		t.Fatalf("env override not applied: %+v", cfg.Server)
	}
	if cfg.Database.Driver != "postgres" {
		t.Fatalf("database driver env override: %q", cfg.Database.Driver)
	}
	if !cfg.Features.Discovery || !cfg.Features.Monitoring || cfg.Features.Data {
		t.Fatalf("features merge wrong: %+v", cfg.Features)
	}
	// Role flag overrides env/config.
	cfg, err = Load(LoadOptions{
		Path:     cfgPath,
		RoleFlag: "worker",
		LookupEnv: func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		},
	})
	if err != nil {
		t.Fatalf("Load with role flag: %v", err)
	}
	if cfg.Server.Role != "worker" {
		t.Fatalf("role flag not applied: %q", cfg.Server.Role)
	}
	if cfg.Server.ShutdownTimeout != 10 {
		t.Fatalf("default shutdown timeout lost: %d", cfg.Server.ShutdownTimeout)
	}
	storeCfg, err := cfg.Database.StoreConfig()
	if err != nil {
		t.Fatalf("StoreConfig: %v", err)
	}
	if storeCfg.DSN != "user:pass@tcp(127.0.0.1:3306)/dux" {
		t.Fatalf("dsn not trimmed/resolved: %q", storeCfg.DSN)
	}
}

func TestLoadRejectsUnknownAndMalformed(t *testing.T) {
	dir := t.TempDir()
	dsnFile := writeFile(t, dir, "master.dsn", "dsn")
	cases := map[string]string{
		"unknown top-level": `{"database":{"driver":"mysql","dsn_file":"` + filepath.ToSlash(dsnFile) + `"},"extra":1}`,
		"unknown nested":    `{"database":{"driver":"mysql","dsn_file":"` + filepath.ToSlash(dsnFile) + `","dsn":"inline"}}`,
		"trailing json":     `{"database":{"driver":"mysql","dsn_file":"` + filepath.ToSlash(dsnFile) + `"}} {"x":1}`,
		"empty":             `{}`,
		"bad role":          `{"server":{"role":"superuser"},"database":{"driver":"mysql","dsn_file":"` + filepath.ToSlash(dsnFile) + `"}}`,
		"bad driver":        `{"database":{"driver":"sqlite","dsn_file":"` + filepath.ToSlash(dsnFile) + `"}}`,
	}
	for name, content := range cases {
		path := writeFile(t, dir, strings.ReplaceAll(name, " ", "_")+".json", content)
		if _, err := Load(LoadOptions{Path: path, LookupEnv: func(string) (string, bool) { return "", false }}); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	unknownPath := writeFile(t, dir, "unknown.json", `{"unknown":true}`)
	if _, err := Load(LoadOptions{Path: unknownPath, LookupEnv: func(string) (string, bool) { return "", false }}); !errors.Is(err, ErrUnknownField) {
		t.Errorf("unknown field error = %v, want ErrUnknownField", err)
	}
}

func TestLoadRoleFlagAndEnvInvalidRole(t *testing.T) {
	dir := t.TempDir()
	dsnFile := writeFile(t, dir, "master.dsn", "dsn")
	path := writeFile(t, dir, "master.json", `{"database":{"driver":"postgres","dsn_file":"`+filepath.ToSlash(dsnFile)+`"}}`)
	if _, err := Load(LoadOptions{Path: path, RoleFlag: "boss", LookupEnv: func(string) (string, bool) { return "", false }}); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid role error = %v, want ErrInvalid", err)
	}
	if _, err := Load(LoadOptions{Path: path, LookupEnv: func(k string) (string, bool) {
		if k == "DUX_DATABASE_MAX_OPEN_CONNS" {
			return "abc", true
		}
		return "", false
	}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("invalid env int error = %v, want ErrInvalid", err)
	}
}

func TestReadSecretFilePermissions(t *testing.T) {
	dir := t.TempDir()
	good := writeFile(t, dir, "good", " secret \n")
	got, err := ReadSecretFile(good)
	if err != nil || got != "secret" {
		t.Fatalf("ReadSecretFile good = %q, %v", got, err)
	}
	empty := writeFile(t, dir, "empty", "  \n")
	if _, err := ReadSecretFile(empty); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty secret error = %v", err)
	}
	if _, err := ReadSecretFile(filepath.Join(dir, "missing")); err == nil {
		t.Fatalf("missing secret file should error")
	}
	if runtime.GOOS != "windows" {
		loose := filepath.Join(dir, "loose")
		if err := os.WriteFile(loose, []byte("secret"), 0o644); err != nil {
			t.Fatalf("write loose: %v", err)
		}
		if _, err := ReadSecretFile(loose); !errors.Is(err, ErrInvalid) {
			t.Fatalf("loose permissions error = %v, want ErrInvalid", err)
		}
	}
}

func TestMinionConfigRejectsDatabaseFields(t *testing.T) {
	dir := t.TempDir()
	bad := writeFile(t, dir, "bad.json", `{"host_id":"h","gateway_addr":"g:1","database":{"dsn":"x"}}`)
	if _, err := LoadMinion(LoadOptions{Path: bad, LookupEnv: func(string) (string, bool) { return "", false }}); !errors.Is(err, ErrUnknownField) {
		t.Fatalf("minion database field error = %v, want ErrUnknownField", err)
	}
	good := writeFile(t, dir, "good.json", `{"host_id":"10000000-0000-4000-8000-000000000001","gateway_addr":"127.0.0.1:7443","allowed_roots":["/data"]}`)
	cfg, err := LoadMinion(LoadOptions{Path: good, LookupEnv: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatalf("LoadMinion: %v", err)
	}
	if cfg.HostID == "" || cfg.StatePath == "" || cfg.GatewayAddr != "127.0.0.1:7443" {
		t.Fatalf("unexpected minion config: %+v", cfg)
	}
}
