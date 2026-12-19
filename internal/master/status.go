package master

import (
	"context"
	"database/sql"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"dux/internal/domain/access"
	"dux/internal/store"
)

// ActionSystemStatusRead is re-exported for callers wiring the status route.
const ActionSystemStatusRead = access.ActionSystemStatusRead

// DBProvider resolves a healthy metadata database handle.
type DBProvider interface {
	Driver() store.Driver
	Resolve(ctx context.Context) (*sql.DB, error)
}

// DatabaseProvider reports database reachability and migration compatibility.
// *store.Manager implements it.
type DatabaseProvider interface {
	DBProvider
	Inspect(ctx context.Context) (store.SchemaStatus, error)
}

// StatusService exposes /livez, /readyz and the protected /system/status
// endpoint without ever exposing connection strings or credentials.
type StatusService struct {
	Role              string
	ActiveRoles       []string
	Version           string
	StartedAt         time.Time
	Features          map[string]bool
	DB                DatabaseProvider
	Clock             func() time.Time
	ReadyCheckTimeout time.Duration
}

// NewStatusService builds a status service with safe defaults.
func NewStatusService(role, version string, db DatabaseProvider, features map[string]bool) *StatusService {
	return &StatusService{
		Role:              role,
		ActiveRoles:       RolesFor(role),
		Version:           version,
		StartedAt:         time.Now().UTC(),
		Features:          features,
		DB:                db,
		Clock:             time.Now,
		ReadyCheckTimeout: 2 * time.Second,
	}
}

// RolesFor expands a configured role into the components active in that mode.
func RolesFor(role string) []string {
	if role == "all" {
		return []string{"api", "controller", "worker", "gateway"}
	}
	if role == "" {
		return nil
	}
	return []string{role}
}

// DependencyStatus is the redacted dependency view.
type DependencyStatus struct {
	Status     string              `json:"status"`
	Driver     string              `json:"driver,omitempty"`
	Migrations *store.SchemaStatus `json:"migrations,omitempty"`
}

type readinessReport struct {
	Ready        bool                        `json:"ready"`
	Role         string                      `json:"role"`
	Roles        []string                    `json:"roles"`
	Dependencies map[string]DependencyStatus `json:"dependencies"`
	Migrations   store.SchemaStatus          `json:"migrations"`
	Error        *APIError
}

// SystemStatusView is the protected admin payload.
type SystemStatusView struct {
	Version       string                      `json:"version"`
	Role          string                      `json:"role"`
	Roles         []string                    `json:"roles"`
	StartedAt     string                      `json:"started_at"`
	UptimeSeconds int64                       `json:"uptime_seconds"`
	Ready         bool                        `json:"ready"`
	Features      map[string]bool             `json:"features"`
	Dependencies  map[string]DependencyStatus `json:"dependencies"`
	Migrations    store.SchemaStatus          `json:"migrations"`
}

func (s *StatusService) now() time.Time {
	if s.Clock != nil {
		return s.Clock()
	}
	return time.Now()
}

func (s *StatusService) timeout() time.Duration {
	if s.ReadyCheckTimeout > 0 {
		return s.ReadyCheckTimeout
	}
	return 2 * time.Second
}

