package master

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"dux/internal/domain/access"
	"dux/internal/domain/asset"
	"dux/internal/store"
)

// ReviewValidity is the default review snapshot validity window (5 minutes).
const ReviewValidity = 5 * time.Minute

// CandidateService exposes candidate queries, recheck, confirm and asset
// detach endpoints.
type CandidateService struct {
	DB    DBProvider
	Auth  *AuthService
	Clock func() time.Time
}

// NewCandidateService builds a CandidateService.
func NewCandidateService(db DBProvider, auth *AuthService, clock func() time.Time) *CandidateService {
	if clock == nil {
		clock = time.Now
	}
	return &CandidateService{DB: db, Auth: auth, Clock: clock}
}

func (s *CandidateService) now() time.Time {
	return s.Clock().UTC().Truncate(time.Microsecond)
}

// RegisterRoutes wires candidate and cluster asset endpoints.
func (s *CandidateService) RegisterRoutes(r *gin.Engine) {
	r.GET("/api/v1/candidates", s.Auth.Require(access.ActionCandidateRead), s.Auth.requireDiscovery(access.ActionCandidateRead), s.ListCandidates)
	r.GET("/api/v1/candidates/:id", s.Auth.Require(access.ActionCandidateRead), s.Auth.requireDiscovery(access.ActionCandidateRead), s.GetCandidate)
	r.POST("/api/v1/candidates/:id/recheck", s.Auth.Require(access.ActionCandidateRecheck), s.Auth.requireDiscovery(access.ActionCandidateRecheck), s.RecheckCandidate)
	r.POST("/api/v1/candidates/:id/confirm", s.Auth.Require(access.ActionCandidateConfirm), s.Auth.requireDiscovery(access.ActionCandidateConfirm), s.ConfirmCandidate)
	r.POST("/api/v1/clusters/:id/detach", s.Auth.Require(access.ActionClusterDetach), s.DetachCluster)
	r.POST("/api/v1/proxy-groups/:id/detach", s.Auth.Require(access.ActionClusterDetach), s.DetachProxyGroup)
	r.POST("/api/v1/instances/:id/reconcile", s.Auth.Require(access.ActionInstanceReconcile), s.Auth.requireDiscovery(access.ActionInstanceReconcile), s.ReconcileInstance)
}

// Targets / authorization ----------------------------------------------------

func candidateTargets(rec *store.CandidateRecord) []access.Target {
	targets := []access.Target{{
		Kind:      access.TargetCandidate,
		ID:        rec.ID,
		ProjectID: rec.ProjectID,
		IDC:       rec.PrimaryIDCID,
	}}
	seenHosts := map[string]bool{}
	for _, m := range rec.Members {
		if m.HostID == "" || seenHosts[m.HostID] {
			continue
		}
		seenHosts[m.HostID] = true
		targets = append(targets, access.Target{
			Kind: access.TargetHost, ID: m.HostID, IDC: m.IDCID, ProjectID: rec.ProjectID,
		})
	}
	for _, p := range rec.Proxies {
		if p.HostID == "" || seenHosts[p.HostID] {
			continue
		}
		seenHosts[p.HostID] = true
		targets = append(targets, access.Target{
			Kind: access.TargetHost, ID: p.HostID, IDC: p.IDCID, ProjectID: rec.ProjectID,
		})
	}
	return targets
}

func (s *CandidateService) canSee(subject access.Subject, action string, rec *store.CandidateRecord) bool {
	return s.Auth.Policy.Authorize(subject, action, candidateTargets(rec)) == nil
}

func (s *CandidateService) authorizeCandidate(c *gin.Context, action string, rec *store.CandidateRecord, hideAsNotFound bool) bool {
	if err := s.Auth.AuthorizeTargets(c, action, candidateTargets(rec)); err != nil {
		s.Auth.RespondPolicyError(c, err, hideAsNotFound)
		return false
	}
	return true
}

func (s *CandidateService) ctxTimeout(c *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Request.Context(), 10*time.Second)
}

// DTOs ----------------------------------------------------------------------

// CandidateDTO is the API view of a candidate snapshot.
type CandidateDTO struct {
	ID                 string            `json:"id"`
	RunID              string            `json:"run_id"`
	ProjectID          string            `json:"project_id"`
	Engine             string            `json:"engine"`
	Topology           string            `json:"topology"`
	PrimaryIDCID       string            `json:"primary_idc_id"`
	NameSuggest        string            `json:"name_suggest"`
	Version            int               `json:"version"`
	SnapshotDigest     string            `json:"snapshot_digest"`
	Status             string            `json:"status"`
	ReviewStatus       string            `json:"review_status"`
	ReviewRunID        string            `json:"review_run_id,omitempty"`
	ReviewRequestedAt  *string           `json:"review_requested_at"`
	ReviewedAt         *string           `json:"reviewed_at"`
	ReviewExpiresAt    *string           `json:"review_expires_at"`
	ExpiresAt          *string           `json:"expires_at"`
	ConfirmedClusterID string            `json:"confirmed_cluster_id,omitempty"`
	Members            []asset.Member    `json:"members"`
	Proxies            []asset.Proxy     `json:"proxies"`
	Conflicts          []asset.Conflict  `json:"conflicts"`
	MissingMembers     []string          `json:"missing_members"`
	SlotRanges         []asset.SlotRange `json:"slot_ranges"`
	CreatedAt          string            `json:"created_at"`
	UpdatedAt          string            `json:"updated_at"`
}

