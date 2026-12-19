package asset

import (
	"strings"
	"testing"
	"time"
)

func hostMap(entries ...HostInfo) map[string]HostInfo {
	out := map[string]HostInfo{}
	for _, h := range entries {
		out[h.HostID] = h
	}
	return out
}

func completeObs(o Observation, host HostInfo) Observation {
	o.HostID = host.HostID
	o.HostName = host.HostName
	o.IDCID = host.IDCID
	if o.Completeness == "" {
		o.Completeness = CompletenessComplete
	}
	if o.Endpoint == "" && o.ProbeAddr != "" {
		o.Endpoint = o.ProbeAddr
	}
	if o.ProbeAddr == "" {
		o.ProbeAddr = o.Endpoint
	}
	if o.ObservedAt.IsZero() {
		o.ObservedAt = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	}
	return o
}

func hasBlockingCode(c Candidate, code string) bool {
	for _, cf := range c.BlockingConflicts() {
		if cf.Code == code {
			return true
		}
	}
	return false
}

func TestBuildStandaloneAndNoUnfoundedMerge(t *testing.T) {
	h1 := HostInfo{HostID: "h1", HostName: "host-1", IDCID: "idc-a"}
	h2 := HostInfo{HostID: "h2", HostName: "host-2", IDCID: "idc-a"}
	in := BuildInput{
		RunID: "run-1", ProjectID: "p1",
		Hosts: hostMap(h1, h2),
		Observations: []Observation{
			completeObs(Observation{Endpoint: "10.0.0.1:6379", Port: 6379, Engine: "redis", Version: "7.2.4", Role: "master"}, h1),
			completeObs(Observation{Endpoint: "10.0.0.2:6379", Port: 6379, Engine: "redis", Version: "7.2.4", Role: "master"}, h2),
		},
	}
	cands := BuildCandidates(in)
	if len(cands) != 2 {
		t.Fatalf("candidates = %d, want 2 (must not merge by port/version): %+v", len(cands), cands)
	}
	for _, c := range cands {
		if c.Topology != TopologyStandalone || len(c.BlockingConflicts()) != 0 {
			t.Fatalf("standalone candidate = %+v", c)
		}
		if !hasConflictCode(c, ConflictStandaloneDeclaration) {
			t.Fatalf("standalone declaration warning missing: %+v", c.Conflicts)
		}
		if c.PrimaryIDCID != "idc-a" || c.ProjectID != "p1" || c.SnapshotDigest == "" || c.Key == "" {
			t.Fatalf("standalone metadata = %+v", c)
		}
	}
}

