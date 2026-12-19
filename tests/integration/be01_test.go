package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dux/internal/config"
	"dux/internal/master"
	"dux/internal/store"
)

// TestBE01 covers F1: fresh install, repeat migration, dirty/checksum/newer
// version rejection, metadata database unavailable => 503, and all/role
// startup with graceful shutdown.
func TestBE01(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runBE01ForTarget(t, target)
		})
	}
	t.Run("metadata_database_unavailable_503", testBE01DatabaseUnavailable)
}

func runBE01ForTarget(t *testing.T, target databaseTarget) {
	cfg := isolatedDatabase(t, target)
	db := sqlDB(t, cfg)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// 1. Fresh empty schema: not ready, migration required.
	if _, err := store.VerifyMigrations(ctx, db, target.Driver); !errors.Is(err, store.ErrMigrationRequired) {
		t.Fatalf("VerifyMigrations on empty schema = %v, want ErrMigrationRequired", err)
	}
	status := store.InspectSchema(ctx, db, target.Driver)
	if status.Compatible || status.Reason != store.SchemaReasonPending || status.PendingCount == 0 {
		t.Fatalf("fresh schema status = %+v", status)
	}

	// 2. Initial migration applies every embedded migration in order.
	migrationsList, err := store.LoadMigrations(target.Driver)
	if err != nil {
		t.Fatalf("LoadMigrations: %v", err)
	}
	latestVersion := migrationsList[len(migrationsList)-1].Version
	res, err := store.Migrate(ctx, db, target.Driver)
	if err != nil {
		t.Fatalf("first Migrate: %v", err)
	}
	if len(res.Applied) != len(migrationsList) || res.CurrentVersion != latestVersion || res.TotalApplied != len(migrationsList) {
		t.Fatalf("first Migrate result = %+v, want versions up to %d", res, latestVersion)
	}
	verify, err := store.VerifyMigrations(ctx, db, target.Driver)
	if err != nil {
		t.Fatalf("VerifyMigrations after migrate: %v", err)
	}
	if verify.CurrentVersion != latestVersion || verify.AppliedCount != len(migrationsList) || verify.LatestVersion != latestVersion {
		t.Fatalf("verify = %+v", verify)
	}
	status = store.InspectSchema(ctx, db, target.Driver)
	if !status.Compatible || status.Reason != store.SchemaReasonOK || status.PendingCount != 0 {
		t.Fatalf("migrated schema status = %+v", status)
	}

	// 3. Second migration is a no-op; no duplicate versions.
	res, err = store.Migrate(ctx, db, target.Driver)
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if len(res.Applied) != 0 || res.CurrentVersion != latestVersion || res.TotalApplied != len(migrationsList) {
		t.Fatalf("second Migrate result = %+v", res)
	}
	var count int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if count != len(migrationsList) {
		t.Fatalf("schema_migrations rows = %d, want %d", count, len(migrationsList))
	}

	// 4. Dirty (running) version rejected by verify and migrate.
	if _, err := db.ExecContext(ctx, "UPDATE schema_migrations SET status = 'running' WHERE version = 1"); err != nil {
		t.Fatalf("mark dirty: %v", err)
	}
	if _, err := store.VerifyMigrations(ctx, db, target.Driver); !errors.Is(err, store.ErrDirtyMigration) {
		t.Fatalf("VerifyMigrations dirty = %v, want ErrDirtyMigration", err)
	}
	if _, err := store.Migrate(ctx, db, target.Driver); !errors.Is(err, store.ErrDirtyMigration) {
		t.Fatalf("Migrate dirty = %v, want ErrDirtyMigration", err)
	}
	if status := store.InspectSchema(ctx, db, target.Driver); status.Compatible || status.Reason != store.SchemaReasonDirty {
		t.Fatalf("dirty schema status = %+v", status)
	}
	if _, err := db.ExecContext(ctx, "UPDATE schema_migrations SET status = 'applied' WHERE version = 1"); err != nil {
		t.Fatalf("restore status: %v", err)
	}

	// 5. Checksum mismatch rejected.
	if _, err := db.ExecContext(ctx, "UPDATE schema_migrations SET checksum = "+ph(target.Driver, 1)+" WHERE version = 1", strings.Repeat("0", 64)); err != nil {
		t.Fatalf("corrupt checksum: %v", err)
	}
	if _, err := store.VerifyMigrations(ctx, db, target.Driver); !errors.Is(err, store.ErrChecksumMismatch) {
		t.Fatalf("VerifyMigrations checksum = %v, want ErrChecksumMismatch", err)
	}
	if _, err := store.Migrate(ctx, db, target.Driver); !errors.Is(err, store.ErrChecksumMismatch) {
		t.Fatalf("Migrate checksum = %v, want ErrChecksumMismatch", err)
	}
	if status := store.InspectSchema(ctx, db, target.Driver); status.Compatible || status.Reason != store.SchemaReasonChecksumMismatch {
		t.Fatalf("checksum schema status = %+v", status)
	}
	if _, err := db.ExecContext(ctx, "UPDATE schema_migrations SET checksum = "+ph(target.Driver, 1)+" WHERE version = 1", migrationsList[0].Checksum); err != nil {
		t.Fatalf("restore checksum: %v", err)
	}

	// 6. A schema newer than the binary is rejected.
	insertQuery := "INSERT INTO schema_migrations (version, name, checksum, status, started_at, applied_at) VALUES (" +
		ph(target.Driver, 1) + ", " + ph(target.Driver, 2) + ", " + ph(target.Driver, 3) + ", 'applied', " + ph(target.Driver, 4) + ", " + ph(target.Driver, 5) + ")"
	now := time.Now().UTC()
	if _, err := db.ExecContext(ctx, insertQuery, 9999, "9999_future", strings.Repeat("a", 64), now, now); err != nil {
		t.Fatalf("insert future migration: %v", err)
	}
	if _, err := store.VerifyMigrations(ctx, db, target.Driver); !errors.Is(err, store.ErrSchemaTooNew) {
		t.Fatalf("VerifyMigrations future = %v, want ErrSchemaTooNew", err)
	}
	if _, err := db.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version = 9999"); err != nil {
		t.Fatalf("delete future migration: %v", err)
	}

	// 7. Final state is compatible again.
	if _, err := store.VerifyMigrations(ctx, db, target.Driver); err != nil {
		t.Fatalf("final VerifyMigrations: %v", err)
	}

	// 8. All-in-one and independent roles start against the migrated DB,
	// report ready, and shut down cleanly.
	checkRolesWithDatabase(t, cfg, target.Driver)
}

