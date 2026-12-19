package integration

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"dux/internal/domain/access"
	"dux/internal/master/gateway"
	"dux/internal/minion"
	"dux/internal/proto/minion/v1"
	"dux/internal/store"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func startGatewayListener(t *testing.T, srv *gateway.Server, tlsCfg *tls.Config) (string, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen gateway: %v", err)
	}
	gs, err := srv.ServeGRPC(ln, tlsCfg)
	if err != nil {
		t.Fatalf("serve gateway: %v", err)
	}
	stop := func() { gs.Stop() }
	t.Cleanup(stop)
	return ln.Addr().String(), stop
}

func rawHello(t *testing.T, tlsCfg *tls.Config, addr string, hello *minionv1.Hello) *minionv1.MasterFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(tlsCfg)))
	if err != nil {
		t.Fatalf("dial gateway: %v", err)
	}
	defer conn.Close()
	stream, err := minionv1.NewAgentServiceClient(conn).OpenControl(ctx)
	if err != nil {
		t.Fatalf("open control: %v", err)
	}
	if err := stream.Send(&minionv1.AgentFrame{Frame: &minionv1.AgentFrame_Hello{Hello: hello}}); err != nil {
		t.Fatalf("send hello: %v", err)
	}
	frame, err := stream.Recv()
	if err != nil {
		t.Fatalf("recv first frame: %v", err)
	}
	return frame
}

func helloFor(hostID string, major uint32) *minionv1.Hello {
	return &minionv1.Hello{
		HostId:        hostID,
		BootId:        "boot-1",
		AgentVersion:  "1.2.3",
		ProtocolMajor: major,
		ProtocolMinor: 0,
		Capabilities:  []string{"discovery"},
	}
}

func openMinionSession(t *testing.T, addr, hostID string, cert clientCert, version string, caps []string) *minion.Session {
	t.Helper()
	client, err := minion.NewClient(minion.Config{
		HostID:            hostID,
		GatewayAddr:       addr,
		TLSConfig:         cert.TLSConfig,
		AgentVersion:      version,
		Capabilities:      caps,
		HeartbeatInterval: 100 * time.Millisecond,
		MinBackoff:        10 * time.Millisecond,
		MaxBackoff:        50 * time.Millisecond,
		Logger:            quietLogger(),
	})
	if err != nil {
		t.Fatalf("minion client: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	sess, err := client.Open(ctx)
	if err != nil {
		cancel()
		t.Fatalf("minion open: %v", err)
	}
	t.Cleanup(func() {
		_ = sess.Close()
		cancel()
	})
	return sess
}

func recvWithTimeout(t *testing.T, sess *minion.Session) *minionv1.MasterFrame {
	t.Helper()
	type result struct {
		frame *minionv1.MasterFrame
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		f, err := sess.Recv()
		ch <- result{f, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("recv frame: %v", r.err)
		}
		return r.frame
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for server frame")
		return nil
	}
}

func createIDC(t *testing.T, c *apiClient, name string) string {
	t.Helper()
	status, obj, raw := c.do(t, http.MethodPost, "/api/v1/idcs", map[string]any{"name": name}, nil)
	if status != http.StatusCreated {
		t.Fatalf("create idc %s = %d %s", name, status, raw)
	}
	return dataMap(t, obj)["id"].(string)
}

func createHost(t *testing.T, c *apiClient, idcID, name string) string {
	t.Helper()
	status, obj, raw := c.do(t, http.MethodPost, "/api/v1/hosts", map[string]any{"idc_id": idcID, "name": name}, map[string]string{"Idempotency-Key": "host-" + idcID + "-" + name})
	if status != http.StatusCreated {
		t.Fatalf("create host %s = %d %s", name, status, raw)
	}
	return dataMap(t, obj)["id"].(string)
}

func registerCert(t *testing.T, c *apiClient, hostID, purpose, fp string, notAfter time.Time, wantStatus int) map[string]any {
	t.Helper()
	status, obj, raw := c.do(t, http.MethodPost, "/api/v1/hosts/"+hostID+"/certificates", map[string]any{
		"purpose":     purpose,
		"fingerprint": fp,
		"not_after":   notAfter.UTC().Format(time.RFC3339),
	}, nil)
	if status != wantStatus {
		t.Fatalf("register cert (%s, want %d) = %d %s", purpose, wantStatus, status, raw)
	}
	if wantStatus >= 400 {
		return obj
	}
	return dataMap(t, obj)
}

func approveHost(t *testing.T, c *apiClient, hostID string, wantStatus int) map[string]any {
	t.Helper()
	status, obj, raw := c.do(t, http.MethodPost, "/api/v1/hosts/"+hostID+"/approve", nil, nil)
	if status != wantStatus {
		t.Fatalf("approve host (want %d) = %d %s", wantStatus, status, raw)
	}
	if wantStatus >= 400 {
		return obj
	}
	return dataMap(t, obj)
}

func getHost(t *testing.T, c *apiClient, hostID string, wantStatus int) map[string]any {
	t.Helper()
	status, obj, raw := c.do(t, http.MethodGet, "/api/v1/hosts/"+hostID, nil, nil)
	if status != wantStatus {
		t.Fatalf("get host (want %d) = %d %s", wantStatus, status, raw)
	}
	if wantStatus >= 400 {
		return obj
	}
	return dataMap(t, obj)
}

// TestBE03 covers S03/F3: registration/protocol/certificate/identity rejects,
// heartbeats and 90s stale marking, session epochs across gateways, disable
// termination, rotation takeover and host scope isolation.
func TestBE03(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runBE03ForTarget(t, target)
		})
	}
}

