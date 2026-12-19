package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"dux/internal/domain/asset"
)

// ObservationRecord is the persisted redacted observation row.
type ObservationRecord struct {
	ID             string
	RunID          string
	HostID         string
	Endpoint       string
	ActionKey      string
	Engine         string
	Version        string
	Port           int
	DataDir        string
	Role           string
	NodeID         string
	ClusterEnabled bool
	ClusterState   string
	Completeness   string
	ErrorClass     string
	ErrorCode      string
	IssuesJSON     string
	EvidenceJSON   string
	PayloadJSON    string
	Fingerprint    string
	ObservedAt     time.Time
	CreatedAt      time.Time
}

const observationColumns = `id, run_id, host_id, endpoint, action_key, engine, version, port, data_dir, role, node_id, cluster_enabled, cluster_state, completeness, error_class, error_code, issues_json, evidence_json, payload_json, fingerprint, observed_at, created_at`

func scanObservation(row rowScanner) (*ObservationRecord, error) {
	var (
		o       ObservationRecord
		enabled int
	)
	if err := row.Scan(&o.ID, &o.RunID, &o.HostID, &o.Endpoint, &o.ActionKey, &o.Engine, &o.Version, &o.Port, &o.DataDir, &o.Role, &o.NodeID, &enabled, &o.ClusterState, &o.Completeness, &o.ErrorClass, &o.ErrorCode, &o.IssuesJSON, &o.EvidenceJSON, &o.PayloadJSON, &o.Fingerprint, &o.ObservedAt, &o.CreatedAt); err != nil {
		return nil, err
	}
	o.ClusterEnabled = enabled != 0
	o.ObservedAt = o.ObservedAt.UTC()
	o.CreatedAt = o.CreatedAt.UTC()
	return &o, nil
}

// UpsertObservation inserts or replaces the observation for (run, host,
// endpoint), keeping a single row per key.
func UpsertObservation(ctx context.Context, q DBTX, driver Driver, o *ObservationRecord) error {
	if o.ID == "" {
		o.ID = uuid.NewString()
	}
	if o.CreatedAt.IsZero() {
		o.CreatedAt = time.Now().UTC()
	}
	o.ObservedAt = normalizeMicro(o.ObservedAt)
	o.CreatedAt = normalizeMicro(o.CreatedAt)
	if o.IssuesJSON == "" {
		o.IssuesJSON = "[]"
	}
	if o.EvidenceJSON == "" {
		o.EvidenceJSON = "{}"
	}
	if o.PayloadJSON == "" {
		o.PayloadJSON = "{}"
	}
	enabled := boolInt(o.ClusterEnabled)
	cols := `(id, run_id, host_id, endpoint, action_key, engine, version, port, data_dir, role, node_id, cluster_enabled, cluster_state, completeness, error_class, error_code, issues_json, evidence_json, payload_json, fingerprint, observed_at, created_at)`
	vals := []any{o.ID, o.RunID, o.HostID, o.Endpoint, o.ActionKey, o.Engine, o.Version, o.Port, o.DataDir, o.Role, o.NodeID, enabled, o.ClusterState, o.Completeness, o.ErrorClass, o.ErrorCode, o.IssuesJSON, o.EvidenceJSON, o.PayloadJSON, o.Fingerprint, o.ObservedAt, o.CreatedAt}
	var query string
	if driver == DriverPostgres {
		query = Rebind(driver, `INSERT INTO observation `+cols+` VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (run_id, host_id, endpoint) DO UPDATE SET
				action_key = EXCLUDED.action_key, engine = EXCLUDED.engine, version = EXCLUDED.version, port = EXCLUDED.port,
				data_dir = EXCLUDED.data_dir, role = EXCLUDED.role, node_id = EXCLUDED.node_id, cluster_enabled = EXCLUDED.cluster_enabled,
				cluster_state = EXCLUDED.cluster_state, completeness = EXCLUDED.completeness, error_class = EXCLUDED.error_class,
				error_code = EXCLUDED.error_code, issues_json = EXCLUDED.issues_json, evidence_json = EXCLUDED.evidence_json,
				payload_json = EXCLUDED.payload_json, fingerprint = EXCLUDED.fingerprint, observed_at = EXCLUDED.observed_at`)
	} else {
		query = Rebind(driver, `INSERT INTO observation `+cols+` VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON DUPLICATE KEY UPDATE
				action_key = VALUES(action_key), engine = VALUES(engine), version = VALUES(version), port = VALUES(port),
				data_dir = VALUES(data_dir), role = VALUES(role), node_id = VALUES(node_id), cluster_enabled = VALUES(cluster_enabled),
				cluster_state = VALUES(cluster_state), completeness = VALUES(completeness), error_class = VALUES(error_class),
				error_code = VALUES(error_code), issues_json = VALUES(issues_json), evidence_json = VALUES(evidence_json),
				payload_json = VALUES(payload_json), fingerprint = VALUES(fingerprint), observed_at = VALUES(observed_at)`)
	}
	if _, err := q.ExecContext(ctx, query, vals...); err != nil {
		return fmt.Errorf("store: upsert observation: %w", err)
	}
	return nil
}

