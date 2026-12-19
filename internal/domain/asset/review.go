package asset

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Review sentinel errors.
var (
	ErrStaleReview      = errors.New("asset: review snapshot is stale or expired")
	ErrReviewRequired   = errors.New("asset: review is required before confirmation")
	ErrReviewPending    = errors.New("asset: review is still pending")
	ErrValidationFailed = errors.New("asset: candidate validation failed")
)

// ValidationError is a structured confirmation validation failure. Code maps
// to the REST error code (STALE_REVIEW, REVIEW_REQUIRED, REVIEW_PENDING,
// MEMBER_MISMATCH, TOPOLOGY_MISMATCH, VALIDATION_FAILED, INVALID_ARGUMENT).
type ValidationError struct {
	Code      string
	Message   string
	Fields    map[string]string
	Conflicts []Conflict
	Err       error
}

func (e *ValidationError) Error() string { return e.Message }

// Unwrap exposes the sentinel error for errors.Is checks.
func (e *ValidationError) Unwrap() error { return e.Err }

// Snapshot is the candidate review state submitted for confirmation.
type Snapshot struct {
	Candidate        Candidate
	CurrentVersion   int64
	RequestedVersion int64
	ReviewStatus     string
	ReviewExpiresAt  *time.Time
	Name             string
	Topology         string
	ExpectedMembers  []string
}

func validationErr(code, message, sentinel string, fields map[string]string, conflicts []Conflict) error {
	ve := &ValidationError{Code: code, Message: message, Fields: fields, Conflicts: conflicts}
	switch sentinel {
	case "stale":
		ve.Err = ErrStaleReview
	case "required":
		ve.Err = ErrReviewRequired
	case "pending":
		ve.Err = ErrReviewPending
	case "validation":
		ve.Err = ErrValidationFailed
	}
	return ve
}

// Review status values mirrored from the store to keep the domain pure.
const (
	ReviewStatusPassed  = "passed"
	ReviewStatusPending = "pending"
	ReviewStatusFailed  = "failed"
	ReviewStatusChanged = "changed"
)

