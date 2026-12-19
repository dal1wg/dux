package asset

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestValidateReviewStandalone(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	expires := now.Add(5 * time.Minute)
	member := Member{HostID: "h1", IDCID: "idc-a", Endpoint: "10.0.0.1:6379", Port: 6379, Engine: "redis", Version: "7.2.4", Role: RoleMaster, Completeness: CompletenessComplete, Observed: true}
	c := Candidate{Engine: "redis", Topology: TopologyStandalone, Members: []Member{member}}
	snap := Snapshot{
		Candidate: c, CurrentVersion: 3, RequestedVersion: 3,
		ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires,
		Name: "cache-a", Topology: TopologyStandalone, ExpectedMembers: []string{"h1:6379"},
	}
	if err := ValidateReview(snap, now); err != nil {
		t.Fatalf("valid standalone rejected: %v", err)
	}
	// Explicit expected_members is required.
	bad := snap
	bad.ExpectedMembers = nil
	if err := ValidateReview(bad, now); err == nil {
		t.Fatalf("standalone without expected_members accepted")
	} else {
		ve := err.(*ValidationError)
		if ve.Code != "MEMBER_MISMATCH" {
			t.Fatalf("code = %s", ve.Code)
		}
	}
	// Wrong expected member list fails.
	bad = snap
	bad.ExpectedMembers = []string{"h1:6380"}
	if err := ValidateReview(bad, now); err == nil || !strings.Contains(err.Error(), "expected_members") {
		t.Fatalf("wrong expected members err = %v", err)
	}
	// Wrong topology fails.
	bad = snap
	bad.Topology = TopologyCluster
	if err := ValidateReview(bad, now); err == nil {
		t.Fatalf("wrong topology accepted")
	}
	// Invalid name fails.
	bad = snap
	bad.Name = "bad\nname"
	if err := ValidateReview(bad, now); err == nil {
		t.Fatalf("control char name accepted")
	}
}

func TestValidateReviewStalenessAndReviewStates(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	expires := now.Add(5 * time.Minute)
	member := Member{HostID: "h1", IDCID: "idc-a", Endpoint: "10.0.0.1:6379", Port: 6379, Engine: "redis", Role: RoleMaster, Completeness: CompletenessComplete, Observed: true}
	c := Candidate{Engine: "redis", Topology: TopologyStandalone, Members: []Member{member}}
	base := Snapshot{Candidate: c, CurrentVersion: 4, RequestedVersion: 4, ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires, Name: "cache-a", Topology: TopologyStandalone, ExpectedMembers: []string{"h1:6379"}}

	// Version mismatch -> STALE_REVIEW.
	bad := base
	bad.RequestedVersion = 3
	err := ValidateReview(bad, now)
	if err == nil || !errors.Is(err, ErrStaleReview) || err.(*ValidationError).Code != "STALE_REVIEW" {
		t.Fatalf("stale version err = %v", err)
	}
	// Exactly at expiry -> stale (5 minutes).
	if err := ValidateReview(base, expires); err == nil || !errors.Is(err, ErrStaleReview) {
		t.Fatalf("expired review err = %v", err)
	}
	// One microsecond before expiry -> ok.
	if err := ValidateReview(base, expires.Add(-time.Microsecond)); err != nil {
		t.Fatalf("unexpired review rejected: %v", err)
	}
	// Not reviewed -> REVIEW_REQUIRED.
	bad = base
	bad.ReviewStatus = ""
	if err := ValidateReview(bad, now); err == nil || !errors.Is(err, ErrReviewRequired) {
		t.Fatalf("missing review err = %v", err)
	}
	// Pending -> REVIEW_PENDING.
	bad = base
	bad.ReviewStatus = ReviewStatusPending
	if err := ValidateReview(bad, now); err == nil || !errors.Is(err, ErrReviewPending) {
		t.Fatalf("pending review err = %v", err)
	}
	// Changed during review -> REVIEW_REQUIRED.
	bad = base
	bad.ReviewStatus = ReviewStatusChanged
	if err := ValidateReview(bad, now); err == nil || !errors.Is(err, ErrReviewRequired) {
		t.Fatalf("changed review err = %v", err)
	}
}