func ph(driver store.Driver, n int) string {
	if driver == store.DriverPostgres {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

func checkRolesWithDatabase(t *testing.T, dbCfg store.Config, driver store.Driver) {
	t.Helper()
	dir := t.TempDir()
	dsnPath := filepath.Join(dir, "master.dsn")
	if err := os.WriteFile(dsnPath, []byte(dbCfg.DSN), 0o600); err != nil {
		t.Fatalf("write dsn file: %v", err)
	}
	for _, role := range []string{"all", "api", "controller", "worker", "gateway"} {
		role := role
		t.Run("role_"+role, func(t *testing.T) {
			cfg := config.Default()
			cfg.Server.Role = role
			cfg.Server.Listen = "127.0.0.1:0"
			cfg.Server.ShutdownTimeout = 2
			cfg.Database.Driver = string(driver)
			cfg.Database.DSNFile = dsnPath
			app, err := master.NewApp(master.AppOptions{Config: cfg, Version: "test"})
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
			base := "http://" + ln.Addr().String()

			resp, err := http.Get(base + "/readyz")
			if err != nil {
				t.Fatalf("GET /readyz: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("/readyz = %d body=%s", resp.StatusCode, body)
			}
			var env master.Envelope
			if err := json.Unmarshal(body, &env); err != nil || env.Error != nil {
				t.Fatalf("readyz envelope: %v %+v", err, env)
			}
			resp, err = http.Get(base + "/livez")
			if err != nil {
				t.Fatalf("GET /livez: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("/livez = %d", resp.StatusCode)
			}
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("Serve returned error on shutdown: %v", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("role %s did not shut down", role)
			}
		})
	}
}

func testBE01DatabaseUnavailable(t *testing.T) {
	cases := []struct {
		name   string
		driver string
		dsn    string
	}{
		{name: "mysql", driver: "mysql", dsn: "user:supersecret@tcp(127.0.0.1:1)/dux?timeout=100ms&readTimeout=100ms&writeTimeout=100ms"},
		{name: "postgres", driver: "postgres", dsn: "postgres://user:supersecret@127.0.0.1:1/dux?sslmode=disable&connect_timeout=1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dsnPath := filepath.Join(dir, "master.dsn")
			if err := os.WriteFile(dsnPath, []byte(tc.dsn), 0o600); err != nil {
				t.Fatalf("write dsn: %v", err)
			}
			cfg := config.Default()
			cfg.Server.Role = "all"
			cfg.Server.Listen = "127.0.0.1:0"
			cfg.Database.Driver = tc.driver
			cfg.Database.DSNFile = dsnPath
			app, err := master.NewApp(master.AppOptions{Config: cfg, Version: "test"})
			if err != nil {
				t.Fatalf("NewApp: %v", err)
			}
			srv := httptest.NewServer(app.Handler())
			defer srv.Close()

			resp, err := http.Get(srv.URL + "/readyz")
			if err != nil {
				t.Fatalf("GET /readyz: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Fatalf("/readyz = %d body=%s, want 503", resp.StatusCode, body)
			}
			var env master.Envelope
			if err := json.Unmarshal(body, &env); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if env.Error == nil || env.Error.Code != "DATABASE_UNAVAILABLE" || env.RequestID == "" {
				t.Fatalf("error envelope = %+v", env)
			}
			if strings.Contains(string(body), "supersecret") {
				t.Fatalf("response leaked DSN password: %s", body)
			}
			resp, err = http.Get(srv.URL + "/livez")
			if err != nil {
				t.Fatalf("GET /livez: %v", err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("/livez = %d, want 200", resp.StatusCode)
			}
		})
	}
}