func (s *StatusService) checkReady(ctx context.Context) readinessReport {
	report := readinessReport{
		Role:         s.Role,
		Roles:        append([]string(nil), s.ActiveRoles...),
		Dependencies: map[string]DependencyStatus{},
		Migrations:   store.SchemaStatus{Reason: store.SchemaReasonUnavailable, Message: "database unavailable"},
	}
	checkCtx, cancel := context.WithTimeout(ctx, s.timeout())
	defer cancel()

	if s.DB == nil {
		report.Dependencies["database"] = DependencyStatus{Status: "unavailable"}
		report.Error = &APIError{
			Code:      "DATABASE_UNAVAILABLE",
			Message:   "metadata database is unavailable",
			Retryable: true,
		}
		return report
	}
	driver := s.DB.Driver()
	report.Dependencies["database"] = DependencyStatus{Status: "unavailable", Driver: string(driver)}
	schema, err := s.DB.Inspect(checkCtx)
	if err != nil {
		schema = store.SchemaStatus{
			Driver:  string(driver),
			Reason:  store.SchemaReasonUnavailable,
			Message: "database unavailable",
		}
		report.Migrations = schema
		report.Error = &APIError{
			Code:      "DATABASE_UNAVAILABLE",
			Message:   "metadata database is unavailable",
			Retryable: true,
		}
		return report
	}
	report.Migrations = schema
	report.Dependencies["database"] = DependencyStatus{
		Status:     "ok",
		Driver:     string(driver),
		Migrations: &schema,
	}
	if !schema.Compatible {
		code := "SCHEMA_INCOMPATIBLE"
		if schema.Reason == store.SchemaReasonPending {
			code = "MIGRATION_REQUIRED"
		}
		report.Error = &APIError{
			Code:      code,
			Message:   "metadata schema is not compatible with this binary",
			Fields:    map[string]string{"migrations": schema.Message},
			Retryable: false,
		}
		// The dependency itself is reachable; keep the migration detail in
		// the dependencies/error fields only.
		return report
	}
	report.Ready = true
	return report
}

// Livez only reports that the process is alive.
func (s *StatusService) Livez(c *gin.Context) {
	RespondOK(c, http.StatusOK, gin.H{
		"status":  "alive",
		"role":    s.Role,
		"version": s.Version,
	})
}

// Readyz reports whether this role's required dependencies are ready.
func (s *StatusService) Readyz(c *gin.Context) {
	report := s.checkReady(c.Request.Context())
	if !report.Ready {
		err := report.Error
		if err == nil {
			err = &APIError{Code: "NOT_READY", Message: "service is not ready", Retryable: true}
		}
		RespondError(c, http.StatusServiceUnavailable, err.Code, err.Message, err.Fields, err.Retryable)
		return
	}
	RespondOK(c, http.StatusOK, gin.H{
		"ready":        true,
		"role":         report.Role,
		"roles":        report.Roles,
		"dependencies": report.Dependencies,
		"migrations":   report.Migrations,
	})
}

// SystemStatus returns redacted role, feature and dependency state to an
// authorized administrator.
func (s *StatusService) SystemStatus(c *gin.Context) {
	report := s.checkReady(c.Request.Context())
	now := s.now().UTC()
	uptime := int64(now.Sub(s.StartedAt).Seconds())
	if uptime < 0 {
		uptime = 0
	}
	features := make(map[string]bool, len(s.Features))
	for k, v := range s.Features {
		features[k] = v
	}
	RespondOK(c, http.StatusOK, SystemStatusView{
		Version:       s.Version,
		Role:          s.Role,
		Roles:         report.Roles,
		StartedAt:     s.StartedAt.UTC().Format(time.RFC3339),
		UptimeSeconds: uptime,
		Ready:         report.Ready,
		Features:      features,
		Dependencies:  report.Dependencies,
		Migrations:    report.Migrations,
	})
}

// RegisterStatusRoutes wires liveness, readiness and the protected status
// endpoint onto the router. guard, if nil, denies all access to the protected
// endpoint (fail closed until authentication is configured).
func (s *StatusService) RegisterStatusRoutes(r *gin.Engine, guard Guard) {
	if guard == nil {
		guard = DenyAllGuard()
	}
	r.GET("/livez", s.Livez)
	r.GET("/readyz", s.Readyz)
	r.GET("/api/v1/system/status", guard(ActionSystemStatusRead), s.SystemStatus)
	// Compatibility alias used by the BE-01 plan wording.
	r.GET("/system/status", guard(ActionSystemStatusRead), s.SystemStatus)
}

// SortedFeatureKeys is a helper used by tests and logs.
func SortedFeatureKeys(m map[string]bool) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// NormalizeFeatures copies a feature map, applying safe defaults for nil.
func NormalizeFeatures(in map[string]bool) map[string]bool {
	out := make(map[string]bool, len(in))
	for k, v := range in {
		if strings.TrimSpace(k) == "" {
			continue
		}
		out[k] = v
	}
	return out
}
