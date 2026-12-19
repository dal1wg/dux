package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"dux/internal/domain/workflow"
)

// Job action classes.
const (
	JobClassRead  = "read"
	JobClassWrite = "write"
)

// ErrStaleSession means the connection's session epoch is no longer current.
var ErrStaleSession = errors.New("store: session epoch is stale")

// JobResult is a receipt submitted by a minion/gateway.
type JobResult struct {
	JobID          string
	Attempt        uint32
	ParamsDigest   string
	ResultID       string
	Outcome        string // succeeded | failed | unknown
	ErrorCode      string
	EvidenceDigest string
	Payload        []byte
}

// JobResultAck is the committed/duplicate/conflict acknowledgement.
type JobResultAck struct {
	ResultID     string
	Committed    bool
	Duplicate    bool
	ConflictCode string
}

// MaxJobResultPayload matches the protocol 1 MiB control result bound.
const MaxJobResultPayload = 1 << 20

func beginReadCommitted(ctx context.Context, db *sql.DB) (*sql.Tx, error) {
	return db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

// DefaultSessionOnlineWindow is the default heartbeat freshness window used
// when claiming jobs. Gateway dispatch passes its configured offline timeout.
const DefaultSessionOnlineWindow = 90 * time.Second

// ClaimJobs is a deprecated compatibility entry. Validation is mandatory, so
// callers must supply an explicit positive session epoch (as the optional
// final argument) or use ClaimJobsForSession directly. Calls without an epoch
// fail closed and never bypass the session guard.
func ClaimJobs(ctx context.Context, db *sql.DB, driver Driver, owner, hostID string, limit int, now time.Time, lease time.Duration, epoch ...int64) ([]Job, error) {
	if len(epoch) != 1 || epoch[0] <= 0 {
		return []Job{}, ErrClaimEpochRequired
	}
	return ClaimJobsForSession(ctx, db, driver, owner, hostID, epoch[0], DefaultSessionOnlineWindow, limit, now, lease)
}

// ClaimJobsForSession claims queued jobs for one host in a short READ
// COMMITTED transaction using FOR UPDATE SKIP LOCKED. Before claiming it locks
// the host's session row and requires: a non-empty owner/host, the host is
// approved, the session is online, owned by owner (the gateway id), fresh
// strictly within offlineTimeout at now, and at the exact positive session
// epoch. There is no epoch-less bypass. Expired leases are first reclaimed:
// read-only jobs return to queued up to three attempts; write-class jobs become
// unknown and are never replayed.
func ClaimJobsForSession(ctx context.Context, db *sql.DB, driver Driver, owner, hostID string, epoch int64, offlineTimeout time.Duration, limit int, now time.Time, lease time.Duration) ([]Job, error) {
	if owner == "" || hostID == "" || epoch <= 0 {
		return []Job{}, ErrInvalidClaim
	}
	if limit <= 0 {
		limit = 10
	}
	if offlineTimeout <= 0 {
		offlineTimeout = DefaultSessionOnlineWindow
	}
	now = normalizeMicro(now)
	expiresAt := normalizeMicro(now.Add(lease))
	tx, err := beginReadCommitted(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("%w: begin claim jobs: %v", ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback() }()

	recoverSQL := `UPDATE job SET
		state = CASE WHEN action_class = 'read' AND attempt < 3 THEN 'queued' ELSE 'unknown' END,
		lease_owner = '',
		lease_expires_at = NULL,
		next_at = CASE WHEN action_class = 'read' AND attempt < 3 THEN ? ELSE next_at END,
		completed_at = CASE WHEN action_class = 'read' AND attempt < 3 THEN completed_at ELSE ? END,
		result_outcome = CASE WHEN action_class = 'read' AND attempt < 3 THEN result_outcome ELSE 'unknown' END,
		error_code = CASE WHEN action_class = 'read' AND attempt < 3 THEN error_code ELSE 'LEASE_EXPIRED' END,
		updated_at = ?
		WHERE state IN ('dispatched','accepted','running') AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?`
	if _, err := tx.ExecContext(ctx, Rebind(driver, recoverSQL), now, now, now, now); err != nil {
		return nil, fmt.Errorf("%w: reclaim expired job leases: %v", ErrUnavailable, err)
	}

	// Lock the session row so a concurrent reconnect/takeover cannot change
	// the epoch between eligibility check and claim.
	var (
		curEpoch   int64
		sessStatus string
		gatewayID  string
		lastSeen   time.Time
	)
	query := Rebind(driver, `SELECT epoch, status, gateway_id, last_seen FROM minion_session WHERE host_id = ? FOR UPDATE`)
	err = tx.QueryRowContext(ctx, query, hostID).Scan(&curEpoch, &sessStatus, &gatewayID, &lastSeen)
	if isNoRows(err) {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("%w: commit empty claim: %v", ErrUnavailable, err)
		}
		return []Job{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%w: read session for claim: %v", ErrUnavailable, err)
	}
	var hostStatus string
	hostQuery := Rebind(driver, `SELECT status FROM host WHERE id = ?`)
	if err := tx.QueryRowContext(ctx, hostQuery, hostID).Scan(&hostStatus); err != nil {
		if isNoRows(err) {
			if err := tx.Commit(); err != nil {
				return nil, fmt.Errorf("%w: commit empty claim: %v", ErrUnavailable, err)
			}
			return []Job{}, nil
		}
		return nil, fmt.Errorf("%w: read host for claim: %v", ErrUnavailable, err)
	}
	state := DispatchSessionState{
		Epoch: curEpoch, SessionStatus: sessStatus, GatewayID: gatewayID, LastSeen: lastSeen, HostStatus: hostStatus,
	}
	if err := dispatchSessionEligible(owner, hostID, epoch, offlineTimeout, now, state); err != nil {
		if err := tx.Commit(); err != nil {
			return nil, fmt.Errorf("%w: commit ineligible claim: %v", ErrUnavailable, err)
		}
		return []Job{}, nil
	}

	var (
		conds []string
		args  []any
	)
	conds = append(conds, "state = ?", "next_at <= ?")
	args = append(args, "queued", now)
	// Never claim jobs for a host that is not approved (defence in depth when
	// host approval changes between session lock and job selection).
	conds = append(conds, "EXISTS (SELECT 1 FROM host h WHERE h.id = job.target_id AND h.status = ?)")
	args = append(args, HostStatusApproved)
	conds = append(conds, "target_id = ?")
	args = append(args, hostID)
	// Never claim jobs whose run deadline has been reached (strictly before
	// deadline required), even if the job lease recovery left it queued.
	conds = append(conds, "EXISTS (SELECT 1 FROM workflow_run r WHERE r.id = job.run_id AND r.state IN ('queued','running') AND (r.deadline_at IS NULL OR r.deadline_at > ?))")
	args = append(args, now)
	query = Rebind(driver, `SELECT `+jobColumns+` FROM job WHERE `+joinAnd(conds)+` ORDER BY next_at ASC, id ASC LIMIT ? FOR UPDATE SKIP LOCKED`)
	args = append(args, limit)
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%w: select claimable jobs: %v", ErrUnavailable, err)
	}
	var claimed []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("%w: scan claimed job: %v", ErrUnavailable, err)
		}
		claimed = append(claimed, *j)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("%w: iterate claimed jobs: %v", ErrUnavailable, err)
	}
	rows.Close()

	updateSQL := Rebind(driver, `UPDATE job SET state = ?, lease_owner = ?, lease_epoch = ?, lease_expires_at = ?, attempt = ?, dispatched_at = ?, updated_at = ? WHERE id = ?`)
	for i := range claimed {
		j := &claimed[i]
		j.State = string(workflow.JobDispatched)
		j.LeaseOwner = owner
		j.LeaseEpoch++
		j.Attempt++
		j.LeaseExpiresAt = &expiresAt
		j.DispatchedAt = &now
		j.UpdatedAt = now
		if _, err := tx.ExecContext(ctx, updateSQL, j.State, j.LeaseOwner, j.LeaseEpoch, expiresAt, j.Attempt, now, now, j.ID); err != nil {
			return nil, fmt.Errorf("%w: claim job %s: %v", ErrUnavailable, j.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: commit claim jobs: %v", ErrUnavailable, err)
	}
	if claimed == nil {
		claimed = []Job{}
	}
	return claimed, nil
}

// ClaimSteps claims ready/running step rows with an expiring worker lease.
func ClaimSteps(ctx context.Context, db *sql.DB, driver Driver, owner string, limit int, now time.Time, lease time.Duration) ([]StepRun, error) {
	if limit <= 0 {
		limit = 10
	}
	now = normalizeMicro(now)
	expiresAt := normalizeMicro(now.Add(lease))
	tx, err := beginReadCommitted(ctx, db)
	if err != nil {
		return nil, fmt.Errorf("%w: begin claim steps: %v", ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback() }()

	query := Rebind(driver, `SELECT `+stepColumns+` FROM step_run
		WHERE state IN ('ready','running') AND next_at <= ?
		  AND (lease_owner = '' OR lease_expires_at IS NULL OR lease_expires_at <= ?)
		ORDER BY next_at ASC, id ASC LIMIT ? FOR UPDATE SKIP LOCKED`)
	rows, err := tx.QueryContext(ctx, query, now, now, limit)
	if err != nil {
		return nil, fmt.Errorf("%w: select claimable steps: %v", ErrUnavailable, err)
	}
	var claimed []StepRun
	for rows.Next() {
		s, err := scanStep(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("%w: scan claimed step: %v", ErrUnavailable, err)
		}
		claimed = append(claimed, *s)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("%w: iterate claimed steps: %v", ErrUnavailable, err)
	}
	rows.Close()

	updateSQL := Rebind(driver, `UPDATE step_run SET state = ?, lease_owner = ?, lease_epoch = ?, lease_expires_at = ?, attempt = ?, next_at = ?, started_at = COALESCE(started_at, ?), updated_at = ? WHERE id = ?`)
	for i := range claimed {
		s := &claimed[i]
		s.State = string(workflow.StepRunning)
		s.LeaseOwner = owner
		s.LeaseEpoch++
		s.Attempt++
		s.NextAt = expiresAt
		s.UpdatedAt = now
		if s.StartedAt == nil {
			t := now
			s.StartedAt = &t
		}
		if _, err := tx.ExecContext(ctx, updateSQL, s.State, s.LeaseOwner, s.LeaseEpoch, expiresAt, s.Attempt, expiresAt, now, now, s.ID); err != nil {
			return nil, fmt.Errorf("%w: claim step %s: %v", ErrUnavailable, s.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("%w: commit claim steps: %v", ErrUnavailable, err)
	}
	if claimed == nil {
		claimed = []StepRun{}
	}
	return claimed, nil
}

// CompleteStep finalizes a step if the caller still owns the lease.
func CompleteStep(ctx context.Context, tx DBTX, driver Driver, stepID, owner string, epoch int64, newState string, now time.Time) (bool, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE step_run SET state = ?, lease_owner = '', lease_expires_at = NULL, completed_at = ?, updated_at = ?
		WHERE id = ? AND lease_owner = ? AND lease_epoch = ? AND state NOT IN ('succeeded','failed','skipped','unknown')`)
	res, err := tx.ExecContext(ctx, query, newState, now, now, stepID, owner, epoch)
	if err != nil {
		return false, fmt.Errorf("store: complete step: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// ReleaseStep clears a step lease and schedules the next scan if the caller
// still owns the lease.
func ReleaseStep(ctx context.Context, tx DBTX, driver Driver, stepID, owner string, epoch int64, nextAt, now time.Time) (bool, error) {
	query := Rebind(driver, `UPDATE step_run SET lease_owner = '', lease_expires_at = NULL, next_at = ?, updated_at = ?
		WHERE id = ? AND lease_owner = ? AND lease_epoch = ?`)
	res, err := tx.ExecContext(ctx, query, normalizeMicro(nextAt), normalizeMicro(now), stepID, owner, epoch)
	if err != nil {
		return false, fmt.Errorf("store: release step: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// TransitionRunState updates a run state conditionally from expected state.
func TransitionRunState(ctx context.Context, tx DBTX, driver Driver, runID, fromState, toState string, startedAt, completedAt *time.Time, now time.Time) (bool, error) {
	now = normalizeMicro(now)
	var startArg, endArg any
	if startedAt != nil {
		startArg = normalizeMicro(*startedAt)
	}
	if completedAt != nil {
		endArg = normalizeMicro(*completedAt)
	}
	query := Rebind(driver, `UPDATE workflow_run SET state = ?, updated_at = ?, started_at = COALESCE(?, started_at), completed_at = COALESCE(?, completed_at)
		WHERE id = ? AND state = ?`)
	res, err := tx.ExecContext(ctx, query, toState, now, startArg, endArg, runID, fromState)
	if err != nil {
		return false, fmt.Errorf("store: transition run state: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// IsCurrentSession reports whether epoch is the current online session
// generation for an approved host. Unknown (stale) or disabled sessions are
// never treated as online.
func IsCurrentSession(ctx context.Context, q DBTX, driver Driver, hostID string, epoch int64) (bool, error) {
	query := Rebind(driver, `SELECT s.epoch, s.status, h.status FROM minion_session s JOIN host h ON h.id = s.host_id WHERE s.host_id = ?`)
	var (
		cur        int64
		sessStatus string
		hostStatus string
	)
	err := q.QueryRowContext(ctx, query, hostID).Scan(&cur, &sessStatus, &hostStatus)
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: read current session: %v", ErrUnavailable, err)
	}
	return cur == epoch && sessStatus == SessionStatusOnline && hostStatus == HostStatusApproved, nil
}

// sessionEpochForUpdate locks the session row and returns its epoch.
func sessionEpochForUpdate(ctx context.Context, tx DBTX, driver Driver, hostID string) (int64, error) {
	query := Rebind(driver, `SELECT epoch FROM minion_session WHERE host_id = ? FOR UPDATE`)
	var epoch int64
	err := tx.QueryRowContext(ctx, query, hostID).Scan(&epoch)
	if isNoRows(err) {
		return 0, fmt.Errorf("%w: no session for host", ErrStaleSession)
	}
	if err != nil {
		return 0, fmt.Errorf("%w: read session epoch: %v", ErrUnavailable, err)
	}
	return epoch, nil
}

// UpdateJobProgress persists Accepted/Progress frames without ever regressing a
// terminal job state. Stale session epochs return ErrStaleSession.
func UpdateJobProgress(ctx context.Context, db *sql.DB, driver Driver, hostID string, sessionEpoch int64, jobID string, attempt uint32, kind workflow.EventKind, now time.Time) (bool, error) {
	now = normalizeMicro(now)
	tx, err := beginReadCommitted(ctx, db)
	if err != nil {
		return false, fmt.Errorf("%w: begin progress tx: %v", ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback() }()
	epoch, err := sessionEpochForUpdate(ctx, tx, driver, hostID)
	if err != nil {
		return false, err
	}
	if epoch != sessionEpoch {
		return false, ErrStaleSession
	}
	jobQuery := Rebind(driver, `SELECT `+jobColumns+` FROM job WHERE id = ? FOR UPDATE`)
	job, err := scanJob(tx.QueryRowContext(ctx, jobQuery, jobID))
	if isNoRows(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("%w: lock job: %v", ErrUnavailable, err)
	}
	if job.TargetID != hostID || job.Attempt != int(attempt) {
		return false, nil
	}
	if workflow.JobState(job.State).Terminal() {
		// Late progress after a terminal state is ignored.
		return false, nil
	}
	next, err := workflow.Advance(workflow.State{Job: workflow.JobState(job.State)}, workflow.Event{Kind: kind})
	if err != nil {
		// Duplicate or out-of-order progress is ignored without regression.
		return false, nil
	}
	if string(next.Job) == job.State {
		return false, nil
	}
	updateSQL := Rebind(driver, `UPDATE job SET state = ?, updated_at = ? WHERE id = ?`)
	if _, err := tx.ExecContext(ctx, updateSQL, string(next.Job), now, job.ID); err != nil {
		return false, fmt.Errorf("%w: update job progress: %v", ErrUnavailable, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("%w: commit progress: %v", ErrUnavailable, err)
	}
	return true, nil
}

// CommitJobResult persists a job result in a short transaction after
// validating the current session epoch, target ownership, parameter digest and
// attempt. It returns duplicate acknowledgements for identical retries and
// never rewrites a conflicting terminal result.
func CommitJobResult(ctx context.Context, db *sql.DB, driver Driver, hostID string, sessionEpoch int64, res JobResult, now time.Time) (JobResultAck, error) {
	now = normalizeMicro(now)
	ack := JobResultAck{ResultID: res.ResultID}
	tx, err := beginReadCommitted(ctx, db)
	if err != nil {
		return ack, fmt.Errorf("%w: begin result tx: %v", ErrUnavailable, err)
	}
	defer func() { _ = tx.Rollback() }()
	epoch, err := sessionEpochForUpdate(ctx, tx, driver, hostID)
	if err != nil {
		if errors.Is(err, ErrStaleSession) {
			ack.ConflictCode = "STALE_SESSION"
			return ack, nil
		}
		return ack, err
	}
	if epoch != sessionEpoch {
		ack.ConflictCode = "STALE_SESSION"
		return ack, nil
	}
	jobQuery := Rebind(driver, `SELECT `+jobColumns+` FROM job WHERE id = ? FOR UPDATE`)
	job, err := scanJob(tx.QueryRowContext(ctx, jobQuery, res.JobID))
	if isNoRows(err) {
		ack.ConflictCode = "JOB_NOT_FOUND"
		return ack, nil
	}
	if err != nil {
		return ack, fmt.Errorf("%w: lock job for result: %v", ErrUnavailable, err)
	}
	if job.TargetID != hostID {
		ack.ConflictCode = "TARGET_MISMATCH"
		return ack, nil
	}
	if res.ParamsDigest != job.ParamsDigest {
		ack.ConflictCode = "PARAMS_DIGEST_MISMATCH"
		return ack, nil
	}
	if job.State == string(workflow.JobSucceeded) || job.State == string(workflow.JobFailed) || job.State == string(workflow.JobUnknown) {
		if job.ResultID == res.ResultID && job.ResultOutcome == res.Outcome &&
			(res.EvidenceDigest == "" || job.EvidenceDigest == res.EvidenceDigest) {
			ack.Committed = true
			ack.Duplicate = true
			return ack, nil
		}
		if res.Attempt != uint32(job.Attempt) {
			ack.ConflictCode = "STALE_ATTEMPT"
			return ack, nil
		}
		ack.ConflictCode = "RESULT_CONFLICT"
		return ack, nil
	}
	if res.ResultID == "" {
		ack.ConflictCode = "INVALID_RESULT"
		return ack, nil
	}
	if len(res.Payload) > MaxJobResultPayload {
		ack.ConflictCode = "RESULT_TOO_LARGE"
		return ack, nil
	}
	if res.Attempt != uint32(job.Attempt) {
		ack.ConflictCode = "STALE_ATTEMPT"
		return ack, nil
	}
	// Late results for a run whose persistent deadline has passed are rejected
	// so they can neither revive an expired job nor pass review.
	var deadline sql.NullTime
	deadlineQuery := Rebind(driver, `SELECT deadline_at FROM workflow_run WHERE id = ?`)
	if err := tx.QueryRowContext(ctx, deadlineQuery, job.RunID).Scan(&deadline); err != nil {
		if !isNoRows(err) {
			return ack, fmt.Errorf("%w: read run deadline: %v", ErrUnavailable, err)
		}
	} else if deadline.Valid {
		dl := deadline.Time.UTC()
		if workflow.DeadlineExpired(&dl, now) {
			ack.ConflictCode = "DEADLINE_EXCEEDED"
			return ack, nil
		}
	}
	var event workflow.EventKind
	switch res.Outcome {
	case string(workflow.JobSucceeded):
		event = workflow.EventJobSucceed
	case string(workflow.JobFailed):
		event = workflow.EventJobFail
	case string(workflow.JobUnknown):
		event = workflow.EventJobUnknown
	default:
		ack.ConflictCode = "INVALID_OUTCOME"
		return ack, nil
	}
	next, err := workflow.Advance(workflow.State{Job: workflow.JobState(job.State)}, workflow.Event{Kind: event})
	if err != nil {
		ack.ConflictCode = "INVALID_STATE"
		return ack, nil
	}
	updateSQL := Rebind(driver, `UPDATE job SET state = ?, result_outcome = ?, result_id = ?, error_code = ?, evidence_digest = ?, result_json = ?,
		lease_owner = '', lease_expires_at = NULL, completed_at = ?, updated_at = ? WHERE id = ?`)
	if _, err := tx.ExecContext(ctx, updateSQL, string(next.Job), res.Outcome, res.ResultID, res.ErrorCode, res.EvidenceDigest, string(res.Payload), now, now, job.ID); err != nil {
		return ack, fmt.Errorf("%w: update job result: %v", ErrUnavailable, err)
	}
	if err := tx.Commit(); err != nil {
		return ack, fmt.Errorf("%w: commit job result: %v", ErrUnavailable, err)
	}
	ack.Committed = true
	return ack, nil
}

func joinAnd(conds []string) string {
	out := ""
	for i, c := range conds {
		if i > 0 {
			out += " AND "
		}
		out += c
	}
	return out
}
