package master

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"dux/internal/domain/access"
	"dux/internal/domain/asset"
	"dux/internal/master/controller"
	"dux/internal/store"
)

type reconcileRequest struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
	Version  int64  `json:"version"`
}

func (s *CandidateService) reconcileResponse(c *gin.Context, status int, instanceID, decision, newInstanceID string, bindingVersion int64) {
	data := gin.H{
		"instance_id": instanceID,
		"decision":    decision,
	}
	if newInstanceID != "" {
		data["new_instance_id"] = newInstanceID
	}
	if bindingVersion > 0 {
		data["binding_version"] = bindingVersion
	}
	RespondOK(c, status, data)
}

// ReconcileInstance handles POST /api/v1/instances/{id}/reconcile. It accepts
// an isolated instance after human review:
//   - same_instance restores the existing binding ID with a bumped binding
//     version (old samples stay rejected);
//   - replacement retires the old binding (retaining history) and creates a new
//     instance ID that does not inherit the old target authorization.
func (s *CandidateService) ReconcileInstance(c *gin.Context) {
	subject, ok := currentSubject(c)
	if !ok {
		RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return
	}
	idemKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if idemKey == "" || len(idemKey) > 128 {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "Idempotency-Key header is required (1-128 characters)", map[string]string{"Idempotency-Key": "required"}, false)
		return
	}
	var req reconcileRequest
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid reconcile request", map[string]string{"decision": "same_instance|replacement"}, false)
		return
	}
	req.Decision = strings.ToLower(strings.TrimSpace(req.Decision))
	if req.Decision != "same_instance" && req.Decision != "replacement" {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "decision must be same_instance or replacement", map[string]string{"decision": "same_instance|replacement"}, false)
		return
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if len(req.Reason) > 500 {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "reason is too long", map[string]string{"reason": "max 500"}, false)
		return
	}
	if req.Reason == "" {
		if req.Decision == "replacement" {
			req.Reason = "confirmed_replacement"
		} else {
			req.Reason = "confirmed_same_instance"
		}
	}
	if req.Version <= 0 {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "version is required", map[string]string{"version": "required"}, false)
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	db := currentDB(c)
	if db == nil {
		dbUnavailable(c)
		return
	}
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	driver := s.DB.Driver()
	in, err := store.GetInstance(ctx, db, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "instance not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	targets := []access.Target{
		{Kind: access.TargetInstance, ID: in.ID, IDC: in.IDCID, ProjectID: in.ProjectID},
		{Kind: access.TargetCluster, ID: in.ClusterID, IDC: in.IDCID, ProjectID: in.ProjectID},
		{Kind: access.TargetHost, ID: in.HostID, IDC: in.IDCID, ProjectID: in.ProjectID},
	}
	if err := s.Auth.AuthorizeTargets(c, access.ActionInstanceReconcile, targets); err != nil {
		s.Auth.RespondPolicyError(c, err, true)
		return
	}
	reqDigest := sha256Hex("instance.reconcile\n" + in.ID + "\n" + req.Decision + "\n" + req.Reason + "\n" + strconvFormat(req.Version))
	if existing, err := store.FindRequestDedup(ctx, db, driver, subject.ID, "instance.reconcile", idemKey); err == nil {
		if existing.RequestDigest != reqDigest {
			respondIdempotencyConflict(c)
			return
		}
		newID := ""
		targetID := in.ID
		if req.Decision == "replacement" {
			newID = existing.ResourceID
			targetID = newID
		}
		bv := int64(0)
		if target, gerr := store.GetInstance(ctx, db, driver, targetID); gerr == nil {
			bv = target.BindingVersion
		}
		s.reconcileResponse(c, http.StatusOK, in.ID, req.Decision, newID, bv)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		dbUnavailable(c)
		return
	}
	now := s.now()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		dbUnavailable(c)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if existing, err := store.FindRequestDedup(ctx, tx, driver, subject.ID, "instance.reconcile", idemKey); err == nil {
		if existing.RequestDigest != reqDigest {
			respondIdempotencyConflict(c)
			return
		}
		newID := ""
		if req.Decision == "replacement" {
			newID = existing.ResourceID
		}
		_ = tx.Rollback()
		s.reconcileResponse(c, http.StatusOK, in.ID, req.Decision, newID, 0)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		dbUnavailable(c)
		return
	}
	if _, err := store.GetClusterForUpdate(ctx, tx, driver, in.ClusterID); err != nil {
		dbUnavailable(c)
		return
	}
	locked, err := store.GetInstanceForUpdate(ctx, tx, driver, in.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "instance not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if locked.ManagementState != store.InstanceStateIsolated {
		RespondError(c, http.StatusConflict, "INVALID_STATE", "instance is not isolated", map[string]string{"management_state": locked.ManagementState}, false)
		return
	}
	if locked.BindingVersion != req.Version {
		RespondError(c, http.StatusConflict, "STALE_VERSION", "instance binding version is stale", map[string]string{"version": strconvFormat(locked.BindingVersion)}, false)
		return
	}
	var obs controller.IsolationEvidence
	if strings.TrimSpace(locked.IsolationObservation) != "" && json.Unmarshal([]byte(locked.IsolationObservation), &obs) != nil {
		RespondError(c, http.StatusConflict, "INVALID_STATE", "isolation evidence could not be verified", nil, false)
		return
	}
	// Reconciliation operates on the authorized source endpoint. A migration
	// requires discovery and confirmation in the destination's own scope.
	if locked.IsolationReason == "cross_host_migration" ||
		(obs.HostID != "" && obs.HostID != locked.HostID) ||
		(obs.IDCID != "" && obs.IDCID != locked.IDCID) ||
		(obs.Port != 0 && obs.Port != locked.Port) {
		RespondError(c, http.StatusConflict, "MIGRATION_REQUIRES_ONBOARDING", "the destination must be discovered and confirmed separately", nil, false)
		return
	}
	if req.Decision == "replacement" && !hasSameEndpointEvidence(locked, obs) {
		RespondError(c, http.StatusConflict, "INVALID_STATE", "replacement evidence does not establish the current endpoint", nil, false)
		return
	}
	observationJSON := locked.IsolationObservation
	if observationJSON == "" {
		observationJSON = "{}"
	}
	oldVersion := locked.BindingVersion
	if req.Decision == "same_instance" {
		role := normalizeRoleString(obs.Role)
		if role == "" || role == "unknown" {
			role = locked.ObservedRole
		}
		if role == "" {
			role = locked.Role
		}
		version := obs.Version
		if version == "" {
			version = locked.ObservedVersion
		}
		dataDir := obs.DataDir
		if dataDir == "" {
			dataDir = locked.ObservedDataDir
		}
		nodeID := obs.NodeID
		if nodeID == "" {
			nodeID = locked.ObservedNodeID
		}
		processStart := obs.ProcessStartTime
		if processStart == "" {
			processStart = locked.ObservedProcessStartTime
		}
		newVersion, err := store.RestoreInstance(ctx, tx, driver, locked.ID, req.Reason, observationJSON, role, version, dataDir, nodeID, processStart, now, now)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				RespondError(c, http.StatusConflict, "INVALID_STATE", "instance state changed during review", nil, false)
				return
			}
			dbUnavailable(c)
			return
		}
		if err := store.InsertRequestDedup(ctx, tx, driver, &store.RequestDedup{
			ActorID: subject.ID, Operation: "instance.reconcile", IdemKey: idemKey, RequestDigest: reqDigest,
			ResourceType: "instance", ResourceID: locked.ID, CreatedAt: now,
		}); err != nil {
			_ = tx.Rollback()
			if errors.Is(err, store.ErrConflict) {
				if existing, ferr := store.FindRequestDedup(ctx, db, driver, subject.ID, "instance.reconcile", idemKey); ferr == nil {
					if existing.RequestDigest != reqDigest {
						respondIdempotencyConflict(c)
						return
					}
					s.reconcileResponse(c, http.StatusOK, locked.ID, req.Decision, "", 0)
					return
				}
			}
			dbUnavailable(c)
			return
		}
		if err := store.CreateBindingHistory(ctx, tx, driver, &store.BindingHistory{
			InstanceID: locked.ID, ClusterID: locked.ClusterID, OldVersion: oldVersion, NewVersion: newVersion,
			Action: "restore_same_instance", Reason: req.Reason, ChangedBy: subject.ID,
			ObservationJSON: observationJSON, CreatedAt: now,
		}); err != nil {
			dbUnavailable(c)
			return
		}
		if err := store.InsertAuditEvent(ctx, tx, driver, &store.AuditEvent{
			RequestID: RequestID(c), ActorID: subject.ID, ActorName: subject.Username,
			Action: auditActionInstanceReconcile, TargetID: locked.ID, TargetType: "instance",
			IDC: locked.IDCID, ProjectID: locked.ProjectID, Result: store.AuditSuccess, OccurredAt: now,
		}); err != nil {
			dbUnavailable(c)
			return
		}
		if err := tx.Commit(); err != nil {
			dbUnavailable(c)
			return
		}
		s.reconcileResponse(c, http.StatusOK, locked.ID, "same_instance", "", newVersion)
		return
	}
	// Replacement: retire old, release its endpoint/port, create a new instance
	// ID with observed identity fields and bind it.
	oldNewVersion, err := store.RetireInstance(ctx, tx, driver, locked.ID, "identity_replaced", now)
	if err != nil {
		dbUnavailable(c)
		return
	}
	if err := store.ReleaseEndpointBinding(ctx, tx, driver, store.OwnerKindInstance, locked.ID, "identity_replaced", now); err != nil {
		dbUnavailable(c)
		return
	}
	if err := store.ReleasePortClaimByOwner(ctx, tx, driver, store.OwnerKindInstance, locked.ID); err != nil {
		dbUnavailable(c)
		return
	}
	newEngine := locked.Engine
	if e := strings.ToLower(strings.TrimSpace(obs.Engine)); e != "" && e != "unknown" {
		newEngine = e
	}
	newVersion := locked.Version
	if obs.Version != "" {
		newVersion = obs.Version
	}
	newRole := normalizeRoleString(obs.Role)
	if newRole == "" || newRole == "unknown" {
		newRole = locked.ObservedRole
	}
	if newRole == "" {
		newRole = locked.Role
	}
	newDataDir := locked.DataDir
	if obs.DataDir != "" {
		newDataDir = obs.DataDir
	}
	newNodeID := locked.NodeID
	if obs.NodeID != "" {
		newNodeID = obs.NodeID
	}
	newProcessStart := obs.ProcessStartTime
	newInstance := &store.Instance{
		ProjectID: locked.ProjectID, IDCID: locked.IDCID, ClusterID: locked.ClusterID, ShardID: locked.ShardID,
		HostID: locked.HostID, Port: locked.Port, Engine: newEngine, Version: newVersion, Role: newRole,
		NodeID: newNodeID, ProcessStartTime: newProcessStart, DataDir: newDataDir, ManagementState: store.InstanceStateActive, BindingVersion: 1,
		ObservedRole: newRole, ObservedVersion: newVersion, ObservedDataDir: newDataDir, ObservedNodeID: newNodeID,
		ObservedProcessStartTime: newProcessStart, ObservedAt: &now, CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateInstance(ctx, tx, driver, newInstance); err != nil {
		dbUnavailable(c)
		return
	}
	if err := store.CreateEndpointBinding(ctx, tx, driver, &store.EndpointBinding{
		OwnerKind: store.OwnerKindInstance, OwnerID: newInstance.ID, HostID: newInstance.HostID, Port: newInstance.Port,
		BindingVersion: 1, Status: store.BindingStatusActive, CreatedAt: now,
	}); err != nil {
		if errors.Is(err, store.ErrConflict) {
			RespondError(c, http.StatusConflict, "BINDING_CONFLICT", "endpoint binding already exists", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if err := store.ClaimPort(ctx, tx, driver, &store.PortClaim{
		HostID: newInstance.HostID, Port: newInstance.Port, OwnerKind: store.OwnerKindInstance, OwnerID: newInstance.ID,
		BindingVersion: 1, ClaimedAt: now,
	}); err != nil {
		if errors.Is(err, store.ErrConflict) {
			RespondError(c, http.StatusConflict, "BINDING_CONFLICT", "host port is bound to another endpoint", map[string]string{"host_id": newInstance.HostID}, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if _, err := store.BumpClusterBindingVersion(ctx, tx, driver, locked.ClusterID, now); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusConflict, "INVALID_STATE", "cluster no longer exists", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if err := store.CreateBindingHistory(ctx, tx, driver, &store.BindingHistory{
		InstanceID: locked.ID, ClusterID: locked.ClusterID, OldVersion: oldVersion, NewVersion: oldNewVersion,
		Action: "retired_replacement", Reason: req.Reason, ChangedBy: subject.ID,
		ObservationJSON: observationJSON, CreatedAt: now,
	}); err != nil {
		dbUnavailable(c)
		return
	}
	newObsJSON, _ := json.Marshal(obs)
	if err := store.CreateBindingHistory(ctx, tx, driver, &store.BindingHistory{
		InstanceID: newInstance.ID, ClusterID: locked.ClusterID, OldVersion: 0, NewVersion: 1,
		Action: "replacement_created", Reason: req.Reason, ChangedBy: subject.ID,
		ObservationJSON: string(newObsJSON), CreatedAt: now,
	}); err != nil {
		dbUnavailable(c)
		return
	}
	if err := store.InsertRequestDedup(ctx, tx, driver, &store.RequestDedup{
		ActorID: subject.ID, Operation: "instance.reconcile", IdemKey: idemKey, RequestDigest: reqDigest,
		ResourceType: "instance", ResourceID: newInstance.ID, CreatedAt: now,
	}); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, store.ErrConflict) {
			if existing, ferr := store.FindRequestDedup(ctx, db, driver, subject.ID, "instance.reconcile", idemKey); ferr == nil {
				if existing.RequestDigest != reqDigest {
					respondIdempotencyConflict(c)
					return
				}
				s.reconcileResponse(c, http.StatusOK, locked.ID, "replacement", existing.ResourceID, 1)
				return
			}
		}
		dbUnavailable(c)
		return
	}
	if err := store.InsertAuditEvent(ctx, tx, driver, &store.AuditEvent{
		RequestID: RequestID(c), ActorID: subject.ID, ActorName: subject.Username,
		Action: auditActionInstanceReconcile, TargetID: locked.ID, TargetType: "instance",
		IDC: locked.IDCID, ProjectID: locked.ProjectID, Result: store.AuditSuccess, OccurredAt: now,
	}); err != nil {
		dbUnavailable(c)
		return
	}
	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	s.reconcileResponse(c, http.StatusOK, locked.ID, "replacement", newInstance.ID, 1)
}

func hasSameEndpointEvidence(in *store.Instance, obs controller.IsolationEvidence) bool {
	if obs.Completeness != asset.CompletenessComplete || obs.Port != in.Port {
		return false
	}
	if obs.HostID != "" || obs.IDCID != "" {
		return obs.HostID == in.HostID && obs.IDCID == in.IDCID
	}
	// Older rows omitted the host and IDC from their JSON. These reasons
	// could only be recorded by the prior controller's same-endpoint path.
	switch in.IsolationReason {
	case "engine_changed", "data_dir_changed", "data_dir_missing", "cluster_membership_changed",
		"node_id_changed", "persistent_id_missing", "process_generation_changed", "missing_persistent_identity_evidence":
		return true
	default:
		return false
	}
}

func strconvFormat(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [24]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
