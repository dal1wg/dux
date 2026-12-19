package integration

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dux/internal/domain/workflow"
	"dux/internal/master/gateway"
	"dux/internal/minion"
	"dux/internal/store"
)

// fakeRESPServer is a minimal read-only Redis RESP endpoint for the isolated
// end-to-end discovery test. It answers the whitelisted read-only commands the
// minion TCPProber issues (INFO, ROLE).
func fakeRESPServer(t *testing.T) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen fake resp: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go serveFakeRESP(conn)
		}
	}()
	return ln.Addr().String()
}

func serveFakeRESP(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	for {
		args, err := readRESPCommand(r)
		if err != nil {
			return
		}
		if len(args) == 0 {
			continue
		}
		switch strings.ToUpper(args[0]) {
		case "INFO":
			info := "# Server\r\nredis_version:7.2.4\r\nserver_name:redis\r\nrun_id:0123456789abcdef0123456789abcdef01234567\r\nrole:master\r\ncluster_enabled:0\r\n"
			_, _ = fmt.Fprintf(conn, "$%d\r\n%s\r\n", len(info), info)
		case "ROLE":
			_, _ = io.WriteString(conn, "*3\r\n$6\r\nmaster\r\n:0\r\n*0\r\n")
		case "PING":
			_, _ = io.WriteString(conn, "+PONG\r\n")
		default:
			_, _ = io.WriteString(conn, "-ERR unknown command\r\n")
		}
	}
}

func readRESPCommand(r *bufio.Reader) ([]string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if len(line) < 2 || line[0] != '*' {
		return nil, fmt.Errorf("bad resp array %q", line)
	}
	n, err := strconv.Atoi(line[1:])
	if err != nil || n < 0 || n > 16 {
		return nil, fmt.Errorf("bad resp count %q", line)
	}
	args := make([]string, 0, n)
	for i := 0; i < n; i++ {
		hdr, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		hdr = strings.TrimRight(hdr, "\r\n")
		if len(hdr) < 2 || hdr[0] != '$' {
			return nil, fmt.Errorf("bad resp bulk %q", hdr)
		}
		size, err := strconv.Atoi(hdr[1:])
		if err != nil || size < 0 || size > 1<<16 {
			return nil, fmt.Errorf("bad resp size %q", hdr)
		}
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		args = append(args, string(buf[:size]))
	}
	return args, nil
}

func waitForCondition(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("condition not met before timeout: %s", what)
}

// TestE2EDiscoveryMinionPath is an isolated end-to-end discovery path:
// HTTP submit -> persisted run/job -> real Worker -> real mTLS Gateway -> real
// Minion client with the registered read-only discover executor built on
// minion.Discover and a local RESP fixture -> committed receipt/ack -> candidate
// query over HTTP. It requires a real MySQL/PostgreSQL target (pending when no
// database is configured).
func TestE2EDiscoveryMinionPath(t *testing.T) {
	runForTargets(t, runE2EDiscoveryMinionPath)
}