// ListObservationsByRun returns observations ordered by host and endpoint.
func ListObservationsByRun(ctx context.Context, q DBTX, driver Driver, runID string) ([]ObservationRecord, error) {
	query := Rebind(driver, `SELECT `+observationColumns+` FROM observation WHERE run_id = ? ORDER BY host_id ASC, endpoint ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, runID)
	if err != nil {
		return nil, fmt.Errorf("store: list observations: %w", err)
	}
	defer rows.Close()
	var out []ObservationRecord
	for rows.Next() {
		o, err := scanObservation(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan observation: %w", err)
		}
		out = append(out, *o)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate observations: %w", err)
	}
	if out == nil {
		out = []ObservationRecord{}
	}
	return out, nil
}

// LatestObservation returns the newest observation for a host+port, if any.
func LatestObservation(ctx context.Context, q DBTX, driver Driver, hostID string, port int) (*ObservationRecord, error) {
	query := Rebind(driver, `SELECT `+observationColumns+` FROM observation WHERE host_id = ? AND port = ? ORDER BY observed_at DESC, created_at DESC, id DESC LIMIT 1`)
	o, err := scanObservation(q.QueryRowContext(ctx, query, hostID, port))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: latest observation: %w", err)
	}
	return o, nil
}

// CandidateRecord is one persisted reviewable candidate snapshot.
type CandidateRecord struct {
	ID                 string
	RunID              string
	ProjectID          string
	Key                string
	NameSuggest        string
	Engine             string
	Topology           string
	PrimaryIDCID       string
	Members            []asset.Member
	Proxies            []asset.Proxy
	Conflicts          []asset.Conflict
	MissingMembers     []string
	SlotRanges         []asset.SlotRange
	Status             string
	Version            int
	SnapshotDigest     string
	ReviewRunID        string
	ReviewStatus       string
	ReviewRequestedAt  *time.Time
	ReviewedAt         *time.Time
	ReviewExpiresAt    *time.Time
	ConfirmedClusterID string
	CreatedAt          time.Time
	UpdatedAt          time.Time
}

// Candidate status values.
const (
	CandidateStatusPendingReview = "pending_review"
	CandidateStatusReviewed      = "reviewed"
	CandidateStatusConfirmed     = "confirmed"
)

// Candidate review status values.
const (
	ReviewStatusNone    = ""
	ReviewStatusPending = "pending"
	ReviewStatusPassed  = "passed"
	ReviewStatusFailed  = "failed"
	ReviewStatusChanged = "changed"
)

func marshalSlice(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return "[]"
	}
	return string(raw)
}

func (c *CandidateRecord) normalizeJSON() {
	if c.Members == nil {
		c.Members = []asset.Member{}
	}
	if c.Proxies == nil {
		c.Proxies = []asset.Proxy{}
	}
	if c.Conflicts == nil {
		c.Conflicts = []asset.Conflict{}
	}
	if c.MissingMembers == nil {
		c.MissingMembers = []string{}
	}
	if c.SlotRanges == nil {
		c.SlotRanges = []asset.SlotRange{}
	}
}

// CandidateData converts the record's snapshot columns to an asset.Candidate.
func (c CandidateRecord) CandidateData() asset.Candidate {
	return asset.Candidate{
		RunID: c.RunID, ProjectID: c.ProjectID, Key: c.Key, NameSuggest: c.NameSuggest,
		Engine: c.Engine, Topology: c.Topology, PrimaryIDCID: c.PrimaryIDCID,
		Members: c.Members, Proxies: c.Proxies, Conflicts: c.Conflicts,
		MissingMembers: c.MissingMembers, SlotRanges: c.SlotRanges, SnapshotDigest: c.SnapshotDigest,
	}
}

// CreateCandidate inserts a new candidate snapshot row.
func CreateCandidate(ctx context.Context, q DBTX, driver Driver, c *CandidateRecord) error {
	if c.ID == "" {
		c.ID = uuid.NewString()
	}
	c.normalizeJSON()
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	c.CreatedAt = normalizeMicro(c.CreatedAt)
	c.UpdatedAt = normalizeMicro(c.UpdatedAt)
	if c.Version <= 0 {
		c.Version = 1
	}
	if c.Status == "" {
		c.Status = CandidateStatusPendingReview
	}
	if c.Engine == "" {
		c.Engine = "unknown"
	}
	query := Rebind(driver, `INSERT INTO candidate (id, run_id, project_id, candidate_key, name_suggest, engine, topology, primary_idc_id,
		members_json, proxies_json, conflicts_json, missing_json, slots_json, status, version, snapshot_digest,
		review_run_id, review_status, review_requested_at, reviewed_at, review_expires_at, confirmed_cluster_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	args := []any{c.ID, c.RunID, c.ProjectID, c.Key, c.NameSuggest, c.Engine, c.Topology, c.PrimaryIDCID,
		marshalSlice(c.Members), marshalSlice(c.Proxies), marshalSlice(c.Conflicts), marshalSlice(c.MissingMembers), marshalSlice(c.SlotRanges),
		c.Status, c.Version, c.SnapshotDigest, c.ReviewRunID, c.ReviewStatus,
		nullTime(c.ReviewRequestedAt), nullTime(c.ReviewedAt), nullTime(c.ReviewExpiresAt), c.ConfirmedClusterID, c.CreatedAt, c.UpdatedAt}
	if _, err := q.ExecContext(ctx, query, args...); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: candidate already exists for run and key", ErrConflict)
		}
		return fmt.Errorf("store: create candidate: %w", err)
	}
	return nil
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return normalizeMicro(*t)
}

