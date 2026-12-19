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
	"github.com/google/uuid"

	"dux/internal/domain/access"
	"dux/internal/domain/workflow"
	"dux/internal/store"
)

// Submit errors.
var (
	ErrIdempotencyKeyRequired = errors.New("runs: Idempotency-Key is required")
	ErrIdempotencyConflict    = errors.New("runs: idempotency key was already used with a different request")
	ErrInvalidSubmit          = errors.New("runs: invalid submit request")
)

// RunTarget identifies one host target of a submitted run.
type RunTarget struct {
	HostID     string
	IDCID      string
	TargetType string
}

// SubmitRequest describes a workflow run submission. Callers (e.g. the
// discovery handler) supply frozen template/action identifiers.
type SubmitRequest struct {
	Actor           access.Subject
	TemplateID      string
	TemplateVersion int
	Operation       string
	IdempotencyKey  string
	RequestID       string
	Targets         []RunTarget
	AllowedPartial  bool
	StepKey         string
	ActionKey       string
	ActionClass     string
	ParamsJSON      string
	AuthorizeAction string
	AuditAction     string
	// Timeout optionally sets a persistent run deadline relative to submission
	// (used for bounded read-only discovery and candidate recheck runs).
	Timeout time.Duration
}

// SubmitOutcome is the created or replayed run reference.
type SubmitOutcome struct {
	RunID   string
	Created bool
}

// RunService submits and queries workflow runs.
type RunService struct {
	DB     DBProvider
	Auth   *AuthService
	Clock  func() time.Time
	Logger *slog.Logger
}