func (s *CandidateService) candidateDTO(rec *store.CandidateRecord) CandidateDTO {
	expires := timeStringPtr(rec.ReviewExpiresAt)
	created := rec.CreatedAt
	if created.IsZero() {
		created = s.now()
	}
	updated := rec.UpdatedAt
	if updated.IsZero() {
		updated = created
	}
	dto := CandidateDTO{
		ID: rec.ID, RunID: rec.RunID, ProjectID: rec.ProjectID, Engine: rec.Engine, Topology: rec.Topology,
		PrimaryIDCID: rec.PrimaryIDCID, NameSuggest: rec.NameSuggest, Version: rec.Version,
		SnapshotDigest: rec.SnapshotDigest, Status: rec.Status, ReviewStatus: rec.ReviewStatus,
		ReviewRunID: rec.ReviewRunID, ReviewRequestedAt: timeStringPtr(rec.ReviewRequestedAt),
		ReviewedAt: timeStringPtr(rec.ReviewedAt), ReviewExpiresAt: expires, ExpiresAt: expires,
		ConfirmedClusterID: rec.ConfirmedClusterID,
		Members:            nonNilMembers(rec.Members), Proxies: nonNilProxies(rec.Proxies),
		Conflicts: nonNilConflicts(rec.Conflicts), MissingMembers: nonNilStrings(rec.MissingMembers),
		SlotRanges: nonNilSlots(rec.SlotRanges),
		CreatedAt:  created.UTC().Format(time.RFC3339Nano), UpdatedAt: updated.UTC().Format(time.RFC3339Nano),
	}
	return dto
}

func nonNilMembers(in []asset.Member) []asset.Member {
	if in == nil {
		return []asset.Member{}
	}
	return in
}
func nonNilProxies(in []asset.Proxy) []asset.Proxy {
	if in == nil {
		return []asset.Proxy{}
	}
	return in
}
func nonNilConflicts(in []asset.Conflict) []asset.Conflict {
	if in == nil {
		return []asset.Conflict{}
	}
	return in
}
func nonNilSlots(in []asset.SlotRange) []asset.SlotRange {
	if in == nil {
		return []asset.SlotRange{}
	}
	return in
}

// ListCandidates handles GET /api/v1/candidates.
func (s *CandidateService) ListCandidates(c *gin.Context) {
	subject, ok := currentSubject(c)
	if !ok {
		RespondError(c, http.StatusUnauthorized, "UNAUTHENTICATED", "authentication required", nil, false)
		return
	}
	db := currentDB(c)
	if db == nil {
		dbUnavailable(c)
		return
	}
	runID := strings.TrimSpace(c.Query("run_id"))
	limit := 50
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "limit must be between 1 and 200", map[string]string{"limit": "range 1-200"}, false)
			return
		}
		limit = n
	}
	statusFilter := strings.TrimSpace(c.Query("status"))
	if statusFilter != "" && statusFilter != store.CandidateStatusPendingReview && statusFilter != store.CandidateStatusReviewed && statusFilter != store.CandidateStatusConfirmed {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid status filter", map[string]string{"status": "pending_review|reviewed|confirmed"}, false)
		return
	}
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	driver := s.DB.Driver()
	fp := listCursorFingerprint(subject.ID, "candidates", runID, statusFilter)
	var (
		beforeTime *time.Time
		beforeID   string
	)
	if raw := strings.TrimSpace(c.Query("cursor")); raw != "" {
		t, id, err := decodeListCursor(raw, fp)
		if err != nil {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_CURSOR", "cursor is invalid or expired", nil, false)
			return
		}
		beforeTime = &t
		beforeID = id
	}
	var visible []store.CandidateRecord
	batchLimit := limit + 1
	for len(visible) <= limit {
		page, err := store.ListCandidates(ctx, db, driver, store.CandidateFilter{
			RunID: runID, Status: statusFilter, Limit: batchLimit, BeforeCreated: beforeTime, BeforeID: beforeID,
		})
		if err != nil {
			dbUnavailable(c)
			return
		}
		if len(page) == 0 {
			break
		}
		for i := range page {
			rec := &page[i]
			if !s.canSee(subject, access.ActionCandidateRead, rec) {
				continue
			}
			visible = append(visible, *rec)
			if len(visible) > limit {
				break
			}
		}
		if len(page) < batchLimit || len(visible) > limit {
			break
		}
		last := page[len(page)-1]
		t := last.CreatedAt
		beforeTime = &t
		beforeID = last.ID
	}
	var nextCursor any
	if len(visible) > limit {
		visible = visible[:limit]
		last := visible[len(visible)-1]
		nextCursor = encodeListCursor(last.CreatedAt, last.ID, fp)
	}
	items := make([]CandidateDTO, 0, len(visible))
	for i := range visible {
		items = append(items, s.candidateDTO(&visible[i]))
	}
	RespondOK(c, http.StatusOK, gin.H{"items": items, "next_cursor": nextCursor})
}

// GetCandidate handles GET /api/v1/candidates/{id}.
func (s *CandidateService) GetCandidate(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		RespondError(c, http.StatusNotFound, "NOT_FOUND", "candidate not found", nil, false)
		return
	}
	db := currentDB(c)
	if db == nil {
		dbUnavailable(c)
		return
	}
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	driver := s.DB.Driver()
	rec, err := store.GetCandidate(ctx, db, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "candidate not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if !s.authorizeCandidate(c, access.ActionCandidateRead, rec, true) {
		return
	}
	RespondOK(c, http.StatusOK, s.candidateDTO(rec))
}

// observationsFromRecords converts persisted observation payloads back to the
// domain representation.
func observationsFromRecords(records []store.ObservationRecord, hosts map[string]asset.HostInfo) []asset.Observation {
	out := make([]asset.Observation, 0, len(records))
	for _, rec := range records {
		var obs asset.Observation
		if err := json.Unmarshal([]byte(rec.PayloadJSON), &obs); err != nil {
			continue
		}
		obs.HostID = rec.HostID
		if h, ok := hosts[rec.HostID]; ok {
			obs.HostName = h.HostName
			if h.IDCID != "" {
				obs.IDCID = h.IDCID
			}
		}
		obs.ObservedAt = rec.ObservedAt.UTC()
		if obs.Endpoint == "" && rec.Endpoint != "" && rec.Endpoint != "none" {
			obs.Endpoint = rec.Endpoint
		}
		if rec.Engine != "" && obs.Engine == "" {
			obs.Engine = rec.Engine
		}
		if rec.ErrorClass != "" && obs.ErrorClass == "" {
			obs.ErrorClass = rec.ErrorClass
		}
		if rec.Port != 0 && obs.Port == 0 {
			obs.Port = rec.Port
		}
		out = append(out, obs)
	}
	return out
}

