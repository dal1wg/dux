package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Asset lifecycle constants.
const (
	ClusterStatusActive   = "active"
	ClusterStatusDetached = "detached"

	InstanceStateActive   = "active"
	InstanceStateIsolated = "isolated"
	InstanceStateRetired  = "retired"

	BindingStatusActive   = "active"
	BindingStatusReleased = "released"

	ProxyGroupStatusActive   = "active"
	ProxyGroupStatusDetached = "detached"

	OwnerKindInstance = "instance"
	OwnerKindProxy    = "proxy"
)

// Cluster is a confirmed logical cluster.
type Cluster struct {
	ID              string
	ProjectID       string
	IDCID           string
	Name            string
	NameNorm        string
	Engine          string
	Topology        string
	Status          string
	BindingVersion  int64
	ClusterIdentity string
	CreatedBy       string
	CreatedAt       time.Time
	UpdatedAt       time.Time
	DetachedAt      *time.Time
	DetachReason    string
}

// Shard is a confirmed shard within a cluster.
type Shard struct {
	ID         string
	ClusterID  string
	ShardIndex int
	SlotStart  int
	SlotEnd    int
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// Instance is a confirmed deployment identity. Role is a mutable observed
// attribute; management state gates reads/metrics and writes.
type Instance struct {
	ID                       string
	ProjectID                string
	IDCID                    string
	ClusterID                string
	ShardID                  string
	HostID                   string
	Port                     int
	Engine                   string
	Version                  string
	Role                     string
	NodeID                   string
	ProcessStartTime         string
	DataDir                  string
	ManagementState          string
	BindingVersion           int64
	IsolationReason          string
	IsolationObservation     string
	IsolatedAt               *time.Time
	ObservedRole             string
	ObservedVersion          string
	ObservedDataDir          string
	ObservedNodeID           string
	ObservedProcessStartTime string
	ObservedAt               *time.Time
	CreatedAt                time.Time
	UpdatedAt                time.Time
	RetiredAt                *time.Time
	RetireReason             string
}

// EndpointBinding is the immutable history row for an owner's endpoint binding.
type EndpointBinding struct {
	ID             string
	OwnerKind      string
	OwnerID        string
	HostID         string
	Port           int
	BindingVersion int64
	Status         string
	CreatedAt      time.Time
	ReleasedAt     *time.Time
	ReleaseReason  string
}

// PortClaim is the active unique occupation of (host_id, port) shared by data
// and proxy ports.
type PortClaim struct {
	HostID         string
	Port           int
	OwnerKind      string
	OwnerID        string
	BindingVersion int64
	ClaimedAt      time.Time
}

// SlotRangeRow is one persisted slot range owned by a shard.
type SlotRangeRow struct {
	ID             string
	ClusterID      string
	ShardID        string
	StartSlot      int
	EndSlot        int
	BindingVersion int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ProxyGroup is an access proxy group bound to one backend cluster.
type ProxyGroup struct {
	ID             string
	ClusterID      string
	ProjectID      string
	IDCID          string
	Name           string
	NameNorm       string
	Status         string
	BindingVersion int64
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
	DetachedAt     *time.Time
	DetachReason   string
}

// ProxyInstance is one proxy process endpoint.
type ProxyInstance struct {
	ID              string
	ProxyGroupID    string
	ProjectID       string
	IDCID           string
	HostID          string
	HostName        string
	Port            int
	Engine          string
	Version         string
	ManagementState string
	BindingVersion  int64
	CreatedAt       time.Time
	UpdatedAt       time.Time
	RetiredAt       *time.Time
	RetireReason    string
}

// BindingHistory records identity/isolation/revision history.
type BindingHistory struct {
	ID              string
	InstanceID      string
	ClusterID       string
	OldVersion      int64
	NewVersion      int64
	Action          string
	Reason          string
	ChangedBy       string
	ObservationJSON string
	CreatedAt       time.Time
}

// CreateCluster inserts a cluster row.
func CreateCluster(ctx context.Context, q DBTX, driver Driver, c *Cluster) error {
	if c.ID == "" {
		c.ID = uuid.NewString()
	}
	if c.NameNorm == "" {
		c.NameNorm = NormalizeUsername(c.Name)
	}
	if c.Status == "" {
		c.Status = ClusterStatusActive
	}
	if c.BindingVersion <= 0 {
		c.BindingVersion = 1
	}
	now := time.Now().UTC()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = now
	}
	if c.UpdatedAt.IsZero() {
		c.UpdatedAt = c.CreatedAt
	}
	c.CreatedAt = normalizeMicro(c.CreatedAt)
	c.UpdatedAt = normalizeMicro(c.UpdatedAt)
	query := Rebind(driver, `INSERT INTO cluster (id, project_id, idc_id, name, name_norm, engine, topology, status, binding_version, cluster_identity, created_by, created_at, updated_at, detached_at, detach_reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '')`)
	if _, err := q.ExecContext(ctx, query, c.ID, c.ProjectID, c.IDCID, c.Name, c.NameNorm, c.Engine, c.Topology, c.Status, c.BindingVersion, c.ClusterIdentity, c.CreatedBy, c.CreatedAt, c.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: cluster name already exists in project and idc", ErrConflict)
		}
		return fmt.Errorf("store: create cluster: %w", err)
	}
	return nil
}

const clusterColumns = `id, project_id, idc_id, name, name_norm, engine, topology, status, binding_version, cluster_identity, created_by, created_at, updated_at, detached_at, detach_reason`

