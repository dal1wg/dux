package integration

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"dux/internal/domain/access"
	"dux/internal/domain/workflow"
	"dux/internal/master"
	"dux/internal/store"
)

type hostScanResult struct {
	observations []map[string]any
	failCode     string
}

type discoveryEnv struct {
	app      *master.App
	server   *httptest.Server
	db       *sql.DB
	dbConfig store.Config
	driver   store.Driver
	admin    *apiClient
	idcA     string
	idcB     string
	base     time.Time
	mu       sync.Mutex
	now      time.Time
}

func newDiscoveryEnv(t *testing.T, target databaseTarget) *discoveryEnv {
	t.Helper()
	return newDiscoveryEnvAt(t, target, time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC))
}

func newDiscoveryEnvAt(t *testing.T, target databaseTarget, base time.Time) *discoveryEnv {
	t.Helper()
	cfg, db := migratedDB(t, target)
	driver := target.Driver
	_, _ = seedAccount(t, db, driver, "admin", "admin-pass-1", access.RoleAdmin, []store.GrantScope{{Action: "*", IDCID: "*"}})
	env := &discoveryEnv{db: db, dbConfig: cfg, driver: driver, base: base, now: base}
	clock := func() time.Time {
		env.mu.Lock()
		defer env.mu.Unlock()
		return env.now
	}
	app, srv := startTestApp(t, cfg, driver, clock)
	env.app = app
	env.server = srv
	env.admin = newAPIClient(t, srv.URL)
	env.admin.login(t, "admin", "admin-pass-1")
	env.idcA = createIDC(t, env.admin, "idc-a")
	env.idcB = createIDC(t, env.admin, "idc-b")
	return env
}

func (e *discoveryEnv) nowTime() time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.now
}

func (e *discoveryEnv) setNow(t time.Time) {
	e.mu.Lock()
	e.now = t
	e.mu.Unlock()
}

func (e *discoveryEnv) advance(d time.Duration) {
	e.mu.Lock()
	e.now = e.now.Add(d)
	e.mu.Unlock()
}

func (e *discoveryEnv) createApprovedHost(t *testing.T, c *apiClient, idcID, name string) string {
	t.Helper()
	hostID := createHost(t, c, idcID, name)
	approveHost(t, c, hostID, http.StatusOK)
	return hostID
}

func (e *discoveryEnv) submitDiscovery(t *testing.T, c *apiClient, hostIDs []string, key string) (int, map[string]any) {
	t.Helper()
	headers := map[string]string{"Idempotency-Key": key}
	status, obj, _ := c.do(t, http.MethodPost, "/api/v1/discoveries", map[string]any{"host_ids": hostIDs}, headers)
	return status, obj
}

func (e *discoveryEnv) mustSubmitDiscovery(t *testing.T, hostIDs []string, key string) string {
	t.Helper()
	status, obj := e.submitDiscovery(t, e.admin, hostIDs, key)
	if status != http.StatusAccepted {
		t.Fatalf("submit discovery = %d %#v", status, obj)
	}
	runID, _ := dataMap(t, obj)["run_id"].(string)
	if runID == "" {
		t.Fatalf("submit discovery missing run_id: %#v", obj)
	}
	return runID
}

// commitDiscoveryReceipts injects per-host results through the real result store.
func (e *discoveryEnv) commitDiscoveryReceipts(t *testing.T, runID string, results map[string]hostScanResult) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	jobs, err := store.ListJobsByRun(ctx, e.db, e.driver, runID)
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	for _, job := range jobs {
		if workflow.JobState(job.State).Terminal() {
			continue
		}
		res, ok := results[job.TargetID]
		if !ok {
			t.Fatalf("missing injected result for host %s", job.TargetID)
		}
		now := e.nowTime()
		sess, err := store.ConnectSession(ctx, e.db, e.driver, job.TargetID, strings.Repeat("a", 64), "gateway-1", now)
		if err != nil {
			t.Fatalf("connect session %s: %v", job.TargetID, err)
		}
		claimed, err := store.ClaimJobs(ctx, e.db, e.driver, "gateway-1", job.TargetID, 5, now, 60*time.Second, sess.Epoch)
		if err != nil {
			t.Fatalf("claim jobs for %s: %v", job.TargetID, err)
		}
		var target *store.Job
		for i := range claimed {
			if claimed[i].ID == job.ID {
				cp := claimed[i]
				target = &cp
			}
		}
		if target == nil {
			t.Fatalf("job %s was not claimed (claimed %d)", job.ID, len(claimed))
		}
		outcome := workflow.JobSucceeded
		errorCode := ""
		var payload []byte
		if res.failCode != "" {
			outcome = workflow.JobFailed
			errorCode = res.failCode
			payload = []byte(fmt.Sprintf(`{"error_code":%q}`, res.failCode))
		} else {
			payload, err = json.Marshal(map[string]any{"observations": res.observations})
			if err != nil {
				t.Fatalf("marshal observations: %v", err)
			}
		}
		ack, err := store.CommitJobResult(ctx, e.db, e.driver, job.TargetID, sess.Epoch, store.JobResult{
			JobID: target.ID, Attempt: uint32(target.Attempt), ParamsDigest: target.ParamsDigest,
			ResultID: uuid.NewString(), Outcome: string(outcome), ErrorCode: errorCode, Payload: payload,
		}, now)
		if err != nil || !ack.Committed {
			t.Fatalf("commit discovery result for %s: %+v err=%v", job.TargetID, ack, err)
		}
	}
}

