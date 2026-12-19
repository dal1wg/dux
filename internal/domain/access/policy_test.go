package access

import (
	"errors"
	"testing"
	"time"
)

func fixedPolicy(at time.Time) *Policy {
	return NewPolicy(func() time.Time { return at })
}

func TestRoleActionMatrix(t *testing.T) {
	admin := RoleActions(RoleAdmin)
	dba := RoleActions(RoleDBA)
	readonly := RoleActions(RoleReadOnly)
	if len(admin) == 0 || len(dba) == 0 || len(readonly) == 0 {
		t.Fatalf("empty role actions: admin=%d dba=%d readonly=%d", len(admin), len(dba), len(readonly))
	}
	for _, a := range []string{ActionSystemStatusRead, ActionRolesManage, ActionHostApprove, ActionDiscoverySubmit} {
		if !RoleAllows(RoleAdmin, a) {
			t.Errorf("admin missing %s", a)
		}
	}
	if RoleAllows(RoleDBA, ActionHostApprove) || RoleAllows(RoleDBA, ActionRolesManage) || RoleAllows(RoleDBA, ActionSystemStatusRead) {
		t.Errorf("dba should not approve hosts, manage roles or read system status")
	}
	if !RoleAllows(RoleDBA, ActionDiscoverySubmit) || !RoleAllows(RoleDBA, ActionCandidateConfirm) {
		t.Errorf("dba should discover and confirm")
	}
	for _, a := range readonly {
		if a == ActionDiscoverySubmit || a == ActionCandidateConfirm || a == ActionHostApprove || a == ActionAuditRead {
			t.Errorf("readonly must not have %s", a)
		}
	}
	if !RoleAllows(RoleReadOnly, ActionClusterRead) || !RoleAllows(RoleReadOnly, ActionHostRead) {
		t.Errorf("readonly should read assets")
	}
	if RoleAllows("root", ActionIDCRead) || IsKnownRole("root") {
		t.Errorf("unknown role accepted")
	}
	if IsKnownAction("nope") {
		t.Errorf("unknown action accepted")
	}
}

func TestAuthorizeBatchRejectsNinePlusOne(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	p := fixedPolicy(now)
	subject := Subject{
		ID: "u1", Username: "dba", Role: RoleDBA,
		Grants: []Grant{{Action: ActionDiscoverySubmit, IDC: "idc-a"}},
	}
	var targets []Target
	for i := 0; i < 9; i++ {
		targets = append(targets, Target{Kind: TargetHost, ID: "host-a-" + string(rune('0'+i)), IDC: "idc-a"})
	}
	if err := p.Authorize(subject, ActionDiscoverySubmit, targets); err != nil {
		t.Fatalf("9 authorized targets rejected: %v", err)
	}
	mixed := append(append([]Target(nil), targets...), Target{Kind: TargetHost, ID: "host-b-1", IDC: "idc-b"})
	err := p.Authorize(subject, ActionDiscoverySubmit, mixed)
	if !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("9+1 mixed batch error = %v, want ErrOutOfScope", err)
	}
	// Direct cross-IDC access is denied too.
	if err := p.Authorize(subject, ActionDiscoverySubmit, []Target{{Kind: TargetHost, ID: "host-b-1", IDC: "idc-b"}}); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("cross-IDC error = %v, want ErrOutOfScope", err)
	}
}

func TestAuthorizeProjectVisibilityAndMixedTenancy(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	p := fixedPolicy(now)
	projSubject := Subject{
		ID: "u2", Username: "project-dba", Role: RoleDBA,
		Grants: []Grant{
			{Action: ActionClusterRead, ProjectID: "p1", IDC: "idc-a"},
			{Action: ActionHostRead, ProjectID: "p1", IDC: "idc-a"},
			{Action: ActionCandidateRead, ProjectID: "p1", IDC: "idc-a"},
		},
	}
	if err := p.Authorize(projSubject, ActionClusterRead, []Target{{Kind: TargetCluster, ID: "c1", ProjectID: "p1", IDC: "idc-a"}}); err != nil {
		t.Fatalf("own project cluster rejected: %v", err)
	}
	if err := p.Authorize(projSubject, ActionClusterRead, []Target{{Kind: TargetCluster, ID: "c2", ProjectID: "p2", IDC: "idc-a"}}); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("other project cluster error = %v, want ErrOutOfScope", err)
	}
	// Project-only identity cannot see mixed-tenant hosts or unassigned candidates.
	for _, tc := range []struct {
		action string
		target Target
	}{
		{ActionHostRead, Target{Kind: TargetHost, ID: "h1", IDC: "idc-a"}},
		{ActionCandidateRead, Target{Kind: TargetCandidate, ID: "k1", IDC: "idc-a"}},
		{ActionClusterRead, Target{Kind: TargetCluster, ID: "c3", IDC: "idc-a"}},
	} {
		if err := p.Authorize(projSubject, tc.action, []Target{tc.target}); !errors.Is(err, ErrOutOfScope) {
			t.Errorf("%s on project-less target error = %v, want ErrOutOfScope", tc.action, err)
		}
	}
	// Project grant with IDC restriction still limited by IDC.
	if err := p.Authorize(projSubject, ActionClusterRead, []Target{{Kind: TargetCluster, ID: "c4", ProjectID: "p1", IDC: "idc-b"}}); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("project cluster in wrong IDC error = %v, want ErrOutOfScope", err)
	}
}