// NewRunService builds a RunService.
func NewRunService(db DBProvider, auth *AuthService, clock func() time.Time, logger *slog.Logger) *RunService {
	if clock == nil {
		clock = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &RunService{DB: db, Auth: auth, Clock: clock, Logger: logger}
}

func (s *RunService) now() time.Time {
	return s.Clock().UTC().Truncate(time.Microsecond)
}

// RegisterRoutes wires run query endpoints.
func (s *RunService) RegisterRoutes(r *gin.Engine) {
	r.GET("/api/v1/runs/:id", s.Auth.Require(access.ActionRunRead), s.GetRun)
}

func canonicalSubmitDigest(req SubmitRequest) string {
	targets := make([]RunTarget, len(req.Targets))
	copy(targets, req.Targets)
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].HostID != targets[j].HostID {
			return targets[i].HostID < targets[j].HostID
		}
		return targets[i].IDCID < targets[j].IDCID
	})
	var b strings.Builder
	fmt.Fprintf(&b, "template=%s:%d\nstep=%s\naction=%s\nclass=%s\nparams=%s\npartial=%t\ntimeout_ns=%d\n",
		req.TemplateID, req.TemplateVersion, req.StepKey, req.ActionKey, req.ActionClass, req.ParamsJSON, req.AllowedPartial, req.Timeout.Nanoseconds())
	for _, t := range targets {
		fmt.Fprintf(&b, "target=%s:%s:%s\n", t.TargetType, t.HostID, t.IDCID)
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// Submit creates a run, step and per-target jobs atomically together with the
// idempotency record and success audit. Replaying the same key and body returns
// the original run ID after re-authorizing the caller; reusing a key with a
// different body returns ErrIdempotencyConflict.
func (s *RunService) Submit(ctx context.Context, req SubmitRequest) (_ *SubmitOutcome, err error) {
	if req.Actor.ID == "" {
		return nil, fmt.Errorf("%w: authenticated actor is required", ErrInvalidSubmit)
	}
	req.TemplateID = strings.TrimSpace(req.TemplateID)
	if req.TemplateID == "" || req.TemplateVersion <= 0 {
		return nil, fmt.Errorf("%w: template id and version are required", ErrInvalidSubmit)
	}
	req.Operation = strings.TrimSpace(req.Operation)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if req.Operation == "" {
		return nil, fmt.Errorf("%w: operation is required", ErrInvalidSubmit)
	}
	if req.IdempotencyKey == "" || len(req.IdempotencyKey) > 128 {
		return nil, ErrIdempotencyKeyRequired
	}
	if req.StepKey == "" {
		req.StepKey = "discover"
	}
	if req.ActionKey == "" {
		req.ActionKey = "discover"
	}
	if req.ActionClass == "" {
		req.ActionClass = store.JobClassRead
	}
	if req.ActionClass != store.JobClassRead && req.ActionClass != store.JobClassWrite {
		return nil, fmt.Errorf("%w: action class must be read or write", ErrInvalidSubmit)
	}
	if req.ParamsJSON == "" {
		req.ParamsJSON = "{}"
	}
	if !json.Valid([]byte(req.ParamsJSON)) {
		return nil, fmt.Errorf("%w: params must be valid JSON", ErrInvalidSubmit)
	}
	if len(req.Targets) == 0 {
		return nil, fmt.Errorf("%w: at least one target is required", ErrInvalidSubmit)
	}
	seenTargets := map[string]bool{}
	for i := range req.Targets {
		t := &req.Targets[i]
		t.HostID = strings.TrimSpace(t.HostID)
		t.IDCID = strings.TrimSpace(t.IDCID)
		if t.TargetType == "" {
			t.TargetType = access.TargetHost
		}
		if t.HostID == "" || t.IDCID == "" {
			return nil, fmt.Errorf("%w: every target needs host_id and idc_id", ErrInvalidSubmit)
		}
		if seenTargets[t.HostID] {
			return nil, fmt.Errorf("%w: duplicate target host %s", ErrInvalidSubmit, t.HostID)
		}
		seenTargets[t.HostID] = true
	}
	if req.AuthorizeAction != "" {
		targets := make([]access.Target, 0, len(req.Targets))
		for _, t := range req.Targets {
			targets = append(targets, access.Target{Kind: t.TargetType, ID: t.HostID, IDC: t.IDCID})
		}
		if err := s.Auth.Policy.Authorize(req.Actor, req.AuthorizeAction, targets); err != nil {
			return nil, err
		}
	}
	reqDigest := canonicalSubmitDigest(req)

	if ctx == nil {
		ctx = context.Background()
	}
	db, err := s.DB.Resolve(ctx)
	if err != nil {
		return nil, err
	}
	driver := s.DB.Driver()
	now := s.now()

	// Fast replay path.
	if existing, err := store.FindRequestDedup(ctx, db, driver, req.Actor.ID, req.Operation, req.IdempotencyKey); err == nil {
		return replayOutcome(existing, reqDigest)
	} else if !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	outcome, err := createRun(ctx, tx, driver, req, reqDigest, now)
	if errors.Is(err, store.ErrConflict) {
		_ = tx.Rollback()
		existing, findErr := store.FindRequestDedup(ctx, db, driver, req.Actor.ID, req.Operation, req.IdempotencyKey)
		if findErr != nil {
			return nil, findErr
		}
		return replayOutcome(existing, reqDigest)
	}
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return outcome, nil
}

// createRun persists a validated request in the caller's transaction.
func createRun(ctx context.Context, tx *sql.Tx, driver store.Driver, req SubmitRequest, reqDigest string, now time.Time) (*SubmitOutcome, error) {
	paramsSum := sha256.Sum256([]byte(req.ParamsJSON))
	paramsDigest := hex.EncodeToString(paramsSum[:])
	if req.AuditAction == "" {
		req.AuditAction = "run.submit"
	}

	runID := uuid.NewString()
	dedup := &store.RequestDedup{
		ActorID:       req.Actor.ID,
		Operation:     req.Operation,
		IdemKey:       req.IdempotencyKey,
		RequestDigest: reqDigest,
		ResourceType:  "workflow_run",
		ResourceID:    runID,
		CreatedAt:     now,
	}
	if err := store.InsertRequestDedup(ctx, tx, driver, dedup); err != nil {
		return nil, err
	}

	var deadlineAt *time.Time
	if req.Timeout > 0 {
		d := now.Add(req.Timeout)
		deadlineAt = &d
	}
	run := &store.WorkflowRun{
		ID:              runID,
		TemplateID:      req.TemplateID,
		TemplateVersion: req.TemplateVersion,
		State:           string(workflow.RunQueued),
		ParamsDigest:    paramsDigest,
		AllowedPartial:  req.AllowedPartial,
		CreatedBy:       req.Actor.ID,
		RequestID:       req.RequestID,
		CreatedAt:       now,
		UpdatedAt:       now,
		DeadlineAt:      deadlineAt,
	}
	if err := store.CreateRun(ctx, tx, driver, run); err != nil {
		return nil, err
	}
	step := &store.StepRun{
		RunID:     runID,
		StepKey:   req.StepKey,
		Position:  0,
		State:     string(workflow.StepReady),
		NextAt:    now,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.CreateStep(ctx, tx, driver, step); err != nil {
		return nil, err
	}
	for _, t := range req.Targets {
		job := &store.Job{
			RunID:        runID,
			StepID:       step.ID,
			StepKey:      req.StepKey,
			TargetID:     t.HostID,
			TargetType:   t.TargetType,
			IDCID:        t.IDCID,
			ActionKey:    req.ActionKey,
			ActionClass:  req.ActionClass,
			ParamsDigest: paramsDigest,
			ParamsJSON:   req.ParamsJSON,
			State:        string(workflow.JobQueued),
			NextAt:       now,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if err := store.CreateJob(ctx, tx, driver, job); err != nil {
			return nil, err
		}
	}
	auditIDC := ""
	if len(req.Targets) > 0 {
		same := true
		for _, t := range req.Targets[1:] {
			if t.IDCID != req.Targets[0].IDCID {
				same = false
				break
			}
		}
		if same {
			auditIDC = req.Targets[0].IDCID
		}
	}
	if err := store.InsertAuditEvent(ctx, tx, driver, &store.AuditEvent{
		RequestID:  req.RequestID,
		ActorID:    req.Actor.ID,
		ActorName:  req.Actor.Username,
		Action:     req.AuditAction,
		TargetID:   runID,
		TargetType: "workflow_run",
		IDC:        auditIDC,
		Result:     store.AuditSuccess,
		OccurredAt: now,
	}); err != nil {
		return nil, err
	}

	return &SubmitOutcome{RunID: runID, Created: true}, nil
}

func replayOutcome(existing *store.RequestDedup, digest string) (*SubmitOutcome, error) {
	if existing.RequestDigest != digest {
		return nil, ErrIdempotencyConflict
	}
	return &SubmitOutcome{RunID: existing.ResourceID, Created: false}, nil
}

// DTOs ---------------------------------------------------------------------

// RunDTO is the API view of a run.
type RunDTO struct {
	ID                   string  `json:"id"`
	TemplateID           string  `json:"template_id"`
	TemplateVersion      int     `json:"template_version"`
	State                string  `json:"state"`
	AllowedPartial       bool    `json:"allowed_partial"`
	CreatedBy            string  `json:"created_by"`
	CreatedAt            string  `json:"created_at"`
	UpdatedAt            string  `json:"updated_at"`
	StartedAt            *string `json:"started_at"`
	CompletedAt          *string `json:"completed_at"`
	DeadlineAt           *string `json:"deadline_at"`
	DiscoveryFinalizedAt *string `json:"discovery_finalized_at"`
}

// StepDTO is the API view of a step.
type StepDTO struct {
	ID          string  `json:"id"`
	StepKey     string  `json:"step_key"`
	Position    int     `json:"position"`
	State       string  `json:"state"`
	Attempt     int     `json:"attempt"`
	StartedAt   *string `json:"started_at"`
	CompletedAt *string `json:"completed_at"`
}

// TargetResultDTO is the per-host job result view.
type TargetResultDTO struct {
	JobID          string          `json:"job_id"`
	StepKey        string          `json:"step_key"`
	TargetID       string          `json:"target_id"`
	TargetType     string          `json:"target_type"`
	ActionKey      string          `json:"action_key"`
	State          string          `json:"state"`
	Attempt        int             `json:"attempt"`
	ResultID       string          `json:"result_id,omitempty"`
	Outcome        string          `json:"outcome,omitempty"`
	ErrorCode      string          `json:"error_code,omitempty"`
	EvidenceDigest string          `json:"evidence_digest,omitempty"`
	Result         json.RawMessage `json:"result,omitempty"`
	DispatchedAt   *string         `json:"dispatched_at"`
	CompletedAt    *string         `json:"completed_at"`
}

// RunSummaryDTO summarizes visible target results.
type RunSummaryDTO struct {
	Total     int `json:"total"`
	Pending   int `json:"pending"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Unknown   int `json:"unknown"`
}

func timeStringPtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339Nano)
	return &s
}

// GetRun handles GET /api/v1/runs/{id}.
func (s *RunService) GetRun(c *gin.Context) {
	subject, ok := currentSubject(c)
	if !ok {
		RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		RespondError(c, http.StatusNotFound, "NOT_FOUND", "run not found", nil, false)
		return
	}
	db := currentDB(c)
	if db == nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 5*time.Second)
	defer cancel()
	driver := s.DB.Driver()
	run, err := store.GetRun(ctx, db, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "run not found", nil, false)
			return
		}
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	steps, err := store.ListStepsByRun(ctx, db, driver, id)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	jobs, err := store.ListJobsByRun(ctx, db, driver, id)
	if err != nil {
		RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
		return
	}
	var results []TargetResultDTO
	summary := RunSummaryDTO{}
	for _, j := range jobs {
		target := access.Target{Kind: j.TargetType, ID: j.TargetID, IDC: j.IDCID}
		if err := s.Auth.Policy.Authorize(subject, access.ActionRunRead, []access.Target{target}); err != nil {
			continue
		}
		summary.Total++
		switch workflow.JobState(j.State) {
		case workflow.JobSucceeded:
			summary.Succeeded++
		case workflow.JobFailed:
			summary.Failed++
		case workflow.JobUnknown:
			summary.Unknown++
		default:
			summary.Pending++
		}
		dto := TargetResultDTO{
			JobID:          j.ID,
			StepKey:        j.StepKey,
			TargetID:       j.TargetID,
			TargetType:     j.TargetType,
			ActionKey:      j.ActionKey,
			State:          j.State,
			Attempt:        j.Attempt,
			ResultID:       j.ResultID,
			Outcome:        j.ResultOutcome,
			ErrorCode:      j.ErrorCode,
			EvidenceDigest: j.EvidenceDigest,
			DispatchedAt:   timeStringPtr(j.DispatchedAt),
			CompletedAt:    timeStringPtr(j.CompletedAt),
		}
		if j.ResultJSON != "" && json.Valid([]byte(j.ResultJSON)) {
			dto.Result = json.RawMessage(j.ResultJSON)
		}
		results = append(results, dto)
	}
	if len(results) == 0 {
		// Do not reveal existence of a run with no authorized targets.
		RespondError(c, http.StatusNotFound, "NOT_FOUND", "run not found", nil, false)
		return
	}
	stepDTOs := make([]StepDTO, 0, len(steps))
	for _, st := range steps {
		stepDTOs = append(stepDTOs, StepDTO{
			ID:          st.ID,
			StepKey:     st.StepKey,
			Position:    st.Position,
			State:       st.State,
			Attempt:     st.Attempt,
			StartedAt:   timeStringPtr(st.StartedAt),
			CompletedAt: timeStringPtr(st.CompletedAt),
		})
	}
	RespondOK(c, http.StatusOK, gin.H{
		"run": RunDTO{
			ID:                   run.ID,
			TemplateID:           run.TemplateID,
			TemplateVersion:      run.TemplateVersion,
			State:                run.State,
			AllowedPartial:       run.AllowedPartial,
			CreatedBy:            run.CreatedBy,
			CreatedAt:            run.CreatedAt.UTC().Format(time.RFC3339Nano),
			UpdatedAt:            run.UpdatedAt.UTC().Format(time.RFC3339Nano),
			StartedAt:            timeStringPtr(run.StartedAt),
			CompletedAt:          timeStringPtr(run.CompletedAt),
			DeadlineAt:           timeStringPtr(run.DeadlineAt),
			DiscoveryFinalizedAt: timeStringPtr(run.DiscoveryFinalizedAt),
		},
		"steps":          stepDTOs,
		"target_results": results,
		"summary":        summary,
	})
}