func TestBuildReplicationBidirectionalAndConflicts(t *testing.T) {
	h1 := HostInfo{HostID: "h1", HostName: "host-1", IDCID: "idc-a"}
	h2 := HostInfo{HostID: "h2", HostName: "host-2", IDCID: "idc-a"}
	master := completeObs(Observation{
		Endpoint: "10.0.0.1:6379", Port: 6379, Engine: "valkey", Version: "8.0.1", Role: "master",
		ReplicaAddrs: []string{"10.0.0.2:6379"},
	}, h1)
	replica := completeObs(Observation{
		Endpoint: "10.0.0.2:6379", Port: 6379, Engine: "valkey", Version: "8.0.1", Role: "replica",
		MasterAddr: "10.0.0.1:6379",
	}, h2)
	in := BuildInput{RunID: "run-r", ProjectID: "p1", Hosts: hostMap(h1, h2), Observations: []Observation{master, replica}}
	cands := BuildCandidates(in)
	if len(cands) != 1 {
		t.Fatalf("replication candidates = %d: %+v", len(cands), cands)
	}
	c := cands[0]
	if c.Topology != TopologyReplication || c.Engine != "valkey" || len(c.Members) != 2 || len(c.BlockingConflicts()) != 0 {
		t.Fatalf("replication candidate = %+v", c)
	}
	if c.Members[0].Role != "master" || c.Members[1].Role != "replica" || c.Members[1].MasterEndpoint != "10.0.0.1:6379" {
		t.Fatalf("replication members = %+v", c.Members)
	}

	// Missing replica listed by master must block.
	masterMissing := master
	masterMissing.ReplicaAddrs = []string{"10.0.0.2:6379", "10.0.0.3:6379"}
	cands = BuildCandidates(BuildInput{RunID: "run-r2", ProjectID: "p1", Hosts: hostMap(h1, h2), Observations: []Observation{masterMissing, replica}})
	if len(cands) != 1 || !hasBlockingCode(cands[0], ConflictMissingMembers) || len(cands[0].MissingMembers) != 1 {
		t.Fatalf("missing replica candidate = %+v", cands)
	}

	// One-way replication evidence must block.
	replicaNoAck := replica
	masterNoReplicaView := master
	masterNoReplicaView.ReplicaAddrs = nil
	cands = BuildCandidates(BuildInput{RunID: "run-r3", ProjectID: "p1", Hosts: hostMap(h1, h2), Observations: []Observation{masterNoReplicaView, replicaNoAck}})
	if len(cands) != 1 {
		t.Fatalf("one-way candidates = %d", len(cands))
	}
	// replica points at master but master omitted replica entirely: the edge
	// exists and must yield a blocking inconsistency.
	if !hasBlockingCode(cands[0], ConflictReplicationInconsistent) {
		t.Fatalf("one-way replication not blocked: %+v", cands[0].Conflicts)
	}

	// Cross IDC must block.
	h2b := HostInfo{HostID: "h2", HostName: "host-2", IDCID: "idc-b"}
	replicaB := completeObs(Observation{
		Endpoint: "10.0.0.2:6379", Port: 6379, Engine: "valkey", Version: "8.0.1", Role: "replica", MasterAddr: "10.0.0.1:6379",
	}, h2b)
	cands = BuildCandidates(BuildInput{RunID: "run-r4", ProjectID: "p1", Hosts: hostMap(h1, h2b), Observations: []Observation{master, replicaB}})
	if len(cands) != 1 || !hasBlockingCode(cands[0], ConflictCrossIDC) {
		t.Fatalf("cross IDC candidate = %+v", cands)
	}

	// Same-host master/replica is a non-blocking warning.
	hSame := hostMap(HostInfo{HostID: "h1", HostName: "host-1", IDCID: "idc-a"})
	masterSame := completeObs(Observation{Endpoint: "10.0.0.1:6379", Port: 6379, Engine: "redis", Version: "7.2.4", Role: "master", ReplicaAddrs: []string{"10.0.0.1:6380"}}, HostInfo{HostID: "h1", HostName: "host-1", IDCID: "idc-a"})
	replicaSame := completeObs(Observation{Endpoint: "10.0.0.1:6380", Port: 6380, Engine: "redis", Version: "7.2.4", Role: "replica", MasterAddr: "10.0.0.1:6379"}, HostInfo{HostID: "h1", HostName: "host-1", IDCID: "idc-a"})
	_ = hSame
	cands = BuildCandidates(BuildInput{RunID: "run-r5", ProjectID: "p1", Hosts: hostMap(HostInfo{HostID: "h1", IDCID: "idc-a"}), Observations: []Observation{masterSame, replicaSame}})
	if len(cands) != 1 || len(cands[0].BlockingConflicts()) != 0 || !hasConflictCode(cands[0], ConflictSameHost) {
		t.Fatalf("same host candidate = %+v", cands)
	}
}

func clusterNodesFor(addrs []string, slots [][]SlotRange, migrating bool) []ClusterNode {
	nodes := make([]ClusterNode, 0, len(addrs))
	for i, addr := range addrs {
		nodes = append(nodes, ClusterNode{
			NodeID: "node-" + string(rune('a'+i)), Addr: addr, Role: RoleMaster,
			LinkState: "connected", Slots: slots[i], Migrating: migrating && i == 0,
		})
	}
	return nodes
}

func clusterObservation(host HostInfo, nodeID string, addr string, selfSlots []SlotRange, nodes []ClusterNode) Observation {
	o := Observation{
		Endpoint: addr, ProbeAddr: addr, Port: 6379, Engine: "redis", Version: "7.2.4", Role: RoleMaster,
		ClusterEnabled: true, ClusterState: "ok", NodeID: nodeID, Slots: selfSlots, ClusterNodes: nodes,
		ClusterInfo: map[string]string{
			"cluster_state": "ok", "cluster_slots_assigned": "16384", "cluster_slots_ok": "16384",
			"cluster_slots_pfail": "0", "cluster_slots_fail": "0",
		},
	}
	return completeObs(o, host)
}