func (e *discoveryEnv) completeDiscoveryRun(t *testing.T, runID string, results map[string]hostScanResult) {
	t.Helper()
	e.commitDiscoveryReceipts(t, runID, results)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	e.advance(2 * time.Second)
	for i := 0; i < 15; i++ {
		if _, err := e.app.Worker().ProcessOnce(ctx); err != nil {
			t.Fatalf("worker pass: %v", err)
		}
		run, err := store.GetRun(ctx, e.db, e.driver, runID)
		if err == nil && workflow.RunState(run.State).Terminal() {
			break
		}
		e.advance(300 * time.Millisecond)
	}
	run, err := store.GetRun(ctx, e.db, e.driver, runID)
	if err != nil || !workflow.RunState(run.State).Terminal() {
		t.Fatalf("run did not reach terminal state: %+v err=%v", run, err)
	}
}

func (e *discoveryEnv) listCandidates(t *testing.T, c *apiClient, query string) []map[string]any {
	t.Helper()
	path := "/api/v1/candidates"
	if query != "" {
		path += "?" + query
	}
	status, obj, raw := c.do(t, http.MethodGet, path, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, status, raw)
	}
	items, _ := dataMap(t, obj)["items"].([]any)
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func obsAt(addr string, port int, engine, version, role, dataDir string, extra map[string]any) map[string]any {
	endpoint := fmt.Sprintf("%s:%d", addr, port)
	m := map[string]any{
		"endpoint": endpoint, "probe_addr": endpoint, "advertise_addr": addr, "port": port,
		"engine": engine, "version": version, "role": role, "data_dir": dataDir,
		"completeness": "complete", "observed_at": "2026-12-18T10:00:00Z",
		"evidence": map[string]any{"port": map[string]any{"source": "config"}, "version": map[string]any{"source": "probe"}},
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func slotList(ranges ...[2]int) []map[string]any {
	out := make([]map[string]any, 0, len(ranges))
	for _, r := range ranges {
		out = append(out, map[string]any{"start": r[0], "end": r[1]})
	}
	return out
}

func clusterNode(nodeID, addr, role, masterID string, slots [][2]int) map[string]any {
	n := map[string]any{
		"node_id": nodeID, "addr": addr, "role": role, "link_state": "connected",
	}
	if masterID != "" {
		n["master_id"] = masterID
	}
	if len(slots) > 0 {
		n["slots"] = slotList(slots...)
	}
	return n
}

func clusterObs(addr string, port int, engine, version, nodeID string, slots [][2]int, nodes []map[string]any, role string, masterAddr string) map[string]any {
	extra := map[string]any{
		"cluster_enabled": true, "cluster_state": "ok", "node_id": nodeID,
		"slots":         slotList(slots...),
		"cluster_nodes": nodes,
		"cluster_info": map[string]any{
			"cluster_state": "ok", "cluster_slots_assigned": "16384", "cluster_slots_ok": "16384",
			"cluster_slots_pfail": "0", "cluster_slots_fail": "0",
		},
	}
	if masterAddr != "" {
		extra["master_addr"] = masterAddr
	}
	return obsAt(addr, port, engine, version, role, "/data/"+nodeID, extra)
}

func standaloneObs(addr string, port int, engine, version, role, dataDir string) map[string]any {
	return obsAt(addr, port, engine, version, role, dataDir, nil)
}

func standaloneObsAt(addr string, port int, engine, version, role, dataDir, processStart string) map[string]any {
	return obsAt(addr, port, engine, version, role, dataDir, map[string]any{"process_start_time": processStart})
}

func candidateMembers(c map[string]any) []map[string]any {
	raw, _ := c["members"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func candidateConflicts(c map[string]any) []map[string]any {
	raw, _ := c["conflicts"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func candidateHasBlocking(c map[string]any, code string) bool {
	for _, cf := range candidateConflicts(c) {
		if cf["code"] == code && cf["blocking"] == true {
			return true
		}
	}
	return false
}

func expectedMembersFor(c map[string]any) []string {
	members := candidateMembers(c)
	out := make([]string, 0, len(members))
	for _, m := range members {
		hostID, _ := m["host_id"].(string)
		port, _ := m["port"].(float64)
		out = append(out, fmt.Sprintf("%s:%d", hostID, int(port)))
	}
	return out
}

func findCandidateByHost(cands []map[string]any, hostID string) map[string]any {
	for _, c := range cands {
		for _, m := range candidateMembers(c) {
			if m["host_id"] == hostID {
				return c
			}
		}
	}
	return nil
}

// Quiet unused warning for strings import in this helper file.
var _ = strings.TrimSpace