const candidateColumns = `id, run_id, project_id, candidate_key, name_suggest, engine, topology, primary_idc_id,
	members_json, proxies_json, conflicts_json, missing_json, slots_json, status, version, snapshot_digest,
	review_run_id, review_status, review_requested_at, reviewed_at, review_expires_at, confirmed_cluster_id, created_at, updated_at`

func scanCandidate(row rowScanner) (*CandidateRecord, error) {
	var (
		c                 CandidateRecord
		membersJSON       string
		proxiesJSON       string
		conflictsJSON     string
		missingJSON       string
		slotsJSON         string
		reviewRequestedAt sql.NullTime
		reviewedAt        sql.NullTime
		reviewExpiresAt   sql.NullTime
	)
	if err := row.Scan(&c.ID, &c.RunID, &c.ProjectID, &c.Key, &c.NameSuggest, &c.Engine, &c.Topology, &c.PrimaryIDCID,
		&membersJSON, &proxiesJSON, &conflictsJSON, &missingJSON, &slotsJSON, &c.Status, &c.Version, &c.SnapshotDigest,
		&c.ReviewRunID, &c.ReviewStatus, &reviewRequestedAt, &reviewedAt, &reviewExpiresAt, &c.ConfirmedClusterID, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(membersJSON), &c.Members)
	_ = json.Unmarshal([]byte(proxiesJSON), &c.Proxies)
	_ = json.Unmarshal([]byte(conflictsJSON), &c.Conflicts)
	_ = json.Unmarshal([]byte(missingJSON), &c.MissingMembers)
	_ = json.Unmarshal([]byte(slotsJSON), &c.SlotRanges)
	c.normalizeJSON()
	if reviewRequestedAt.Valid {
		t := reviewRequestedAt.Time.UTC()
		c.ReviewRequestedAt = &t
	}
	if reviewedAt.Valid {
		t := reviewedAt.Time.UTC()
		c.ReviewedAt = &t
	}
	if reviewExpiresAt.Valid {
		t := reviewExpiresAt.Time.UTC()
		c.ReviewExpiresAt = &t
	}
	c.CreatedAt = c.CreatedAt.UTC()
	c.UpdatedAt = c.UpdatedAt.UTC()
	return &c, nil
}

