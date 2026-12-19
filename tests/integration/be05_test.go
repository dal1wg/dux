package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"dux/internal/domain/access"
	"dux/internal/domain/workflow"
	"dux/internal/store"
)

// TestBE05 covers S05/F2: read-only discovery submissions, scoped batch
// rejection with zero tasks, idempotency, multi-version observations, five
// distinct error classes, partial failures, missing-member localization and
// candidate visibility filtering.
func TestBE05(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runBE05ForTarget(t, target)
		})
	}
}

func runBE05ForTarget(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnv(t, target)
	admin := env.admin
	ctx := context.Background()

	// --- AC1: multi-version host yields separate candidates per endpoint.
	hMulti := env.createApprovedHost(t, admin, env.idcA, "multi-version-host")
	runMulti := env.mustSubmitDiscovery(t, []string{hMulti}, "be05-multi")
	env.completeDiscoveryRun(t, runMulti, map[string]hostScanResult{
		hMulti: {observations: []map[string]any{
			obsAt("10.0.0.1", 6379, "redis", "7.2.4", "master", "/data/redis", nil),
			obsAt("10.0.0.1", 6380, "valkey", "8.0.1", "master", "/data/valkey", nil),
		}},
	})
	multiCands := env.listCandidates(t, admin, "run_id="+runMulti)
	if len(multiCands) != 2 {
		t.Fatalf("multi-version candidates = %d, want 2: %#v", len(multiCands), multiCands)
	}
	engines := map[string]string{}
	for _, c := range multiCands {
		members := candidateMembers(c)
		if len(members) != 1 {
			t.Fatalf("multi-version candidate members = %#v", members)
		}
		eng, _ := c["engine"].(string)
		m := members[0]
		engines[eng] = m["version"].(string)
		if m["port"].(float64) == 0 || m["data_dir"] == "" || m["evidence"] == nil {
			t.Fatalf("observation fields missing: %#v", m)
		}
		if c["conflicts"].([]any) == nil {
			t.Fatalf("candidate conflicts missing: %#v", c)
		}
	}
	if engines["redis"] != "7.2.4" || engines["valkey"] != "8.0.1" {
		t.Fatalf("multi-version engines = %#v", engines)
	}

	// --- AC2: five distinguishable error classes preserved as candidates.
	classes := []string{"UNREACHABLE", "AUTH_FAILED", "ACL_DENIED", "UNSUPPORTED_VERSION", "ADDRESS_AMBIGUOUS"}
	errHosts := make([]string, 0, len(classes))
	resultMap := map[string]hostScanResult{}
	for i, class := range classes {
		h := env.createApprovedHost(t, admin, env.idcA, "err-host-"+class)
		errHosts = append(errHosts, h)
		obs := obsAt("10.0.0.2"+string(rune('0'+i)), 6379, "redis", "7.2.4", "unknown", "/data/e", map[string]any{
			"completeness": "incomplete", "error_class": class, "error_code": strings.ToLower(class),
			"error_message": "classified probe failure",
		})
		resultMap[h] = hostScanResult{observations: []map[string]any{obs}}
	}
	runErr := env.mustSubmitDiscovery(t, errHosts, "be05-errors")
	env.completeDiscoveryRun(t, runErr, resultMap)
	errCands := env.listCandidates(t, admin, "run_id="+runErr)
	if len(errCands) != len(classes) {
		t.Fatalf("error class candidates = %d, want %d", len(errCands), len(classes))
	}
	seenClasses := map[string]bool{}
	for _, c := range errCands {
		members := candidateMembers(c)
		if len(members) != 1 {
			t.Fatalf("error candidate members = %#v", members)
		}
		class, _ := members[0]["error_class"].(string)
		seenClasses[class] = true
		if !candidateHasBlocking(c, "INCOMPLETE_EVIDENCE") {
			t.Fatalf("error candidate not blocked: %#v", c)
		}
	}
	for _, class := range classes {
		if !seenClasses[class] {
			t.Fatalf("missing error class %s in candidates: %#v", class, seenClasses)
		}
	}

	// --- AC1/partial failure: one host succeeds, one job fails -> run partial.
	hOk := env.createApprovedHost(t, admin, env.idcA, "ok-host")
	hFail := env.createApprovedHost(t, admin, env.idcA, "fail-host")
	runPartial := env.mustSubmitDiscovery(t, []string{hOk, hFail}, "be05-partial")
	env.completeDiscoveryRun(t, runPartial, map[string]hostScanResult{
		hOk:   {observations: []map[string]any{standaloneObs("10.0.0.30", 6379, "redis", "7.2.4", "master", "/data/ok")}},
		hFail: {failCode: "DISK_FULL"},
	})
	runRow, err := store.GetRun(ctx, env.db, env.driver, runPartial)
	if err != nil || runRow.State != string(workflow.RunPartial) {
		t.Fatalf("partial discovery run = %+v err=%v", runRow, err)
	}
	partialCands := env.listCandidates(t, admin, "run_id="+runPartial)
	if len(partialCands) != 2 {
		t.Fatalf("partial candidates = %d, want 2: %#v", len(partialCands), partialCands)
	}
	if cand := findCandidateByHost(partialCands, hOk); cand == nil || len(candidateConflicts(cand)) != 0 && candidateHasBlocking(cand, "INCOMPLETE_EVIDENCE") {
		t.Fatalf("ok candidate unexpected: %#v", cand)
	}
	failCand := findCandidateByHost(partialCands, hFail)
	if failCand == nil || !candidateHasBlocking(failCand, "INCOMPLETE_EVIDENCE") {
		t.Fatalf("failed host candidate not visible with conflict: %#v", partialCands)
	}
	// Run detail exposes the failure reason and summary.
	status, runObj, raw := admin.do(t, http.MethodGet, "/api/v1/runs/"+runPartial, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("get partial run = %d %s", status, raw)
	}
	foundFail := false
	for _, tr := range dataMap(t, runObj)["target_results"].([]any) {
		m := tr.(map[string]any)
		if m["target_id"] == hFail && m["error_code"] == "DISK_FULL" {
			foundFail = true
		}
	}
	if !foundFail {
		t.Fatalf("partial run detail missing failure reason: %s", raw)
	}

	// --- AC3: missing cluster member is localized by address and blocks confirmation.
	hC1 := env.createApprovedHost(t, admin, env.idcA, "cluster-1")
	hC2 := env.createApprovedHost(t, admin, env.idcA, "cluster-2")
	hC3 := env.createApprovedHost(t, admin, env.idcA, "cluster-3")
	missingAddr := "10.0.5.4:6379"
	nodes := []map[string]any{
		clusterNode("node-a", "10.0.5.1:6379", "master", "", [][2]int{{0, 5460}}),
		clusterNode("node-b", "10.0.5.2:6379", "master", "", [][2]int{{5461, 10922}}),
		clusterNode("node-c", "10.0.5.3:6379", "master", "", [][2]int{{10923, 16383}}),
		clusterNode("node-d", missingAddr, "master", "", nil),
	}
	runCluster := env.mustSubmitDiscovery(t, []string{hC1, hC2, hC3}, "be05-cluster-missing")
	env.completeDiscoveryRun(t, runCluster, map[string]hostScanResult{
		hC1: {observations: []map[string]any{clusterObs("10.0.5.1", 6379, "redis", "7.2.4", "node-a", [][2]int{{0, 5460}}, nodes, "master", "")}},
		hC2: {observations: []map[string]any{clusterObs("10.0.5.2", 6379, "redis", "7.2.4", "node-b", [][2]int{{5461, 10922}}, nodes, "master", "")}},
		hC3: {observations: []map[string]any{clusterObs("10.0.5.3", 6379, "redis", "7.2.4", "node-c", [][2]int{{10923, 16383}}, nodes, "master", "")}},
	})
	clusterCands := env.listCandidates(t, admin, "run_id="+runCluster)
	if len(clusterCands) != 1 {
		t.Fatalf("cluster candidates = %d: %#v", len(clusterCands), clusterCands)
	}
	cc := clusterCands[0]
	if cc["topology"] != "cluster" || !candidateHasBlocking(cc, "MISSING_MEMBERS") {
		t.Fatalf("cluster candidate missing conflict: %#v", cc)
	}
	missingRaw, _ := json.Marshal(cc["missing_members"])
	if !strings.Contains(string(missingRaw), missingAddr) {
		t.Fatalf("missing member address not localized: %s", missingRaw)
	}
	if len(candidateMembers(cc)) != 3 {
		t.Fatalf("observed cluster members = %d", len(candidateMembers(cc)))
	}

	// --- Batch 9 authorized + 1 unauthorized rejects with zero tasks.
	_, _ = seedAccount(t, env.db, env.driver, "dba-a", "dba-a-pass-1", access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: env.idcA}})
	_, _ = seedAccount(t, env.db, env.driver, "ro-b", "ro-b-pass-1", access.RoleReadOnly, []store.GrantScope{{Action: "*", IDCID: env.idcB}})
	dbaA := newAPIClient(t, env.server.URL)
	dbaA.login(t, "dba-a", "dba-a-pass-1")
	roB := newAPIClient(t, env.server.URL)
	roB.login(t, "ro-b", "ro-b-pass-1")
	authorizedHosts := make([]string, 0, 9)
	for i := 0; i < 9; i++ {
		authorizedHosts = append(authorizedHosts, env.createApprovedHost(t, admin, env.idcA, "batch-a-"+string(rune('0'+i))))
	}
	unauthHost := env.createApprovedHost(t, admin, env.idcB, "batch-b")
	var runsBefore, jobsBefore int
	_ = env.db.QueryRowContext(ctx, store.Rebind(env.driver, `SELECT COUNT(*) FROM workflow_run`)).Scan(&runsBefore)
	_ = env.db.QueryRowContext(ctx, store.Rebind(env.driver, `SELECT COUNT(*) FROM job`)).Scan(&jobsBefore)
	mixedHosts := append(append([]string(nil), authorizedHosts...), unauthHost)
	status, obj := env.submitDiscovery(t, dbaA, mixedHosts, "be05-mixed-batch")
	if status != http.StatusForbidden || errorCode(t, obj) != "FORBIDDEN" {
		t.Fatalf("9+1 batch = %d %#v", status, obj)
	}
	var runsAfter, jobsAfter int
	_ = env.db.QueryRowContext(ctx, store.Rebind(env.driver, `SELECT COUNT(*) FROM workflow_run`)).Scan(&runsAfter)
	_ = env.db.QueryRowContext(ctx, store.Rebind(env.driver, `SELECT COUNT(*) FROM job`)).Scan(&jobsAfter)
	if runsAfter != runsBefore || jobsAfter != jobsBefore {
		t.Fatalf("rejected batch created tasks: runs %d->%d jobs %d->%d", runsBefore, runsAfter, jobsBefore, jobsAfter)
	}
	// Unknown host also creates zero tasks.
	status, obj = env.submitDiscovery(t, admin, []string{"00000000-0000-4000-8000-000000000000"}, "be05-unknown-host")
	if status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
		t.Fatalf("unknown host discovery = %d %#v", status, obj)
	}
	// Candidate visibility: IDC A readonly/DBA sees IDC A candidates, not IDC B.
	clusterCandID := cc["id"].(string)
	if status, _, _ := roB.do(t, http.MethodGet, "/api/v1/candidates/"+clusterCandID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("other IDC candidate detail = %d, want 404", status)
	}
	roAClient := newAPIClient(t, env.server.URL)
	_, _ = seedAccount(t, env.db, env.driver, "ro-a", "ro-a-pass-1", access.RoleReadOnly, []store.GrantScope{{Action: "*", IDCID: env.idcA}})
	roAClient.login(t, "ro-a", "ro-a-pass-1")
	if status, _, _ := roAClient.do(t, http.MethodGet, "/api/v1/candidates/"+clusterCandID, nil, nil); status != http.StatusOK {
		t.Fatalf("same IDC readonly candidate detail = %d, want 200", status)
	}
	// Project-only grant cannot see unassigned/mixed candidates.
	_, _ = seedAccount(t, env.db, env.driver, "project-only", "proj-pass-1", access.RoleDBA, []store.GrantScope{{Action: access.ActionCandidateRead, ProjectID: "p1", IDCID: env.idcA}})
	projClient := newAPIClient(t, env.server.URL)
	projClient.login(t, "project-only", "proj-pass-1")
	if status, _, _ := projClient.do(t, http.MethodGet, "/api/v1/candidates/"+clusterCandID, nil, nil); status != http.StatusNotFound {
		t.Fatalf("project-only candidate detail = %d, want 404", status)
	}

	// --- Idempotency: same key + same body replays; different body conflicts.
	runIDA := env.mustSubmitDiscovery(t, []string{hOk}, "be05-idem")
	status, replayObj := env.submitDiscovery(t, admin, []string{hOk}, "be05-idem")
	if status != http.StatusAccepted {
		t.Fatalf("idempotent discovery replay = %d %#v", status, replayObj)
	}
	if dataMap(t, replayObj)["run_id"] != runIDA {
		t.Fatalf("idempotent replay run_id = %v, want %s", dataMap(t, replayObj)["run_id"], runIDA)
	}
	status, conflictObj := env.submitDiscovery(t, admin, []string{hOk, hMulti}, "be05-idem")
	if status != http.StatusConflict || errorCode(t, conflictObj) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("idempotency conflict = %d %#v", status, conflictObj)
	}
	status, obj, _ = admin.do(t, http.MethodPost, "/api/v1/discoveries", map[string]any{"host_ids": []string{hOk}}, map[string]string{"Idempotency-Key": ""})
	if status != http.StatusUnprocessableEntity || errorCode(t, obj) != "INVALID_ARGUMENT" {
		t.Fatalf("missing idempotency key = %d %#v", status, obj)
	}
	var countRuns int
	_ = env.db.QueryRowContext(ctx, store.Rebind(env.driver, `SELECT COUNT(*) FROM workflow_run`)).Scan(&countRuns)
	// Two runs were created after runsBefore: the unknown-host attempt did not
	// create one, the 9+1 did not, and the idempotent replay reused runIDA.
	if countRuns != runsBefore+1 {
		t.Fatalf("run count after idempotency = %d, want %d", countRuns, runsBefore+1)
	}
	_ = time.Second
}
