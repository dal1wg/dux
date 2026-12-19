package gateway

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"google.golang.org/grpc"

	minionv1 "dux/internal/proto/minion/v1"
	"dux/internal/store"
)

type fakeBidiStream struct {
	grpc.ServerStream
	sent    []*minionv1.MasterFrame
	sendErr error
}

func (f *fakeBidiStream) Context() context.Context { return context.Background() }

func (f *fakeBidiStream) Send(frame *minionv1.MasterFrame) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, frame)
	return nil
}

func (f *fakeBidiStream) Recv() (*minionv1.AgentFrame, error) { return nil, io.EOF }

type sendCheckRecord struct {
	now time.Time
	job string
}

type fakeDispatchStore struct {
	runDeadline    *time.Time
	checkSessionFn func(owner, hostID string, epoch int64, offlineTimeout time.Duration, now time.Time) error
	claimFn        func(owner, hostID string, epoch int64, offlineTimeout time.Duration, now time.Time) ([]store.Job, error)
	checkSendFn    func(owner, hostID string, epoch int64, jobID string, leaseEpoch int64, offlineTimeout time.Duration, now time.Time) error

	sessionChecks []time.Time
	claimCalls    []time.Time
	sendChecks    []sendCheckRecord
	lastOwner     string
	lastHostID    string
	lastEpoch     int64
	lastTimeout   time.Duration
}

func (f *fakeDispatchStore) CheckDispatchSession(_ context.Context, _ store.DBTX, _ store.Driver, owner, hostID string, epoch int64, offlineTimeout time.Duration, now time.Time) error {
	f.sessionChecks = append(f.sessionChecks, now)
	f.lastOwner, f.lastHostID, f.lastEpoch, f.lastTimeout = owner, hostID, epoch, offlineTimeout
	if f.checkSessionFn != nil {
		return f.checkSessionFn(owner, hostID, epoch, offlineTimeout, now)
	}
	return nil
}

func (f *fakeDispatchStore) ClaimJobsForSession(_ context.Context, _ *sql.DB, _ store.Driver, owner, hostID string, epoch int64, offlineTimeout time.Duration, _ int, now time.Time, _ time.Duration) ([]store.Job, error) {
	f.claimCalls = append(f.claimCalls, now)
	f.lastOwner, f.lastHostID, f.lastEpoch, f.lastTimeout = owner, hostID, epoch, offlineTimeout
	if f.claimFn != nil {
		return f.claimFn(owner, hostID, epoch, offlineTimeout, now)
	}
	return []store.Job{}, nil
}

func (f *fakeDispatchStore) DispatchRunDeadline(_ context.Context, _ store.DBTX, _ store.Driver, owner, hostID string, epoch int64, jobID string, leaseEpoch int64, offlineTimeout time.Duration, now time.Time) (*time.Time, error) {
	f.sendChecks = append(f.sendChecks, sendCheckRecord{now: now, job: jobID})
	f.lastOwner, f.lastHostID, f.lastEpoch, f.lastTimeout = owner, hostID, epoch, offlineTimeout
	if f.checkSendFn != nil {
		return f.runDeadline, f.checkSendFn(owner, hostID, epoch, jobID, leaseEpoch, offlineTimeout, now)
	}
	return f.runDeadline, nil
}