func runBE03ForTarget(t *testing.T, target databaseTarget) {
	cfg, db := migratedDB(t, target)
	driver := target.Driver

	_, _ = seedAccount(t, db, driver, "admin", "admin-pass-1", access.RoleAdmin, []store.GrantScope{{Action: "*", IDCID: "*"}})
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	var (
		nowMu sync.Mutex
		now   = base
	)
	clock := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	setNow := func(t time.Time) {
		nowMu.Lock()
		now = t
		nowMu.Unlock()
	}

	app, srv := startTestApp(t, cfg, driver, clock)
	ca := newTestCA(t)
	serverCerts := ca.issueServerCert(t)
	serverTLS, err := gateway.ServerTLSConfig(serverCerts.CertFile, serverCerts.KeyFile, serverCerts.CAFile)
	if err != nil {
		t.Fatalf("gateway server TLS: %v", err)
	}
	gwAddr, _ := startGatewayListener(t, app.Gateway(), serverTLS)

	admin := newAPIClient(t, srv.URL)
	admin.login(t, "admin", "admin-pass-1")
	idcA := createIDC(t, admin, "idc-a")
	idcB := createIDC(t, admin, "idc-b")
	_, _ = seedAccount(t, db, driver, "dba-a", "dba-a-pass-1", access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: idcA}})
	_, _ = seedAccount(t, db, driver, "readonly-a", "ro-a-pass-1", access.RoleReadOnly, []store.GrantScope{{Action: "*", IDCID: idcA}})
	dbaA := newAPIClient(t, srv.URL)
	dbaA.login(t, "dba-a", "dba-a-pass-1")
	roA := newAPIClient(t, srv.URL)
	roA.login(t, "readonly-a", "ro-a-pass-1")

	hostA := createHost(t, admin, idcA, "host-a")
	hostB := createHost(t, admin, idcB, "host-b")

	// --- AC1: pending host, certificate purpose, identity, protocol checks.
	regCertA := ca.issueClientCert(t, hostA)
	runtimeCertA := ca.issueClientCert(t, hostA)
	regData := registerCert(t, admin, hostA, store.CertPurposeRegister, regCertA.Fingerprint, base.Add(24*time.Hour), http.StatusCreated)
	if regData["purpose"] != store.CertPurposeRegister || regData["fingerprint"] != regCertA.Fingerprint {
		t.Fatalf("register cert data = %#v", regData)
	}
	// Runtime cert before approval is refused.
	registerCert(t, admin, hostA, store.CertPurposeRuntime, runtimeCertA.Fingerprint, base.Add(24*time.Hour), http.StatusConflict)
	// Invalid certificate requests.
	status, badCertObj, _ := admin.do(t, http.MethodPost, "/api/v1/hosts/"+hostA+"/certificates", map[string]any{
		"purpose": "runtime", "fingerprint": "not-hex", "not_after": base.Add(time.Hour).Format(time.RFC3339),
	}, nil)
	if status != http.StatusUnprocessableEntity || errorCode(t, badCertObj) != "INVALID_ARGUMENT" {
		t.Fatalf("bad fingerprint = %d %#v", status, badCertObj)
	}
	status, pastCertObj, _ := admin.do(t, http.MethodPost, "/api/v1/hosts/"+hostA+"/certificates", map[string]any{
		"purpose": "register", "fingerprint": strings.Repeat("a", 64), "not_after": base.Add(-time.Minute).Format(time.RFC3339),
	}, nil)
	if status != http.StatusUnprocessableEntity || errorCode(t, pastCertObj) != "INVALID_ARGUMENT" {
		t.Fatalf("past expiry = %d %#v", status, pastCertObj)
	}
	// Unregistered certificate fingerprint is rejected.
	unregCertA := ca.issueClientCert(t, hostA)
	frame := rawHello(t, unregCertA.TLSConfig, gwAddr, helloFor(hostA, 1))
	if rej := frame.GetReject(); rej == nil || rej.Code != gateway.RejectCertUnregistered {
		t.Fatalf("unregistered cert frame = %#v", frame)
	}
	// Certificate SAN bound to a different host id cannot claim another host.
	certForB := ca.issueClientCert(t, hostB)
	frame = rawHello(t, certForB.TLSConfig, gwAddr, helloFor(hostA, 1))
	if rej := frame.GetReject(); rej == nil || rej.Code != gateway.RejectIdentityMismatch {
		t.Fatalf("identity mismatch frame = %#v", frame)
	}
	// Protocol major mismatch rejected before dispatch.
	frame = rawHello(t, regCertA.TLSConfig, gwAddr, helloFor(hostA, 2))
	if rej := frame.GetReject(); rej == nil || rej.Code != gateway.RejectProtocolIncompat {
		t.Fatalf("protocol mismatch frame = %#v", frame)
	}
	// Pending host using registration cert may only observe status; no session.
	observer := openMinionSession(t, gwAddr, hostA, regCertA, "1.2.3", []string{"discovery"})
	if observer.Approved() || observer.Epoch() != 0 || observer.Welcome.GetHostStatus() != store.HostStatusPendingApproval {
		t.Fatalf("pending observer welcome = %#v", observer.Welcome)
	}
	pendingView := getHost(t, admin, hostA, http.StatusOK)
	if pendingView["status"] != store.HostStatusPendingApproval {
		t.Fatalf("pending host status = %v", pendingView["status"])
	}
	if conn := pendingView["connection"].(map[string]any); conn["status"] != "never_connected" || conn["epoch"].(float64) != 0 {
		t.Fatalf("pending connection = %#v", conn)
	}
	if _, err := store.GetSessionByHostID(context.Background(), db, driver, hostA); err != store.ErrNotFound {
		t.Fatalf("registration cert created a runtime session: %v", err)
	}

	// Approve host and register runtime certificate.
	approved := approveHost(t, admin, hostA, http.StatusOK)
	if approved["status"] != store.HostStatusApproved {
		t.Fatalf("approved host = %#v", approved)
	}
	registerCert(t, admin, hostA, store.CertPurposeRuntime, runtimeCertA.Fingerprint, base.Add(24*time.Hour), http.StatusCreated)
	// Duplicate fingerprint is rejected.
	registerCert(t, admin, hostA, store.CertPurposeRuntime, runtimeCertA.Fingerprint, base.Add(24*time.Hour), http.StatusConflict)

	// --- Scope isolation: DBA/readonly with IDC A cannot see IDC B hosts.
	status, listObj, listRaw := dbaA.do(t, http.MethodGet, "/api/v1/hosts", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("dba list hosts = %d %s", status, listRaw)
	}
	items := dataMap(t, listObj)["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != hostA {
		t.Fatalf("dba host list leaked or missed: %s", listRaw)
	}
	if status, obj, _ := dbaA.do(t, http.MethodGet, "/api/v1/hosts/"+hostB, nil, nil); status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
		t.Fatalf("dba cross-IDC host detail = %d %#v", status, obj)
	}
	if status, _, _ := roA.do(t, http.MethodGet, "/api/v1/hosts/"+hostA, nil, nil); status != http.StatusOK {
		t.Fatalf("readonly own host detail = %d", status)
	}
	if status, _, _ := roA.do(t, http.MethodGet, "/api/v1/hosts/"+hostB, nil, nil); status != http.StatusNotFound {
		t.Fatalf("readonly cross-IDC host detail = %d", status)
	}
	if status, obj, _ := dbaA.do(t, http.MethodPost, "/api/v1/hosts", map[string]any{"idc_id": idcB, "name": "forbidden"}, nil); status != http.StatusForbidden || errorCode(t, obj) != "FORBIDDEN" {
		t.Fatalf("dba create host in other IDC = %d %#v", status, obj)
	}
	if status, _, _ := dbaA.do(t, http.MethodPost, "/api/v1/hosts", map[string]any{"idc_id": idcA, "name": "dba-host"}, nil); status != http.StatusForbidden {
		t.Fatalf("dba host.manage should be forbidden, got %d", status)
	}
	status, adminList, _ := admin.do(t, http.MethodGet, "/api/v1/hosts", nil, nil)
	if status != http.StatusOK || len(dataMap(t, adminList)["items"].([]any)) != 2 {
		t.Fatalf("admin host list = %d %#v", status, adminList)
	}

	// --- AC2: approved runtime session, heartbeat metadata and stale timeout.
	sessA1 := openMinionSession(t, gwAddr, hostA, runtimeCertA, "1.2.3", []string{"metrics", "discovery"})
	if !sessA1.Approved() || sessA1.Epoch() != 1 {
		t.Fatalf("runtime welcome = %#v", sessA1.Welcome)
	}
	// Registration cert still observes only; no new epoch.
	observerApproved := openMinionSession(t, gwAddr, hostA, regCertA, "1.2.3", nil)
	if observerApproved.Approved() || observerApproved.Epoch() != 0 || observerApproved.Welcome.GetHostStatus() != store.HostStatusApproved {
		t.Fatalf("approved observer welcome = %#v", observerApproved.Welcome)
	}

	hbTime := base.Add(10 * time.Second)
	setNow(hbTime)
	if err := sessA1.SendHeartbeat(context.Background()); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	waitFor(t, func() bool {
		sess, err := store.GetSessionByHostID(context.Background(), db, driver, hostA)
		return err == nil && sess.LastSeen.Equal(hbTime)
	})
	view := getHost(t, admin, hostA, http.StatusOK)
	conn := view["connection"].(map[string]any)
	if conn["status"] != store.SessionStatusOnline || conn["online"] != true || conn["epoch"].(float64) != 1 ||
		conn["gateway_id"] != "gateway-1" || conn["last_seen"] == nil {
		t.Fatalf("online connection view = %#v", conn)
	}
	if view["agent_version"] != "1.2.3" || view["protocol_major"].(float64) != 1 || view["has_runtime_certificate"] != true {
		t.Fatalf("host metadata view = %#v", view)
	}
	caps := stringsFrom(view["capabilities"])
	if len(caps) != 2 || caps[0] != "discovery" || caps[1] != "metrics" {
		t.Fatalf("capabilities = %v", caps)
	}

	// 91 seconds without heartbeat marks the session unknown; host stays approved.
	setNow(hbTime.Add(91 * time.Second))
	staleView := getHost(t, admin, hostA, http.StatusOK)
	staleConn := staleView["connection"].(map[string]any)
	if staleConn["status"] != store.SessionStatusUnknown || staleConn["online"] != false {
		t.Fatalf("stale connection view = %#v", staleConn)
	}
	if staleView["status"] != store.HostStatusApproved {
		t.Fatalf("stale host status changed: %v", staleView["status"])
	}
	sessRow, err := store.GetSessionByHostID(context.Background(), db, driver, hostA)
	if err != nil || sessRow.Status != store.SessionStatusUnknown {
		t.Fatalf("persisted stale session = %+v err=%v", sessRow, err)
	}
	// A later heartbeat brings it back online.
	recoverTime := hbTime.Add(110 * time.Second)
	setNow(recoverTime)
	if err := sessA1.SendHeartbeat(context.Background()); err != nil {
		t.Fatalf("recovery heartbeat: %v", err)
	}
	waitFor(t, func() bool {
		sess, err := store.GetSessionByHostID(context.Background(), db, driver, hostA)
		return err == nil && sess.Status == store.SessionStatusOnline && sess.LastSeen.Equal(recoverTime)
	})

	// Reconnect to a second gateway takes over the epoch; old stream cannot renew.
	gw2 := gateway.NewServer(app.Manager(), gateway.Config{
		GatewayID:         "gateway-2",
		HeartbeatInterval: 30 * time.Second,
		OfflineTimeout:    90 * time.Second,
		Clock:             clock,
		Logger:            quietLogger(),
	})
	gw2Addr, _ := startGatewayListener(t, gw2, serverTLS)
	sessA2 := openMinionSession(t, gw2Addr, hostA, runtimeCertA, "1.2.3", []string{"metrics"})
	if !sessA2.Approved() || sessA2.Epoch() != 2 {
		t.Fatalf("gateway-2 welcome = %#v", sessA2.Welcome)
	}
	sessRow, err = store.GetSessionByHostID(context.Background(), db, driver, hostA)
	if err != nil || sessRow.Epoch != 2 || sessRow.GatewayID != "gateway-2" {
		t.Fatalf("session after gateway-2 connect = %+v err=%v", sessRow, err)
	}
	// Old epoch heartbeat is rejected with STALE_SESSION and does not renew.
	if err := sessA1.SendHeartbeat(context.Background()); err != nil {
		t.Fatalf("old heartbeat send: %v", err)
	}
	select {
	case f := <-recvFrameAsync(sessA1):
		if f.err != nil {
			t.Fatalf("old session recv: %v", f.err)
		}
		if rej := f.frame.GetReject(); rej == nil || rej.Code != gateway.RejectStaleSession {
			t.Fatalf("old epoch frame = %#v", f.frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("old session was not rejected")
	}
	// New epoch can renew.
	newTime := recoverTime.Add(15 * time.Second)
	setNow(newTime)
	if err := sessA2.SendHeartbeat(context.Background()); err != nil {
		t.Fatalf("new epoch heartbeat: %v", err)
	}
	waitFor(t, func() bool {
		sess, err := store.GetSessionByHostID(context.Background(), db, driver, hostA)
		return err == nil && sess.Epoch == 2 && sess.LastSeen.Equal(newTime) && sess.Status == store.SessionStatusOnline
	})

	// --- AC3: disable terminates active session immediately and blocks reconnect.
	sessA3 := openMinionSession(t, gwAddr, hostA, runtimeCertA, "1.2.3", nil)
	if sessA3.Epoch() != 3 {
		t.Fatalf("gateway-1 epoch = %d, want 3", sessA3.Epoch())
	}
	status, disableObj, disableRaw := admin.do(t, http.MethodPost, "/api/v1/hosts/"+hostA+"/disable", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("disable host = %d %s", status, disableRaw)
	}
	if dataMap(t, disableObj)["status"] != store.HostStatusDisabled {
		t.Fatalf("disabled host view = %#v", disableObj)
	}
	select {
	case f := <-recvFrameAsync(sessA3):
		if f.err != nil {
			t.Fatalf("disabled session recv: %v", f.err)
		}
		if rej := f.frame.GetReject(); rej == nil || rej.Code != gateway.RejectHostDisabled {
			t.Fatalf("disabled session frame = %#v", f.frame)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("disable did not terminate active session")
	}
	frame = rawHello(t, runtimeCertA.TLSConfig, gwAddr, helloFor(hostA, 1))
	if rej := frame.GetReject(); rej == nil || rej.Code != gateway.RejectHostDisabled {
		t.Fatalf("reconnect after disable = %#v", frame)
	}
	// Disabled host rejects certificate registration and approval.
	registerCert(t, admin, hostA, store.CertPurposeRegister, ca.issueClientCert(t, hostA).Fingerprint, base.Add(24*time.Hour), http.StatusConflict)
	approveHost(t, admin, hostA, http.StatusConflict)

	// --- Certificate rotation on host B: new cert takes over, old cert revoked.
	approveHost(t, admin, hostB, http.StatusOK)
	certB1 := ca.issueClientCert(t, hostB)
	certB2 := ca.issueClientCert(t, hostB)
	registerCert(t, admin, hostB, store.CertPurposeRuntime, certB1.Fingerprint, base.Add(24*time.Hour), http.StatusCreated)
	sessB1 := openMinionSession(t, gwAddr, hostB, certB1, "1.2.3", nil)
	if !sessB1.Approved() || sessB1.Epoch() != 1 {
		t.Fatalf("host B first session = %#v", sessB1.Welcome)
	}
	registerCert(t, admin, hostB, store.CertPurposeRuntime, certB2.Fingerprint, base.Add(24*time.Hour), http.StatusCreated)
	sessB2 := openMinionSession(t, gwAddr, hostB, certB2, "1.2.3", nil)
	if !sessB2.Approved() || sessB2.Epoch() != 2 {
		t.Fatalf("host B rotated session = %#v", sessB2.Welcome)
	}
	// Old runtime certificate was revoked on takeover.
	frame = rawHello(t, certB1.TLSConfig, gwAddr, helloFor(hostB, 1))
	if rej := frame.GetReject(); rej == nil || rej.Code != gateway.RejectCertRevoked {
		t.Fatalf("old rotated cert frame = %#v", frame)
	}
	hostBView := getHost(t, admin, hostB, http.StatusOK)
	certs := hostBView["certificates"].([]any)
	foundRevoked := false
	for _, c := range certs {
		cm := c.(map[string]any)
		if cm["fingerprint"] == certB1.Fingerprint && cm["revoked_at"] != nil {
			foundRevoked = true
		}
	}
	if !foundRevoked {
		t.Fatalf("old runtime certificate not marked revoked: %#v", certs)
	}
	// Same-IP certificate bound to another host cannot overwrite identity.
	frame = rawHello(t, certB2.TLSConfig, gwAddr, helloFor(hostA, 1))
	if rej := frame.GetReject(); rej == nil || rej.Code != gateway.RejectIdentityMismatch {
		t.Fatalf("cross-host certificate frame = %#v", frame)
	}
	// A different (unregistered) certificate for the same host is still rejected.
	unregB := ca.issueClientCert(t, hostB)
	frame = rawHello(t, unregB.TLSConfig, gwAddr, helloFor(hostB, 1))
	if rej := frame.GetReject(); rej == nil || rej.Code != gateway.RejectCertUnregistered {
		t.Fatalf("unregistered replacement cert frame = %#v", frame)
	}

	// --- Expired certificate is rejected by the gateway clock.
	hostC := createHost(t, admin, idcA, "host-c")
	approveHost(t, admin, hostC, http.StatusOK)
	certC := ca.issueClientCert(t, hostC)
	registerCert(t, admin, hostC, store.CertPurposeRuntime, certC.Fingerprint, base.Add(time.Hour), http.StatusCreated)
	setNow(base.Add(2 * time.Hour))
	frame = rawHello(t, certC.TLSConfig, gwAddr, helloFor(hostC, 1))
	if rej := frame.GetReject(); rej == nil || rej.Code != gateway.RejectCertExpired {
		t.Fatalf("expired cert frame = %#v", frame)
	}
	setNow(base)

	// Duplicate fingerprint across hosts is rejected.
	registerCert(t, admin, hostC, store.CertPurposeRegister, certB2.Fingerprint, base.Add(24*time.Hour), http.StatusConflict)

	_ = json.Valid
	_ = roA
}

type asyncFrame struct {
	frame *minionv1.MasterFrame
	err   error
}

func recvFrameAsync(sess *minion.Session) <-chan asyncFrame {
	ch := make(chan asyncFrame, 1)
	go func() {
		f, err := sess.Recv()
		ch <- asyncFrame{frame: f, err: err}
	}()
	return ch
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met before timeout")
}
