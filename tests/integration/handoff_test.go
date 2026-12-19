package integration

import (
	"bytes"
	"context"
	"database/sql"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dux/internal/config"
	"dux/internal/domain/access"
	"dux/internal/master"
	"dux/internal/store"
)

func startTestAppCapture(t *testing.T, dbCfg store.Config, driver store.Driver, clock func() time.Time, logger *slog.Logger, role string) (*master.App, *httptest.Server) {
	t.Helper()
	dir := t.TempDir()
	dsnPath := filepath.Join(dir, "master.dsn")
	if err := os.WriteFile(dsnPath, []byte(dbCfg.DSN), 0o600); err != nil {
		t.Fatalf("write dsn: %v", err)
	}
	cfg := config.Default()
	cfg.Server.Role = role
	cfg.Server.Listen = "127.0.0.1:0"
	cfg.Server.ShutdownTimeout = 2
	cfg.Database.Driver = string(driver)
	cfg.Database.DSNFile = dsnPath
	cfg.Auth.CookieSecure = false
	cfg.Auth.SessionIdleMinutes = 30
	cfg.Auth.SessionMaxHours = 8
	app, err := master.NewApp(master.AppOptions{
		Config:         cfg,
		Version:        "integration-test",
		Clock:          clock,
		Logger:         logger,
		PasswordHasher: testHasher(),
	})
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	srv := httptest.NewServer(app.Handler())
	t.Cleanup(srv.Close)
	return app, srv
}

func seedAccountWithPasswordChange(t *testing.T, db *sql.DB, driver store.Driver, username, password, role string, grants []store.GrantScope) (accountID, roleID string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("begin seed tx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	account, binding, err := master.ProvisionAccount(ctx, tx, driver, master.AccountSeed{
		Username:           username,
		Password:           password,
		Role:               role,
		Grants:             grants,
		MustChangePassword: true,
		Hasher:             testHasher(),
	})
	if err != nil {
		t.Fatalf("provision %s: %v", username, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit seed: %v", err)
	}
	return account.ID, binding.ID
}

// TestFirstLoginPasswordChange covers the forced first-login password change:
// CSRF validation, wrong current password, session revocation, re-login, and
// absence of plaintext credentials in logs, responses and audit rows.
func TestFirstLoginPasswordChange(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runFirstLoginPasswordChange(t, target)
		})
	}
}

