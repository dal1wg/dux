package integration

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"dux/internal/domain/access"
	"dux/internal/master/controller"
	"dux/internal/store"
)

func getClusterDetail(t *testing.T, c *apiClient, clusterID string) map[string]any {
	t.Helper()
	status, obj, raw := c.do(t, http.MethodGet, "/api/v1/clusters/"+clusterID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET cluster %s = %d %s", clusterID, status, raw)
	}
	return dataMap(t, obj)
}

func clusterInstance(t *testing.T, detail map[string]any, instanceID string) map[string]any {
	t.Helper()
	raw, _ := detail["instances"].([]any)
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if ok && m["id"] == instanceID {
			return m
		}
	}
	t.Fatalf("instance %s not found in cluster detail: %#v", instanceID, detail["instances"])
	return nil
}

func confirmStandaloneForBE07(t *testing.T, env *discoveryEnv, admin *apiClient, idcID, tag, addr string, port int, engine, role, dataDir string, extra map[string]any) (clusterID, instanceID, hostID string) {
	t.Helper()
	hostID = env.createApprovedHost(t, admin, idcID, "be07-"+tag)
	obs := standaloneObs(addr, port, engine, "7.2.4", role, dataDir)
	for k, v := range extra {
		obs[k] = v
	}
	results := map[string]hostScanResult{hostID: {observations: []map[string]any{obs}}}
	runID := env.mustSubmitDiscovery(t, []string{hostID}, "be07-discover-"+tag)
	env.completeDiscoveryRun(t, runID, results)
	cand := singleCandidateForRun(t, env, admin, runID)
	candID := cand["id"].(string)
	reviewed := recheckCandidateFlow(t, env, admin, candID, "be07-recheck-"+tag, results)
	status, obj := confirmCall(t, admin, candID, "be07-confirm-"+tag, map[string]any{
		"version": reviewed["version"], "name": "be07-" + tag, "topology": "standalone", "expected_members": expectedMembersFor(reviewed),
	})
	if status != http.StatusCreated {
		t.Fatalf("confirm %s = %d %#v", tag, status, obj)
	}
	clusterID = dataMap(t, obj)["cluster_id"].(string)
	detail := getClusterDetail(t, admin, clusterID)
	insts := detail["instances"].([]any)
	if len(insts) != 1 {
		t.Fatalf("standalone cluster %s instances = %d", tag, len(insts))
	}
	instanceID = insts[0].(map[string]any)["id"].(string)
	return clusterID, instanceID, hostID
}

func runDiscoveryObservation(t *testing.T, env *discoveryEnv, hostID, key string, obs map[string]any) {
	t.Helper()
	env.advance(time.Second)
	results := map[string]hostScanResult{hostID: {observations: []map[string]any{obs}}}
	runID := env.mustSubmitDiscovery(t, []string{hostID}, key)
	env.completeDiscoveryRun(t, runID, results)
}

func reconcileCall(t *testing.T, c *apiClient, instanceID, key string, body map[string]any) (int, map[string]any) {
	t.Helper()
	status, obj, _ := c.do(t, http.MethodPost, "/api/v1/instances/"+instanceID+"/reconcile", body, map[string]string{"Idempotency-Key": key})
	return status, obj
}

// TestBE07 covers S07: identity continuity across restart and master/replica
// role change, isolation on identity conflict, binding version validation,
// review same_instance/replacement, late sample rejection, cluster detail
// topology/differences/freshness, and scoped cluster access.
func TestBE07(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runBE07ForTarget(t, target)
		})
	}
}

