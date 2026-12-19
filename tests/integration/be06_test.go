package integration

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"dux/internal/store"
)

func getCandidateData(t *testing.T, c *apiClient, id string) map[string]any {
	t.Helper()
	status, obj, raw := c.do(t, http.MethodGet, "/api/v1/candidates/"+id, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET candidate %s = %d %s", id, status, raw)
	}
	return dataMap(t, obj)
}

func recheckCandidateFlow(t *testing.T, env *discoveryEnv, c *apiClient, candID, idemKey string, results map[string]hostScanResult) map[string]any {
	t.Helper()
	version := getCandidateData(t, c, candID)["version"]
	status, obj, raw := c.do(t, http.MethodPost, "/api/v1/candidates/"+candID+"/recheck", map[string]any{"version": version}, map[string]string{"Idempotency-Key": idemKey})
	if status != http.StatusAccepted {
		t.Fatalf("recheck %s = %d %s", candID, status, raw)
	}
	runID := dataMap(t, obj)["run_id"].(string)
	env.completeDiscoveryRun(t, runID, results)
	return getCandidateData(t, c, candID)
}

func confirmCall(t *testing.T, c *apiClient, candID, idemKey string, body map[string]any) (int, map[string]any) {
	t.Helper()
	status, obj, _ := c.do(t, http.MethodPost, "/api/v1/candidates/"+candID+"/confirm", body, map[string]string{"Idempotency-Key": idemKey})
	return status, obj
}

func errorFields(t *testing.T, obj map[string]any) map[string]any {
	t.Helper()
	e, ok := obj["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error object: %#v", obj)
	}
	f, _ := e["fields"].(map[string]any)
	return f
}

func singleCandidateForRun(t *testing.T, env *discoveryEnv, c *apiClient, runID string) map[string]any {
	t.Helper()
	cands := env.listCandidates(t, c, "run_id="+runID)
	if len(cands) != 1 {
		t.Fatalf("expected 1 candidate for run %s, got %d: %#v", runID, len(cands), cands)
	}
	return cands[0]
}

func countRows(t *testing.T, env *discoveryEnv, query string, args ...any) int {
	t.Helper()
	var n int
	if err := env.db.QueryRowContext(context.Background(), store.Rebind(env.driver, query), args...).Scan(&n); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return n
}

// TestBE06 covers S06/F2: recheck snapshots and 5 minute expiry, standalone
// explicit declaration, bidirectional replication, native cluster slot and
// health validation, proxy optional confirmation, cross-IDC/slot/role-change
// rejection, idempotent and concurrent confirmation, and binding-only detach.
func TestBE06(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runBE06ForTarget(t, target)
		})
	}
}

