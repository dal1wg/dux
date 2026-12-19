package master

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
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

// ObservationFreshnessWindow is the age after which an observation is shown as
// stale. Assets are never deleted or remapped because of staleness.
const ObservationFreshnessWindow = 5 * time.Minute

// ClusterService exposes scoped cluster topology, differences and freshness.
type ClusterService struct {
	DB     DBProvider
	Auth   *AuthService
	Clock  func() time.Time
	Logger *slog.Logger
}

// NewClusterService builds a ClusterService.
func NewClusterService(db DBProvider, auth *AuthService, clock func() time.Time, logger *slog.Logger) *ClusterService {
	if clock == nil {
		clock = time.Now
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &ClusterService{DB: db, Auth: auth, Clock: clock, Logger: logger}
}

func (s *ClusterService) now() time.Time {
	return s.Clock().UTC().Truncate(time.Microsecond)
}

// RegisterRoutes wires GET /clusters and GET /clusters/{id}.
func (s *ClusterService) RegisterRoutes(r *gin.Engine) {
	r.GET("/api/v1/clusters", s.Auth.Require(access.ActionClusterRead), s.ListClusters)
	r.GET("/api/v1/clusters/:id", s.Auth.Require(access.ActionClusterRead), s.GetCluster)
}

func (s *ClusterService) ctxTimeout(c *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(c.Request.Context(), 10*time.Second)
}

func clusterTarget(c *store.Cluster) access.Target {
	return access.Target{Kind: access.TargetCluster, ID: c.ID, IDC: c.IDCID, ProjectID: c.ProjectID}
}

func (s *ClusterService) canSeeCluster(subject access.Subject, c *store.Cluster) bool {
	return s.Auth.Policy.Authorize(subject, access.ActionClusterRead, []access.Target{clusterTarget(c)}) == nil
}

// DTOs ----------------------------------------------------------------------

type FreshnessDTO struct {
	State          string  `json:"state"`
	LastObservedAt *string `json:"last_observed_at"`
}

type InstanceDetailDTO struct {
	ID                       string       `json:"id"`
	HostID                   string       `json:"host_id"`
	HostName                 string       `json:"host_name,omitempty"`
	IDCID                    string       `json:"idc_id"`
	ClusterID                string       `json:"cluster_id"`
	ShardID                  string       `json:"shard_id"`
	Port                     int          `json:"port"`
	Engine                   string       `json:"engine"`
	Version                  string       `json:"version"`
	Role                     string       `json:"role"`
	ObservedRole             string       `json:"observed_role"`
	NodeID                   string       `json:"node_id"`
	ProcessStartTime         string       `json:"process_start_time"`
	ObservedProcessStartTime string       `json:"observed_process_start_time"`
	DataDir                  string       `json:"data_dir"`
	ManagementState          string       `json:"management_state"`
	BindingVersion           int64        `json:"binding_version"`
	IsolationReason          string       `json:"isolation_reason,omitempty"`
	ObservedAt               *string      `json:"observed_at"`
	Freshness                FreshnessDTO `json:"freshness"`
}

type ShardDTO struct {
	ID       string              `json:"id"`
	Index    int                 `json:"index"`
	Slots    []asset.SlotRange   `json:"slots"`
	Master   *InstanceDetailDTO  `json:"master"`
	Replicas []InstanceDetailDTO `json:"replicas"`
}

type ProxyInstanceDTO struct {
	ID              string `json:"id"`
	HostID          string `json:"host_id"`
	HostName        string `json:"host_name,omitempty"`
	Port            int    `json:"port"`
	Engine          string `json:"engine"`
	Version         string `json:"version"`
	ManagementState string `json:"management_state"`
	BindingVersion  int64  `json:"binding_version"`
}

type ProxyGroupDTO struct {
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	Status         string             `json:"status"`
	BindingVersion int64              `json:"binding_version"`
	Instances      []ProxyInstanceDTO `json:"instances"`
}

type DifferenceDTO struct {
	InstanceID string  `json:"instance_id"`
	HostID     string  `json:"host_id"`
	Field      string  `json:"field"`
	Confirmed  string  `json:"confirmed"`
	Observed   string  `json:"observed"`
	ObservedAt *string `json:"observed_at"`
}

type ClusterSummaryDTO struct {
	ID             string       `json:"id"`
	ProjectID      string       `json:"project_id"`
	IDCID          string       `json:"idc_id"`
	Name           string       `json:"name"`
	Engine         string       `json:"engine"`
	Topology       string       `json:"topology"`
	Status         string       `json:"status"`
	BindingVersion int64        `json:"binding_version"`
	ShardCount     int          `json:"shard_count"`
	InstanceCount  int          `json:"instance_count"`
	Freshness      FreshnessDTO `json:"freshness"`
	CreatedAt      string       `json:"created_at"`
	UpdatedAt      string       `json:"updated_at"`
	DetachedAt     *string      `json:"detached_at"`
}

type ClusterDetailDTO struct {
	ID             string              `json:"id"`
	ProjectID      string              `json:"project_id"`
	IDCID          string              `json:"idc_id"`
	Name           string              `json:"name"`
	Engine         string              `json:"engine"`
	Topology       string              `json:"topology"`
	Status         string              `json:"status"`
	BindingVersion int64               `json:"binding_version"`
	CreatedAt      string              `json:"created_at"`
	UpdatedAt      string              `json:"updated_at"`
	DetachedAt     *string             `json:"detached_at"`
	DetachReason   string              `json:"detach_reason,omitempty"`
	Shards         []ShardDTO          `json:"shards"`
	Instances      []InstanceDetailDTO `json:"instances"`
	Proxies        []ProxyGroupDTO     `json:"proxies"`
	Differences    []DifferenceDTO     `json:"differences"`
	Freshness      FreshnessDTO        `json:"freshness"`
}

func freshnessOf(observedAt *time.Time, now time.Time) FreshnessDTO {
	if observedAt == nil {
		return FreshnessDTO{State: "unknown", LastObservedAt: nil}
	}
	ts := observedAt.UTC().Format(time.RFC3339)
	state := "fresh"
	if now.Sub(observedAt.UTC()) > ObservationFreshnessWindow {
		state = "stale"
	}
	return FreshnessDTO{State: state, LastObservedAt: &ts}
}

func combineFreshness(list []FreshnessDTO) FreshnessDTO {
	if len(list) == 0 {
		return FreshnessDTO{State: "unknown"}
	}
	var latest *time.Time
	worst := "fresh"
	for _, f := range list {
		if f.LastObservedAt == nil {
			worst = "unknown"
			continue
		}
		t, err := time.Parse(time.RFC3339, *f.LastObservedAt)
		if err != nil {
			continue
		}
		if latest == nil || t.After(*latest) {
			cp := t
			latest = &cp
		}
		if f.State == "stale" && worst == "fresh" {
			worst = "stale"
		}
		if f.State == "unknown" {
			worst = "unknown"
		}
	}
	out := FreshnessDTO{State: worst}
	if latest != nil {
		ts := latest.UTC().Format(time.RFC3339)
		out.LastObservedAt = &ts
	}
	return out
}

// ListClusters handles GET /api/v1/clusters.
func (s *ClusterService) ListClusters(c *gin.Context) {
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
	projectFilter := strings.TrimSpace(c.Query("project_id"))
	idcFilter := strings.TrimSpace(c.Query("idc_id"))
	limit := 50
	if raw := strings.TrimSpace(c.Query("limit")); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			RespondError(c, http.StatusUnprocessableEntity, "INVALID_ARGUMENT", "limit must be between 1 and 200", map[string]string{"limit": "range 1-200"}, false)
			return
		}
		limit = n
	}
	fp := listCursorFingerprint(subject.ID, "clusters", projectFilter, idcFilter)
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
	ctx, cancel := s.ctxTimeout(c)
	defer cancel()
	driver := s.DB.Driver()
	now := s.now()
	var visible []store.Cluster
	bt, bid := beforeTime, beforeID
	batch := limit + 1
	for len(visible) <= limit {
		page, err := store.ListClusters(ctx, db, driver, store.ClusterFilter{
			ProjectID: projectFilter, IDCID: idcFilter, Limit: batch, BeforeCreated: bt, BeforeID: bid,
		})
		if err != nil {
			dbUnavailable(c)
			return
		}
		if len(page) == 0 {
			break
		}
		for i := range page {
			if !s.canSeeCluster(subject, &page[i]) {
				continue
			}
			visible = append(visible, page[i])
			if len(visible) > limit {
				break
			}
		}
		if len(page) < batch || len(visible) > limit {
			break
		}
		last := page[len(page)-1]
		t := last.CreatedAt
		bt = &t
		bid = last.ID
	}
	var nextCursor any
	if len(visible) > limit {
		visible = visible[:limit]
		last := visible[len(visible)-1]
		nextCursor = encodeListCursor(last.CreatedAt, last.ID, fp)
	}
	items := make([]ClusterSummaryDTO, 0, len(visible))
	for i := range visible {
		cl := &visible[i]
		shards, _ := store.ListShardsByCluster(ctx, db, driver, cl.ID)
		instances, _ := store.ListInstancesByCluster(ctx, db, driver, cl.ID)
		fresh := make([]FreshnessDTO, 0, len(instances))
		for _, in := range instances {
			latest, err := store.LatestObservation(ctx, db, driver, in.HostID, in.Port)
			if err != nil {
				fresh = append(fresh, FreshnessDTO{State: "unknown"})
				continue
			}
			t := latest.ObservedAt
			fresh = append(fresh, freshnessOf(&t, now))
		}
		items = append(items, ClusterSummaryDTO{
			ID: cl.ID, ProjectID: cl.ProjectID, IDCID: cl.IDCID, Name: cl.Name, Engine: cl.Engine,
			Topology: cl.Topology, Status: cl.Status, BindingVersion: cl.BindingVersion,
			ShardCount: len(shards), InstanceCount: len(instances), Freshness: combineFreshness(fresh),
			CreatedAt: cl.CreatedAt.UTC().Format(time.RFC3339Nano), UpdatedAt: cl.UpdatedAt.UTC().Format(time.RFC3339Nano),
			DetachedAt: formatTimePtr(cl.DetachedAt),
		})
	}
	RespondOK(c, http.StatusOK, gin.H{"items": items, "next_cursor": nextCursor})
}