func TestBuildClusterSlotsHealthAndMembers(t *testing.T) {
	h1 := HostInfo{HostID: "h1", HostName: "n1", IDCID: "idc-a"}
	h2 := HostInfo{HostID: "h2", HostName: "n2", IDCID: "idc-a"}
	h3 := HostInfo{HostID: "h3", HostName: "n3", IDCID: "idc-a"}
	addrs := []string{"10.0.0.1:6379", "10.0.0.2:6379", "10.0.0.3:6379"}
	slots := [][]SlotRange{
		{{Start: 0, End: 5460}},
		{{Start: 5461, End: 10922}},
		{{Start: 10923, End: 16383}},
	}
	nodes := clusterNodesFor(addrs, slots, false)
	hosts := hostMap(h1, h2, h3)
	obs := []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], nodes),
		clusterObservation(h2, "node-b", addrs[1], slots[1], nodes),
		clusterObservation(h3, "node-c", addrs[2], slots[2], nodes),
	}
	in := BuildInput{RunID: "run-c", ProjectID: "p1", Hosts: hosts, Observations: obs}
	cands := BuildCandidates(in)
	if len(cands) != 1 {
		t.Fatalf("cluster candidates = %d: %+v", len(cands), cands)
	}
	c := cands[0]
	if c.Topology != TopologyCluster || len(c.Members) != 3 || len(c.BlockingConflicts()) != 0 {
		t.Fatalf("valid cluster candidate = %+v conflicts=%+v", c, c.Conflicts)
	}
	if len(c.SlotRanges) != 1 || c.SlotRanges[0].Start != 0 || c.SlotRanges[0].End != 16383 {
		t.Fatalf("slot ranges = %+v", c.SlotRanges)
	}
	if c.Members[0].NodeID != "node-a" || len(c.Members[0].Slots) != 1 || c.Members[0].Slots[0].End != 5460 {
		t.Fatalf("member slots = %+v", c.Members[0])
	}

	// Slot gap blocks.
	gapSlots := [][]SlotRange{
		{{Start: 0, End: 5460}},
		{{Start: 5461, End: 10922}},
		{{Start: 10924, End: 16383}},
	}
	gapNodes := clusterNodesFor(addrs, gapSlots, false)
	gapCands := BuildCandidates(BuildInput{RunID: "run-gap", ProjectID: "p1", Hosts: hosts, Observations: []Observation{
		clusterObservation(h1, "node-a", addrs[0], gapSlots[0], gapNodes),
		clusterObservation(h2, "node-b", addrs[1], gapSlots[1], gapNodes),
		clusterObservation(h3, "node-c", addrs[2], gapSlots[2], gapNodes),
	}})
	if len(gapCands) != 1 || !hasBlockingCode(gapCands[0], ConflictSlotGap) {
		t.Fatalf("slot gap candidate conflicts = %+v", gapCands[0].Conflicts)
	}

	// Slot overlap blocks.
	overlapSlots := [][]SlotRange{
		{{Start: 0, End: 6000}},
		{{Start: 5461, End: 10922}},
		{{Start: 10923, End: 16383}},
	}
	overlapNodes := clusterNodesFor(addrs, overlapSlots, false)
	overlapCands := BuildCandidates(BuildInput{RunID: "run-overlap", ProjectID: "p1", Hosts: hosts, Observations: []Observation{
		clusterObservation(h1, "node-a", addrs[0], overlapSlots[0], overlapNodes),
		clusterObservation(h2, "node-b", addrs[1], overlapSlots[1], overlapNodes),
		clusterObservation(h3, "node-c", addrs[2], overlapSlots[2], overlapNodes),
	}})
	if len(overlapCands) != 1 || !hasBlockingCode(overlapCands[0], ConflictSlotOverlap) {
		t.Fatalf("slot overlap candidate conflicts = %+v", overlapCands[0].Conflicts)
	}

	// Migrating slots block.
	migNodes := clusterNodesFor(addrs, slots, true)
	migCands := BuildCandidates(BuildInput{RunID: "run-mig", ProjectID: "p1", Hosts: hosts, Observations: []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], migNodes),
		clusterObservation(h2, "node-b", addrs[1], slots[1], migNodes),
		clusterObservation(h3, "node-c", addrs[2], slots[2], migNodes),
	}})
	if len(migCands) != 1 || !hasBlockingCode(migCands[0], ConflictSlotMigrating) {
		t.Fatalf("migrating candidate conflicts = %+v", migCands[0].Conflicts)
	}

	// Missing cluster member (fourth node in views) blocks.
	missingAddr := "10.0.0.4:6379"
	nodesWithMissing := append(append([]ClusterNode(nil), nodes...), ClusterNode{NodeID: "node-d", Addr: missingAddr, Role: RoleMaster, LinkState: "connected", Slots: []SlotRange{{Start: 7000, End: 7000}}})
	missingCands := BuildCandidates(BuildInput{RunID: "run-miss", ProjectID: "p1", Hosts: hosts, Observations: []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], nodesWithMissing),
		clusterObservation(h2, "node-b", addrs[1], slots[1], nodesWithMissing),
		clusterObservation(h3, "node-c", addrs[2], slots[2], nodesWithMissing),
	}})
	if len(missingCands) != 1 || !hasBlockingCode(missingCands[0], ConflictMissingMembers) || len(missingCands[0].MissingMembers) == 0 {
		t.Fatalf("missing member candidate = %+v", missingCands)
	}

	// Cross-IDC cluster blocks.
	h3b := HostInfo{HostID: "h3", HostName: "n3", IDCID: "idc-b"}
	candsCross := BuildCandidates(BuildInput{RunID: "run-x", ProjectID: "p1", Hosts: hostMap(h1, h2, h3b), Observations: []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], nodes),
		clusterObservation(h2, "node-b", addrs[1], slots[1], nodes),
		clusterObservation(h3b, "node-c", addrs[2], slots[2], nodes),
	}})
	if len(candsCross) != 1 || !hasBlockingCode(candsCross[0], ConflictCrossIDC) {
		t.Fatalf("cross-idc cluster = %+v", candsCross)
	}

	// Unhealthy cluster blocks (covered in TestBuildClusterUnhealthyAndReplicaRelations).
}

