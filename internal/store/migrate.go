package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"dux/migrations"
)

// Sentinel errors for schema migration state. Callers (readiness, migrate
// command, integration tests) use errors.Is to classify failures.
var (
	ErrMigrationRequired = errors.New("store: schema migrations are not applied")
	ErrDirtyMigration    = errors.New("store: an unfinished migration is recorded (dirty schema)")
	ErrChecksumMismatch  = errors.New("store: applied migration checksum does not match binary")
	ErrSchemaTooNew      = errors.New("store: database schema version is newer than this binary")
	ErrMigrationOrder    = errors.New("store: applied migrations are not a contiguous prefix of embedded migrations")
	ErrMigrationLocked   = errors.New("store: another migration process holds the schema lock")
	ErrMigrationFailed   = errors.New("store: migration failed")
)

const (
	migrationStatusRunning = "running"
	migrationStatusApplied = "applied"

	mysqlMigrationLockName  = "dux_schema_migrations"
	postgresMigrationLockID = int64(202612170001)
)

var migrationFilePattern = regexp.MustCompile(`^([0-9]{4})_([a-z0-9_]+)\.sql$`)

// Migration is one embedded schema migration for a single dialect.
type Migration struct {
	Version  int
	Name     string
	File     string
	Checksum string
	SQL      string
}

// MigrationRecord is a row of schema_migrations.
type MigrationRecord struct {
	Version   int
	Name      string
	Checksum  string
	Status    string
	StartedAt time.Time
	AppliedAt *time.Time
}

// MigrateResult reports the outcome of running pending migrations.
type MigrateResult struct {
	Driver         Driver
	Applied        []int
	CurrentVersion int
	TotalApplied   int
}

// VerifyResult reports a compatible schema state.
type VerifyResult struct {
	CurrentVersion int
	AppliedCount   int
	LatestVersion  int
}

// SchemaStatus is a non-secret, JSON-friendly snapshot used by readiness and
// /system/status reporting.
type SchemaStatus struct {
	Driver         string `json:"driver"`
	CurrentVersion int    `json:"current_version"`
	LatestVersion  int    `json:"latest_version"`
	AppliedCount   int    `json:"applied_count"`
	PendingCount   int    `json:"pending_count"`
	Compatible     bool   `json:"compatible"`
	Reason         string `json:"reason"`
	Message        string `json:"message,omitempty"`
}

// Schema status reason codes.
const (
	SchemaReasonOK               = "ok"
	SchemaReasonPending          = "pending"
	SchemaReasonDirty            = "dirty"
	SchemaReasonChecksumMismatch = "checksum_mismatch"
	SchemaReasonTooNew           = "schema_too_new"
	SchemaReasonOrder            = "migration_order"
	SchemaReasonUnavailable      = "unavailable"
	SchemaReasonError            = "error"
)