// GetCluster handles GET /api/v1/clusters/{id}.
func (s *ClusterService) GetCluster(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	if id == "" {
		RespondError(c, http.StatusNotFound, "NOT_FOUND", "cluster not found", nil, false)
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
	cl, err := store.GetCluster(ctx, db, driver, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			RespondError(c, http.StatusNotFound, "NOT_FOUND", "cluster not found", nil, false)
			return
		}
		dbUnavailable(c)
		return
	}
	if err := s.Auth.AuthorizeTargets(c, access.ActionClusterRead, []access.Target{clusterTarget(cl)}); err != nil {
		s.Auth.RespondPolicyError(c, err, true)
		return
	}
	now := s.now()
	shards, err := store.ListShardsByCluster(ctx, db, driver, cl.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	instances, err := store.ListInstancesByCluster(ctx, db, driver, cl.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	slotRows, err := store.ListSlotRangesByCluster(ctx, db, driver, cl.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	slotsByShard := map[string][]asset.SlotRange{}
	for _, sr := range slotRows {
		slotsByShard[sr.ShardID] = append(slotsByShard[sr.ShardID], asset.SlotRange{Start: sr.StartSlot, End: sr.EndSlot})
	}
	hostNames := map[string]string{}
	instDTOs := make(map[string]InstanceDetailDTO, len(instances))
	var differences []DifferenceDTO
	freshList := make([]FreshnessDTO, 0, len(instances))
	for _, in := range instances {
		hn := hostNames[in.HostID]
		if hn == "" {
			if hv, err := store.GetHostByID(ctx, db, driver, in.HostID); err == nil {
				hn = hv.Name
				hostNames[in.HostID] = hn
			}
		}
		dto := InstanceDetailDTO{
			ID: in.ID, HostID: in.HostID, HostName: hn, IDCID: in.IDCID, ClusterID: in.ClusterID,
			ShardID: in.ShardID, Port: in.Port, Engine: in.Engine, Version: in.Version, Role: in.Role,
			ObservedRole: in.ObservedRole, NodeID: in.NodeID, ProcessStartTime: in.ProcessStartTime,
			ObservedProcessStartTime: in.ObservedProcessStartTime, DataDir: in.DataDir,
			ManagementState: in.ManagementState, BindingVersion: in.BindingVersion,
			IsolationReason: in.IsolationReason, ObservedAt: formatTimePtr(in.ObservedAt),
		}
		// Latest observation and differences.
		latest, err := store.LatestObservation(ctx, db, driver, in.HostID, in.Port)
		if err != nil || latest == nil {
			dto.Freshness = FreshnessDTO{State: "unknown"}
		} else {
			t := latest.ObservedAt
			dto.Freshness = freshnessOf(&t, now)
			var obs asset.Observation
			if json.Unmarshal([]byte(latest.PayloadJSON), &obs) == nil && obs.Completeness == asset.CompletenessComplete && obs.ErrorClass == "" {
				obsTime := latest.ObservedAt.UTC().Format(time.RFC3339)
				addDiff := func(field, confirmed, observed string) {
					if confirmed != observed && (confirmed != "" || observed != "") {
						differences = append(differences, DifferenceDTO{
							InstanceID: in.ID, HostID: in.HostID, Field: field,
							Confirmed: confirmed, Observed: observed, ObservedAt: &obsTime,
						})
					}
				}
				addDiff("role", in.Role, normalizeRoleString(obs.Role))
				addDiff("version", in.Version, obs.Version)
				addDiff("data_dir", asset.NormalizeDataDir(in.DataDir), asset.NormalizeDataDir(obs.DataDir))
				addDiff("node_id", in.NodeID, obs.NodeID)
				addDiff("engine", in.Engine, strings.ToLower(strings.TrimSpace(obs.Engine)))
			}
		}
		freshList = append(freshList, dto.Freshness)
		instDTOs[in.ID] = dto
	}
	// Flat instance list sorted by host/port.
	flat := make([]InstanceDetailDTO, 0, len(instances))
	for _, in := range instances {
		flat = append(flat, instDTOs[in.ID])
	}
	sort.Slice(flat, func(i, j int) bool {
		if flat[i].HostID != flat[j].HostID {
			return flat[i].HostID < flat[j].HostID
		}
		if flat[i].Port != flat[j].Port {
			return flat[i].Port < flat[j].Port
		}
		return flat[i].ID < flat[j].ID
	})
	if differences == nil {
		differences = []DifferenceDTO{}
	}
	sort.Slice(differences, func(i, j int) bool {
		if differences[i].InstanceID != differences[j].InstanceID {
			return differences[i].InstanceID < differences[j].InstanceID
		}
		return differences[i].Field < differences[j].Field
	})
	// Shards.
	shardDTOs := make([]ShardDTO, 0, len(shards))
	for _, sh := range shards {
		sd := ShardDTO{ID: sh.ID, Index: sh.ShardIndex, Slots: slotsByShard[sh.ID], Replicas: []InstanceDetailDTO{}}
		if sd.Slots == nil {
			sd.Slots = []asset.SlotRange{}
		}
		var candidates []InstanceDetailDTO
		for _, in := range instances {
			if in.ShardID == sh.ID {
				candidates = append(candidates, instDTOs[in.ID])
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].Role != candidates[j].Role {
				return candidates[i].Role < candidates[j].Role
			}
			if candidates[i].Port != candidates[j].Port {
				return candidates[i].Port < candidates[j].Port
			}
			return candidates[i].ID < candidates[j].ID
		})
		masterIdx := -1
		for i, in := range candidates {
			if in.Role == asset.RoleMaster || in.Role == asset.RoleStandalone {
				masterIdx = i
				break
			}
		}
		if masterIdx == -1 && cl.Topology == asset.TopologyStandalone && len(candidates) > 0 {
			masterIdx = 0
		}
		for i, in := range candidates {
			if i == masterIdx {
				cp := in
				sd.Master = &cp
			} else {
				sd.Replicas = append(sd.Replicas, in)
			}
		}
		shardDTOs = append(shardDTOs, sd)
	}
	// Proxies.
	groups, err := store.ListProxyGroupsByCluster(ctx, db, driver, cl.ID)
	if err != nil {
		dbUnavailable(c)
		return
	}
	proxyDTOs := make([]ProxyGroupDTO, 0, len(groups))
	for _, g := range groups {
		pis, err := store.ListProxyInstancesByGroup(ctx, db, driver, g.ID)
		if err != nil {
			dbUnavailable(c)
			return
		}
		pd := ProxyGroupDTO{ID: g.ID, Name: g.Name, Status: g.Status, BindingVersion: g.BindingVersion, Instances: []ProxyInstanceDTO{}}
		for _, p := range pis {
			if p.ManagementState == store.InstanceStateRetired {
				continue
			}
			pd.Instances = append(pd.Instances, ProxyInstanceDTO{
				ID: p.ID, HostID: p.HostID, HostName: p.HostName, Port: p.Port, Engine: p.Engine,
				Version: p.Version, ManagementState: p.ManagementState, BindingVersion: p.BindingVersion,
			})
		}
		proxyDTOs = append(proxyDTOs, pd)
	}
	detail := ClusterDetailDTO{
		ID: cl.ID, ProjectID: cl.ProjectID, IDCID: cl.IDCID, Name: cl.Name, Engine: cl.Engine,
		Topology: cl.Topology, Status: cl.Status, BindingVersion: cl.BindingVersion,
		CreatedAt: cl.CreatedAt.UTC().Format(time.RFC3339Nano), UpdatedAt: cl.UpdatedAt.UTC().Format(time.RFC3339Nano),
		DetachedAt: formatTimePtr(cl.DetachedAt), DetachReason: cl.DetachReason,
		Shards: shardDTOs, Instances: flat, Proxies: proxyDTOs, Differences: differences,
		Freshness: combineFreshness(freshList),
	}
	RespondOK(c, http.StatusOK, detail)
}

func normalizeRoleString(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "slave":
		return "replica"
	default:
		return strings.ToLower(strings.TrimSpace(role))
	}
}
