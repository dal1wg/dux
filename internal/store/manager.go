package store

import (
	"context"
	"database/sql"
	"errors"
	"sync"
)

// Manager lazily opens and re-opens the metadata database so that a control
// plane process can start before its database is reachable and report 503 on
// readiness until it recovers.
type Manager struct {
	cfg Config

	mu    sync.Mutex
	db    *sql.DB
	last  error
	clock func()
}

// NewManager creates a lazy database manager. cfg is validated on first use.
func NewManager(cfg Config) *Manager {
	return &Manager{cfg: cfg}
}

// Resolve returns a healthy database handle, opening or re-opening the
// connection pool when needed. It pings the pool so callers observe outages.
func (m *Manager) Resolve(ctx context.Context) (*sql.DB, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.db != nil {
		if err := m.db.PingContext(ctx); err == nil {
			m.last = nil
			return m.db, nil
		}
		_ = m.db.Close()
		m.db = nil
	}
	db, err := Open(ctx, m.cfg)
	if err != nil {
		m.last = err
		return nil, err
	}
	m.db = db
	m.last = nil
	return db, nil
}

// Close releases any open pool.
func (m *Manager) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.db == nil {
		return nil
	}
	err := m.db.Close()
	m.db = nil
	return err
}

// LastError returns the most recent open error, if any.
func (m *Manager) LastError() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.last
}

// Driver returns the configured driver name.
func (m *Manager) Driver() Driver { return m.cfg.Driver }

// Inspect resolves a healthy database and returns its schema snapshot. A
// resolve failure is surfaced as an error plus an "unavailable" SchemaStatus.
func (m *Manager) Inspect(ctx context.Context) (SchemaStatus, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	driver := m.Driver()
	db, err := m.Resolve(ctx)
	if err != nil {
		return SchemaStatus{
			Driver:  string(driver),
			Reason:  SchemaReasonUnavailable,
			Message: "database unavailable",
		}, err
	}
	status := InspectSchema(ctx, db, driver)
	if status.Reason == SchemaReasonUnavailable {
		return status, ErrUnavailable
	}
	return status, nil
}

// ErrNoDatabase is returned by status codes when no manager is configured.
var ErrNoDatabase = errors.New("store: no database manager configured")
