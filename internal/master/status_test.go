package master

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"dux/internal/store"
)

type fakeDBProvider struct {
	driver store.Driver
	status store.SchemaStatus
	err    error
}

func (f fakeDBProvider) Driver() store.Driver { return f.driver }
func (f fakeDBProvider) Resolve(ctx context.Context) (*sql.DB, error) {
	if f.err != nil {
		return nil, f.err
	}
	return nil, nil
}
func (f fakeDBProvider) Inspect(ctx context.Context) (store.SchemaStatus, error) {
	if f.err != nil {
		return f.status, f.err
	}
	return f.status, nil
}

func readySchema() store.SchemaStatus {
	return store.SchemaStatus{
		Driver:         "mysql",
		CurrentVersion: 1,
		LatestVersion:  1,
		AppliedCount:   1,
		PendingCount:   0,
		Compatible:     true,
		Reason:         store.SchemaReasonOK,
	}
}

func newStatusRouter(t *testing.T, svc *StatusService, guard Guard) *gin.Engine {
	t.Helper()
	r := NewRouter()
	svc.RegisterStatusRoutes(r, guard)
	return r
}

func allowGuard(role string) Guard {
	return func(action string) gin.HandlerFunc {
		return func(c *gin.Context) {
			if c.GetHeader("X-Test-Role") != role {
				AbortError(c, http.StatusForbidden, "FORBIDDEN", "forbidden", nil, false)
				return
			}
			c.Next()
		}
	}
}

func doJSON(t *testing.T, h http.Handler, method, path string, headers map[string]string) (*httptest.ResponseRecorder, Envelope, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var env Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode %s %s body %q: %v", method, path, rec.Body.String(), err)
	}
	var raw map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &raw)
	return rec, env, raw
}

func TestLivezAndReadyz(t *testing.T) {
	svc := NewStatusService("api", "test-version", fakeDBProvider{driver: store.DriverMySQL, status: readySchema()}, map[string]bool{"discovery": true})
	r := newStatusRouter(t, svc, nil)

	rec, env, _ := doJSON(t, r, http.MethodGet, "/livez", nil)
	if rec.Code != http.StatusOK || env.Error != nil || env.RequestID == "" {
		t.Fatalf("livez = %d %+v", rec.Code, env)
	}
	if rec.Header().Get("X-Request-ID") != env.RequestID {
		t.Fatalf("X-Request-ID header %q != body %q", rec.Header().Get("X-Request-ID"), env.RequestID)
	}

	rec, env, raw := doJSON(t, r, http.MethodGet, "/readyz", nil)
	if rec.Code != http.StatusOK || env.Error != nil {
		t.Fatalf("readyz = %d %+v", rec.Code, env)
	}
	data := raw["data"].(map[string]any)
	if data["ready"] != true {
		t.Fatalf("readyz ready = %v", data["ready"])
	}
	deps := data["dependencies"].(map[string]any)
	dbDep := deps["database"].(map[string]any)
	if dbDep["status"] != "ok" || dbDep["driver"] != "mysql" {
		t.Fatalf("database dependency = %#v", dbDep)
	}
	if strings.Contains(rec.Body.String(), "dsn") || strings.Contains(rec.Body.String(), "password") {
		t.Fatalf("status leaked secret-like content: %s", rec.Body.String())
	}
}

func TestReadyzSchemaStates(t *testing.T) {
	cases := []struct {
		name     string
		provider fakeDBProvider
		code     string
	}{
		{
			name: "pending migrations",
			provider: fakeDBProvider{driver: store.DriverMySQL, status: store.SchemaStatus{
				Driver: "mysql", CurrentVersion: 0, LatestVersion: 1, PendingCount: 1,
				Reason: store.SchemaReasonPending, Message: "pending migrations; run `master migrate`",
			}},
			code: "MIGRATION_REQUIRED",
		},
		{
			name: "checksum mismatch",
			provider: fakeDBProvider{driver: store.DriverPostgres, status: store.SchemaStatus{
				Driver: "postgres", CurrentVersion: 1, LatestVersion: 1, AppliedCount: 1,
				Reason: store.SchemaReasonChecksumMismatch, Message: "checksum differs",
			}},
			code: "SCHEMA_INCOMPATIBLE",
		},
		{
			name: "dirty migration",
			provider: fakeDBProvider{driver: store.DriverMySQL, status: store.SchemaStatus{
				Driver: "mysql", CurrentVersion: 1, LatestVersion: 1, AppliedCount: 1,
				Reason: store.SchemaReasonDirty, Message: "migration 0002 running",
			}},
			code: "SCHEMA_INCOMPATIBLE",
		},
		{
			name:     "database error",
			provider: fakeDBProvider{driver: store.DriverMySQL, err: errors.New("connection refused: postgres://user:secret@host/db")},
			code:     "DATABASE_UNAVAILABLE",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := NewStatusService("worker", "v", tc.provider, nil)
			r := newStatusRouter(t, svc, nil)
			rec, env, _ := doJSON(t, r, http.MethodGet, "/readyz", nil)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("status = %d, want 503", rec.Code)
			}
			if env.Error == nil || env.Error.Code != tc.code {
				t.Fatalf("error = %+v, want code %s", env.Error, tc.code)
			}
			if strings.Contains(rec.Body.String(), "secret") {
				t.Fatalf("error leaked raw driver error: %s", rec.Body.String())
			}
		})
	}
}