// Recheck ------------------------------------------------------------------

type recheckRequest struct {
	Version int64
}

func (r *recheckRequest) UnmarshalJSON(raw []byte) error {
	// Only a single, explicitly named version is accepted. The default JSON
	// struct decoder accepts duplicate keys and matches names case-insensitively.
	d := json.NewDecoder(bytes.NewReader(raw))
	object, err := d.Token()
	if err != nil || object != json.Delim('{') {
		return errors.New("expected recheck object")
	}
	key, err := d.Token()
	if err != nil || key != "version" {
		return errors.New("expected version")
	}
	if err := d.Decode(&r.Version); err != nil || r.Version <= 0 || d.More() {
		return errors.New("expected a single positive integer version")
	}
	return nil
}

// RecheckCandidate handles POST /api/v1/candidates/{id}/recheck.
func (s *CandidateService) RecheckCandidate(c *gin.Context) {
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
	var req recheckRequest
	if err := decodeJSONBody(http.MaxBytesReader(c.Writer, c.Request.Body, 1024), &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "version must be a positive integer", map[string]string{"version": "required positive integer"}, false)
		return
	}
	id := strings.TrimSpace(c.Param("id"))
	paramsRaw, _ := json.Marshal(map[string]any{"candidate_id": id, "version": req.Version})
	requestDigest := sha256Hex(string(paramsRaw))
	db := currentDB(c)
	if db == nil {
		dbUnavailable(c)
		return
	}
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	driver := s.DB.Driver()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		dbUnavailable(c)
		return
	}
	defer func() { _ = tx.Rollback() }()
	rec, err := store.GetCandidateForUpdate(ctx, tx, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "candidate not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if !s.authorizeCandidate(c, access.ActionCandidateRecheck, rec, true) {
		return
	}
	replay := func(q store.DBTX) bool {
		existing, err := store.FindRequestDedup(ctx, q, driver, subject.ID, CandidateRecheckOperation, idemKey)
		if errors.Is(err, store.ErrNotFound) {
			return false
		}
		if err != nil {
			dbUnavailable(c)
			return true
		}
		if existing.RequestDigest != requestDigest {
			respondIdempotencyConflict(c)
			return true
		}
		RespondOK(c, http.StatusAccepted, gin.H{"run_id": existing.ResourceID})
		return true
	}
	if replay(tx) {
		return
	}
	if rec.ConfirmedClusterID != "" {
		RespondError(c, http.StatusConflict, "ALREADY_CONFIRMED", "candidate is already confirmed", map[string]string{"cluster_id": rec.ConfirmedClusterID}, false)
		return
	}
	if req.Version != int64(rec.Version) {
		RespondError(c, http.StatusConflict, "STALE_VERSION", "candidate version is stale", map[string]string{"version": strconv.Itoa(rec.Version)}, false)
		return
	}
	if rec.ReviewStatus == store.ReviewStatusPending && rec.ReviewRunID != "" {
		RespondError(c, http.StatusConflict, "REVIEW_PENDING", "candidate recheck is still being processed", map[string]string{"run_id": rec.ReviewRunID}, false)
		return
	}
	// Distinct member hosts form the recheck target set.
	seen := map[string]bool{}
	var targets []RunTarget
	var authTargets []access.Target
	for _, m := range rec.Members {
		if m.HostID == "" || seen[m.HostID] {
			continue
		}
		seen[m.HostID] = true
		hv, err := store.GetHostByID(ctx, tx, driver, m.HostID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				RespondError(c, http.StatusConflict, "MISSING_MEMBERS", "candidate member host no longer exists", map[string]string{"host_id": m.HostID}, false)
				return
			}
			dbUnavailable(c)
			return
		}
		if hv.Status != store.HostStatusApproved {
			RespondError(c, http.StatusConflict, "HOST_NOT_APPROVED", "candidate member host is not approved", map[string]string{"host_id": hv.ID}, false)
			return
		}
		targets = append(targets, RunTarget{HostID: hv.ID, IDCID: hv.IDCID, TargetType: access.TargetHost})
		authTargets = append(authTargets, access.Target{Kind: access.TargetHost, ID: hv.ID, IDC: hv.IDCID, ProjectID: rec.ProjectID})
	}
	if len(targets) == 0 {
		RespondError(c, http.StatusConflict, "MISSING_MEMBERS", "candidate has no member hosts to recheck", nil, false)
		return
	}
	// Authorize member hosts as well as the candidate target.
	allTargets := append(authTargets, candidateTargets(rec)...)
	if err := s.Auth.AuthorizeTargets(c, access.ActionCandidateRecheck, allTargets); err != nil {
		s.Auth.RespondPolicyError(c, err, true)
		return
	}
	now := s.now()
	outcome, err := createRun(ctx, tx, driver, SubmitRequest{
		Actor:           subject,
		TemplateID:      BuiltinDiscoveryTemplateID,
		TemplateVersion: BuiltinDiscoveryVersion,
		Operation:       CandidateRecheckOperation,
		IdempotencyKey:  idemKey,
		RequestID:       RequestID(c),
		Targets:         targets,
		AllowedPartial:  true,
		StepKey:         "discover",
		ActionKey:       DiscoveryActionKey,
		ActionClass:     store.JobClassRead,
		ParamsJSON:      string(paramsRaw),
		AuditAction:     auditActionCandidateRecheck,
		Timeout:         RecheckRunTimeout,
	}, requestDigest, now)
	if err != nil {
		_ = tx.Rollback()
		if errors.Is(err, store.ErrConflict) && replay(db) {
			return
		}
		dbUnavailable(c)
		return
	}
	if err := store.SetCandidateReviewPending(ctx, tx, driver, rec.ID, outcome.RunID, now); err != nil {
		dbUnavailable(c)
		return
	}

	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusAccepted, gin.H{"run_id": outcome.RunID})
}