func (o Observation) withState(state string) Observation {
	o.ClusterState = state
	if o.ClusterInfo != nil {
		o.ClusterInfo = map[string]string{}
		for k, v := range o.ClusterInfo {
			o.ClusterInfo[k] = v
		}
		o.ClusterInfo["cluster_state"] = state
	}
	return o
}

func TestBuildClusterUnhealthyAndReplicaRelations(t *testing.T) {
	h1 := HostInfo{HostID: "h1", HostName: "n1", IDCID: "idc-a"}
	h2 := HostInfo{HostID: "h2", HostName: "n2", IDCID: "idc-a"}
	h3 := HostInfo{HostID: "h3", HostName: "n3", IDCID: "idc-a"}
	addrs := []string{"10.0.0.1:6379", "10.0.0.2:6379", "10.0.0.3:6379"}
	slots := [][]SlotRange{
		{{Start: 0, End: 5460}},
		{{Start: 5461, End: 10922}},
		{{Start: 10923, End: 16383}},
	}
	masters := clusterNodesFor(addrs, slots, false)
	// Add a replica of node-a directly observed on h3 is not enough; create a
	// fourth observed host with replica role.
	h4 := HostInfo{HostID: "h4", HostName: "n4", IDCID: "idc-a"}
	replicaAddr := "10.0.0.4:6379"
	nodesWithReplica := append(append([]ClusterNode(nil), masters...), ClusterNode{NodeID: "node-r", Addr: replicaAddr, Role: RoleReplica, MasterID: "node-a", LinkState: "connected"})
	hosts := hostMap(h1, h2, h3, h4)
	repObs := clusterObservation(h4, "node-r", replicaAddr, nil, nodesWithReplica)
	repObs.Role = RoleReplica
	obs := []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], nodesWithReplica),
		clusterObservation(h2, "node-b", addrs[1], slots[1], nodesWithReplica),
		clusterObservation(h3, "node-c", addrs[2], slots[2], nodesWithReplica),
		repObs,
	}
	cands := BuildCandidates(BuildInput{RunID: "run-cr", ProjectID: "p1", Hosts: hosts, Observations: obs})
	if len(cands) != 1 {
		t.Fatalf("cluster+replica candidates = %d: %+v", len(cands), cands)
	}
	c := cands[0]
	if len(c.Members) != 4 || len(c.BlockingConflicts()) != 0 {
		t.Fatalf("cluster+replica candidate = %+v conflicts=%+v", c, c.Conflicts)
	}
	foundReplica := false
	for _, m := range c.Members {
		if m.HostID == "h4" {
			foundReplica = true
			if m.Role != RoleReplica || m.MasterNodeID != "node-a" || m.MasterEndpoint != addrs[0] {
				t.Fatalf("replica member = %+v", m)
			}
		}
	}
	if !foundReplica {
		t.Fatalf("replica member missing: %+v", c.Members)
	}
	// Unhealthy cluster blocks.
	unhealthyObs := []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], masters).withState("fail"),
		clusterObservation(h2, "node-b", addrs[1], slots[1], masters),
		clusterObservation(h3, "node-c", addrs[2], slots[2], masters),
	}
	unhealthy := BuildCandidates(BuildInput{RunID: "run-u", ProjectID: "p1", Hosts: hostMap(h1, h2, h3), Observations: unhealthyObs})
	if len(unhealthy) != 1 || !hasBlockingCode(unhealthy[0], ConflictClusterUnhealthy) {
		t.Fatalf("unhealthy cluster = %+v", unhealthy)
	}
}

