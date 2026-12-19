package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"dux/internal/domain/workflow"
)

// Dispatch and claim validation errors.
var (
	// ErrInvalidClaim means owner, host and a positive session epoch are
	// required; callers can never bypass session validation.
	ErrInvalidClaim = errors.New("store: claim requires owner, host and positive session epoch")
	// ErrClaimEpochRequired is returned by the epoch-less ClaimJobs
	// compatibility entry when no explicit positive epoch is supplied.
	ErrClaimEpochRequired = errors.New("store: claim requires an explicit positive session epoch")
	// ErrDispatchSession means the host/session is not eligible to receive or
	// send dispatched work at the checked instant.
	ErrDispatchSession = errors.New("store: session is not eligible for dispatch")
	// ErrDispatchLease means the claimed job lease is no longer valid at the
	// checked instant.
	ErrDispatchLease = errors.New("store: job lease is not valid for dispatch")
	ErrDispatchRun   = errors.New("store: run is not eligible for dispatch")
)

// DispatchSessionState is the session/host snapshot used for dispatch
// eligibility decisions.
type DispatchSessionState struct {
	Epoch         int64
	SessionStatus string
	GatewayID     string
	LastSeen      time.Time
	HostStatus    string
}

// dispatchSessionEligible applies the strict, instant-based session guard:
// approved host, online session owned by this gateway, matching positive
// epoch, and a heartbeat strictly newer than now-offlineTimeout. The boundary
// itself (age == offlineTimeout) is expired, matching MarkStaleSessions'
// `last_seen <= cutoff` rule.
func dispatchSessionEligible(owner, hostID string, epoch int64, offlineTimeout time.Duration, now time.Time, st DispatchSessionState) error {
	if owner == "" || hostID == "" || epoch <= 0 {
		return ErrDispatchSession
	}
	if offlineTimeout <= 0 {
		offlineTimeout = DefaultSessionOnlineWindow
	}
	if st.HostStatus != HostStatusApproved ||
		st.SessionStatus != SessionStatusOnline ||
		st.GatewayID != owner ||
		st.Epoch != epoch {
		return ErrDispatchSession
	}
	cutoff := normalizeMicro(now.Add(-offlineTimeout))
	if !normalizeMicro(st.LastSeen).After(cutoff) {
		return ErrDispatchSession
	}
	return nil
}

// dispatchLeaseState is the job lease snapshot used before each Dispatch send.
type dispatchLeaseState struct {
	TargetID       string
	State          string
	LeaseOwner     string
	LeaseEpoch     int64
	LeaseExpiresAt *time.Time
}

// dispatchLeaseEligible verifies the claimed job is still dispatched, owned by
// this gateway, at the expected lease epoch and strictly before lease expiry.
func dispatchLeaseEligible(jobID, hostID, owner string, leaseEpoch int64, now time.Time, st dispatchLeaseState) error {
	if jobID == "" || hostID == "" || owner == "" || leaseEpoch <= 0 {
		return ErrDispatchLease
	}
	if st.TargetID != hostID ||
		st.State != string(workflow.JobDispatched) ||
		st.LeaseOwner != owner ||
		st.LeaseEpoch != leaseEpoch ||
		st.LeaseExpiresAt == nil ||
		!normalizeMicro(*st.LeaseExpiresAt).After(normalizeMicro(now)) {
		return ErrDispatchLease
	}
	return nil
}

func loadDispatchSessionState(ctx context.Context, q DBTX, driver Driver, hostID string) (DispatchSessionState, error) {
	var st DispatchSessionState
	query := Rebind(driver, `SELECT s.epoch, s.status, s.gateway_id, s.last_seen, h.status
		FROM minion_session s JOIN host h ON h.id = s.host_id WHERE s.host_id = ?`)
	err := q.QueryRowContext(ctx, query, hostID).Scan(
		&st.Epoch, &st.SessionStatus, &st.GatewayID, &st.LastSeen, &st.HostStatus)
	if isNoRows(err) {
		return DispatchSessionState{}, ErrDispatchSession
	}
	if err != nil {
		return DispatchSessionState{}, fmt.Errorf("%w: read dispatch session: %v", ErrUnavailable, err)
	}
	return st, nil
}

// CheckDispatchSession verifies at instant now that the host is approved, the
// session is online, belongs to owner, is at the exact positive epoch and has
// a strictly fresh heartbeat. It performs a single local SELECT and never
// performs a global sweep or UPDATE.
func CheckDispatchSession(ctx context.Context, q DBTX, driver Driver, owner, hostID string, epoch int64, offlineTimeout time.Duration, now time.Time) error {
	if owner == "" || hostID == "" || epoch <= 0 {
		return ErrDispatchSession
	}
	st, err := loadDispatchSessionState(ctx, q, driver, hostID)
	if err != nil {
		return err
	}
	return dispatchSessionEligible(owner, hostID, epoch, offlineTimeout, now, st)
}

// DispatchRunDeadline checks the session, job lease and run immediately before
// sending a dispatch and returns the persisted run deadline, when present.
func DispatchRunDeadline(ctx context.Context, q DBTX, driver Driver, owner, hostID string, epoch int64, jobID string, leaseEpoch int64, offlineTimeout time.Duration, now time.Time) (*time.Time, error) {
	if err := CheckDispatchSession(ctx, q, driver, owner, hostID, epoch, offlineTimeout, now); err != nil {
		return nil, err
	}
	query := Rebind(driver, `SELECT j.target_id, j.state, j.lease_owner, j.lease_epoch, j.lease_expires_at, r.state, r.deadline_at
  FROM job j JOIN workflow_run r ON r.id = j.run_id WHERE j.id = ?`)
	var lease dispatchLeaseState
	var expires, deadline sql.NullTime
	var state string
	err := q.QueryRowContext(ctx, query, jobID).Scan(&lease.TargetID, &lease.State, &lease.LeaseOwner, &lease.LeaseEpoch, &expires, &state, &deadline)
	if isNoRows(err) {
		return nil, ErrDispatchLease
	}
	if err != nil {
		return nil, fmt.Errorf("%w: read dispatch job and run: %v", ErrUnavailable, err)
	}
	if expires.Valid {
		lease.LeaseExpiresAt = &expires.Time
	}
	if err := dispatchLeaseEligible(jobID, hostID, owner, leaseEpoch, now, lease); err != nil {
		return nil, err
	}
	if state != string(workflow.RunQueued) && state != string(workflow.RunRunning) {
		return nil, ErrDispatchRun
	}
	if deadline.Valid {
		at := deadline.Time.UTC()
		if workflow.DeadlineExpired(&at, normalizeMicro(now)) {
			return nil, ErrDispatchRun
		}
		return &at, nil
	}
	return nil, nil
}

// CheckDispatchSend checks the full dispatch guard without returning a deadline.
func CheckDispatchSend(ctx context.Context, q DBTX, driver Driver, owner, hostID string, epoch int64, jobID string, leaseEpoch int64, offlineTimeout time.Duration, now time.Time) error {
	_, err := DispatchRunDeadline(ctx, q, driver, owner, hostID, epoch, jobID, leaseEpoch, offlineTimeout, now)
	return err
}