func runBE07ForTarget(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnv(t, target)
	admin := env.admin
	reconciler := env.app.Reconciler()

	// --- Continuity and isolation on a standalone binding.
	keepClusterID, keepInstanceID, keepHostID := confirmStandaloneForBE07(t, env, admin, env.idcA, "keep", "10.0.10.1", 6379, "redis", "master", "/data/keep", map[string]any{"process_start_time": "proc-keep-1", "node_id": "keep-node"})
	detail := getClusterDetail(t, admin, keepClusterID)
	if detail["topology"] != "standalone" || len(detail["shards"].([]any)) != 1 {
		t.Fatalf("initial standalone detail = %#v", detail)
	}
	inst := clusterInstance(t, detail, keepInstanceID)
	if inst["management_state"] != "active" || inst["binding_version"].(float64) != 1 || inst["role"] != "master" || inst["data_dir"] != "/data/keep" {
		t.Fatalf("initial instance = %#v", inst)
	}
	if len(detail["differences"].([]any)) != 0 {
		t.Fatalf("initial differences = %#v", detail["differences"])
	}
	if fresh := detail["freshness"].(map[string]any); fresh["state"] != "fresh" || fresh["last_observed_at"] == nil {
		t.Fatalf("initial freshness = %#v", fresh)
	}
	// Binding validation: active + current version passes; stale version fails.
	if err := reconciler.ValidateBinding(keepInstanceID, 1); err != nil {
		t.Fatalf("ValidateBinding active current = %v", err)
	}
	if err := reconciler.ValidateBinding(keepInstanceID, 2); !errors.Is(err, controller.ErrStaleBinding) {
		t.Fatalf("ValidateBinding active stale = %v", err)
	}

	// The persistent node ID establishes continuity across a restart.
	runDiscoveryObservation(t, env, keepHostID, "be07-keep-restart", obsAt("10.0.10.1", 6379, "redis", "7.3.0", "master", "/data/keep", map[string]any{"process_start_time": "proc-keep-2", "node_id": "keep-node"}))
	inst = clusterInstance(t, getClusterDetail(t, admin, keepClusterID), keepInstanceID)
	if inst["management_state"] != "active" || inst["binding_version"].(float64) != 1 {
		t.Fatalf("restart observation changed binding: %#v", inst)
	}
	var observedVersion, procStart, observedProcStart string
	if err := env.db.QueryRowContext(context.Background(), store.Rebind(env.driver, `SELECT observed_version, process_start_time, observed_process_start_time FROM instance WHERE id = ?`), keepInstanceID).Scan(&observedVersion, &procStart, &observedProcStart); err != nil || observedVersion != "7.3.0" || procStart != "proc-keep-2" || observedProcStart != "proc-keep-2" {
		t.Fatalf("observed after restart = version=%q proc=%q observed_proc=%q err=%v", observedVersion, procStart, observedProcStart, err)
	}

	// Master -> replica role change alone keeps the ID and shows up as a difference.
	runDiscoveryObservation(t, env, keepHostID, "be07-keep-role", obsAt("10.0.10.1", 6379, "redis", "7.3.0", "replica", "/data/keep", map[string]any{"process_start_time": "proc-keep-2", "node_id": "keep-node"}))
	detail = getClusterDetail(t, admin, keepClusterID)
	inst = clusterInstance(t, detail, keepInstanceID)
	if inst["management_state"] != "active" || inst["binding_version"].(float64) != 1 || inst["role"] != "master" || inst["observed_role"] != "replica" {
		t.Fatalf("role change did not keep identity: %#v", inst)
	}
	foundRoleDiff := false
	for _, raw := range detail["differences"].([]any) {
		d := raw.(map[string]any)
		if d["instance_id"] == keepInstanceID && d["field"] == "role" && d["confirmed"] == "master" && d["observed"] == "replica" {
			foundRoleDiff = true
		}
	}
	if !foundRoleDiff {
		t.Fatalf("role difference missing: %#v", detail["differences"])
	}

	// Same host/port with a different data directory isolates the old binding.
	runDiscoveryObservation(t, env, keepHostID, "be07-keep-datadir", obsAt("10.0.10.1", 6379, "redis", "7.3.0", "replica", "/data/keep-new", map[string]any{"process_start_time": "proc-keep-2", "node_id": "keep-node"}))
	detail = getClusterDetail(t, admin, keepClusterID)
	inst = clusterInstance(t, detail, keepInstanceID)
	if inst["management_state"] != "isolated" || inst["binding_version"].(float64) != 2 || inst["isolation_reason"] != "data_dir_changed" {
		t.Fatalf("data_dir change did not isolate: %#v", inst)
	}
	if err := reconciler.ValidateBinding(keepInstanceID, 2); !errors.Is(err, controller.ErrInstanceIsolated) {
		t.Fatalf("ValidateBinding isolated = %v", err)
	}
	if err := reconciler.ValidateBinding(keepInstanceID, 1); !errors.Is(err, controller.ErrInstanceIsolated) {
		t.Fatalf("ValidateBinding isolated old version = %v", err)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM binding_history WHERE instance_id = ? AND action = 'isolate'`, keepInstanceID); n != 1 {
		t.Fatalf("isolate history entries = %d", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'instance.isolate' AND target_id = ?`, keepInstanceID); n != 1 {
		t.Fatalf("isolate audit entries = %d", n)
	}

	// A late/replayed sample with the old data directory must not restore or
	// remap the isolated binding.
	runDiscoveryObservation(t, env, keepHostID, "be07-keep-late", obsAt("10.0.10.1", 6379, "redis", "7.3.0", "replica", "/data/keep", map[string]any{"process_start_time": "proc-keep-2", "node_id": "keep-node"}))
	inst = clusterInstance(t, getClusterDetail(t, admin, keepClusterID), keepInstanceID)
	if inst["management_state"] != "isolated" || inst["binding_version"].(float64) != 2 {
		t.Fatalf("late sample altered isolated binding: %#v", inst)
	}

	// Reconcile same_instance rejects stale versions and invalid decisions.
	status, obj := reconcileCall(t, admin, keepInstanceID, "be07-keep-recon-stale", map[string]any{"decision": "same_instance", "version": 1})
	if status != http.StatusConflict || errorCode(t, obj) != "STALE_VERSION" {
		t.Fatalf("reconcile stale version = %d %#v", status, obj)
	}
	status, obj = reconcileCall(t, admin, keepInstanceID, "be07-keep-recon-bad", map[string]any{"decision": "bogus", "version": 2})
	if status != http.StatusUnprocessableEntity || errorCode(t, obj) != "INVALID_ARGUMENT" {
		t.Fatalf("reconcile invalid decision = %d %#v", status, obj)
	}
	status, obj = reconcileCall(t, admin, keepInstanceID, "be07-keep-recon-same", map[string]any{"decision": "same_instance", "version": 2, "reason": "verified same data dir"})
	if status != http.StatusOK {
		t.Fatalf("reconcile same_instance = %d %#v", status, obj)
	}
	recData := dataMap(t, obj)
	if recData["instance_id"] != keepInstanceID || recData["decision"] != "same_instance" || recData["binding_version"].(float64) != 3 {
		t.Fatalf("same_instance response = %#v", recData)
	}
	inst = clusterInstance(t, getClusterDetail(t, admin, keepClusterID), keepInstanceID)
	if inst["management_state"] != "active" || inst["binding_version"].(float64) != 3 || inst["data_dir"] != "/data/keep" {
		t.Fatalf("restored instance = %#v", inst)
	}
	var restoredObservedDir, restoredObservedRole string
	if err := env.db.QueryRowContext(context.Background(), store.Rebind(env.driver, `SELECT observed_data_dir, observed_role FROM instance WHERE id = ?`), keepInstanceID).Scan(&restoredObservedDir, &restoredObservedRole); err != nil || restoredObservedDir != "/data/keep-new" || restoredObservedRole != "replica" {
		t.Fatalf("restored observed fields = dir=%q role=%q err=%v", restoredObservedDir, restoredObservedRole, err)
	}
	if err := reconciler.ValidateBinding(keepInstanceID, 2); !errors.Is(err, controller.ErrStaleBinding) {
		t.Fatalf("ValidateBinding pre-restore version = %v", err)
	}
	if err := reconciler.ValidateBinding(keepInstanceID, 3); err != nil {
		t.Fatalf("ValidateBinding restored = %v", err)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM binding_history WHERE instance_id = ? AND action = 'restore_same_instance'`, keepInstanceID); n != 1 {
		t.Fatalf("restore history entries = %d", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'instance.reconcile' AND target_id = ?`, keepInstanceID); n != 1 {
		t.Fatalf("reconcile audit entries = %d", n)
	}
	// Idempotent replay and same-key different-body conflict.
	status, obj = reconcileCall(t, admin, keepInstanceID, "be07-keep-recon-same", map[string]any{"decision": "same_instance", "version": 2, "reason": "verified same data dir"})
	if status != http.StatusOK || dataMap(t, obj)["binding_version"].(float64) != 3 {
		t.Fatalf("same_instance replay = %d %#v", status, obj)
	}
	status, obj = reconcileCall(t, admin, keepInstanceID, "be07-keep-recon-same", map[string]any{"decision": "same_instance", "version": 2, "reason": "different reason"})
	if status != http.StatusConflict || errorCode(t, obj) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("reconcile same key diff body = %d %#v", status, obj)
	}

	// Cluster membership appearing on a standalone binding isolates it as a
	// cluster change; review restores the same ID at the new version.
	clusterObsForKeep := obsAt("10.0.10.1", 6379, "redis", "7.3.0", "replica", "/data/keep", map[string]any{
		"cluster_enabled": true, "cluster_state": "ok", "node_id": "node-keep-cluster",
		"cluster_nodes": []map[string]any{clusterNode("node-keep-cluster", "10.0.10.1:6379", "replica", "node-m", nil)},
	})
	runDiscoveryObservation(t, env, keepHostID, "be07-keep-cluster", clusterObsForKeep)
	inst = clusterInstance(t, getClusterDetail(t, admin, keepClusterID), keepInstanceID)
	if inst["management_state"] != "isolated" || inst["binding_version"].(float64) != 4 || inst["isolation_reason"] != "cluster_membership_changed" {
		t.Fatalf("cluster change did not isolate: %#v", inst)
	}
	status, obj = reconcileCall(t, admin, keepInstanceID, "be07-keep-recon-cluster", map[string]any{"decision": "same_instance", "version": 4})
	if status != http.StatusOK || dataMap(t, obj)["binding_version"].(float64) != 5 {
		t.Fatalf("same_instance after cluster change = %d %#v", status, obj)
	}
	if err := reconciler.ValidateBinding(keepInstanceID, 5); err != nil {
		t.Fatalf("ValidateBinding after second restore = %v", err)
	}

	// --- Same-port replacement creates a new ID and does not inherit scoped authorization.
	repClusterID, repOldID, repHostID := confirmStandaloneForBE07(t, env, admin, env.idcA, "replace", "10.0.10.2", 6380, "redis", "master", "/data/replace", map[string]any{"node_id": "node-r1"})
	// A different persistent node identity at the same host/port isolates the old binding.
	runDiscoveryObservation(t, env, repHostID, "be07-replace-nodeid", obsAt("10.0.10.2", 6380, "redis", "7.2.4", "master", "/data/replace", map[string]any{"node_id": "node-r2"}))
	inst = clusterInstance(t, getClusterDetail(t, admin, repClusterID), repOldID)
	if inst["management_state"] != "isolated" || inst["binding_version"].(float64) != 2 || inst["isolation_reason"] != "node_id_changed" {
		t.Fatalf("node id change did not isolate: %#v", inst)
	}
	status, obj = reconcileCall(t, admin, repOldID, "be07-replace-recon", map[string]any{"decision": "replacement", "version": 2, "reason": "server replaced"})
	if status != http.StatusOK {
		t.Fatalf("replacement reconcile = %d %#v", status, obj)
	}
	recData = dataMap(t, obj)
	repNewID, _ := recData["new_instance_id"].(string)
	if repNewID == "" || repNewID == repOldID || recData["decision"] != "replacement" || recData["binding_version"].(float64) != 1 {
		t.Fatalf("replacement response = %#v", recData)
	}
	repDetail := getClusterDetail(t, admin, repClusterID)
	if len(repDetail["instances"].([]any)) != 1 {
		t.Fatalf("cluster detail after replacement should contain only the new active instance: %#v", repDetail["instances"])
	}
	newInst := clusterInstance(t, repDetail, repNewID)
	if newInst["management_state"] != "active" || newInst["binding_version"].(float64) != 1 || newInst["node_id"] != "node-r2" {
		t.Fatalf("new instance = %#v", newInst)
	}
	if repDetail["binding_version"].(float64) != 2 {
		t.Fatalf("cluster binding_version after replacement = %#v", repDetail["binding_version"])
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM instance WHERE id = ? AND management_state = 'retired'`, repOldID); n != 1 {
		t.Fatalf("old instance not retired")
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM port_claim WHERE host_id = ? AND port = ? AND owner_id = ?`, repHostID, 6380, repNewID); n != 1 {
		t.Fatalf("port claim not moved to new instance")
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM endpoint_binding WHERE owner_kind = 'instance' AND host_id = ? AND port = ? AND owner_id = ? AND status = 'active'`, repHostID, 6380, repNewID); n != 1 {
		t.Fatalf("active endpoint binding for new instance missing")
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM endpoint_binding WHERE owner_kind = 'instance' AND owner_id = ? AND status = 'released'`, repOldID); n != 1 {
		t.Fatalf("old endpoint binding not released")
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'instance.reconcile' AND target_id = ?`, repOldID); n != 1 {
		t.Fatalf("replacement audit entries = %d", n)
	}
	if err := reconciler.ValidateBinding(repOldID, 2); !errors.Is(err, controller.ErrInstanceRetired) {
		t.Fatalf("ValidateBinding retired = %v", err)
	}
	if err := reconciler.ValidateBinding(repNewID, 2); !errors.Is(err, controller.ErrStaleBinding) {
		t.Fatalf("ValidateBinding new stale = %v", err)
	}
	if err := reconciler.ValidateBinding(repNewID, 1); err != nil {
		t.Fatalf("ValidateBinding new active = %v", err)
	}
	// Replay same replacement key returns the same new instance ID.
	status, obj = reconcileCall(t, admin, repOldID, "be07-replace-recon", map[string]any{"decision": "replacement", "version": 2, "reason": "server replaced"})
	if status != http.StatusOK || dataMap(t, obj)["new_instance_id"] != repNewID {
		t.Fatalf("replacement replay = %d %#v", status, obj)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM instance WHERE cluster_id = ?`, repClusterID); n != 2 {
		t.Fatalf("replacement replay created extra instance rows: %d", n)
	}

	// A user scoped to the old instance target can no longer reconcile the new ID.
	_, _ = seedAccount(t, env.db, env.driver, "scoped-dba", "scoped-pass-1", access.RoleDBA, []store.GrantScope{
		{Action: access.ActionInstanceReconcile, TargetID: repOldID},
		{Action: access.ActionInstanceReconcile, TargetID: repClusterID},
		{Action: access.ActionInstanceReconcile, TargetID: repHostID},
	})
	scopedDBA := newAPIClient(t, env.server.URL)
	scopedDBA.login(t, "scoped-dba", "scoped-pass-1")
	status, obj = reconcileCall(t, scopedDBA, repOldID, "be07-scope-old", map[string]any{"decision": "same_instance", "version": 2})
	if status != http.StatusConflict || errorCode(t, obj) != "INVALID_STATE" {
		t.Fatalf("scoped reconcile on old authorized target = %d %#v", status, obj)
	}
	status, obj = reconcileCall(t, scopedDBA, repNewID, "be07-scope-new", map[string]any{"decision": "same_instance", "version": 1})
	if status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
		t.Fatalf("scoped reconcile inherited authorization on new ID = %d %#v", status, obj)
	}

	// --- Cluster detail freshness becomes stale after 5 minutes without deleting.
	env.advance(6 * time.Minute)
	detailed := getClusterDetail(t, admin, keepClusterID)
	if detailed["status"] != "active" {
		t.Fatalf("cluster status after stale window = %#v", detailed["status"])
	}
	if n := len(detailed["instances"].([]any)); n != 1 {
		t.Fatalf("stale cluster lost instances: %d", n)
	}
	if fresh := detailed["freshness"].(map[string]any); fresh["state"] != "stale" {
		t.Fatalf("cluster freshness after 6m = %#v", fresh)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM cluster WHERE id = ?`, keepClusterID); n != 1 {
		t.Fatalf("cluster row deleted on stale observation")
	}

	// --- Scoped cluster access: readonly granted only idcA sees idcA clusters and 404 elsewhere.
	bClusterID, _, _ := confirmStandaloneForBE07(t, env, admin, env.idcB, "idcb", "10.0.11.1", 6381, "valkey", "master", "/data/idcb", nil)
	_, _ = seedAccount(t, env.db, env.driver, "idc-a-reader", "reader-pass-1", access.RoleReadOnly, []store.GrantScope{
		{Action: access.ActionClusterRead, IDCID: env.idcA},
	})
	reader := newAPIClient(t, env.server.URL)
	reader.login(t, "idc-a-reader", "reader-pass-1")
	status, obj, raw := reader.do(t, http.MethodGet, "/api/v1/clusters", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("reader list clusters = %d %s", status, raw)
	}
	items, _ := dataMap(t, obj)["items"].([]any)
	seenA, seenB := false, false
	for _, rawItem := range items {
		cl := rawItem.(map[string]any)
		if cl["id"] == keepClusterID {
			seenA = true
		}
		if cl["id"] == bClusterID {
			seenB = true
		}
	}
	if !seenA || seenB {
		t.Fatalf("scoped cluster list wrong: seenA=%v seenB=%v items=%#v", seenA, seenB, items)
	}
	status, obj, _ = reader.do(t, http.MethodGet, "/api/v1/clusters/"+keepClusterID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("reader get idcA cluster = %d %#v", status, obj)
	}
	status, obj, _ = reader.do(t, http.MethodGet, "/api/v1/clusters/"+bClusterID, nil, nil)
	if status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
		t.Fatalf("reader get idcB cluster = %d %#v", status, obj)
	}
}
