package master

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"dux/internal/domain/access"
	"dux/internal/master/gateway"
	"dux/internal/store"
)

const auditActionHostCreate = "host.create"
const auditActionHostApprove = "host.approve"
const auditActionHostDisable = "host.disable"
const auditActionCertRegister = "host.certificate.register"
const auditActionIDCCreate = "idc.create"

var fingerprintPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var idcNamePattern = regexp.MustCompile(`^[^\x00-\x1f]{1,128}$`)

// HostService implements IDC and host inventory APIs plus certificate
// registration, approval and disabling.
type HostService struct {
	DB             DBProvider
	Auth           *AuthService
	Gateway        *gateway.Server
	Clock          func() time.Time
	OfflineTimeout time.Duration
	Logger         *slog.Logger
}

// NewHostService builds a HostService with defaults.
func NewHostService(db DBProvider, auth *AuthService, gw *gateway.Server, clock func() time.Time, offlineTimeout time.Duration, logger *slog.Logger) *HostService {
	if clock == nil {
		clock = time.Now
	}
	if offlineTimeout <= 0 {
		offlineTimeout = gateway.DefaultOfflineTimeout
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &HostService{
		DB:             db,
		Auth:           auth,
		Gateway:        gw,
		Clock:          clock,
		OfflineTimeout: offlineTimeout,
		Logger:         logger,
	}
}

func (s *HostService) now() time.Time {
	return s.Clock().UTC().Truncate(time.Microsecond)
}

// RegisterRoutes wires IDC and host endpoints.
func (s *HostService) RegisterRoutes(r *gin.Engine) {
	r.GET("/api/v1/idcs", s.Auth.Require(access.ActionIDCRead), s.ListIDCs)
	r.POST("/api/v1/idcs", s.Auth.Require(access.ActionIDCManage), s.CreateIDC)

	r.GET("/api/v1/hosts", s.Auth.Require(access.ActionHostRead), s.ListHosts)
	r.POST("/api/v1/hosts", s.Auth.Require(access.ActionHostManage), s.CreateHost)
	r.GET("/api/v1/hosts/:id", s.Auth.Require(access.ActionHostRead), s.GetHost)
	r.POST("/api/v1/hosts/:id/approve", s.Auth.Require(access.ActionHostApprove), s.ApproveHost)
	r.POST("/api/v1/hosts/:id/certificates", s.Auth.Require(access.ActionHostCertManage), s.RegisterCertificate)
	r.POST("/api/v1/hosts/:id/disable", s.Auth.Require(access.ActionHostDisable), s.DisableHost)
}

// DTOs ---------------------------------------------------------------------

// IDCDTO is the API view of an IDC.
type IDCDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// CertificateDTO is a redacted certificate registration view.
type CertificateDTO struct {
	ID           string  `json:"id"`
	HostID       string  `json:"host_id"`
	Fingerprint  string  `json:"fingerprint"`
	Purpose      string  `json:"purpose"`
	NotBefore    string  `json:"not_before"`
	NotAfter     string  `json:"not_after"`
	RegisteredAt string  `json:"registered_at"`
	RegisteredBy string  `json:"registered_by"`
	RevokedAt    *string `json:"revoked_at"`
	RevokedBy    string  `json:"revoked_by"`
}

// ConnectionDTO is the derived Minion connection state.
type ConnectionDTO struct {
	Status                 string  `json:"status"`
	Online                 bool    `json:"online"`
	Epoch                  int64   `json:"epoch"`
	GatewayID              string  `json:"gateway_id"`
	LastSeen               *string `json:"last_seen"`
	CertificateFingerprint string  `json:"certificate_fingerprint"`
}

// HostDTO is the API view of a host.
type HostDTO struct {
	ID                    string           `json:"id"`
	IDCID                 string           `json:"idc_id"`
	RackID                string           `json:"rack_id"`
	Name                  string           `json:"name"`
	Mode                  string           `json:"mode"`
	Maintenance           bool             `json:"maintenance"`
	Status                string           `json:"status"`
	AgentVersion          string           `json:"agent_version"`
	ProtocolMajor         int              `json:"protocol_major"`
	ProtocolMinor         int              `json:"protocol_minor"`
	Capabilities          []string         `json:"capabilities"`
	CreatedAt             string           `json:"created_at"`
	UpdatedAt             string           `json:"updated_at"`
	ApprovedAt            *string          `json:"approved_at"`
	ApprovedBy            string           `json:"approved_by"`
	DisabledAt            *string          `json:"disabled_at"`
	DisabledBy            string           `json:"disabled_by"`
	Connection            ConnectionDTO    `json:"connection"`
	HasRuntimeCertificate bool             `json:"has_runtime_certificate"`
	Certificates          []CertificateDTO `json:"certificates,omitempty"`
}

func idcDTO(idc store.IDC) IDCDTO {
	return IDCDTO{
		ID:        idc.ID,
		Name:      idc.Name,
		CreatedAt: idc.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt: idc.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

func certificateDTO(c store.MinionCertificate) CertificateDTO {
	dto := CertificateDTO{
		ID:           c.ID,
		HostID:       c.HostID,
		Fingerprint:  c.Fingerprint,
		Purpose:      c.Purpose,
		NotBefore:    c.NotBefore.UTC().Format(time.RFC3339),
		NotAfter:     c.NotAfter.UTC().Format(time.RFC3339),
		RegisteredAt: c.RegisteredAt.UTC().Format(time.RFC3339),
		RegisteredBy: c.RegisteredBy,
		RevokedBy:    c.RevokedBy,
	}
	if c.RevokedAt != nil {
		t := c.RevokedAt.UTC().Format(time.RFC3339)
		dto.RevokedAt = &t
	}
	return dto
}

func formatTimePtr(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func (s *HostService) refreshStale(ctx context.Context, db store.DBTX) {
	now := s.now()
	cutoff := now.Add(-s.OfflineTimeout)
	if _, err := store.MarkStaleSessions(ctx, db, s.DB.Driver(), cutoff, now); err != nil {
		s.Logger.Warn("mark stale sessions failed", "error", "database error")
	}
}

func (s *HostService) hostDTO(ctx context.Context, db store.DBTX, hv store.HostView, includeCerts bool) (HostDTO, error) {
	driver := s.DB.Driver()
	now := s.now()
	hasRuntime, err := store.HasUsableRuntimeCertificate(ctx, db, driver, hv.ID, now)
	if err != nil {
		return HostDTO{}, err
	}
	conn := ConnectionDTO{Status: "never_connected"}
	if hv.Session != nil {
		lastSeen := hv.Session.LastSeen.UTC().Format(time.RFC3339)
		conn = ConnectionDTO{
			Status:                 hv.Session.Status,
			Online:                 hv.Session.Status == store.SessionStatusOnline,
			Epoch:                  hv.Session.Epoch,
			GatewayID:              hv.Session.GatewayID,
			LastSeen:               &lastSeen,
			CertificateFingerprint: hv.Session.CertificateFingerprint,
		}
	}
	if hv.Status == store.HostStatusDisabled {
		conn.Status = "disabled"
		conn.Online = false
	}
	dto := HostDTO{
		ID:                    hv.ID,
		IDCID:                 hv.IDCID,
		RackID:                hv.RackID,
		Name:                  hv.Name,
		Mode:                  hv.Mode,
		Maintenance:           hv.Maintenance,
		Status:                hv.Status,
		AgentVersion:          hv.AgentVersion,
		ProtocolMajor:         hv.ProtocolMajor,
		ProtocolMinor:         hv.ProtocolMinor,
		Capabilities:          hv.Capabilities,
		CreatedAt:             hv.CreatedAt.UTC().Format(time.RFC3339),
		UpdatedAt:             hv.UpdatedAt.UTC().Format(time.RFC3339),
		ApprovedAt:            formatTimePtr(hv.ApprovedAt),
		ApprovedBy:            hv.ApprovedBy,
		DisabledAt:            formatTimePtr(hv.DisabledAt),
		DisabledBy:            hv.DisabledBy,
		Connection:            conn,
		HasRuntimeCertificate: hasRuntime,
	}
	if includeCerts {
		certs, err := store.ListCertificatesByHost(ctx, db, driver, hv.ID)
		if err != nil {
			return HostDTO{}, err
		}
		dto.Certificates = make([]CertificateDTO, 0, len(certs))
		for _, c := range certs {
			dto.Certificates = append(dto.Certificates, certificateDTO(c))
		}
	}
	return dto, nil
}

func (s *HostService) auditSuccess(c *gin.Context, q store.DBTX, actor access.Subject, action, targetID, targetType, idcID string, now time.Time) error {
	return store.InsertAuditEvent(context.Background(), q, s.DB.Driver(), &store.AuditEvent{
		RequestID:  RequestID(c),
		ActorID:    actor.ID,
		ActorName:  actor.Username,
		Action:     action,
		TargetID:   targetID,
		TargetType: targetType,
		IDC:        idcID,
		Result:     store.AuditSuccess,
		OccurredAt: now,
	})
}

func dbUnavailable(c *gin.Context) {
	RespondError(c, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "metadata database is unavailable", nil, true)
}

func (s *HostService) ctxTimeout(c *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Request.Context(), 5*time.Second)
}

// IDC handlers -------------------------------------------------------------

// ListIDCs handles GET /api/v1/idcs.
func (s *HostService) ListIDCs(c *gin.Context) {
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
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	idcs, err := store.ListIDCs(ctx, db, s.DB.Driver())
	if err != nil {
		dbUnavailable(c)
		return
	}
	scope := computeIDCScope(subject, access.ActionIDCRead, s.now())
	items := make([]IDCDTO, 0, len(idcs))
	for _, idc := range idcs {
		if !scope.allows(idc.ID) {
			continue
		}
		items = append(items, idcDTO(idc))
	}
	RespondOK(c, http.StatusOK, gin.H{"items": items, "next_cursor": nil})
}

// CreateIDC handles POST /api/v1/idcs.
func (s *HostService) CreateIDC(c *gin.Context) {
	subject, _ := currentSubject(c)
	if err := s.Auth.AuthorizeTargets(c, access.ActionIDCManage, []access.Target{{Kind: access.TargetIDC, ID: "", IDC: ""}}); err != nil {
		s.Auth.RespondPolicyError(c, err, false)
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid idc request", nil, false)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || !idcNamePattern.MatchString(name) {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "name is required (1-128 printable characters)", map[string]string{"name": "required"}, false)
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
	now := s.now()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		dbUnavailable(c)
		return
	}
	defer func() { _ = tx.Rollback() }()
	idc := &store.IDC{Name: name, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateIDC(ctx, tx, driver, idc); err != nil {
		if errors.Is(err, store.ErrConflict) {
			RespondError(c, http.StatusConflict, "CONFLICT", "idc name already exists", map[string]string{"name": "duplicate"}, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if err := s.auditSuccess(c, tx, subject, auditActionIDCCreate, idc.ID, "idc", idc.ID, now); err != nil {
		dbUnavailable(c)
		return
	}
	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusCreated, idcDTO(*idc))
}

// Host handlers ------------------------------------------------------------

// ListHosts handles GET /api/v1/hosts.
func (s *HostService) ListHosts(c *gin.Context) {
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
	idcFilter := strings.TrimSpace(c.Query("idc_id"))
	statusFilter := strings.TrimSpace(c.Query("status"))
	if statusFilter != "" && statusFilter != store.HostStatusPendingApproval && statusFilter != store.HostStatusApproved && statusFilter != store.HostStatusDisabled {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid status filter", map[string]string{"status": "pending_approval|approved|disabled"}, false)
		return
	}
	limit := 50
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "limit must be between 1 and 200", map[string]string{"limit": "range 1-200"}, false)
			return
		}
		limit = n
	}
	scope := computeIDCScope(subject, access.ActionHostRead, s.now())
	if idcFilter != "" && !scope.allows(idcFilter) {
		RespondOK(c, http.StatusOK, gin.H{"items": []HostDTO{}, "next_cursor": nil})
		return
	}
	if !scope.unrestricted && len(scope.ids) == 0 {
		RespondOK(c, http.StatusOK, gin.H{"items": []HostDTO{}, "next_cursor": nil})
		return
	}
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	s.refreshStale(ctx, db)
	fp := listCursorFingerprint(subject.ID, idcFilter, statusFilter)
	var beforeTime *time.Time
	var beforeID string
	if raw := strings.TrimSpace(c.Query("cursor")); raw != "" {
		t, id, err := decodeListCursor(raw, fp)
		if err != nil {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_CURSOR", "cursor is invalid or expired", nil, false)
			return
		}
		beforeTime = &t
		beforeID = id
	}
	views, err := store.ListHosts(ctx, db, s.DB.Driver(), store.HostFilter{
		IDCID:         idcFilter,
		Status:        statusFilter,
		Unrestricted:  scope.unrestricted,
		AllowedIDCs:   scope.ids,
		Limit:         limit + 1,
		BeforeCreated: beforeTime,
		BeforeID:      beforeID,
	})
	if err != nil {
		dbUnavailable(c)
		return
	}
	var nextCursor any
	if len(views) > limit {
		views = views[:limit]
		last := views[len(views)-1]
		c := encodeListCursor(last.CreatedAt, last.ID, fp)
		nextCursor = c
	}
	items := make([]HostDTO, 0, len(views))
	for _, hv := range views {
		dto, err := s.hostDTO(ctx, db, hv, false)
		if err != nil {
			dbUnavailable(c)
			return
		}
		items = append(items, dto)
	}
	RespondOK(c, http.StatusOK, gin.H{"items": items, "next_cursor": nextCursor})
}

// CreateHost handles POST /api/v1/hosts.
func (s *HostService) CreateHost(c *gin.Context) {
	subject, _ := currentSubject(c)
	idemKey := strings.TrimSpace(c.GetHeader("Idempotency-Key"))
	if idemKey == "" || len(idemKey) > 128 {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "Idempotency-Key header is required (1-128 characters)", map[string]string{"Idempotency-Key": "required"}, false)
		return
	}
	var req struct {
		IDCID  string `json:"idc_id"`
		RackID string `json:"rack_id"`
		Name   string `json:"name"`
		Mode   string `json:"mode"`
	}
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid host request", nil, false)
		return
	}
	req.IDCID = strings.TrimSpace(req.IDCID)
	req.Name = strings.TrimSpace(req.Name)
	req.RackID = strings.TrimSpace(req.RackID)
	if req.IDCID == "" {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "idc_id is required", map[string]string{"idc_id": "required"}, false)
		return
	}
	if req.Name == "" || !idcNamePattern.MatchString(req.Name) {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "name is required (1-128 printable characters)", map[string]string{"name": "required"}, false)
		return
	}
	if req.Mode == "" {
		req.Mode = store.HostModeShared
	}
	switch req.Mode {
	case store.HostModeShared, store.HostModeExclusive, store.HostModeForbidden:
	default:
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid host mode", map[string]string{"mode": "shared|exclusive|forbidden"}, false)
		return
	}
	if len(req.RackID) > 36 {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "rack_id is too long", nil, false)
		return
	}
	if err := s.Auth.AuthorizeTargets(c, access.ActionHostManage, []access.Target{{Kind: access.TargetHost, ID: "", IDC: req.IDCID}}); err != nil {
		s.Auth.RespondPolicyError(c, err, false)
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
	now := s.now()
	body, _ := json.Marshal(req)
	digest := sha256Hex(string(body))
	const operation = "host.create"
	replay := func() bool {
		existing, err := store.FindRequestDedup(ctx, db, driver, subject.ID, operation, idemKey)
		if errors.Is(err, store.ErrNotFound) {
			return false
		}
		if err != nil {
			dbUnavailable(c)
			return true
		}
		if existing.RequestDigest != digest {
			respondIdempotencyConflict(c)
			return true
		}
		s.respondCreatedHost(c, ctx, db, existing.ResourceID)
		return true
	}
	if replay() {
		return
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		dbUnavailable(c)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := store.GetIDCByID(ctx, tx, driver, req.IDCID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "idc not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if req.RackID != "" {
		rack, err := store.GetRackByID(ctx, tx, driver, req.RackID)
		if err != nil || rack.IDCID != req.IDCID {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "rack does not belong to idc", map[string]string{"rack_id": "invalid"}, false)
			return
		}
	}
	host := &store.Host{
		ID:        uuid.NewString(),
		IDCID:     req.IDCID,
		RackID:    req.RackID,
		Name:      req.Name,
		Mode:      req.Mode,
		Status:    store.HostStatusPendingApproval,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := store.InsertRequestDedup(ctx, tx, driver, &store.RequestDedup{
		ActorID: subject.ID, Operation: operation, IdemKey: idemKey, RequestDigest: digest,
		ResourceType: "host", ResourceID: host.ID, CreatedAt: now,
	}); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, store.ErrConflict) && replay() {
			return
		}
		dbUnavailable(c)
		return
	}
	if err := store.CreateHost(ctx, tx, driver, host); err != nil {
		if errors.Is(err, store.ErrConflict) {
			RespondError(c, http.StatusConflict, "CONFLICT", "host already exists", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if err := s.auditSuccess(c, tx, subject, auditActionHostCreate, host.ID, "host", host.IDCID, now); err != nil {
		dbUnavailable(c)
		return
	}
	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	s.respondCreatedHost(c, ctx, db, host.ID)
}

func (s *HostService) respondCreatedHost(c *gin.Context, ctx context.Context, db *sql.DB, hostID string) {
	hv, err := store.GetHostByID(ctx, db, s.DB.Driver(), hostID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	dto, err := s.hostDTO(ctx, db, *hv, true)
	if err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusCreated, dto)
}

func (s *HostService) loadHostAuthorized(c *gin.Context, action string) (*store.HostView, bool) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "host id is required", nil, false)
		return nil, false
	}
	db := currentDB(c)
	if db == nil {
		dbUnavailable(c)
		return nil, false
	}
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	hv, err := store.GetHostByID(ctx, db, s.DB.Driver(), id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "host not found", nil, false)
			return nil, false
		}
		dbUnavailable(c)
		return nil, false
	}
	if err := s.Auth.AuthorizeTargets(c, action, []access.Target{{Kind: access.TargetHost, ID: hv.ID, IDC: hv.IDCID}}); err != nil {
		s.Auth.RespondPolicyError(c, err, true)
		return nil, false
	}
	return hv, true
}