// LoadMigrations reads and checksums the embedded migrations for one driver,
// ordered by version.
func LoadMigrations(driver Driver) ([]Migration, error) {
	dir, err := migrationDir(driver)
	if err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(migrations.FS, dir)
	if err != nil {
		return nil, fmt.Errorf("store: read %s migrations: %w", driver, err)
	}
	out := make([]Migration, 0, len(entries))
	seen := map[int]string{}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		m := migrationFilePattern.FindStringSubmatch(entry.Name())
		if m == nil {
			return nil, fmt.Errorf("store: invalid migration filename %q in %s", entry.Name(), dir)
		}
		version, err := strconv.Atoi(m[1])
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("store: invalid migration version in %q", entry.Name())
		}
		if prev, ok := seen[version]; ok {
			return nil, fmt.Errorf("store: duplicate migration version %d (%s and %s)", version, prev, entry.Name())
		}
		seen[version] = entry.Name()

		raw, err := fs.ReadFile(migrations.FS, dir+"/"+entry.Name())
		if err != nil {
			return nil, fmt.Errorf("store: read migration %s/%s: %w", dir, entry.Name(), err)
		}
		sum := sha256.Sum256(raw)
		out = append(out, Migration{
			Version:  version,
			Name:     strings.TrimSuffix(entry.Name(), ".sql"),
			File:     entry.Name(),
			Checksum: hex.EncodeToString(sum[:]),
			SQL:      string(raw),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

// CheckMigrationParity verifies MySQL and PostgreSQL carry identical logical
// migrations (same versions and file names).
func CheckMigrationParity() error {
	mysqlMigrations, err := LoadMigrations(DriverMySQL)
	if err != nil {
		return err
	}
	pgMigrations, err := LoadMigrations(DriverPostgres)
	if err != nil {
		return err
	}
	if len(mysqlMigrations) != len(pgMigrations) {
		return fmt.Errorf("store: migration count differs: mysql=%d postgres=%d", len(mysqlMigrations), len(pgMigrations))
	}
	for i := range mysqlMigrations {
		if mysqlMigrations[i].Version != pgMigrations[i].Version || mysqlMigrations[i].Name != pgMigrations[i].Name {
			return fmt.Errorf("store: migration mismatch at index %d: mysql=%d/%s postgres=%d/%s",
				i, mysqlMigrations[i].Version, mysqlMigrations[i].Name, pgMigrations[i].Version, pgMigrations[i].Name)
		}
	}
	return nil
}

func migrationDir(driver Driver) (string, error) {
	switch driver {
	case DriverMySQL:
		return "mysql", nil
	case DriverPostgres:
		return "postgres", nil
	default:
		return "", fmt.Errorf("%w: %q", ErrUnsupportedDriver, driver)
	}
}

// Migrate applies all pending embedded migrations under a database-held
// migration lock. Each migration is recorded as running before its DDL runs
// and marked applied afterwards; a failure leaves the running row in place so
// subsequent runs refuse to continue until an operator inspects the schema.
func Migrate(ctx context.Context, db *sql.DB, driver Driver) (MigrateResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	res := MigrateResult{Driver: driver}
	if db == nil {
		return res, fmt.Errorf("%w: nil database handle", ErrUnavailable)
	}
	migrationsList, err := LoadMigrations(driver)
	if err != nil {
		return res, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return res, fmt.Errorf("%w: acquire connection: %v", ErrUnavailable, err)
	}
	defer conn.Close()

	unlock, err := acquireMigrationLock(ctx, conn, driver)
	if err != nil {
		return res, err
	}
	defer unlock()

	if err := ensureMigrationsTable(ctx, conn, driver); err != nil {
		return res, err
	}

	records, err := loadMigrationRecords(ctx, conn, driver)
	if err != nil {
		return res, err
	}
	appliedSet, err := validateRecords(driver, migrationsList, records)
	if err != nil {
		return res, err
	}

	for _, m := range migrationsList {
		if appliedSet[m.Version] {
			continue
		}
		if err := applyMigration(ctx, conn, driver, m); err != nil {
			return res, err
		}
		res.Applied = append(res.Applied, m.Version)
		res.CurrentVersion = m.Version
		res.TotalApplied++
	}
	if res.CurrentVersion == 0 && len(records) > 0 {
		res.CurrentVersion = records[len(records)-1].Version
	}
	res.TotalApplied += len(records)
	return res, nil
}

// applyMigration records the migration as running, executes its statements and
// marks it applied. On error the running record is deliberately retained.
func applyMigration(ctx context.Context, conn *sql.Conn, driver Driver, m Migration) error {
	startedAt := time.Now().UTC().Truncate(time.Microsecond)
	insertSQL := fmt.Sprintf(
		"INSERT INTO schema_migrations (version, name, checksum, status, started_at, applied_at) VALUES (%s, %s, %s, %s, %s, NULL)",
		placeholder(driver, 1), placeholder(driver, 2), placeholder(driver, 3), placeholder(driver, 4), placeholder(driver, 5),
	)
	if _, err := conn.ExecContext(ctx, insertSQL, m.Version, m.Name, m.Checksum, migrationStatusRunning, startedAt); err != nil {
		return fmt.Errorf("%w: record migration %04d_%s as running: %v", ErrMigrationFailed, m.Version, m.Name, err)
	}

	statements := SplitStatements(m.SQL)
	execErr := func() error {
		if driver == DriverPostgres {
			tx, err := conn.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			for i, stmt := range statements {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					_ = tx.Rollback()
					return fmt.Errorf("statement %d: %w", i+1, err)
				}
			}
			if err := tx.Commit(); err != nil {
				_ = tx.Rollback()
				return fmt.Errorf("commit: %w", err)
			}
			return nil
		}
		// MySQL DDL may implicitly commit; run statement by statement and
		// leave the running record for operator inspection on failure.
		for i, stmt := range statements {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("statement %d: %w", i+1, err)
			}
		}
		return nil
	}()
	if execErr != nil {
		return fmt.Errorf("%w: apply migration %04d_%s: %v (running record retained; inspect schema before repairing)",
			ErrMigrationFailed, m.Version, m.Name, execErr)
	}

	appliedAt := time.Now().UTC().Truncate(time.Microsecond)
	updateSQL := fmt.Sprintf(
		"UPDATE schema_migrations SET status = %s, applied_at = %s WHERE version = %s AND status = %s",
		placeholder(driver, 1), placeholder(driver, 2), placeholder(driver, 3), placeholder(driver, 4),
	)
	result, err := conn.ExecContext(ctx, updateSQL, migrationStatusApplied, appliedAt, m.Version, migrationStatusRunning)
	if err != nil {
		return fmt.Errorf("%w: mark migration %04d_%s applied: %v", ErrMigrationFailed, m.Version, m.Name, err)
	}
	affected, err := result.RowsAffected()
	if err != nil || affected != 1 {
		return fmt.Errorf("%w: mark migration %04d_%s applied: expected 1 row, got %d (%v)", ErrMigrationFailed, m.Version, m.Name, affected, err)
	}
	return nil
}

