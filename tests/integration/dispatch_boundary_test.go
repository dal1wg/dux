package integration

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"dux/internal/master/gateway"
	"dux/internal/minion"
	minionv1 "dux/internal/proto/minion/v1"
	"dux/internal/store"
)

func startCustomDispatchGateway(t *testing.T, env *discoveryEnv, clock func() time.Time, poll, lease time.Duration) (*gateway.Server, string, *testCA) {
	t.Helper()
	ca := newTestCA(t)
	serverCerts := ca.issueServerCert(t)
	serverTLS, err := gateway.ServerTLSConfig(serverCerts.CertFile, serverCerts.KeyFile, serverCerts.CAFile)
	if err != nil {
		t.Fatalf("gateway server TLS: %v", err)
	}
	gw := gateway.NewServer(env.app.Manager(), gateway.Config{
		GatewayID:            "gateway-1",
		HeartbeatInterval:    30 * time.Second,
		OfflineTimeout:       90 * time.Second,
		DispatchPollInterval: poll,
		JobLeaseDuration:     lease,
		JobDeadline:          5 * time.Minute,
		Clock:                clock,
		Logger:               quietLogger(),
	})
	addr, _ := startGatewayListener(t, gw, serverTLS)
	return gw, addr, ca
}

func approvedRuntimeHostForDispatch(t *testing.T, env *discoveryEnv, ca *testCA, name string, notAfter time.Time) (string, clientCert) {
	t.Helper()
	hostID := env.createApprovedHost(t, env.admin, env.idcA, name)
	cert := ca.issueClientCert(t, hostID)
	registerCert(t, env.admin, hostID, store.CertPurposeRuntime, cert.Fingerprint, notAfter, http.StatusCreated)
	return hostID, cert
}

func runForTargets(t *testing.T, fn func(t *testing.T, target databaseTarget)) {
	t.Helper()
	for _, target := range requiredDatabaseTargets(t) {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			fn(t, target)
		})
	}
}

// TestDispatchGuardWithoutBackgroundSweep covers dispatch eligibility with no
// background sweeper running: strict heartbeat boundaries, no per-connection
// global session UPDATE (other stale sessions remain online), old epoch and
// disabled rejection, and no dispatch when the local session is stale.
func TestDispatchGuardWithoutBackgroundSweep(t *testing.T) {
	runForTargets(t, runDispatchGuardWithoutBackgroundSweep)
}