// Confirm ------------------------------------------------------------------

type confirmRequest struct {
	Version         int64    `json:"version"`
	Name            string   `json:"name"`
	Topology        string   `json:"topology"`
	ExpectedMembers []string `json:"expected_members"`
}

func canonicalConfirmDigest(candidateID string, req confirmRequest) string {
	members := append([]string(nil), req.ExpectedMembers...)
	for i := range members {
		members[i] = strings.TrimSpace(members[i])
	}
	sort.Strings(members)
	var b strings.Builder
	fmt.Fprintf(&b, "candidate=%s\nversion=%d\nname=%s\ntopology=%s\nmembers=%s\n",
		candidateID, req.Version, strings.TrimSpace(req.Name), strings.ToLower(strings.TrimSpace(req.Topology)), strings.Join(members, ","))
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

type apiConflictError struct {
	Code    string
	Message string
	Fields  map[string]string
}

func (e *apiConflictError) Error() string { return e.Message }

func respondValidationError(c *gin.Context, err error) {
	var ve *asset.ValidationError
	if errors.As(err, &ve) {
		status := http.StatusConflict
		if ve.Code == "INVALID_ARGUMENT" {
			status = http.StatusUnprocessableEntity
		}
		fields := map[string]string{}
		for k, v := range ve.Fields {
			fields[k] = v
		}
		if len(ve.Conflicts) > 0 {
			var codes []string
			for _, cf := range ve.Conflicts {
				if cf.Blocking {
					codes = appendUnique(codes, cf.Code)
				}
			}
			sort.Strings(codes)
			if len(codes) > 0 && fields["conflicts"] == "" {
				fields["conflicts"] = strings.Join(codes, ",")
			}
		}
		RespondError(c, status, ve.Code, ve.Message, fields, false)
		return
	}
	RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid request", nil, false)
}

func respondIdempotencyConflict(c *gin.Context) {
	RespondError(c, http.StatusConflict, "IDEMPOTENCY_CONFLICT", "Idempotency-Key was already used with a different request", map[string]string{"Idempotency-Key": "already used"}, false)
}

// ConfirmCandidate handles POST /api/v1/candidates/{id}/confirm.
func (s *CandidateService) ConfirmCandidate(c *gin.Context) {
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
	var req confirmRequest
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid confirm request", map[string]string{"body": "version, name, topology and expected_members are required"}, false)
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
	rec, err := store.GetCandidate(ctx, db, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "candidate not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if !s.authorizeCandidate(c, access.ActionCandidateConfirm, rec, true) {
		return
	}
	reqDigest := canonicalConfirmDigest(rec.ID, req)

	// Fast replay path: verify current authorization above, then compare digest.
	if existing, err := store.FindRequestDedup(ctx, db, driver, subject.ID, CandidateConfirmOperation, idemKey); err == nil {
		if existing.RequestDigest != reqDigest {
			respondIdempotencyConflict(c)
			return
		}
		RespondOK(c, http.StatusOK, gin.H{"cluster_id": existing.ResourceID})
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		dbUnavailable(c)
		return
	}

	now := s.now()
	snapshot := asset.Snapshot{
		Candidate:        rec.CandidateData(),
		CurrentVersion:   int64(rec.Version),
		RequestedVersion: req.Version,
		ReviewStatus:     rec.ReviewStatus,
		ReviewExpiresAt:  rec.ReviewExpiresAt,
		Name:             strings.TrimSpace(req.Name),
		Topology:         strings.ToLower(strings.TrimSpace(req.Topology)),
		ExpectedMembers:  req.ExpectedMembers,
	}
	if err := asset.ValidateReview(snapshot, now); err != nil {
		respondValidationError(c, err)
		return
	}

	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		dbUnavailable(c)
		return
	}
	defer func() { _ = tx.Rollback() }()
	locked, err := store.GetCandidateForUpdate(ctx, tx, driver, rec.ID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "candidate not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	// Re-read dedup under the candidate lock to catch concurrent confirmations.
	if existing, err := store.FindRequestDedup(ctx, tx, driver, subject.ID, CandidateConfirmOperation, idemKey); err == nil {
		if existing.RequestDigest != reqDigest {
			respondIdempotencyConflict(c)
			return
		}
		_ = tx.Rollback()
		RespondOK(c, http.StatusOK, gin.H{"cluster_id": existing.ResourceID})
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		dbUnavailable(c)
		return
	}
	if locked.ConfirmedClusterID != "" {
		// Another confirmation won the race: return its cluster without
		// creating duplicate bindings or a second success audit.
		existingCluster := locked.ConfirmedClusterID
		if err := store.InsertRequestDedup(ctx, tx, driver, &store.RequestDedup{
			ActorID: subject.ID, Operation: CandidateConfirmOperation, IdemKey: idemKey,
			RequestDigest: reqDigest, ResourceType: "cluster", ResourceID: existingCluster, CreatedAt: now,
		}); err != nil {
			_ = tx.Rollback()
			if errors.Is(err, store.ErrConflict) {
				if existing, ferr := store.FindRequestDedup(ctx, db, driver, subject.ID, CandidateConfirmOperation, idemKey); ferr == nil {
					if existing.RequestDigest != reqDigest {
						respondIdempotencyConflict(c)
						return
					}
					RespondOK(c, http.StatusOK, gin.H{"cluster_id": existing.ResourceID})
					return
				}
			}
			dbUnavailable(c)
			return
		}
		if err := tx.Commit(); err != nil {
			dbUnavailable(c)
			return
		}
		RespondOK(c, http.StatusOK, gin.H{"cluster_id": existingCluster})
		return
	}
	// Re-validate the locked snapshot (version/expiry could have changed).
	now = s.now()
	snapshot = asset.Snapshot{
		Candidate:        locked.CandidateData(),
		CurrentVersion:   int64(locked.Version),
		RequestedVersion: req.Version,
		ReviewStatus:     locked.ReviewStatus,
		ReviewExpiresAt:  locked.ReviewExpiresAt,
		Name:             strings.TrimSpace(req.Name),
		Topology:         strings.ToLower(strings.TrimSpace(req.Topology)),
		ExpectedMembers:  req.ExpectedMembers,
	}
	if err := asset.ValidateReview(snapshot, now); err != nil {
		_ = tx.Rollback()
		respondValidationError(c, err)
		return
	}
	if err := store.InsertRequestDedup(ctx, tx, driver, &store.RequestDedup{
		ActorID: subject.ID, Operation: CandidateConfirmOperation, IdemKey: idemKey,
		RequestDigest: reqDigest, ResourceType: "cluster", ResourceID: "", CreatedAt: now,
	}); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, store.ErrConflict) {
			if existing, ferr := store.FindRequestDedup(ctx, db, driver, subject.ID, CandidateConfirmOperation, idemKey); ferr == nil {
				if existing.RequestDigest != reqDigest {
					respondIdempotencyConflict(c)
					return
				}
				RespondOK(c, http.StatusOK, gin.H{"cluster_id": existing.ResourceID})
				return
			}
		}
		dbUnavailable(c)
		return
	}
	clusterID, err := s.createClusterAssets(ctx, tx, driver, locked, snapshot, subject, now)
	if err != nil {
		_ = tx.Rollback()
		var ce *apiConflictError
		if errors.As(err, &ce) {
			RespondError(c, http.StatusConflict, ce.Code, ce.Message, ce.Fields, false)
			return
		}
		if errors.Is(err, store.ErrConflict) {
			RespondError(c, http.StatusConflict, "CONFLICT", "asset binding conflict", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	// Update the dedup resource reference to the created cluster.
	upd := store.Rebind(driver, `UPDATE request_dedup SET resource_id = ? WHERE actor_id = ? AND operation = ? AND idem_key = ?`)
	if _, err := tx.ExecContext(ctx, upd, clusterID, subject.ID, CandidateConfirmOperation, idemKey); err != nil {
		_ = tx.Rollback()
		dbUnavailable(c)
		return
	}
	if err := store.MarkCandidateConfirmed(ctx, tx, driver, locked.ID, clusterID, now); err != nil {
		_ = tx.Rollback()
		dbUnavailable(c)
		return
	}
	if err := store.InsertAuditEvent(ctx, tx, driver, &store.AuditEvent{
		RequestID:  RequestID(c),
		ActorID:    subject.ID,
		ActorName:  subject.Username,
		Action:     auditActionCandidateConfirm,
		TargetID:   clusterID,
		TargetType: access.TargetCluster,
		IDC:        locked.PrimaryIDCID,
		ProjectID:  locked.ProjectID,
		Result:     store.AuditSuccess,
		OccurredAt: now,
	}); err != nil {
		_ = tx.Rollback()
		dbUnavailable(c)
		return
	}
	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusCreated, gin.H{"cluster_id": clusterID})
}

func clusterIdentityFor(c asset.Candidate) string {
	var parts []string
	for _, m := range c.Members {
		if m.NodeID != "" {
			parts = append(parts, m.NodeID)
		} else {
			parts = append(parts, m.Endpoint)
		}
	}
	sort.Strings(parts)
	out := c.Topology + "|" + strings.Join(uniqueStrings(parts), ",")
	if len(out) > 255 {
		out = out[:255]
	}
	return out
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func appendUnique(list []string, item string) []string {
	for _, v := range list {
		if v == item {
			return list
		}
	}
	if item != "" {
		return append(list, item)
	}
	return list
}

func sanitizeAssetName(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 120 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "asset"
	}
	return out
}

// createClusterAssets writes the cluster, shards, instances, endpoint
// bindings, port claims, slot ranges and proxy groups inside tx.
func (s *CandidateService) createClusterAssets(ctx context.Context, tx store.DBTX, driver store.Driver, rec *store.CandidateRecord, snap asset.Snapshot, actor access.Subject, now time.Time) (string, error) {
	c := snap.Candidate
	name := strings.TrimSpace(snap.Name)
	idcID := rec.PrimaryIDCID
	if idcID == "" {
		return "", &apiConflictError{Code: "VALIDATION_FAILED", Message: "cluster members must belong to a single IDC", Fields: map[string]string{"idc_id": "mixed"}}
	}
	cluster := &store.Cluster{
		ProjectID:       rec.ProjectID,
		IDCID:           idcID,
		Name:            name,
		Engine:          c.Engine,
		Topology:        c.Topology,
		Status:          store.ClusterStatusActive,
		BindingVersion:  1,
		ClusterIdentity: clusterIdentityFor(c),
		CreatedBy:       actor.ID,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := store.CreateCluster(ctx, tx, driver, cluster); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return "", &apiConflictError{Code: "CONFLICT", Message: "cluster name already exists in this project and IDC", Fields: map[string]string{"name": "duplicate"}}
		}
		return "", err
	}
	// Build shards and instances.
	type pendingInstance struct {
		instance *store.Instance
		member   asset.Member
	}
	var created []pendingInstance
	shardByNode := map[string]string{}
	switch c.Topology {
	case asset.TopologyStandalone, asset.TopologyReplication:
		shard := &store.Shard{ClusterID: cluster.ID, ShardIndex: 0, SlotStart: -1, SlotEnd: -1, CreatedAt: now, UpdatedAt: now}
		if err := store.CreateShard(ctx, tx, driver, shard); err != nil {
			return "", err
		}
		for _, m := range c.Members {
			in := &store.Instance{
				ProjectID: rec.ProjectID, IDCID: m.IDCID, ClusterID: cluster.ID, ShardID: shard.ID,
				HostID: m.HostID, Port: m.Port, Engine: m.Engine, Version: m.Version, Role: m.Role,
				NodeID: m.NodeID, ProcessStartTime: m.ProcessStartTime, DataDir: m.DataDir, ManagementState: store.InstanceStateActive, BindingVersion: 1,
				ObservedRole: m.Role, ObservedVersion: m.Version, ObservedDataDir: m.DataDir, ObservedNodeID: m.NodeID,
				ObservedProcessStartTime: m.ProcessStartTime,
				ObservedAt:               &now, CreatedAt: now, UpdatedAt: now,
			}
			created = append(created, pendingInstance{instance: in, member: m})
		}
	case asset.TopologyCluster:
		shardIndex := 0
		type masterShard struct {
			shard  *store.Shard
			master asset.Member
		}
		var masters []masterShard
		for _, m := range c.Members {
			if m.Role != asset.RoleMaster {
				continue
			}
			slots := m.Slots
			if len(slots) == 0 && len(c.Members) == 1 {
				slots = c.SlotRanges
			}
			slotStart, slotEnd := -1, -1
			if len(slots) > 0 {
				slotStart, slotEnd = slots[0].Start, slots[0].End
				for _, sr := range slots[1:] {
					if sr.Start < slotStart {
						slotStart = sr.Start
					}
					if sr.End > slotEnd {
						slotEnd = sr.End
					}
				}
			}
			shard := &store.Shard{ClusterID: cluster.ID, ShardIndex: shardIndex, SlotStart: slotStart, SlotEnd: slotEnd, CreatedAt: now, UpdatedAt: now}
			if err := store.CreateShard(ctx, tx, driver, shard); err != nil {
				return "", err
			}
			shardIndex++
			shardByNode[m.NodeID] = shard.ID
			masters = append(masters, masterShard{shard: shard, master: m})
			mCopy := m
			in := &store.Instance{
				ProjectID: rec.ProjectID, IDCID: m.IDCID, ClusterID: cluster.ID, ShardID: shard.ID,
				HostID: m.HostID, Port: m.Port, Engine: m.Engine, Version: m.Version, Role: asset.RoleMaster,
				NodeID: m.NodeID, ProcessStartTime: m.ProcessStartTime, DataDir: m.DataDir, ManagementState: store.InstanceStateActive, BindingVersion: 1,
				ObservedRole: asset.RoleMaster, ObservedVersion: m.Version, ObservedDataDir: m.DataDir, ObservedNodeID: m.NodeID,
				ObservedProcessStartTime: m.ProcessStartTime,
				ObservedAt:               &now, CreatedAt: now, UpdatedAt: now,
			}
			created = append(created, pendingInstance{instance: in, member: mCopy})
		}
		for _, m := range c.Members {
			if m.Role != asset.RoleReplica {
				continue
			}
			shardID := shardByNode[m.MasterNodeID]
			if shardID == "" {
				return "", &apiConflictError{Code: "VALIDATION_FAILED", Message: "cluster replica is not attached to a confirmed master", Fields: map[string]string{"members": m.Identity()}}
			}
			in := &store.Instance{
				ProjectID: rec.ProjectID, IDCID: m.IDCID, ClusterID: cluster.ID, ShardID: shardID,
				HostID: m.HostID, Port: m.Port, Engine: m.Engine, Version: m.Version, Role: asset.RoleReplica,
				NodeID: m.NodeID, ProcessStartTime: m.ProcessStartTime, DataDir: m.DataDir, ManagementState: store.InstanceStateActive, BindingVersion: 1,
				ObservedRole: asset.RoleReplica, ObservedVersion: m.Version, ObservedDataDir: m.DataDir, ObservedNodeID: m.NodeID,
				ObservedProcessStartTime: m.ProcessStartTime,
				ObservedAt:               &now, CreatedAt: now, UpdatedAt: now,
			}
			created = append(created, pendingInstance{instance: in, member: m})
		}
		// Persist slot ranges for each master shard.
		for _, ms := range masters {
			slots := ms.master.Slots
			if len(slots) == 0 && len(c.Members) == 1 {
				slots = c.SlotRanges
			}
			for _, sr := range slots {
				if err := store.CreateSlotRange(ctx, tx, driver, &store.SlotRangeRow{
					ClusterID: cluster.ID, ShardID: ms.shard.ID, StartSlot: sr.Start, EndSlot: sr.End,
					BindingVersion: 1, CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					return "", err
				}
			}
		}
	default:
		return "", &apiConflictError{Code: "VALIDATION_FAILED", Message: "unsupported topology", Fields: map[string]string{"topology": c.Topology}}
	}
	for _, pi := range created {
		in := pi.instance
		if err := store.CreateInstance(ctx, tx, driver, in); err != nil {
			return "", err
		}
		if err := store.CreateEndpointBinding(ctx, tx, driver, &store.EndpointBinding{
			OwnerKind: store.OwnerKindInstance, OwnerID: in.ID, HostID: in.HostID, Port: in.Port,
			BindingVersion: in.BindingVersion, Status: store.BindingStatusActive, CreatedAt: now,
		}); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return "", &apiConflictError{Code: "BINDING_CONFLICT", Message: "endpoint is already bound", Fields: map[string]string{"host_id": in.HostID, "port": strconv.Itoa(in.Port)}}
			}
			return "", err
		}
		if err := store.ClaimPort(ctx, tx, driver, &store.PortClaim{
			HostID: in.HostID, Port: in.Port, OwnerKind: store.OwnerKindInstance, OwnerID: in.ID,
			BindingVersion: in.BindingVersion, ClaimedAt: now,
		}); err != nil {
			if errors.Is(err, store.ErrConflict) {
				return "", &apiConflictError{Code: "BINDING_CONFLICT", Message: "host port is already bound to another endpoint", Fields: map[string]string{"host_id": in.HostID, "port": strconv.Itoa(in.Port)}}
			}
			return "", err
		}
	}
	// Proxy group (optional; one group per confirmed cluster for discovered
	// proxies) and proxy instances share the same port occupation domain.
	if len(c.Proxies) > 0 {
		group := &store.ProxyGroup{
			ClusterID: cluster.ID, ProjectID: rec.ProjectID, IDCID: idcID,
			Name: sanitizeAssetName(name + "-proxy"), Status: store.ProxyGroupStatusActive,
			BindingVersion: 1, CreatedBy: actor.ID, CreatedAt: now, UpdatedAt: now,
		}
		if err := store.CreateProxyGroup(ctx, tx, driver, group); err != nil {
			return "", err
		}
		for _, p := range c.Proxies {
			if p.HostID == "" || p.Port <= 0 {
				continue
			}
			pi := &store.ProxyInstance{
				ProxyGroupID: group.ID, ProjectID: rec.ProjectID, IDCID: p.IDCID,
				HostID: p.HostID, Port: p.Port, Engine: p.Engine, Version: p.Version,
				ManagementState: store.InstanceStateActive, BindingVersion: 1, CreatedAt: now, UpdatedAt: now,
			}
			if err := store.CreateProxyInstance(ctx, tx, driver, pi); err != nil {
				return "", err
			}
			if err := store.CreateEndpointBinding(ctx, tx, driver, &store.EndpointBinding{
				OwnerKind: store.OwnerKindProxy, OwnerID: pi.ID, HostID: pi.HostID, Port: pi.Port,
				BindingVersion: pi.BindingVersion, Status: store.BindingStatusActive, CreatedAt: now,
			}); err != nil {
				return "", err
			}
			if err := store.ClaimPort(ctx, tx, driver, &store.PortClaim{
				HostID: pi.HostID, Port: pi.Port, OwnerKind: store.OwnerKindProxy, OwnerID: pi.ID,
				BindingVersion: pi.BindingVersion, ClaimedAt: now,
			}); err != nil {
				if errors.Is(err, store.ErrConflict) {
					return "", &apiConflictError{Code: "BINDING_CONFLICT", Message: "proxy port conflicts with an existing binding", Fields: map[string]string{"host_id": pi.HostID, "port": strconv.Itoa(pi.Port)}}
				}
				return "", err
			}
		}
	}
	return cluster.ID, nil
}

