package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"dux/internal/domain/access"
	"dux/internal/store"
)

func TestCandidateReadsAndAtomicReview(t *testing.T) {
	runForTargets(t, func(t *testing.T, target databaseTarget) {
		env := newDiscoveryEnv(t, target)
		admin := env.admin
		_, instanceID, hostID := confirmStandaloneForBE07(t, env, admin, env.idcB, "get-sentinel", "10.0.70.1", 6379, "redis", "master", "/data/get-sentinel", map[string]any{"node_id": "sentinel-node"})
		_, _ = seedAccount(t, env.db, env.driver, "read-other", "read-other-pass", access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: env.idcA}})
		other := newAPIClient(t, env.server.URL)
		other.login(t, "read-other", "read-other-pass")
		env.advance(time.Second)
		runID := env.mustSubmitDiscovery(t, []string{hostID}, "foreign-terminal")
		obs := obsAt("10.0.70.1", 6379, "redis", "7.2.4", "master", "/data/get-sentinel", map[string]any{"node_id": "sentinel-node"})
		results := map[string]hostScanResult{hostID: {observations: []map[string]any{obs}}}
		finishWorkflowWithoutMaterializing(t, env, runID, results)
		assertRunFinalization(t, env, runID, false)

		for _, client := range []*apiClient{other, admin} {
			if cands := env.listCandidates(t, client, "run_id="+runID); len(cands) != 0 {
				t.Fatalf("terminal run before background materialization = %#v", cands)
			}
		}
		if countRows(t, env, `SELECT COUNT(*) FROM observation WHERE run_id = ?`, runID) != 0 ||
			countRows(t, env, `SELECT COUNT(*) FROM candidate WHERE run_id = ?`, runID) != 0 ||
			countRows(t, env, `SELECT COUNT(*) FROM instance WHERE id = ? AND management_state = 'active' AND binding_version = 1`, instanceID) != 1 ||
			countRows(t, env, `SELECT COUNT(*) FROM binding_history WHERE instance_id = ? AND action = 'isolate'`, instanceID) != 0 {
			t.Fatal("candidate GET changed discovery or binding sentinels")
		}
		sweep := func() {
			t.Helper()
			if _, err := env.app.Worker().ProcessOnce(context.Background()); err != nil {
				t.Fatalf("worker finalization: %v", err)
			}
		}
		sweep()
		cand := singleCandidateForRun(t, env, admin, runID)
		id := cand["id"].(string)
		assertRunFinalization(t, env, runID, true)
		if countRows(t, env, `SELECT COUNT(*) FROM observation WHERE run_id = ?`, runID) != 1 ||
			countRows(t, env, `SELECT COUNT(*) FROM instance WHERE id = ? AND management_state = 'active' AND binding_version = 1`, instanceID) != 1 {
			t.Fatal("initial observation changed the confirmed binding")
		}

		path := "/api/v1/candidates/" + id + "/recheck"
		version := int(cand["version"].(float64))
		body := map[string]int{"version": version}
		counts := func() [3]int {
			return [3]int{countRows(t, env, `SELECT COUNT(*) FROM workflow_run`), countRows(t, env, `SELECT COUNT(*) FROM job`), countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'candidate.recheck' AND result = 'success'`)}
		}
		before := counts()
		for _, invalid := range []any{nil, json.RawMessage(`{}`), json.RawMessage(`{"version":null}`), json.RawMessage(`{"version":1.0}`), json.RawMessage(`{"version":"1"}`), json.RawMessage(`{"version":0}`), json.RawMessage(`{"version":1,"version":2}`), json.RawMessage(`{"Version":1}`), json.RawMessage(`{"version":1,"extra":true}`)} {
			status, obj, raw := admin.do(t, http.MethodPost, path, invalid, map[string]string{"Idempotency-Key": "invalid-version"})
			if status != http.StatusUnprocessableEntity || errorCode(t, obj) != "INVALID_ARGUMENT" {
				t.Fatalf("invalid version %s = %d %s", invalid, status, raw)
			}
		}
		status, obj, raw := admin.do(t, http.MethodPost, path, map[string]int{"version": version + 1}, map[string]string{"Idempotency-Key": "stale-version"})
		if status != http.StatusConflict || errorCode(t, obj) != "STALE_VERSION" || counts() != before {
			t.Fatalf("stale version = %d %s", status, raw)
		}

		type result struct {
			status int
			obj    map[string]any
		}
		var replies [2]result
		var workers sync.WaitGroup
		start := make(chan struct{})
		for i := range replies {
			workers.Add(1)
			go func(i int) {
				defer workers.Done()
				<-start
				status, obj, _ := admin.do(t, http.MethodPost, path, body, map[string]string{"Idempotency-Key": fmt.Sprintf("contender-%d", i)})
				replies[i] = result{status, obj}
			}(i)
		}
		close(start)
		workers.Wait()
		winner := -1
		for i, reply := range replies {
			if reply.status == http.StatusAccepted && winner < 0 {
				winner = i
				continue
			}
			if reply.status != http.StatusConflict || errorCode(t, reply.obj) != "REVIEW_PENDING" {
				t.Fatalf("contended rechecks = %#v", replies)
			}
		}
		if winner < 0 || counts() != [3]int{before[0] + 1, before[1] + 1, before[2] + 1} {
			t.Fatalf("contended recheck counts before %v after %v replies %#v", before, counts(), replies)
		}
		reviewID := dataMap(t, replies[winner].obj)["run_id"].(string)
		key := map[string]string{"Idempotency-Key": fmt.Sprintf("contender-%d", winner)}
		status, obj, raw = admin.do(t, http.MethodPost, path, map[string]int{"version": version + 1}, key)
		if status != http.StatusConflict || errorCode(t, obj) != "IDEMPOTENCY_CONFLICT" {
			t.Fatalf("review replay with changed version = %d %s", status, raw)
		}

		replacement := obsAt("10.0.70.1", 6379, "redis", "7.2.4", "master", "/data/get-sentinel", map[string]any{"node_id": "replacement-node"})
		finishWorkflowWithoutMaterializing(t, env, reviewID, map[string]hostScanResult{hostID: {observations: []map[string]any{replacement}}})
		assertRunFinalization(t, env, reviewID, false)
		status, obj, raw = other.do(t, http.MethodGet, "/api/v1/candidates/"+id, nil, nil)
		if status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
			t.Fatalf("foreign candidate detail = %d %s", status, raw)
		}
		if cands := env.listCandidates(t, other, "run_id="+runID); len(cands) != 0 {
			t.Fatalf("foreign list leaked candidate: %#v", cands)
		}
		if current := getCandidateData(t, admin, id); current["review_status"] != "pending" || current["version"] != float64(version) ||
			countRows(t, env, `SELECT COUNT(*) FROM observation WHERE run_id = ?`, reviewID) != 0 ||
			countRows(t, env, `SELECT COUNT(*) FROM instance WHERE id = ? AND management_state = 'active' AND binding_version = 1`, instanceID) != 1 ||
			countRows(t, env, `SELECT COUNT(*) FROM binding_history WHERE instance_id = ? AND action = 'isolate'`, instanceID) != 0 {
			t.Fatalf("candidate GET changed review or asset sentinels: %#v", current)
		}
		sweep()
		sweep()
		assertRunFinalization(t, env, reviewID, true)
		current := getCandidateData(t, admin, id)
		hasIdentityConflict := false
		for _, raw := range current["conflicts"].([]any) {
			conflict := raw.(map[string]any)
			hasIdentityConflict = hasIdentityConflict || (conflict["code"] == "IDENTITY_CONFLICT" && conflict["blocking"] == true)
		}
		if current["review_status"] != "changed" || current["version"] != float64(version+1) || !hasIdentityConflict ||
			countRows(t, env, `SELECT COUNT(*) FROM observation WHERE run_id = ?`, reviewID) != 1 ||
			countRows(t, env, `SELECT COUNT(*) FROM instance WHERE id = ? AND management_state = 'isolated' AND binding_version = 2`, instanceID) != 1 ||
			countRows(t, env, `SELECT COUNT(*) FROM binding_history WHERE instance_id = ? AND action = 'isolate'`, instanceID) != 1 ||
			countRows(t, env, `SELECT COUNT(*) FROM port_claim WHERE owner_id = ?`, instanceID) != 1 {
			t.Fatalf("recheck should materialize once and isolate the replacement: %#v", current)
		}
		rejected, rejectBody := confirmCall(t, admin, id, "confirm-isolated", map[string]any{
			"version": current["version"], "name": "blocked-review", "topology": "standalone", "expected_members": expectedMembersFor(current),
		})
		if rejected != http.StatusConflict || errorCode(t, rejectBody) != "REVIEW_REQUIRED" ||
			countRows(t, env, `SELECT COUNT(*) FROM cluster`) != 1 {
			t.Fatalf("confirmation after replacement review = %d %#v", rejected, rejectBody)
		}

		status, obj, raw = admin.do(t, http.MethodPost, path, body, key)
		if status != http.StatusAccepted || dataMap(t, obj)["run_id"] != reviewID || counts() != [3]int{before[0] + 1, before[1] + 1, before[2] + 1} {
			t.Fatalf("review replay after version advanced = %d %s", status, raw)
		}
	})
}

func assertRunFinalization(t *testing.T, env *discoveryEnv, runID string, finalized bool) {
	t.Helper()
	status, obj, raw := env.admin.do(t, http.MethodGet, "/api/v1/runs/"+runID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET run %s = %d %s", runID, status, raw)
	}
	view := dataMap(t, obj)["run"].(map[string]any)
	got, present := view["discovery_finalized_at"]
	if !present || view["state"] != "succeeded" {
		t.Fatalf("run view = %#v", view)
	}
	if !finalized {
		if got != nil {
			t.Fatalf("terminal run marked finalized before background work: %#v", view)
		}
		return
	}
	stored, err := store.GetRun(context.Background(), env.db, env.driver, runID)
	if err != nil || stored.DiscoveryFinalizedAt == nil || got != stored.DiscoveryFinalizedAt.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("published finalization time = %v, persisted run = %+v, err=%v", got, stored, err)
	}
}

// Advance the real worker step, leaving the committed run for the next background sweep.
func finishWorkflowWithoutMaterializing(t *testing.T, env *discoveryEnv, runID string, results map[string]hostScanResult) {
	t.Helper()
	env.commitDiscoveryReceipts(t, runID, results)
	ctx := context.Background()
	env.advance(time.Second)
	steps, err := store.ClaimSteps(ctx, env.db, env.driver, "staged-worker", 10, env.nowTime(), time.Minute)
	if err != nil || len(steps) != 1 || steps[0].RunID != runID {
		t.Fatalf("stage steps: %+v, %v", steps, err)
	}
	done, err := env.app.Worker().ProcessStep(ctx, steps[0])
	if err != nil || !done {
		t.Fatalf("advance staged step: %v, %v", done, err)
	}
}

func TestHostRegistrationAndDisabledDiscovery(t *testing.T) {
	runForTargets(t, func(t *testing.T, target databaseTarget) {
		env := newDiscoveryEnv(t, target)
		admin := env.admin
		hostBody := map[string]string{"idc_id": env.idcA, "name": "replayed-host"}
		status, obj, raw := admin.do(t, http.MethodPost, "/api/v1/hosts", hostBody, nil)
		if status != http.StatusUnprocessableEntity || errorCode(t, obj) != "INVALID_ARGUMENT" {
			t.Fatalf("registration without key = %d %s", status, raw)
		}
		key := map[string]string{"Idempotency-Key": "register-host"}
		status, obj, raw = admin.do(t, http.MethodPost, "/api/v1/hosts", hostBody, key)
		if status != http.StatusCreated {
			t.Fatalf("register host = %d %s", status, raw)
		}
		hostID := dataMap(t, obj)["id"].(string)
		status, obj, raw = admin.do(t, http.MethodPost, "/api/v1/hosts", hostBody, key)
		if status != http.StatusCreated || dataMap(t, obj)["id"] != hostID {
			t.Fatalf("registration replay = %d %s", status, raw)
		}
		hostBody["name"] = "other-name"
		status, obj, raw = admin.do(t, http.MethodPost, "/api/v1/hosts", hostBody, key)
		if status != http.StatusConflict || errorCode(t, obj) != "IDEMPOTENCY_CONFLICT" ||
			countRows(t, env, `SELECT COUNT(*) FROM host`) != 1 ||
			countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'host.create' AND result = 'success'`) != 1 {
			t.Fatalf("host key conflict = %d %s", status, raw)
		}

		clusterID, instanceID, _ := confirmStandaloneForBE07(t, env, admin, env.idcA, "before-disable", "10.0.71.1", 6379, "redis", "master", "/data/feature", nil)
		_, _ = seedAccount(t, env.db, env.driver, "feature-dba", "feature-pass-1", access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: env.idcA}})
		_, srv := startTestAppWithDiscovery(t, env.dbConfig, env.driver, env.nowTime, false)
		beforeJobs := countRows(t, env, `SELECT COUNT(*) FROM job`)
		checkFeatures := func(data map[string]any, want bool) {
			t.Helper()
			features, ok := data["features"].(map[string]any)
			if !ok || features["discovery"] != want {
				t.Fatalf("features = %#v, want discovery %t", data["features"], want)
			}
		}
		status, obj, raw = admin.do(t, http.MethodGet, "/api/v1/me", nil, nil)
		if status != http.StatusOK {
			t.Fatalf("me before disable = %d %s", status, raw)
		}
		checkFeatures(dataMap(t, obj), true)
		for _, account := range []struct{ name, pass string }{{"admin", "admin-pass-1"}, {"feature-dba", "feature-pass-1"}} {
			client := newAPIClient(t, srv.URL)
			checkFeatures(client.login(t, account.name, account.pass), false)
			status, obj, raw := client.do(t, http.MethodGet, "/api/v1/me", nil, nil)
			if status != http.StatusOK {
				t.Fatalf("me with feature disabled = %d %s", status, raw)
			}
			checkFeatures(dataMap(t, obj), false)
			for _, route := range []struct{ method, path string }{
				{http.MethodPost, "/api/v1/discoveries"},
				{http.MethodGet, "/api/v1/candidates"},
				{http.MethodGet, "/api/v1/candidates/other"},
				{http.MethodPost, "/api/v1/candidates/other/recheck"},
				{http.MethodPost, "/api/v1/candidates/other/confirm"},
				{http.MethodPost, "/api/v1/instances/" + instanceID + "/reconcile"},
			} {
				status, obj, raw := client.do(t, route.method, route.path, nil, nil)
				if status != http.StatusForbidden || errorCode(t, obj) != "FEATURE_DISABLED" {
					t.Fatalf("%s %s as %s = %d %s", route.method, route.path, account.name, status, raw)
				}
			}
			_ = getClusterDetail(t, client, clusterID)
			wantApproval := http.StatusForbidden
			if account.name == "admin" {
				wantApproval = http.StatusOK
			}
			approveHost(t, client, hostID, wantApproval)
		}
		if n := countRows(t, env, `SELECT COUNT(*) FROM job`); n != beforeJobs {
			t.Fatalf("disabled feature created jobs: before %d after %d", beforeJobs, n)
		}
	})
}
