package master

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"dux/internal/domain/access"
	"dux/internal/domain/asset"
	"dux/internal/domain/workflow"
	"dux/internal/store"
)

// Built-in discovery workflow identity.
const (
	BuiltinDiscoveryTemplateID = "11111111-1111-4111-8111-111111111111"
	BuiltinDiscoveryVersion    = 1
	DiscoveryActionKey         = "discover"
	DiscoveryOperation         = "discovery.submit"
	CandidateRecheckOperation  = "candidate.recheck"
	CandidateConfirmOperation  = "candidate.confirm"

	// Bounded lifetimes for read-only discovery and candidate recheck runs.
	// They are persisted as workflow_run.deadline_at so an offline host cannot
	// keep a run queued forever.
	DiscoveryRunTimeout = 5 * time.Minute
	RecheckRunTimeout   = 5 * time.Minute

	auditActionDiscoverySubmit   = "discovery.submit"
	auditActionCandidateRecheck  = "candidate.recheck"
	auditActionCandidateConfirm  = "candidate.confirm"
	auditActionClusterDetach     = "cluster.detach"
	auditActionProxyGroupDetach  = "proxy_group.detach"
	auditActionInstanceReconcile = "instance.reconcile"
)

// DiscoveryService submits read-only discovery runs and materializes
// observations/candidates from persisted results.
type DiscoveryService struct {
	DB             DBProvider
	Auth           *AuthService
	Runs           *RunService
	Clock          func() time.Time
	Logger         *slog.Logger
	OnObservations func(ctx context.Context, tx *sql.Tx, driver store.Driver, recs []store.ObservationRecord, hosts map[string]*store.HostView, now time.Time) (bool, error)
}

// NewDiscoveryService builds a DiscoveryService.
func NewDiscoveryService(db DBProvider, auth *AuthService, runs *RunService, clock func() time.Time, logger *slog.Logger) *DiscoveryService {
	if clock == nil {
		clock = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &DiscoveryService{DB: db, Auth: auth, Runs: runs, Clock: clock, Logger: logger}
}

func (s *DiscoveryService) now() time.Time {
	return s.Clock().UTC().Truncate(time.Microsecond)
}

// RegisterRoutes wires POST /api/v1/discoveries.
func (s *DiscoveryService) RegisterRoutes(r *gin.Engine) {
	r.POST("/api/v1/discoveries", s.Auth.Require(access.ActionDiscoverySubmit), s.Auth.requireDiscovery(access.ActionDiscoverySubmit), s.SubmitDiscovery)
}

func discoveryTemplateDefinition() string {
	return `{"version":1,"steps":[{"key":"discover","action":"discover","class":"read"}]}`
}

func (s *DiscoveryService) ensureTemplate(ctx context.Context, db store.DBTX, driver store.Driver, now time.Time) error {
	_, err := store.GetTemplate(ctx, db, driver, BuiltinDiscoveryTemplateID, BuiltinDiscoveryVersion)
	if err == nil {
		return nil
	}
	if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	err = store.CreateTemplate(ctx, db, driver, &store.WorkflowTemplate{
		ID:         BuiltinDiscoveryTemplateID,
		Version:    BuiltinDiscoveryVersion,
		Name:       "builtin.discover",
		Definition: discoveryTemplateDefinition(),
		CreatedAt:  now,
		UpdatedAt:  now,
	})
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrConflict) {
		_, getErr := store.GetTemplate(ctx, db, driver, BuiltinDiscoveryTemplateID, BuiltinDiscoveryVersion)
		return getErr
	}
	return err
}

type discoveryRequest struct {
	HostIDs []string `json:"host_ids"`
}