// GetCandidate loads a candidate by ID.
func GetCandidate(ctx context.Context, q DBTX, driver Driver, id string) (*CandidateRecord, error) {
	query := Rebind(driver, `SELECT `+candidateColumns+` FROM candidate WHERE id = ?`)
	c, err := scanCandidate(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get candidate: %w", err)
	}
	return c, nil
}

// GetCandidateForUpdate locks a candidate row inside a transaction.
func GetCandidateForUpdate(ctx context.Context, q DBTX, driver Driver, id string) (*CandidateRecord, error) {
	query := Rebind(driver, `SELECT `+candidateColumns+` FROM candidate WHERE id = ? FOR UPDATE`)
	c, err := scanCandidate(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: lock candidate: %w", err)
	}
	return c, nil
}

// CandidateFilter filters candidate list queries.
type CandidateFilter struct {
	RunID         string
	Status        string
	Limit         int
	BeforeCreated *time.Time
	BeforeID      string
}

// ListCandidates returns candidates ordered by created_at DESC, id DESC.
func ListCandidates(ctx context.Context, q DBTX, driver Driver, f CandidateFilter) ([]CandidateRecord, error) {
	var (
		conds []string
		args  []any
	)
	conds = append(conds, "1=1")
	if f.RunID != "" {
		conds = append(conds, "run_id = ?")
		args = append(args, f.RunID)
	}
	if f.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, f.Status)
	}
	if f.BeforeCreated != nil {
		conds = append(conds, "(created_at < ? OR (created_at = ? AND id < ?))")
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
	query := Rebind(driver, `SELECT `+candidateColumns+` FROM candidate WHERE `+joinAnd(conds)+` ORDER BY created_at DESC, id DESC LIMIT ?`)
	args = append(args, limit)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list candidates: %w", err)
	}
	defer rows.Close()
	var out []CandidateRecord
	for rows.Next() {
		c, err := scanCandidate(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan candidate: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate candidates: %w", err)
	}
	if out == nil {
		out = []CandidateRecord{}
	}
	return out, nil
}

// ListCandidatesByRun returns candidates for a discovery run ordered by key.
func ListCandidatesByRun(ctx context.Context, q DBTX, driver Driver, runID string) ([]CandidateRecord, error) {
	query := Rebind(driver, `SELECT `+candidateColumns+` FROM candidate WHERE run_id = ? ORDER BY candidate_key ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, runID)
	if err != nil {
		return nil, fmt.Errorf("store: list run candidates: %w", err)
	}
	defer rows.Close()
	var out []CandidateRecord
	for rows.Next() {
		c, err := scanCandidate(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan candidate: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate run candidates: %w", err)
	}
	if out == nil {
		out = []CandidateRecord{}
	}
	return out, nil
}

// FindCandidateByRunKey looks up a candidate by run and deterministic key.
func FindCandidateByRunKey(ctx context.Context, q DBTX, driver Driver, runID, key string) (*CandidateRecord, error) {
	query := Rebind(driver, `SELECT `+candidateColumns+` FROM candidate WHERE run_id = ? AND candidate_key = ?`)
	c, err := scanCandidate(q.QueryRowContext(ctx, query, runID, key))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: find candidate: %w", err)
	}
	return c, nil
}

// GetPendingCandidateForRunForUpdate locks the candidate that still owns this review run.
func GetPendingCandidateForRunForUpdate(ctx context.Context, q DBTX, driver Driver, runID string) (*CandidateRecord, error) {
	query := Rebind(driver, `SELECT `+candidateColumns+` FROM candidate
  WHERE review_run_id = ? AND review_status = ? FOR UPDATE`)
	candidate, err := scanCandidate(q.QueryRowContext(ctx, query, runID, ReviewStatusPending))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	return candidate, err
}

// SetCandidateReviewPending binds a recheck run to the candidate.
func SetCandidateReviewPending(ctx context.Context, q DBTX, driver Driver, id, runID string, now time.Time) error {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE candidate SET review_run_id = ?, review_status = ?, review_requested_at = ?, updated_at = ? WHERE id = ?`)
	if _, err := q.ExecContext(ctx, query, runID, ReviewStatusPending, now, now, id); err != nil {
		return fmt.Errorf("store: set candidate review pending: %w", err)
	}
	return nil
}

