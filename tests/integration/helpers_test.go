package integration

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dux/internal/config"
	"dux/internal/domain/access"
	"dux/internal/master"
	"dux/internal/store"
)

func testHasher() access.PasswordHasher {
	return access.PasswordHasher{Params: access.Argon2Params{
		Memory: 1024, Iterations: 1, Parallelism: 1, SaltLen: 16, KeyLen: 32,
	}}
}

type apiClient struct {
	base string
	http *http.Client
	csrf string
}

func newAPIClient(t *testing.T, base string) *apiClient {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatalf("cookiejar: %v", err)
	}
	return &apiClient{base: base, http: &http.Client{Jar: jar, Timeout: 10 * time.Second}}
}

// do sends a JSON request. Unless X-CSRF-Token is present in headers, the
// client's stored CSRF token is attached.
func (c *apiClient) do(t *testing.T, method, path string, body any, headers map[string]string) (int, map[string]any, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal body: %v", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	hdr := map[string]string{}
	for k, v := range headers {
		hdr[k] = v
	}
	if _, explicit := hdr["X-CSRF-Token"]; !explicit && c.csrf != "" {
		hdr["X-CSRF-Token"] = c.csrf
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
			continue
		}
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	var obj map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("%s %s: decode body %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode, obj, raw
}

func (c *apiClient) login(t *testing.T, username, password string) map[string]any {
	t.Helper()
	status, obj, raw := c.do(t, http.MethodPost, "/api/v1/sessions", map[string]string{"username": username, "password": password}, nil)
	if status != http.StatusOK {
		t.Fatalf("login %s = %d body=%s", username, status, raw)
	}
	data := dataMap(t, obj)
	if tok, ok := data["csrf_token"].(string); ok {
		c.csrf = tok
	}
	return data
}

func dataMap(t *testing.T, obj map[string]any) map[string]any {
	t.Helper()
	data, ok := obj["data"].(map[string]any)
	if !ok {
		t.Fatalf("response missing data object: %#v", obj)
	}
	return data
}

func errorCode(t *testing.T, obj map[string]any) string {
	t.Helper()
	e, ok := obj["error"].(map[string]any)
	if !ok {
		t.Fatalf("response missing error object: %#v", obj)
	}
	code, _ := e["code"].(string)
	return code
}

func stringsFrom(v any) []string {
	arr, _ := v.([]any)
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func startTestApp(t *testing.T, dbCfg store.Config, driver store.Driver, clock func() time.Time) (*master.App, *httptest.Server) {
	t.Helper()
	return startTestAppWithDiscovery(t, dbCfg, driver, clock, true)
}

func startTestAppWithDiscovery(t *testing.T, dbCfg store.Config, driver store.Driver, clock func() time.Time, enabled bool) (*master.App, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	dsnPath := filepath.Join(dir, "master.dsn")
	if err := os.WriteFile(dsnPath, []byte(dbCfg.DSN), 0o600); err != nil {
		t.Fatalf("write dsn: %v", err)
	}
	cfg := config.Default()
	cfg.Features.Discovery = enabled
	cfg.Server.Role = "all"
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Server.ShutdownTimeout = 2
	cfg.Database.Driver = string(driver)
	cfg.Database.DSNFile = dsnPath
	cfg.Auth.CookieSecure = false
	cfg.Auth.SessionIdleMinutes = 30
	cfg.Auth.SessionMaxHours = 8
	app, err := master.NewApp(master.AppOptions{
		Config:  cfg,
		Version: "integration-test",
		Clock:   clock,
	})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	return app, srv
}

func seedAccount(t *testing.T, db *sql.DB, driver store.Driver, username, password, role string, grants []store.GrantScope) (accountID, roleID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	account, binding, err := master.ProvisionAccount(ctx, tx, driver, master.AccountSeed{
		Username: username,
		Password: password,
		Role:     role,
		Grants:   grants,
		Hasher:   testHasher(),
	})
	if err != nil {
		t.Fatalf("provision %s: %v", username, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed: %v", err)
	}
	return account.ID, binding.ID
}

// migratedDB creates an isolated database with all migrations applied.
func migratedDB(t *testing.T, target databaseTarget) (store.Config, *sql.DB) {
	t.Helper()
	cfg := isolatedDatabase(t, target)
	db := sqlDB(t, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := store.Migrate(ctx, db, target.Driver); err != nil {
		t.Fatalf("migrate isolated database: %v", err)
	}
	return cfg, db
}
