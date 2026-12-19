package integration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"dux/internal/domain/access"
	"dux/internal/domain/workflow"
	"dux/internal/master"
	"dux/internal/store"
)

func workerUntilTerminal(t *testing.T, env *discoveryEnv, runID string) *store.WorkflowRun {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var last *store.WorkflowRun
	for i := 0; i < 12; i++ {
		if _, err := env.app.Worker().ProcessOnce(ctx); err != nil {
			t.Fatalf("worker pass for run %s: %v", runID, err)
		}
		run, err := store.GetRun(ctx, env.db, env.driver, runID)
		if err != nil {
			t.Fatalf("get run %s: %v", runID, err)
		}
		last = run
		if workflow.RunState(run.State).Terminal() {
			return run
		}
		env.advance(300 * time.Millisecond)
	}
	t.Fatalf("run %s did not reach terminal state: %+v", runID, last)
	return nil
}

func onlyJobForRun(t *testing.T, env *discoveryEnv, runID string) store.Job {
	t.Helper()
	jobs, err := store.ListJobsByRun(context.Background(), env.db, env.driver, runID)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("jobs for run %s = %+v err=%v", runID, jobs, err)
	}
	return jobs[0]
}

// TestRunDeadlines covers persistent deadlines for read-only discovery and
// candidate recheck runs: expired runs cannot be claimed, late results are
// rejected and cannot revive a run or pass review, offline runs fail instead of
// queuing forever, success+timeout becomes partial, all-failed becomes failed,
// and write-class expiry stays unknown instead of being rewritten as failed.
func TestRunDeadlines(t *testing.T) {
	runForTargets(t, runRunDeadlines)
}