func scanCluster(row rowScanner) (*Cluster, error) {
	var (
		c          Cluster
		detachedAt sql.NullTime
	)
	if err := row.Scan(&c.ID, &c.ProjectID, &c.IDCID, &c.Name, &c.NameNorm, &c.Engine, &c.Topology, &c.Status, &c.BindingVersion, &c.ClusterIdentity, &c.CreatedBy, &c.CreatedAt, &c.UpdatedAt, &detachedAt, &c.DetachReason); err != nil {
		return nil, err
	}
	if detachedAt.Valid {
		t := detachedAt.Time.UTC()
		c.DetachedAt = &t
	}
	c.CreatedAt = c.CreatedAt.UTC()
	c.UpdatedAt = c.UpdatedAt.UTC()
	return &c, nil
}

// GetCluster loads a cluster by ID.
func GetCluster(ctx context.Context, q DBTX, driver Driver, id string) (*Cluster, error) {
	query := Rebind(driver, `SELECT `+clusterColumns+` FROM cluster WHERE id = ?`)
	c, err := scanCluster(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get cluster: %w", err)
	}
	return c, nil
}

// GetClusterForUpdate locks a cluster row inside a transaction.
func GetClusterForUpdate(ctx context.Context, q DBTX, driver Driver, id string) (*Cluster, error) {
	query := Rebind(driver, `SELECT `+clusterColumns+` FROM cluster WHERE id = ? FOR UPDATE`)
	c, err := scanCluster(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: lock cluster: %w", err)
	}
	return c, nil
}

// ClusterFilter filters cluster list queries.
type ClusterFilter struct {
	ProjectID     string
	IDCID         string
	Status        string
	Limit         int
	BeforeCreated *time.Time
	BeforeID      string
}