func runE2EDiscoveryMinionPath(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnvAt(t, target, time.Now().UTC().Truncate(time.Second))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	db, driver := env.db, env.driver
	admin := env.admin

	// Local RESP fixture plus a proc-style fixture so the real minion
	// discovery executor produces a complete observation with process identity.
	respAddr := fakeRESPServer(t)
	_, portStr, err := net.SplitHostPort(respAddr)
	if err != nil {
		t.Fatalf("split fake resp addr: %v", err)
	}
	port, _ := strconv.Atoi(portStr)
	root := t.TempDir()
	confPath := filepath.Join(root, "redis.conf")
	if err := os.WriteFile(confPath, []byte(fmt.Sprintf("port %d\nbind 127.0.0.1\ndir /data/e2e\n", port)), 0o600); err != nil {
		t.Fatalf("write fixture config: %v", err)
	}
	procDir := filepath.Join(root, "proc", "777")
	if err := os.MkdirAll(procDir, 0o755); err != nil {
		t.Fatalf("mkdir proc fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "cmdline"), []byte("/usr/bin/redis-server\x00"+confPath+"\x00"), 0o600); err != nil {
		t.Fatalf("write proc cmdline: %v", err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "stat"), []byte("777 (redis-server) S 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 424242 0 0\n"), 0o600); err != nil {
		t.Fatalf("write proc stat: %v", err)
	}

	// mTLS gateway using the real App gateway server and a runtime cert.
	ca := newTestCA(t)
	serverCerts := ca.issueServerCert(t)
	serverTLS, err := gateway.ServerTLSConfig(serverCerts.CertFile, serverCerts.KeyFile, serverCerts.CAFile)
	if err != nil {
		t.Fatalf("gateway server TLS: %v", err)
	}
	gwAddr, _ := startGatewayListener(t, env.app.Gateway(), serverTLS)
	hostID := env.createApprovedHost(t, admin, env.idcA, "e2e-minion")
	cert := ca.issueClientCert(t, hostID)
	registerCert(t, admin, hostID, store.CertPurposeRuntime, cert.Fingerprint, env.base.Add(24*time.Hour), http.StatusCreated)

	journal, err := minion.OpenJournal(filepath.Join(t.TempDir(), "e2e-journal.db"))
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	defer func() { _ = journal.Close() }()
	executor := minion.NewExecutor(journal)
	minion.RegisterDiscoveryAction(executor, []string{root})

	client, err := minion.NewClient(minion.Config{
		HostID: hostID, GatewayAddr: gwAddr, TLSConfig: cert.TLSConfig,
		AgentVersion: "e2e-test", Capabilities: []string{"discovery"},
		HeartbeatInterval: 100 * time.Millisecond, MinBackoff: 10 * time.Millisecond, MaxBackoff: 50 * time.Millisecond,
		Logger: quietLogger(), Executor: executor,
	})
	if err != nil {
		t.Fatalf("minion client: %v", err)
	}
	sessCtx, sessCancel := context.WithCancel(ctx)
	defer sessCancel()
	sess, err := client.Open(sessCtx)
	if err != nil {
		t.Fatalf("minion open: %v", err)
	}
	defer func() { _ = sess.Close() }()
	go func() { _ = sess.Serve(sessCtx, executor) }()
	waitForCondition(t, 5*time.Second, "gateway active epoch", func() bool {
		_, ok := env.app.Gateway().ActiveEpoch(hostID)
		return ok
	})

	status, obj, raw := admin.do(t, http.MethodPost, "/api/v1/discoveries", map[string]any{"host_ids": []string{hostID}}, map[string]string{"Idempotency-Key": "e2e-discovery"})
	if status != http.StatusAccepted {
		t.Fatalf("HTTP submit discovery = %d %s", status, raw)
	}
	runID, _ := dataMap(t, obj)["run_id"].(string)
	if runID == "" {
		t.Fatalf("submit response missing run_id: %#v", obj)
	}

	// The real gateway dispatches over mTLS and the real minion executor
	// returns a receipt; the gateway commits the result to the store.
	var job store.Job
	waitForCondition(t, 10*time.Second, "discovery job receipt committed", func() bool {
		jobs, err := store.ListJobsByRun(ctx, db, driver, runID)
		if err != nil || len(jobs) != 1 {
			return false
		}
		job = jobs[0]
		return workflow.JobState(job.State) == workflow.JobSucceeded
	})
	waitForCondition(t, 5*time.Second, "minion journal ack", func() bool {
		rec, err := journal.Get(ctx, job.ID)
		return err == nil && rec.Acked
	})

	// Drive the real worker to finalize the run and materialize the candidate.
	env.advance(2 * time.Second)
	for i := 0; i < 10; i++ {
		if _, err := env.app.Worker().ProcessOnce(ctx); err != nil {
			t.Fatalf("worker pass: %v", err)
		}
		run, err := store.GetRun(ctx, db, driver, runID)
		if err == nil && workflow.RunState(run.State).Terminal() {
			break
		}
		env.advance(300 * time.Millisecond)
	}
	run, err := store.GetRun(ctx, db, driver, runID)
	if err != nil || workflow.RunState(run.State) != workflow.RunSucceeded {
		t.Fatalf("E2E run = %+v err=%v, want succeeded", run, err)
	}

	// Query candidates over HTTP using only persisted results.
	cands := env.listCandidates(t, admin, "run_id="+runID)
	if len(cands) != 1 {
		t.Fatalf("E2E candidates = %d: %#v", len(cands), cands)
	}
	members := candidateMembers(cands[0])
	if len(members) != 1 {
		t.Fatalf("E2E candidate members = %#v", members)
	}
	member := members[0]
	if member["host_id"] != hostID || int(member["port"].(float64)) != port || member["engine"] != "redis" ||
		member["role"] != "master" || member["data_dir"] != "/data/e2e" || member["process_start_time"] != "run:0123456789abcdef0123456789abcdef01234567" {
		t.Fatalf("E2E candidate member = %#v", member)
	}
	if member["endpoint"] != respAddr {
		t.Fatalf("E2E candidate endpoint = %v, want %s", member["endpoint"], respAddr)
	}
}
