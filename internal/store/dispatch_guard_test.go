package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestClaimJobsRejectsEpochlessBypass(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	// The legacy epoch-less entry fails closed and never reaches the database.
	for _, tc := range []struct {
		name string
		call func() ([]Job, error)
		want error
	}{
		{
			name: "ClaimJobs without epoch",
			call: func() ([]Job, error) {
				return ClaimJobs(ctx, nil, DriverMySQL, "gateway-1", "host-1", 1, now, time.Minute)
			},
			want: ErrClaimEpochRequired,
		},
		{
			name: "ClaimJobs with zero epoch",
			call: func() ([]Job, error) {
				return ClaimJobs(ctx, nil, DriverMySQL, "gateway-1", "host-1", 1, now, time.Minute, 0)
			},
			want: ErrClaimEpochRequired,
		},
		{
			name: "ClaimJobsForSession zero epoch",
			call: func() ([]Job, error) {
				return ClaimJobsForSession(ctx, nil, DriverPostgres, "gateway-1", "host-1", 0, 90*time.Second, 1, now, time.Minute)
			},
			want: ErrInvalidClaim,
		},
		{
			name: "ClaimJobsForSession empty owner",
			call: func() ([]Job, error) {
				return ClaimJobsForSession(ctx, nil, DriverPostgres, "", "host-1", 1, 90*time.Second, 1, now, time.Minute)
			},
			want: ErrInvalidClaim,
		},
		{
			name: "ClaimJobsForSession empty host",
			call: func() ([]Job, error) {
				return ClaimJobsForSession(ctx, nil, DriverPostgres, "gateway-1", "", 1, 90*time.Second, 1, now, time.Minute)
			},
			want: ErrInvalidClaim,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			jobs, err := tc.call()
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if len(jobs) != 0 {
				t.Fatalf("claimed %d jobs, want 0", len(jobs))
			}
		})
	}
}

func TestDispatchSessionEligibleStrictBoundary(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	valid := DispatchSessionState{
		Epoch: 3, SessionStatus: SessionStatusOnline, GatewayID: "gateway-1",
		LastSeen: base, HostStatus: HostStatusApproved,
	}
	if err := dispatchSessionEligible("gateway-1", "host-1", 3, 90*time.Second, base.Add(89*time.Second), valid); err != nil {
		t.Fatalf("fresh session rejected: %v", err)
	}
	// Exactly at the offline timeout is expired (strictly unexpired required).
	if err := dispatchSessionEligible("gateway-1", "host-1", 3, 90*time.Second, base.Add(90*time.Second), valid); !errors.Is(err, ErrDispatchSession) {
		t.Fatalf("exact timeout boundary = %v, want ErrDispatchSession", err)
	}
	if err := dispatchSessionEligible("gateway-1", "host-1", 3, 90*time.Second, base.Add(91*time.Second), valid); !errors.Is(err, ErrDispatchSession) {
		t.Fatalf("stale session = %v, want ErrDispatchSession", err)
	}
	for _, tc := range []struct {
		name   string
		owner  string
		hostID string
		epoch  int64
		mutate func(*DispatchSessionState)
	}{
		{name: "disabled host", owner: "gateway-1", hostID: "host-1", epoch: 3, mutate: func(s *DispatchSessionState) { s.HostStatus = HostStatusDisabled }},
		{name: "pending host", owner: "gateway-1", hostID: "host-1", epoch: 3, mutate: func(s *DispatchSessionState) { s.HostStatus = HostStatusPendingApproval }},
		{name: "offline session", owner: "gateway-1", hostID: "host-1", epoch: 3, mutate: func(s *DispatchSessionState) { s.SessionStatus = SessionStatusUnknown }},
		{name: "disabled session", owner: "gateway-1", hostID: "host-1", epoch: 3, mutate: func(s *DispatchSessionState) { s.SessionStatus = SessionStatusDisabled }},
		{name: "wrong gateway", owner: "gateway-2", hostID: "host-1", epoch: 3},
		{name: "old epoch", owner: "gateway-1", hostID: "host-1", epoch: 2},
		{name: "missing owner", owner: "", hostID: "host-1", epoch: 3},
		{name: "missing host", owner: "gateway-1", hostID: "", epoch: 3},
		{name: "zero epoch", owner: "gateway-1", hostID: "host-1", epoch: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := valid
			if tc.mutate != nil {
				tc.mutate(&st)
			}
			if err := dispatchSessionEligible(tc.owner, tc.hostID, tc.epoch, 90*time.Second, base.Add(time.Second), st); !errors.Is(err, ErrDispatchSession) {
				t.Fatalf("error = %v, want ErrDispatchSession", err)
			}
		})
	}
	// Default offline window applies when zero.
	if err := dispatchSessionEligible("gateway-1", "host-1", 3, 0, base.Add(89*time.Second), valid); err != nil {
		t.Fatalf("default window rejected fresh session: %v", err)
	}
	if err := dispatchSessionEligible("gateway-1", "host-1", 3, 0, base.Add(90*time.Second), valid); !errors.Is(err, ErrDispatchSession) {
		t.Fatalf("default window boundary = %v, want ErrDispatchSession", err)
	}
}