func runFirstLoginPasswordChange(t *testing.T, target databaseTarget) {
	const (
		oldPassword   = "init-pass-123"
		newPassword   = "next-secret-456"
		wrongPassword = "wrong-current-secret"
	)
	cfg, db := migratedDB(t, target)
	driver := target.Driver
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return base }
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	_, srv := startTestAppCapture(t, cfg, driver, clock, logger, config.RoleAPI)

	accountID, _ := seedAccountWithPasswordChange(t, db, driver, "firstuser", oldPassword, access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: "*"}})

	c1 := newAPIClient(t, srv.URL)
	loginData := c1.login(t, "firstuser", oldPassword)
	user := loginData["user"].(map[string]any)
	if user["must_change_password"] != true {
		t.Fatalf("login must_change_password = %#v", user)
	}
	// Another session is created before the password change and must also be revoked.
	c2 := newAPIClient(t, srv.URL)
	c2.login(t, "firstuser", oldPassword)
	oldTokenC2 := sessionCookieValue(t, c2, srv.URL)

	// While a password change is pending, only self query, password change and
	// logout are allowed.
	status, meObj, meRaw := c1.do(t, http.MethodGet, "/api/v1/me", nil, nil)
	if status != http.StatusOK || dataMap(t, meObj)["user"].(map[string]any)["must_change_password"] != true {
		t.Fatalf("forced /me = %d %s", status, meRaw)
	}
	for _, tc := range []struct {
		method string
		path   string
		body   any
		header map[string]string
	}{
		{http.MethodGet, "/api/v1/audit-events", nil, nil},
		{http.MethodPost, "/api/v1/discoveries", map[string]any{"host_ids": []string{}}, map[string]string{"Idempotency-Key": "forced-discover"}},
		{http.MethodGet, "/api/v1/clusters", nil, nil},
	} {
		status, obj, raw := c1.do(t, tc.method, tc.path, tc.body, tc.header)
		if status != http.StatusForbidden || errorCode(t, obj) != "PASSWORD_CHANGE_REQUIRED" {
			t.Fatalf("forced-change request %s %s = %d %s", tc.method, tc.path, status, raw)
		}
	}

	// CSRF is required on the password change mutation.
	status, csrfObj, _ := c1.do(t, http.MethodPost, "/api/v1/me/password", map[string]string{
		"current_password": oldPassword, "new_password": newPassword,
	}, map[string]string{"X-CSRF-Token": ""})
	if status != http.StatusForbidden || errorCode(t, csrfObj) != "CSRF_INVALID" {
		t.Fatalf("password change without CSRF = %d %#v", status, csrfObj)
	}
	// Wrong current password is rejected with a generic error and no echo.
	status, wrongObj, wrongRaw := c1.do(t, http.MethodPost, "/api/v1/me/password", map[string]string{
		"current_password": wrongPassword, "new_password": newPassword,
	}, nil)
	if status != http.StatusUnprocessableEntity || errorCode(t, wrongObj) != "INVALID_CURRENT_PASSWORD" {
		t.Fatalf("wrong current password = %d %s", status, wrongRaw)
	}
	if strings.Contains(string(wrongRaw), wrongPassword) || strings.Contains(string(wrongRaw), newPassword) || strings.Contains(string(wrongRaw), oldPassword) {
		t.Fatalf("wrong password response echoed a password: %s", wrongRaw)
	}
	// New password validation.
	for _, tc := range []struct {
		name string
		body map[string]string
	}{
		{"short", map[string]string{"current_password": oldPassword, "new_password": "short"}},
		{"same", map[string]string{"current_password": oldPassword, "new_password": oldPassword}},
		{"missing", map[string]string{"new_password": newPassword}},
	} {
		status, obj, raw := c1.do(t, http.MethodPost, "/api/v1/me/password", tc.body, nil)
		if status != http.StatusUnprocessableEntity || errorCode(t, obj) != "INVALID_ARGUMENT" {
			t.Fatalf("invalid new password %s = %d %s", tc.name, status, raw)
		}
	}
	// Successful change.
	status, changeObj, changeRaw := c1.do(t, http.MethodPost, "/api/v1/me/password", map[string]string{
		"current_password": oldPassword, "new_password": newPassword,
	}, nil)
	if status != http.StatusOK {
		t.Fatalf("password change = %d %s", status, changeRaw)
	}
	changeData := dataMap(t, changeObj)
	if changeData["changed"] != true || changeData["relogin_required"] != true {
		t.Fatalf("password change response = %#v", changeData)
	}
	for _, secret := range []string{oldPassword, newPassword, wrongPassword} {
		if strings.Contains(string(changeRaw), secret) {
			t.Fatalf("password change response leaked password %q", secret)
		}
	}

	// Both existing sessions are revoked and old cookies cannot be replayed.
	if status, _, _ := c1.do(t, http.MethodGet, "/api/v1/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("current session after password change = %d, want 401", status)
	}
	if status, _, _ := c2.do(t, http.MethodGet, "/api/v1/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("other session after password change = %d, want 401", status)
	}
	replay := newAPIClient(t, srv.URL)
	replay.http.Jar = nil
	status, replayObj, _ := replay.do(t, http.MethodGet, "/api/v1/me", nil, map[string]string{"Cookie": "dux_session=" + oldTokenC2})
	if status != http.StatusUnauthorized || errorCode(t, replayObj) != "UNAUTHENTICATED" {
		t.Fatalf("replayed old session cookie = %d %#v", status, replayObj)
	}
	// Old password no longer logs in; new password logs in without the gate.
	oldLogin := newAPIClient(t, srv.URL)
	status, oldLoginObj, _ := oldLogin.do(t, http.MethodPost, "/api/v1/sessions", map[string]string{"username": "firstuser", "password": oldPassword}, nil)
	if status != http.StatusUnauthorized || errorCode(t, oldLoginObj) != "INVALID_CREDENTIALS" {
		t.Fatalf("old password login = %d %#v", status, oldLoginObj)
	}
	var (
		mustChange   int
		activeSess   int
		successAudit int
		wrongAudit   int
		forcedAudit  int
		passwordHash string
	)
	if err := db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT must_change_password, password_hash FROM account WHERE id = ?`), accountID).Scan(&mustChange, &passwordHash); err != nil {
		t.Fatalf("read account: %v", err)
	}
	if mustChange != 0 {
		t.Fatalf("must_change_password still set after change")
	}
	if passwordHash == oldPassword || passwordHash == newPassword || strings.Contains(passwordHash, oldPassword) || strings.Contains(passwordHash, newPassword) {
		t.Fatalf("stored password hash contains plaintext")
	}
	if err := db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT COUNT(*) FROM session WHERE account_id = ? AND revoked_at IS NULL`), accountID).Scan(&activeSess); err != nil {
		t.Fatalf("count active sessions: %v", err)
	}
	if activeSess != 0 {
		t.Fatalf("active sessions after password change = %d, want 0", activeSess)
	}
	if err := db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT COUNT(*) FROM audit_event WHERE action = 'account.password.change' AND result = 'success' AND actor_name = ?`), "firstuser").Scan(&successAudit); err != nil {
		t.Fatalf("count password success audit: %v", err)
	}
	if err := db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT COUNT(*) FROM audit_event WHERE action = 'account.password.change' AND result = 'denied' AND reason_code = 'INVALID_CURRENT_PASSWORD'`)).Scan(&wrongAudit); err != nil {
		t.Fatalf("count wrong password audit: %v", err)
	}
	if err := db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT COUNT(*) FROM audit_event WHERE result = 'denied' AND reason_code = 'PASSWORD_CHANGE_REQUIRED'`)).Scan(&forcedAudit); err != nil {
		t.Fatalf("count forced-change audit: %v", err)
	}
	if successAudit != 1 || wrongAudit != 1 || forcedAudit < 3 {
		t.Fatalf("password audits success=%d wrong=%d forced=%d", successAudit, wrongAudit, forcedAudit)
	}
	// Audit rows must never contain supplied passwords.
	rows, err := db.QueryContext(context.Background(), store.Rebind(driver, `SELECT actor_name, action, COALESCE(reason_code, ''), COALESCE(target_id, ''), COALESCE(request_id, '') FROM audit_event`))
	if err != nil {
		t.Fatalf("scan audit rows: %v", err)
	}
	for rows.Next() {
		var a, b, c, d, e string
		if err := rows.Scan(&a, &b, &c, &d, &e); err != nil {
			rows.Close()
			t.Fatalf("scan audit row: %v", err)
		}
		joined := strings.Join([]string{a, b, c, d, e}, " ")
		for _, secret := range []string{oldPassword, newPassword, wrongPassword} {
			if strings.Contains(joined, secret) {
				rows.Close()
				t.Fatalf("audit row contains plaintext password: %s", joined)
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatalf("iterate audit rows: %v", err)
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close audit rows: %v", err)
	}

	newLogin := newAPIClient(t, srv.URL)
	newData := newLogin.login(t, "firstuser", newPassword)
	if newData["user"].(map[string]any)["must_change_password"] != false {
		t.Fatalf("new login must_change_password = %#v", newData["user"])
	}
	if status, _, raw := newLogin.do(t, http.MethodGet, "/api/v1/audit-events", nil, nil); status != http.StatusOK {
		t.Fatalf("normal action after password change = %d %s", status, raw)
	}

	// Logs must not contain any plaintext password or hash material.
	logs := logBuf.String()
	for _, forbidden := range []string{oldPassword, newPassword, wrongPassword, "$argon2"} {
		if strings.Contains(logs, forbidden) {
			t.Fatalf("logs leaked %q", forbidden)
		}
	}
	for _, raw := range []string{string(meRaw), string(wrongRaw), string(changeRaw)} {
		for _, secret := range []string{oldPassword, newPassword, wrongPassword, "$argon2"} {
			if strings.Contains(raw, secret) {
				t.Fatalf("response leaked %q", secret)
			}
		}
	}
}

// TestStaleSessionLifecycleAndClaimEligibility covers background stale sweep
// (without any API query), claim-time eligibility against stale/disabled/old
// epoch/wrong gateway sessions, and concurrency between sweep and heartbeat or
// a new connection.
func TestStaleSessionLifecycleAndClaimEligibility(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runStaleSessionLifecycleAndClaimEligibility(t, target)
		})
	}
}

func pollSessionStatus(t *testing.T, db *sql.DB, driver store.Driver, hostID, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var status string
		if err := db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT status FROM minion_session WHERE host_id = ?`), hostID).Scan(&status); err == nil && status == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	var status string
	_ = db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT status FROM minion_session WHERE host_id = ?`), hostID).Scan(&status)
	t.Fatalf("session %s status = %q, want %q", hostID, status, want)
}

func runStaleSessionLifecycleAndClaimEligibility(t *testing.T, target databaseTarget) {
	env := newDiscoveryEnv(t, target)
	admin := env.admin
	ctx := context.Background()
	db, driver := env.db, env.driver
	now := env.nowTime()

	// --- Phase A: background lifecycle sweep without any API query.
	hostBG := env.createApprovedHost(t, admin, env.idcA, "bg-sweep-host")
	sessBG, err := store.ConnectSession(ctx, db, driver, hostBG, strings.Repeat("b", 64), "gateway-1", now)
	if err != nil {
		t.Fatalf("connect bg session: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen serve: %v", err)
	}
	serveCtx, serveCancel := context.WithCancel(context.Background())
	serveDone := make(chan error, 1)
	go func() { serveDone <- env.app.Serve(serveCtx, ln) }()
	// Advance past the 90s heartbeat window. No HTTP request is made after this
	// point; only direct database reads are used until the session is swept.
	env.advance(91 * time.Second)
	pollSessionStatus(t, db, driver, hostBG, store.SessionStatusUnknown, 5*time.Second)
	var hostStatus string
	if err := db.QueryRowContext(ctx, store.Rebind(driver, `SELECT status FROM host WHERE id = ?`), hostBG).Scan(&hostStatus); err != nil || hostStatus != store.HostStatusApproved {
		t.Fatalf("sweep altered host approval: %q err=%v", hostStatus, err)
	}
	if current, err := store.IsCurrentSession(ctx, db, driver, hostBG, sessBG.Epoch); err != nil || current {
		t.Fatalf("IsCurrentSession after sweep = %v err=%v", current, err)
	}
	serveCancel()
	select {
	case <-serveDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("Serve did not stop after cancel")
	}

	// --- Phase B: claim-time eligibility even when the sweep has not run.
	now = env.nowTime()
	hostE := env.createApprovedHost(t, admin, env.idcA, "claim-host")
	env.mustSubmitDiscovery(t, []string{hostE}, "handoff-job-1")
	env.mustSubmitDiscovery(t, []string{hostE}, "handoff-job-2")
	hostD := env.createApprovedHost(t, admin, env.idcA, "disabled-host")
	env.mustSubmitDiscovery(t, []string{hostD}, "handoff-disabled-job")
	hostConc := env.createApprovedHost(t, admin, env.idcA, "concurrent-host")

	fp := strings.Repeat("c", 64)
	s1, err := store.ConnectSession(ctx, db, driver, hostE, fp, "gateway-1", now)
	if err != nil {
		t.Fatalf("connect claim session: %v", err)
	}
	// Stale heartbeat while session row still says online (sweep lag): no claim.
	staleNow := now.Add(91 * time.Second)
	claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostE, s1.Epoch, 90*time.Second, 10, staleNow, 30*time.Second)
	if err != nil || len(claimed) != 0 {
		t.Fatalf("stale session claimed %d jobs (err=%v), want 0", len(claimed), err)
	}
	// Refresh heartbeat; wrong gateway owner or future/old epoch still cannot claim.
	if ok, err := store.HeartbeatSession(ctx, db, driver, hostE, s1.Epoch, staleNow); err != nil || !ok {
		t.Fatalf("heartbeat claim session = %v err=%v", ok, err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-2", hostE, s1.Epoch, 90*time.Second, 10, staleNow, 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("wrong gateway claimed %d jobs (err=%v)", len(claimed), err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostE, s1.Epoch+1, 90*time.Second, 10, staleNow, 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("mismatched epoch claimed %d jobs (err=%v)", len(claimed), err)
	}
	// Reconnect bumps the epoch: old epoch cannot claim, current epoch can.
	s2, err := store.ConnectSession(ctx, db, driver, hostE, fp, "gateway-1", staleNow)
	if err != nil || s2.Epoch != s1.Epoch+1 {
		t.Fatalf("reconnect session = %+v err=%v", s2, err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostE, s1.Epoch, 90*time.Second, 10, staleNow, 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("old epoch claimed %d jobs (err=%v)", len(claimed), err)
	}
	first, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostE, s2.Epoch, 90*time.Second, 1, staleNow, 30*time.Second)
	if err != nil || len(first) != 1 || first[0].TargetID != hostE {
		t.Fatalf("current epoch claim = %d err=%v", len(first), err)
	}
	// Gateway takeover bumps epoch again: old gateway/epoch cannot claim, new can.
	s3, err := store.ConnectSession(ctx, db, driver, hostE, fp, "gateway-2", staleNow)
	if err != nil || s3.Epoch != s2.Epoch+1 {
		t.Fatalf("takeover session = %+v err=%v", s3, err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostE, s2.Epoch, 90*time.Second, 10, staleNow, 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("superseded gateway claimed %d jobs (err=%v)", len(claimed), err)
	}
	if cur, err := store.IsCurrentSession(ctx, db, driver, hostE, s2.Epoch); err != nil || cur {
		t.Fatalf("IsCurrentSession old epoch = %v err=%v", cur, err)
	}
	if cur, err := store.IsCurrentSession(ctx, db, driver, hostE, s3.Epoch); err != nil || !cur {
		t.Fatalf("IsCurrentSession new epoch = %v err=%v", cur, err)
	}
	second, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-2", hostE, s3.Epoch, 90*time.Second, 10, staleNow, 30*time.Second)
	if err != nil || len(second) != 1 || second[0].TargetID != hostE || second[0].ID == first[0].ID {
		t.Fatalf("takeover claim = %d err=%v", len(second), err)
	}

	// Disabled host cannot claim and is not a current session.
	sD, err := store.ConnectSession(ctx, db, driver, hostD, fp, "gateway-1", staleNow)
	if err != nil {
		t.Fatalf("connect disabled-host session: %v", err)
	}
	if err := store.DisableHost(ctx, db, driver, hostD, "admin", staleNow); err != nil {
		t.Fatalf("disable host: %v", err)
	}
	if cur, err := store.IsCurrentSession(ctx, db, driver, hostD, sD.Epoch); err != nil || cur {
		t.Fatalf("IsCurrentSession disabled host = %v err=%v", cur, err)
	}
	if claimed, err := store.ClaimJobsForSession(ctx, db, driver, "gateway-1", hostD, sD.Epoch, 90*time.Second, 10, staleNow, 30*time.Second); err != nil || len(claimed) != 0 {
		t.Fatalf("disabled host claimed %d jobs (err=%v)", len(claimed), err)
	}

	// --- Phase C: concurrent sweep vs new heartbeat; unknown is never online.
	curNow := staleNow
	sC, err := store.ConnectSession(ctx, db, driver, hostConc, fp, "gateway-1", curNow)
	if err != nil {
		t.Fatalf("connect concurrent session: %v", err)
	}
	for i := 0; i < 5; i++ {
		curNow = curNow.Add(91 * time.Second)
		var wg sync.WaitGroup
		start := make(chan struct{})
		var hbOK bool
		var hbErr, sweepErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			sweepErr = func() error {
				_, err := store.MarkStaleSessions(ctx, db, driver, curNow.Add(-90*time.Second), curNow)
				return err
			}()
		}()
		go func() {
			defer wg.Done()
			<-start
			hbOK, hbErr = store.HeartbeatSession(ctx, db, driver, hostConc, sC.Epoch, curNow)
		}()
		close(start)
		wg.Wait()
		if sweepErr != nil || hbErr != nil || !hbOK {
			t.Fatalf("concurrent sweep/heartbeat iter %d: sweep=%v hb=%v/%v", i, sweepErr, hbOK, hbErr)
		}
		sess, err := store.GetSessionByHostID(ctx, db, driver, hostConc)
		if err != nil {
			t.Fatalf("read session after concurrent heartbeat: %v", err)
		}
		if sess.Status != store.SessionStatusOnline || sess.Epoch != sC.Epoch || !sess.LastSeen.Equal(curNow) {
			t.Fatalf("new heartbeat harmed by sweep: %+v", sess)
		}
		if cur, err := store.IsCurrentSession(ctx, db, driver, hostConc, sC.Epoch); err != nil || !cur {
			t.Fatalf("IsCurrentSession after concurrent heartbeat = %v err=%v", cur, err)
		}
	}

	// A concurrent heartbeat can succeed if it updates the old epoch before
	// takeover. Whichever write gets there first, the new session must win.
	prevEpoch := sC.Epoch
	for i := 0; i < 5; i++ {
		curNow = curNow.Add(91 * time.Second)
		oldHeartbeatAt := curNow.Add(-time.Second)
		var wg sync.WaitGroup
		start := make(chan struct{})
		var newSess *store.MinionSession
		var connectErr, sweepErr, oldHBErr error
		newFingerprint := strings.Repeat("d", 64)
		newGateway := "gateway-2"
		if i%2 == 1 {
			newFingerprint = fp
			newGateway = "gateway-1"
		}
		takeover, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		if err != nil {
			t.Fatalf("begin takeover transaction: %v", err)
		}
		wg.Add(3)
		go func() {
			defer wg.Done()
			defer func() { _ = takeover.Rollback() }()
			<-start
			newSess, connectErr = store.ConnectSession(ctx, takeover, driver, hostConc, newFingerprint, newGateway, curNow)
			if connectErr == nil {
				connectErr = takeover.Commit()
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			sweepErr = func() error {
				_, err := store.MarkStaleSessions(ctx, db, driver, curNow.Add(-90*time.Second), curNow)
				return err
			}()
		}()
		go func() {
			defer wg.Done()
			<-start
			_, oldHBErr = store.HeartbeatSession(ctx, db, driver, hostConc, prevEpoch, oldHeartbeatAt)
		}()
		close(start)
		wg.Wait()
		if connectErr != nil || sweepErr != nil || oldHBErr != nil {
			t.Fatalf("concurrent reconnect iter %d: connect=%v sweep=%v oldhb=%v", i, connectErr, sweepErr, oldHBErr)
		}
		if newSess == nil || newSess.Epoch != prevEpoch+1 {
			t.Fatalf("reconnect session = %+v", newSess)
		}
		want := store.MinionSession{
			HostID: hostConc, Epoch: prevEpoch + 1, GatewayID: newGateway,
			CertificateFingerprint: newFingerprint, Status: store.SessionStatusOnline,
			LastSeen: curNow, UpdatedAt: curNow, CreatedAt: sC.CreatedAt,
		}
		assertSessionSnapshot(t, ctx, db, driver, want)
		// Commit has returned, so this rejection is independent of the race's
		// write order. A later timestamp makes an unintended update visible.
		hbAt := curNow.Add(time.Second)
		if ok, err := store.HeartbeatSession(ctx, db, driver, hostConc, prevEpoch, hbAt); err != nil || ok {
			t.Fatalf("old epoch heartbeat after committed takeover = %v err=%v", ok, err)
		}
		assertSessionSnapshot(t, ctx, db, driver, want)
		if cur, err := store.IsCurrentSession(ctx, db, driver, hostConc, prevEpoch); err != nil || cur {
			t.Fatalf("old epoch current flag = %v err=%v", cur, err)
		}
		if cur, err := store.IsCurrentSession(ctx, db, driver, hostConc, newSess.Epoch); err != nil || !cur {
			t.Fatalf("new epoch current flag = %v err=%v", cur, err)
		}
		prevEpoch = newSess.Epoch
	}
}

func assertSessionSnapshot(t *testing.T, ctx context.Context, db *sql.DB, driver store.Driver, want store.MinionSession) {
	t.Helper()
	got, err := store.GetSessionByHostID(ctx, db, driver, want.HostID)
	if err != nil {
		t.Fatalf("read current session: %v", err)
	}
	if *got != want {
		t.Fatalf("current session = %+v, want %+v", *got, want)
	}
}
