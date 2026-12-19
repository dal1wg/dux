package master

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"dux/internal/config"
)

func testConfig(t *testing.T, role string) config.Config {
	t.Helper()
	dir := t.TempDir()
	dsnPath := filepath.Join(dir, "master.dsn")
	if err := os.WriteFile(dsnPath, []byte("user:pass@tcp(127.0.0.1:1)/dux?timeout=200ms&readTimeout=200ms&writeTimeout=200ms"), 0o600); err != nil {
		t.Fatalf("write dsn: %v", err)
	}
	cfg := config.Default()
	cfg.Server.Role = role
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Server.ShutdownTimeout = 2
	cfg.Database.Driver = "mysql"
	cfg.Database.DSNFile = dsnPath
	return cfg
}

func startApp(t *testing.T, cfg config.Config, guard Guard) (*App, string, context.CancelFunc, <-chan error) {
	t.Helper()
	app, err := NewApp(AppOptions{Config: cfg, Version: "test", Guard: guard})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- app.Serve(ctx, ln) }()
	return app, "http://" + ln.Addr().String(), cancel, done
}

func TestAllRolesStartServeStatusAndShutdownCleanly(t *testing.T) {
	roles := []string{"all", "api", "controller", "worker", "gateway"}
	for _, role := range roles {
		t.Run(role, func(t *testing.T) {
			cfg := testConfig(t, role)
			_, base, cancel, done := startApp(t, cfg, nil)

			resp, err := http.Get(base + "/livez")
			if err != nil {
				t.Fatalf("GET /livez: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("/livez = %d", resp.StatusCode)
			}

			resp, err = http.Get(base + "/readyz")
			if err != nil {
				t.Fatalf("GET /readyz: %v", err)
			}
			var env Envelope
			decErr := json.NewDecoder(resp.Body).Decode(&env)
			resp.Body.Close()
			if decErr != nil {
				t.Fatalf("decode readyz: %v", decErr)
			}
			if resp.StatusCode != http.StatusServiceUnavailable || env.Error == nil || env.Error.Code != "DATABASE_UNAVAILABLE" {
				t.Fatalf("/readyz with unavailable DB = %d %+v", resp.StatusCode, env)
			}

			resp, err = http.Get(base + "/api/v1/system/status")
			if err != nil {
				t.Fatalf("GET /system/status: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("unprotected /system/status = %d, want 401", resp.StatusCode)
			}

			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Serve returned error: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("Serve did not shut down in time")
			}
		})
	}
}

func TestSystemStatusAdminViewWhenDBUnavailable(t *testing.T) {
	cfg := testConfig(t, "all")
	openGuard := func(action string) gin.HandlerFunc {
		return func(c *gin.Context) { c.Next() }
	}
	_, base, cancel, done := startApp(t, cfg, openGuard)
	defer func() {
		cancel()
		<-done
	}()
	resp, err := http.Get(base + "/api/v1/system/status")
	if err != nil {
		t.Fatalf("GET status: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status code = %d", resp.StatusCode)
	}
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	data := raw["data"].(map[string]any)
	if data["ready"] != false {
		t.Fatalf("ready = %v, want false", data["ready"])
	}
	deps := data["dependencies"].(map[string]any)
	db := deps["database"].(map[string]any)
	if db["status"] != "unavailable" {
		t.Fatalf("database dependency = %#v", db)
	}
}
