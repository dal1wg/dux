// Package controller implements periodic control-plane reconciliation. It
// compares observed hosts/instances with confirmed bindings, isolates identity
// conflicts and validates binding versions for late data.
package controller

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"dux/internal/domain/asset"
	"dux/internal/store"
)

// Binding validation errors.
var (
	ErrInstanceIsolated = errors.New("controller: instance is isolated due to an identity conflict")
	ErrInstanceRetired  = errors.New("controller: instance is retired")
	ErrStaleBinding     = errors.New("controller: binding version is stale")
)

// DBProvider resolves a healthy metadata database handle.
type DBProvider interface {
	Driver() store.Driver
	Resolve(ctx context.Context) (*sql.DB, error)
}

// Reconciler applies observations to confirmed bindings and exposes binding
// validation for late samples.
type Reconciler struct {
	DB DBProvider
}

// NewReconciler builds a Reconciler.
func NewReconciler(db DBProvider) *Reconciler {
	return &Reconciler{DB: db}
}

// IsolationEvidence records the server-authorized placement alongside the
// observation. The agent's observation payload cannot supply that placement.
type IsolationEvidence struct {
	asset.Observation
	HostID string `json:"host_id"`
	IDCID  string `json:"idc_id"`
}

// ApplyObservations updates matching bindings and isolates conflicting ones in
// the caller's transaction. It reports conflicts only at observed endpoints so
// candidate review does not disclose bindings outside the discovery scope.
func (r *Reconciler) ApplyObservations(ctx context.Context, tx *sql.Tx, driver store.Driver, recs []store.ObservationRecord, hosts map[string]*store.HostView, now time.Time) (bool, error) {
	active, err := store.ListActiveInstances(ctx, tx, driver)
	if err != nil {
		return false, err
	}
	byHostPort := map[string]*store.Instance{}
	byNodeID := map[string][]*store.Instance{}
	for i := range active {
		in := &active[i]
		byHostPort[hostPortKey(in.HostID, in.Port)] = in
		if in.NodeID != "" {
			byNodeID[in.NodeID] = append(byNodeID[in.NodeID], in)
		}
	}
	endpointConflict := false
	for _, rec := range recs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		hv := hosts[rec.HostID]
		if hv == nil || rec.Endpoint == "" || rec.Endpoint == "none" || rec.Port <= 0 {
			continue
		}
		var obs asset.Observation
		if err := json.Unmarshal([]byte(rec.PayloadJSON), &obs); err != nil || obs.ErrorClass != "" || obs.Completeness != asset.CompletenessComplete {
			continue
		}
		obs.HostID, obs.HostName, obs.IDCID, obs.Port = hv.ID, hv.Name, hv.IDCID, rec.Port
		// Order against the server receipt time instead of the agent's clock.
		obs.ObservedAt = rec.CreatedAt
		obs.ClusterKey = asset.ObservationClusterKey(obs)
		obs.RestartEvidence = false

		if match := byHostPort[hostPortKey(obs.HostID, obs.Port)]; match != nil {
			conflict, err := reconcileEndpoint(ctx, tx, driver, match.ID, obs, now)
			if err != nil {
				return false, err
			}
			endpointConflict = endpointConflict || conflict
		}
		for _, in := range byNodeID[obs.NodeID] {
			if (in.HostID == obs.HostID && in.IDCID == obs.IDCID) || !canApplyObservation(in, obs.ObservedAt) {
				continue
			}
			locked, err := store.GetInstanceForUpdate(ctx, tx, driver, in.ID)
			if err != nil {
				return false, err
			}
			if locked.NodeID == obs.NodeID && canApplyObservation(locked, obs.ObservedAt) {
				// The destination may be outside the source operator's scope. Store no
				// destination coordinates or payload in source binding history.
				if err := isolateInstance(ctx, tx, driver, locked, "cross_host_migration", "{}", now); err != nil {
					return false, err
				}
			}
		}
	}
	return endpointConflict, nil
}

