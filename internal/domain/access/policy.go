// Package access implements authorization policy decisions and password
// hashing for the control plane. It has no HTTP, SQL or dialect dependencies.
package access

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

// Built-in role names.
const (
	RoleAdmin    = "admin"
	RoleDBA      = "dba"
	RoleReadOnly = "readonly"
)

// Action names (REST v1 and internal operations).
const (
	ActionSystemStatusRead = "system.status.read"
	ActionAuditRead        = "audit.read"
	ActionRolesRead        = "roles.read"
	ActionRolesManage      = "roles.manage"

	ActionIDCRead   = "idc.read"
	ActionIDCManage = "idc.manage"

	ActionHostRead       = "host.read"
	ActionHostManage     = "host.manage"
	ActionHostApprove    = "host.approve"
	ActionHostCertManage = "host.cert.manage"
	ActionHostDisable    = "host.disable"

	ActionDiscoverySubmit = "discovery.submit"
	ActionDiscoveryRead   = "discovery.read"

	ActionCandidateRead    = "candidate.read"
	ActionCandidateRecheck = "candidate.recheck"
	ActionCandidateConfirm = "candidate.confirm"

	ActionClusterRead   = "cluster.read"
	ActionClusterDetach = "cluster.detach"

	ActionInstanceRead      = "instance.read"
	ActionInstanceReconcile = "instance.reconcile"

	ActionRunRead = "run.read"
)

// Target kinds used by policy targets.
const (
	TargetSystem       = "system"
	TargetIDC          = "idc"
	TargetHost         = "host"
	TargetDiscoveryRun = "discovery_run"
	TargetCandidate    = "candidate"
	TargetCluster      = "cluster"
	TargetInstance     = "instance"
	TargetRole         = "role"
	TargetProject      = "project"
)

// Authorization errors. Handlers map ErrForbidden to 403 and, for single
// resource reads, ErrOutOfScope to 404 to avoid leaking other scopes.
var (
	ErrForbidden   = errors.New("access: forbidden")
	ErrOutOfScope  = errors.New("access: target is outside the authorized scope")
)

// Grant binds an action to a scope. Empty fields are wildcards except TargetID
// which restricts a single resource. IDC "*" is also a wildcard.
type Grant struct {
	Action    string
	ProjectID string
	IDC       string
	TargetID  string
	ExpiresAt *time.Time
}

// Subject is an authenticated principal and its active grants.
type Subject struct {
	ID          string
	Username    string
	Role        string
	AuthVersion int64
	Grants      []Grant
}

// Target identifies a resource being authorized.
type Target struct {
	Kind      string
	ID        string
	ProjectID string
	IDC       string
}

// VisibilityClause is one disjunction restricting visible rows.
type VisibilityClause struct {
	IDC       string
	ProjectID string
	TargetID  string
}

// Visibility describes which audit/query rows a subject may see for an action.
type Visibility struct {
	Unrestricted bool
	Clauses      []VisibilityClause
}

// Policy evaluates authorization decisions against a clock.
type Policy struct {
	Now func() time.Time
}

// NewPolicy builds a policy with the supplied clock (time.Now when nil).
func NewPolicy(clock func() time.Time) *Policy {
	if clock == nil {
		clock = time.Now
	}
	return &Policy{Now: clock}
}

// DefaultPolicy uses the system clock.
func DefaultPolicy() *Policy { return NewPolicy(time.Now) }

