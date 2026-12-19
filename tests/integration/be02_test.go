package integration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"dux/internal/domain/access"
	"dux/internal/store"
)

// TestBE02 covers S02/F2: role-scoped sessions, CSRF rejection, logout and
// revocation invalidation, scoped audit filtering and redacted denial audit.
func TestBE02(t *testing.T) {
	targets := requiredDatabaseTargets(t)
	for _, target := range targets {
		target := target
		t.Run(target.Label, func(t *testing.T) {
			runBE02ForTarget(t, target)
		})
	}
}

func runBE02ForTarget(t *testing.T, target databaseTarget) {
	cfg, db := migratedDB(t, target)
	driver := target.Driver

	adminID, _ := seedAccount(t, db, driver, "admin", "admin-pass-1", access.RoleAdmin, []store.GrantScope{{Action: "*", IDCID: "*"}})
	dbaAID, dbaARoleID := seedAccount(t, db, driver, "dba-a", "dba-a-pass-1", access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: "idc-a"}})
	_, _ = seedAccount(t, db, driver, "dba-b", "dba-b-pass-1", access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: "idc-b"}})
	_, _ = seedAccount(t, db, driver, "project-dba", "proj-pass-1", access.RoleDBA, []store.GrantScope{{Action: access.ActionClusterRead, ProjectID: "p1", IDCID: "idc-a"}})
	_, _ = seedAccount(t, db, driver, "readonly", "ro-pass-1", access.RoleReadOnly, []store.GrantScope{{Action: "*", IDCID: "idc-a"}})
	_, _ = seedAccount(t, db, driver, "auditor-a", "aud-a-pass-1", access.RoleDBA, []store.GrantScope{{Action: access.ActionAuditRead, IDCID: "idc-a"}})
	_, _ = seedAccount(t, db, driver, "auditor-b", "aud-b-pass-1", access.RoleDBA, []store.GrantScope{{Action: access.ActionAuditRead, IDCID: "idc-b"}})

	var now = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	app, srv := startTestApp(t, cfg, driver, clock)
	_ = app

	// AC1: role-scoped login returns different actions and scopes.
	admin := newAPIClient(t, srv.URL)
	adminData := admin.login(t, "admin", "admin-pass-1")
	adminActions := stringsFrom(adminData["actions"])
	assertContainsAll(t, "admin actions", adminActions, []string{
		access.ActionSystemStatusRead, access.ActionRolesManage, access.ActionHostApprove, access.ActionDiscoverySubmit, access.ActionAuditRead,
	})
	dba := newAPIClient(t, srv.URL)
	dbaData := dba.login(t, "dba-a", "dba-a-pass-1")
	dbaActions := stringsFrom(dbaData["actions"])
	assertContainsAll(t, "dba actions", dbaActions, []string{access.ActionDiscoverySubmit, access.ActionCandidateConfirm, access.ActionAuditRead})
	assertContainsNone(t, "dba actions", dbaActions, []string{access.ActionRolesManage, access.ActionHostApprove, access.ActionSystemStatusRead})
	ro := newAPIClient(t, srv.URL)
	roData := ro.login(t, "readonly", "ro-pass-1")
	roActions := stringsFrom(roData["actions"])
	assertContainsAll(t, "readonly actions", roActions, []string{access.ActionClusterRead, access.ActionHostRead})
	assertContainsNone(t, "readonly actions", roActions, []string{access.ActionDiscoverySubmit, access.ActionCandidateConfirm, access.ActionAuditRead, access.ActionRolesManage})
	if len(adminActions) == len(roActions) {
		t.Fatalf("role action sets should differ: admin=%d readonly=%d", len(adminActions), len(roActions))
	}
	adminScopes := adminData["scopes"].([]any)
	if len(adminScopes) != 1 {
		t.Fatalf("admin scopes = %#v", adminScopes)
	}
	dbaScopes := dbaData["scopes"].([]any)
	if len(dbaScopes) != 1 || dbaScopes[0].(map[string]any)["idc_id"] != "idc-a" {
		t.Fatalf("dba scopes = %#v", dbaScopes)
	}
	// /me returns the same identity and a usable CSRF token; no secrets.
	status, meObj, meRaw := dba.do(t, http.MethodGet, "/api/v1/me", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("/me = %d %s", status, meRaw)
	}
	meData := dataMap(t, meObj)
	if meData["csrf_token"] == "" || meData["user"].(map[string]any)["username"] != "dba-a" {
		t.Fatalf("/me data = %#v", meData)
	}
	for _, leaked := range []string{"dba-a-pass-1", "admin-pass-1", "$argon2"} {
		if strings.Contains(string(meRaw), leaked) || strings.Contains(fmt.Sprintf("%v", dbaData), leaked) {
			t.Fatalf("session response leaked %q", leaked)
		}
	}
	// Only authorized admins can read /system/status.
	if status, _, _ := admin.do(t, http.MethodGet, "/api/v1/system/status", nil, nil); status != http.StatusOK {
		t.Fatalf("admin /system/status = %d, want 200", status)
	}
	status, dbaDeniedObj, _ := dba.do(t, http.MethodGet, "/api/v1/system/status", nil, nil)
	if status != http.StatusForbidden || errorCode(t, dbaDeniedObj) != "FORBIDDEN" {
		t.Fatalf("dba /system/status = %d %#v", status, dbaDeniedObj)
	}
	_ = adminID

	// CSRF missing on a mutation is rejected, role unchanged and audited.
	status, rolesObj, rolesRaw := admin.do(t, http.MethodGet, "/api/v1/roles", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /roles = %d %s", status, rolesRaw)
	}
	rolesItems := dataMap(t, rolesObj)["items"].([]any)
	if len(rolesItems) < 6 {
		t.Fatalf("roles items = %d", len(rolesItems))
	}
	if strings.Contains(string(rolesRaw), "$argon2") || strings.Contains(string(rolesRaw), "pass-1") {
		t.Fatalf("roles response leaked credentials: %s", rolesRaw)
	}
	status, csrfDeniedObj, _ := admin.do(t, http.MethodPut, "/api/v1/roles/"+dbaARoleID, map[string]any{"role": "readonly"}, map[string]string{
		"If-Match":     "1",
		"X-CSRF-Token": "",
	})
	if status != http.StatusForbidden || errorCode(t, csrfDeniedObj) != "CSRF_INVALID" {
		t.Fatalf("role update without CSRF = %d %#v", status, csrfDeniedObj)
	}
	if got := roleRow(t, db, target, dbaARoleID); got.name != "dba" || got.version != 1 {
		t.Fatalf("role changed despite CSRF rejection: %+v", got)
	}
	csrfRID := csrfDeniedObj["request_id"].(string)
	if csrfRID == "" {
		t.Fatalf("CSRF rejection missing request_id")
	}

	// Target-level authorization: 9+1 mixed batch and mixed-tenant project.
	policy := access.DefaultPolicy()
	dbaSubject := subjectFromDB(t, db, driver, dbaAID, "dba-a", access.RoleDBA)
	var nineTargets []access.Target
	for i := 0; i < 9; i++ {
		nineTargets = append(nineTargets, access.Target{Kind: access.TargetHost, ID: "host-a", IDC: "idc-a"})
	}
	if err := policy.Authorize(dbaSubject, access.ActionDiscoverySubmit, nineTargets); err != nil {
		t.Fatalf("9 authorized targets rejected: %v", err)
	}
	mixed := append(append([]access.Target(nil), nineTargets...), access.Target{Kind: access.TargetHost, ID: "host-b", IDC: "idc-b"})
	if err := policy.Authorize(dbaSubject, access.ActionDiscoverySubmit, mixed); !errors.Is(err, access.ErrOutOfScope) {
		t.Fatalf("9+1 mixed targets error = %v, want ErrOutOfScope", err)
	}
	projectID, _ := seedAccount(t, db, driver, "project-check", "proj-check-pass", access.RoleDBA, []store.GrantScope{{Action: access.ActionClusterRead, ProjectID: "p1", IDCID: "idc-a"}})
	projectSubject := subjectFromDB(t, db, driver, projectID, "project-check", access.RoleDBA)
	if err := policy.Authorize(projectSubject, access.ActionClusterRead, []access.Target{{Kind: access.TargetHost, ID: "shared-host", IDC: "idc-a"}}); !errors.Is(err, access.ErrOutOfScope) {
		t.Fatalf("project-only host visibility error = %v, want ErrOutOfScope", err)
	}
	if err := policy.Authorize(projectSubject, access.ActionClusterRead, []access.Target{{Kind: access.TargetCluster, ID: "other", ProjectID: "p2", IDC: "idc-a"}}); !errors.Is(err, access.ErrOutOfScope) {
		t.Fatalf("cross-project cluster error = %v, want ErrOutOfScope", err)
	}
	if err := policy.Authorize(projectSubject, access.ActionClusterRead, []access.Target{{Kind: access.TargetCluster, ID: "own", ProjectID: "p1", IDC: "idc-a"}}); err != nil {
		t.Fatalf("own project cluster rejected: %v", err)
	}

	// Logout invalidates the server-side session even if the old cookie is replayed.
	dba2 := newAPIClient(t, srv.URL)
	dba2.login(t, "dba-a", "dba-a-pass-1")
	oldToken := sessionCookieValue(t, dba2, srv.URL)
	if status, _, _ := dba2.do(t, http.MethodGet, "/api/v1/me", nil, nil); status != http.StatusOK {
		t.Fatalf("/me before logout = %d", status)
	}
	// Missing CSRF on logout must be rejected and leave the session alive.
	status, logoutDenied, _ := dba2.do(t, http.MethodDelete, "/api/v1/sessions/current", nil, map[string]string{"X-CSRF-Token": ""})
	if status != http.StatusForbidden || errorCode(t, logoutDenied) != "CSRF_INVALID" {
		t.Fatalf("logout without CSRF = %d %#v", status, logoutDenied)
	}
	if status, _, _ := dba2.do(t, http.MethodGet, "/api/v1/me", nil, nil); status != http.StatusOK {
		t.Fatalf("/me after rejected logout = %d", status)
	}
	if status, logoutObj, logoutRaw := dba2.do(t, http.MethodDelete, "/api/v1/sessions/current", nil, nil); status != http.StatusOK {
		t.Fatalf("logout = %d %s", status, logoutRaw)
	} else if dataMap(t, logoutObj)["revoked"] != true {
		t.Fatalf("logout response = %#v", logoutObj)
	}
	replay := newAPIClient(t, srv.URL)
	replay.http.Jar = nil
	status, replayObj, _ := replay.do(t, http.MethodGet, "/api/v1/me", nil, map[string]string{"Cookie": "dux_session=" + oldToken})
	if status != http.StatusUnauthorized || errorCode(t, replayObj) != "UNAUTHENTICATED" {
		t.Fatalf("replayed logged-out cookie = %d %#v", status, replayObj)
	}

	// Revocation via role update invalidates existing sessions and changes scope.
	changed := newAPIClient(t, srv.URL)
	changed.login(t, "dba-a", "dba-a-pass-1")
	status, updateObj, updateRaw := admin.do(t, http.MethodPut, "/api/v1/roles/"+dbaARoleID, map[string]any{
		"grants": []map[string]any{{"action": access.ActionClusterRead, "idc_id": "idc-a"}},
	}, map[string]string{"If-Match": "1"})
	if status != http.StatusOK {
		t.Fatalf("role update = %d %s", status, updateRaw)
	}
	upd := dataMap(t, updateObj)
	if upd["auth_version"].(float64) != 2 || upd["role"] != "dba" {
		t.Fatalf("role update data = %#v", upd)
	}
	if status, _, _ := changed.do(t, http.MethodGet, "/api/v1/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("old session after role version bump = %d, want 401", status)
	}
	// Stale If-Match returns 409 VERSION_CONFLICT.
	status, staleObj, _ := admin.do(t, http.MethodPut, "/api/v1/roles/"+dbaARoleID, map[string]any{"role": "readonly"}, map[string]string{"If-Match": "1"})
	if status != http.StatusConflict || errorCode(t, staleObj) != "VERSION_CONFLICT" {
		t.Fatalf("stale role update = %d %#v", status, staleObj)
	}
	// Missing If-Match returns 422.
	status, missingMatchObj, _ := admin.do(t, http.MethodPut, "/api/v1/roles/"+dbaARoleID, map[string]any{"role": "readonly"}, nil)
	if status != http.StatusUnprocessableEntity || errorCode(t, missingMatchObj) != "INVALID_ARGUMENT" {
		t.Fatalf("missing If-Match = %d %#v", status, missingMatchObj)
	}
	// Re-login after revocation sees the reduced grant set.
	reduced := newAPIClient(t, srv.URL)
	reducedData := reduced.login(t, "dba-a", "dba-a-pass-1")
	if actions := stringsFrom(reducedData["actions"]); len(actions) != 1 || actions[0] != access.ActionClusterRead {
		t.Fatalf("reduced actions = %v", actions)
	}
	// Unknown/expired grant validation.
	status, badGrantObj, _ := admin.do(t, http.MethodPut, "/api/v1/roles/"+dbaARoleID, map[string]any{
		"grants": []map[string]any{{"action": "nope"}},
	}, map[string]string{"If-Match": "2"})
	if status != http.StatusUnprocessableEntity || errorCode(t, badGrantObj) != "INVALID_ARGUMENT" {
		t.Fatalf("invalid grant = %d %#v", status, badGrantObj)
	}

	// Redacted denial audit lookup by request_id.
	status, auditObj, auditRaw := admin.do(t, http.MethodGet, "/api/v1/audit-events?request_id="+csrfRID, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("audit query = %d %s", status, auditRaw)
	}
	auditItems := dataMap(t, auditObj)["items"].([]any)
	if len(auditItems) != 1 {
		t.Fatalf("audit items for request %s = %d: %s", csrfRID, len(auditItems), auditRaw)
	}
	item := auditItems[0].(map[string]any)
	if item["actor_name"] != "admin" || item["result"] != store.AuditDenied || item["reason_code"] != "CSRF_INVALID" || item["action"] != access.ActionRolesManage {
		t.Fatalf("denial audit item = %#v", item)
	}
	if strings.Contains(string(auditRaw), "pass-1") || strings.Contains(string(auditRaw), "$argon2") {
		t.Fatalf("audit response leaked secrets: %s", auditRaw)
	}

	// Login failure is denied and audited without storing the password.
	failClient := newAPIClient(t, srv.URL)
	status, failObj, failRaw := failClient.do(t, http.MethodPost, "/api/v1/sessions", map[string]string{"username": "dba-a", "password": "wrong-secret-password"}, nil)
	if status != http.StatusUnauthorized || errorCode(t, failObj) != "INVALID_CREDENTIALS" {
		t.Fatalf("bad login = %d %#v", status, failObj)
	}
	if strings.Contains(string(failRaw), "wrong-secret-password") {
		t.Fatalf("login failure response leaked password")
	}
	var storedDenials int
	if err := db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT COUNT(*) FROM audit_event WHERE action = ? AND result = ? AND reason_code = ?`), "session.create", store.AuditDenied, "INVALID_CREDENTIALS").Scan(&storedDenials); err != nil {
		t.Fatalf("count denial audit: %v", err)
	}
	if storedDenials < 1 {
		t.Fatalf("expected login denial audit row")
	}
	var leaked int
	if err := db.QueryRowContext(context.Background(), store.Rebind(driver, `SELECT COUNT(*) FROM audit_event WHERE actor_name LIKE ? OR reason_code LIKE ?`), "%wrong-secret%", "%wrong-secret%").Scan(&leaked); err != nil {
		t.Fatalf("scan audit secrets: %v", err)
	}
	if leaked != 0 {
		t.Fatalf("audit_event contains password-like data")
	}

	// Audit search respects IDC scope and never exposes out-of-scope objects.
	ctx := context.Background()
	for i, tc := range []struct {
		idc      string
		targetID string
	}{
		{"idc-a", "visible-target-a"},
		{"idc-b", "secret-target-b"},
		{"idc-b", "secret-target-b-2"},
	} {
		evt := &store.AuditEvent{
			RequestID:  "synthetic-" + tc.targetID,
			ActorID:    adminID,
			ActorName:  "admin",
			Action:     "host.read",
			TargetID:   tc.targetID,
			TargetType: "host",
			IDC:        tc.idc,
			Result:     store.AuditSuccess,
			OccurredAt: now.Add(time.Duration(i+1) * time.Second),
		}
		if err := store.InsertAuditEventSeparate(ctx, db, driver, evt); err != nil {
			t.Fatalf("insert synthetic audit: %v", err)
		}
	}
	auditorA := newAPIClient(t, srv.URL)
	auditorA.login(t, "auditor-a", "aud-a-pass-1")
	auditorB := newAPIClient(t, srv.URL)
	auditorB.login(t, "auditor-b", "aud-b-pass-1")

	status, aObj, aRaw := auditorA.do(t, http.MethodGet, "/api/v1/audit-events?target_id=secret-target-b", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("auditor A query = %d %s", status, aRaw)
	}
	if items := dataMap(t, aObj)["items"].([]any); len(items) != 0 {
		t.Fatalf("auditor A saw out-of-scope audit item: %s", aRaw)
	}
	status, bObj, bRaw := auditorB.do(t, http.MethodGet, "/api/v1/audit-events?target_id=secret-target-b", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("auditor B query = %d %s", status, bRaw)
	}
	if items := dataMap(t, bObj)["items"].([]any); len(items) != 1 {
		t.Fatalf("auditor B items = %d: %s", len(items), bRaw)
	}
	// Overflowing IDC-b data must not appear for an IDC-a auditor listing all rows.
	status, aAllObj, aAllRaw := auditorA.do(t, http.MethodGet, "/api/v1/audit-events?limit=200", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("auditor A all = %d %s", status, aAllRaw)
	}
	for _, it := range dataMap(t, aAllObj)["items"].([]any) {
		if idc := it.(map[string]any)["idc_id"]; idc != "idc-a" {
			t.Fatalf("auditor A list exposed idc %v: %s", idc, aAllRaw)
		}
	}
	// Admin sees unrestricted rows; cursor pagination is stable and bound.
	status, page1Obj, page1Raw := admin.do(t, http.MethodGet, "/api/v1/audit-events?limit=1", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("admin audit page1 = %d %s", status, page1Raw)
	}
	page1 := dataMap(t, page1Obj)
	nextCursor, _ := page1["next_cursor"].(string)
	if nextCursor == "" {
		t.Fatalf("expected next_cursor on page1")
	}
	status, page2Obj, page2Raw := admin.do(t, http.MethodGet, "/api/v1/audit-events?limit=1&cursor="+nextCursor, nil, nil)
	if status != http.StatusOK {
		t.Fatalf("admin audit page2 = %d %s", status, page2Raw)
	}
	page1Items := page1["items"].([]any)
	page2Items := dataMap(t, page2Obj)["items"].([]any)
	if len(page1Items) != 1 || len(page2Items) != 1 || page1Items[0].(map[string]any)["id"] == page2Items[0].(map[string]any)["id"] {
		t.Fatalf("cursor pagination wrong: p1=%v p2=%v", page1Items, page2Items)
	}
	status, tamperedObj, _ := admin.do(t, http.MethodGet, "/api/v1/audit-events?limit=1&target_id=other&cursor="+nextCursor, nil, nil)
	if status != http.StatusUnprocessableEntity || errorCode(t, tamperedObj) != "INVALID_CURSOR" {
		t.Fatalf("tampered cursor = %d %#v", status, tamperedObj)
	}
	// Another identity cannot reuse the cursor.
	status, reusedObj, _ := auditorB.do(t, http.MethodGet, "/api/v1/audit-events?limit=1&cursor="+nextCursor, nil, nil)
	if status != http.StatusUnprocessableEntity || errorCode(t, reusedObj) != "INVALID_CURSOR" {
		t.Fatalf("cross-identity cursor = %d %#v", status, reusedObj)
	}

	// Session idle and absolute expiry with a fixed clock.
	expiring := newAPIClient(t, srv.URL)
	expiring.login(t, "dba-b", "dba-b-pass-1")
	if status, _, _ := expiring.do(t, http.MethodGet, "/api/v1/me", nil, nil); status != http.StatusOK {
		t.Fatalf("fresh session = %d", status)
	}
	now = now.Add(31 * time.Minute)
	if status, _, _ := expiring.do(t, http.MethodGet, "/api/v1/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("idle-expired session = %d, want 401", status)
	}
	absClient := newAPIClient(t, srv.URL)
	absClient.login(t, "dba-b", "dba-b-pass-1")
	// Keep touching the session every 20 minutes until the 8 hour cap.
	for i := 0; i < 24; i++ {
		now = now.Add(20 * time.Minute)
		status, _, _ := absClient.do(t, http.MethodGet, "/api/v1/me", nil, nil)
		if status == http.StatusUnauthorized {
			break
		}
	}
	if status, _, _ := absClient.do(t, http.MethodGet, "/api/v1/me", nil, nil); status != http.StatusUnauthorized {
		t.Fatalf("absolute-expired session = %d, want 401", status)
	}
}

type roleState struct {
	name    string
	version int64
}

func roleRow(t *testing.T, db *sql.DB, target databaseTarget, roleID string) roleState {
	t.Helper()
	var st roleState
	query := store.Rebind(target.Driver, `SELECT name, auth_version FROM role WHERE id = ?`)
	if err := db.QueryRowContext(context.Background(), query, roleID).Scan(&st.name, &st.version); err != nil {
		t.Fatalf("read role row: %v", err)
	}
	return st
}

func assertContainsAll(t *testing.T, label string, got []string, want []string) {
	t.Helper()
	set := map[string]bool{}
	for _, a := range got {
		set[a] = true
	}
	for _, w := range want {
		if !set[w] {
			t.Errorf("%s missing %q (got %v)", label, w, got)
		}
	}
}

func assertContainsNone(t *testing.T, label string, got []string, forbidden []string) {
	t.Helper()
	set := map[string]bool{}
	for _, a := range got {
		set[a] = true
	}
	for _, f := range forbidden {
		if set[f] {
			t.Errorf("%s unexpectedly contains %q", label, f)
		}
	}
}

func sessionCookieValue(t *testing.T, c *apiClient, base string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, base+"/", nil)
	if err != nil {
		t.Fatalf("cookie request: %v", err)
	}
	for _, ck := range c.http.Jar.Cookies(req.URL) {
		if ck.Name == "dux_session" {
			return ck.Value
		}
	}
	t.Fatalf("session cookie not found in jar")
	return ""
}

func subjectFromDB(t *testing.T, db *sql.DB, driver store.Driver, accountID, username, role string) access.Subject {
	t.Helper()
	grants, err := store.ListGrantsByAccount(context.Background(), db, driver, accountID)
	if err != nil {
		t.Fatalf("load grants for %s: %v", username, err)
	}
	sub := access.Subject{ID: accountID, Username: username, Role: role}
	for _, g := range grants {
		var exp *time.Time
		if g.ExpiresAt != nil {
			v := g.ExpiresAt.UTC()
			exp = &v
		}
		sub.Grants = append(sub.Grants, access.Grant{
			Action: g.Action, ProjectID: g.ProjectID, IDC: g.IDCID, TargetID: g.TargetID, ExpiresAt: exp,
		})
	}
	return sub
}