func reconcileEndpoint(ctx context.Context, tx *sql.Tx, driver store.Driver, id string, obs asset.Observation, now time.Time) (bool, error) {
	in, err := store.GetInstanceForUpdate(ctx, tx, driver, id)
	if err != nil {
		return false, err
	}
	if in.ManagementState == store.InstanceStateIsolated {
		return true, nil
	}
	if in.IDCID != obs.IDCID || !canApplyObservation(in, obs.ObservedAt) {
		return false, nil
	}
	cluster, err := store.GetCluster(ctx, tx, driver, in.ClusterID)
	if err != nil {
		return false, err
	}
	decision := asset.Compare(asset.Binding{
		InstanceID: in.ID, HostID: in.HostID, Port: in.Port, Engine: in.Engine,
		DataDir: in.DataDir, NodeID: in.NodeID, ProcessStartTime: in.ProcessStartTime, Role: in.Role,
		ClusterID: in.ClusterID, BindingVersion: in.BindingVersion, ManagementState: in.ManagementState,
		Topology: cluster.Topology, ClusterKey: cluster.ClusterIdentity,
	}, obs)
	switch decision.Kind {
	case asset.DecisionKeep, asset.DecisionRoleChange:
		role := obs.Role
		if role == "" || role == asset.RoleUnknown {
			role = in.ObservedRole
		}
		return false, store.UpdateInstanceObserved(ctx, tx, driver, in.ID, role, obs.Version, obs.DataDir, obs.NodeID, obs.ProcessStartTime, obs.ObservedAt, now)
	case asset.DecisionReplace, asset.DecisionMigrate, asset.DecisionClusterChanged, asset.DecisionNeedsReview:
		payload, err := json.Marshal(IsolationEvidence{Observation: obs, HostID: obs.HostID, IDCID: obs.IDCID})
		if err != nil {
			return false, err
		}
		return true, isolateInstance(ctx, tx, driver, in, decision.Reason, string(payload), now)
	default:
		return false, nil
	}
}

func canApplyObservation(in *store.Instance, observedAt time.Time) bool {
	return in.ManagementState == store.InstanceStateActive && (in.ObservedAt == nil || observedAt.After(*in.ObservedAt))
}

func hostPortKey(hostID string, port int) string {
	return hostID + ":" + strconv.Itoa(port)
}

func isolateInstance(ctx context.Context, tx *sql.Tx, driver store.Driver, locked *store.Instance, reason, obsJSON string, now time.Time) error {
	oldVersion := locked.BindingVersion
	newVersion, err := store.IsolateInstance(ctx, tx, driver, locked.ID, reason, obsJSON, now)
	if err != nil {
		return err
	}
	if err := store.CreateBindingHistory(ctx, tx, driver, &store.BindingHistory{
		InstanceID: locked.ID, ClusterID: locked.ClusterID, OldVersion: oldVersion, NewVersion: newVersion,
		Action: "isolate", Reason: reason, ChangedBy: "system", ObservationJSON: obsJSON, CreatedAt: now,
	}); err != nil {
		return err
	}
	if err := store.InsertAuditEvent(ctx, tx, driver, &store.AuditEvent{
		RequestID: "system:reconcile", ActorID: "system", ActorName: "system",
		Action: "instance.isolate", TargetID: locked.ID, TargetType: "instance",
		IDC: locked.IDCID, ProjectID: locked.ProjectID, Result: store.AuditSuccess,
		ReasonCode: reason, OccurredAt: now,
	}); err != nil {
		return err
	}
	return nil
}

// ValidateBindingContext checks that an instance is active and the supplied
// binding version is current. Late samples carrying an old version or targeting
// an isolated/retired instance are rejected.
func (r *Reconciler) ValidateBindingContext(ctx context.Context, instanceID string, version int64) error {
	db, err := r.DB.Resolve(ctx)
	if err != nil {
		return err
	}
	in, err := store.GetInstance(ctx, db, r.DB.Driver(), instanceID)
	if err != nil {
		return err
	}
	switch in.ManagementState {
	case store.InstanceStateActive:
	case store.InstanceStateIsolated:
		return ErrInstanceIsolated
	case store.InstanceStateRetired:
		return ErrInstanceRetired
	default:
		return ErrInstanceIsolated
	}
	if in.BindingVersion != version {
		return ErrStaleBinding
	}
	return nil
}

// ValidateBinding is the context-free convenience form requested by the
// control-plane contract.
func (r *Reconciler) ValidateBinding(id string, version int64) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return r.ValidateBindingContext(ctx, id, version)
}