func newFakePumpServer(clock func() time.Time, fake *fakeDispatchStore) *Server {
	s := NewServer(nil, Config{
		GatewayID:            "gateway-1",
		HeartbeatInterval:    30 * time.Second,
		OfflineTimeout:       90 * time.Second,
		DispatchPollInterval: 200 * time.Millisecond,
		JobLeaseDuration:     60 * time.Second,
		JobDeadline:          5 * time.Minute,
		Clock:                clock,
		Logger:               slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	s.dispatch = fake
	return s
}

func seqClock(times ...time.Time) func() time.Time {
	idx := 0
	return func() time.Time {
		if idx >= len(times) {
			return times[len(times)-1]
		}
		t := times[idx]
		idx++
		return t
	}
}

func testJobs(n int) []store.Job {
	jobs := make([]store.Job, 0, n)
	for i := 1; i <= n; i++ {
		jobs = append(jobs, store.Job{
			ID:           "job-" + string(rune('0'+i)),
			Attempt:      1,
			ActionKey:    "discover",
			ParamsDigest: "digest-" + string(rune('0'+i)),
			ParamsJSON:   `{"roots":["/etc/redis"]}`,
			State:        "dispatched",
			LeaseOwner:   "gateway-1",
			LeaseEpoch:   int64(i),
		})
	}
	return jobs
}

// TestPumpDispatchBatchBoundaryAbortsBeforeSend verifies that the gateway uses
// a fresh clock before each stream.Send and aborts the batch when a later send
// would cross the heartbeat boundary, without sending the remaining jobs.
func TestPumpDispatchBatchBoundaryAbortsBeforeSend(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	claimTime, firstSend, secondSend := base, base.Add(time.Second), base.Add(91*time.Second)
	jobs := testJobs(2)
	fake := &fakeDispatchStore{
		checkSendFn: func(_ string, _ string, _ int64, jobID string, _ int64, _ time.Duration, _ time.Time) error {
			if jobID == "job-2" {
				return store.ErrDispatchSession
			}
			return nil
		},
		claimFn: func(_ string, _ string, _ int64, _ time.Duration, _ time.Time) ([]store.Job, error) {
			return jobs, nil
		},
	}
	s := newFakePumpServer(seqClock(claimTime, firstSend, secondSend), fake)
	stream := &fakeBidiStream{}
	if keep := s.pumpDispatch(stream, nil, store.DriverMySQL, "host-1", 3); keep {
		t.Fatalf("pumpDispatch kept stream after boundary abort")
	}
	if len(stream.sent) != 1 {
		t.Fatalf("sent frames = %d, want 1", len(stream.sent))
	}
	dispatch := stream.sent[0].GetDispatch()
	if dispatch == nil || dispatch.JobId != "job-1" {
		t.Fatalf("first frame = %#v", stream.sent[0])
	}
	if got := dispatch.Deadline.AsTime(); !got.Equal(firstSend.Add(5 * time.Minute)) {
		t.Fatalf("dispatch deadline = %v, want fresh send time + job deadline %v", got, firstSend.Add(5*time.Minute))
	}
	if dispatch.ResourceFence != 1 || dispatch.Attempt != 1 {
		t.Fatalf("dispatch fields = %#v", dispatch)
	}
	if len(fake.sessionChecks) != 1 || !fake.sessionChecks[0].Equal(claimTime) {
		t.Fatalf("session checks = %v, want [%v]", fake.sessionChecks, claimTime)
	}
	if len(fake.claimCalls) != 1 || !fake.claimCalls[0].Equal(claimTime) {
		t.Fatalf("claim calls = %v, want [%v]", fake.claimCalls, claimTime)
	}
	if len(fake.sendChecks) != 2 || !fake.sendChecks[0].now.Equal(firstSend) || !fake.sendChecks[1].now.Equal(secondSend) {
		t.Fatalf("send checks = %#v", fake.sendChecks)
	}
	if fake.lastOwner != "gateway-1" || fake.lastHostID != "host-1" || fake.lastEpoch != 3 || fake.lastTimeout != 90*time.Second {
		t.Fatalf("dispatch guard scope = owner=%q host=%q epoch=%d timeout=%v", fake.lastOwner, fake.lastHostID, fake.lastEpoch, fake.lastTimeout)
	}
}

func TestPumpDispatchBoundaryFirstJobAndLeaseErrors(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"session boundary", store.ErrDispatchSession},
		{"lease boundary", store.ErrDispatchLease},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeDispatchStore{
				claimFn: func(_ string, _ string, _ int64, _ time.Duration, _ time.Time) ([]store.Job, error) {
					return testJobs(2), nil
				},
				checkSendFn: func(_ string, _ string, _ int64, jobID string, _ int64, _ time.Duration, _ time.Time) error {
					if jobID == "job-1" {
						return tc.err
					}
					return nil
				},
			}
			s := newFakePumpServer(seqClock(base, base.Add(time.Second), base.Add(2*time.Second)), fake)
			stream := &fakeBidiStream{}
			if keep := s.pumpDispatch(stream, nil, store.DriverPostgres, "host-1", 1); keep {
				t.Fatalf("pumpDispatch kept stream after %s", tc.name)
			}
			if len(stream.sent) != 0 {
				t.Fatalf("sent %d frames after first-job boundary failure", len(stream.sent))
			}
			if len(fake.sendChecks) != 1 {
				t.Fatalf("send checks = %d, want 1", len(fake.sendChecks))
			}
		})
	}
}