func runRunDeadlines(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnv(t, target)
	ctx := context.Background()
	db, driver := env.db, env.driver
	admin := env.admin

	// --- Offline discovery run reaches its persistent deadline and fails.
	hostA := env.createApprovedHost(t, admin, env.idcA, "dl-offline")
	runA := env.mustSubmitDiscovery(t, []string{hostA}, "dl-offline-a")
	runARow, err := store.GetRun(ctx, db, driver, runA)
	if err != nil || runARow.DeadlineAt == nil || !runARow.DeadlineAt.Equal(env.base.Add(5*time.Minute)) {
		t.Fatalf("discovery run deadline = %+v err=%v", runARow, err)
	}
	jobA := onlyJobForRun(t, env, runA)
	deadlineA := *runARow.DeadlineAt
	env.setNow(deadlineA)
	sessA, err := store.ConnectSession(ctx, db, driver, hostA, strings.Repeat("a", 64), "gateway-1", deadlineA)
	if err != nil {
		t.Fatalf("connect session at deadline: %v", err)
	}
	// A fresh approved/online session still cannot claim a job whose run
	// deadline has been reached.
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostA, sessA.Epoch, 90*time.Second, 10, deadlineA, 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("claim at exact run deadline = %d err=%v, want 0", len(claimed), err)
	}
	if claimed, err := store.ClaimJobs(ctx, db, driver, "gateway-1", hostA, 10, deadlineA, 30*time.Second, sessA.Epoch); err != nil || len(claimed) != 0 {
		t.Fatalf("compat claim at exact run deadline = %d err=%v, want 0", len(claimed), err)
	}
	if reloaded, err := store.GetJob(ctx, db, driver, jobA.ID); err != nil || reloaded.State != string(workflow.JobQueued) {
		t.Fatalf("job after expired claim attempt = %+v err=%v", reloaded, err)
	}
	run := workerUntilTerminal(t, env, runA)
	if workflow.RunState(run.State) != workflow.RunFailed {
		t.Fatalf("offline expired discovery run state = %s, want failed", run.State)
	}
	jobAFailed, err := store.GetJob(ctx, db, driver, jobA.ID)
	if err != nil || jobAFailed.State != string(workflow.JobFailed) || jobAFailed.ResultOutcome != string(workflow.JobFailed) || jobAFailed.ErrorCode != "RUN_DEADLINE_EXCEEDED" {
		t.Fatalf("offline expired read job = %+v err=%v", jobAFailed, err)
	}
	lateAck, err := store.CommitJobResult(ctx, db, driver, hostA, sessA.Epoch, store.JobResult{
		JobID: jobA.ID, Attempt: uint32(jobA.Attempt), ParamsDigest: jobA.ParamsDigest,
		ResultID: "late-offline", Outcome: string(workflow.JobSucceeded), Payload: []byte(`{"observations":[]}`),
	}, deadlineA.Add(time.Second))
	if err != nil || lateAck.Committed {
		t.Fatalf("late result after expired failed run = %+v err=%v", lateAck, err)
	}
	if reloaded, err := store.GetJob(ctx, db, driver, jobA.ID); err != nil || reloaded.State != string(workflow.JobFailed) {
		t.Fatalf("late result revived expired read job = %+v err=%v", reloaded, err)
	}

	// --- Late result on a dispatched non-terminal job is rejected at the
	// deadline with DEADLINE_EXCEEDED and cannot prevent expiry or revive it.
	hostB := env.createApprovedHost(t, admin, env.idcA, "dl-late")
	runB := env.mustSubmitDiscovery(t, []string{hostB}, "dl-late-b")
	runBRow, err := store.GetRun(ctx, db, driver, runB)
	if err != nil || runBRow.DeadlineAt == nil {
		t.Fatalf("run B deadline = %+v err=%v", runBRow, err)
	}
	jobB := onlyJobForRun(t, env, runB)
	startB := env.nowTime()
	sessB, err := store.ConnectSession(ctx, db, driver, hostB, strings.Repeat("b", 64), "gateway-1", startB)
	if err != nil {
		t.Fatalf("connect session B: %v", err)
	}
	claimedB, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostB, sessB.Epoch, 10*time.Minute, 10, startB, 10*time.Minute)
	if err != nil || len(claimedB) != 1 || claimedB[0].ID != jobB.ID {
		t.Fatalf("claim job B = %+v err=%v", claimedB, err)
	}
	deadlineB := *runBRow.DeadlineAt
	if err := store.UpdateRunState(ctx, db, driver, runB, string(workflow.RunPaused), nil, nil, startB); err != nil {
		t.Fatalf("pause claimed job's run: %v", err)
	}
	if _, err := store.DispatchRunDeadline(ctx, db, driver, sessB.GatewayID, hostB, sessB.Epoch, jobB.ID, claimedB[0].LeaseEpoch, 10*time.Minute, startB); !errors.Is(err, store.ErrDispatchRun) {
		t.Fatalf("pre-send on paused run = %v, want ErrDispatchRun", err)
	}
	if err := store.UpdateRunState(ctx, db, driver, runB, string(workflow.RunQueued), nil, nil, startB); err != nil {
		t.Fatalf("restore run state: %v", err)
	}

	if at, err := store.DispatchRunDeadline(ctx, db, driver, sessB.GatewayID, hostB, sessB.Epoch, jobB.ID, claimedB[0].LeaseEpoch, 10*time.Minute, deadlineB.Add(-time.Microsecond)); err != nil || at == nil || !at.Equal(deadlineB) {
		t.Fatalf("pre-send run deadline = %v err=%v", at, err)
	}
	if _, err := store.DispatchRunDeadline(ctx, db, driver, sessB.GatewayID, hostB, sessB.Epoch, jobB.ID, claimedB[0].LeaseEpoch, 10*time.Minute, deadlineB); !errors.Is(err, store.ErrDispatchRun) {
		t.Fatalf("pre-send at deadline = %v, want ErrDispatchRun", err)
	}

	env.setNow(deadlineB)
	lateAckB, err := store.CommitJobResult(ctx, db, driver, hostB, sessB.Epoch, store.JobResult{
		JobID: jobB.ID, Attempt: uint32(claimedB[0].Attempt), ParamsDigest: claimedB[0].ParamsDigest,
		ResultID: "late-b", Outcome: string(workflow.JobSucceeded), Payload: []byte(`{"observations":[]}`),
	}, deadlineB)
	if err != nil || lateAckB.Committed || lateAckB.ConflictCode != "DEADLINE_EXCEEDED" {
		t.Fatalf("late result at deadline = %+v err=%v", lateAckB, err)
	}
	if reloaded, err := store.GetJob(ctx, db, driver, jobB.ID); err != nil || reloaded.State != string(workflow.JobDispatched) || reloaded.ResultID != "" {
		t.Fatalf("late result mutated dispatched job = %+v err=%v", reloaded, err)
	}
	run = workerUntilTerminal(t, env, runB)
	if workflow.RunState(run.State) != workflow.RunFailed {
		t.Fatalf("run B state after expiry = %s, want failed", run.State)
	}
	jobBFailed, err := store.GetJob(ctx, db, driver, jobB.ID)
	if err != nil || jobBFailed.State != string(workflow.JobFailed) || jobBFailed.ErrorCode != "RUN_DEADLINE_EXCEEDED" {
		t.Fatalf("run B expired job = %+v err=%v", jobBFailed, err)
	}
	lateAfterB, err := store.CommitJobResult(ctx, db, driver, hostB, sessB.Epoch, store.JobResult{
		JobID: jobB.ID, Attempt: uint32(claimedB[0].Attempt), ParamsDigest: claimedB[0].ParamsDigest,
		ResultID: "late-b", Outcome: string(workflow.JobSucceeded), Payload: []byte(`{"observations":[]}`),
	}, deadlineB.Add(time.Second))
	if err != nil || lateAfterB.Committed {
		t.Fatalf("late result after expiry = %+v err=%v", lateAfterB, err)
	}
	if reloaded, err := store.GetJob(ctx, db, driver, jobB.ID); err != nil || reloaded.State != string(workflow.JobFailed) || reloaded.ResultID != "" {
		t.Fatalf("late result revived failed job = %+v err=%v", reloaded, err)
	}
	if runAfter, err := store.GetRun(ctx, db, driver, runB); err != nil || runAfter.State != string(workflow.RunFailed) {
		t.Fatalf("late result revived run B = %+v err=%v", runAfter, err)
	}

	// --- Success + timeout finalizes a read-only discovery run as partial.
	hostC1 := env.createApprovedHost(t, admin, env.idcA, "dl-partial-1")
	hostC2 := env.createApprovedHost(t, admin, env.idcA, "dl-partial-2")
	startC := env.nowTime()
	runC := env.mustSubmitDiscovery(t, []string{hostC1, hostC2}, "dl-partial-c")
	runCRow, err := store.GetRun(ctx, db, driver, runC)
	if err != nil || runCRow.DeadlineAt == nil {
		t.Fatalf("run C deadline = %+v err=%v", runCRow, err)
	}
	jobsC, err := store.ListJobsByRun(ctx, db, driver, runC)
	if err != nil || len(jobsC) != 2 {
		t.Fatalf("run C jobs = %+v err=%v", jobsC, err)
	}
	var jobC1, jobC2 store.Job
	for _, j := range jobsC {
		if j.TargetID == hostC1 {
			jobC1 = j
		} else {
			jobC2 = j
		}
	}
	sessC1, err := store.ConnectSession(ctx, db, driver, hostC1, strings.Repeat("c", 64), "gateway-1", startC)
	if err != nil {
		t.Fatalf("connect session C1: %v", err)
	}
	claimedC1, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostC1, sessC1.Epoch, 90*time.Second, 10, startC, 30*time.Second)
	if err != nil || len(claimedC1) != 1 || claimedC1[0].ID != jobC1.ID {
		t.Fatalf("claim job C1 = %+v err=%v", claimedC1, err)
	}
	ackC1, err := store.CommitJobResult(ctx, db, driver, hostC1, sessC1.Epoch, store.JobResult{
		JobID: jobC1.ID, Attempt: uint32(claimedC1[0].Attempt), ParamsDigest: claimedC1[0].ParamsDigest,
		ResultID: "ok-c1", Outcome: string(workflow.JobSucceeded), Payload: []byte(`{"observations":[]}`),
	}, startC.Add(time.Second))
	if err != nil || !ackC1.Committed {
		t.Fatalf("commit C1 success = %+v err=%v", ackC1, err)
	}
	deadlineC := *runCRow.DeadlineAt
	env.setNow(deadlineC)
	run = workerUntilTerminal(t, env, runC)
	if workflow.RunState(run.State) != workflow.RunPartial {
		t.Fatalf("success+timeout run state = %s, want partial", run.State)
	}
	jobC1After, _ := store.GetJob(ctx, db, driver, jobC1.ID)
	jobC2After, _ := store.GetJob(ctx, db, driver, jobC2.ID)
	if jobC1After == nil || jobC1After.State != string(workflow.JobSucceeded) {
		t.Fatalf("succeeded job changed by deadline = %+v", jobC1After)
	}
	if jobC2After == nil || jobC2After.State != string(workflow.JobFailed) || jobC2After.ErrorCode != "RUN_DEADLINE_EXCEEDED" {
		t.Fatalf("timed out job C2 = %+v", jobC2After)
	}

	// --- Write-class job expiry becomes unknown (never failed) and drives the
	// run to needs_review.
	adminID, _ := seedAccount(t, db, driver, "dl-admin", "dl-admin-pass-1", access.RoleAdmin, []store.GrantScope{{Action: "*", IDCID: "*"}})
	subject := access.Subject{ID: adminID, Username: "dl-admin", Role: access.RoleAdmin, Grants: []access.Grant{{Action: "*", IDC: "*"}}}
	writeTemplateID := uuid.NewString()
	if err := store.CreateTemplate(ctx, db, driver, &store.WorkflowTemplate{
		ID: writeTemplateID, Version: 1, Name: "deadline.write", Definition: `{"steps":["write"]}`,
	}); err != nil {
		t.Fatalf("create write template: %v", err)
	}
	hostD := env.createApprovedHost(t, admin, env.idcA, "dl-write")
	nowD := env.nowTime()
	writeOut, err := env.app.Runs().Submit(ctx, master.SubmitRequest{
		Actor: subject, TemplateID: writeTemplateID, TemplateVersion: 1,
		Operation: "deadline.write", IdempotencyKey: "dl-write-d", RequestID: "req-dl-write-d",
		Targets:        []master.RunTarget{{HostID: hostD, IDCID: env.idcA, TargetType: access.TargetHost}},
		AllowedPartial: false, StepKey: "write", ActionKey: "write", ActionClass: store.JobClassWrite,
		ParamsJSON: `{}`, AuthorizeAction: access.ActionDiscoverySubmit, AuditAction: "deadline.write.submit",
		Timeout: 5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("submit write run: %v", err)
	}
	runDRow, err := store.GetRun(ctx, db, driver, writeOut.RunID)
	if err != nil || runDRow.DeadlineAt == nil || !runDRow.DeadlineAt.Equal(nowD.Add(5*time.Minute)) {
		t.Fatalf("write run deadline = %+v err=%v", runDRow, err)
	}
	jobD := onlyJobForRun(t, env, writeOut.RunID)
	env.setNow(*runDRow.DeadlineAt)
	run = workerUntilTerminal(t, env, writeOut.RunID)
	if workflow.RunState(run.State) != workflow.RunNeedsReview {
		t.Fatalf("write timeout run state = %s, want needs_review", run.State)
	}
	jobDAfter, err := store.GetJob(ctx, db, driver, jobD.ID)
	if err != nil || jobDAfter.State != string(workflow.JobUnknown) || jobDAfter.ResultOutcome != string(workflow.JobUnknown) || jobDAfter.ErrorCode != "RUN_DEADLINE_EXCEEDED" {
		t.Fatalf("write job expired outcome = %+v err=%v", jobDAfter, err)
	}

	// --- Expired candidate recheck run cannot pass review; late results cannot
	// revive it.
	hostE := env.createApprovedHost(t, admin, env.idcA, "dl-recheck")
	obsE := standaloneObsAt("10.0.40.5", 6379, "redis", "7.2.4", "master", "/data/dl-recheck", "5000")
	env.setNow(env.nowTime().Add(time.Second))
	initialRun := env.mustSubmitDiscovery(t, []string{hostE}, "dl-recheck-initial")
	env.completeDiscoveryRun(t, initialRun, map[string]hostScanResult{hostE: {observations: []map[string]any{obsE}}})
	cand := singleCandidateForRun(t, env, admin, initialRun)
	candID := cand["id"].(string)
	status, obj, raw := admin.do(t, http.MethodPost, "/api/v1/candidates/"+candID+"/recheck", map[string]any{"version": cand["version"]}, map[string]string{"Idempotency-Key": "dl-recheck-run"})
	if status != http.StatusAccepted {
		t.Fatalf("recheck submit = %d %s", status, raw)
	}
	recheckRunID := dataMap(t, obj)["run_id"].(string)
	recheckRow, err := store.GetRun(ctx, db, driver, recheckRunID)
	if err != nil || recheckRow.DeadlineAt == nil {
		t.Fatalf("recheck run deadline = %+v err=%v", recheckRow, err)
	}
	deadlineE := *recheckRow.DeadlineAt
	jobE := onlyJobForRun(t, env, recheckRunID)
	claimTime := deadlineE.Add(-time.Second)
	sessE, err := store.ConnectSession(ctx, db, driver, hostE, strings.Repeat("e", 64), "gateway-1", claimTime)
	if err != nil {
		t.Fatalf("connect recheck session: %v", err)
	}
	claimedE, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostE, sessE.Epoch, 90*time.Second, 10, claimTime, 30*time.Second)
	if err != nil || len(claimedE) != 1 || claimedE[0].ID != jobE.ID {
		t.Fatalf("claim recheck job = %+v err=%v", claimedE, err)
	}
	env.setNow(deadlineE)
	obsEJSON, _ := json.Marshal([]map[string]any{obsE})
	recheckPayload := []byte(`{"observations":` + string(obsEJSON) + `}`)
	lateAckE, err := store.CommitJobResult(ctx, db, driver, hostE, sessE.Epoch, store.JobResult{
		JobID: jobE.ID, Attempt: uint32(claimedE[0].Attempt), ParamsDigest: claimedE[0].ParamsDigest,
		ResultID: "late-recheck", Outcome: string(workflow.JobSucceeded),
		Payload: recheckPayload,
	}, deadlineE)
	if err != nil || lateAckE.Committed || lateAckE.ConflictCode != "DEADLINE_EXCEEDED" {
		t.Fatalf("late recheck result at deadline = %+v err=%v", lateAckE, err)
	}
	run = workerUntilTerminal(t, env, recheckRunID)
	if workflow.RunState(run.State) != workflow.RunFailed {
		t.Fatalf("expired recheck run state = %s, want failed", run.State)
	}
	candData := getCandidateData(t, admin, candID)
	if candData["review_status"] != store.ReviewStatusFailed {
		t.Fatalf("expired recheck candidate review_status = %v, want failed", candData["review_status"])
	}
	version := int(candData["version"].(float64))
	topology, _ := candData["topology"].(string)
	confirmBody := map[string]any{
		"version": version, "name": "dl-recheck", "topology": topology, "expected_members": expectedMembersFor(candData),
	}
	status, obj = confirmCall(t, admin, candID, "dl-recheck-confirm", confirmBody)
	if status != http.StatusConflict || errorCode(t, obj) != "REVIEW_REQUIRED" {
		t.Fatalf("confirm after expired recheck = %d %#v", status, obj)
	}
	lateAfterE, err := store.CommitJobResult(ctx, db, driver, hostE, sessE.Epoch, store.JobResult{
		JobID: jobE.ID, Attempt: uint32(claimedE[0].Attempt), ParamsDigest: claimedE[0].ParamsDigest,
		ResultID: "late-recheck", Outcome: string(workflow.JobSucceeded),
		Payload: recheckPayload,
	}, deadlineE.Add(time.Second))
	if err != nil || lateAfterE.Committed {
		t.Fatalf("late result after recheck failure = %+v err=%v", lateAfterE, err)
	}
	if reloaded, err := store.GetJob(ctx, db, driver, jobE.ID); err != nil || reloaded.State != string(workflow.JobFailed) {
		t.Fatalf("late result revived recheck job = %+v err=%v", reloaded, err)
	}
	if candAfter := getCandidateData(t, admin, candID); candAfter["review_status"] != store.ReviewStatusFailed {
		t.Fatalf("late result changed review_status = %v", candAfter["review_status"])
	}
	status, obj = confirmCall(t, admin, candID, "dl-recheck-confirm-2", confirmBody)
	if status != http.StatusConflict || errorCode(t, obj) != "REVIEW_REQUIRED" {
		t.Fatalf("confirm after late recheck result = %d %#v", status, obj)
	}
}