// GetHost handles GET /api/v1/hosts/{id}.
func (s *HostService) GetHost(c *gin.Context) {
	hv, ok := s.loadHostAuthorized(c, access.ActionHostRead)
	if !ok {
		return
	}
	db := currentDB(c)
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	s.refreshStale(ctx, db)
	hv, err := store.GetHostByID(ctx, db, s.DB.Driver(), hv.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	dto, err := s.hostDTO(ctx, db, *hv, true)
	if err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusOK, dto)
}

// ApproveHost handles POST /api/v1/hosts/{id}/approve.
func (s *HostService) ApproveHost(c *gin.Context) {
	subject, _ := currentSubject(c)
	hv, ok := s.loadHostAuthorized(c, access.ActionHostApprove)
	if !ok {
		return
	}
	if hv.Status == store.HostStatusDisabled {
		RespondError(c, http.StatusConflict, "HOST_DISABLED", "disabled host cannot be approved", nil, false)
		return
	}
	if hv.Status != store.HostStatusPendingApproval {
		RespondError(c, http.StatusConflict, "INVALID_STATE", "host is not pending approval", nil, false)
		return
	}
	db := currentDB(c)
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	driver := s.DB.Driver()
	now := s.now()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		dbUnavailable(c)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if err := store.ApproveHost(ctx, tx, driver, hv.ID, subject.ID, now); err != nil {
		if errors.Is(err, store.ErrConflict) {
			RespondError(c, http.StatusConflict, "INVALID_STATE", "host is not pending approval", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if err := s.auditSuccess(c, tx, subject, auditActionHostApprove, hv.ID, "host", hv.IDCID, now); err != nil {
		dbUnavailable(c)
		return
	}
	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	updated, err := store.GetHostByID(ctx, db, driver, hv.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	dto, err := s.hostDTO(ctx, db, *updated, true)
	if err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusOK, dto)
}

// RegisterCertificate handles POST /api/v1/hosts/{id}/certificates.
func (s *HostService) RegisterCertificate(c *gin.Context) {
	subject, _ := currentSubject(c)
	hv, ok := s.loadHostAuthorized(c, access.ActionHostCertManage)
	if !ok {
		return
	}
	var req struct {
		Purpose     string  `json:"purpose"`
		Fingerprint string  `json:"fingerprint"`
		NotBefore   *string `json:"not_before"`
		NotAfter    string  `json:"not_after"`
	}
	if err := decodeJSONBody(c.Request.Body, &req); err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "invalid certificate request", nil, false)
		return
	}
	req.Purpose = strings.ToLower(strings.TrimSpace(req.Purpose))
	if req.Purpose != store.CertPurposeRegister && req.Purpose != store.CertPurposeRuntime {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "purpose must be register or runtime", map[string]string{"purpose": "register|runtime"}, false)
		return
	}
	fp := strings.ToLower(strings.TrimSpace(req.Fingerprint))
	if !fingerprintPattern.MatchString(fp) {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "fingerprint must be a lowercase or uppercase SHA-256 hex digest", map[string]string{"fingerprint": "64 hex characters"}, false)
		return
	}
	now := s.now()
	notAfter, err := time.Parse(time.RFC3339, strings.TrimSpace(req.NotAfter))
	if err != nil {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "not_after must be RFC3339", map[string]string{"not_after": "RFC3339"}, false)
		return
	}
	notAfter = notAfter.UTC().Truncate(time.Microsecond)
	if !notAfter.After(now) {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "not_after must be in the future", map[string]string{"not_after": "must be in the future"}, false)
		return
	}
	notBefore := now
	if req.NotBefore != nil && strings.TrimSpace(*req.NotBefore) != "" {
		t, err := time.Parse(time.RFC3339, strings.TrimSpace(*req.NotBefore))
		if err != nil {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "not_before must be RFC3339", map[string]string{"not_before": "RFC3339"}, false)
			return
		}
		notBefore = t.UTC().Truncate(time.Microsecond)
	}
	if !notBefore.Before(notAfter) {
		RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "not_before must be before not_after", nil, false)
		return
	}
	if hv.Status == store.HostStatusDisabled {
		RespondError(c, http.StatusConflict, "HOST_DISABLED", "disabled host cannot register certificates", nil, false)
		return
	}
	if req.Purpose == store.CertPurposeRuntime && hv.Status != store.HostStatusApproved {
		RespondError(c, http.StatusConflict, "HOST_NOT_APPROVED", "host must be approved before registering a runtime certificate", nil, false)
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
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		dbUnavailable(c)
		return
	}
	defer func() { _ = tx.Rollback() }()
	if req.Purpose == store.CertPurposeRuntime {
		active, err := store.CountActiveRuntimeCertificates(ctx, tx, driver, hv.ID)
		if err != nil {
			dbUnavailable(c)
			return
		}
		if active >= 2 {
			RespondError(c, http.StatusConflict, "CERT_OVERLAP_LIMIT", "at most two runtime certificates may overlap during rotation", nil, false)
			return
		}
	}
	// Validate fingerprint uniqueness globally (a reused certificate cannot
	// overwrite another host's identity).
	if existing, err := store.GetCertificateByFingerprint(ctx, tx, driver, fp); err == nil {
		_ = existing
		RespondError(c, http.StatusConflict, "FINGERPRINT_CONFLICT", "certificate fingerprint is already registered", map[string]string{"fingerprint": "already registered"}, false)
		return
	} else if !errors.Is(err, store.ErrNotFound) {
		dbUnavailable(c)
		return
	}
	cert := &store.MinionCertificate{
		HostID:       hv.ID,
		Fingerprint:  fp,
		Purpose:      req.Purpose,
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		RegisteredAt: now,
		RegisteredBy: subject.ID,
	}
	if err := store.CreateCertificate(ctx, tx, driver, cert); err != nil {
		if errors.Is(err, store.ErrConflict) {
			RespondError(c, http.StatusConflict, "FINGERPRINT_CONFLICT", "certificate fingerprint is already registered", map[string]string{"fingerprint": "already registered"}, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if err := s.auditSuccess(c, tx, subject, auditActionCertRegister, hv.ID, "host", hv.IDCID, now); err != nil {
		dbUnavailable(c)
		return
	}
	if err := tx.Commit(); err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusCreated, certificateDTO(*cert))
}

// DisableHost handles POST /api/v1/hosts/{id}/disable.
func (s *HostService) DisableHost(c *gin.Context) {
	subject, _ := currentSubject(c)
	hv, ok := s.loadHostAuthorized(c, access.ActionHostDisable)
	if !ok {
		return
	}
	db := currentDB(c)
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	driver := s.DB.Driver()
	now := s.now()
	if hv.Status != store.HostStatusDisabled {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			dbUnavailable(c)
			return
		}
		defer func() { _ = tx.Rollback() }()
		if err := store.DisableHost(ctx, tx, driver, hv.ID, subject.ID, now); err != nil {
			dbUnavailable(c)
			return
		}
		if err := s.auditSuccess(c, tx, subject, auditActionHostDisable, hv.ID, "host", hv.IDCID, now); err != nil {
			dbUnavailable(c)
			return
		}
		if err := tx.Commit(); err != nil {
			dbUnavailable(c)
			return
		}
		if s.Gateway != nil {
			s.Gateway.DisconnectHost(hv.ID)
		}
	}
	updated, err := store.GetHostByID(ctx, db, driver, hv.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	dto, err := s.hostDTO(ctx, db, *updated, true)
	if err != nil {
		dbUnavailable(c)
		return
	}
	RespondOK(c, http.StatusOK, dto)
}

// Cursor helpers -----------------------------------------------------------

type listCursor struct {
	Time        string `json:"t"`
	ID          string `json:"id"`
	Fingerprint string `json:"f"`
}

func listCursorFingerprint(subjectID string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(subjectID))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func encodeListCursor(t time.Time, id, fingerprint string) string {
	raw, _ := json.Marshal(listCursor{Time: t.UTC().Format(time.RFC3339Nano), ID: id, Fingerprint: fingerprint})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeListCursor(raw, fingerprint string) (time.Time, string, error) {
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return time.Time{}, "", err
	}
	var cur listCursor
	if err := json.Unmarshal(data, &cur); err != nil {
		return time.Time{}, "", err
	}
	if cur.Fingerprint != fingerprint || cur.ID == "" || cur.Time == "" {
		return time.Time{}, "", fmt.Errorf("cursor mismatch")
	}
	t, err := time.Parse(time.RFC3339Nano, cur.Time)
	if err != nil {
		return time.Time{}, "", err
	}
	return t.UTC(), cur.ID, nil
}
