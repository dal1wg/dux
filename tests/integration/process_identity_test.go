package integration

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"dux/internal/domain/access"
	"dux/internal/master/controller"
	"dux/internal/store"
)

func instanceProcessIdentity(t *testing.T, env *discoveryEnv, instanceID string) (processStart, observedProcessStart, state, reason string, bindingVersion int64) {
	t.Helper()
	query := store.Rebind(env.driver, `SELECT process_start_time, observed_process_start_time, management_state, isolation_reason, binding_version FROM instance WHERE id = ?`)
	if err := env.db.QueryRowContext(context.Background(), query, instanceID).Scan(&processStart, &observedProcessStart, &state, &reason, &bindingVersion); err != nil {
		t.Fatalf("read instance process identity %s: %v", instanceID, err)
	}
	return
}

// TestProcessIdentityControllerRegression exercises the controller/reconciler
// path with real discovery runs persisted by the worker: reliable process start
// identity is persisted and read back, same-process and evidenced restart
// observations keep the ID without false isolation, complete observations
// without identity evidence isolate for manual review, and a confirmed
// replacement creates a new ID that does not inherit the old target grants.
func TestProcessIdentityControllerRegression(t *testing.T) {
	runForTargets(t, runProcessIdentityControllerRegression)
}

func runProcessIdentityControllerRegression(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnv(t, target)
	admin := env.admin
	reconciler := env.app.Reconciler()

	// The same tick and PID on a different boot identify a different process.
	const firstProcess = "boot:10000000-0000-4000-8000-000000000001:123:456"
	const afterBoot = "boot:10000000-0000-4000-8000-000000000002:123:456"
	keepClusterID, keepInstanceID, keepHostID := confirmStandaloneForBE07(t, env, admin, env.idcA, "proc-keep", "10.0.30.1", 6379, "redis", "master", "/data/proc-keep", map[string]any{"process_start_time": firstProcess})
	if proc, obsProc, state, _, version := instanceProcessIdentity(t, env, keepInstanceID); proc != firstProcess || obsProc != firstProcess || state != store.InstanceStateActive || version != 1 {
		t.Fatalf("initial persisted process identity = proc=%q observed=%q state=%s version=%d", proc, obsProc, state, version)
	}
	runDiscoveryObservation(t, env, keepHostID, "proc-role", standaloneObsAt("10.0.30.1", 6379, "redis", "7.2.4", "replica", "/data/proc-keep", firstProcess))
	in := clusterInstance(t, getClusterDetail(t, admin, keepClusterID), keepInstanceID)
	if in["management_state"] != store.InstanceStateActive || in["observed_role"] != "replica" || in["binding_version"] != float64(1) {
		t.Fatalf("role change on same process = %#v", in)
	}
	changed := standaloneObsAt("10.0.30.1", 6379, "redis", "7.2.4", "replica", "/data/proc-keep", afterBoot)
	changed["restart_evidence"] = true
	runDiscoveryObservation(t, env, keepHostID, "proc-changed-boot", changed)
	if proc, _, state, reason, version := instanceProcessIdentity(t, env, keepInstanceID); proc != firstProcess || state != store.InstanceStateIsolated || reason != "process_generation_changed" || version != 2 {
		t.Fatalf("changed process with role change = proc=%q state=%s reason=%q version=%d", proc, state, reason, version)
	}
	if err := reconciler.ValidateBinding(keepInstanceID, 2); !errors.Is(err, controller.ErrInstanceIsolated) {
		t.Fatalf("ValidateBinding isolated after reboot = %v", err)
	}
	status, obj := reconcileCall(t, admin, keepInstanceID, "proc-verified-restart", map[string]any{"decision": "same_instance", "version": 2, "reason": "verified restart independently"})
	if status != http.StatusOK {
		t.Fatalf("independently verified restart = %d %#v", status, obj)
	}
	runDiscoveryObservation(t, env, keepHostID, "proc-after-verified-restart", standaloneObsAt("10.0.30.1", 6379, "redis", "7.2.4", "replica", "/data/proc-keep", afterBoot))
	if proc, obsProc, state, reason, version := instanceProcessIdentity(t, env, keepInstanceID); proc != afterBoot || obsProc != afterBoot || state != store.InstanceStateActive || reason != "" || version != 3 {
		t.Fatalf("process after verified restart = proc=%q observed=%q state=%s reason=%q version=%d", proc, obsProc, state, reason, version)
	}

	// --- Legacy standalone binding without node ID or persisted process start.
	legacyClusterID, legacyInstanceID, legacyHostID := confirmStandaloneForBE07(t, env, admin, env.idcA, "proc-legacy", "10.0.30.2", 6380, "redis", "master", "/data/proc-legacy", nil)
	if proc, obsProc, state, _, version := instanceProcessIdentity(t, env, legacyInstanceID); proc != "" || obsProc != "" || state != store.InstanceStateActive || version != 1 {
		t.Fatalf("legacy persisted process identity = proc=%q observed=%q state=%s version=%d", proc, obsProc, state, version)
	}
	// Complete same-port observation with no process identity and no explicit
	// process identity must isolate rather than inherit the old ID. A payload
	// boolean hint alone cannot establish a trustworthy process generation.
	legacyObs := standaloneObs("10.0.30.2", 6380, "redis", "7.2.4", "master", "/data/proc-legacy")
	legacyObs["restart_evidence"] = true
	runDiscoveryObservation(t, env, legacyHostID, "proc-legacy-obs", legacyObs)
	inst := clusterInstance(t, getClusterDetail(t, admin, legacyClusterID), legacyInstanceID)
	if inst["management_state"] != store.InstanceStateIsolated || inst["isolation_reason"] != "missing_persistent_identity_evidence" || inst["binding_version"].(float64) != 2 {
		t.Fatalf("legacy same-port observation did not isolate: %#v", inst)
	}
	if err := reconciler.ValidateBinding(legacyInstanceID, 2); !errors.Is(err, controller.ErrInstanceIsolated) {
		t.Fatalf("ValidateBinding legacy isolated = %v", err)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM binding_history WHERE instance_id = ? AND action = 'isolate'`, legacyInstanceID); n != 1 {
		t.Fatalf("legacy isolate history entries = %d", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'instance.isolate' AND target_id = ?`, legacyInstanceID); n != 1 {
		t.Fatalf("legacy isolate audit entries = %d", n)
	}
	// A late/newer process start observed while isolated cannot restore or
	// mutate the binding automatically.
	runDiscoveryObservation(t, env, legacyHostID, "proc-legacy-late", standaloneObsAt("10.0.30.2", 6380, "redis", "7.2.4", "master", "/data/proc-legacy", afterBoot))
	if proc, obsProc, state, reason, version := instanceProcessIdentity(t, env, legacyInstanceID); proc != "" || obsProc != "" || state != store.InstanceStateIsolated || reason != "missing_persistent_identity_evidence" || version != 2 {
		t.Fatalf("isolated binding changed by observation = proc=%q observed=%q state=%s reason=%q version=%d", proc, obsProc, state, reason, version)
	}

	// Manual review restores the same instance ID; the observed process start
	// from the isolated evidence is not adopted as the confirmed baseline when
	// the isolation snapshot had no start identity.
	status, obj = reconcileCall(t, admin, legacyInstanceID, "proc-legacy-same", map[string]any{"decision": "same_instance", "version": 2, "reason": "verified same instance"})
	if status != http.StatusOK || dataMap(t, obj)["binding_version"].(float64) != 3 {
		t.Fatalf("legacy same_instance = %d %#v", status, obj)
	}
	if proc, obsProc, state, reason, version := instanceProcessIdentity(t, env, legacyInstanceID); proc != "" || obsProc != "" || state != store.InstanceStateActive || reason != "" || version != 3 {
		t.Fatalf("restored legacy identity = proc=%q observed=%q state=%s reason=%q version=%d", proc, obsProc, state, reason, version)
	}

	// A process start appearing on the restored legacy binding without a
	// persisted baseline is still not trustworthy restart evidence: isolate for
	// manual review, then confirm replacement.
	runDiscoveryObservation(t, env, legacyHostID, "proc-legacy-newgen", standaloneObsAt("10.0.30.2", 6380, "redis", "7.2.4", "master", "/data/proc-legacy", afterBoot))
	if proc, obsProc, state, reason, version := instanceProcessIdentity(t, env, legacyInstanceID); proc != "" || state != store.InstanceStateIsolated || reason != "missing_persistent_identity_evidence" || version != 4 {
		t.Fatalf("restored legacy binding new generation = proc=%q observed=%q state=%s reason=%q version=%d", proc, obsProc, state, reason, version)
	}

	_, _ = seedAccount(t, env.db, env.driver, "proc-scoped-dba", "proc-pass-1", access.RoleDBA, []store.GrantScope{
		{Action: access.ActionInstanceReconcile, TargetID: legacyInstanceID},
		{Action: access.ActionInstanceReconcile, TargetID: legacyClusterID},
		{Action: access.ActionInstanceReconcile, TargetID: legacyHostID},
	})
	scopedDBA := newAPIClient(t, env.server.URL)
	scopedDBA.login(t, "proc-scoped-dba", "proc-pass-1")

	status, obj = reconcileCall(t, admin, legacyInstanceID, "proc-legacy-replace", map[string]any{"decision": "replacement", "version": 4, "reason": "confirmed process replacement"})
	if status != http.StatusOK {
		t.Fatalf("legacy replacement = %d %#v", status, obj)
	}
	recData := dataMap(t, obj)
	newInstanceID, _ := recData["new_instance_id"].(string)
	if newInstanceID == "" || newInstanceID == legacyInstanceID || recData["decision"] != "replacement" || recData["binding_version"].(float64) != 1 {
		t.Fatalf("legacy replacement response = %#v", recData)
	}
	if proc, obsProc, state, _, version := instanceProcessIdentity(t, env, newInstanceID); proc != afterBoot || obsProc != afterBoot || state != store.InstanceStateActive || version != 1 {
		t.Fatalf("replacement instance process identity = proc=%q observed=%q state=%s version=%d", proc, obsProc, state, version)
	}
	if proc, _, state, _, _ := instanceProcessIdentity(t, env, legacyInstanceID); proc != "" || state != store.InstanceStateRetired {
		t.Fatalf("old legacy instance after replacement = proc=%q state=%s", proc, state)
	}
	if err := reconciler.ValidateBinding(legacyInstanceID, 5); !errors.Is(err, controller.ErrInstanceRetired) {
		t.Fatalf("ValidateBinding retired legacy = %v", err)
	}
	if err := reconciler.ValidateBinding(newInstanceID, 1); err != nil {
		t.Fatalf("ValidateBinding replacement active = %v", err)
	}
	// The old target grants do not authorize reconciling the new instance ID.
	status, obj = reconcileCall(t, scopedDBA, legacyInstanceID, "proc-scope-old", map[string]any{"decision": "same_instance", "version": 5})
	if status != http.StatusConflict || errorCode(t, obj) != "INVALID_STATE" {
		t.Fatalf("scoped reconcile on old authorized target = %d %#v", status, obj)
	}
	status, obj = reconcileCall(t, scopedDBA, newInstanceID, "proc-scope-new", map[string]any{"decision": "same_instance", "version": 1})
	if status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
		t.Fatalf("scoped reconcile inherited authorization on new instance ID = %d %#v", status, obj)
	}
}