// Detach -------------------------------------------------------------------

type detachRequest struct {
	Reason string `json:"reason"`
}

// DetachCluster handles POST /api/v1/clusters/{id}/detach. It only releases
// platform bindings and retires the logical cluster; no Minion work is sent
// and no data or files are removed.
func (s *CandidateService) DetachCluster(c *gin.Context) {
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
	var req detachRequest
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := decodeJSONBody(c.Request.Body, &req); err != nil {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid detach request", map[string]string{"body": "optional reason"}, false)
			return
		}
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if len(req.Reason) > 255 {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "reason is too long", map[string]string{"reason": "max 255"}, false)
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
	cluster, err := store.GetCluster(ctx, db, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "cluster not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	targets := []access.Target{{Kind: access.TargetCluster, ID: cluster.ID, IDC: cluster.IDCID, ProjectID: cluster.ProjectID}}
	instances, err := store.ListInstancesByCluster(ctx, db, driver, cluster.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	for _, in := range instances {
		targets = append(targets, access.Target{Kind: access.TargetHost, ID: in.HostID, IDC: in.IDCID, ProjectID: cluster.ProjectID})
	}
	if err := s.Auth.AuthorizeTargets(c, access.ActionClusterDetach, targets); err != nil {
		s.Auth.RespondPolicyError(c, err, true)
		return
	}
	reqDigest := sha256Hex("cluster.detach\n" + cluster.ID + "\n" + req.Reason)
	if existing, err := store.FindRequestDedup(ctx, db, driver, subject.ID, "cluster.detach", idemKey); err == nil {
		if existing.RequestDigest != reqDigest {
			respondIdempotencyConflict(c)
			return
		}
		RespondOK(c, http.StatusOK, gin.H{"cluster_id": cluster.ID, "detached": true})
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
	locked, err := store.GetClusterForUpdate(ctx, tx, driver, cluster.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	if err := store.InsertRequestDedup(ctx, tx, driver, &store.RequestDedup{
		ActorID: subject.ID, Operation: "cluster.detach", IdemKey: idemKey,
		RequestDigest: reqDigest, ResourceType: "cluster", ResourceID: cluster.ID, CreatedAt: now,
	}); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, store.ErrConflict) {
			if existing, ferr := store.FindRequestDedup(ctx, db, driver, subject.ID, "cluster.detach", idemKey); ferr == nil {
				if existing.RequestDigest != reqDigest {
					respondIdempotencyConflict(c)
					return
				}
				RespondOK(c, http.StatusOK, gin.H{"cluster_id": cluster.ID, "detached": true})
				return
			}
		}
		dbUnavailable(c)
		return
	}
	if locked.Status != store.ClusterStatusDetached {
		if !canDetachCluster(c, ctx, tx, driver, locked.ID) {
			return
		}
		if _, err := store.MarkClusterDetached(ctx, tx, driver, cluster.ID, req.Reason, now); err != nil {
			dbUnavailable(c)
			return
		}
		if err := store.ReleaseEndpointBindingsByCluster(ctx, tx, driver, cluster.ID, "cluster_detached", now); err != nil {
			dbUnavailable(c)
			return
		}
		if _, err := store.ReleasePortClaimsByCluster(ctx, tx, driver, cluster.ID, now); err != nil {
			dbUnavailable(c)
			return
		}
		// Retire active instances while preserving rows/history.
		rows, err := store.ListInstancesByCluster(ctx, tx, driver, cluster.ID)
		if err != nil {
			dbUnavailable(c)
			return
		}
		for _, in := range rows {
			if _, err := store.RetireInstance(ctx, tx, driver, in.ID, "cluster_detached", now); err != nil && !errors.Is(err, store.ErrNotFound) {
				dbUnavailable(c)
				return
			}
		}
		// Retire proxy groups and instances attached to the cluster.
		groups, err := store.ListProxyGroupsByCluster(ctx, tx, driver, cluster.ID)
		if err != nil {
			dbUnavailable(c)
			return
		}
		for _, g := range groups {
			if g.Status == store.ProxyGroupStatusDetached {
				continue
			}
			if _, err := store.MarkProxyGroupDetached(ctx, tx, driver, g.ID, "cluster_detached", now); err != nil {
				if !errors.Is(err, store.ErrConflict) && !errors.Is(err, store.ErrNotFound) {
					dbUnavailable(c)
					return
				}
			}
			if err := store.RetireProxyInstancesByGroup(ctx, tx, driver, g.ID, "cluster_detached", now); err != nil {
				dbUnavailable(c)
				return
			}
		}
		if err := store.InsertAuditEvent(ctx, tx, driver, &store.AuditEvent{
			RequestID: RequestID(c), ActorID: subject.ID, ActorName: subject.Username,
			Action: auditActionClusterDetach, TargetID: cluster.ID, TargetType: access.TargetCluster,
			IDC: cluster.IDCID, ProjectID: cluster.ProjectID, Result: store.AuditSuccess, OccurredAt: now,
		}); err != nil {
			dbUnavailable(c)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusOK, gin.H{"cluster_id": cluster.ID, "detached": true})
}

func canDetachCluster(c *gin.Context, ctx context.Context, tx *sql.Tx, driver store.Driver, clusterID string) bool {
	isolated, err := store.ClusterHasIsolatedInstanceForUpdate(ctx, tx, driver, clusterID)
	if err != nil {
		dbUnavailable(c)
		return false
	}
	if isolated {
		RespondError(c, http.StatusConflict, "INSTANCE_ISOLATED", "resolve isolated instances before detaching", nil, false)
		return false
	}
	return true
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// DetachProxyGroup handles POST /api/v1/proxy-groups/{id}/detach. Only the
// proxy group's platform binding is released; the backend cluster and its
// instances remain bound and no Minion work is sent.
func (s *CandidateService) DetachProxyGroup(c *gin.Context) {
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
	var req detachRequest
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		if err := decodeJSONBody(c.Request.Body, &req); err != nil {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid detach request", nil, false)
			return
		}
	}
	req.Reason = strings.TrimSpace(req.Reason)
	if len(req.Reason) > 255 {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "reason is too long", nil, false)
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
	group, err := store.GetProxyGroup(ctx, db, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "proxy group not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	targets := []access.Target{{Kind: access.TargetCluster, ID: group.ClusterID, IDC: group.IDCID, ProjectID: group.ProjectID}}
	if err := s.Auth.AuthorizeTargets(c, access.ActionClusterDetach, targets); err != nil {
		s.Auth.RespondPolicyError(c, err, true)
		return
	}
	reqDigest := sha256Hex("proxy_group.detach\n" + group.ID + "\n" + req.Reason)
	if existing, err := store.FindRequestDedup(ctx, db, driver, subject.ID, "proxy_group.detach", idemKey); err == nil {
		if existing.RequestDigest != reqDigest {
			respondIdempotencyConflict(c)
			return
		}
		RespondOK(c, http.StatusOK, gin.H{"proxy_group_id": group.ID, "detached": true})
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
	// Both detach paths lock the cluster before its dependents.
	if _, err := store.GetClusterForUpdate(ctx, tx, driver, group.ClusterID); err != nil {
		dbUnavailable(c)
		return
	}
	locked, err := store.GetProxyGroupForUpdate(ctx, tx, driver, group.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	if err := store.InsertRequestDedup(ctx, tx, driver, &store.RequestDedup{
		ActorID: subject.ID, Operation: "proxy_group.detach", IdemKey: idemKey,
		RequestDigest: reqDigest, ResourceType: "proxy_group", ResourceID: group.ID, CreatedAt: now,
	}); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, store.ErrConflict) {
			if existing, ferr := store.FindRequestDedup(ctx, db, driver, subject.ID, "proxy_group.detach", idemKey); ferr == nil {
				if existing.RequestDigest != reqDigest {
					respondIdempotencyConflict(c)
					return
				}
				RespondOK(c, http.StatusOK, gin.H{"proxy_group_id": group.ID, "detached": true})
				return
			}
		}
		dbUnavailable(c)
		return
	}
	if locked.Status != store.ProxyGroupStatusDetached {
		if !canDetachCluster(c, ctx, tx, driver, locked.ClusterID) {
			return
		}
		if _, err := store.MarkProxyGroupDetached(ctx, tx, driver, group.ID, req.Reason, now); err != nil {
			if !errors.Is(err, store.ErrConflict) {
				dbUnavailable(c)
				return
			}
		}
		if err := store.ReleaseEndpointBindingsByProxyGroup(ctx, tx, driver, group.ID, "proxy_group_detached", now); err != nil {
			dbUnavailable(c)
			return
		}
		if _, err := store.ReleasePortClaimsByProxyGroup(ctx, tx, driver, group.ID, now); err != nil {
			dbUnavailable(c)
			return
		}
		if err := store.RetireProxyInstancesByGroup(ctx, tx, driver, group.ID, "proxy_group_detached", now); err != nil {
			dbUnavailable(c)
			return
		}
		if err := store.InsertAuditEvent(ctx, tx, driver, &store.AuditEvent{
			RequestID: RequestID(c), ActorID: subject.ID, ActorName: subject.Username,
			Action: auditActionProxyGroupDetach, TargetID: group.ID, TargetType: "proxy_group",
			IDC: group.IDCID, ProjectID: group.ProjectID, Result: store.AuditSuccess, OccurredAt: now,
		}); err != nil {
			dbUnavailable(c)
			return
		}
	}
	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusOK, gin.H{"proxy_group_id": group.ID, "detached": true})
}

// ReconcileInstance is implemented in reconcile.go (BE-07) using the
// Reconciler helper. The method is declared here to keep candidate routes in
// one place.