// VerifyMigrations ensures the schema is exactly compatible with the embedded
// migrations: every embedded migration applied, no dirty rows, no checksum or
// name drift, and no unknown newer versions.
func VerifyMigrations(ctx context.Context, db *sql.DB, driver Driver) (VerifyResult, error) {
	var res VerifyResult
	if ctx == nil {
		ctx = context.Background()
	}
	if db == nil {
		return res, fmt.Errorf("%w: nil database handle", ErrUnavailable)
	}
	migrationsList, err := LoadMigrations(driver)
	if err != nil {
		return res, err
	}
	if len(migrationsList) > 0 {
		res.LatestVersion = migrationsList[len(migrationsList)-1].Version
	}
	records, err := loadMigrationRecords(ctx, db, driver)
	if err != nil {
		return res, err
	}
	appliedSet, err := validateRecords(driver, migrationsList, records)
	if err != nil {
		return res, err
	}
	for _, m := range migrationsList {
		if !appliedSet[m.Version] {
			return res, fmt.Errorf("%w: migration %04d_%s has not been applied; run `master migrate`", ErrMigrationRequired, m.Version, m.Name)
		}
	}
	if len(records) > 0 {
		res.CurrentVersion = records[len(records)-1].Version
	}
	res.AppliedCount = len(records)
	return res, nil
}

