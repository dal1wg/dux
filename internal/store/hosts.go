package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Host lifecycle statuses.
const (
	HostStatusPendingApproval = "pending_approval"
	HostStatusApproved        = "approved"
	HostStatusDisabled        = "disabled"
)

// Host scheduling modes.
const (
	HostModeShared    = "shared"
	HostModeExclusive = "exclusive"
	HostModeForbidden = "forbidden"
)

// Certificate purposes and statuses.
const (
	CertPurposeRegister = "register"
	CertPurposeRuntime  = "runtime"

	SessionStatusOnline   = "online"
	SessionStatusUnknown  = "unknown"
	SessionStatusDisabled = "disabled"
)

// IDC is a physical data center.
type IDC struct {
	ID        string
	Name      string
	NameNorm  string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Rack optionally groups hosts within an IDC.
type Rack struct {
	ID        string
	IDCID     string
	Name      string
	NameNorm  string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Host is a physical machine. Identity is a generated UUID, never an IP.
type Host struct {
	ID             string
	IDCID          string
	RackID         string
	Name           string
	Mode           string
	Maintenance    bool
	Status         string
	AgentVersion   string
	ProtocolMajor  int
	ProtocolMinor  int
	Capabilities   []string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	ApprovedAt     *time.Time
	ApprovedBy     string
	DisabledAt     *time.Time
	DisabledBy     string
}

// MinionCertificate is a registered public certificate fingerprint (never a
// private key).
type MinionCertificate struct {
	ID            string
	HostID        string
	Fingerprint   string
	Purpose       string
	NotBefore     time.Time
	NotAfter      time.Time
	RegisteredAt  time.Time
	RegisteredBy  string
	RevokedAt     *time.Time
	RevokedBy     string
}

// MinionSession is the single current connection generation for a host.
type MinionSession struct {
	HostID                string
	CertificateFingerprint string
	Epoch                 int64
	GatewayID             string
	LastSeen              time.Time
	Status                string
	CreatedAt             time.Time
	UpdatedAt             time.Time
}

// HostView joins a host with its current session.
type HostView struct {
	Host
	Session *MinionSession
}

// CreateIDC inserts an IDC; duplicate normalized names return ErrConflict.
func CreateIDC(ctx context.Context, q DBTX, driver Driver, idc *IDC) error {
	if idc.ID == "" {
		idc.ID = uuid.NewString()
	}
	idc.Name = strings.TrimSpace(idc.Name)
	if idc.NameNorm == "" {
		idc.NameNorm = NormalizeUsername(idc.Name)
	}
	now := time.Now().UTC()
	if idc.CreatedAt.IsZero() {
		idc.CreatedAt = now
	}
	if idc.UpdatedAt.IsZero() {
		idc.UpdatedAt = idc.CreatedAt
	}
	idc.CreatedAt = normalizeMicro(idc.CreatedAt)
	idc.UpdatedAt = normalizeMicro(idc.UpdatedAt)
	query := Rebind(driver, `INSERT INTO idc (id, name, name_norm, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, idc.ID, idc.Name, idc.NameNorm, idc.CreatedAt, idc.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: idc name already exists", ErrConflict)
		}
		return fmt.Errorf("store: create idc: %w", err)
	}
	return nil
}

// GetIDCByID loads an IDC.
func GetIDCByID(ctx context.Context, q DBTX, driver Driver, id string) (*IDC, error) {
	query := Rebind(driver, `SELECT id, name, name_norm, created_at, updated_at FROM idc WHERE id = ?`)
	var idc IDC
	err := q.QueryRowContext(ctx, query, id).Scan(&idc.ID, &idc.Name, &idc.NameNorm, &idc.CreatedAt, &idc.UpdatedAt)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get idc: %w", err)
	}
	idc.CreatedAt = idc.CreatedAt.UTC()
	idc.UpdatedAt = idc.UpdatedAt.UTC()
	return &idc, nil
}

// ListIDCs returns IDCs ordered by normalized name.
func ListIDCs(ctx context.Context, q DBTX, driver Driver) ([]IDC, error) {
	query := Rebind(driver, `SELECT id, name, name_norm, created_at, updated_at FROM idc ORDER BY name_norm ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("store: list idcs: %w", err)
	}
	defer rows.Close()
	var out []IDC
	for rows.Next() {
		var idc IDC
		if err := rows.Scan(&idc.ID, &idc.Name, &idc.NameNorm, &idc.CreatedAt, &idc.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan idc: %w", err)
		}
		idc.CreatedAt = idc.CreatedAt.UTC()
		idc.UpdatedAt = idc.UpdatedAt.UTC()
		out = append(out, idc)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate idcs: %w", err)
	}
	return out, nil
}

// CreateRack inserts a rack under an IDC.
func CreateRack(ctx context.Context, q DBTX, driver Driver, rack *Rack) error {
	if rack.ID == "" {
		rack.ID = uuid.NewString()
	}
	rack.Name = strings.TrimSpace(rack.Name)
	if rack.NameNorm == "" {
		rack.NameNorm = NormalizeUsername(rack.Name)
	}
	now := time.Now().UTC()
	if rack.CreatedAt.IsZero() {
		rack.CreatedAt = now
	}
	if rack.UpdatedAt.IsZero() {
		rack.UpdatedAt = rack.CreatedAt
	}
	rack.CreatedAt = normalizeMicro(rack.CreatedAt)
	rack.UpdatedAt = normalizeMicro(rack.UpdatedAt)
	query := Rebind(driver, `INSERT INTO rack (id, idc_id, name, name_norm, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, rack.ID, rack.IDCID, rack.Name, rack.NameNorm, rack.CreatedAt, rack.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: rack name already exists in idc", ErrConflict)
		}
		return fmt.Errorf("store: create rack: %w", err)
	}
	return nil
}

// GetRackByID loads a rack.
func GetRackByID(ctx context.Context, q DBTX, driver Driver, id string) (*Rack, error) {
	query := Rebind(driver, `SELECT id, idc_id, name, name_norm, created_at, updated_at FROM rack WHERE id = ?`)
	var r Rack
	err := q.QueryRowContext(ctx, query, id).Scan(&r.ID, &r.IDCID, &r.Name, &r.NameNorm, &r.CreatedAt, &r.UpdatedAt)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get rack: %w", err)
	}
	r.CreatedAt = r.CreatedAt.UTC()
	r.UpdatedAt = r.UpdatedAt.UTC()
	return &r, nil
}

// CreateHost inserts a host in pending_approval state.
func CreateHost(ctx context.Context, q DBTX, driver Driver, h *Host) error {
	if h.ID == "" {
		h.ID = uuid.NewString()
	}
	if h.Mode == "" {
		h.Mode = HostModeShared
	}
	if h.Status == "" {
		h.Status = HostStatusPendingApproval
	}
	now := time.Now().UTC()
	if h.CreatedAt.IsZero() {
		h.CreatedAt = now
	}
	if h.UpdatedAt.IsZero() {
		h.UpdatedAt = h.CreatedAt
	}
	h.CreatedAt = normalizeMicro(h.CreatedAt)
	h.UpdatedAt = normalizeMicro(h.UpdatedAt)
	maint := 0
	if h.Maintenance {
		maint = 1
	}
	caps := strings.Join(h.Capabilities, ",")
	query := Rebind(driver, `INSERT INTO host (id, idc_id, rack_id, name, mode, maintenance, status, agent_version, protocol_major, protocol_minor, capabilities, created_at, updated_at, approved_at, approved_by, disabled_at, disabled_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, NULL, ?)`)
	if _, err := q.ExecContext(ctx, query, h.ID, h.IDCID, h.RackID, h.Name, h.Mode, maint, h.Status, h.AgentVersion, h.ProtocolMajor, h.ProtocolMinor, caps, h.CreatedAt, h.UpdatedAt, h.ApprovedBy, h.DisabledBy); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: host already exists", ErrConflict)
		}
		return fmt.Errorf("store: create host: %w", err)
	}
	return nil
}

const hostColumns = `h.id, h.idc_id, h.rack_id, h.name, h.mode, h.maintenance, h.status, h.agent_version, h.protocol_major, h.protocol_minor, h.capabilities, h.created_at, h.updated_at, h.approved_at, h.approved_by, h.disabled_at, h.disabled_by`

type hostScanRow interface {
	Scan(dest ...any) error
}

func scanHostFields(row hostScanRow) (*Host, error) {
	var (
		h          Host
		maintenance int
		approvedAt sql.NullTime
		disabledAt sql.NullTime
		caps       string
	)
	if err := row.Scan(&h.ID, &h.IDCID, &h.RackID, &h.Name, &h.Mode, &maintenance, &h.Status, &h.AgentVersion, &h.ProtocolMajor, &h.ProtocolMinor, &caps, &h.CreatedAt, &h.UpdatedAt, &approvedAt, &h.ApprovedBy, &disabledAt, &h.DisabledBy); err != nil {
		return nil, err
	}
	h.Maintenance = maintenance != 0
	if caps != "" {
		for _, c := range strings.Split(caps, ",") {
			if c = strings.TrimSpace(c); c != "" {
				h.Capabilities = append(h.Capabilities, c)
			}
		}
	}
	if h.Capabilities == nil {
		h.Capabilities = []string{}
	}
	if approvedAt.Valid {
		t := approvedAt.Time.UTC()
		h.ApprovedAt = &t
	}
	if disabledAt.Valid {
		t := disabledAt.Time.UTC()
		h.DisabledAt = &t
	}
	h.CreatedAt = h.CreatedAt.UTC()
	h.UpdatedAt = h.UpdatedAt.UTC()
	return &h, nil
}

// GetHostByID loads a host and its current session if any.
func GetHostByID(ctx context.Context, q DBTX, driver Driver, id string) (*HostView, error) {
	query := Rebind(driver, `SELECT `+hostColumns+`,
		s.host_id, s.certificate_fingerprint, s.epoch, s.gateway_id, s.last_seen, s.status, s.created_at, s.updated_at
		FROM host h LEFT JOIN minion_session s ON s.host_id = h.id WHERE h.id = ?`)
	var (
		sHostID    sql.NullString
		sCertFP    sql.NullString
		sEpoch     sql.NullInt64
		sGateway   sql.NullString
		sLastSeen  sql.NullTime
		sStatus    sql.NullString
		sCreatedAt sql.NullTime
		sUpdatedAt sql.NullTime
	)
	row := q.QueryRowContext(ctx, query, id)
	var (
		h           Host
		maintenance int
		approvedAt  sql.NullTime
		disabledAt  sql.NullTime
		caps        string
	)
	err := row.Scan(&h.ID, &h.IDCID, &h.RackID, &h.Name, &h.Mode, &maintenance, &h.Status, &h.AgentVersion, &h.ProtocolMajor, &h.ProtocolMinor, &caps, &h.CreatedAt, &h.UpdatedAt, &approvedAt, &h.ApprovedBy, &disabledAt, &h.DisabledBy,
		&sHostID, &sCertFP, &sEpoch, &sGateway, &sLastSeen, &sStatus, &sCreatedAt, &sUpdatedAt)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get host: %w", err)
	}
	h.Maintenance = maintenance != 0
	if caps != "" {
		for _, c := range strings.Split(caps, ",") {
			if c = strings.TrimSpace(c); c != "" {
				h.Capabilities = append(h.Capabilities, c)
			}
		}
	}
	if h.Capabilities == nil {
		h.Capabilities = []string{}
	}
	if approvedAt.Valid {
		t := approvedAt.Time.UTC()
		h.ApprovedAt = &t
	}
	if disabledAt.Valid {
		t := disabledAt.Time.UTC()
		h.DisabledAt = &t
	}
	h.CreatedAt = h.CreatedAt.UTC()
	h.UpdatedAt = h.UpdatedAt.UTC()
	view := &HostView{Host: h}
	if sHostID.Valid {
		sess := &MinionSession{
			HostID:                 sHostID.String,
			CertificateFingerprint: sCertFP.String,
			Epoch:                  sEpoch.Int64,
			GatewayID:              sGateway.String,
			LastSeen:               sLastSeen.Time.UTC(),
			Status:                 sStatus.String,
			CreatedAt:              sCreatedAt.Time.UTC(),
			UpdatedAt:              sUpdatedAt.Time.UTC(),
		}
		view.Session = sess
	}
	return view, nil
}

// HostFilter filters host list queries with IDC visibility scope.
type HostFilter struct {
	IDCID         string
	Status        string
	Unrestricted  bool
	AllowedIDCs   []string
	Limit         int
	BeforeCreated *time.Time
	BeforeID      string
}

// ListHosts returns hosts joined with sessions, newest first.
func ListHosts(ctx context.Context, q DBTX, driver Driver, f HostFilter) ([]HostView, error) {
	var (
		conds []string
		args  []any
	)
	conds = append(conds, "1=1")
	if f.IDCID != "" {
		conds = append(conds, "h.idc_id = ?")
		args = append(args, f.IDCID)
	}
	if f.Status != "" {
		conds = append(conds, "h.status = ?")
		args = append(args, f.Status)
	}
	if !f.Unrestricted {
		if len(f.AllowedIDCs) == 0 {
			return []HostView{}, nil
		}
		placeholders := make([]string, len(f.AllowedIDCs))
		for i, id := range f.AllowedIDCs {
			placeholders[i] = "?"
			args = append(args, id)
		}
		conds = append(conds, "h.idc_id IN ("+strings.Join(placeholders, ",")+")")
	}
	if f.BeforeCreated != nil {
		conds = append(conds, "(h.created_at < ? OR (h.created_at = ? AND h.id < ?))")
		t := normalizeMicro(*f.BeforeCreated)
		args = append(args, t, t, f.BeforeID)
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 201 {
		limit = 201
	}
	query := Rebind(driver, `SELECT `+hostColumns+`,
		s.host_id, s.certificate_fingerprint, s.epoch, s.gateway_id, s.last_seen, s.status, s.created_at, s.updated_at
		FROM host h LEFT JOIN minion_session s ON s.host_id = h.id
		WHERE `+strings.Join(conds, " AND ")+` ORDER BY h.created_at DESC, h.id DESC LIMIT ?`)
	args = append(args, limit)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list hosts: %w", err)
	}
	defer rows.Close()
	var out []HostView
	for rows.Next() {
		var (
			h           Host
			maintenance int
			approvedAt  sql.NullTime
			disabledAt  sql.NullTime
			caps        string
			sHostID     sql.NullString
			sCertFP     sql.NullString
			sEpoch      sql.NullInt64
			sGateway    sql.NullString
			sLastSeen   sql.NullTime
			sStatus     sql.NullString
			sCreatedAt  sql.NullTime
			sUpdatedAt  sql.NullTime
		)
		if err := rows.Scan(&h.ID, &h.IDCID, &h.RackID, &h.Name, &h.Mode, &maintenance, &h.Status, &h.AgentVersion, &h.ProtocolMajor, &h.ProtocolMinor, &caps, &h.CreatedAt, &h.UpdatedAt, &approvedAt, &h.ApprovedBy, &disabledAt, &h.DisabledBy,
			&sHostID, &sCertFP, &sEpoch, &sGateway, &sLastSeen, &sStatus, &sCreatedAt, &sUpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan host: %w", err)
		}
		h.Maintenance = maintenance != 0
		if caps != "" {
			for _, c := range strings.Split(caps, ",") {
				if c = strings.TrimSpace(c); c != "" {
					h.Capabilities = append(h.Capabilities, c)
				}
			}
		}
		if h.Capabilities == nil {
			h.Capabilities = []string{}
		}
		if approvedAt.Valid {
			t := approvedAt.Time.UTC()
			h.ApprovedAt = &t
		}
		if disabledAt.Valid {
			t := disabledAt.Time.UTC()
			h.DisabledAt = &t
		}
		h.CreatedAt = h.CreatedAt.UTC()
		h.UpdatedAt = h.UpdatedAt.UTC()
		v := HostView{Host: h}
		if sHostID.Valid {
			v.Session = &MinionSession{
				HostID:                 sHostID.String,
				CertificateFingerprint: sCertFP.String,
				Epoch:                  sEpoch.Int64,
				GatewayID:              sGateway.String,
				LastSeen:               sLastSeen.Time.UTC(),
				Status:                 sStatus.String,
				CreatedAt:              sCreatedAt.Time.UTC(),
				UpdatedAt:              sUpdatedAt.Time.UTC(),
			}
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate hosts: %w", err)
	}
	if out == nil {
		out = []HostView{}
	}
	return out, nil
}

// ApproveHost transitions a pending host to approved.
func ApproveHost(ctx context.Context, q DBTX, driver Driver, hostID, approverID string, now time.Time) error {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE host SET status = ?, approved_at = ?, approved_by = ?, updated_at = ? WHERE id = ? AND status = ?`)
	res, err := q.ExecContext(ctx, query, HostStatusApproved, now, approverID, now, hostID, HostStatusPendingApproval)
	if err != nil {
		return fmt.Errorf("store: approve host: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return fmt.Errorf("%w: host is not pending approval", ErrConflict)
	}
	return nil
}

// DisableHost transitions a host to disabled and marks any session disabled.
func DisableHost(ctx context.Context, q DBTX, driver Driver, hostID, actorID string, now time.Time) error {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE host SET status = ?, disabled_at = ?, disabled_by = ?, updated_at = ? WHERE id = ? AND status <> ?`)
	if _, err := q.ExecContext(ctx, query, HostStatusDisabled, now, actorID, now, hostID, HostStatusDisabled); err != nil {
		return fmt.Errorf("store: disable host: %w", err)
	}
	sessQuery := Rebind(driver, `UPDATE minion_session SET status = ?, updated_at = ? WHERE host_id = ?`)
	if _, err := q.ExecContext(ctx, sessQuery, SessionStatusDisabled, now, hostID); err != nil {
		return fmt.Errorf("store: disable host session: %w", err)
	}
	return nil
}

// UpdateHostAgentInfo records the reported agent version, protocol and
// capabilities for an approved host.
func UpdateHostAgentInfo(ctx context.Context, q DBTX, driver Driver, hostID, agentVersion string, major, minor int, capabilities []string, now time.Time) error {
	now = normalizeMicro(now)
	caps := StringsToCapabilities(capabilities)
	query := Rebind(driver, `UPDATE host SET agent_version = ?, protocol_major = ?, protocol_minor = ?, capabilities = ?, updated_at = ? WHERE id = ?`)
	if _, err := q.ExecContext(ctx, query, agentVersion, major, minor, caps, now, hostID); err != nil {
		return fmt.Errorf("store: update host agent info: %w", err)
	}
	return nil
}

// StringsToCapabilities normalizes a capability list for storage.
func StringsToCapabilities(caps []string) string {
	seen := map[string]bool{}
	var out []string
	for _, c := range caps {
		c = strings.TrimSpace(c)
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		out = append(out, c)
	}
	// Keep deterministic ordering.
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	s := strings.Join(out, ",")
	if len(s) > 1024 {
		s = s[:1024]
	}
	return s
}

// CreateCertificate registers a certificate fingerprint for a host.
func CreateCertificate(ctx context.Context, q DBTX, driver Driver, c *MinionCertificate) error {
	if c.ID == "" {
		c.ID = uuid.NewString()
	}
	if c.RegisteredAt.IsZero() {
		c.RegisteredAt = time.Now().UTC()
	}
	c.NotBefore = normalizeMicro(c.NotBefore)
	c.NotAfter = normalizeMicro(c.NotAfter)
	c.RegisteredAt = normalizeMicro(c.RegisteredAt)
	query := Rebind(driver, `INSERT INTO minion_certificate (id, host_id, fingerprint, purpose, not_before, not_after, registered_at, registered_by, revoked_at, revoked_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, ?)`)
	if _, err := q.ExecContext(ctx, query, c.ID, c.HostID, c.Fingerprint, c.Purpose, c.NotBefore, c.NotAfter, c.RegisteredAt, c.RegisteredBy, c.RevokedBy); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: certificate fingerprint already registered", ErrConflict)
		}
		return fmt.Errorf("store: create certificate: %w", err)
	}
	return nil
}

func scanCertificates(rows *sql.Rows) ([]MinionCertificate, error) {
	defer rows.Close()
	var out []MinionCertificate
	for rows.Next() {
		var (
			c         MinionCertificate
			revokedAt sql.NullTime
		)
		if err := rows.Scan(&c.ID, &c.HostID, &c.Fingerprint, &c.Purpose, &c.NotBefore, &c.NotAfter, &c.RegisteredAt, &c.RegisteredBy, &revokedAt, &c.RevokedBy); err != nil {
			return nil, fmt.Errorf("store: scan certificate: %w", err)
		}
		if revokedAt.Valid {
			t := revokedAt.Time.UTC()
			c.RevokedAt = &t
		}
		c.NotBefore = c.NotBefore.UTC()
		c.NotAfter = c.NotAfter.UTC()
		c.RegisteredAt = c.RegisteredAt.UTC()
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate certificates: %w", err)
	}
	if out == nil {
		out = []MinionCertificate{}
	}
	return out, nil
}

// ListCertificatesByHost returns registered certificates for a host, newest
// registration first.
func ListCertificatesByHost(ctx context.Context, q DBTX, driver Driver, hostID string) ([]MinionCertificate, error) {
	query := Rebind(driver, `SELECT id, host_id, fingerprint, purpose, not_before, not_after, registered_at, registered_by, revoked_at, revoked_by
		FROM minion_certificate WHERE host_id = ? ORDER BY registered_at DESC, id DESC`)
	rows, err := q.QueryContext(ctx, query, hostID)
	if err != nil {
		return nil, fmt.Errorf("store: list certificates: %w", err)
	}
	return scanCertificates(rows)
}

// GetCertificateByFingerprint loads a certificate by its SHA-256 fingerprint.
func GetCertificateByFingerprint(ctx context.Context, q DBTX, driver Driver, fingerprint string) (*MinionCertificate, error) {
	query := Rebind(driver, `SELECT id, host_id, fingerprint, purpose, not_before, not_after, registered_at, registered_by, revoked_at, revoked_by
		FROM minion_certificate WHERE fingerprint = ?`)
	var (
		c         MinionCertificate
		revokedAt sql.NullTime
	)
	err := q.QueryRowContext(ctx, query, fingerprint).Scan(&c.ID, &c.HostID, &c.Fingerprint, &c.Purpose, &c.NotBefore, &c.NotAfter, &c.RegisteredAt, &c.RegisteredBy, &revokedAt, &c.RevokedBy)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get certificate: %w", err)
	}
	if revokedAt.Valid {
		t := revokedAt.Time.UTC()
		c.RevokedAt = &t
	}
	c.NotBefore = c.NotBefore.UTC()
	c.NotAfter = c.NotAfter.UTC()
	c.RegisteredAt = c.RegisteredAt.UTC()
	return &c, nil
}

// CountActiveRuntimeCertificates counts non-revoked runtime certificates for
// a host.
func CountActiveRuntimeCertificates(ctx context.Context, q DBTX, driver Driver, hostID string) (int, error) {
	query := Rebind(driver, `SELECT COUNT(*) FROM minion_certificate WHERE host_id = ? AND purpose = ? AND revoked_at IS NULL`)
	var n int
	if err := q.QueryRowContext(ctx, query, hostID, CertPurposeRuntime).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count runtime certificates: %w", err)
	}
	return n, nil
}

// HasActiveRuntimeCertificate reports whether a host has an active runtime
// certificate.
func HasActiveRuntimeCertificate(ctx context.Context, q DBTX, driver Driver, hostID string) (bool, error) {
	n, err := CountActiveRuntimeCertificates(ctx, q, driver, hostID)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}

// HasUsableRuntimeCertificate reports whether a host has a non-revoked,
// currently valid runtime certificate at now.
func HasUsableRuntimeCertificate(ctx context.Context, q DBTX, driver Driver, hostID string, now time.Time) (bool, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `SELECT COUNT(*) FROM minion_certificate WHERE host_id = ? AND purpose = ? AND revoked_at IS NULL AND not_before <= ? AND not_after > ?`)
	var n int
	if err := q.QueryRowContext(ctx, query, hostID, CertPurposeRuntime, now, now).Scan(&n); err != nil {
		return false, fmt.Errorf("store: count usable runtime certificates: %w", err)
	}
	return n > 0, nil
}

// RevokeOtherRuntimeCertificates revokes all other active runtime certs for a
// host when a new certificate takes over.
func RevokeOtherRuntimeCertificates(ctx context.Context, q DBTX, driver Driver, hostID, keepFingerprint, revokedBy string, now time.Time) error {
	query := Rebind(driver, `UPDATE minion_certificate SET revoked_at = ?, revoked_by = ? WHERE host_id = ? AND purpose = ? AND revoked_at IS NULL AND fingerprint <> ?`)
	if _, err := q.ExecContext(ctx, query, normalizeMicro(now), revokedBy, hostID, CertPurposeRuntime, keepFingerprint); err != nil {
		return fmt.Errorf("store: revoke old runtime certificates: %w", err)
	}
	return nil
}

// ConnectSession atomically increments the host session epoch and records the
// new gateway ownership. Only the returned epoch is current.
func ConnectSession(ctx context.Context, q DBTX, driver Driver, hostID, certFingerprint, gatewayID string, now time.Time) (*MinionSession, error) {
	now = normalizeMicro(now)
	if driver == DriverPostgres {
		query := Rebind(driver, `INSERT INTO minion_session (host_id, certificate_fingerprint, epoch, gateway_id, last_seen, status, created_at, updated_at)
			VALUES (?, ?, 1, ?, ?, ?, ?, ?)
			ON CONFLICT (host_id) DO UPDATE SET
				epoch = minion_session.epoch + 1,
				certificate_fingerprint = EXCLUDED.certificate_fingerprint,
				gateway_id = EXCLUDED.gateway_id,
				last_seen = EXCLUDED.last_seen,
				status = EXCLUDED.status,
				updated_at = EXCLUDED.updated_at
			RETURNING host_id, certificate_fingerprint, epoch, gateway_id, last_seen, status, created_at, updated_at`)
		var s MinionSession
		if err := q.QueryRowContext(ctx, query, hostID, certFingerprint, gatewayID, now, SessionStatusOnline, now, now).Scan(
			&s.HostID, &s.CertificateFingerprint, &s.Epoch, &s.GatewayID, &s.LastSeen, &s.Status, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: connect session: %w", err)
		}
		s.LastSeen = s.LastSeen.UTC()
		s.CreatedAt = s.CreatedAt.UTC()
		s.UpdatedAt = s.UpdatedAt.UTC()
		return &s, nil
	}
	upsert := Rebind(driver, `INSERT INTO minion_session (host_id, certificate_fingerprint, epoch, gateway_id, last_seen, status, created_at, updated_at)
		VALUES (?, ?, 1, ?, ?, ?, ?, ?)
		ON DUPLICATE KEY UPDATE
			epoch = epoch + 1,
			certificate_fingerprint = VALUES(certificate_fingerprint),
			gateway_id = VALUES(gateway_id),
			last_seen = VALUES(last_seen),
			status = VALUES(status),
			updated_at = VALUES(updated_at)`)
	if _, err := q.ExecContext(ctx, upsert, hostID, certFingerprint, gatewayID, now, SessionStatusOnline, now, now); err != nil {
		return nil, fmt.Errorf("store: connect session upsert: %w", err)
	}
	sel := Rebind(driver, `SELECT host_id, certificate_fingerprint, epoch, gateway_id, last_seen, status, created_at, updated_at FROM minion_session WHERE host_id = ?`)
	var s MinionSession
	if err := q.QueryRowContext(ctx, sel, hostID).Scan(&s.HostID, &s.CertificateFingerprint, &s.Epoch, &s.GatewayID, &s.LastSeen, &s.Status, &s.CreatedAt, &s.UpdatedAt); err != nil {
		return nil, fmt.Errorf("store: read session after connect: %w", err)
	}
	s.LastSeen = s.LastSeen.UTC()
	s.CreatedAt = s.CreatedAt.UTC()
	s.UpdatedAt = s.UpdatedAt.UTC()
	return &s, nil
}

// HeartbeatSession refreshes last_seen only when host_id and epoch still match
// the current generation and the session is not disabled.
func HeartbeatSession(ctx context.Context, q DBTX, driver Driver, hostID string, epoch int64, now time.Time) (bool, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE minion_session SET last_seen = ?, updated_at = ?, status = ? WHERE host_id = ? AND epoch = ? AND status <> ?`)
	res, err := q.ExecContext(ctx, query, now, now, SessionStatusOnline, hostID, epoch, SessionStatusDisabled)
	if err != nil {
		return false, fmt.Errorf("store: heartbeat session: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// GetSessionByHostID loads the current session row.
func GetSessionByHostID(ctx context.Context, q DBTX, driver Driver, hostID string) (*MinionSession, error) {
	query := Rebind(driver, `SELECT host_id, certificate_fingerprint, epoch, gateway_id, last_seen, status, created_at, updated_at FROM minion_session WHERE host_id = ?`)
	var s MinionSession
	err := q.QueryRowContext(ctx, query, hostID).Scan(&s.HostID, &s.CertificateFingerprint, &s.Epoch, &s.GatewayID, &s.LastSeen, &s.Status, &s.CreatedAt, &s.UpdatedAt)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get session: %w", err)
	}
	s.LastSeen = s.LastSeen.UTC()
	s.CreatedAt = s.CreatedAt.UTC()
	s.UpdatedAt = s.UpdatedAt.UTC()
	return &s, nil
}

// MarkStaleSessions marks online sessions without a heartbeat since cutoff as
// unknown. It never changes host approval or data-plane state.
func MarkStaleSessions(ctx context.Context, q DBTX, driver Driver, cutoff, now time.Time) (int64, error) {
	query := Rebind(driver, `UPDATE minion_session SET status = ?, updated_at = ? WHERE status = ? AND last_seen <= ?`)
	res, err := q.ExecContext(ctx, query, SessionStatusUnknown, normalizeMicro(now), SessionStatusOnline, normalizeMicro(cutoff))
	if err != nil {
		return 0, fmt.Errorf("store: mark stale sessions: %w", err)
	}
	return res.RowsAffected()
}
