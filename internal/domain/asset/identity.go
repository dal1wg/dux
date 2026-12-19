package asset

import (
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// Identity decision kinds.
const (
	DecisionKeep           = "keep"
	DecisionRoleChange     = "role_change"
	DecisionReplace        = "replace"
	DecisionMigrate        = "migrate"
	DecisionClusterChanged = "cluster_changed"
	DecisionNeedsReview    = "needs_review"
	DecisionUnavailable    = "unavailable"
)

// Binding management states mirrored from persistence.
const (
	BindingStateActive   = "active"
	BindingStateIsolated = "isolated"
	BindingStateRetired  = "retired"
)

// Binding is the confirmed identity of an instance as persisted.
type Binding struct {
	InstanceID       string
	HostID           string
	Port             int
	Engine           string
	DataDir          string
	NodeID           string
	Role             string
	Topology         string
	ClusterID        string
	ClusterKey       string
	ProcessStartTime string
	BindingVersion   int64
	ManagementState  string
	ObservedAt       string
}

// Decision is the identity comparison outcome for one observation.
type Decision struct {
	Kind           string   `json:"kind"`
	SameID         bool     `json:"same_id"`
	NewID          bool     `json:"new_id"`
	RequiresReview bool     `json:"requires_review"`
	Isolate        bool     `json:"isolate"`
	RoleChanged    bool     `json:"role_changed"`
	Reason         string   `json:"reason"`
	Details        []string `json:"details,omitempty"`
}

// Compare compares a confirmed binding with a new observation and decides
// whether the instance identity continues, changes to a new ID, requires
// manual review or is temporarily unavailable (missing/expired observation).
//
// Rules (S07):
//   - matching persistent node ID or the same qualified process identity keeps
//     the instance ID when the endpoint and other identity fields agree;
//   - a master/replica role change keeps the ID after verifying continuity;
//   - same-port replacement (engine/data dir/node id changed), cross-host
//     migration or cluster reassignment creates a new ID and isolates the old
//     binding until reviewed;
//   - a changed process without a persistent node ID requires manual review;
//   - missing/unreachable observations never delete or remap the binding.
func Compare(old Binding, obs Observation) Decision {
	if obs.ErrorClass != "" || obs.Completeness == CompletenessIncomplete {
		return Decision{Kind: DecisionUnavailable, SameID: true, Reason: "observation_unavailable"}
	}
	if obs.HostID != "" && old.HostID != "" && obs.HostID != old.HostID {
		return Decision{Kind: DecisionMigrate, NewID: true, Isolate: true, RequiresReview: true,
			Reason: "cross_host_migration", Details: []string{"host changed " + old.HostID + "->" + obs.HostID}}
	}
	if obs.Port != 0 && old.Port != 0 && obs.Port != old.Port {
		return Decision{Kind: DecisionReplace, NewID: true, Isolate: true,
			Reason: "port_changed", Details: []string{"port changed"}}
	}
	oldEngine := normalizeEngine(old.Engine)
	obsEngine := normalizeEngine(obs.Engine)
	if oldEngine != "" && obsEngine != "" && oldEngine != "unknown" && obsEngine != "unknown" && oldEngine != obsEngine {
		return Decision{Kind: DecisionReplace, NewID: true, Isolate: true,
			Reason: "engine_changed", Details: []string{"engine changed " + oldEngine + "->" + obsEngine}}
	}
	oldDir := normalizeDataDir(old.DataDir)
	obsDir := normalizeDataDir(obs.DataDir)
	if oldDir != "" && obsDir != "" && oldDir != obsDir {
		return Decision{Kind: DecisionReplace, NewID: true, Isolate: true,
			Reason: "data_dir_changed", Details: []string{"data_dir changed"}}
	}
	if oldDir != "" && obsDir == "" {
		return Decision{Kind: DecisionNeedsReview, RequiresReview: true, Isolate: true, Reason: "data_dir_missing"}
	}
	// Cluster reassignment or topology change.
	obsCluster := isClusterObservation(obs)
	oldCluster := old.Topology == TopologyCluster || strings.HasPrefix(old.ClusterKey, "cluster|")
	if obsCluster && !oldCluster {
		return Decision{Kind: DecisionClusterChanged, NewID: true, Isolate: true, RequiresReview: true,
			Reason: "cluster_membership_changed", Details: []string{"instance joined a cluster"}}
	}
	if oldCluster && !obsCluster {
		return Decision{Kind: DecisionReplace, NewID: true, Isolate: true, RequiresReview: true,
			Reason: "cluster_membership_changed", Details: []string{"cluster evidence disappeared"}}
	}
	obsKey := ObservationClusterKey(obs)
	if old.ClusterKey != "" && obsKey != "" && old.ClusterKey != obsKey {
		return Decision{Kind: DecisionClusterChanged, NewID: true, Isolate: true, RequiresReview: true,
			Reason: "cluster_membership_changed", Details: []string{"cluster identity changed"}}
	}
	// Persistent node identity.
	if old.NodeID != "" && obs.NodeID != "" && old.NodeID != obs.NodeID {
		return Decision{Kind: DecisionReplace, NewID: true, Isolate: true, RequiresReview: true,
			Reason: "node_id_changed", Details: []string{"node_id changed"}}
	}
	if old.NodeID != "" && obs.NodeID == "" {
		return Decision{Kind: DecisionNeedsReview, RequiresReview: true, Isolate: true,
			Reason: "persistent_id_missing"}
	}
	oldRole := normalizeRole(old.Role)
	obsRole := normalizeRole(obs.Role)
	roleChanged := oldRole != "" && obsRole != "" && oldRole != RoleUnknown && obsRole != RoleUnknown && oldRole != obsRole
	// A role change is only safe after establishing process continuity. Role
	// alone cannot distinguish a failover from an unverified replacement.
	identityReason := ""
	if old.NodeID != "" && obs.NodeID == old.NodeID {
		identityReason = "persistent_id_match"
	} else if ValidProcessIdentity(old.ProcessStartTime) && ValidProcessIdentity(obs.ProcessStartTime) {
		if old.ProcessStartTime != obs.ProcessStartTime {
			return Decision{Kind: DecisionNeedsReview, RequiresReview: true, Isolate: true, Reason: "process_generation_changed"}
		}
		identityReason = "same_process"
	}

	if identityReason == "" {
		// Stable fields match, but no persistent identifier or restart evidence is
		// available: require human review instead of silently inheriting the ID.
		return Decision{Kind: DecisionNeedsReview, RequiresReview: true, Isolate: true,
			Reason: "missing_persistent_identity_evidence"}
	}
	if roleChanged {
		return Decision{Kind: DecisionRoleChange, SameID: true, RoleChanged: true,
			Reason: "role_change", Details: []string{"role " + oldRole + "->" + obsRole}}
	}
	return Decision{Kind: DecisionKeep, SameID: true, Reason: identityReason}
}

// ValidProcessIdentity accepts a live Redis/Valkey run ID or a process start
// qualified by Linux boot ID and PID. Legacy boot-relative ticks are ambiguous.
func ValidProcessIdentity(value string) bool {
	parts := strings.Split(value, ":")
	if len(parts) == 2 && parts[0] == "run" && len(parts[1]) == 40 {
		_, err := hex.DecodeString(parts[1])
		return err == nil
	}
	if len(parts) != 4 || parts[0] != "boot" {
		return false
	}
	bootID, err := uuid.Parse(parts[1])
	if err != nil || bootID == uuid.Nil || bootID.String() != parts[1] {
		return false
	}
	pid, pidErr := strconv.ParseUint(parts[2], 10, 32)
	tick, tickErr := strconv.ParseUint(parts[3], 10, 64)
	return pidErr == nil && pid > 0 && tickErr == nil && tick > 0
}

// ObservationClusterKey derives a stable cluster membership key from an
// observation's direct cluster evidence. It is empty for non-cluster instances.
func ObservationClusterKey(obs Observation) string {
	if !isClusterObservation(obs) {
		return ""
	}
	var ids []string
	seen := map[string]bool{}
	for _, n := range obs.ClusterNodes {
		id := n.NodeID
		if id == "" {
			id = n.Addr
		}
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 && obs.NodeID != "" {
		ids = append(ids, obs.NodeID)
	}
	if len(ids) == 0 {
		return ""
	}
	sortStrings(ids)
	out := "cluster|" + strings.Join(ids, ",")
	if len(out) > 255 {
		out = out[:255]
	}
	return out
}

func sortStrings(in []string) {
	for i := 1; i < len(in); i++ {
		for j := i; j > 0 && in[j] < in[j-1]; j-- {
			in[j], in[j-1] = in[j-1], in[j]
		}
	}
}