func TestProxyMatchingAndUnassociated(t *testing.T) {
	h1 := HostInfo{HostID: "h1", HostName: "n1", IDCID: "idc-a"}
	h2 := HostInfo{HostID: "h2", HostName: "n2", IDCID: "idc-a"}
	h3 := HostInfo{HostID: "h3", HostName: "n3", IDCID: "idc-a"}
	hp := HostInfo{HostID: "hp", HostName: "proxy-1", IDCID: "idc-a"}
	addrs := []string{"10.0.0.1:6379", "10.0.0.2:6379", "10.0.0.3:6379"}
	slots := [][]SlotRange{
		{{Start: 0, End: 5460}},
		{{Start: 5461, End: 10922}},
		{{Start: 10923, End: 16383}},
	}
	nodes := clusterNodesFor(addrs, slots, false)
	hosts := hostMap(h1, h2, h3, hp)
	base := []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], nodes),
		clusterObservation(h2, "node-b", addrs[1], slots[1], nodes),
		clusterObservation(h3, "node-c", addrs[2], slots[2], nodes),
	}
	proxy := completeObs(Observation{
		Endpoint: "10.0.0.10:8080", Port: 8080, Engine: "valkey-proxy", Version: "1.0.0", Role: RoleProxy,
		ProxyBackends: []string{"10.0.0.1:6379", "10.0.0.2:6379"},
	}, hp)
	cands := BuildCandidates(BuildInput{RunID: "run-p", ProjectID: "p1", Hosts: hosts, Observations: append(append([]Observation(nil), base...), proxy)})
	var cluster *Candidate
	for i := range cands {
		if cands[i].Topology == TopologyCluster {
			cluster = &cands[i]
		}
	}
	if cluster == nil || len(cluster.BlockingConflicts()) != 0 || len(cluster.Proxies) != 1 || cluster.Proxies[0].HostID != "hp" {
		t.Fatalf("cluster with matched proxy = %+v all=%+v", cluster, cands)
	}
	// Unknown backend keeps proxy unassociated and does not block backend.
	badProxy := completeObs(Observation{
		Endpoint: "10.0.0.11:8080", Port: 8080, Engine: "valkey-proxy", Version: "1.0.0", Role: RoleProxy,
		ProxyBackends: []string{"10.0.0.99:6379"},
	}, HostInfo{HostID: "hp2", IDCID: "idc-a"})
	hosts["hp2"] = HostInfo{HostID: "hp2", HostName: "proxy-2", IDCID: "idc-a"}
	cands = BuildCandidates(BuildInput{RunID: "run-p2", ProjectID: "p1", Hosts: hosts, Observations: append(append([]Observation(nil), base...), badProxy)})
	var proxyCand *Candidate
	for i := range cands {
		if cands[i].Topology == TopologyProxy {
			proxyCand = &cands[i]
		}
		if cands[i].Topology == TopologyCluster && len(cands[i].BlockingConflicts()) != 0 {
			t.Fatalf("unassociated proxy blocked backend: %+v", cands[i].Conflicts)
		}
	}
	if proxyCand == nil || !hasBlockingCode(*proxyCand, ConflictProxyUnassociated) {
		t.Fatalf("unassociated proxy candidate = %+v", cands)
	}
}