// InspectSchema returns a status snapshot without treating incompatible state
// as an error. It is used by /readyz and /system/status.
func InspectSchema(ctx context.Context, db *sql.DB, driver Driver) SchemaStatus {
	status := SchemaStatus{Driver: string(driver), Reason: SchemaReasonError}
	migrationsList, err := LoadMigrations(driver)
	if err != nil {
		status.Message = err.Error()
		return status
	}
	if len(migrationsList) > 0 {
		status.LatestVersion = migrationsList[len(migrationsList)-1].Version
	}
	if db == nil {
		status.Reason = SchemaReasonUnavailable
		status.PendingCount = len(migrationsList)
		status.Message = "database unavailable"
		return status
	}
	if ctx == nil {
		ctx = context.Background()
	}
	records, err := loadMigrationRecords(ctx, db, driver)
	if err != nil {
		status.PendingCount = len(migrationsList)
		status.Reason = schemaReason(err)
		status.Message = schemaErrorMessage(err)
		return status
	}
	status.AppliedCount = len(records)
	if len(records) > 0 {
		status.CurrentVersion = records[len(records)-1].Version
	}
	appliedSet, err := validateRecords(driver, migrationsList, records)
	if err != nil {
		status.Reason = schemaReason(err)
		status.Message = schemaErrorMessage(err)
		for _, m := range migrationsList {
			if !containsRecord(records, m.Version) {
				status.PendingCount++
			}
		}
		return status
	}
	for _, m := range migrationsList {
		if !appliedSet[m.Version] {
			status.PendingCount++
		}
	}
	if status.PendingCount > 0 {
		status.Reason = SchemaReasonPending
		status.Message = "pending migrations; run `master migrate`"
		return status
	}
	status.Reason = SchemaReasonOK
	status.Compatible = true
	return status
}

func schemaReason(err error) string {
	switch {
	case errors.Is(err, ErrDirtyMigration):
		return SchemaReasonDirty
	case errors.Is(err, ErrChecksumMismatch):
		return SchemaReasonChecksumMismatch
	case errors.Is(err, ErrSchemaTooNew):
		return SchemaReasonTooNew
	case errors.Is(err, ErrMigrationOrder):
		return SchemaReasonOrder
	case errors.Is(err, ErrMigrationRequired):
		return SchemaReasonPending
	case errors.Is(err, ErrUnavailable):
		return SchemaReasonUnavailable
	default:
		return SchemaReasonError
	}
}

func schemaErrorMessage(err error) string {
	switch {
	case errors.Is(err, ErrDirtyMigration):
		return err.Error()
	case errors.Is(err, ErrChecksumMismatch):
		return err.Error()
	case errors.Is(err, ErrSchemaTooNew):
		return err.Error()
	case errors.Is(err, ErrMigrationOrder):
		return err.Error()
	case errors.Is(err, ErrMigrationRequired):
		return "pending migrations; run `master migrate`"
	case errors.Is(err, ErrUnavailable):
		return "database unavailable"
	default:
		return err.Error()
	}
}

func containsRecord(records []MigrationRecord, version int) bool {
	for _, r := range records {
		if r.Version == version {
			return true
		}
	}
	return false
}

// validateRecords checks existing migration rows against embedded migrations
// and returns the set of applied versions. orderErr is returned separately by
// callers that need pending versions; here records must already be a clean
// contiguous prefix to make progress.
func validateRecords(driver Driver, migrationsList []Migration, records []MigrationRecord) (map[int]bool, error) {
	byVersion := make(map[int]Migration, len(migrationsList))
	for _, m := range migrationsList {
		byVersion[m.Version] = m
	}
	applied := map[int]bool{}
	for _, r := range records {
		if r.Status != migrationStatusApplied {
			return nil, fmt.Errorf("%w: migration %04d_%s has status %q", ErrDirtyMigration, r.Version, r.Name, r.Status)
		}
		m, ok := byVersion[r.Version]
		if !ok {
			return nil, fmt.Errorf("%w: database contains migration version %d (%s) not present in this binary", ErrSchemaTooNew, r.Version, r.Name)
		}
		if r.Checksum != m.Checksum {
			return nil, fmt.Errorf("%w: migration %04d_%s checksum differs from embedded file", ErrChecksumMismatch, r.Version, m.Name)
		}
		if r.Name != m.Name {
			return nil, fmt.Errorf("%w: migration %d name %q differs from embedded %q", ErrChecksumMismatch, r.Version, r.Name, m.Name)
		}
		applied[r.Version] = true
	}
	// Records must be a contiguous prefix of the embedded migration list.
	if len(records) > len(migrationsList) {
		return nil, fmt.Errorf("%w: %d applied records but only %d embedded migrations", ErrSchemaTooNew, len(records), len(migrationsList))
	}
	for i, r := range records {
		if r.Version != migrationsList[i].Version {
			return nil, fmt.Errorf("%w: expected version %d at position %d, found %d", ErrMigrationOrder, migrationsList[i].Version, i, r.Version)
		}
	}
	return applied, nil
}

type queryExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func ensureMigrationsTable(ctx context.Context, conn queryExecer, driver Driver) error {
	ddl := `CREATE TABLE IF NOT EXISTS schema_migrations (
    version INT NOT NULL,
    name VARCHAR(191) NOT NULL,
    checksum CHAR(64) NOT NULL,
    status VARCHAR(16) NOT NULL,
    started_at DATETIME(6) NOT NULL,
    applied_at DATETIME(6) NULL,
    PRIMARY KEY (version),
    KEY idx_schema_migrations_status (status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`
	if driver == DriverPostgres {
		ddl = `CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER NOT NULL,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    status TEXT NOT NULL,
    started_at TIMESTAMPTZ(6) NOT NULL,
    applied_at TIMESTAMPTZ(6) NULL,
    PRIMARY KEY (version)
)`
	}
	if _, err := conn.ExecContext(ctx, ddl); err != nil {
		return fmt.Errorf("%w: ensure schema_migrations: %v", ErrMigrationFailed, err)
	}
	return nil
}

func loadMigrationRecords(ctx context.Context, q queryExecer, driver Driver) ([]MigrationRecord, error) {
	rows, err := q.QueryContext(ctx, `SELECT version, name, checksum, status, started_at, applied_at FROM schema_migrations ORDER BY version`)
	if err != nil {
		if isMissingTableError(driver, err) {
			return nil, fmt.Errorf("%w: schema_migrations table is missing; run `master migrate`", ErrMigrationRequired)
		}
		return nil, fmt.Errorf("%w: read schema_migrations: %v", ErrUnavailable, err)
	}
	defer rows.Close()
	var records []MigrationRecord
	for rows.Next() {
		var (
			r         MigrationRecord
			appliedAt sql.NullTime
		)
		if err := rows.Scan(&r.Version, &r.Name, &r.Checksum, &r.Status, &r.StartedAt, &appliedAt); err != nil {
			return nil, fmt.Errorf("%w: scan schema_migrations: %v", ErrUnavailable, err)
		}
		if appliedAt.Valid {
			t := appliedAt.Time.UTC()
			r.AppliedAt = &t
		}
		r.StartedAt = r.StartedAt.UTC()
		records = append(records, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: iterate schema_migrations: %v", ErrUnavailable, err)
	}
	return records, nil
}

func acquireMigrationLock(ctx context.Context, conn *sql.Conn, driver Driver) (func(), error) {
	unlock := func() {}
	switch driver {
	case DriverMySQL:
		var got sql.NullInt64
		if err := conn.QueryRowContext(ctx, "SELECT GET_LOCK(?, ?)", mysqlMigrationLockName, 10).Scan(&got); err != nil {
			return nil, fmt.Errorf("%w: acquire mysql migration lock: %v", ErrUnavailable, err)
		}
		if !got.Valid || got.Int64 != 1 {
			return nil, fmt.Errorf("%w: mysql GET_LOCK(%s) was not granted", ErrMigrationLocked, mysqlMigrationLockName)
		}
		unlock = func() {
			relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = conn.ExecContext(relCtx, "SELECT RELEASE_LOCK(?)", mysqlMigrationLockName)
		}
	case DriverPostgres:
		if _, err := conn.ExecContext(ctx, "SELECT pg_advisory_lock($1)", postgresMigrationLockID); err != nil {
			return nil, fmt.Errorf("%w: acquire postgres migration lock: %v", ErrUnavailable, err)
		}
		unlock = func() {
			relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _ = conn.ExecContext(relCtx, "SELECT pg_advisory_unlock($1)", postgresMigrationLockID)
		}
	default:
		return nil, fmt.Errorf("%w: %q", ErrUnsupportedDriver, driver)
	}
	return unlock, nil
}

func placeholder(driver Driver, n int) string {
	if driver == DriverPostgres {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

// SplitStatements splits a migration file into executable SQL statements. It
// understands single/double/backtick quoting, line and block comments, and
// PostgreSQL dollar-quoted bodies, and strips comments from the output.
func SplitStatements(input string) []string {
	var (
		statements []string
		buf        strings.Builder
	)
	flush := func() {
		stmt := strings.TrimSpace(buf.String())
		buf.Reset()
		if stmt != "" {
			statements = append(statements, stmt)
		}
	}
	n := len(input)
	for i := 0; i < n; {
		c := input[i]
		switch {
		case c == '\'' || c == '"' || c == '`':
			quote := c
			buf.WriteByte(c)
			i++
			for i < n {
				ch := input[i]
				buf.WriteByte(ch)
				i++
				if ch == '\\' && quote == '\'' && i < n {
					// Backslash escape (MySQL); harmless to mirror in Postgres.
					buf.WriteByte(input[i])
					i++
					continue
				}
				if ch == quote {
					if i < n && input[i] == quote {
						buf.WriteByte(input[i])
						i++
						continue
					}
					break
				}
			}
		case c == '-' && i+1 < n && input[i+1] == '-':
			for i < n && input[i] != '\n' {
				i++
			}
		case c == '#':
			for i < n && input[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && input[i+1] == '*':
			i += 2
			for i+1 < n && !(input[i] == '*' && input[i+1] == '/') {
				i++
			}
			if i+1 < n {
				i += 2
			} else {
				i = n
			}
			buf.WriteByte(' ')
		case c == '$':
			if tag, ok := dollarQuoteTag(input, i); ok {
				end := findDollarQuoteEnd(input, i+len(tag), tag)
				if end < 0 {
					// Unterminated dollar quote: keep the remainder as one statement.
					buf.WriteString(input[i:])
					i = n
					continue
				}
				buf.WriteString(input[i : end+len(tag)])
				i = end + len(tag)
				continue
			}
			buf.WriteByte(c)
			i++
		case c == ';':
			flush()
			i++
		default:
			buf.WriteByte(c)
			i++
		}
	}
	flush()
	return statements
}

func dollarQuoteTag(input string, start int) (string, bool) {
	// input[start] == '$'; accept $$ or $tag$ where tag is identifier-like.
	if start+1 >= len(input) {
		return "", false
	}
	if input[start+1] == '$' {
		return "$$", true
	}
	j := start + 1
	if !isIdentStart(input[j]) {
		return "", false
	}
	j++
	for j < len(input) && isIdentPart(input[j]) {
		j++
	}
	if j < len(input) && input[j] == '$' {
		return input[start : j+1], true
	}
	return "", false
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func findDollarQuoteEnd(input string, from int, tag string) int {
	idx := strings.Index(input[from:], tag)
	if idx < 0 {
		return -1
	}
	return from + idx
}

func isMissingTableError(driver Driver, err error) bool {
	msg := strings.ToLower(err.Error())
	switch driver {
	case DriverMySQL:
		return strings.Contains(msg, "error 1146") || strings.Contains(msg, "doesn't exist") || strings.Contains(msg, "does not exist")
	case DriverPostgres:
		// pgx surfaces SQLSTATE 42P01; avoid importing pgconn just for this.
		return strings.Contains(msg, "42p01") || strings.Contains(msg, "does not exist")
	default:
		return false
	}
}