func TestSystemStatusRequiresGuardAndRedacts(t *testing.T) {
	started := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	svc := NewStatusService("all", "test-version", fakeDBProvider{driver: store.DriverMySQL, status: readySchema()}, map[string]bool{"discovery": true, "monitoring": false})
	svc.StartedAt = started
	svc.Clock = func() time.Time { return started.Add(90 * time.Second) }

	// Default guard denies all.
	rDenied := newStatusRouter(t, svc, nil)
	rec, env, _ := doJSON(t, rDenied, http.MethodGet, "/api/v1/system/status", nil)
	if rec.Code != http.StatusUnauthorized || env.Error == nil || env.Error.Code != "UNAUTHENTICATED" {
		t.Fatalf("default guard = %d %+v", rec.Code, env)
	}

	r := newStatusRouter(t, svc, allowGuard("admin"))
	rec, env, _ = doJSON(t, r, http.MethodGet, "/api/v1/system/status", map[string]string{"X-Test-Role": "dba"})
	if rec.Code != http.StatusForbidden || env.Error == nil || env.Error.Code != "FORBIDDEN" {
		t.Fatalf("non-admin guard = %d %+v", rec.Code, env)
	}

	rec, env, raw := doJSON(t, r, http.MethodGet, "/api/v1/system/status", map[string]string{"X-Test-Role": "admin"})
	if rec.Code != http.StatusOK || env.Error != nil {
		t.Fatalf("admin status = %d %+v body=%s", rec.Code, env, rec.Body.String())
	}
	data := raw["data"].(map[string]any)
	if data["role"] != "all" || data["ready"] != true || data["version"] != "test-version" {
		t.Fatalf("status data = %#v", data)
	}
	roles := data["roles"].([]any)
	if len(roles) != 4 {
		t.Fatalf("all role should list 4 components, got %v", roles)
	}
	if data["uptime_seconds"].(float64) != 90 {
		t.Fatalf("uptime = %v", data["uptime_seconds"])
	}
	features := data["features"].(map[string]any)
	if features["discovery"] != true || features["monitoring"] != false {
		t.Fatalf("features = %#v", features)
	}
	body := rec.Body.String()
	for _, forbidden := range []string{"dsn", "password", "user:pass", "127.0.0.1:3306"} {
		if strings.Contains(strings.ToLower(body), forbidden) {
			t.Fatalf("system status leaked %q: %s", forbidden, body)
		}
	}
	// The compatibility alias behaves the same.
	rec2, env2, _ := doJSON(t, r, http.MethodGet, "/system/status", map[string]string{"X-Test-Role": "admin"})
	if rec2.Code != http.StatusOK || env2.Error != nil {
		t.Fatalf("alias status = %d %+v", rec2.Code, env2)
	}
}

func TestRequestIDPassthroughAndNotFoundEnvelope(t *testing.T) {
	svc := NewStatusService("api", "v", fakeDBProvider{driver: store.DriverMySQL, status: readySchema()}, nil)
	r := newStatusRouter(t, svc, nil)
	rec, env, _ := doJSON(t, r, http.MethodGet, "/livez", map[string]string{"X-Request-ID": "req-custom-1"})
	if env.RequestID != "req-custom-1" || rec.Header().Get("X-Request-ID") != "req-custom-1" {
		t.Fatalf("request id passthrough failed: %q", env.RequestID)
	}
	// Invalid IDs are replaced.
	rec, env, _ = doJSON(t, r, http.MethodGet, "/livez", map[string]string{"X-Request-ID": "bad id with spaces"})
	if env.RequestID == "bad id with spaces" || !strings.HasPrefix(env.RequestID, "req-") {
		t.Fatalf("invalid request id accepted: %q", env.RequestID)
	}
	rec, env, _ = doJSON(t, r, http.MethodGet, "/nope", nil)
	if rec.Code != http.StatusNotFound || env.Error == nil || env.Error.Code != "NOT_FOUND" || env.RequestID == "" {
		t.Fatalf("404 response = %d %+v", rec.Code, env)
	}
}