func TestDispatchLeaseEligible(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	expires := base.Add(30 * time.Second)
	valid := dispatchLeaseState{TargetID: "host-1", State: "dispatched", LeaseOwner: "gateway-1", LeaseEpoch: 2, LeaseExpiresAt: &expires}
	if err := dispatchLeaseEligible("job-1", "host-1", "gateway-1", 2, base.Add(29*time.Second), valid); err != nil {
		t.Fatalf("valid lease rejected: %v", err)
	}
	// At expiry the lease is no longer valid (strictly before expiry required).
	if err := dispatchLeaseEligible("job-1", "host-1", "gateway-1", 2, expires, valid); !errors.Is(err, ErrDispatchLease) {
		t.Fatalf("lease expiry boundary = %v, want ErrDispatchLease", err)
	}
	if err := dispatchLeaseEligible("job-1", "host-1", "gateway-1", 2, base.Add(31*time.Second), valid); !errors.Is(err, ErrDispatchLease) {
		t.Fatalf("expired lease = %v, want ErrDispatchLease", err)
	}
	for _, tc := range []struct {
		name   string
		jobID  string
		hostID string
		owner  string
		epoch  int64
		now    time.Time
		mutate func(*dispatchLeaseState)
	}{
		{name: "wrong owner", jobID: "job-1", hostID: "host-1", owner: "gateway-2", epoch: 2, now: base, mutate: nil},
		{name: "old lease epoch", jobID: "job-1", hostID: "host-1", owner: "gateway-1", epoch: 1, now: base, mutate: nil},
		{name: "zero lease epoch", jobID: "job-1", hostID: "host-9", owner: "gateway-1", epoch: 0, now: base, mutate: nil},
		{name: "wrong target", jobID: "job-1", hostID: "host-2", owner: "gateway-1", epoch: 2, now: base, mutate: nil},
		{name: "requeued task", jobID: "job-1", hostID: "host-1", owner: "gateway-1", epoch: 2, now: base, mutate: func(s *dispatchLeaseState) { s.State = "queued" }},
		{name: "terminal task", jobID: "job-1", hostID: "host-1", owner: "gateway-1", epoch: 2, now: base, mutate: func(s *dispatchLeaseState) { s.State = "succeeded" }},
		{name: "missing expiry", jobID: "job-1", hostID: "host-1", owner: "gateway-1", epoch: 2, now: base, mutate: func(s *dispatchLeaseState) { s.LeaseExpiresAt = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := valid
			if tc.mutate != nil {
				tc.mutate(&st)
			}
			if err := dispatchLeaseEligible(tc.jobID, tc.hostID, tc.owner, tc.epoch, tc.now, st); !errors.Is(err, ErrDispatchLease) {
				t.Fatalf("error = %v, want ErrDispatchLease", err)
			}
		})
	}
}