// canonicalDiscoveryParams builds an order-independent params JSON.
func canonicalDiscoveryParams(hostIDs []string) (string, error) {
	cp := append([]string(nil), hostIDs...)
	sort.Strings(cp)
	raw, err := json.Marshal(map[string]any{"host_ids": cp})
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

// SubmitDiscovery handles POST /api/v1/discoveries.
func (s *DiscoveryService) SubmitDiscovery(c *gin.Context) {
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
	var req discoveryRequest
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid discovery request", map[string]string{"host_ids": "must be an array of host ids"}, false)
		return
	}
	if len(req.HostIDs) == 0 || len(req.HostIDs) > 200 {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "host_ids must contain between 1 and 200 hosts", map[string]string{"host_ids": "range 1-200"}, false)
		return
	}
	seen := map[string]bool{}
	hostIDs := make([]string, 0, len(req.HostIDs))
	for _, raw := range req.HostIDs {
		id := strings.TrimSpace(raw)
		if id == "" || len(id) > 36 {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "host_ids contains an invalid id", map[string]string{"host_ids": "invalid id"}, false)
			return
		}
		if seen[id] {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "host_ids must not contain duplicates", map[string]string{"host_ids": "duplicate"}, false)
			return
		}
		seen[id] = true
		hostIDs = append(hostIDs, id)
	}

	db := currentDB(c)
	if db == nil {
		dbUnavailable(c)
		return
	}
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	driver := s.DB.Driver()
	now := s.now()

	// Load all hosts and authorize the entire batch before creating anything:
	// one unauthorized or unknown host rejects the batch with zero tasks.
	var (
		runTargets  []RunTarget
		authTargets []access.Target
		hostIDCs    = map[string]string{}
	)
	for _, id := range hostIDs {
		hv, err := store.GetHostByID(ctx, db, driver, id)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				RespondError(c, http.StatusNotFound, "NOT_FOUND", "host not found", map[string]string{"host_ids": id}, false)
				return
			}
			dbUnavailable(c)
			return
		}
		if hv.Status == store.HostStatusDisabled {
			RespondError(c, http.StatusConflict, "HOST_DISABLED", "disabled host cannot run discovery", map[string]string{"host_ids": id}, false)
			return
		}
		if hv.Status != store.HostStatusApproved {
			RespondError(c, http.StatusConflict, "HOST_NOT_APPROVED", "host must be approved before discovery", map[string]string{"host_ids": id}, false)
			return
		}
		runTargets = append(runTargets, RunTarget{HostID: hv.ID, IDCID: hv.IDCID, TargetType: access.TargetHost})
		authTargets = append(authTargets, access.Target{Kind: access.TargetHost, ID: hv.ID, IDC: hv.IDCID})
		hostIDCs[hv.ID] = hv.IDCID
	}
	if err := s.Auth.AuthorizeTargets(c, access.ActionDiscoverySubmit, authTargets); err != nil {
		s.Auth.RespondPolicyError(c, err, false)
		return
	}
	paramsJSON, err := canonicalDiscoveryParams(hostIDs)
	if err != nil {
		dbUnavailable(c)
		return
	}
	if err := s.ensureTemplate(ctx, db, driver, now); err != nil {
		if errors.Is(err, store.ErrUnavailable) {
			dbUnavailable(c)
			return
		}
		dbUnavailable(c)
		return
	}
	outcome, err := s.Runs.Submit(ctx, SubmitRequest{
		Actor:           subject,
		TemplateID:      BuiltinDiscoveryTemplateID,
		TemplateVersion: BuiltinDiscoveryVersion,
		Operation:       DiscoveryOperation,
		IdempotencyKey:  idemKey,
		RequestID:       RequestID(c),
		Targets:         runTargets,
		AllowedPartial:  true,
		StepKey:         "discover",
		ActionKey:       DiscoveryActionKey,
		ActionClass:     store.JobClassRead,
		ParamsJSON:      paramsJSON,
		AuthorizeAction: access.ActionDiscoverySubmit,
		AuditAction:     auditActionDiscoverySubmit,
		Timeout:         DiscoveryRunTimeout,
	})
	if err != nil {
		switch {
		case errors.Is(err, ErrIdempotencyKeyRequired):
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "Idempotency-Key header is required", map[string]string{"Idempotency-Key": "required"}, false)
		case errors.Is(err, ErrIdempotencyConflict):
			RespondError(c, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency-Key was already used with a different request", map[string]string{"Idempotency-Key": "already used"}, false)
		case errors.Is(err, access.ErrForbidden), errors.Is(err, access.ErrOutOfScope):
			s.Auth.RespondPolicyError(c, err, false)
		case errors.Is(err, store.ErrUnavailable):
			dbUnavailable(c)
		default:
			s.Logger.Warn("discovery submit failed", "request_id", RequestID(c), "error", "database or submission error")
			dbUnavailable(c)
		}
		return
	}
	RespondOK(c, http.StatusAccepted, gin.H{"run_id": outcome.RunID})
}