func runDispatchGuardWithoutBackgroundSweep(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnv(t, target)
	ctx := context.Background()
	db, driver := env.db, env.driver
	base := env.base
	notAfter := base.Add(24 * time.Hour)

	// Custom gateway uses the discoveryEnv clock (base initially) and does not
	// run App.Serve, so no background sweeper is active.
	gw, gwAddr, ca := startCustomDispatchGateway(t, env, env.nowTime, 100*time.Millisecond, 60*time.Second)
	_ = gw

	// --- Strict heartbeat boundary in claim transaction (no sweep). ---
	boundaryRejectHost := env.createApprovedHost(t, env.admin, env.idcA, "dg-boundary-reject")
	boundaryRejectSess, err := store.ConnectSession(ctx, db, driver, boundaryRejectHost, strings.Repeat("1", 64), "gateway-1", base)
	if err != nil {
		t.Fatalf("connect boundary-reject session: %v", err)
	}
	rejectRun := env.mustSubmitDiscovery(t, []string{boundaryRejectHost}, "dg-boundary-reject")
	var rejectJob store.Job
	waitFor(t, func() bool {
		jobs, err := store.ListJobsByRun(ctx, db, driver, rejectRun)
		if err != nil || len(jobs) == 0 {
			return false
		}
		rejectJob = jobs[0]
		return true
	})
	// Exactly at offlineTimeout the session is expired (strict boundary).
	claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", boundaryRejectHost, boundaryRejectSess.Epoch, 90*time.Second, 10, base.Add(90*time.Second), 30*time.Second)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("claim at exact heartbeat boundary = %d err=%v, want 0", len(claimed), err)
	}
	if err := store.CheckDispatchSession(ctx, db, driver, "gateway-1", boundaryRejectHost, boundaryRejectSess.Epoch, 90*time.Second, base.Add(90*time.Second)); !errors.Is(err, store.ErrDispatchSession) {
		t.Fatalf("CheckDispatchSession at exact boundary = %v, want ErrDispatchSession", err)
	}
	if err := store.CheckDispatchSession(ctx, db, driver, "gateway-1", boundaryRejectHost, boundaryRejectSess.Epoch, 90*time.Second, base.Add(90*time.Second-time.Microsecond)); err != nil {
		t.Fatalf("CheckDispatchSession just inside boundary = %v", err)
	}
	reloaded, err := store.GetJob(ctx, db, driver, rejectJob.ID)
	if err != nil || reloaded.State != "queued" {
		t.Fatalf("job state after boundary rejection = %+v err=%v", reloaded, err)
	}
	if sessRow, err := store.GetSessionByHostID(ctx, db, driver, boundaryRejectHost); err != nil || sessRow.Status != store.SessionStatusOnline {
		t.Fatalf("session status without sweep = %+v err=%v, want online", sessRow, err)
	}

	// Just inside the boundary still claims with no background sweep.
	boundaryAcceptHost := env.createApprovedHost(t, env.admin, env.idcA, "dg-boundary-accept")
	boundaryAcceptSess, err := store.ConnectSession(ctx, db, driver, boundaryAcceptHost, strings.Repeat("2", 64), "gateway-1", base)
	if err != nil {
		t.Fatalf("connect boundary-accept session: %v", err)
	}
	acceptRun := env.mustSubmitDiscovery(t, []string{boundaryAcceptHost}, "dg-boundary-accept")
	var acceptJob store.Job
	waitFor(t, func() bool {
		jobs, err := store.ListJobsByRun(ctx, db, driver, acceptRun)
		if err != nil || len(jobs) == 0 {
			return false
		}
		acceptJob = jobs[0]
		return true
	})
	acceptNow := base.Add(89 * time.Second)
	claimed, err = store.ClaimJobsForSession(ctx, db, driver, "gateway-1", boundaryAcceptHost, boundaryAcceptSess.Epoch, 90*time.Second, 10, acceptNow, 30*time.Second)
	if err != nil || len(claimed) != 1 || claimed[0].ID != acceptJob.ID {
		t.Fatalf("claim just inside heartbeat boundary = %+v err=%v", claimed, err)
	}
	if ok, err := store.HeartbeatSession(ctx, db, driver, boundaryAcceptHost, boundaryAcceptSess.Epoch, acceptNow); err != nil || !ok {
		t.Fatalf("refresh session for lease boundary checks: ok=%v err=%v", ok, err)
	}

	leaseEpoch := claimed[0].LeaseEpoch
	leaseExpires := claimed[0].LeaseExpiresAt
	if leaseExpires == nil {
		t.Fatalf("claimed job has no lease expiry")
	}
	if err := store.CheckDispatchSend(ctx, db, driver, "gateway-1", boundaryAcceptHost, boundaryAcceptSess.Epoch, acceptJob.ID, leaseEpoch, 90*time.Second, leaseExpires.Add(-time.Microsecond)); err != nil {
		t.Fatalf("CheckDispatchSend before lease expiry = %v", err)
	}
	// Exactly at lease expiry is invalid (strictly valid lease required).
	if err := store.CheckDispatchSend(ctx, db, driver, "gateway-1", boundaryAcceptHost, boundaryAcceptSess.Epoch, acceptJob.ID, leaseEpoch, 90*time.Second, *leaseExpires); !errors.Is(err, store.ErrDispatchLease) {
		t.Fatalf("CheckDispatchSend at lease expiry = %v, want ErrDispatchLease", err)
	}

	// --- Old epoch and disabled host cannot claim or pass dispatch checks. ---
	oldHost := env.createApprovedHost(t, env.admin, env.idcA, "dg-old-epoch")
	oldSess, err := store.ConnectSession(ctx, db, driver, oldHost, strings.Repeat("3", 64), "gateway-1", base)
	if err != nil {
		t.Fatalf("connect old-epoch session: %v", err)
	}
	oldRun := env.mustSubmitDiscovery(t, []string{oldHost}, "dg-old-epoch")
	waitFor(t, func() bool {
		jobs, err := store.ListJobsByRun(ctx, db, driver, oldRun)
		return err == nil && len(jobs) == 1
	})
	if err := store.CheckDispatchSession(ctx, db, driver, "gateway-1", oldHost, oldSess.Epoch+1, 90*time.Second, base); !errors.Is(err, store.ErrDispatchSession) {
		t.Fatalf("CheckDispatchSession mismatched epoch = %v", err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", oldHost, oldSess.Epoch+1, 90*time.Second, 10, base, 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("claim mismatched epoch = %d err=%v", len(claimed), err)
	}
	// Reconnect bumps epoch: old epoch rejected, current epoch claims.
	reconnected, err := store.ConnectSession(ctx, db, driver, oldHost, strings.Repeat("3", 64), "gateway-1", base.Add(time.Second))
	if err != nil || reconnected.Epoch != oldSess.Epoch+1 {
		t.Fatalf("reconnect session = %+v err=%v", reconnected, err)
	}
	if err := store.CheckDispatchSession(ctx, db, driver, "gateway-1", oldHost, oldSess.Epoch, 90*time.Second, base.Add(time.Second)); !errors.Is(err, store.ErrDispatchSession) {
		t.Fatalf("CheckDispatchSession old epoch after reconnect = %v", err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", oldHost, oldSess.Epoch, 90*time.Second, 10, base.Add(time.Second), 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("claim old epoch after reconnect = %d err=%v", len(claimed), err)
	}
	// The compatibility entry must fail closed without an epoch and must not
	// bypass validation with a stale epoch.
	if _, err := store.ClaimJobs(ctx, db, driver, "gateway-1", oldHost, 10, base.Add(time.Second), 30*time.Second); !errors.Is(err, store.ErrClaimEpochRequired) {
		t.Fatalf("epoch-less compatibility claim err = %v, want ErrClaimEpochRequired", err)
	}
	if claimed, err := store.ClaimJobs(ctx, db, driver, "gateway-1", oldHost, 10, base.Add(time.Second), 30*time.Second, oldSess.Epoch); err != nil || len(claimed) != 0 {
		t.Fatalf("compat claim with old epoch = %d err=%v", len(claimed), err)
	}
	if err := store.CheckDispatchSession(ctx, db, driver, "gateway-1", oldHost, reconnected.Epoch, 90*time.Second, base.Add(time.Second)); err != nil {
		t.Fatalf("CheckDispatchSession current epoch = %v", err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", oldHost, reconnected.Epoch, 90*time.Second, 10, base.Add(time.Second), 30*time.Second); err != nil || len(claimed) != 1 {
		t.Fatalf("claim current epoch = %d err=%v", len(claimed), err)
	}

	disabledHost := env.createApprovedHost(t, env.admin, env.idcA, "dg-disabled")
	disabledSess, err := store.ConnectSession(ctx, db, driver, disabledHost, strings.Repeat("4", 64), "gateway-1", base)
	if err != nil {
		t.Fatalf("connect disabled host session: %v", err)
	}
	disabledRun := env.mustSubmitDiscovery(t, []string{disabledHost}, "dg-disabled-job")
	waitFor(t, func() bool {
		jobs, err := store.ListJobsByRun(ctx, db, driver, disabledRun)
		return err == nil && len(jobs) == 1
	})
	if err := store.DisableHost(ctx, db, driver, disabledHost, "admin", base); err != nil {
		t.Fatalf("disable host: %v", err)
	}
	if err := store.CheckDispatchSession(ctx, db, driver, "gateway-1", disabledHost, disabledSess.Epoch, 90*time.Second, base); !errors.Is(err, store.ErrDispatchSession) {
		t.Fatalf("CheckDispatchSession disabled host = %v", err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", disabledHost, disabledSess.Epoch, 90*time.Second, 10, base, 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("claim disabled host = %d err=%v", len(claimed), err)
	}

	// --- Per-connection pump does not run a global stale-session UPDATE. ---
	// hostOther is an online session already older than the heartbeat window
	// (no sweeper runs). Dispatching to hostFresh must leave hostOther online.
	otherHost := env.createApprovedHost(t, env.admin, env.idcA, "dg-other-stale")
	otherLastSeen := base.Add(-100 * time.Second)
	if _, err := store.ConnectSession(ctx, db, driver, otherHost, strings.Repeat("5", 64), "gateway-1", otherLastSeen); err != nil {
		t.Fatalf("connect other stale session: %v", err)
	}
	freshHost, freshCert := approvedRuntimeHostForDispatch(t, env, ca, "dg-fresh", notAfter)
	freshSess := openMinionSession(t, gwAddr, freshHost, freshCert, "1.2.3", []string{"discovery"})
	if !freshSess.Approved() {
		t.Fatalf("fresh session not approved: %#v", freshSess.Welcome)
	}
	env.mustSubmitDiscovery(t, []string{freshHost}, "dg-fresh-job")
	frame := recvWithTimeout(t, freshSess)
	if frame.GetDispatch() == nil {
		t.Fatalf("fresh host did not receive Dispatch: %#v", frame)
	}
	otherRow, err := store.GetSessionByHostID(ctx, db, driver, otherHost)
	if err != nil || otherRow.Status != store.SessionStatusOnline || !otherRow.LastSeen.Equal(otherLastSeen) {
		t.Fatalf("per-connection pump mutated unrelated stale session: %+v err=%v", otherRow, err)
	}

	// --- Without background sweep a stale session receives no dispatch. ---
	staleHost, staleCert := approvedRuntimeHostForDispatch(t, env, ca, "dg-stale", notAfter)
	staleSess := openMinionSession(t, gwAddr, staleHost, staleCert, "1.2.3", []string{"discovery"})
	if !staleSess.Approved() {
		t.Fatalf("stale host session not approved: %#v", staleSess.Welcome)
	}
	env.advance(91 * time.Second)
	staleRun := env.mustSubmitDiscovery(t, []string{staleHost}, "dg-stale-job")
	staleCh := recvFrameAsync(staleSess)
	select {
	case rr := <-staleCh:
		if rr.err != nil {
			t.Fatalf("stale session closed unexpectedly: %v", rr.err)
		}
		t.Fatalf("stale session received frame without background sweep: %#v", rr.frame)
	case <-time.After(700 * time.Millisecond):
	}
	staleJobs, err := store.ListJobsByRun(ctx, db, driver, staleRun)
	if err != nil || len(staleJobs) != 1 || staleJobs[0].State != "queued" {
		t.Fatalf("stale host job = %+v err=%v, want queued", staleJobs, err)
	}
	staleRow, err := store.GetSessionByHostID(ctx, db, driver, staleHost)
	if err != nil || staleRow.Status != store.SessionStatusOnline {
		t.Fatalf("stale session mutated without background sweep: %+v err=%v", staleRow, err)
	}
	if otherRow, err := store.GetSessionByHostID(ctx, db, driver, otherHost); err != nil || otherRow.Status != store.SessionStatusOnline {
		t.Fatalf("unrelated stale session mutated: %+v err=%v", otherRow, err)
	}
	gw.DisconnectHost(staleHost)
	gw.DisconnectHost(freshHost)
}

// TestDispatchBatchBoundaryAndOldResultReplay covers batch sends with a fresh
// clock per send: the first job is dispatched, a later send crossing the
// heartbeat boundary is not dispatched and the dispatch stream closes; old
// results from the already dispatched job remain commitable via reconnect.
func TestDispatchBatchBoundaryAndOldResultReplay(t *testing.T) {
	runForTargets(t, runDispatchBatchBoundaryAndOldResultReplay)
}

func runDispatchBatchBoundaryAndOldResultReplay(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnv(t, target)
	ctx := context.Background()
	db, driver := env.db, env.driver
	base := env.base

	var (
		gwMu  sync.Mutex
		gwCur = base
		gwSeq []time.Time
	)
	gwClock := func() time.Time {
		gwMu.Lock()
		defer gwMu.Unlock()
		if len(gwSeq) > 0 {
			t := gwSeq[0]
			gwSeq = gwSeq[1:]
			gwCur = t
			return t
		}
		return gwCur
	}
	arm := func(times ...time.Time) {
		gwMu.Lock()
		gwSeq = append([]time.Time(nil), times...)
		gwMu.Unlock()
	}
	setClock := func(ts time.Time) {
		gwMu.Lock()
		gwSeq = nil
		gwCur = ts
		gwMu.Unlock()
	}
	_, gwAddr, ca := startCustomDispatchGateway(t, env, gwClock, 800*time.Millisecond, 60*time.Second)
	hostID, cert := approvedRuntimeHostForDispatch(t, env, ca, "dg-batch", base.Add(24*time.Hour))

	run1 := env.mustSubmitDiscovery(t, []string{hostID}, "dg-batch-1")
	run2 := env.mustSubmitDiscovery(t, []string{hostID}, "dg-batch-2")
	var jobIDs []string
	for _, runID := range []string{run1, run2} {
		jobs, err := store.ListJobsByRun(ctx, db, driver, runID)
		if err != nil || len(jobs) != 1 {
			t.Fatalf("batch run %s jobs = %+v err=%v", runID, jobs, err)
		}
		jobIDs = append(jobIDs, jobs[0].ID)
	}

	sess := openMinionSession(t, gwAddr, hostID, cert, "1.2.3", []string{"discovery"})
	if !sess.Approved() {
		t.Fatalf("batch session not approved: %#v", sess.Welcome)
	}
	// Next pump tick: claim at base (call 1), job1 send-check at base+1s
	// (call 2, still fresh), job2 send-check at base+91s (call 3, stale).
	arm(base, base.Add(time.Second), base.Add(91*time.Second))

	first := recvWithTimeout(t, sess)
	dispatch := first.GetDispatch()
	if dispatch == nil {
		t.Fatalf("first batch frame is not Dispatch: %#v", first)
	}
	if dispatch.JobId != jobIDs[0] && dispatch.JobId != jobIDs[1] {
		t.Fatalf("dispatch job = %q, want one of %v", dispatch.JobId, jobIDs)
	}
	// The second send must not happen; the stream must close after the abort.
	closeCh := recvFrameAsync(sess)
	select {
	case rr := <-closeCh:
		if rr.err == nil {
			t.Fatalf("unexpected second frame after batch boundary abort: %#v", rr.frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("dispatch stream did not close after batch boundary abort")
	}
	var sentJobID, unsentJobID string
	for _, id := range jobIDs {
		if id == dispatch.JobId {
			sentJobID = id
		} else {
			unsentJobID = id
		}
	}
	sentJob, err := store.GetJob(ctx, db, driver, sentJobID)
	if err != nil || sentJob.State != "dispatched" {
		t.Fatalf("sent job = %+v err=%v", sentJob, err)
	}
	unsentJob, err := store.GetJob(ctx, db, driver, unsentJobID)
	if err != nil || unsentJob.ResultID != "" || unsentJob.State != "dispatched" {
		t.Fatalf("unsent job was finalized unexpectedly: %+v err=%v", unsentJob, err)
	}

	// Reconnect with the clock reset inside lease validity; report the old
	// result from the first job. It must commit and be acknowledged even though
	// dispatch aborted in the previous stream.
	setClock(base.Add(2 * time.Second))
	reconnected := openMinionSession(t, gwAddr, hostID, cert, "1.2.3", []string{"discovery"})
	if !reconnected.Approved() || reconnected.Epoch() <= sess.Epoch() {
		t.Fatalf("reconnected session = %#v", reconnected.Welcome)
	}
	if err := reconnected.SendResult(minion.ExecutionResult{
		JobID:        dispatch.JobId,
		Attempt:      dispatch.Attempt,
		ParamsDigest: dispatch.ParamsDigest,
		ResultID:     "old-result-1",
		Outcome:      minion.OutcomeSucceeded,
		Payload:      []byte(`{"ok":true}`),
	}); err != nil {
		t.Fatalf("send old result on reconnect: %v", err)
	}
	ackFrame := recvWithTimeout(t, reconnected)
	ack := ackFrame.GetResultAck()
	if ack == nil || ack.ResultId != "old-result-1" || !ack.Committed || ack.Duplicate {
		t.Fatalf("old result ack after boundary abort = %#v", ackFrame)
	}
	sentJob, err = store.GetJob(ctx, db, driver, sentJobID)
	if err != nil || sentJob.State != "succeeded" || sentJob.ResultID != "old-result-1" {
		t.Fatalf("sent job after old result commit = %+v err=%v", sentJob, err)
	}
	_ = minionv1.JobOutcome_JOB_OUTCOME_SUCCEEDED
}
