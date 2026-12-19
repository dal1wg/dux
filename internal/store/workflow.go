package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/google/uuid"
)

// WorkflowTemplate is an immutable published workflow definition.
type WorkflowTemplate struct {
	ID         string
	Version    int
	Name       string
	Definition string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// WorkflowRun is one submitted run of a template version.
type WorkflowRun struct {
	ID                   string
	TemplateID           string
	TemplateVersion      int
	State                string
	ParamsDigest         string
	AllowedPartial       bool
	CreatedBy            string
	RequestID            string
	CreatedAt            time.Time
	UpdatedAt            time.Time
	StartedAt            *time.Time
	CompletedAt          *time.Time
	DeadlineAt           *time.Time
	DiscoveryFinalizedAt *time.Time
}

// StepRun is one step within a run.
type StepRun struct {
	ID             string
	RunID          string
	StepKey        string
	Position       int
	State          string
	NextAt         time.Time
	LeaseOwner     string
	LeaseEpoch     int64
	LeaseExpiresAt *time.Time
	Attempt        int
	CreatedAt      time.Time
	UpdatedAt      time.Time
	StartedAt      *time.Time
	CompletedAt    *time.Time
}

// Job is one target action within a step.
type Job struct {
	ID             string
	RunID          string
	StepID         string
	StepKey        string
	TargetID       string
	TargetType     string
	IDCID          string
	ActionKey      string
	ActionClass    string
	ParamsDigest   string
	ParamsJSON     string
	State          string
	Attempt        int
	LeaseOwner     string
	LeaseEpoch     int64
	LeaseExpiresAt *time.Time
	NextAt         time.Time
	ResultOutcome  string
	ResultID       string
	ErrorCode      string
	EvidenceDigest string
	ResultJSON     string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	DispatchedAt   *time.Time
	CompletedAt    *time.Time
}

// RequestDedup stores idempotency keys for mutating operations.
type RequestDedup struct {
	ActorID       string
	Operation     string
	IdemKey       string
	RequestDigest string
	ResourceType  string
	ResourceID    string
	CreatedAt     time.Time
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// CreateTemplate inserts a workflow template version.
func CreateTemplate(ctx context.Context, q DBTX, driver Driver, t *WorkflowTemplate) error {
	now := time.Now().UTC()
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	if t.UpdatedAt.IsZero() {
		t.UpdatedAt = t.CreatedAt
	}
	t.CreatedAt = normalizeMicro(t.CreatedAt)
	t.UpdatedAt = normalizeMicro(t.UpdatedAt)
	query := Rebind(driver, `INSERT INTO workflow_template (id, version, name, definition, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, t.ID, t.Version, t.Name, t.Definition, t.CreatedAt, t.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: workflow template version already exists", ErrConflict)
		}
		return fmt.Errorf("store: create template: %w", err)
	}
	return nil
}

// GetTemplate loads a template version.
func GetTemplate(ctx context.Context, q DBTX, driver Driver, id string, version int) (*WorkflowTemplate, error) {
	query := Rebind(driver, `SELECT id, version, name, definition, created_at, updated_at FROM workflow_template WHERE id = ? AND version = ?`)
	var t WorkflowTemplate
	err := q.QueryRowContext(ctx, query, id, version).Scan(&t.ID, &t.Version, &t.Name, &t.Definition, &t.CreatedAt, &t.UpdatedAt)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get template: %w", err)
	}
	t.CreatedAt = t.CreatedAt.UTC()
	t.UpdatedAt = t.UpdatedAt.UTC()
	return &t, nil
}

// CreateRun inserts a workflow run.
func CreateRun(ctx context.Context, q DBTX, driver Driver, r *WorkflowRun) error {
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	r.CreatedAt = normalizeMicro(r.CreatedAt)
	r.UpdatedAt = normalizeMicro(r.UpdatedAt)
	var deadlineArg any
	if r.DeadlineAt != nil {
		d := normalizeMicro(*r.DeadlineAt)
		deadlineArg = d
		r.DeadlineAt = &d
	}
	query := Rebind(driver, `INSERT INTO workflow_run (id, template_id, template_version, state, params_digest, allowed_partial, created_by, request_id, created_at, updated_at, started_at, completed_at, deadline_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL, ?)`)
	if _, err := q.ExecContext(ctx, query, r.ID, r.TemplateID, r.TemplateVersion, r.State, r.ParamsDigest, boolInt(r.AllowedPartial), r.CreatedBy, r.RequestID, r.CreatedAt, r.UpdatedAt, deadlineArg); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: run already exists", ErrConflict)
		}
		return fmt.Errorf("store: create run: %w", err)
	}
	return nil
}

const runColumns = `id, template_id, template_version, state, params_digest, allowed_partial, created_by, request_id, created_at, updated_at, started_at, completed_at, deadline_at, discovery_finalized_at`

func scanRun(row rowScanner) (*WorkflowRun, error) {
	var (
		r                    WorkflowRun
		allowedPartial       int
		startedAt            sql.NullTime
		completedAt          sql.NullTime
		deadlineAt           sql.NullTime
		discoveryFinalizedAt sql.NullTime
	)
	if err := row.Scan(&r.ID, &r.TemplateID, &r.TemplateVersion, &r.State, &r.ParamsDigest, &allowedPartial, &r.CreatedBy, &r.RequestID, &r.CreatedAt, &r.UpdatedAt, &startedAt, &completedAt, &deadlineAt, &discoveryFinalizedAt); err != nil {
		return nil, err
	}
	r.AllowedPartial = allowedPartial != 0
	r.CreatedAt = r.CreatedAt.UTC()
	r.UpdatedAt = r.UpdatedAt.UTC()
	if startedAt.Valid {
		t := startedAt.Time.UTC()
		r.StartedAt = &t
	}
	if completedAt.Valid {
		t := completedAt.Time.UTC()
		r.CompletedAt = &t
	}
	if discoveryFinalizedAt.Valid {
		t := discoveryFinalizedAt.Time.UTC()
		r.DiscoveryFinalizedAt = &t
	}
	if deadlineAt.Valid {
		t := deadlineAt.Time.UTC()
		r.DeadlineAt = &t
	}
	return &r, nil
}

// GetRun loads a workflow run.
func GetRun(ctx context.Context, q DBTX, driver Driver, id string) (*WorkflowRun, error) {
	query := Rebind(driver, `SELECT `+runColumns+` FROM workflow_run WHERE id = ?`)
	r, err := scanRun(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get run: %w", err)
	}
	return r, nil
}

// GetRunForUpdate locks a workflow run row inside a transaction.
func GetRunForUpdate(ctx context.Context, q DBTX, driver Driver, id string) (*WorkflowRun, error) {
	query := Rebind(driver, `SELECT `+runColumns+` FROM workflow_run WHERE id = ? FOR UPDATE`)
	r, err := scanRun(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: lock run: %w", err)
	}
	return r, nil
}

// CreateStep inserts a step run.
func CreateStep(ctx context.Context, q DBTX, driver Driver, s *StepRun) error {
	if s.ID == "" {
		s.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = s.CreatedAt
	}
	if s.NextAt.IsZero() {
		s.NextAt = s.CreatedAt
	}
	s.CreatedAt = normalizeMicro(s.CreatedAt)
	s.UpdatedAt = normalizeMicro(s.UpdatedAt)
	s.NextAt = normalizeMicro(s.NextAt)
	query := Rebind(driver, `INSERT INTO step_run (id, run_id, step_key, position, state, next_at, lease_owner, lease_epoch, lease_expires_at, attempt, created_at, updated_at, started_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, '', 0, NULL, 0, ?, ?, NULL, NULL)`)
	if _, err := q.ExecContext(ctx, query, s.ID, s.RunID, s.StepKey, s.Position, s.State, s.NextAt, s.CreatedAt, s.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: step key already exists", ErrConflict)
		}
		return fmt.Errorf("store: create step: %w", err)
	}
	return nil
}

const stepColumns = `id, run_id, step_key, position, state, next_at, lease_owner, lease_epoch, lease_expires_at, attempt, created_at, updated_at, started_at, completed_at`

func scanStep(row rowScanner) (*StepRun, error) {
	var (
		s           StepRun
		leaseExp    sql.NullTime
		startedAt   sql.NullTime
		completedAt sql.NullTime
	)
	if err := row.Scan(&s.ID, &s.RunID, &s.StepKey, &s.Position, &s.State, &s.NextAt, &s.LeaseOwner, &s.LeaseEpoch, &leaseExp, &s.Attempt, &s.CreatedAt, &s.UpdatedAt, &startedAt, &completedAt); err != nil {
		return nil, err
	}
	if leaseExp.Valid {
		t := leaseExp.Time.UTC()
		s.LeaseExpiresAt = &t
	}
	if startedAt.Valid {
		t := startedAt.Time.UTC()
		s.StartedAt = &t
	}
	if completedAt.Valid {
		t := completedAt.Time.UTC()
		s.CompletedAt = &t
	}
	s.NextAt = s.NextAt.UTC()
	s.CreatedAt = s.CreatedAt.UTC()
	s.UpdatedAt = s.UpdatedAt.UTC()
	return &s, nil
}

// GetStep loads a step run.
func GetStep(ctx context.Context, q DBTX, driver Driver, id string) (*StepRun, error) {
	query := Rebind(driver, `SELECT `+stepColumns+` FROM step_run WHERE id = ?`)
	s, err := scanStep(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get step: %w", err)
	}
	return s, nil
}

// ListStepsByRun returns steps in position order.
func ListStepsByRun(ctx context.Context, q DBTX, driver Driver, runID string) ([]StepRun, error) {
	query := Rebind(driver, `SELECT `+stepColumns+` FROM step_run WHERE run_id = ? ORDER BY position ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, runID)
	if err != nil {
		return nil, fmt.Errorf("store: list steps: %w", err)
	}
	defer rows.Close()
	var out []StepRun
	for rows.Next() {
		s, err := scanStep(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan step: %w", err)
		}
		out = append(out, *s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate steps: %w", err)
	}
	if out == nil {
		out = []StepRun{}
	}
	return out, nil
}

// CreateJob inserts a target job.
func CreateJob(ctx context.Context, q DBTX, driver Driver, j *Job) error {
	if j.ID == "" {
		j.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if j.CreatedAt.IsZero() {
		j.CreatedAt = now
	}
	if j.UpdatedAt.IsZero() {
		j.UpdatedAt = j.CreatedAt
	}
	if j.NextAt.IsZero() {
		j.NextAt = j.CreatedAt
	}
	j.CreatedAt = normalizeMicro(j.CreatedAt)
	j.UpdatedAt = normalizeMicro(j.UpdatedAt)
	j.NextAt = normalizeMicro(j.NextAt)
	if j.State == "" {
		j.State = "queued"
	}
	if j.ActionClass == "" {
		j.ActionClass = "read"
	}
	if j.TargetType == "" {
		j.TargetType = "host"
	}
	query := Rebind(driver, `INSERT INTO job (id, run_id, step_id, step_key, target_id, target_type, idc_id, action_key, action_class, params_digest, params_json, state, attempt, lease_owner, lease_epoch, lease_expires_at, next_at, result_outcome, result_id, error_code, evidence_digest, result_json, created_at, updated_at, dispatched_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, '', 0, NULL, ?, '', '', '', '', '', ?, ?, NULL, NULL)`)
	if _, err := q.ExecContext(ctx, query, j.ID, j.RunID, j.StepID, j.StepKey, j.TargetID, j.TargetType, j.IDCID, j.ActionKey, j.ActionClass, j.ParamsDigest, j.ParamsJSON, j.State, j.NextAt, j.CreatedAt, j.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: job already exists for target and action", ErrConflict)
		}
		return fmt.Errorf("store: create job: %w", err)
	}
	return nil
}

const jobColumns = `id, run_id, step_id, step_key, target_id, target_type, idc_id, action_key, action_class, params_digest, params_json, state, attempt, lease_owner, lease_epoch, lease_expires_at, next_at, result_outcome, result_id, error_code, evidence_digest, result_json, created_at, updated_at, dispatched_at, completed_at`

func scanJob(row rowScanner) (*Job, error) {
	var (
		j           Job
		leaseExp    sql.NullTime
		dispatched  sql.NullTime
		completedAt sql.NullTime
	)
	if err := row.Scan(&j.ID, &j.RunID, &j.StepID, &j.StepKey, &j.TargetID, &j.TargetType, &j.IDCID, &j.ActionKey, &j.ActionClass, &j.ParamsDigest, &j.ParamsJSON, &j.State, &j.Attempt, &j.LeaseOwner, &j.LeaseEpoch, &leaseExp, &j.NextAt, &j.ResultOutcome, &j.ResultID, &j.ErrorCode, &j.EvidenceDigest, &j.ResultJSON, &j.CreatedAt, &j.UpdatedAt, &dispatched, &completedAt); err != nil {
		return nil, err
	}
	if leaseExp.Valid {
		t := leaseExp.Time.UTC()
		j.LeaseExpiresAt = &t
	}
	if dispatched.Valid {
		t := dispatched.Time.UTC()
		j.DispatchedAt = &t
	}
	if completedAt.Valid {
		t := completedAt.Time.UTC()
		j.CompletedAt = &t
	}
	j.NextAt = j.NextAt.UTC()
	j.CreatedAt = j.CreatedAt.UTC()
	j.UpdatedAt = j.UpdatedAt.UTC()
	return &j, nil
}

// GetJob loads a job by id.
func GetJob(ctx context.Context, q DBTX, driver Driver, id string) (*Job, error) {
	query := Rebind(driver, `SELECT `+jobColumns+` FROM job WHERE id = ?`)
	j, err := scanJob(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get job: %w", err)
	}
	return j, nil
}

// ListJobsByStep returns jobs for a step ordered by target id.
func ListJobsByStep(ctx context.Context, q DBTX, driver Driver, stepID string) ([]Job, error) {
	query := Rebind(driver, `SELECT `+jobColumns+` FROM job WHERE step_id = ? ORDER BY target_id ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, stepID)
	if err != nil {
		return nil, fmt.Errorf("store: list jobs by step: %w", err)
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan job: %w", err)
		}
		out = append(out, *j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate jobs: %w", err)
	}
	if out == nil {
		out = []Job{}
	}
	return out, nil
}

// ListJobsByRun returns all jobs for a run ordered by step position, target.
func ListJobsByRun(ctx context.Context, q DBTX, driver Driver, runID string) ([]Job, error) {
	query := Rebind(driver, `SELECT `+jobColumns+` FROM job WHERE run_id = ? ORDER BY step_key ASC, target_id ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, runID)
	if err != nil {
		return nil, fmt.Errorf("store: list jobs by run: %w", err)
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan job: %w", err)
		}
		out = append(out, *j)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate jobs: %w", err)
	}
	if out == nil {
		out = []Job{}
	}
	return out, nil
}

// FindRequestDedup looks up an idempotency record.
func FindRequestDedup(ctx context.Context, q DBTX, driver Driver, actorID, operation, idemKey string) (*RequestDedup, error) {
	query := Rebind(driver, `SELECT actor_id, operation, idem_key, request_digest, resource_type, resource_id, created_at FROM request_dedup WHERE actor_id = ? AND operation = ? AND idem_key = ?`)
	var d RequestDedup
	err := q.QueryRowContext(ctx, query, actorID, operation, idemKey).Scan(&d.ActorID, &d.Operation, &d.IdemKey, &d.RequestDigest, &d.ResourceType, &d.ResourceID, &d.CreatedAt)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: find request dedup: %w", err)
	}
	d.CreatedAt = d.CreatedAt.UTC()
	return &d, nil
}

// InsertRequestDedup records an idempotency key in the same transaction as the
// resource it references.
func InsertRequestDedup(ctx context.Context, q DBTX, driver Driver, d *RequestDedup) error {
	if d.CreatedAt.IsZero() {
		d.CreatedAt = time.Now().UTC()
	}
	d.CreatedAt = normalizeMicro(d.CreatedAt)
	query := Rebind(driver, `INSERT INTO request_dedup (actor_id, operation, idem_key, request_digest, resource_type, resource_id, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, d.ActorID, d.Operation, d.IdemKey, d.RequestDigest, d.ResourceType, d.ResourceID, d.CreatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: idempotency key already used", ErrConflict)
		}
		return fmt.Errorf("store: insert request dedup: %w", err)
	}
	return nil
}

// GetRunOperation returns the dedup operation that created a workflow run
// (e.g. discovery.submit or candidate.recheck).
func GetRunOperation(ctx context.Context, q DBTX, driver Driver, runID string) (string, error) {
	query := Rebind(driver, `SELECT operation FROM request_dedup WHERE resource_type = ? AND resource_id = ? ORDER BY created_at ASC LIMIT 1`)
	var op string
	err := q.QueryRowContext(ctx, query, "workflow_run", runID).Scan(&op)
	if isNoRows(err) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: get run operation: %w", err)
	}
	return op, nil
}

// UpdateRunState updates the run state with optional timestamps and returns
// whether a row was updated.
func UpdateRunState(ctx context.Context, q DBTX, driver Driver, runID, newState string, startedAt, completedAt *time.Time, now time.Time) error {
	query := Rebind(driver, `UPDATE workflow_run SET state = ?, updated_at = ?, started_at = COALESCE(?, started_at), completed_at = COALESCE(?, completed_at) WHERE id = ?`)
	var startArg, endArg any
	if startedAt != nil {
		startArg = normalizeMicro(*startedAt)
	}
	if completedAt != nil {
		endArg = normalizeMicro(*completedAt)
	}
	if _, err := q.ExecContext(ctx, query, newState, normalizeMicro(now), startArg, endArg, runID); err != nil {
		return fmt.Errorf("store: update run state: %w", err)
	}
	return nil
}

// ExpireJob transitions a non-terminal job to an expiry outcome and clears its
// lease. Terminal jobs are never rewritten, so a late result or expiry scan
// cannot revive or fail an already completed job.
func ExpireJob(ctx context.Context, q DBTX, driver Driver, jobID, state, outcome, errorCode string, now time.Time) (bool, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE job SET state = ?, result_outcome = ?, error_code = ?, lease_owner = '', lease_expires_at = NULL, completed_at = ?, updated_at = ?
		WHERE id = ? AND state NOT IN (?, ?, ?)`)
	res, err := q.ExecContext(ctx, query, state, outcome, errorCode, now, now, jobID, "succeeded", "failed", "unknown")
	if err != nil {
		return false, fmt.Errorf("store: expire job: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ListPendingDiscoveryRuns finds terminal discovery workflows whose background
// materialization has not committed yet.
func ListPendingDiscoveryRuns(ctx context.Context, q DBTX, driver Driver, templateID string, limit int) ([]string, error) {
	query := Rebind(driver, `SELECT id FROM workflow_run
  WHERE template_id = ? AND discovery_finalized_at IS NULL
    AND state IN ('cancelled','succeeded','partial','failed','needs_review')
  ORDER BY completed_at ASC, id ASC LIMIT ?`)
	rows, err := q.QueryContext(ctx, query, templateID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func MarkDiscoveryFinalized(ctx context.Context, q DBTX, driver Driver, runID string, now time.Time) error {
	_, err := q.ExecContext(ctx, Rebind(driver, `UPDATE workflow_run SET discovery_finalized_at = ? WHERE id = ?`), normalizeMicro(now), runID)
	return err
}