// ValidateReview enforces the S06 confirmation rules against a reviewed
// snapshot and the supplied clock. It never mutates the snapshot.
func ValidateReview(snapshot Snapshot, now time.Time) error {
	name := strings.TrimSpace(snapshot.Name)
	if name == "" || len(name) > 128 {
		return validationErr("INVALID_ARGUMENT", "name is required (1-128 characters)", "", map[string]string{"name": "required"}, nil)
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return validationErr("INVALID_ARGUMENT", "name contains control characters", "", map[string]string{"name": "invalid"}, nil)
		}
	}
	if snapshot.RequestedVersion <= 0 || snapshot.RequestedVersion != snapshot.CurrentVersion {
		return validationErr("STALE_REVIEW", "candidate version is stale; recheck required", "stale", map[string]string{"version": "stale"}, nil)
	}
	switch snapshot.ReviewStatus {
	case "":
		return validationErr("REVIEW_REQUIRED", "candidate must be rechecked before confirmation", "required", map[string]string{"review": "required"}, nil)
	case ReviewStatusPending:
		return validationErr("REVIEW_PENDING", "candidate recheck is still running", "pending", nil, nil)
	case ReviewStatusPassed:
		// ok
	case ReviewStatusChanged:
		return validationErr("REVIEW_REQUIRED", "topology changed during review; rescan required", "required", map[string]string{"review": "changed"}, nil)
	default:
		return validationErr("REVIEW_REQUIRED", "candidate review did not pass; rescan required", "required", map[string]string{"review": snapshot.ReviewStatus}, nil)
	}
	if snapshot.ReviewExpiresAt == nil {
		return validationErr("REVIEW_REQUIRED", "candidate review has no validity window", "required", map[string]string{"review": "required"}, nil)
	}
	if !now.Before(*snapshot.ReviewExpiresAt) {
		return validationErr("STALE_REVIEW", "review snapshot has expired; recheck required", "stale", map[string]string{"review": "expired"}, nil)
	}
	c := snapshot.Candidate
	if blocking := c.BlockingConflicts(); len(blocking) > 0 {
		codes := make([]string, 0, len(blocking))
		seen := map[string]bool{}
		for _, cf := range blocking {
			if !seen[cf.Code] {
				seen[cf.Code] = true
				codes = append(codes, cf.Code)
			}
		}
		sort.Strings(codes)
		return validationErr("VALIDATION_FAILED", "candidate has blocking conflicts: "+strings.Join(codes, ","), "validation",
			map[string]string{"conflicts": strings.Join(codes, ",")}, blocking)
	}
	topology := strings.ToLower(strings.TrimSpace(snapshot.Topology))
	if topology != c.Topology {
		return validationErr("TOPOLOGY_MISMATCH", "requested topology does not match candidate topology", "validation",
			map[string]string{"topology": "expected " + c.Topology}, nil)
	}
	if len(c.Members) == 0 {
		return validationErr("VALIDATION_FAILED", "candidate has no members", "validation", map[string]string{"members": "empty"}, nil)
	}
	expected := make([]string, 0, len(snapshot.ExpectedMembers))
	seenExp := map[string]bool{}
	for _, raw := range snapshot.ExpectedMembers {
		item := strings.TrimSpace(raw)
		if item == "" {
			return validationErr("VALIDATION_FAILED", "expected_members contains an empty entry", "validation", map[string]string{"expected_members": "invalid"}, nil)
		}
		if seenExp[item] {
			return validationErr("VALIDATION_FAILED", "expected_members contains duplicates", "validation", map[string]string{"expected_members": "duplicate"}, nil)
		}
		seenExp[item] = true
		expected = append(expected, item)
	}
	if len(expected) == 0 {
		return validationErr("MEMBER_MISMATCH", "expected_members is required and must list every member", "validation", map[string]string{"expected_members": "required"}, nil)
	}
	sort.Strings(expected)
	actual := MemberIdentities(c.Members)
	if strings.Join(expected, ",") != strings.Join(actual, ",") {
		return validationErr("MEMBER_MISMATCH", "expected_members does not match candidate members", "validation",
			map[string]string{"expected_members": "must equal candidate members"}, nil)
	}
	// Every member must be directly observed and complete.
	nodeIDs := map[string]bool{}
	for _, m := range c.Members {
		if !m.Observed || m.Completeness != CompletenessComplete {
			return validationErr("VALIDATION_FAILED", "all members must be directly observed with complete evidence", "validation",
				map[string]string{"members": "incomplete member " + m.Identity()}, nil)
		}
		if m.Engine == "" || m.Engine == "unknown" {
			return validationErr("VALIDATION_FAILED", "member engine is unknown", "validation",
				map[string]string{"members": "unknown engine " + m.Identity()}, nil)
		}
		if strings.HasPrefix(m.Engine, "valkey-proxy") && topology != TopologyProxy {
			return validationErr("VALIDATION_FAILED", "proxy cannot be confirmed as a backend cluster", "validation",
				map[string]string{"members": "proxy member " + m.Identity()}, nil)
		}
		if m.NodeID != "" {
			if nodeIDs[m.NodeID] {
				return validationErr("VALIDATION_FAILED", "duplicate node identity among members", "validation",
					map[string]string{"members": "duplicate node_id " + m.NodeID}, nil)
			}
			nodeIDs[m.NodeID] = true
		}
	}
	switch topology {
	case TopologyStandalone:
		if len(c.Members) != 1 {
			return validationErr("VALIDATION_FAILED", "standalone topology must have exactly one member", "validation",
				map[string]string{"topology": "standalone requires one member"}, nil)
		}
		role := c.Members[0].Role
		if role != RoleMaster && role != RoleStandalone && role != RoleUnknown {
			return validationErr("VALIDATION_FAILED", "standalone member role is inconsistent", "validation",
				map[string]string{"topology": "unexpected role " + role}, nil)
		}
		if role == RoleUnknown {
			return validationErr("VALIDATION_FAILED", "standalone member requires probe role evidence", "validation",
				map[string]string{"topology": "role unknown"}, nil)
		}
	case TopologyReplication:
		if len(c.Members) < 2 {
			return validationErr("VALIDATION_FAILED", "replication topology requires a master and at least one replica", "validation",
				map[string]string{"topology": "members"}, nil)
		}
		masters, replicas := 0, 0
		for _, m := range c.Members {
			switch m.Role {
			case RoleMaster:
				masters++
			case RoleReplica:
				replicas++
				if m.MasterEndpoint == "" && m.MasterNodeID == "" {
					return validationErr("VALIDATION_FAILED", "replica lacks master replication evidence", "validation",
						map[string]string{"topology": "replication evidence"}, nil)
				}
			default:
				return validationErr("VALIDATION_FAILED", "replication member has unknown role", "validation",
					map[string]string{"topology": "role"}, nil)
			}
		}
		if masters != 1 || replicas < 1 {
			return validationErr("VALIDATION_FAILED", "replication topology requires exactly one master and at least one replica", "validation",
				map[string]string{"topology": "master/replica"}, nil)
		}
	case TopologyCluster:
		masters := 0
		for _, m := range c.Members {
			if m.NodeID == "" {
				return validationErr("VALIDATION_FAILED", "cluster members require persistent node identities", "validation",
					map[string]string{"members": "missing node_id"}, nil)
			}
			switch m.Role {
			case RoleMaster:
				masters++
			case RoleReplica:
				if m.MasterNodeID == "" {
					return validationErr("VALIDATION_FAILED", "cluster replica lacks master identity", "validation",
						map[string]string{"members": "replica master"}, nil)
				}
			default:
				return validationErr("VALIDATION_FAILED", "cluster member has unknown role", "validation",
					map[string]string{"members": "role"}, nil)
			}
		}
		if masters == 0 {
			return validationErr("VALIDATION_FAILED", "cluster requires at least one master", "validation",
				map[string]string{"topology": "no master"}, nil)
		}
		if !slotsCoverAll(c.SlotRanges) {
			return validationErr("VALIDATION_FAILED", "cluster slots must cover 0-16383 without gaps or overlaps", "validation",
				map[string]string{"slot_ranges": "must cover 0-16383"}, nil)
		}
	case TopologyProxy:
		return validationErr("VALIDATION_FAILED", "proxy groups are confirmed through a native cluster", "validation",
			map[string]string{"topology": "proxy"}, nil)
	default:
		return validationErr("VALIDATION_FAILED", "unsupported topology", "validation",
			map[string]string{"topology": "unknown"}, nil)
	}
	return nil
}

func slotsCoverAll(ranges []SlotRange) bool {
	if len(ranges) == 0 {
		return false
	}
	cp := append([]SlotRange(nil), ranges...)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].Start != cp[j].Start {
			return cp[i].Start < cp[j].Start
		}
		return cp[i].End < cp[j].End
	})
	cursor := 0
	for _, r := range cp {
		if r.Start < 0 || r.End > 16383 || r.Start > r.End {
			return false
		}
		if r.Start > cursor {
			return false
		}
		if r.Start < cursor {
			return false
		}
		cursor = r.End + 1
	}
	return cursor == 16384
}

// ConflictCodes returns a stable sorted list of blocking conflict codes.
func (c Candidate) BlockingConflictCodes() []string {
	var out []string
	seen := map[string]bool{}
	for _, cf := range c.Conflicts {
		if cf.Blocking && !seen[cf.Code] {
			seen[cf.Code] = true
			out = append(out, cf.Code)
		}
	}
	sort.Strings(out)
	return out
}

// FormatReviewSummary is a redacted diagnostic helper.
func FormatReviewSummary(c Candidate) string {
	return fmt.Sprintf("%s/%s members=%d conflicts=%d", c.Engine, c.Topology, len(c.Members), len(c.Conflicts))
}