func TestBuildRecheckDiffAndMissingMembers(t *testing.T) {
	h1 := HostInfo{HostID: "h1", HostName: "n1", IDCID: "idc-a"}
	h2 := HostInfo{HostID: "h2", HostName: "n2", IDCID: "idc-a"}
	addrs := []string{"10.0.0.1:6379", "10.0.0.2:6379"}
	slots := [][]SlotRange{
		{{Start: 0, End: 8191}},
		{{Start: 8192, End: 16383}},
	}
	nodes := clusterNodesFor(addrs, slots, false)
	in := BuildInput{RunID: "run-1", ProjectID: "p1", Hosts: hostMap(h1, h2), Observations: []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], nodes),
		clusterObservation(h2, "node-b", addrs[1], slots[1], nodes),
	}}
	prev := BuildCandidates(in)[0]
	// Same topology recheck yields no changes.
	recheckIn := in
	recheckIn.RunID = "run-2"
	same, changed := BuildRecheck(prev, recheckIn)
	if changed || hasBlockingCode(same, ConflictReviewChanged) || len(same.BlockingConflicts()) != 0 {
		t.Fatalf("identical recheck changed=%v conflicts=%+v", changed, same.Conflicts)
	}
	// Role change during recheck marks REVIEW_CHANGED and blocks.
	changedObs := []Observation{
		clusterObservation(h1, "node-a", addrs[0], slots[0], nodes),
		clusterObservation(h2, "node-b", addrs[1], slots[1], nodes),
	}
	changedObs[1].Role = RoleReplica
	changedObs[1].ClusterNodes = []ClusterNode{
		{NodeID: "node-a", Addr: addrs[0], Role: RoleMaster, LinkState: "connected", Slots: slots[0]},
		{NodeID: "node-b", Addr: addrs[1], Role: RoleReplica, MasterID: "node-a", LinkState: "connected"},
	}
	recheckIn.Observations = changedObs
	updated, changed := BuildRecheck(prev, recheckIn)
	if !changed || !hasBlockingCode(updated, ConflictReviewChanged) && !hasBlockingCode(updated, ConflictClusterView) {
		t.Fatalf("changed recheck changed=%v conflicts=%+v", changed, updated.Conflicts)
	}
	// Empty recheck (all members missing) blocks.
	empty, changed := BuildRecheck(prev, BuildInput{RunID: "run-3", ProjectID: "p1", Hosts: hostMap(h1, h2), Observations: nil})
	if !changed || !hasBlockingCode(empty, ConflictMissingMembers) || len(empty.BlockingConflicts()) == 0 {
		t.Fatalf("empty recheck changed=%v conflicts=%+v", changed, empty.Conflicts)
	}
}

func TestCandidateIncompleteEvidenceAndDigest(t *testing.T) {
	h1 := HostInfo{HostID: "h1", HostName: "host-1", IDCID: "idc-a"}
	o := completeObs(Observation{
		Endpoint: "10.0.0.1:6379", Port: 6379, Engine: "redis", Version: "7.2.4", Role: RoleMaster,
		Completeness: CompletenessIncomplete, ErrorClass: ErrorUnreachable, Issues: []string{"probe_unreachable"},
	}, h1)
	c := BuildCandidates(BuildInput{RunID: "run", ProjectID: "p1", Hosts: hostMap(h1), Observations: []Observation{o}})
	if len(c) != 1 {
		t.Fatalf("candidates = %+v", c)
	}
	if !hasBlockingCode(c[0], ConflictIncompleteEvidence) || !hasBlockingCode(c[0], ConflictConfigIncomplete) {
		t.Fatalf("incomplete evidence conflicts = %+v", c[0].Conflicts)
	}
	if c[0].Members[0].ErrorClass != ErrorUnreachable {
		t.Fatalf("error class not preserved: %+v", c[0].Members[0])
	}
	d1 := c[0].Digest()
	o2 := o
	o2.Version = "7.4.0"
	c2 := BuildCandidates(BuildInput{RunID: "run", ProjectID: "p1", Hosts: hostMap(h1), Observations: []Observation{o2}})
	if c2[0].Digest() == d1 {
		t.Fatalf("digest did not change with version")
	}
	if !strings.HasPrefix(d1, "") || len(d1) != 64 {
		t.Fatalf("digest format = %q", d1)
	}
}