// ListClusters returns clusters ordered by created_at DESC, id DESC.
func ListClusters(ctx context.Context, q DBTX, driver Driver, f ClusterFilter) ([]Cluster, error) {
	var (
		conds []string
		args  []any
	)
	conds = append(conds, "1=1")
	if f.ProjectID != "" {
		conds = append(conds, "project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.IDCID != "" {
		conds = append(conds, "idc_id = ?")
		args = append(args, f.IDCID)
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
	query := Rebind(driver, `SELECT `+clusterColumns+` FROM cluster WHERE `+strings.Join(conds, " AND ")+` ORDER BY created_at DESC, id DESC LIMIT ?`)
	args = append(args, limit)
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list clusters: %w", err)
	}
	defer rows.Close()
	var out []Cluster
	for rows.Next() {
		c, err := scanCluster(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan cluster: %w", err)
		}
		out = append(out, *c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate clusters: %w", err)
	}
	if out == nil {
		out = []Cluster{}
	}
	return out, nil
}

// MarkClusterDetached updates a cluster to detached status and bumps its
// binding version. It returns false when already detached.
func MarkClusterDetached(ctx context.Context, q DBTX, driver Driver, id, reason string, now time.Time) (bool, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE cluster SET status = ?, detached_at = ?, detach_reason = ?, binding_version = binding_version + 1, updated_at = ? WHERE id = ? AND status = ?`)
	res, err := q.ExecContext(ctx, query, ClusterStatusDetached, now, reason, now, id, ClusterStatusActive)
	if err != nil {
		return false, fmt.Errorf("store: detach cluster: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// BumpClusterBindingVersion increments a cluster's binding version.
func BumpClusterBindingVersion(ctx context.Context, q DBTX, driver Driver, id string, now time.Time) (int64, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE cluster SET binding_version = binding_version + 1, updated_at = ? WHERE id = ?`)
	res, err := q.ExecContext(ctx, query, now, id)
	if err != nil {
		return 0, fmt.Errorf("store: bump cluster binding version: %w", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, ErrNotFound
	}
	var v int64
	sel := Rebind(driver, `SELECT binding_version FROM cluster WHERE id = ?`)
	if err := q.QueryRowContext(ctx, sel, id).Scan(&v); err != nil {
		return 0, fmt.Errorf("store: read cluster version: %w", err)
	}
	return v, nil
}

// CreateShard inserts a shard.
func CreateShard(ctx context.Context, q DBTX, driver Driver, s *Shard) error {
	if s.ID == "" {
		s.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if s.CreatedAt.IsZero() {
		s.CreatedAt = now
	}
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = s.CreatedAt
	}
	s.CreatedAt = normalizeMicro(s.CreatedAt)
	s.UpdatedAt = normalizeMicro(s.UpdatedAt)
	query := Rebind(driver, `INSERT INTO shard (id, cluster_id, shard_index, slot_start, slot_end, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, s.ID, s.ClusterID, s.ShardIndex, s.SlotStart, s.SlotEnd, s.CreatedAt, s.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: shard index already exists", ErrConflict)
		}
		return fmt.Errorf("store: create shard: %w", err)
	}
	return nil
}

// ListShardsByCluster returns shards ordered by index.
func ListShardsByCluster(ctx context.Context, q DBTX, driver Driver, clusterID string) ([]Shard, error) {
	query := Rebind(driver, `SELECT id, cluster_id, shard_index, slot_start, slot_end, created_at, updated_at FROM shard WHERE cluster_id = ? ORDER BY shard_index ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, clusterID)
	if err != nil {
		return nil, fmt.Errorf("store: list shards: %w", err)
	}
	defer rows.Close()
	var out []Shard
	for rows.Next() {
		var s Shard
		if err := rows.Scan(&s.ID, &s.ClusterID, &s.ShardIndex, &s.SlotStart, &s.SlotEnd, &s.CreatedAt, &s.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan shard: %w", err)
		}
		s.CreatedAt = s.CreatedAt.UTC()
		s.UpdatedAt = s.UpdatedAt.UTC()
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate shards: %w", err)
	}
	if out == nil {
		out = []Shard{}
	}
	return out, nil
}

// CreateInstance inserts a confirmed or replacement instance row.
func CreateInstance(ctx context.Context, q DBTX, driver Driver, in *Instance) error {
	if in.ID == "" {
		in.ID = uuid.NewString()
	}
	if in.ManagementState == "" {
		in.ManagementState = InstanceStateActive
	}
	if in.BindingVersion <= 0 {
		in.BindingVersion = 1
	}
	now := time.Now().UTC()
	if in.CreatedAt.IsZero() {
		in.CreatedAt = now
	}
	if in.UpdatedAt.IsZero() {
		in.UpdatedAt = in.CreatedAt
	}
	in.CreatedAt = normalizeMicro(in.CreatedAt)
	in.UpdatedAt = normalizeMicro(in.UpdatedAt)
	query := Rebind(driver, `INSERT INTO instance (id, project_id, idc_id, cluster_id, shard_id, host_id, port, engine, version, role, node_id, process_start_time, data_dir,
		management_state, binding_version, isolation_reason, isolation_observation, isolated_at,
		observed_role, observed_version, observed_data_dir, observed_node_id, observed_process_start_time, observed_at,
		created_at, updated_at, retired_at, retire_reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '')`)
	args := []any{in.ID, in.ProjectID, in.IDCID, in.ClusterID, in.ShardID, in.HostID, in.Port, in.Engine, in.Version, in.Role, in.NodeID, in.ProcessStartTime, in.DataDir,
		in.ManagementState, in.BindingVersion, in.IsolationReason, in.IsolationObservation, nullTime(in.IsolatedAt),
		in.ObservedRole, in.ObservedVersion, in.ObservedDataDir, in.ObservedNodeID, in.ObservedProcessStartTime, nullTime(in.ObservedAt),
		in.CreatedAt, in.UpdatedAt}
	if _, err := q.ExecContext(ctx, query, args...); err != nil {
		return fmt.Errorf("store: create instance: %w", err)
	}
	return nil
}

const instanceColumns = `id, project_id, idc_id, cluster_id, shard_id, host_id, port, engine, version, role, node_id, process_start_time, data_dir,
	management_state, binding_version, isolation_reason, isolation_observation, isolated_at,
	observed_role, observed_version, observed_data_dir, observed_node_id, observed_process_start_time, observed_at,
	created_at, updated_at, retired_at, retire_reason`

func scanInstance(row rowScanner) (*Instance, error) {
	var (
		in         Instance
		isolatedAt sql.NullTime
		observedAt sql.NullTime
		retiredAt  sql.NullTime
	)
	if err := row.Scan(&in.ID, &in.ProjectID, &in.IDCID, &in.ClusterID, &in.ShardID, &in.HostID, &in.Port, &in.Engine, &in.Version, &in.Role, &in.NodeID, &in.ProcessStartTime, &in.DataDir,
		&in.ManagementState, &in.BindingVersion, &in.IsolationReason, &in.IsolationObservation, &isolatedAt,
		&in.ObservedRole, &in.ObservedVersion, &in.ObservedDataDir, &in.ObservedNodeID, &in.ObservedProcessStartTime, &observedAt,
		&in.CreatedAt, &in.UpdatedAt, &retiredAt, &in.RetireReason); err != nil {
		return nil, err
	}
	if isolatedAt.Valid {
		t := isolatedAt.Time.UTC()
		in.IsolatedAt = &t
	}
	if observedAt.Valid {
		t := observedAt.Time.UTC()
		in.ObservedAt = &t
	}
	if retiredAt.Valid {
		t := retiredAt.Time.UTC()
		in.RetiredAt = &t
	}
	in.CreatedAt = in.CreatedAt.UTC()
	in.UpdatedAt = in.UpdatedAt.UTC()
	return &in, nil
}

// GetInstance loads an instance by ID.
func GetInstance(ctx context.Context, q DBTX, driver Driver, id string) (*Instance, error) {
	query := Rebind(driver, `SELECT `+instanceColumns+` FROM instance WHERE id = ?`)
	in, err := scanInstance(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get instance: %w", err)
	}
	return in, nil
}

// GetInstanceForUpdate locks an instance row inside a transaction.
func GetInstanceForUpdate(ctx context.Context, q DBTX, driver Driver, id string) (*Instance, error) {
	query := Rebind(driver, `SELECT `+instanceColumns+` FROM instance WHERE id = ? FOR UPDATE`)
	in, err := scanInstance(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: lock instance: %w", err)
	}
	return in, nil
}

// ListInstancesByCluster returns all non-retired instances for a cluster.
func ListInstancesByCluster(ctx context.Context, q DBTX, driver Driver, clusterID string) ([]Instance, error) {
	query := Rebind(driver, `SELECT `+instanceColumns+` FROM instance WHERE cluster_id = ? AND management_state <> ? ORDER BY shard_id ASC, role ASC, port ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, clusterID, InstanceStateRetired)
	if err != nil {
		return nil, fmt.Errorf("store: list instances: %w", err)
	}
	defer rows.Close()
	var out []Instance
	for rows.Next() {
		in, err := scanInstance(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan instance: %w", err)
		}
		out = append(out, *in)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate instances: %w", err)
	}
	if out == nil {
		out = []Instance{}
	}
	return out, nil
}

// ClusterHasIsolatedInstanceForUpdate locks all live instance rows so a
// concurrent isolation cannot race past the detach check.
func ClusterHasIsolatedInstanceForUpdate(ctx context.Context, q DBTX, driver Driver, clusterID string) (bool, error) {
	query := Rebind(driver, `SELECT management_state FROM instance WHERE cluster_id = ? AND management_state <> ? ORDER BY id FOR UPDATE`)
	rows, err := q.QueryContext(ctx, query, clusterID, InstanceStateRetired)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	isolated := false
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			return false, err
		}
		isolated = isolated || state == InstanceStateIsolated
	}
	return isolated, rows.Err()
}

// ListActiveInstances returns instances that are not retired, ordered by host,
// port, id (used by reconciliation and tests).
func ListActiveInstances(ctx context.Context, q DBTX, driver Driver) ([]Instance, error) {
	query := Rebind(driver, `SELECT `+instanceColumns+` FROM instance WHERE management_state <> ? ORDER BY host_id ASC, port ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, InstanceStateRetired)
	if err != nil {
		return nil, fmt.Errorf("store: list active instances: %w", err)
	}
	defer rows.Close()
	var out []Instance
	for rows.Next() {
		in, err := scanInstance(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan instance: %w", err)
		}
		out = append(out, *in)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate active instances: %w", err)
	}
	if out == nil {
		out = []Instance{}
	}
	return out, nil
}

// UpdateInstanceObserved refreshes observed attributes without changing
// identity or binding version (role changes keep the instance ID).
func UpdateInstanceObserved(ctx context.Context, q DBTX, driver Driver, id, observedRole, observedVersion, observedDataDir, observedNodeID, observedProcessStartTime string, observedAt, now time.Time) error {
	query := Rebind(driver, `UPDATE instance SET observed_role = ?, observed_version = ?, observed_data_dir = ?, observed_node_id = ?, observed_process_start_time = ?,
		process_start_time = CASE WHEN ? <> '' THEN ? ELSE process_start_time END,
		observed_at = ?, updated_at = ? WHERE id = ?`)
	if _, err := q.ExecContext(ctx, query, observedRole, observedVersion, observedDataDir, observedNodeID, observedProcessStartTime,
		observedProcessStartTime, observedProcessStartTime, normalizeMicro(observedAt), normalizeMicro(now), id); err != nil {
		return fmt.Errorf("store: update instance observed: %w", err)
	}
	return nil
}

// IsolateInstance marks an instance isolated, bumps binding_version and stores
// the conflicting observation evidence for later review.
func IsolateInstance(ctx context.Context, q DBTX, driver Driver, id, reason, observationJSON string, now time.Time) (int64, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE instance SET management_state = ?, isolation_reason = ?, isolation_observation = ?, isolated_at = ?, binding_version = binding_version + 1, updated_at = ? WHERE id = ? AND management_state = ?`)
	res, err := q.ExecContext(ctx, query, InstanceStateIsolated, reason, observationJSON, now, now, id, InstanceStateActive)
	if err != nil {
		return 0, fmt.Errorf("store: isolate instance: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, ErrConflict
	}
	var v int64
	sel := Rebind(driver, `SELECT binding_version FROM instance WHERE id = ?`)
	if err := q.QueryRowContext(ctx, sel, id).Scan(&v); err != nil {
		return 0, fmt.Errorf("store: read isolated version: %w", err)
	}
	return v, nil
}

// RestoreInstance clears isolation, increments binding_version and updates
// observed attributes from the reviewed observation.
func RestoreInstance(ctx context.Context, q DBTX, driver Driver, id, reason, observationJSON, observedRole, observedVersion, observedDataDir, observedNodeID, observedProcessStartTime string, observedAt, now time.Time) (int64, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE instance SET management_state = ?, isolation_reason = '', isolation_observation = '', isolated_at = NULL,
		binding_version = binding_version + 1, observed_role = ?, observed_version = ?, observed_data_dir = ?, observed_node_id = ?, observed_process_start_time = ?,
		process_start_time = CASE WHEN ? <> '' THEN ? ELSE process_start_time END,
		observed_at = ?, updated_at = ?
		WHERE id = ? AND management_state = ?`)
	res, err := q.ExecContext(ctx, query, InstanceStateActive, observedRole, observedVersion, observedDataDir, observedNodeID, observedProcessStartTime,
		observedProcessStartTime, observedProcessStartTime, normalizeMicro(observedAt), now, id, InstanceStateIsolated)
	if err != nil {
		return 0, fmt.Errorf("store: restore instance: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, ErrConflict
	}
	var v int64
	sel := Rebind(driver, `SELECT binding_version FROM instance WHERE id = ?`)
	if err := q.QueryRowContext(ctx, sel, id).Scan(&v); err != nil {
		return 0, fmt.Errorf("store: read restored version: %w", err)
	}
	return v, nil
}

// RetireInstance marks an instance retired with a reason and bumps version.
func RetireInstance(ctx context.Context, q DBTX, driver Driver, id, reason string, now time.Time) (int64, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE instance SET management_state = ?, retired_at = ?, retire_reason = ?, binding_version = binding_version + 1, updated_at = ? WHERE id = ? AND management_state <> ?`)
	res, err := q.ExecContext(ctx, query, InstanceStateRetired, now, reason, now, id, InstanceStateRetired)
	if err != nil {
		return 0, fmt.Errorf("store: retire instance: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n != 1 {
		return 0, ErrNotFound
	}
	var v int64
	sel := Rebind(driver, `SELECT binding_version FROM instance WHERE id = ?`)
	if err := q.QueryRowContext(ctx, sel, id).Scan(&v); err != nil {
		return 0, fmt.Errorf("store: read retired version: %w", err)
	}
	return v, nil
}

// CreateEndpointBinding inserts an endpoint binding history row.
func CreateEndpointBinding(ctx context.Context, q DBTX, driver Driver, b *EndpointBinding) error {
	if b.ID == "" {
		b.ID = uuid.NewString()
	}
	if b.Status == "" {
		b.Status = BindingStatusActive
	}
	if b.BindingVersion <= 0 {
		b.BindingVersion = 1
	}
	now := time.Now().UTC()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	}
	b.CreatedAt = normalizeMicro(b.CreatedAt)
	query := Rebind(driver, `INSERT INTO endpoint_binding (id, owner_kind, owner_id, host_id, port, binding_version, status, created_at, released_at, release_reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, NULL, '')`)
	if _, err := q.ExecContext(ctx, query, b.ID, b.OwnerKind, b.OwnerID, b.HostID, b.Port, b.BindingVersion, b.Status, b.CreatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: endpoint binding already exists for owner", ErrConflict)
		}
		return fmt.Errorf("store: create endpoint binding: %w", err)
	}
	return nil
}

// ClaimPort inserts an active port claim; duplicate (host,port) returns
// ErrConflict. Proxy and backend ports share the same occupation domain.
func ClaimPort(ctx context.Context, q DBTX, driver Driver, c *PortClaim) error {
	now := time.Now().UTC()
	if c.ClaimedAt.IsZero() {
		c.ClaimedAt = now
	}
	c.ClaimedAt = normalizeMicro(c.ClaimedAt)
	query := Rebind(driver, `INSERT INTO port_claim (host_id, port, owner_kind, owner_id, binding_version, claimed_at) VALUES (?, ?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, c.HostID, c.Port, c.OwnerKind, c.OwnerID, c.BindingVersion, c.ClaimedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: port is already bound on host", ErrConflict)
		}
		return fmt.Errorf("store: claim port: %w", err)
	}
	return nil
}

// GetPortClaim loads the active claim for a host+port.
func GetPortClaim(ctx context.Context, q DBTX, driver Driver, hostID string, port int) (*PortClaim, error) {
	query := Rebind(driver, `SELECT host_id, port, owner_kind, owner_id, binding_version, claimed_at FROM port_claim WHERE host_id = ? AND port = ?`)
	var c PortClaim
	err := q.QueryRowContext(ctx, query, hostID, port).Scan(&c.HostID, &c.Port, &c.OwnerKind, &c.OwnerID, &c.BindingVersion, &c.ClaimedAt)
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get port claim: %w", err)
	}
	c.ClaimedAt = c.ClaimedAt.UTC()
	return &c, nil
}