func TestPumpDispatchSessionGuardBeforeClaim(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name      string
		sessErr   error
		claimErr  error
		wantKeep  bool
		wantClaim int
	}{
		{name: "stale or disabled session keeps stream", sessErr: store.ErrDispatchSession, wantKeep: true, wantClaim: 0},
		{name: "db failure keeps stream", sessErr: store.ErrUnavailable, wantKeep: true, wantClaim: 0},
		{name: "claim failure keeps stream", sessErr: nil, claimErr: store.ErrUnavailable, wantKeep: true, wantClaim: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeDispatchStore{
				checkSessionFn: func(_ string, _ string, _ int64, _ time.Duration, _ time.Time) error { return tc.sessErr },
				claimFn: func(_ string, _ string, _ int64, _ time.Duration, _ time.Time) ([]store.Job, error) {
					if tc.claimErr != nil {
						return nil, tc.claimErr
					}
					return []store.Job{}, nil
				},
			}
			s := newFakePumpServer(seqClock(base), fake)
			stream := &fakeBidiStream{}
			if keep := s.pumpDispatch(stream, nil, store.DriverMySQL, "host-1", 2); keep != tc.wantKeep {
				t.Fatalf("keep = %v, want %v", keep, tc.wantKeep)
			}
			if len(stream.sent) != 0 {
				t.Fatalf("sent %d frames with ineligible/error session", len(stream.sent))
			}
			if len(fake.claimCalls) != tc.wantClaim {
				t.Fatalf("claim calls = %d, want %d", len(fake.claimCalls), tc.wantClaim)
			}
			if tc.sessErr == nil && fake.lastOwner != "gateway-1" || tc.sessErr == nil && fake.lastEpoch != 2 {
				t.Fatalf("guard args owner=%q epoch=%d", fake.lastOwner, fake.lastEpoch)
			}
		})
	}
}

func TestPumpDispatchSendErrorAborts(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	fake := &fakeDispatchStore{
		claimFn: func(_ string, _ string, _ int64, _ time.Duration, _ time.Time) ([]store.Job, error) {
			return testJobs(2), nil
		},
	}
	s := newFakePumpServer(seqClock(base, base.Add(time.Second), base.Add(2*time.Second)), fake)
	stream := &fakeBidiStream{sendErr: errors.New("stream broken")}
	if keep := s.pumpDispatch(stream, nil, store.DriverMySQL, "host-1", 1); keep {
		t.Fatalf("pumpDispatch kept stream after send error")
	}
	if len(fake.sendChecks) != 1 || len(stream.sent) != 0 {
		t.Fatalf("send checks=%d sent=%d", len(fake.sendChecks), len(stream.sent))
	}
}

func TestPumpDispatchFreshClockPerSend(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	times := []time.Time{base, base.Add(time.Second), base.Add(2 * time.Second), base.Add(3 * time.Second)}
	fake := &fakeDispatchStore{
		claimFn: func(_ string, _ string, _ int64, _ time.Duration, _ time.Time) ([]store.Job, error) {
			return testJobs(3), nil
		},
	}
	s := newFakePumpServer(seqClock(times...), fake)
	stream := &fakeBidiStream{}
	if keep := s.pumpDispatch(stream, nil, store.DriverMySQL, "host-1", 1); !keep {
		t.Fatalf("pumpDispatch aborted valid batch")
	}
	if len(stream.sent) != 3 || len(fake.sendChecks) != 3 {
		t.Fatalf("sent=%d checks=%d, want 3/3", len(stream.sent), len(fake.sendChecks))
	}
	for i, frame := range stream.sent {
		d := frame.GetDispatch()
		want := times[i+1].Add(5 * time.Minute)
		if d == nil || !d.Deadline.AsTime().Equal(want) {
			t.Fatalf("frame %d deadline = %#v, want %v", i, d, want)
		}
		if !fake.sendChecks[i].now.Equal(times[i+1]) {
			t.Fatalf("check %d now = %v, want %v", i, fake.sendChecks[i].now, times[i+1])
		}
	}
}

func TestPumpDispatchRunDeadline(t *testing.T) {
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                    string
		runDeadline, afterCheck time.Time
		want                    time.Time
	}{
		{"run deadline is earlier", base.Add(time.Second), base, base.Add(time.Second)},
		{"job deadline is earlier", base.Add(10 * time.Minute), base, base.Add(5 * time.Minute)},
		{"deadline reached while checking the claimed job", base.Add(time.Second), base.Add(time.Second), time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeDispatchStore{
				runDeadline: &tc.runDeadline,
				claimFn: func(string, string, int64, time.Duration, time.Time) ([]store.Job, error) {
					return testJobs(1), nil
				},
			}
			s := newFakePumpServer(seqClock(base, base, tc.afterCheck), fake)
			stream := &fakeBidiStream{}
			if !s.pumpDispatch(stream, nil, store.DriverPostgres, "host-1", 1) {
				t.Fatal("closed healthy stream")
			}
			if tc.want.IsZero() {
				if len(stream.sent) != 0 {
					t.Fatalf("sent %d expired frames", len(stream.sent))
				}
				return
			}
			if len(stream.sent) != 1 || !stream.sent[0].GetDispatch().GetDeadline().AsTime().Equal(tc.want) {
				t.Fatalf("dispatch frames = %v, want deadline %v", stream.sent, tc.want)
			}
		})
	}
}
