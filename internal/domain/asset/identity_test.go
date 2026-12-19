package asset

import "testing"

func baseBinding() Binding {
	return Binding{
		InstanceID: "inst-1", HostID: "h1", Port: 6379, Engine: "redis", DataDir: "/data/redis",
		NodeID: "node-1", Role: RoleMaster, Topology: TopologyReplication, ClusterID: "c1",
		BindingVersion: 3, ManagementState: BindingStateActive,
	}
}

func TestCompareIdentityContinuity(t *testing.T) {
	old := baseBinding()
	// Persistent node id match keeps ID even without restart evidence.
	obs := Observation{HostID: "h1", Port: 6379, Engine: "redis", DataDir: "/data/redis/", NodeID: "node-1", Role: RoleMaster, Completeness: CompletenessComplete}
	if d := Compare(old, obs); d.Kind != DecisionKeep || !d.SameID || d.NewID {
		t.Fatalf("persistent id match = %+v", d)
	}
	// Role change master->replica keeps ID.
	obsRole := obs
	obsRole.Role = RoleReplica
	if d := Compare(old, obsRole); d.Kind != DecisionRoleChange || !d.SameID || !d.RoleChanged || d.NewID {
		t.Fatalf("role change = %+v", d)
	}
	// Explicit payload hints and unqualified ticks are not trusted.
	standalone := Binding{InstanceID: "i2", HostID: "h2", Port: 6380, Engine: "redis", DataDir: "/data/s", Role: RoleMaster, Topology: TopologyStandalone, ProcessStartTime: "12345"}
	obsStandalone := Observation{HostID: "h2", Port: 6380, Engine: "redis", DataDir: "/data/s", Role: RoleReplica, Completeness: CompletenessComplete, RestartEvidence: true, ProcessStartTime: "12345"}
	if d := Compare(standalone, obsStandalone); d.Kind != DecisionNeedsReview || !d.Isolate {
		t.Fatalf("unqualified process ticks = %+v", d)
	}
	standalone.ProcessStartTime = "boot:10000000-0000-4000-8000-000000000001:123:456"
	obsStandalone.ProcessStartTime = standalone.ProcessStartTime
	if d := Compare(standalone, obsStandalone); d.Kind != DecisionRoleChange || !d.SameID {
		t.Fatalf("same process changed role = %+v", d)
	}
	obsStandalone.ProcessStartTime = "boot:10000000-0000-4000-8000-000000000002:123:456"
	if d := Compare(standalone, obsStandalone); d.Kind != DecisionNeedsReview || !d.Isolate || d.Reason != "process_generation_changed" {
		t.Fatalf("same ticks on another boot = %+v", d)
	}

}

func TestCompareIdentityChangesRequireNewIDAndIsolation(t *testing.T) {
	old := baseBinding()
	base := Observation{HostID: "h1", Port: 6379, Engine: "redis", DataDir: "/data/redis", NodeID: "node-1", Role: RoleMaster, Completeness: CompletenessComplete}

	// Same-port replacement: node id changes.
	obs := base
	obs.NodeID = "node-2"
	if d := Compare(old, obs); d.Kind != DecisionReplace || !d.NewID || d.SameID || !d.Isolate {
		t.Fatalf("node id replacement = %+v", d)
	}
	// Engine changes.
	obs = base
	obs.Engine = "valkey"
	if d := Compare(old, obs); d.Kind != DecisionReplace || !d.NewID || !d.Isolate {
		t.Fatalf("engine replacement = %+v", d)
	}
	// Data dir changes.
	obs = base
	obs.DataDir = "/data/other"
	if d := Compare(old, obs); d.Kind != DecisionReplace || !d.NewID || !d.Isolate {
		t.Fatalf("data dir replacement = %+v", d)
	}
	// Cross-host migration.
	obs = base
	obs.HostID = "h9"
	if d := Compare(old, obs); d.Kind != DecisionMigrate || !d.NewID || d.SameID || !d.Isolate {
		t.Fatalf("migration = %+v", d)
	}
	// Cluster reassignment.
	clusterOld := Binding{InstanceID: "i3", HostID: "h3", Port: 6379, Engine: "redis", DataDir: "/data/c", NodeID: "node-a", Role: RoleMaster, Topology: TopologyCluster, ClusterKey: "cluster|node-a,node-b"}
	obsCluster := Observation{HostID: "h3", Port: 6379, Engine: "redis", DataDir: "/data/c", NodeID: "node-a", Role: RoleMaster, Completeness: CompletenessComplete, ClusterEnabled: true,
		ClusterNodes: []ClusterNode{{NodeID: "node-a", Role: RoleMaster}, {NodeID: "node-c", Role: RoleMaster}}}
	if d := Compare(clusterOld, obsCluster); d.Kind != DecisionClusterChanged || !d.NewID || d.SameID {
		t.Fatalf("cluster change = %+v", d)
	}
	// Standalone without persistent ID or restart evidence requires review.
	standalone := Binding{InstanceID: "i4", HostID: "h4", Port: 6379, Engine: "redis", DataDir: "/data/x", Role: RoleMaster, Topology: TopologyStandalone}
	obsS := Observation{HostID: "h4", Port: 6379, Engine: "redis", DataDir: "/data/x", Role: RoleMaster, Completeness: CompletenessComplete}
	if d := Compare(standalone, obsS); d.Kind != DecisionNeedsReview || !d.RequiresReview || !d.Isolate || d.SameID {
		t.Fatalf("standalone review = %+v", d)
	}
	// A role transition cannot stand in for missing process identity evidence.
	obsS.Role = RoleReplica
	if d := Compare(standalone, obsS); d.Kind != DecisionNeedsReview || !d.RequiresReview || !d.Isolate || d.SameID {
		t.Fatalf("unverified replacement with role change = %+v", d)
	}
}

func TestCompareMissingObservationDoesNotDeleteOrRemap(t *testing.T) {
	old := baseBinding()
	for _, obs := range []Observation{
		{HostID: "h1", Port: 6379, Engine: "redis", Completeness: CompletenessIncomplete, ErrorClass: ErrorUnreachable},
		{HostID: "h1", Port: 6379, Engine: "redis", Completeness: CompletenessComplete, ErrorClass: ErrorACLDenied},
	} {
		if d := Compare(old, obs); d.Kind != DecisionUnavailable || !d.SameID || d.NewID || d.Isolate {
			t.Fatalf("unavailable observation = %+v", d)
		}
	}
}

func TestObservationClusterKeyStableAcrossRoleChange(t *testing.T) {
	obs := Observation{ClusterEnabled: true, NodeID: "n1", ClusterNodes: []ClusterNode{
		{NodeID: "n1", Role: RoleMaster}, {NodeID: "n2", Role: RoleReplica},
	}}
	k1 := ObservationClusterKey(obs)
	obs.ClusterNodes[1].Role = RoleMaster
	obs.ClusterNodes[1].MasterID = ""
	if k2 := ObservationClusterKey(obs); k1 != k2 || k1 == "" {
		t.Fatalf("cluster key changed across role change: %q vs %q", k1, k2)
	}
	nonCluster := Observation{Engine: "redis", NodeID: "n1", Role: RoleMaster}
	if k := ObservationClusterKey(nonCluster); k != "" {
		t.Fatalf("non-cluster key = %q", k)
	}
}