func TestAuthorizeExpiryAndTargetScope(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	expired := now.Add(-time.Second)
	future := now.Add(time.Hour)
	p := fixedPolicy(now)

	subject := Subject{
		ID: "u3", Role: RoleReadOnly,
		Grants: []Grant{
			{Action: ActionClusterRead, IDC: "idc-a", ExpiresAt: &expired},
		},
	}
	if err := p.Authorize(subject, ActionClusterRead, []Target{{Kind: TargetCluster, ID: "c1", IDC: "idc-a"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expired-only grant error = %v, want ErrForbidden", err)
	}
	// Expiry exactly at now is expired.
	atNow := now
	subject.Grants = []Grant{{Action: ActionClusterRead, IDC: "idc-a", ExpiresAt: &atNow}}
	if err := p.Authorize(subject, ActionClusterRead, []Target{{Kind: TargetCluster, ID: "c1", IDC: "idc-a"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("grant expiring at now must be inactive, got %v", err)
	}
	subject.Grants = []Grant{{Action: ActionClusterRead, IDC: "idc-a", TargetID: "c9", ExpiresAt: &future}}
	if err := p.Authorize(subject, ActionClusterRead, []Target{{Kind: TargetCluster, ID: "c9", IDC: "idc-a"}}); err != nil {
		t.Fatalf("matching target grant rejected: %v", err)
	}
	if err := p.Authorize(subject, ActionClusterRead, []Target{{Kind: TargetCluster, ID: "c1", IDC: "idc-a"}}); !errors.Is(err, ErrOutOfScope) {
		t.Fatalf("wrong target error = %v, want ErrOutOfScope", err)
	}
}

func TestAuthorizeRoleCapsAndActionLevel(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	p := fixedPolicy(now)
	ro := Subject{ID: "u4", Role: RoleReadOnly, Grants: []Grant{{Action: "*", IDC: "*"}}}
	if err := p.Authorize(ro, ActionDiscoverySubmit, []Target{{Kind: TargetHost, ID: "h1", IDC: "idc-a"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("readonly discovery error = %v, want ErrForbidden", err)
	}
	admin := Subject{ID: "u5", Role: RoleAdmin, Grants: []Grant{{Action: "*", IDC: "*"}}}
	if err := p.Authorize(admin, ActionSystemStatusRead, nil); err != nil {
		t.Fatalf("admin status action-level rejected: %v", err)
	}
	if err := p.Authorize(admin, "unknown.action", nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unknown action error = %v, want ErrForbidden", err)
	}
	noGrant := Subject{ID: "u6", Role: RoleAdmin}
	if err := p.Authorize(noGrant, ActionSystemStatusRead, nil); !errors.Is(err, ErrForbidden) {
		t.Fatalf("no grant error = %v, want ErrForbidden", err)
	}
	unknownRole := Subject{ID: "u7", Role: "root", Grants: []Grant{{Action: "*"}}}
	if err := p.Authorize(unknownRole, ActionIDCRead, []Target{{Kind: TargetIDC, ID: "idc-a"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unknown role error = %v, want ErrForbidden", err)
	}
}

func TestSubjectActionsAndVisibility(t *testing.T) {
	now := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	subject := Subject{
		ID: "u8", Role: RoleDBA,
		Grants: []Grant{
			{Action: ActionDiscoverySubmit, IDC: "idc-a"},
			{Action: ActionClusterRead, ProjectID: "p1", IDC: "idc-a"},
		},
	}
	actions := SubjectActionsAt(subject, now)
	if len(actions) != 2 {
		t.Fatalf("actions = %v, want 2", actions)
	}
	// admin wildcard grant yields all admin actions except system/roles? all included.
	admin := Subject{Role: RoleAdmin, Grants: []Grant{{Action: "*", IDC: "*"}}}
	adminActions := SubjectActionsAt(admin, now)
	if len(adminActions) != len(RoleActions(RoleAdmin)) {
		t.Fatalf("admin actions = %d, want %d", len(adminActions), len(RoleActions(RoleAdmin)))
	}
	vis := VisibilityFor(admin, ActionAuditRead, now)
	if !vis.Unrestricted {
		t.Fatalf("admin audit visibility should be unrestricted: %+v", vis)
	}
	vis = VisibilityFor(subject, ActionAuditRead, now)
	if vis.Unrestricted || len(vis.Clauses) != 0 {
		t.Fatalf("dba without audit grant visibility = %+v", vis)
	}
	scoped := Subject{Role: RoleDBA, Grants: []Grant{{Action: ActionAuditRead, IDC: "idc-a"}, {Action: ActionAuditRead, ProjectID: "p1", IDC: "idc-b"}}}
	vis = VisibilityFor(scoped, ActionAuditRead, now)
	if vis.Unrestricted || len(vis.Clauses) != 2 || vis.Clauses[0].IDC != "idc-a" || vis.Clauses[1].ProjectID != "p1" {
		t.Fatalf("scoped visibility = %+v", vis)
	}
}