func (p *Policy) now() time.Time {
	if p != nil && p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

var roleActionList = map[string][]string{
	RoleAdmin: {
		ActionSystemStatusRead,
		ActionAuditRead,
		ActionRolesRead,
		ActionRolesManage,
		ActionIDCRead,
		ActionIDCManage,
		ActionHostRead,
		ActionHostManage,
		ActionHostApprove,
		ActionHostCertManage,
		ActionHostDisable,
		ActionDiscoverySubmit,
		ActionDiscoveryRead,
		ActionCandidateRead,
		ActionCandidateRecheck,
		ActionCandidateConfirm,
		ActionClusterRead,
		ActionClusterDetach,
		ActionInstanceRead,
		ActionInstanceReconcile,
		ActionRunRead,
	},
	RoleDBA: {
		ActionAuditRead,
		ActionIDCRead,
		ActionHostRead,
		ActionDiscoverySubmit,
		ActionDiscoveryRead,
		ActionCandidateRead,
		ActionCandidateRecheck,
		ActionCandidateConfirm,
		ActionClusterRead,
		ActionClusterDetach,
		ActionInstanceRead,
		ActionInstanceReconcile,
		ActionRunRead,
	},
	RoleReadOnly: {
		ActionIDCRead,
		ActionHostRead,
		ActionDiscoveryRead,
		ActionCandidateRead,
		ActionClusterRead,
		ActionInstanceRead,
		ActionRunRead,
	},
}

var roleActionSet = func() map[string]map[string]struct{} {
	out := make(map[string]map[string]struct{}, len(roleActionList))
	for role, actions := range roleActionList {
		set := make(map[string]struct{}, len(actions))
		for _, a := range actions {
			set[a] = struct{}{}
		}
		out[role] = set
	}
	return out
}()

var allActions = func() map[string]struct{} {
	set := make(map[string]struct{})
	for _, actions := range roleActionList {
		for _, a := range actions {
			set[a] = struct{}{}
		}
	}
	return set
}()

// IsKnownAction reports whether an action is defined by the policy.
func IsKnownAction(action string) bool {
	_, ok := allActions[action]
	return ok
}

// IsKnownRole reports whether role is one of admin, dba, readonly.
func IsKnownRole(role string) bool {
	_, ok := roleActionList[role]
	return ok
}

// RoleActions returns the sorted effective role action list (without grants).
func RoleActions(role string) []string {
	list := roleActionList[role]
	if len(list) == 0 {
		return nil
	}
	out := append([]string(nil), list...)
	sort.Strings(out)
	return out
}

// RoleAllows reports whether a role caps a given action.
func RoleAllows(role, action string) bool {
	set, ok := roleActionSet[role]
	if !ok {
		return false
	}
	_, ok = set[action]
	return ok
}

// Active reports whether the grant has not expired at now.
func (g Grant) Active(now time.Time) bool {
	return g.ExpiresAt == nil || now.Before(*g.ExpiresAt)
}

// MatchesAction reports whether the grant covers the action.
func (g Grant) MatchesAction(action string) bool {
	return g.Action == "*" || g.Action == action
}

// MatchesTarget reports whether the grant covers target for an action at now.
func (g Grant) MatchesTarget(action string, t Target, now time.Time) bool {
	if !g.Active(now) || !g.MatchesAction(action) {
		return false
	}
	if g.ProjectID != "" && g.ProjectID != t.ProjectID {
		return false
	}
	if g.IDC != "" && g.IDC != "*" && g.IDC != t.IDC {
		return false
	}
	if g.TargetID != "" && g.TargetID != t.ID {
		return false
	}
	return true
}

// activeActionGrants returns non-expired grants matching action.
func activeActionGrants(subject Subject, action string, now time.Time) []Grant {
	var out []Grant
	for _, g := range subject.Grants {
		if g.Active(now) && g.MatchesAction(action) {
			out = append(out, g)
		}
	}
	return out
}

// Authorize checks that the subject's role permits the action and that every
// target is covered by at least one active grant. An empty target list checks
// only the role and that the subject has some grant for the action.
func (p *Policy) Authorize(subject Subject, action string, targets []Target) error {
	if !IsKnownAction(action) {
		return fmt.Errorf("%w: unknown action %q", ErrForbidden, action)
	}
	if !RoleAllows(subject.Role, action) {
		return fmt.Errorf("%w: role %q cannot perform %q", ErrForbidden, subject.Role, action)
	}
	now := p.now()
	grants := activeActionGrants(subject, action, now)
	if len(grants) == 0 {
		return fmt.Errorf("%w: no active grant for %q", ErrForbidden, action)
	}
	if len(targets) == 0 {
		return nil
	}
	for _, t := range targets {
		matched := false
		for _, g := range grants {
			if g.MatchesTarget(action, t, now) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("%w: %q not authorized for %s %q", ErrOutOfScope, action, t.Kind, t.ID)
		}
	}
	return nil
}

// SubjectActions returns the sorted actions the subject can currently attempt:
// allowed by role and covered by at least one active grant.
func SubjectActions(subject Subject) []string {
	return SubjectActionsAt(subject, time.Now())
}

// SubjectActionsAt is SubjectActions with an explicit clock.
func SubjectActionsAt(subject Subject, now time.Time) []string {
	if !IsKnownRole(subject.Role) {
		return nil
	}
	var out []string
	for _, action := range roleActionList[subject.Role] {
		if len(activeActionGrants(subject, action, now)) > 0 {
			out = append(out, action)
		}
	}
	sort.Strings(out)
	return out
}

// ActiveGrants returns a copy of non-expired grants in their original order.
func ActiveGrants(subject Subject, now time.Time) []Grant {
	var out []Grant
	for _, g := range subject.Grants {
		if g.Active(now) {
			out = append(out, g)
		}
	}
	return out
}

// VisibilityFor computes the row visibility for an action. A grant with no
// IDC, project or target restriction makes visibility unrestricted.
func VisibilityFor(subject Subject, action string, now time.Time) Visibility {
	var v Visibility
	for _, g := range subject.Grants {
		if !g.Active(now) || !g.MatchesAction(action) {
			continue
		}
		if g.ProjectID == "" && g.TargetID == "" && (g.IDC == "" || g.IDC == "*") {
			return Visibility{Unrestricted: true}
		}
		v.Clauses = append(v.Clauses, VisibilityClause{
			IDC:       g.IDC,
			ProjectID: g.ProjectID,
			TargetID:  g.TargetID,
		})
	}
	return v
}