// ReleasePortClaimsByCluster deletes active port claims for all instances and
// proxies belonging to a cluster.
func ReleasePortClaimsByCluster(ctx context.Context, q DBTX, driver Driver, clusterID string, now time.Time) (int64, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `DELETE FROM port_claim WHERE (owner_kind = ? AND owner_id IN (SELECT id FROM instance WHERE cluster_id = ?)) OR (owner_kind = ? AND owner_id IN (SELECT pi.id FROM proxy_instance pi JOIN proxy_group pg ON pg.id = pi.proxy_group_id WHERE pg.cluster_id = ?))`)
	res, err := q.ExecContext(ctx, query, OwnerKindInstance, clusterID, OwnerKindProxy, clusterID)
	if err != nil {
		return 0, fmt.Errorf("store: release cluster port claims: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ReleasePortClaimByOwner deletes the active port claim for one owner.
func ReleasePortClaimByOwner(ctx context.Context, q DBTX, driver Driver, ownerKind, ownerID string) error {
	query := Rebind(driver, `DELETE FROM port_claim WHERE owner_kind = ? AND owner_id = ?`)
	if _, err := q.ExecContext(ctx, query, ownerKind, ownerID); err != nil {
		return fmt.Errorf("store: release port claim: %w", err)
	}
	return nil
}

// ReleasePortClaimsByProxyGroup deletes active port claims for a proxy group.
func ReleasePortClaimsByProxyGroup(ctx context.Context, q DBTX, driver Driver, groupID string, now time.Time) (int64, error) {
	query := Rebind(driver, `DELETE FROM port_claim WHERE owner_kind = ? AND owner_id IN (SELECT id FROM proxy_instance WHERE proxy_group_id = ?)`)
	res, err := q.ExecContext(ctx, query, OwnerKindProxy, groupID)
	if err != nil {
		return 0, fmt.Errorf("store: release proxy group port claims: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// ReleaseEndpointBindingsByCluster marks endpoint bindings released.
func ReleaseEndpointBindingsByCluster(ctx context.Context, q DBTX, driver Driver, clusterID, reason string, now time.Time) error {
	now = normalizeMicro(now)
	now = normalizeMicro(now)
	// Instances
	q1 := Rebind(driver, `UPDATE endpoint_binding SET status = ?, released_at = ?, release_reason = ? WHERE status = ? AND owner_kind = ? AND owner_id IN (SELECT id FROM instance WHERE cluster_id = ?)`)
	if _, err := q.ExecContext(ctx, q1, BindingStatusReleased, now, reason, BindingStatusActive, OwnerKindInstance, clusterID); err != nil {
		return fmt.Errorf("store: release instance bindings: %w", err)
	}
	q2 := Rebind(driver, `UPDATE endpoint_binding SET status = ?, released_at = ?, release_reason = ? WHERE status = ? AND owner_kind = ? AND owner_id IN (SELECT pi.id FROM proxy_instance pi JOIN proxy_group pg ON pg.id = pi.proxy_group_id WHERE pg.cluster_id = ?)`)
	if _, err := q.ExecContext(ctx, q2, BindingStatusReleased, now, reason, BindingStatusActive, OwnerKindProxy, clusterID); err != nil {
		return fmt.Errorf("store: release proxy bindings: %w", err)
	}
	return nil
}

// ReleaseEndpointBindingsByProxyGroup marks a proxy group's bindings released.
func ReleaseEndpointBindingsByProxyGroup(ctx context.Context, q DBTX, driver Driver, groupID, reason string, now time.Time) error {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE endpoint_binding SET status = ?, released_at = ?, release_reason = ? WHERE status = ? AND owner_kind = ? AND owner_id IN (SELECT id FROM proxy_instance WHERE proxy_group_id = ?)`)
	if _, err := q.ExecContext(ctx, query, BindingStatusReleased, now, reason, BindingStatusActive, OwnerKindProxy, groupID); err != nil {
		return fmt.Errorf("store: release proxy group bindings: %w", err)
	}
	return nil
}

// ReleaseEndpointBinding releases one owner's active binding.
func ReleaseEndpointBinding(ctx context.Context, q DBTX, driver Driver, ownerKind, ownerID, reason string, now time.Time) error {
	query := Rebind(driver, `UPDATE endpoint_binding SET status = ?, released_at = ?, release_reason = ? WHERE owner_kind = ? AND owner_id = ? AND status = ?`)
	if _, err := q.ExecContext(ctx, query, BindingStatusReleased, normalizeMicro(now), reason, ownerKind, ownerID, BindingStatusActive); err != nil {
		return fmt.Errorf("store: release endpoint binding: %w", err)
	}
	return nil
}

// CreateSlotRange inserts a slot range row.
func CreateSlotRange(ctx context.Context, q DBTX, driver Driver, r *SlotRangeRow) error {
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	now := time.Now().UTC()
	if r.CreatedAt.IsZero() {
		r.CreatedAt = now
	}
	if r.UpdatedAt.IsZero() {
		r.UpdatedAt = r.CreatedAt
	}
	r.CreatedAt = normalizeMicro(r.CreatedAt)
	r.UpdatedAt = normalizeMicro(r.UpdatedAt)
	query := Rebind(driver, `INSERT INTO slot_range (id, cluster_id, shard_id, start_slot, end_slot, binding_version, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, r.ID, r.ClusterID, r.ShardID, r.StartSlot, r.EndSlot, r.BindingVersion, r.CreatedAt, r.UpdatedAt); err != nil {
		return fmt.Errorf("store: create slot range: %w", err)
	}
	return nil
}

// ListSlotRangesByCluster returns slot ranges ordered by start slot.
func ListSlotRangesByCluster(ctx context.Context, q DBTX, driver Driver, clusterID string) ([]SlotRangeRow, error) {
	query := Rebind(driver, `SELECT id, cluster_id, shard_id, start_slot, end_slot, binding_version, created_at, updated_at FROM slot_range WHERE cluster_id = ? ORDER BY start_slot ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, clusterID)
	if err != nil {
		return nil, fmt.Errorf("store: list slot ranges: %w", err)
	}
	defer rows.Close()
	var out []SlotRangeRow
	for rows.Next() {
		var r SlotRangeRow
		if err := rows.Scan(&r.ID, &r.ClusterID, &r.ShardID, &r.StartSlot, &r.EndSlot, &r.BindingVersion, &r.CreatedAt, &r.UpdatedAt); err != nil {
			return nil, fmt.Errorf("store: scan slot range: %w", err)
		}
		r.CreatedAt = r.CreatedAt.UTC()
		r.UpdatedAt = r.UpdatedAt.UTC()
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate slot ranges: %w", err)
	}
	if out == nil {
		out = []SlotRangeRow{}
	}
	return out, nil
}

// CreateProxyGroup inserts a proxy group for a backend cluster.
func CreateProxyGroup(ctx context.Context, q DBTX, driver Driver, g *ProxyGroup) error {
	if g.ID == "" {
		g.ID = uuid.NewString()
	}
	if g.NameNorm == "" {
		g.NameNorm = NormalizeUsername(g.Name)
	}
	if g.Status == "" {
		g.Status = ProxyGroupStatusActive
	}
	if g.BindingVersion <= 0 {
		g.BindingVersion = 1
	}
	now := time.Now().UTC()
	if g.CreatedAt.IsZero() {
		g.CreatedAt = now
	}
	if g.UpdatedAt.IsZero() {
		g.UpdatedAt = g.CreatedAt
	}
	g.CreatedAt = normalizeMicro(g.CreatedAt)
	g.UpdatedAt = normalizeMicro(g.UpdatedAt)
	query := Rebind(driver, `INSERT INTO proxy_group (id, cluster_id, project_id, idc_id, name, name_norm, status, binding_version, created_by, created_at, updated_at, detached_at, detach_reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '')`)
	if _, err := q.ExecContext(ctx, query, g.ID, g.ClusterID, g.ProjectID, g.IDCID, g.Name, g.NameNorm, g.Status, g.BindingVersion, g.CreatedBy, g.CreatedAt, g.UpdatedAt); err != nil {
		if isUniqueViolation(driver, err) {
			return fmt.Errorf("%w: proxy group name already exists in cluster", ErrConflict)
		}
		return fmt.Errorf("store: create proxy group: %w", err)
	}
	return nil
}

const proxyGroupColumns = `id, cluster_id, project_id, idc_id, name, name_norm, status, binding_version, created_by, created_at, updated_at, detached_at, detach_reason`

func scanProxyGroup(row rowScanner) (*ProxyGroup, error) {
	var (
		g          ProxyGroup
		detachedAt sql.NullTime
	)
	if err := row.Scan(&g.ID, &g.ClusterID, &g.ProjectID, &g.IDCID, &g.Name, &g.NameNorm, &g.Status, &g.BindingVersion, &g.CreatedBy, &g.CreatedAt, &g.UpdatedAt, &detachedAt, &g.DetachReason); err != nil {
		return nil, err
	}
	if detachedAt.Valid {
		t := detachedAt.Time.UTC()
		g.DetachedAt = &t
	}
	g.CreatedAt = g.CreatedAt.UTC()
	g.UpdatedAt = g.UpdatedAt.UTC()
	return &g, nil
}

// GetProxyGroup loads a proxy group.
func GetProxyGroup(ctx context.Context, q DBTX, driver Driver, id string) (*ProxyGroup, error) {
	query := Rebind(driver, `SELECT `+proxyGroupColumns+` FROM proxy_group WHERE id = ?`)
	g, err := scanProxyGroup(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: get proxy group: %w", err)
	}
	return g, nil
}

// GetProxyGroupForUpdate locks a proxy group.
func GetProxyGroupForUpdate(ctx context.Context, q DBTX, driver Driver, id string) (*ProxyGroup, error) {
	query := Rebind(driver, `SELECT `+proxyGroupColumns+` FROM proxy_group WHERE id = ? FOR UPDATE`)
	g, err := scanProxyGroup(q.QueryRowContext(ctx, query, id))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: lock proxy group: %w", err)
	}
	return g, nil
}

// ListProxyGroupsByCluster returns proxy groups for a cluster.
func ListProxyGroupsByCluster(ctx context.Context, q DBTX, driver Driver, clusterID string) ([]ProxyGroup, error) {
	query := Rebind(driver, `SELECT `+proxyGroupColumns+` FROM proxy_group WHERE cluster_id = ? ORDER BY created_at ASC, id ASC`)
	rows, err := q.QueryContext(ctx, query, clusterID)
	if err != nil {
		return nil, fmt.Errorf("store: list proxy groups: %w", err)
	}
	defer rows.Close()
	var out []ProxyGroup
	for rows.Next() {
		g, err := scanProxyGroup(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan proxy group: %w", err)
		}
		out = append(out, *g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate proxy groups: %w", err)
	}
	if out == nil {
		out = []ProxyGroup{}
	}
	return out, nil
}

// MarkProxyGroupDetached detaches a proxy group and its instances/bindings.
func MarkProxyGroupDetached(ctx context.Context, q DBTX, driver Driver, id, reason string, now time.Time) (bool, error) {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE proxy_group SET status = ?, detached_at = ?, detach_reason = ?, binding_version = binding_version + 1, updated_at = ? WHERE id = ? AND status = ?`)
	res, err := q.ExecContext(ctx, query, ProxyGroupStatusDetached, now, reason, now, id, ProxyGroupStatusActive)
	if err != nil {
		return false, fmt.Errorf("store: detach proxy group: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// RetireProxyInstancesByGroup retires all active proxy instances in a group.
func RetireProxyInstancesByGroup(ctx context.Context, q DBTX, driver Driver, groupID, reason string, now time.Time) error {
	now = normalizeMicro(now)
	query := Rebind(driver, `UPDATE proxy_instance SET management_state = ?, retired_at = ?, retire_reason = ?, updated_at = ? WHERE proxy_group_id = ? AND management_state <> ?`)
	if _, err := q.ExecContext(ctx, query, InstanceStateRetired, now, reason, now, groupID, InstanceStateRetired); err != nil {
		return fmt.Errorf("store: retire proxy instances: %w", err)
	}
	return nil
}

// CreateProxyInstance inserts a proxy instance row.
func CreateProxyInstance(ctx context.Context, q DBTX, driver Driver, p *ProxyInstance) error {
	if p.ID == "" {
		p.ID = uuid.NewString()
	}
	if p.ManagementState == "" {
		p.ManagementState = InstanceStateActive
	}
	if p.BindingVersion <= 0 {
		p.BindingVersion = 1
	}
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = p.CreatedAt
	}
	p.CreatedAt = normalizeMicro(p.CreatedAt)
	p.UpdatedAt = normalizeMicro(p.UpdatedAt)
	query := Rebind(driver, `INSERT INTO proxy_instance (id, proxy_group_id, project_id, idc_id, host_id, port, engine, version, management_state, binding_version, created_at, updated_at, retired_at, retire_reason)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, '')`)
	if _, err := q.ExecContext(ctx, query, p.ID, p.ProxyGroupID, p.ProjectID, p.IDCID, p.HostID, p.Port, p.Engine, p.Version, p.ManagementState, p.BindingVersion, p.CreatedAt, p.UpdatedAt); err != nil {
		return fmt.Errorf("store: create proxy instance: %w", err)
	}
	return nil
}

// ListProxyInstancesByGroup returns proxy instances for a group.
func ListProxyInstancesByGroup(ctx context.Context, q DBTX, driver Driver, groupID string) ([]ProxyInstance, error) {
	query := Rebind(driver, `SELECT pi.id, pi.proxy_group_id, pi.project_id, pi.idc_id, pi.host_id, COALESCE(h.name, ''), pi.port, pi.engine, pi.version, pi.management_state, pi.binding_version, pi.created_at, pi.updated_at, pi.retired_at, pi.retire_reason
		FROM proxy_instance pi LEFT JOIN host h ON h.id = pi.host_id WHERE pi.proxy_group_id = ? ORDER BY pi.port ASC, pi.id ASC`)
	rows, err := q.QueryContext(ctx, query, groupID)
	if err != nil {
		return nil, fmt.Errorf("store: list proxy instances: %w", err)
	}
	defer rows.Close()
	var out []ProxyInstance
	for rows.Next() {
		var (
			p         ProxyInstance
			retiredAt sql.NullTime
		)
		if err := rows.Scan(&p.ID, &p.ProxyGroupID, &p.ProjectID, &p.IDCID, &p.HostID, &p.HostName, &p.Port, &p.Engine, &p.Version, &p.ManagementState, &p.BindingVersion, &p.CreatedAt, &p.UpdatedAt, &retiredAt, &p.RetireReason); err != nil {
			return nil, fmt.Errorf("store: scan proxy instance: %w", err)
		}
		if retiredAt.Valid {
			t := retiredAt.Time.UTC()
			p.RetiredAt = &t
		}
		p.CreatedAt = p.CreatedAt.UTC()
		p.UpdatedAt = p.UpdatedAt.UTC()
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate proxy instances: %w", err)
	}
	if out == nil {
		out = []ProxyInstance{}
	}
	return out, nil
}

// CreateBindingHistory appends an identity/binding revision record.
func CreateBindingHistory(ctx context.Context, q DBTX, driver Driver, h *BindingHistory) error {
	if h.ID == "" {
		h.ID = uuid.NewString()
	}
	if h.CreatedAt.IsZero() {
		h.CreatedAt = time.Now().UTC()
	}
	h.CreatedAt = normalizeMicro(h.CreatedAt)
	if h.ObservationJSON == "" {
		h.ObservationJSON = "{}"
	}
	query := Rebind(driver, `INSERT INTO binding_history (id, instance_id, cluster_id, old_version, new_version, action, reason, changed_by, observation_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if _, err := q.ExecContext(ctx, query, h.ID, h.InstanceID, h.ClusterID, h.OldVersion, h.NewVersion, h.Action, h.Reason, h.ChangedBy, h.ObservationJSON, h.CreatedAt); err != nil {
		return fmt.Errorf("store: create binding history: %w", err)
	}
	return nil
}

// ListBindingHistoryByInstance returns binding history newest first.
func ListBindingHistoryByInstance(ctx context.Context, q DBTX, driver Driver, instanceID string) ([]BindingHistory, error) {
	query := Rebind(driver, `SELECT id, instance_id, cluster_id, old_version, new_version, action, reason, changed_by, observation_json, created_at FROM binding_history WHERE instance_id = ? ORDER BY created_at DESC, id DESC`)
	rows, err := q.QueryContext(ctx, query, instanceID)
	if err != nil {
		return nil, fmt.Errorf("store: list binding history: %w", err)
	}
	defer rows.Close()
	var out []BindingHistory
	for rows.Next() {
		var h BindingHistory
		if err := rows.Scan(&h.ID, &h.InstanceID, &h.ClusterID, &h.OldVersion, &h.NewVersion, &h.Action, &h.Reason, &h.ChangedBy, &h.ObservationJSON, &h.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan binding history: %w", err)
		}
		h.CreatedAt = h.CreatedAt.UTC()
		out = append(out, h)
	}
	if rows.Err() != nil {
		return nil, fmt.Errorf("store: iterate binding history: %w", rows.Err())
	}
	if out == nil {
		out = []BindingHistory{}
	}
	return out, nil
}

// FindInstanceByHostPort returns an active/isolated instance on host+port.
func FindInstanceByHostPort(ctx context.Context, q DBTX, driver Driver, hostID string, port int) (*Instance, error) {
	query := Rebind(driver, `SELECT `+instanceColumns+` FROM instance WHERE host_id = ? AND port = ? AND management_state <> ? ORDER BY created_at DESC, id DESC LIMIT 1`)
	in, err := scanInstance(q.QueryRowContext(ctx, query, hostID, port, InstanceStateRetired))
	if isNoRows(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("store: find instance by host port: %w", err)
	}
	return in, nil
}