func runBE06ForTarget(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnv(t, target)
	admin := env.admin

	// --- Standalone: review required, 5 minute expiry, explicit members.
	hSA := env.createApprovedHost(t, admin, env.idcA, "standalone-host")
	saObs := standaloneObs("10.0.2.1", 6379, "redis", "7.2.4", "master", "/data/sa")
	saResults := map[string]hostScanResult{hSA: {observations: []map[string]any{saObs}}}
	runSA := env.mustSubmitDiscovery(t, []string{hSA}, "be06-sa-discover")
	env.completeDiscoveryRun(t, runSA, saResults)
	saCand := singleCandidateForRun(t, env, admin, runSA)
	saID := saCand["id"].(string)
	if saCand["topology"] != "standalone" || saCand["version"].(float64) != 1 {
		t.Fatalf("standalone candidate = %#v", saCand)
	}
	// Confirm before recheck is rejected.
	status, obj := confirmCall(t, admin, saID, "be06-sa-pre", map[string]any{
		"version": 1, "name": "cache-a", "topology": "standalone", "expected_members": []string{hSA + ":6379"},
	})
	if status != http.StatusConflict || errorCode(t, obj) != "REVIEW_REQUIRED" {
		t.Fatalf("confirm without review = %d %#v", status, obj)
	}
	// Recheck #1 completes and issues a 5 minute snapshot.
	reviewed := recheckCandidateFlow(t, env, admin, saID, "be06-sa-recheck-1", saResults)
	if reviewed["version"].(float64) != 2 || reviewed["review_status"] != "passed" || reviewed["expires_at"] == nil {
		t.Fatalf("reviewed standalone candidate = %#v", reviewed)
	}
	// Advance beyond 5 minutes: old review must be rejected as STALE_REVIEW.
	env.advance(6 * time.Minute)
	status, obj = confirmCall(t, admin, saID, "be06-sa-stale", map[string]any{
		"version": 2, "name": "cache-a", "topology": "standalone", "expected_members": []string{hSA + ":6379"},
	})
	if status != http.StatusConflict || errorCode(t, obj) != "STALE_REVIEW" {
		t.Fatalf("expired review confirm = %d %#v", status, obj)
	}
	// Recheck #2 refreshes the snapshot (version 3).
	reviewed = recheckCandidateFlow(t, env, admin, saID, "be06-sa-recheck-2", saResults)
	if reviewed["version"].(float64) != 3 || reviewed["review_status"] != "passed" {
		t.Fatalf("second reviewed candidate = %#v", reviewed)
	}
	// Missing explicit declaration / wrong topology / wrong members fail.
	status, obj = confirmCall(t, admin, saID, "be06-sa-badmembers", map[string]any{
		"version": 3, "name": "cache-a", "topology": "standalone", "expected_members": []string{hSA + ":6380"},
	})
	if status != http.StatusConflict || errorCode(t, obj) != "MEMBER_MISMATCH" {
		t.Fatalf("wrong expected members = %d %#v", status, obj)
	}
	status, obj = confirmCall(t, admin, saID, "be06-sa-badtopo", map[string]any{
		"version": 3, "name": "cache-a", "topology": "cluster", "expected_members": []string{hSA + ":6379"},
	})
	if status != http.StatusConflict || errorCode(t, obj) != "TOPOLOGY_MISMATCH" {
		t.Fatalf("wrong topology = %d %#v", status, obj)
	}
	// Valid confirm.
	saBody := map[string]any{"version": 3, "name": "cache-a", "topology": "standalone", "expected_members": []string{hSA + ":6379"}}
	status, obj = confirmCall(t, admin, saID, "be06-sa-confirm", saBody)
	if status != http.StatusCreated {
		t.Fatalf("standalone confirm = %d %#v", status, obj)
	}
	saClusterID := dataMap(t, obj)["cluster_id"].(string)
	var rowsClusters, rowsInstances, rowsBindings, rowsPorts, rowsAudit int
	_, _, _ = admin.do(t, http.MethodGet, "/api/v1/clusters/"+saClusterID, nil, nil)
	rowsClusters = countRows(t, env, `SELECT COUNT(*) FROM cluster WHERE id = ?`, saClusterID)
	rowsInstances = countRows(t, env, `SELECT COUNT(*) FROM instance WHERE cluster_id = ?`, saClusterID)
	rowsBindings = countRows(t, env, `SELECT COUNT(*) FROM endpoint_binding WHERE owner_id IN (SELECT id FROM instance WHERE cluster_id = ?)`, saClusterID)
	rowsPorts = countRows(t, env, `SELECT COUNT(*) FROM port_claim WHERE owner_kind = 'instance' AND owner_id IN (SELECT id FROM instance WHERE cluster_id = ?)`, saClusterID)
	rowsAudit = countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'candidate.confirm' AND target_id = ?`, saClusterID)
	if rowsClusters != 1 || rowsInstances != 1 || rowsBindings != 1 || rowsPorts != 1 || rowsAudit != 1 {
		t.Fatalf("standalone confirm rows: cluster=%d instance=%d binding=%d port=%d audit=%d", rowsClusters, rowsInstances, rowsBindings, rowsPorts, rowsAudit)
	}
	// Same key + same body replays the same cluster_id without new rows/audit.
	status, obj = confirmCall(t, admin, saID, "be06-sa-confirm", saBody)
	if status != http.StatusOK || dataMap(t, obj)["cluster_id"] != saClusterID {
		t.Fatalf("confirm replay = %d %#v", status, obj)
	}
	// Same key + different body conflicts.
	diffBody := map[string]any{"version": 3, "name": "cache-b", "topology": "standalone", "expected_members": []string{hSA + ":6379"}}
	status, obj = confirmCall(t, admin, saID, "be06-sa-confirm", diffBody)
	if status != http.StatusConflict || errorCode(t, obj) != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("confirm same key diff body = %d %#v", status, obj)
	}
	// New key repeating confirmation returns the existing cluster, no new
	// instances or success audit.
	status, obj = confirmCall(t, admin, saID, "be06-sa-confirm-2", saBody)
	if status != http.StatusOK || dataMap(t, obj)["cluster_id"] != saClusterID {
		t.Fatalf("repeat confirm new key = %d %#v", status, obj)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM instance WHERE cluster_id = ?`, saClusterID); n != 1 {
		t.Fatalf("repeat confirm created duplicate instances: %d", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'candidate.confirm' AND target_id = ?`, saClusterID); n != 1 {
		t.Fatalf("repeat confirm created extra audit: %d", n)
	}

	// --- Replication: bidirectional evidence accepted, missing direction rejected.
	hR1 := env.createApprovedHost(t, admin, env.idcA, "rep-master")
	hR2 := env.createApprovedHost(t, admin, env.idcA, "rep-replica")
	repObs1 := obsAt("10.0.2.11", 6379, "valkey", "8.0.1", "master", "/data/r1", map[string]any{"replica_addrs": []string{"10.0.2.12:6379"}})
	repObs2 := obsAt("10.0.2.12", 6379, "valkey", "8.0.1", "replica", "/data/r2", map[string]any{"master_addr": "10.0.2.11:6379"})
	repResults := map[string]hostScanResult{
		hR1: {observations: []map[string]any{repObs1}},
		hR2: {observations: []map[string]any{repObs2}},
	}
	runRep := env.mustSubmitDiscovery(t, []string{hR1, hR2}, "be06-rep-discover")
	env.completeDiscoveryRun(t, runRep, repResults)
	repCand := singleCandidateForRun(t, env, admin, runRep)
	repID := repCand["id"].(string)
	if repCand["topology"] != "replication" || candidateHasBlocking(repCand, "REPLICATION_INCONSISTENT") {
		t.Fatalf("replication candidate = %#v", repCand)
	}
	reviewed = recheckCandidateFlow(t, env, admin, repID, "be06-rep-recheck", repResults)
	if reviewed["version"].(float64) != 2 || reviewed["review_status"] != "passed" {
		t.Fatalf("replication reviewed = %#v", reviewed)
	}
	status, obj = confirmCall(t, admin, repID, "be06-rep-confirm", map[string]any{
		"version": 2, "name": "rep-a", "topology": "replication", "expected_members": expectedMembersFor(reviewed),
	})
	if status != http.StatusCreated {
		t.Fatalf("replication confirm = %d %#v", status, obj)
	}
	repClusterID := dataMap(t, obj)["cluster_id"].(string)
	status, detailObj, raw := admin.do(t, http.MethodGet, "/api/v1/clusters/"+repClusterID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("replication cluster detail = %d %s", status, raw)
	}
	repDetail := dataMap(t, detailObj)
	if repDetail["topology"] != "replication" || len(repDetail["shards"].([]any)) != 1 {
		t.Fatalf("replication detail = %s", raw)
	}
	shard := repDetail["shards"].([]any)[0].(map[string]any)
	if shard["master"] == nil || len(shard["replicas"].([]any)) != 1 {
		t.Fatalf("replication shard = %#v", shard)
	}

	// One-way replication evidence blocks confirm.
	hBadM := env.createApprovedHost(t, admin, env.idcA, "bad-master")
	hBadR := env.createApprovedHost(t, admin, env.idcA, "bad-replica")
	badM := obsAt("10.0.2.21", 6379, "valkey", "8.0.1", "master", "/data/bm", nil)
	badR := obsAt("10.0.2.22", 6379, "valkey", "8.0.1", "replica", "/data/br", map[string]any{"master_addr": "10.0.2.21:6379"})
	badResults := map[string]hostScanResult{hBadM: {observations: []map[string]any{badM}}, hBadR: {observations: []map[string]any{badR}}}
	runBadRep := env.mustSubmitDiscovery(t, []string{hBadM, hBadR}, "be06-bad-rep-discover")
	env.completeDiscoveryRun(t, runBadRep, badResults)
	badRepCand := singleCandidateForRun(t, env, admin, runBadRep)
	if !candidateHasBlocking(badRepCand, "REPLICATION_INCONSISTENT") {
		t.Fatalf("one-way replication not blocked: %#v", badRepCand)
	}
	badRepID := badRepCand["id"].(string)
	reviewedBad := recheckCandidateFlow(t, env, admin, badRepID, "be06-bad-rep-recheck", badResults)
	status, obj = confirmCall(t, admin, badRepID, "be06-bad-rep-confirm", map[string]any{
		"version": reviewedBad["version"], "name": "bad-rep", "topology": "replication", "expected_members": expectedMembersFor(reviewedBad),
	})
	if status != http.StatusConflict || errorCode(t, obj) != "VALIDATION_FAILED" {
		t.Fatalf("one-way replication confirm = %d %#v", status, obj)
	}

	// --- Native cluster + matched proxy + unknown proxy.
	hC := make([]string, 6)
	for i := range hC {
		hC[i] = env.createApprovedHost(t, admin, env.idcA, fmt.Sprintf("cluster-host-%d", i+1))
	}
	hProxy := env.createApprovedHost(t, admin, env.idcA, "proxy-host")
	hProxyBad := env.createApprovedHost(t, admin, env.idcA, "proxy-unknown-host")
	cAddrs := []string{"10.0.3.1", "10.0.3.2", "10.0.3.3", "10.0.3.4", "10.0.3.5", "10.0.3.6"}
	cNodes := []map[string]any{
		clusterNode("node-a", cAddrs[0]+":6379", "master", "", [][2]int{{0, 5460}}),
		clusterNode("node-b", cAddrs[1]+":6379", "master", "", [][2]int{{5461, 10922}}),
		clusterNode("node-c", cAddrs[2]+":6379", "master", "", [][2]int{{10923, 16383}}),
		clusterNode("node-ra", cAddrs[3]+":6379", "replica", "node-a", nil),
		clusterNode("node-rb", cAddrs[4]+":6379", "replica", "node-b", nil),
		clusterNode("node-rc", cAddrs[5]+":6379", "replica", "node-c", nil),
	}
	clusterResults := map[string]hostScanResult{}
	masters := []struct {
		idx   int
		id    string
		slots [][2]int
	}{{0, "node-a", [][2]int{{0, 5460}}}, {1, "node-b", [][2]int{{5461, 10922}}}, {2, "node-c", [][2]int{{10923, 16383}}}}
	for _, m := range masters {
		obs := clusterObs(cAddrs[m.idx], 6379, "redis", "7.2.4", m.id, m.slots, cNodes, "master", "")
		clusterResults[hC[m.idx]] = hostScanResult{observations: []map[string]any{obs}}
	}
	replicaDefs := []struct {
		idx    int
		id     string
		master string
	}{{3, "node-ra", "node-a"}, {4, "node-rb", "node-b"}, {5, "node-rc", "node-c"}}
	for _, r := range replicaDefs {
		obs := clusterObs(cAddrs[r.idx], 6379, "redis", "7.2.4", r.id, nil, cNodes, "replica", "")
		clusterResults[hC[r.idx]] = hostScanResult{observations: []map[string]any{obs}}
	}
	proxyObs := obsAt("10.0.3.10", 8080, "valkey-proxy", "1.0.0", "proxy", "/data/proxy", map[string]any{
		"proxy_backends": []string{cAddrs[0] + ":6379", cAddrs[1] + ":6379"},
	})
	badProxyObs := obsAt("10.0.3.11", 8080, "valkey-proxy", "1.0.0", "proxy", "/data/proxy2", map[string]any{
		"proxy_backends": []string{"10.9.9.9:6379"},
	})
	clusterResults[hProxy] = hostScanResult{observations: []map[string]any{proxyObs}}
	clusterResults[hProxyBad] = hostScanResult{observations: []map[string]any{badProxyObs}}
	allClusterHosts := append(append([]string(nil), hC...), hProxy, hProxyBad)
	runCluster := env.mustSubmitDiscovery(t, allClusterHosts, "be06-cluster-discover")
	env.completeDiscoveryRun(t, runCluster, clusterResults)
	clusterCands := env.listCandidates(t, admin, "run_id="+runCluster)
	if len(clusterCands) != 2 {
		t.Fatalf("cluster run candidates = %d, want 2 (backend + unassociated proxy): %#v", len(clusterCands), clusterCands)
	}
	var cc, proxyCand map[string]any
	for _, c := range clusterCands {
		switch c["topology"] {
		case "cluster":
			cc = c
		case "proxy":
			proxyCand = c
		}
	}
	if cc == nil || proxyCand == nil {
		t.Fatalf("missing cluster/proxy candidates: %#v", clusterCands)
	}
	if candidateHasBlocking(cc, "SLOT_GAP") || candidateHasBlocking(cc, "SLOT_OVERLAP") || candidateHasBlocking(cc, "PROXY_UNASSOCIATED") {
		t.Fatalf("valid cluster candidate has blocking conflicts: %#v", cc)
	}
	if len(cc["proxies"].([]any)) != 1 || !candidateHasBlocking(proxyCand, "PROXY_UNASSOCIATED") {
		t.Fatalf("proxy association wrong: cluster=%#v proxy=%#v", cc["proxies"], proxyCand)
	}
	clusterCandID := cc["id"].(string)
	// Recheck only backend member hosts; attached proxy is preserved.
	backendResults := map[string]hostScanResult{}
	for _, h := range hC {
		backendResults[h] = clusterResults[h]
	}
	reviewedCluster := recheckCandidateFlow(t, env, admin, clusterCandID, "be06-cluster-recheck", backendResults)
	if reviewedCluster["version"].(float64) != 2 || reviewedCluster["review_status"] != "passed" {
		t.Fatalf("cluster reviewed = %#v", reviewedCluster)
	}
	if len(reviewedCluster["proxies"].([]any)) != 1 {
		t.Fatalf("recheck dropped attached proxy: %#v", reviewedCluster["proxies"])
	}
	status, obj = confirmCall(t, admin, clusterCandID, "be06-cluster-confirm", map[string]any{
		"version": 2, "name": "cluster-a", "topology": "cluster", "expected_members": expectedMembersFor(reviewedCluster),
	})
	if status != http.StatusCreated {
		t.Fatalf("cluster confirm = %d %#v", status, obj)
	}
	clusterID := dataMap(t, obj)["cluster_id"].(string)
	status, detailObj, raw = admin.do(t, http.MethodGet, "/api/v1/clusters/"+clusterID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("cluster detail = %d %s", status, raw)
	}
	detail := dataMap(t, detailObj)
	if detail["topology"] != "cluster" || len(detail["shards"].([]any)) != 3 || len(detail["instances"].([]any)) != 6 {
		t.Fatalf("cluster detail = %s", raw)
	}
	proxyGroups := detail["proxies"].([]any)
	if len(proxyGroups) != 1 || proxyGroups[0].(map[string]any)["status"] != "active" {
		t.Fatalf("cluster detail proxies = %#v", proxyGroups)
	}
	group := proxyGroups[0].(map[string]any)
	if len(group["instances"].([]any)) != 1 {
		t.Fatalf("proxy group instances = %#v", group)
	}
	groupID := group["id"].(string)
	if n := countRows(t, env, `SELECT COUNT(*) FROM port_claim WHERE host_id = ? AND port = ?`, hProxy, 8080); n != 1 {
		t.Fatalf("proxy port claim missing: %d", n)
	}
	// Neither detach path can release bindings while a backend instance is isolated.
	instanceID := detail["instances"].([]any)[0].(map[string]any)["id"].(string)
	isolatedVersion, err := store.IsolateInstance(context.Background(), env.db, env.driver, instanceID, "test_isolation", "{}", env.nowTime())
	if err != nil {
		t.Fatalf("isolate backend: %v", err)
	}
	detachState := func() [5]int {
		return [5]int{
			countRows(t, env, `SELECT COUNT(*) FROM port_claim`),
			countRows(t, env, `SELECT COUNT(*) FROM endpoint_binding WHERE status = 'active'`),
			countRows(t, env, `SELECT COUNT(*) FROM job`),
			countRows(t, env, `SELECT COUNT(*) FROM workflow_run`),
			countRows(t, env, `SELECT COUNT(*) FROM request_dedup WHERE operation IN ('cluster.detach','proxy_group.detach')`),
		}
	}
	before := detachState()
	for _, path := range []string{"/api/v1/clusters/" + clusterID + "/detach", "/api/v1/proxy-groups/" + groupID + "/detach"} {
		status, obj, raw := admin.do(t, http.MethodPost, path, nil, map[string]string{"Idempotency-Key": "be06-detach-isolated"})
		if status != http.StatusConflict || errorCode(t, obj) != "INSTANCE_ISOLATED" {
			t.Fatalf("detach isolated %s = %d %s", path, status, raw)
		}
	}
	if after := detachState(); after != before {
		t.Fatalf("rejected detach changed metadata: before %v, after %v", before, after)
	}
	if status, obj := reconcileCall(t, admin, instanceID, "be06-resolve-before-detach", map[string]any{"decision": "same_instance", "version": isolatedVersion}); status != http.StatusOK {
		t.Fatalf("resolve before detach = %d %#v", status, obj)
	}
	// Independent proxy group detach releases only proxy binding.
	jobsBeforeDetach := countRows(t, env, `SELECT COUNT(*) FROM job`)
	status, obj, raw = admin.do(t, http.MethodPost, "/api/v1/proxy-groups/"+groupID+"/detach", map[string]any{"reason": "proxy maintenance"}, map[string]string{"Idempotency-Key": "be06-detach-proxy"})
	if status != http.StatusOK {
		t.Fatalf("detach proxy group = %d %s", status, raw)
	}
	if countRows(t, env, `SELECT COUNT(*) FROM job`) != jobsBeforeDetach {
		t.Fatalf("detach proxy group created minion jobs")
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM port_claim WHERE host_id = ? AND port = ?`, hProxy, 8080); n != 0 {
		t.Fatalf("proxy port claim not released: %d", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM port_claim WHERE owner_kind = 'instance' AND owner_id IN (SELECT id FROM instance WHERE cluster_id = ?)`, clusterID); n != 6 {
		t.Fatalf("backend port claims changed on proxy detach: %d", n)
	}
	status, detailObj, raw = admin.do(t, http.MethodGet, "/api/v1/clusters/"+clusterID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("cluster detail after proxy detach = %d %s", status, raw)
	}
	detail = dataMap(t, detailObj)
	if detail["status"] != "active" || len(detail["instances"].([]any)) != 6 {
		t.Fatalf("backend cluster altered by proxy detach: %s", raw)
	}
	pg := detail["proxies"].([]any)[0].(map[string]any)
	if pg["status"] != "detached" || len(pg["instances"].([]any)) != 0 {
		t.Fatalf("proxy group after detach = %#v", pg)
	}

	// --- Cross-IDC replication cannot be confirmed.
	hX1 := env.createApprovedHost(t, admin, env.idcA, "x-idc-master")
	hX2 := env.createApprovedHost(t, admin, env.idcB, "x-idc-replica")
	xResults := map[string]hostScanResult{
		hX1: {
			observations: []map[string]any{
				obsAt("10.0.4.1", 6379, "redis", "7.2.4", "master", "/data/x1", map[string]any{"replica_addrs": []string{"10.0.4.2:6379"}}),
			},
		},
		hX2: {
			observations: []map[string]any{
				obsAt("10.0.4.2", 6379, "redis", "7.2.4", "replica", "/data/x2", map[string]any{"master_addr": "10.0.4.1:6379"}),
			},
		},
	}
	runX := env.mustSubmitDiscovery(t, []string{hX1, hX2}, "be06-xidc-discover")
	env.completeDiscoveryRun(t, runX, xResults)
	xCand := singleCandidateForRun(t, env, admin, runX)
	if !candidateHasBlocking(xCand, "CROSS_IDC") {
		t.Fatalf("cross-IDC candidate not blocked: %#v", xCand)
	}
	xReviewed := recheckCandidateFlow(t, env, admin, xCand["id"].(string), "be06-xidc-recheck", xResults)
	clustersBefore := countRows(t, env, `SELECT COUNT(*) FROM cluster`)
	status, obj = confirmCall(t, admin, xCand["id"].(string), "be06-xidc-confirm", map[string]any{
		"version": xReviewed["version"], "name": "cross-idc", "topology": "replication", "expected_members": expectedMembersFor(xReviewed),
	})
	if status != http.StatusConflict || errorCode(t, obj) != "VALIDATION_FAILED" {
		t.Fatalf("cross-IDC confirm = %d %#v", status, obj)
	}
	if countRows(t, env, `SELECT COUNT(*) FROM cluster`) != clustersBefore {
		t.Fatalf("cross-IDC confirm created cluster rows")
	}

	// --- Slot gap cluster cannot be confirmed.
	hG := make([]string, 3)
	for i := range hG {
		hG[i] = env.createApprovedHost(t, admin, env.idcA, fmt.Sprintf("gap-host-%d", i+1))
	}
	gAddrs := []string{"10.0.6.1", "10.0.6.2", "10.0.6.3"}
	gNodes := []map[string]any{
		clusterNode("gn-a", gAddrs[0]+":6379", "master", "", [][2]int{{0, 5460}}),
		clusterNode("gn-b", gAddrs[1]+":6379", "master", "", [][2]int{{5461, 10922}}),
		clusterNode("gn-c", gAddrs[2]+":6379", "master", "", [][2]int{{10924, 16383}}),
	}
	gResults := map[string]hostScanResult{
		hG[0]: {observations: []map[string]any{clusterObs(gAddrs[0], 6379, "redis", "7.2.4", "gn-a", [][2]int{{0, 5460}}, gNodes, "master", "")}},
		hG[1]: {observations: []map[string]any{clusterObs(gAddrs[1], 6379, "redis", "7.2.4", "gn-b", [][2]int{{5461, 10922}}, gNodes, "master", "")}},
		hG[2]: {observations: []map[string]any{clusterObs(gAddrs[2], 6379, "redis", "7.2.4", "gn-c", [][2]int{{10924, 16383}}, gNodes, "master", "")}},
	}
	runG := env.mustSubmitDiscovery(t, hG, "be06-gap-discover")
	env.completeDiscoveryRun(t, runG, gResults)
	gCand := singleCandidateForRun(t, env, admin, runG)
	if !candidateHasBlocking(gCand, "SLOT_GAP") {
		t.Fatalf("slot gap candidate not blocked: %#v", gCand)
	}
	gReviewed := recheckCandidateFlow(t, env, admin, gCand["id"].(string), "be06-gap-recheck", gResults)
	status, obj = confirmCall(t, admin, gCand["id"].(string), "be06-gap-confirm", map[string]any{
		"version": gReviewed["version"], "name": "gap-cluster", "topology": "cluster", "expected_members": expectedMembersFor(gReviewed),
	})
	if status != http.StatusConflict || errorCode(t, obj) != "VALIDATION_FAILED" {
		t.Fatalf("slot gap confirm = %d %#v", status, obj)
	}

	// --- Role change during recheck invalidates the old version and requires rescan.
	hRole := env.createApprovedHost(t, admin, env.idcA, "role-change-host")
	roleBase := map[string]hostScanResult{hRole: {observations: []map[string]any{standaloneObs("10.0.8.1", 6379, "redis", "7.2.4", "master", "/data/role")}}}
	runRole := env.mustSubmitDiscovery(t, []string{hRole}, "be06-role-discover")
	env.completeDiscoveryRun(t, runRole, roleBase)
	roleCand := singleCandidateForRun(t, env, admin, runRole)
	roleID := roleCand["id"].(string)
	roleChanged := map[string]hostScanResult{hRole: {observations: []map[string]any{standaloneObs("10.0.8.1", 6379, "redis", "7.2.4", "standalone", "/data/role")}}}
	changedReviewed := recheckCandidateFlow(t, env, admin, roleID, "be06-role-recheck", roleChanged)
	if changedReviewed["version"].(float64) != 2 || changedReviewed["review_status"] != "changed" {
		t.Fatalf("role-changed candidate = %#v", changedReviewed)
	}
	status, obj = confirmCall(t, admin, roleID, "be06-role-old-version", map[string]any{
		"version": 1, "name": "role-cache", "topology": "standalone", "expected_members": []string{hRole + ":6379"},
	})
	if status != http.StatusConflict || errorCode(t, obj) != "STALE_REVIEW" {
		t.Fatalf("old version after role change = %d %#v", status, obj)
	}
	status, obj = confirmCall(t, admin, roleID, "be06-role-new-version", map[string]any{
		"version": 2, "name": "role-cache", "topology": "standalone", "expected_members": []string{hRole + ":6379"},
	})
	if status != http.StatusConflict || errorCode(t, obj) != "REVIEW_REQUIRED" {
		t.Fatalf("changed snapshot confirm = %d %#v", status, obj)
	}

	// --- Concurrent confirmation yields one cluster, one instance, one success audit.
	hConc := env.createApprovedHost(t, admin, env.idcA, "concurrent-host")
	concResults := map[string]hostScanResult{hConc: {observations: []map[string]any{standaloneObs("10.0.9.1", 6379, "redis", "7.2.4", "master", "/data/conc")}}}
	runConc := env.mustSubmitDiscovery(t, []string{hConc}, "be06-conc-discover")
	env.completeDiscoveryRun(t, runConc, concResults)
	concCand := singleCandidateForRun(t, env, admin, runConc)
	concID := concCand["id"].(string)
	concReviewed := recheckCandidateFlow(t, env, admin, concID, "be06-conc-recheck", concResults)
	concBody := map[string]any{
		"version": concReviewed["version"], "name": "conc-cache", "topology": "standalone", "expected_members": []string{hConc + ":6379"},
	}
	concClients := []*apiClient{newAPIClient(t, env.server.URL), newAPIClient(t, env.server.URL)}
	for _, cli := range concClients {
		cli.login(t, "admin", "admin-pass-1")
	}
	var wg sync.WaitGroup
	type result struct {
		status int
		obj    map[string]any
	}
	resultsCh := make(chan result, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		key := fmt.Sprintf("be06-conc-confirm-%d", i)
		go func(cli *apiClient) {
			defer wg.Done()
			st, ob := confirmCall(t, cli, concID, key, concBody)
			resultsCh <- result{st, ob}
		}(concClients[i])
	}
	wg.Wait()
	close(resultsCh)
	var clusterIDs []string
	for r := range resultsCh {
		if r.status != http.StatusCreated && r.status != http.StatusOK {
			t.Fatalf("concurrent confirm status = %d %#v", r.status, r.obj)
		}
		cid, _ := dataMap(t, r.obj)["cluster_id"].(string)
		clusterIDs = append(clusterIDs, cid)
	}
	if len(clusterIDs) != 2 || clusterIDs[0] == "" || clusterIDs[0] != clusterIDs[1] {
		t.Fatalf("concurrent confirm cluster ids = %v", clusterIDs)
	}
	concClusterID := clusterIDs[0]
	if n := countRows(t, env, `SELECT COUNT(*) FROM cluster WHERE name = ?`, "conc-cache"); n != 1 {
		t.Fatalf("concurrent confirms created %d clusters", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM instance WHERE cluster_id = ?`, concClusterID); n != 1 {
		t.Fatalf("concurrent confirms created %d instances", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'candidate.confirm' AND target_id = ?`, concClusterID); n != 1 {
		t.Fatalf("concurrent confirms created %d success audits", n)
	}

	// --- Detach only changes platform bindings; no jobs are created or rows deleted.
	jobsBefore := countRows(t, env, `SELECT COUNT(*) FROM job`)
	status, obj, raw = admin.do(t, http.MethodPost, "/api/v1/clusters/"+clusterID+"/detach", map[string]any{"reason": "decommission test"}, map[string]string{"Idempotency-Key": "be06-detach-cluster"})
	if status != http.StatusOK {
		t.Fatalf("detach cluster = %d %s", status, raw)
	}
	if countRows(t, env, `SELECT COUNT(*) FROM job`) != jobsBefore {
		t.Fatalf("detach cluster created minion jobs")
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM instance WHERE cluster_id = ? AND management_state = 'retired'`, clusterID); n != 6 {
		t.Fatalf("detach retired instances = %d, want 6", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM endpoint_binding WHERE owner_kind = 'instance' AND owner_id IN (SELECT id FROM instance WHERE cluster_id = ?) AND status = 'released'`, clusterID); n != 6 {
		t.Fatalf("detach released bindings = %d, want 6", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM port_claim WHERE owner_kind = 'instance' AND owner_id IN (SELECT id FROM instance WHERE cluster_id = ?)`, clusterID); n != 0 {
		t.Fatalf("detach left %d active port claims", n)
	}
	if n := countRows(t, env, `SELECT COUNT(*) FROM audit_event WHERE action = 'cluster.detach' AND target_id = ?`, clusterID); n != 1 {
		t.Fatalf("detach audit count = %d", n)
	}
	// Replay detach idempotently.
	status, obj, _ = admin.do(t, http.MethodPost, "/api/v1/clusters/"+clusterID+"/detach", map[string]any{"reason": "decommission test"}, map[string]string{"Idempotency-Key": "be06-detach-cluster"})
	if status != http.StatusOK {
		t.Fatalf("detach replay = %d %#v", status, obj)
	}
}
