package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dux/internal/domain/access"
	"dux/internal/domain/workflow"
	"dux/internal/master"
	"dux/internal/master/gateway"
	"dux/internal/minion"
	"dux/internal/store"
)

const be04TemplateID = "11111111-1111-4111-8111-111111111111"

func TestBE04(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runBE04ForTarget(t, target)
		})
	}
}

func runBE04ForTarget(t *testing.T, target databaseTarget) {
	cfg, db := migratedDB(t, target)
	driver := target.Driver
	ctx := context.Background()

	adminAccountID, _ := seedAccount(t, db, driver, "admin", "admin-pass-1", access.RoleAdmin, []store.GrantScope{{Action: "*", IDCID: "*"}})
	base := time.Now().UTC().Truncate(time.Second)
	var (
		nowMu sync.Mutex
		now   = base
	)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	setNow := func(ts time.Time) {
		nowMu.Lock()
		now = ts
		nowMu.Unlock()
	}

	app, srv := startTestApp(t, cfg, driver, clock)
	if err := store.CreateTemplate(ctx, db, driver, &store.WorkflowTemplate{
		ID: be04TemplateID, Version: 1, Name: "builtin.discover", Definition: `{"steps":["discover"]}`,
	}); err != nil {
		t.Fatalf("create template: %v", err)
	}
	admin := newAPIClient(t, srv.URL)
	admin.login(t, "admin", "admin-pass-1")
	adminSubject := access.Subject{
		ID: adminAccountID, Username: "admin", Role: access.RoleAdmin,
		Grants: []access.Grant{{Action: "*", IDC: "*"}},
	}

	idcA := createIDC(t, admin, "idc-a")
	idcB := createIDC(t, admin, "idc-b")
	_, _ = seedAccount(t, db, driver, "dba-a", "dba-a-pass-1", access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: idcA}})
	dbaA := newAPIClient(t, srv.URL)
	dbaA.login(t, "dba-a", "dba-a-pass-1")

	hostA := createHost(t, admin, idcA, "host-a")
	hostA2 := createHost(t, admin, idcA, "host-a2")
	hostA3 := createHost(t, admin, idcA, "host-a3")
	hostB := createHost(t, admin, idcB, "host-b")
	scopeHostA := createHost(t, admin, idcA, "host-scope-a")
	scopeHostB := createHost(t, admin, idcB, "host-scope-b")

	submit := func(key, params string, targets []master.RunTarget, allowedPartial bool, actionClass string) (*master.SubmitOutcome, error) {
		return app.Runs().Submit(ctx, master.SubmitRequest{
			Actor:           adminSubject,
			TemplateID:      be04TemplateID,
			TemplateVersion: 1,
			Operation:       "discovery.submit",
			IdempotencyKey:  key,
			RequestID:       "req-be04-" + key,
			Targets:         targets,
			AllowedPartial:  allowedPartial,
			StepKey:         "discover",
			ActionKey:       "discover",
			ActionClass:     actionClass,
			ParamsJSON:      params,
			AuthorizeAction: access.ActionDiscoverySubmit,
			AuditAction:     "discovery.submit",
		})
	}
	targetOf := func(hostID, idcID string) master.RunTarget {
		return master.RunTarget{HostID: hostID, IDCID: idcID, TargetType: access.TargetHost}
	}

	// --- AC1: idempotency replays, conflicts, scope-filtered run queries.
	scopeTargets := []master.RunTarget{targetOf(scopeHostA, idcA), targetOf(scopeHostB, idcB)}
	out1, err := submit("scope-key", `{"roots":["/etc/redis"]}`, scopeTargets, false, store.JobClassRead)
	if err != nil || !out1.Created {
		t.Fatalf("first submit = %+v err=%v", out1, err)
	}
	out2, err := submit("scope-key", `{"roots":["/etc/redis"]}`, scopeTargets, false, store.JobClassRead)
	if err != nil || out2.Created || out2.RunID != out1.RunID {
		t.Fatalf("replay submit = %+v err=%v", out2, err)
	}
	if _, err := submit("scope-key", `{"roots":["/etc/other"]}`, scopeTargets, false, store.JobClassRead); !errors.Is(err, master.ErrIdempotencyConflict) {
		t.Fatalf("same key different body err = %v", err)
	}
	if _, err := submit("", `{}`, scopeTargets, false, store.JobClassRead); !errors.Is(err, master.ErrIdempotencyKeyRequired) {
		t.Fatalf("missing idempotency key err = %v", err)
	}
	// Count runs: only the scope run exists.
	var runCount int
	if err := db.QueryRowContext(ctx, store.Rebind(driver, `SELECT COUNT(*) FROM workflow_run`)).Scan(&runCount); err != nil || runCount != 1 {
		t.Fatalf("run count = %d err=%v", runCount, err)
	}

	status, obj, raw := dbaA.do(t, http.MethodGet, "/api/v1/runs/"+out1.RunID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("dba get run = %d %s", status, raw)
	}
	data := dataMap(t, obj)
	results := data["target_results"].([]any)
	if len(results) != 1 || results[0].(map[string]any)["target_id"] != scopeHostA {
		t.Fatalf("scope-filtered target results = %s", raw)
	}
	summary := data["summary"].(map[string]any)
	if summary["total"].(float64) != 1 {
		t.Fatalf("scope-filtered summary = %#v", summary)
	}
	status, obj, _ = admin.do(t, http.MethodGet, "/api/v1/runs/"+out1.RunID, nil, nil)
	if status != http.StatusOK || len(dataMap(t, obj)["target_results"].([]any)) != 2 {
		t.Fatalf("admin run detail = %d %#v", status, obj)
	}
	// A run that only targets IDC B is invisible (404) to DBA A.
	otherRun, err := submit("scope-key-b", `{}`, []master.RunTarget{targetOf(hostB, idcB)}, false, store.JobClassRead)
	if err != nil {
		t.Fatalf("submit idc-b run: %v", err)
	}
	if status, obj, _ := dbaA.do(t, http.MethodGet, "/api/v1/runs/"+otherRun.RunID, nil, nil); status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
		t.Fatalf("cross-IDC run detail = %d %#v", status, obj)
	}
	if status, _, _ := dbaA.do(t, http.MethodGet, "/api/v1/runs/00000000-0000-4000-8000-000000000000", nil, nil); status != http.StatusNotFound {
		t.Fatalf("unknown run = %d", status)
	}

	// --- Gateway + minion executor path: one execution, receipt committed.
	approvedA := approveHost(t, admin, hostA, http.StatusOK)
	if approvedA["status"] != store.HostStatusApproved {
		t.Fatalf("approve hostA: %#v", approvedA)
	}
	approveHost(t, admin, hostA2, http.StatusOK)
	approveHost(t, admin, hostA3, http.StatusOK)
	ca := newTestCA(t)
	serverCerts := ca.issueServerCert(t)
	serverTLS, err := gateway.ServerTLSConfig(serverCerts.CertFile, serverCerts.KeyFile, serverCerts.CAFile)
	if err != nil {
		t.Fatalf("gateway tls: %v", err)
	}
	gwAddr, _ := startGatewayListener(t, app.Gateway(), serverTLS)
	certA := ca.issueClientCert(t, hostA)
	registerCert(t, admin, hostA, store.CertPurposeRuntime, certA.Fingerprint, base.Add(24*time.Hour), http.StatusCreated)

	journal, err := minion.OpenJournal(t.TempDir() + "/minion-a.db")
	if err != nil {
		t.Fatalf("open minion journal: %v", err)
	}
	defer func() { _ = journal.Close() }()
	exec := minion.NewExecutor(journal)
	var actionCalls atomic.Int32
	exec.Register("discover", minion.ActionClassRead, func(ctx context.Context, d minion.Dispatch) (string, []byte, string, error) {
		actionCalls.Add(1)
		return minion.OutcomeSucceeded, []byte(`{"observations":1}`), "", nil
	})
	minionClient, err := minion.NewClient(minion.Config{
		HostID: hostA, GatewayAddr: gwAddr, TLSConfig: certA.TLSConfig,
		AgentVersion: "1.2.3", Capabilities: []string{"discovery"},
		HeartbeatInterval: 100 * time.Millisecond, MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
		Logger: quietLogger(), Executor: exec,
	})
	if err != nil {
		t.Fatalf("minion client: %v", err)
	}
	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()
	sessA, err := minionClient.Open(sessCtx)
	if err != nil {
		t.Fatalf("minion open: %v", err)
	}
	defer func() { _ = sessA.Close() }()
	go func() { _ = sessA.Serve(sessCtx, exec) }()
	waitFor(t, func() bool { _, ok := app.Gateway().ActiveEpoch(hostA); return ok })

	// hostA2 fails with DISK_FULL (simulated committed agent failure), making
	// the batch partial because allowed_partial is true.
	partialRun, err := submit("partial-key", `{"mode":"partial"}`, []master.RunTarget{targetOf(hostA, idcA), targetOf(hostA2, idcA)}, true, store.JobClassRead)
	if err != nil {
		t.Fatalf("submit partial: %v", err)
	}
	// First worker pass sees the job pending and releases the step lease.
	if _, err := app.Worker().ProcessOnce(ctx); err != nil {
		t.Fatalf("worker initial pass: %v", err)
	}
	waitFor(t, func() bool {
		jobs, err := store.ListJobsByRun(ctx, db, driver, partialRun.RunID)
		if err != nil {
			return false
		}
		for _, j := range jobs {
			if j.TargetID == hostA && workflow.JobState(j.State) == workflow.JobSucceeded {
				return true
			}
		}
		return false
	})
	if actionCalls.Load() != 1 {
		t.Fatalf("action calls after gateway dispatch = %d, want 1", actionCalls.Load())
	}
	// Agent journal cleared payload after ack, retaining dedup outcome.
	waitFor(t, func() bool {
		jobs, _ := store.ListJobsByRun(ctx, db, driver, partialRun.RunID)
		for _, j := range jobs {
			if j.TargetID != hostA {
				continue
			}
			rec, err := journal.Get(ctx, j.ID)
			return err == nil && rec.Acked && rec.Payload == nil && rec.Outcome == minion.OutcomeSucceeded
		}
		return false
	})
	// Commit hostA2's DISK_FULL failure directly through the store with a
	// current host session (as the gateway would).
	sessionA2, err := store.ConnectSession(ctx, db, driver, hostA2, strings.Repeat("c", 64), "gateway-1", now)
	if err != nil {
		t.Fatalf("connect session hostA2: %v", err)
	}
	jobsPartial, _ := store.ListJobsByRun(ctx, db, driver, partialRun.RunID)
	var jobA2, jobA1 store.Job
	for _, j := range jobsPartial {
		if j.TargetID == hostA2 {
			jobA2 = j
		}
		if j.TargetID == hostA {
			jobA1 = j
		}
	}
	// Missing and zero epochs fail closed on the compatibility entry.
	if _, err := store.ClaimJobs(ctx, db, driver, "gateway-1", hostA2, 1, now, 60*time.Second); !errors.Is(err, store.ErrClaimEpochRequired) {
		t.Fatalf("epoch-less ClaimJobs err = %v, want ErrClaimEpochRequired", err)
	}
	if _, err := store.ClaimJobs(ctx, db, driver, "gateway-1", hostA2, 1, now, 60*time.Second, 0); !errors.Is(err, store.ErrClaimEpochRequired) {
		t.Fatalf("zero-epoch ClaimJobs err = %v, want ErrClaimEpochRequired", err)
	}
	claimed, err := store.ClaimJobs(ctx, db, driver, "gateway-1", hostA2, 1, now, 60*time.Second, sessionA2.Epoch)
	if err != nil || len(claimed) != 1 || claimed[0].ID != jobA2.ID {
		t.Fatalf("claim hostA2 job = %+v err=%v", claimed, err)
	}
	jobA2 = claimed[0]
	ackDisk, err := store.CommitJobResult(ctx, db, driver, hostA2, sessionA2.Epoch, store.JobResult{
		JobID: jobA2.ID, Attempt: uint32(jobA2.Attempt), ParamsDigest: jobA2.ParamsDigest,
		ResultID: "res-disk-full", Outcome: string(workflow.JobFailed), ErrorCode: "DISK_FULL",
	}, now)
	if err != nil || !ackDisk.Committed || ackDisk.Duplicate {
		t.Fatalf("commit disk full result = %+v err=%v", ackDisk, err)
	}

	// Duplicate result commit returns a duplicate ack without rewriting.
	dupAck, err := store.CommitJobResult(ctx, db, driver, hostA, int64(sessA.Epoch()), store.JobResult{
		JobID: jobA1.ID, Attempt: uint32(jobA1.Attempt), ParamsDigest: jobA1.ParamsDigest,
		ResultID: jobA1.ResultID, Outcome: string(workflow.JobSucceeded), EvidenceDigest: jobA1.EvidenceDigest,
	}, now)
	if err != nil || !dupAck.Committed || !dupAck.Duplicate {
		t.Fatalf("duplicate commit ack = %+v err=%v (job=%+v)", dupAck, err, jobA1)
	}
	// Conflicting duplicate (different result id) is rejected.
	conflictAck, err := store.CommitJobResult(ctx, db, driver, hostA, int64(sessA.Epoch()), store.JobResult{
		JobID: jobA1.ID, Attempt: uint32(jobA1.Attempt), ParamsDigest: jobA1.ParamsDigest,
		ResultID: "different-result", Outcome: string(workflow.JobFailed), ErrorCode: "TAMPERED",
	}, now)
	if err != nil || conflictAck.Committed || conflictAck.ConflictCode != "RESULT_CONFLICT" {
		t.Fatalf("conflict result ack = %+v err=%v", conflictAck, err)
	}
	// Late progress after terminal success cannot regress the job.
	if updated, err := store.UpdateJobProgress(ctx, db, driver, hostA, int64(sessA.Epoch()), jobA1.ID, uint32(jobA1.Attempt), workflow.EventJobProgress, now); err != nil || updated {
		t.Fatalf("late progress updated=%v err=%v", updated, err)
	}
	reloaded, err := store.GetJob(ctx, db, driver, jobA1.ID)
	if err != nil || reloaded.State != string(workflow.JobSucceeded) || reloaded.ResultID != jobA1.ResultID {
		t.Fatalf("job after late progress = %+v err=%v", reloaded, err)
	}

	// Advance clock past the worker's retry delay and finalize the partial run.
	setNow(base.Add(2 * time.Second))
	for i := 0; i < 5; i++ {
		if _, err := app.Worker().ProcessOnce(ctx); err != nil {
			t.Fatalf("worker pass: %v", err)
		}
		run, err := store.GetRun(ctx, db, driver, partialRun.RunID)
		if err == nil && workflow.RunState(run.State).Terminal() {
			break
		}
	}
	runRow, err := store.GetRun(ctx, db, driver, partialRun.RunID)
	if err != nil || runRow.State != string(workflow.RunPartial) {
		t.Fatalf("partial run state = %+v err=%v", runRow, err)
	}
	status, runObj, runRaw := admin.do(t, http.MethodGet, "/api/v1/runs/"+partialRun.RunID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("get partial run = %d %s", status, runRaw)
	}
	runData := dataMap(t, runObj)
	runSummary := runData["summary"].(map[string]any)
	if runSummary["total"].(float64) != 2 || runSummary["succeeded"].(float64) != 1 || runSummary["failed"].(float64) != 1 {
		t.Fatalf("partial summary = %#v", runSummary)
	}
	if !strings.Contains(string(runRaw), `"code":"DISK_FULL"`) && !strings.Contains(string(runRaw), `"error_code":"DISK_FULL"`) {
		t.Fatalf("partial run hides DISK_FULL reason: %s", runRaw)
	}
	// If the same shape is run without allowed_partial it must fail.
	noPartial, err := submit("nopartial-key", `{"mode":"partial"}`, []master.RunTarget{targetOf(hostA2, idcA)}, false, store.JobClassRead)
	if err != nil {
		t.Fatalf("submit nopartial: %v", err)
	}
	// hostA2 job was already consumed by partial; create fresh run and fail it.
	jobsNP, _ := store.ListJobsByRun(ctx, db, driver, noPartial.RunID)
	npJob := jobsNP[0]
	claimedNP, err := store.ClaimJobs(ctx, db, driver, "gateway-1", hostA2, 1, now, 60*time.Second, sessionA2.Epoch)
	if err != nil || len(claimedNP) != 1 {
		t.Fatalf("claim nopartial job = %+v err=%v", claimedNP, err)
	}
	npJob = claimedNP[0]
	if _, err := store.CommitJobResult(ctx, db, driver, hostA2, sessionA2.Epoch, store.JobResult{
		JobID: npJob.ID, Attempt: uint32(npJob.Attempt), ParamsDigest: npJob.ParamsDigest,
		ResultID: "res-np-failed", Outcome: string(workflow.JobFailed), ErrorCode: "DISK_FULL",
	}, now); err != nil {
		t.Fatalf("commit nopartial failure: %v", err)
	}
	for i := 0; i < 5; i++ {
		if _, err := app.Worker().ProcessOnce(ctx); err != nil {
			t.Fatalf("worker nopartial: %v", err)
		}
		run, err := store.GetRun(ctx, db, driver, noPartial.RunID)
		if err == nil && workflow.RunState(run.State).Terminal() {
			break
		}
	}
	npRun, _ := store.GetRun(ctx, db, driver, noPartial.RunID)
	if npRun == nil || npRun.State != string(workflow.RunFailed) {
		t.Fatalf("non-partial failed run = %+v", npRun)
	}

	// --- Lost ACK recovery: minion already has an unacked result; gateway
	// committed it; reconnect Hello replays the receipt and gets duplicate ack.
	// Use hostA3 as the reconnect target.
	certA3 := ca.issueClientCert(t, hostA3)
	registerCert(t, admin, hostA3, store.CertPurposeRuntime, certA3.Fingerprint, base.Add(24*time.Hour), http.StatusCreated)
	ackRun, err := submit("lost-ack-key", `{"mode":"lost-ack"}`, []master.RunTarget{targetOf(hostA3, idcA)}, false, store.JobClassRead)
	if err != nil {
		t.Fatalf("submit lost ack run: %v", err)
	}
	jobsAck, _ := store.ListJobsByRun(ctx, db, driver, ackRun.RunID)
	ackJob := jobsAck[0]
	// Gateway claims and dispatches conceptually; agent executes but ACK lost.
	// Establish the host's approved/online session first and claim at its exact
	// epoch (ClaimJobs fails closed without a positive epoch).
	ackClaimTime := base.Add(3 * time.Second)
	sessionA3, err := store.ConnectSession(ctx, db, driver, hostA3, strings.Repeat("d", 64), "gateway-1", ackClaimTime)
	if err != nil {
		t.Fatalf("connect hostA3 session: %v", err)
	}
	claimedAck, err := store.ClaimJobs(ctx, db, driver, "gateway-1", hostA3, 1, ackClaimTime, 60*time.Second, sessionA3.Epoch)
	if err != nil || len(claimedAck) != 1 || claimedAck[0].ID != ackJob.ID {
		t.Fatalf("claim lost ack job = %+v err=%v", claimedAck, err)
	}
	ackJob = claimedAck[0]
	journalA3, err := minion.OpenJournal(t.TempDir() + "/minion-a3.db")
	if err != nil {
		t.Fatalf("journal a3: %v", err)
	}
	defer func() { _ = journalA3.Close() }()
	execA3 := minion.NewExecutor(journalA3)
	execA3.Register("discover", minion.ActionClassRead, func(ctx context.Context, d minion.Dispatch) (string, []byte, string, error) {
		return minion.OutcomeSucceeded, []byte(`{"recovered":true}`), "", nil
	})
	firstRes, _, err := execA3.Handle(ctx, minion.Dispatch{
		JobID: ackJob.ID, Attempt: uint32(ackJob.Attempt), Action: "discover",
		ParamsDigest: ackJob.ParamsDigest, TypedParams: []byte(ackJob.ParamsJSON),
	})
	if err != nil || firstRes.Outcome != minion.OutcomeSucceeded {
		t.Fatalf("executor handle lost ack = %+v err=%v", firstRes, err)
	}
	ackCommit, err := store.CommitJobResult(ctx, db, driver, hostA3, sessionA3.Epoch, store.JobResult{
		JobID: ackJob.ID, Attempt: uint32(ackJob.Attempt), ParamsDigest: ackJob.ParamsDigest,
		ResultID: firstRes.ResultID, Outcome: firstRes.Outcome, ErrorCode: firstRes.ErrorCode,
		EvidenceDigest: firstRes.EvidenceDigest, Payload: firstRes.Payload,
	}, now)
	if err != nil || !ackCommit.Committed {
		t.Fatalf("gateway commit lost ack result = %+v err=%v", ackCommit, err)
	}
	// Journal still retains unacked payload.
	recBefore, err := journalA3.Get(ctx, ackJob.ID)
	if err != nil || recBefore.Acked || len(recBefore.Payload) == 0 {
		t.Fatalf("journal before reconnect ack = %+v err=%v", recBefore, err)
	}
	// Reconnect: Hello carries the pending receipt; gateway replies duplicate ack.
	clientA3, err := minion.NewClient(minion.Config{
		HostID: hostA3, GatewayAddr: gwAddr, TLSConfig: certA3.TLSConfig,
		AgentVersion: "1.2.3", Capabilities: []string{"discovery"},
		HeartbeatInterval: 100 * time.Millisecond, MinBackoff: 10 * time.Millisecond,
		MaxBackoff: 50 * time.Millisecond, Logger: quietLogger(), Executor: execA3,
	})
	if err != nil {
		t.Fatalf("minion a3 client: %v", err)
	}
	sessA3Ctx, sessA3Cancel := context.WithCancel(ctx)
	defer sessA3Cancel()
	sessA3, err := clientA3.Open(sessA3Ctx)
	if err != nil {
		t.Fatalf("minion a3 open: %v", err)
	}
	defer func() { _ = sessA3.Close() }()
	go func() { _ = sessA3.Serve(sessA3Ctx, execA3) }()
	waitFor(t, func() bool {
		rec, err := journalA3.Get(ctx, ackJob.ID)
		return err == nil && rec.Acked && rec.Payload == nil
	})
	// Worker finalizes the recovered run as succeeded.
	setNow(base.Add(5 * time.Second))
	for i := 0; i < 5; i++ {
		if _, err := app.Worker().ProcessOnce(ctx); err != nil {
			t.Fatalf("worker lost ack: %v", err)
		}
		run, err := store.GetRun(ctx, db, driver, ackRun.RunID)
		if err == nil && workflow.RunState(run.State).Terminal() {
			break
		}
	}
	if run, _ := store.GetRun(ctx, db, driver, ackRun.RunID); run == nil || run.State != string(workflow.RunSucceeded) {
		t.Fatalf("lost ack run = %+v", run)
	}
	// JSON result payload is exposed as structured result, not double-encoded.
	status, ackObj, ackRaw := admin.do(t, http.MethodGet, "/api/v1/runs/"+ackRun.RunID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("get lost ack run = %d %s", status, ackRaw)
	}
	resultItem := dataMap(t, ackObj)["target_results"].([]any)[0].(map[string]any)
	resJSON, _ := json.Marshal(resultItem["result"])
	if !strings.Contains(string(resJSON), "recovered") {
		t.Fatalf("result payload missing in run detail: %s", ackRaw)
	}

	// --- Expired lease reclaim and stale result rejection.
	// Read-only job: expired lease returns to queued and can be claimed again.
	setNow(base.Add(10 * time.Second))
	if _, err := store.ConnectSession(ctx, db, driver, hostA3, strings.Repeat("e", 64), "gateway-1", now); err != nil {
		t.Fatalf("session hostA3 for lease: %v", err)
	}
	// Use a dedicated pending host for lease tests to avoid clashing with the
	// active session stream.
	leaseHost := createHost(t, admin, idcA, "host-lease")
	approveHost(t, admin, leaseHost, http.StatusOK)
	sessionLease, err := store.ConnectSession(ctx, db, driver, leaseHost, strings.Repeat("f", 64), "gateway-1", now)
	if err != nil {
		t.Fatalf("connect lease host: %v", err)
	}
	readLeaseRun, err := submit("read-lease-key", `{"mode":"read-lease"}`, []master.RunTarget{targetOf(leaseHost, idcA)}, false, store.JobClassRead)
	if err != nil {
		t.Fatalf("submit read lease run: %v", err)
	}
	claimed1, err := store.ClaimJobs(ctx, db, driver, "gateway-1", leaseHost, 1, now, 5*time.Second, sessionLease.Epoch)
	if err != nil || len(claimed1) != 1 || claimed1[0].Attempt != 1 {
		t.Fatalf("first lease claim = %+v err=%v", claimed1, err)
	}
	// Another claimer before expiry gets nothing.
	if none, err := store.ClaimJobs(ctx, db, driver, "gateway-1", leaseHost, 1, now.Add(2*time.Second), 5*time.Second, sessionLease.Epoch); err != nil || len(none) != 0 {
		t.Fatalf("claim before expiry = %+v err=%v", none, err)
	}
	// After expiry the read job is retried (attempt 2); old attempt result loses.
	claimed2, err := store.ClaimJobs(ctx, db, driver, "gateway-1", leaseHost, 1, now.Add(10*time.Second), 5*time.Second, sessionLease.Epoch)
	if err != nil || len(claimed2) != 1 || claimed2[0].Attempt != 2 || claimed2[0].State != string(workflow.JobDispatched) {
		t.Fatalf("second lease claim = %+v err=%v", claimed2, err)
	}
	oldAttemptAck, err := store.CommitJobResult(ctx, db, driver, leaseHost, sessionLease.Epoch, store.JobResult{
		JobID: claimed1[0].ID, Attempt: 1, ParamsDigest: claimed1[0].ParamsDigest,
		ResultID: "stale-result", Outcome: string(workflow.JobSucceeded),
	}, now.Add(10*time.Second))
	if err != nil || oldAttemptAck.Committed || oldAttemptAck.ConflictCode != "STALE_ATTEMPT" {
		t.Fatalf("stale attempt ack = %+v err=%v", oldAttemptAck, err)
	}
	newAttemptAck, err := store.CommitJobResult(ctx, db, driver, leaseHost, sessionLease.Epoch, store.JobResult{
		JobID: claimed2[0].ID, Attempt: 2, ParamsDigest: claimed2[0].ParamsDigest,
		ResultID: "fresh-result", Outcome: string(workflow.JobSucceeded),
	}, now.Add(10*time.Second))
	if err != nil || !newAttemptAck.Committed {
		t.Fatalf("new attempt ack = %+v err=%v", newAttemptAck, err)
	}

	// Write-class job: expired lease becomes unknown and is never replayed.
	writeRun, err := submit("write-lease-key", `{"mode":"write-lease"}`, []master.RunTarget{targetOf(leaseHost, idcA)}, false, store.JobClassWrite)
	if err != nil {
		t.Fatalf("submit write lease run: %v", err)
	}
	claimedW, err := store.ClaimJobs(ctx, db, driver, "gateway-1", leaseHost, 1, now.Add(20*time.Second), 5*time.Second, sessionLease.Epoch)
	if err != nil || len(claimedW) != 1 || claimedW[0].ID == claimed2[0].ID {
		t.Fatalf("claim write job = %+v err=%v", claimedW, err)
	}
	reclaimedW, err := store.ClaimJobs(ctx, db, driver, "gateway-1", leaseHost, 1, now.Add(30*time.Second), 5*time.Second, sessionLease.Epoch)
	if err != nil || len(reclaimedW) != 0 {
		t.Fatalf("write job replayed after expiry: %+v err=%v", reclaimedW, err)
	}
	writeJob, err := store.GetJob(ctx, db, driver, claimedW[0].ID)
	if err != nil || writeJob.State != string(workflow.JobUnknown) || writeJob.ErrorCode != "LEASE_EXPIRED" {
		t.Fatalf("expired write job = %+v err=%v", writeJob, err)
	}
	// Worker drives the write run to needs_review (unknown result never replayed).
	setNow(base.Add(40 * time.Second))
	for i := 0; i < 5; i++ {
		if _, err := app.Worker().ProcessOnce(ctx); err != nil {
			t.Fatalf("worker write run: %v", err)
		}
		run, err := store.GetRun(ctx, db, driver, writeRun.RunID)
		if err == nil && workflow.RunState(run.State).Terminal() {
			break
		}
	}
	wr, _ := store.GetRun(ctx, db, driver, writeRun.RunID)
	if wr == nil || wr.State != string(workflow.RunNeedsReview) {
		t.Fatalf("needs_review run = %+v", wr)
	}
	// Read lease run finishes successfully.
	setNow(base.Add(42 * time.Second))
	for i := 0; i < 5; i++ {
		if _, err := app.Worker().ProcessOnce(ctx); err != nil {
			t.Fatalf("worker read lease run: %v", err)
		}
		run, err := store.GetRun(ctx, db, driver, readLeaseRun.RunID)
		if err == nil && workflow.RunState(run.State).Terminal() {
			break
		}
	}
	if rr, _ := store.GetRun(ctx, db, driver, readLeaseRun.RunID); rr == nil || rr.State != string(workflow.RunSucceeded) {
		t.Fatalf("read lease run = %+v", rr)
	}
	// Stale session epoch result is rejected with STALE_SESSION conflict ack.
	staleAck, err := store.CommitJobResult(ctx, db, driver, leaseHost, sessionLease.Epoch+99, store.JobResult{
		JobID: claimed2[0].ID, Attempt: 2, ParamsDigest: claimed2[0].ParamsDigest,
		ResultID: "late-session-result", Outcome: string(workflow.JobFailed),
	}, now.Add(42*time.Second))
	if err != nil || staleAck.Committed || staleAck.ConflictCode != "STALE_SESSION" {
		t.Fatalf("stale session ack = %+v err=%v", staleAck, err)
	}
}