// UpdateCandidateReviewResult replaces the snapshot after a recheck and
// increments the candidate version. It returns false if expectedVersion no
// longer matches (a concurrent review result won).
func UpdateCandidateReviewResult(ctx context.Context, q DBTX, driver Driver, c *CandidateRecord, expectedVersion int) (bool, error) {
	c.normalizeJSON()
	now := time.Now().UTC()
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = now
	}
	c.UpdatedAt = normalizeMicro(c.UpdatedAt)
	newVersion := expectedVersion + 1
	query := Rebind(driver, `UPDATE candidate SET
		name_suggest = ?, engine = ?, topology = ?, primary_idc_id = ?,
		members_json = ?, proxies_json = ?, conflicts_json = ?, missing_json = ?, slots_json = ?,
		snapshot_digest = ?, version = ?, status = ?, review_status = ?, reviewed_at = ?, review_expires_at = ?, updated_at = ?
		WHERE id = ? AND version = ?`)
	res, err := q.ExecContext(ctx, query, c.NameSuggest, c.Engine, c.Topology, c.PrimaryIDCID,
		marshalSlice(c.Members), marshalSlice(c.Proxies), marshalSlice(c.Conflicts), marshalSlice(c.MissingMembers), marshalSlice(c.SlotRanges),
		c.SnapshotDigest, newVersion, c.Status, c.ReviewStatus, nullTime(c.ReviewedAt), nullTime(c.ReviewExpiresAt), c.UpdatedAt, c.ID, expectedVersion)
	if err != nil {
		return false, fmt.Errorf("store: update candidate review: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	if n == 1 {
		c.Version = newVersion
	}
	return n == 1, nil
}

// SetCandidateReviewFailed records a failed recheck without changing the
// snapshot or version.
func SetCandidateReviewFailed(ctx context.Context, q DBTX, driver Driver, id string, now time.Time) error {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE candidate SET review_status = ?, review_expires_at = ?, updated_at = ? WHERE id = ?`)
	if _, err := q.ExecContext(ctx, query, ReviewStatusFailed, now, now, id); err != nil {
		return fmt.Errorf("store: set candidate review failed: %w", err)
	}
	return nil
}

// MarkCandidateConfirmed records the cluster created from a candidate.
func MarkCandidateConfirmed(ctx context.Context, q DBTX, driver Driver, id, clusterID string, now time.Time) error {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE candidate SET status = ?, confirmed_cluster_id = ?, updated_at = ? WHERE id = ?`)
	if _, err := q.ExecContext(ctx, query, CandidateStatusConfirmed, clusterID, now, id); err != nil {
		return fmt.Errorf("store: mark candidate confirmed: %w", err)
	}
	return nil
}

// CandidateIDByCluster returns the candidate linked to a confirmed cluster, if
// any (used for audit/history only).
func CandidateIDByCluster(ctx context.Context, q DBTX, driver Driver, clusterID string) (string, error) {
	query := Rebind(driver, `SELECT id FROM candidate WHERE confirmed_cluster_id = ? ORDER BY updated_at DESC, id DESC LIMIT 1`)
	var id string
	err := q.QueryRowContext(ctx, query, clusterID).Scan(&id)
	if isNoRows(err) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("store: candidate by cluster: %w", err)
	}
	return id, nil
}

// Ensure strings import used.
var _ = strings.TrimSpace