func (s *DiscoveryService) ctxTimeout(c *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Request.Context(), 10*time.Second)
}

// FinalizeRuns retries terminal discovery workflows until observations,
// candidate changes and reconciliation commit with the run marker.
func (s *DiscoveryService) FinalizeRuns(ctx context.Context) error {
	db, err := s.DB.Resolve(ctx)
	if err != nil {
		return err
	}
	driver := s.DB.Driver()
	ids, err := store.ListPendingDiscoveryRuns(ctx, db, driver, BuiltinDiscoveryTemplateID, 10)
	if err != nil {
		return err
	}
	var failures error
	for _, id := range ids {
		failures = errors.Join(failures, s.finalizeRun(ctx, db, driver, id))
	}
	return failures
}

func (s *DiscoveryService) finalizeRun(ctx context.Context, db *sql.DB, driver store.Driver, runID string) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	run, err := store.GetRunForUpdate(ctx, tx, driver, runID)
	if err != nil {
		return err
	}
	if run.DiscoveryFinalizedAt != nil || !workflow.RunState(run.State).Terminal() {
		return nil
	}
	now := s.now()
	operation, err := store.GetRunOperation(ctx, tx, driver, runID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	var review *store.CandidateRecord
	if operation == CandidateRecheckOperation {
		review, err = store.GetPendingCandidateForRunForUpdate(ctx, tx, driver, runID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	if operation == DiscoveryOperation || review != nil {
		if err := s.materializeRun(ctx, tx, driver, run, review, now); err != nil {
			return err
		}
	}
	if err := store.MarkDiscoveryFinalized(ctx, tx, driver, runID, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *DiscoveryService) materializeRun(ctx context.Context, tx *sql.Tx, driver store.Driver, run *store.WorkflowRun, review *store.CandidateRecord, now time.Time) error {
	jobs, err := store.ListJobsByRun(ctx, tx, driver, run.ID)
	if err != nil {
		return err
	}
	reviewHosts := map[string]string{}
	reviewPorts := map[string]map[int]bool{}
	if review != nil {
		for _, member := range review.Members {
			reviewHosts[member.HostID] = member.IDCID
			if reviewPorts[member.HostID] == nil {
				reviewPorts[member.HostID] = map[int]bool{}
			}
			reviewPorts[member.HostID][member.Port] = true
		}
	}
	hostCache := map[string]*store.HostView{}
	var observations []store.ObservationRecord
	for _, job := range jobs {
		if job.ActionKey != DiscoveryActionKey || job.TargetType != access.TargetHost || !workflow.JobState(job.State).Terminal() {
			continue
		}
		if review != nil {
			idc, allowed := reviewHosts[job.TargetID]
			var params struct {
				CandidateID string `json:"candidate_id"`
			}
			if !allowed || (idc != "" && idc != job.IDCID) || json.Unmarshal([]byte(job.ParamsJSON), &params) != nil || params.CandidateID != review.ID {
				continue
			}
		}
		hv, err := store.GetHostByID(ctx, tx, driver, job.TargetID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if hv.IDCID != job.IDCID || hv.Status != store.HostStatusApproved {
			continue
		}
		hostCache[hv.ID] = hv
		for _, obs := range observationRecordsFromJob(job, *hv, now) {
			if review != nil && obs.Port > 0 && !reviewPorts[hv.ID][obs.Port] {
				continue
			}
			if err := store.UpsertObservation(ctx, tx, driver, &obs); err != nil {
				return err
			}
			observations = append(observations, obs)
		}
	}
	endpointConflict := false
	if s.OnObservations != nil && len(observations) > 0 {
		endpointConflict, err = s.OnObservations(ctx, tx, driver, observations, hostCache, now)
		if err != nil {
			return err
		}
	}
	if review != nil {
		return s.finalizeReview(ctx, tx, driver, run, review, hostCache, observations, endpointConflict, now)
	}
	runID := run.ID
	existing, err := store.ListCandidatesByRun(ctx, tx, driver, runID)
	if err != nil {
		return err
	}
	knownKeys := map[string]bool{}
	for _, c := range existing {
		knownKeys[c.Key] = true
	}
	built := buildCandidatesFromRecords(run, observations, hostCache)
	for i := range built {
		cand := built[i]
		if knownKeys[cand.Key] {
			continue
		}
		rec := candidateRecordFromDomain(cand, now)
		if err := store.CreateCandidate(ctx, tx, driver, rec); err != nil {
			return err
		}
	}
	return nil
}

func (s *DiscoveryService) finalizeReview(ctx context.Context, tx *sql.Tx, driver store.Driver, run *store.WorkflowRun, rec *store.CandidateRecord, hostCache map[string]*store.HostView, records []store.ObservationRecord, endpointConflict bool, now time.Time) error {
	if run.State != string(workflow.RunSucceeded) || run.CompletedAt == nil || workflow.DeadlineExpired(run.DeadlineAt, *run.CompletedAt) {
		return store.SetCandidateReviewFailed(ctx, tx, driver, rec.ID, now)
	}
	hosts := map[string]asset.HostInfo{}
	for _, m := range rec.Members {
		if hv := hostCache[m.HostID]; hv != nil {
			hosts[hv.ID] = asset.HostInfo{HostID: hv.ID, HostName: hv.Name, IDCID: hv.IDCID}
		} else {
			hosts[m.HostID] = asset.HostInfo{HostID: m.HostID, IDCID: m.IDCID}
		}
	}
	updated, changed := asset.BuildRecheck(rec.CandidateData(), asset.BuildInput{
		RunID: run.ID, ProjectID: rec.ProjectID, Hosts: hosts, Observations: observationsFromRecords(records, hosts),
	})
	if endpointConflict {
		updated.Conflicts = append(updated.Conflicts, asset.Conflict{
			Code: asset.ConflictIdentityConflict, Message: "an observed endpoint has an isolated binding", Blocking: true,
		})
		updated.SnapshotDigest = updated.Digest()
	}
	rec.Status = store.CandidateStatusPendingReview
	rec.ReviewStatus = store.ReviewStatusPassed
	if changed || endpointConflict {
		rec.ReviewStatus = store.ReviewStatusChanged
	} else if len(updated.BlockingConflicts()) == 0 {
		rec.Status = store.CandidateStatusReviewed
	}
	expires := run.CompletedAt.Add(ReviewValidity)
	rec.Engine, rec.Topology, rec.PrimaryIDCID = updated.Engine, updated.Topology, updated.PrimaryIDCID
	rec.Members, rec.Proxies, rec.Conflicts = updated.Members, updated.Proxies, updated.Conflicts
	rec.MissingMembers, rec.SlotRanges, rec.SnapshotDigest = updated.MissingMembers, updated.SlotRanges, updated.SnapshotDigest
	rec.ReviewedAt, rec.ReviewExpiresAt, rec.UpdatedAt = run.CompletedAt, &expires, now
	ok, err := store.UpdateCandidateReviewResult(ctx, tx, driver, rec, rec.Version)
	if err == nil && !ok {
		return store.ErrConflict
	}
	return err
}

func observationRecordsFromJob(job store.Job, hv store.HostView, now time.Time) []store.ObservationRecord {
	observedAt := now
	if job.CompletedAt != nil {
		observedAt = job.CompletedAt.UTC()
	}
	records := make([]store.ObservationRecord, 0, 2)
	var payload asset.DiscoveryPayload
	parsed := false
	if job.State == string(workflow.JobSucceeded) && strings.TrimSpace(job.ResultJSON) != "" {
		if err := json.Unmarshal([]byte(job.ResultJSON), &payload); err == nil {
			parsed = true
		}
	}
	if parsed {
		for _, obs := range payload.Observations {
			obs.HostID = hv.ID
			obs.HostName = hv.Name
			obs.IDCID = hv.IDCID
			if obs.ObservedAt.IsZero() {
				obs.ObservedAt = observedAt
			}
			rec := observationRecordFromDomain(obs, job, observedAt)
			records = append(records, rec)
		}
	}
	if len(records) == 0 && workflow.JobState(job.State) != workflow.JobSucceeded {
		class := mapJobErrorToClass(job.ErrorCode)
		issues := []string{"job_failed"}
		if job.ErrorCode != "" {
			issues = append(issues, job.ErrorCode)
		}
		obs := asset.Observation{
			HostID: hv.ID, HostName: hv.Name, IDCID: hv.IDCID,
			Endpoint: "none", Engine: "unknown", Role: "unknown",
			Completeness: asset.CompletenessIncomplete,
			ErrorClass:   class, ErrorCode: job.ErrorCode,
			ErrorMessage: "discovery job did not produce observations",
			Issues:       issues, ObservedAt: observedAt,
		}
		records = append(records, observationRecordFromDomain(obs, job, observedAt))
	}
	return records
}

func mapJobErrorToClass(code string) string {
	switch code {
	case asset.ErrorUnreachable, asset.ErrorAuthFailed, asset.ErrorACLDenied, asset.ErrorUnsupportedVersion, asset.ErrorAddressAmbiguous:
		return code
	default:
		return asset.ErrorNoObservation
	}
}

func observationDigest(obs asset.Observation) string {
	if obs.Fingerprint != "" && len(obs.Fingerprint) == 64 {
		return obs.Fingerprint
	}
	cp := obs
	cp.Fingerprint = ""
	raw, _ := json.Marshal(cp)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func observationRecordFromDomain(obs asset.Observation, job store.Job, observedAt time.Time) store.ObservationRecord {
	if obs.ObservedAt.IsZero() {
		obs.ObservedAt = observedAt
	}
	if obs.ObservedAt.After(observedAt) {
		obs.ObservedAt = observedAt
	}
	issuesJSON, _ := json.Marshal(nonNilStrings(obs.Issues))
	evidenceJSON, _ := json.Marshal(nonNilEvidence(obs.Evidence))
	payloadJSON, _ := json.Marshal(obs)
	endpoint := strings.TrimSpace(obs.Endpoint)
	if endpoint == "" {
		if obs.Port > 0 {
			endpoint = fmt.Sprintf("%s:%d", obs.HostID, obs.Port)
		} else {
			endpoint = "none"
		}
	}
	return store.ObservationRecord{
		RunID: job.RunID, HostID: obs.HostID, Endpoint: endpoint, ActionKey: job.ActionKey,
		Engine: obs.Engine, Version: obs.Version, Port: obs.Port, DataDir: obs.DataDir,
		Role: obs.Role, NodeID: obs.NodeID, ClusterEnabled: obs.ClusterEnabled,
		ClusterState: obs.ClusterState, Completeness: obs.Completeness,
		ErrorClass: obs.ErrorClass, ErrorCode: obs.ErrorCode,
		IssuesJSON: string(issuesJSON), EvidenceJSON: string(evidenceJSON), PayloadJSON: string(payloadJSON),
		Fingerprint: observationDigest(obs), ObservedAt: obs.ObservedAt, CreatedAt: observedAt,
	}
}

func nonNilStrings(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func nonNilEvidence(in map[string]asset.FieldEvidence) map[string]asset.FieldEvidence {
	if in == nil {
		return map[string]asset.FieldEvidence{}
	}
	return in
}

func buildCandidatesFromRecords(run *store.WorkflowRun, observations []store.ObservationRecord, hosts map[string]*store.HostView) []asset.Candidate {
	in := asset.BuildInput{
		RunID:     run.ID,
		ProjectID: "",
		Hosts:     map[string]asset.HostInfo{},
	}
	// Ensure every target host appears in the host map even if it produced no
	// observations.
	for hostID, hv := range hosts {
		in.Hosts[hostID] = asset.HostInfo{HostID: hv.ID, HostName: hv.Name, IDCID: hv.IDCID}
	}
	seen := map[string]bool{}
	for _, rec := range observations {
		var obs asset.Observation
		if err := json.Unmarshal([]byte(rec.PayloadJSON), &obs); err != nil {
			continue
		}
		obs.HostID = rec.HostID
		if rec.HostID != "" {
			if hv, ok := hosts[rec.HostID]; ok {
				obs.HostName = hv.Name
				obs.IDCID = hv.IDCID
				in.Hosts[hv.ID] = asset.HostInfo{HostID: hv.ID, HostName: hv.Name, IDCID: hv.IDCID}
			} else {
				in.Hosts[rec.HostID] = asset.HostInfo{HostID: rec.HostID, IDCID: obs.IDCID}
			}
		}
		if rec.ObservedAt.IsZero() {
			rec.ObservedAt = time.Now().UTC()
		}
		obs.ObservedAt = rec.ObservedAt
		if obs.Endpoint == "" && rec.Endpoint != "" && rec.Endpoint != "none" {
			obs.Endpoint = rec.Endpoint
		}
		if obs.Endpoint == "none" {
			obs.Endpoint = ""
		}
		in.Observations = append(in.Observations, obs)
		seen[rec.HostID] = true
	}
	// Hosts that were targeted but returned no observations at all get a
	// synthetic incomplete observation so the partial failure is visible.
	targets := map[string]store.HostView{}
	for hostID, hv := range hosts {
		targets[hostID] = *hv
	}
	for hostID, hv := range targets {
		if seen[hostID] {
			continue
		}
		in.Observations = append(in.Observations, asset.Observation{
			HostID: hv.ID, HostName: hv.Name, IDCID: hv.IDCID,
			Endpoint: "none", Engine: "unknown", Role: "unknown",
			Completeness: asset.CompletenessIncomplete, ErrorClass: asset.ErrorNoObservation,
			Issues: []string{"no_observation"}, ObservedAt: time.Now().UTC(),
		})
	}
	return asset.BuildCandidates(in)
}

func candidateRecordFromDomain(c asset.Candidate, now time.Time) *store.CandidateRecord {
	return &store.CandidateRecord{
		RunID: c.RunID, ProjectID: c.ProjectID, Key: c.Key, NameSuggest: c.NameSuggest,
		Engine: c.Engine, Topology: c.Topology, PrimaryIDCID: c.PrimaryIDCID,
		Members: c.Members, Proxies: c.Proxies, Conflicts: c.Conflicts,
		MissingMembers: c.MissingMembers, SlotRanges: c.SlotRanges,
		Status: store.CandidateStatusPendingReview, Version: 1, SnapshotDigest: c.SnapshotDigest,
		CreatedAt: now, UpdatedAt: now,
	}
}