func TestValidateReviewClusterAndReplicationRules(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	expires := now.Add(5 * time.Minute)

	// Replication requires bidirectional evidence; builder encodes blocking
	// conflicts when evidence is one-way.
	m1 := Member{HostID: "h1", IDCID: "idc-a", Endpoint: "10.0.0.1:6379", Port: 6379, Engine: "valkey", Role: RoleMaster, Completeness: CompletenessComplete, Observed: true}
	m2 := Member{HostID: "h2", IDCID: "idc-a", Endpoint: "10.0.0.2:6379", Port: 6379, Engine: "valkey", Role: RoleReplica, MasterEndpoint: "10.0.0.1:6379", Completeness: CompletenessComplete, Observed: true}
	rep := Candidate{Engine: "valkey", Topology: TopologyReplication, Members: []Member{m1, m2}}
	if err := ValidateReview(Snapshot{Candidate: rep, CurrentVersion: 1, RequestedVersion: 1, ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires, Name: "rep-a", Topology: TopologyReplication, ExpectedMembers: []string{"h2:6379", "h1:6379"}}, now); err != nil {
		t.Fatalf("valid replication rejected: %v", err)
	}
	// Replication with blocking conflict (missing member) fails.
	repMissing := rep
	repMissing.Conflicts = []Conflict{{Code: ConflictMissingMembers, Message: "missing", Blocking: true}}
	if err := ValidateReview(Snapshot{Candidate: repMissing, CurrentVersion: 1, RequestedVersion: 1, ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires, Name: "rep-a", Topology: TopologyReplication, ExpectedMembers: []string{"h1:6379", "h2:6379"}}, now); err == nil || !errors.Is(err, ErrValidationFailed) {
		t.Fatalf("blocking conflict accepted: %v", err)
	}

	// Cluster: full 16384 slots required.
	master := Member{HostID: "h1", IDCID: "idc-a", Endpoint: "10.0.0.1:6379", Port: 6379, Engine: "redis", Role: RoleMaster, NodeID: "n1", Completeness: CompletenessComplete, Observed: true}
	cluster := Candidate{Engine: "redis", Topology: TopologyCluster, Members: []Member{master}, SlotRanges: []SlotRange{{Start: 0, End: 16383}}}
	if err := ValidateReview(Snapshot{Candidate: cluster, CurrentVersion: 2, RequestedVersion: 2, ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires, Name: "cluster-a", Topology: TopologyCluster, ExpectedMembers: []string{"h1:6379"}}, now); err != nil {
		t.Fatalf("valid cluster rejected: %v", err)
	}
	// Incomplete slots fail direct validation.
	clusterGap := cluster
	clusterGap.SlotRanges = []SlotRange{{Start: 0, End: 5460}, {Start: 5462, End: 16383}}
	if err := ValidateReview(Snapshot{Candidate: clusterGap, CurrentVersion: 2, RequestedVersion: 2, ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires, Name: "cluster-a", Topology: TopologyCluster, ExpectedMembers: []string{"h1:6379"}}, now); err == nil {
		t.Fatalf("slot gap accepted")
	}
	// Overlapping slots fail direct validation.
	clusterOverlap := cluster
	clusterOverlap.SlotRanges = []SlotRange{{Start: 0, End: 9000}, {Start: 9000, End: 16383}}
	if err := ValidateReview(Snapshot{Candidate: clusterOverlap, CurrentVersion: 2, RequestedVersion: 2, ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires, Name: "cluster-a", Topology: TopologyCluster, ExpectedMembers: []string{"h1:6379"}}, now); err == nil {
		t.Fatalf("slot overlap accepted")
	}
	// Cross-IDC candidate carries blocking conflict and cannot be confirmed.
	clusterConflict := cluster
	clusterConflict.Conflicts = []Conflict{{Code: ConflictCrossIDC, Message: "cross idc", Blocking: true}}
	if err := ValidateReview(Snapshot{Candidate: clusterConflict, CurrentVersion: 2, RequestedVersion: 2, ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires, Name: "cluster-a", Topology: TopologyCluster, ExpectedMembers: []string{"h1:6379"}}, now); err == nil {
		t.Fatalf("cross-IDC candidate accepted")
	}
	// Non-blocking warning (e.g. proxy unassociated or same host) does not block.
	clusterWarn := cluster
	clusterWarn.Conflicts = []Conflict{{Code: ConflictSameHost, Message: "same host", Blocking: false}, {Code: ConflictProxyUnassociated, Message: "proxy unknown", Blocking: false}}
	if err := ValidateReview(Snapshot{Candidate: clusterWarn, CurrentVersion: 2, RequestedVersion: 2, ReviewStatus: ReviewStatusPassed, ReviewExpiresAt: &expires, Name: "cluster-a", Topology: TopologyCluster, ExpectedMembers: []string{"h1:6379"}}, now); err != nil {
		t.Fatalf("non-blocking warnings blocked confirm: %v", err)
	}
}
