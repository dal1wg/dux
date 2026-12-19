package minion

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Journal errors.
var (
	ErrDiskFull           = errors.New("minion journal: disk full or write failed")
	ErrJournalUnavailable = errors.New("minion journal: unavailable")
	ErrDigestMismatch     = errors.New("minion journal: job id reused with a different params digest")
	ErrJournalNotFound    = errors.New("minion journal: record not found")
)

// Journal states.
const (
	JournalStateRunning   = "running"
	JournalStateSucceeded = "succeeded"
	JournalStateFailed    = "failed"
	JournalStateUnknown   = "unknown"
)

// JournalRecord is one persisted job deduplication/result row.
type JournalRecord struct {
	JobID          string
	ParamsDigest   string
	Attempt        uint32
	ActionClass    string
	State          string
	ResultID       string
	Outcome        string
	ErrorCode      string
	EvidenceDigest string
	Payload        []byte
	Acked          bool
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// Terminal reports whether the record has a final outcome.
func (r JournalRecord) Terminal() bool {
	return r.State == JournalStateSucceeded || r.State == JournalStateFailed || r.State == JournalStateUnknown
}

// JobJournal is the persistence contract for the minion executor.
type JobJournal interface {
	Begin(ctx context.Context, jobID string, attempt uint32, digest, actionClass string, now time.Time) (*JournalRecord, bool, error)
	Complete(ctx context.Context, jobID, resultID, outcome, errorCode, evidenceDigest string, payload []byte, now time.Time) error
	Ack(ctx context.Context, resultID string, now time.Time) (bool, error)
	Pending(ctx context.Context) ([]JournalRecord, error)
	Get(ctx context.Context, jobID string) (*JournalRecord, error)
}

// Journal is the SQLite-backed local deduplication and receipt store.
type Journal struct {
	db   *sql.DB
	path string
}

// OpenJournal opens (and initializes) a local SQLite journal file.
func OpenJournal(path string) (*Journal, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("%w: empty state path", ErrJournalUnavailable)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrJournalUnavailable, err)
	}
	// SQLite is a single-writer store; keep the pool small and predictable.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		_ = db.Close()
		return nil, wrapJournalError(err)
	}
	schema := `CREATE TABLE IF NOT EXISTS job_journal (
		job_id TEXT PRIMARY KEY,
		params_digest TEXT NOT NULL,
		attempt INTEGER NOT NULL,
		action_class TEXT NOT NULL,
		state TEXT NOT NULL,
		result_id TEXT NOT NULL,
		outcome TEXT NOT NULL,
		error_code TEXT NOT NULL,
		evidence_digest TEXT NOT NULL,
		payload BLOB,
		acked INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_job_journal_result ON job_journal (result_id);
	CREATE INDEX IF NOT EXISTS idx_job_journal_acked ON job_journal (acked, updated_at);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, wrapJournalError(err)
	}
	return &Journal{db: db, path: path}, nil
}

// Close closes the journal database.
func (j *Journal) Close() error {
	if j == nil || j.db == nil {
		return nil
	}
	return j.db.Close()
}

func wrapJournalError(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "full") || strings.Contains(msg, "sqlite_full") || strings.Contains(msg, "disk i/o") {
		return fmt.Errorf("%w: %v", ErrDiskFull, err)
	}
	return fmt.Errorf("%w: %v", ErrJournalUnavailable, err)
}

func micro(t time.Time) int64 {
	return t.UTC().UnixMicro()
}

// Begin atomically records a job before execution and decides whether it may
// execute. Duplicate job IDs with the same digest return the existing terminal
// result; different digests are rejected. Crashed read-only jobs may recompute;
// crashed write jobs become unknown and are never re-executed blindly.
func (j *Journal) Begin(ctx context.Context, jobID string, attempt uint32, digest, actionClass string, now time.Time) (*JournalRecord, bool, error) {
	if strings.TrimSpace(jobID) == "" || strings.TrimSpace(digest) == "" {
		return nil, false, fmt.Errorf("%w: job id and digest are required", ErrJournalUnavailable)
	}
	tx, err := j.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, wrapJournalError(err)
	}
	defer func() { _ = tx.Rollback() }()
	rec, err := scanJournalRow(tx.QueryRowContext(ctx, `SELECT job_id, params_digest, attempt, action_class, state, result_id, outcome, error_code, evidence_digest, payload, acked, created_at, updated_at FROM job_journal WHERE job_id = ?`, jobID))
	if err == nil {
		if rec.ParamsDigest != digest {
			return nil, false, ErrDigestMismatch
		}
		if rec.Terminal() {
			return rec, false, nil
		}
		if actionClass == "read" {
			if _, err := tx.ExecContext(ctx, `UPDATE job_journal SET state = ?, attempt = ?, updated_at = ? WHERE job_id = ?`, JournalStateRunning, int64(attempt), micro(now), jobID); err != nil {
				return nil, false, wrapJournalError(err)
			}
			rec.State = JournalStateRunning
			rec.Attempt = attempt
			rec.UpdatedAt = now.UTC()
			if err := tx.Commit(); err != nil {
				return nil, false, wrapJournalError(err)
			}
			return rec, true, nil
		}
		// Crash/timeout during a write-class action: unknown until manual review.
		if _, err := tx.ExecContext(ctx, `UPDATE job_journal SET state = ?, outcome = ?, error_code = ?, updated_at = ? WHERE job_id = ?`, JournalStateUnknown, JournalStateUnknown, "UNKNOWN_AFTER_CRASH", micro(now), jobID); err != nil {
			return nil, false, wrapJournalError(err)
		}
		rec.State = JournalStateUnknown
		rec.Outcome = JournalStateUnknown
		rec.ErrorCode = "UNKNOWN_AFTER_CRASH"
		rec.UpdatedAt = now.UTC()
		if err := tx.Commit(); err != nil {
			return nil, false, wrapJournalError(err)
		}
		return rec, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, false, wrapJournalError(err)
	}
	if actionClass == "" {
		actionClass = "read"
	}
	ts := micro(now)
	res, err := tx.ExecContext(ctx, `INSERT INTO job_journal (job_id, params_digest, attempt, action_class, state, result_id, outcome, error_code, evidence_digest, payload, acked, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, '', '', '', '', NULL, 0, ?, ?)`, jobID, digest, int64(attempt), actionClass, JournalStateRunning, ts, ts)
	if err != nil {
		if isSQLiteBusyOrUnique(err) {
			// Concurrent duplicate: roll back and read the winner.
			_ = tx.Rollback()
			existing, getErr := j.Get(ctx, jobID)
			if getErr != nil {
				return nil, false, wrapJournalError(err)
			}
			if existing.ParamsDigest != digest {
				return nil, false, ErrDigestMismatch
			}
			if existing.Terminal() {
				return existing, false, nil
			}
			return existing, false, nil
		}
		return nil, false, wrapJournalError(err)
	}
	_ = res
	if err := tx.Commit(); err != nil {
		return nil, false, wrapJournalError(err)
	}
	rec = &JournalRecord{
		JobID:        jobID,
		ParamsDigest: digest,
		Attempt:      attempt,
		ActionClass:  actionClass,
		State:        JournalStateRunning,
		CreatedAt:    now.UTC(),
		UpdatedAt:    now.UTC(),
	}
	return rec, true, nil
}

func isSQLiteBusyOrUnique(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "constraint") || strings.Contains(msg, "busy") || strings.Contains(msg, "locked")
}

// Complete stores the final result for a job. The payload is retained until
// the gateway acknowledges the receipt.
func (j *Journal) Complete(ctx context.Context, jobID, resultID, outcome, errorCode, evidenceDigest string, payload []byte, now time.Time) error {
	if outcome == "" {
		outcome = JournalStateFailed
	}
	var payloadArg any
	if len(payload) > 0 {
		payloadArg = payload
	}
	res, err := j.db.ExecContext(ctx, `UPDATE job_journal SET state = ?, result_id = ?, outcome = ?, error_code = ?, evidence_digest = ?, payload = ?, updated_at = ? WHERE job_id = ?`,
		outcome, resultID, outcome, errorCode, evidenceDigest, payloadArg, micro(now), jobID)
	if err != nil {
		return wrapJournalError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return wrapJournalError(err)
	}
	if n != 1 {
		return fmt.Errorf("%w: job %s", ErrJournalNotFound, jobID)
	}
	return nil
}

// Ack marks a result acknowledged and clears its sensitive payload while
// keeping the deduplication digest and outcome.
func (j *Journal) Ack(ctx context.Context, resultID string, now time.Time) (bool, error) {
	if resultID == "" {
		return false, nil
	}
	res, err := j.db.ExecContext(ctx, `UPDATE job_journal SET acked = 1, payload = NULL, updated_at = ? WHERE result_id = ? AND acked = 0`, micro(now), resultID)
	if err != nil {
		return false, wrapJournalError(err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, wrapJournalError(err)
	}
	return n > 0, nil
}

// Pending returns unacknowledged results for reconnect receipt replay.
func (j *Journal) Pending(ctx context.Context) ([]JournalRecord, error) {
	rows, err := j.db.QueryContext(ctx, `SELECT job_id, params_digest, attempt, action_class, state, result_id, outcome, error_code, evidence_digest, payload, acked, created_at, updated_at
		FROM job_journal WHERE acked = 0 AND result_id <> '' ORDER BY updated_at ASC LIMIT 100`)
	if err != nil {
		return nil, wrapJournalError(err)
	}
	defer rows.Close()
	var out []JournalRecord
	for rows.Next() {
		rec, err := scanJournalRow(rows)
		if err != nil {
			return nil, wrapJournalError(err)
		}
		out = append(out, *rec)
	}
	if err := rows.Err(); err != nil {
		return nil, wrapJournalError(err)
	}
	return out, nil
}

// Get loads a single journal record.
func (j *Journal) Get(ctx context.Context, jobID string) (*JournalRecord, error) {
	rec, err := scanJournalRow(j.db.QueryRowContext(ctx, `SELECT job_id, params_digest, attempt, action_class, state, result_id, outcome, error_code, evidence_digest, payload, acked, created_at, updated_at FROM job_journal WHERE job_id = ?`, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrJournalNotFound
	}
	if err != nil {
		return nil, wrapJournalError(err)
	}
	return rec, nil
}

type journalScanner interface {
	Scan(dest ...any) error
}

func scanJournalRow(row journalScanner) (*JournalRecord, error) {
	var (
		rec       JournalRecord
		attempt   int64
		acked     int
		createdAt int64
		updatedAt int64
		payload   []byte
	)
	if err := row.Scan(&rec.JobID, &rec.ParamsDigest, &attempt, &rec.ActionClass, &rec.State, &rec.ResultID, &rec.Outcome, &rec.ErrorCode, &rec.EvidenceDigest, &payload, &acked, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	if payload != nil {
		rec.Payload = append([]byte(nil), payload...)
	}
	rec.Attempt = uint32(attempt)
	rec.Acked = acked != 0
	rec.CreatedAt = time.UnixMicro(createdAt).UTC()
	rec.UpdatedAt = time.UnixMicro(updatedAt).UTC()
	return &rec, nil
}
