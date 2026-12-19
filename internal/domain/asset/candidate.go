// Package asset contains pure domain logic for observed instances, topology
// candidates, review validation and asset identity decisions. It has no HTTP,
// SQL or dialect dependencies.
package asset

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Topologies.
const (
	TopologyStandalone  = "standalone"
	TopologyReplication = "replication"
	TopologyCluster     = "cluster"
	TopologyProxy       = "proxy"
	TopologyUnknown     = "unknown"
)

// Roles.
const (
	RoleMaster     = "master"
	RoleReplica    = "replica"
	RoleProxy      = "proxy"
	RoleStandalone = "standalone"
	RoleUnknown    = "unknown"
)

// Observation completeness values (must match minion JSON wire values).
const (
	CompletenessComplete   = "complete"
	CompletenessIncomplete = "incomplete"
)

// Error classes shared with discovery.
const (
	ErrorUnreachable        = "UNREACHABLE"
	ErrorAuthFailed         = "AUTH_FAILED"
	ErrorACLDenied          = "ACL_DENIED"
	ErrorUnsupportedVersion = "UNSUPPORTED_VERSION"
	ErrorAddressAmbiguous   = "ADDRESS_AMBIGUOUS"
	ErrorNoObservation      = "NO_OBSERVATION"
)

// Conflict codes.
const (
	ConflictMissingMembers          = "MISSING_MEMBERS"
	ConflictSlotGap                 = "SLOT_GAP"
	ConflictSlotOverlap             = "SLOT_OVERLAP"
	ConflictSlotMigrating           = "SLOT_MIGRATING"
	ConflictCrossIDC                = "CROSS_IDC"
	ConflictDuplicateAddress        = "DUPLICATE_ADDRESS"
	ConflictIdentityConflict        = "IDENTITY_CONFLICT"
	ConflictReplicationInconsistent = "REPLICATION_INCONSISTENT"
	ConflictClusterUnhealthy        = "CLUSTER_UNHEALTHY"
	ConflictClusterView             = "CLUSTER_VIEW_INCONSISTENT"
	ConflictEngineMismatch          = "ENGINE_MISMATCH"
	ConflictIncompleteEvidence      = "INCOMPLETE_EVIDENCE"
	ConflictConfigIncomplete        = "CONFIG_INCOMPLETE"
	ConflictReviewChanged           = "REVIEW_CHANGED"
	ConflictProxyUnassociated       = "PROXY_UNASSOCIATED"
	ConflictSameHost                = "SAME_HOST"
	ConflictStandaloneDeclaration   = "STANDALONE_REQUIRES_DECLARATION"
	ConflictRoleChanged             = "ROLE_CHANGED"
)

// SlotRange is an inclusive Redis Cluster slot interval (0-16383).
type SlotRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// ClusterNode is one node entry from CLUSTER NODES.
type ClusterNode struct {
	NodeID    string      `json:"node_id"`
	Addr      string      `json:"addr"`
	Role      string      `json:"role"`
	MasterID  string      `json:"master_id,omitempty"`
	LinkState string      `json:"link_state,omitempty"`
	Slots     []SlotRange `json:"slots,omitempty"`
	Migrating bool        `json:"migrating,omitempty"`
}

// FieldEvidence records a field's evidence source.
type FieldEvidence struct {
	Source string `json:"source"`
	Detail string `json:"detail,omitempty"`
}

// Observation is the master-side view of one minion observation. JSON tags
// match the minion discovery wire payload.
type Observation struct {
	HostID         string                   `json:"-"`
	HostName       string                   `json:"-"`
	IDCID          string                   `json:"-"`
	Endpoint       string                   `json:"endpoint"`
	ProbeAddr      string                   `json:"probe_addr"`
	AdvertiseAddr  string                   `json:"advertise_addr,omitempty"`
	Port           int                      `json:"port"`
	Bind           []string                 `json:"bind,omitempty"`
	Engine         string                   `json:"engine"`
	Version        string                   `json:"version,omitempty"`
	Role           string                   `json:"role,omitempty"`
	DataDir        string                   `json:"data_dir,omitempty"`
	ClusterEnabled bool                     `json:"cluster_enabled"`
	ClusterName    string                   `json:"cluster_name,omitempty"`
	ClusterState   string                   `json:"cluster_state,omitempty"`
	NodeID         string                   `json:"node_id,omitempty"`
	Slots          []SlotRange              `json:"slots,omitempty"`
	MasterAddr     string                   `json:"master_addr,omitempty"`
	ReplicaAddrs   []string                 `json:"replica_addrs,omitempty"`
	ClusterNodes   []ClusterNode            `json:"cluster_nodes,omitempty"`
	ClusterInfo    map[string]string        `json:"cluster_info,omitempty"`
	ProxyBackends  []string                 `json:"proxy_backends,omitempty"`
	Evidence       map[string]FieldEvidence `json:"evidence,omitempty"`
	Completeness   string                   `json:"completeness"`
	Issues         []string                 `json:"issues,omitempty"`
	ErrorClass     string                   `json:"error_class,omitempty"`
	ErrorCode      string                   `json:"error_code,omitempty"`
	ErrorMessage   string                   `json:"error_message,omitempty"`
	ObservedAt     time.Time                `json:"observed_at"`
	Fingerprint    string                   `json:"fingerprint,omitempty"`
	// Optional process/restart evidence populated when available.
	RestartEvidence  bool   `json:"restart_evidence,omitempty"`
	ProcessStartTime string `json:"process_start_time,omitempty"`
	ClusterKey       string `json:"cluster_key,omitempty"`
}

// DiscoveryPayload is the restricted result payload returned by the discover
// action.
type DiscoveryPayload struct {
	Observations []Observation `json:"observations"`
	Errors       []string      `json:"errors,omitempty"`
	Partial      bool          `json:"partial,omitempty"`
}

// Member is one instance candidate member.
type Member struct {
	HostID           string                   `json:"host_id"`
	HostName         string                   `json:"host_name,omitempty"`
	IDCID            string                   `json:"idc_id"`
	Endpoint         string                   `json:"endpoint"`
	ProbeAddr        string                   `json:"probe_addr,omitempty"`
	AdvertiseAddr    string                   `json:"advertise_addr,omitempty"`
	Port             int                      `json:"port"`
	Engine           string                   `json:"engine"`
	Version          string                   `json:"version,omitempty"`
	Role             string                   `json:"role"`
	DataDir          string                   `json:"data_dir,omitempty"`
	NodeID           string                   `json:"node_id,omitempty"`
	ProcessStartTime string                   `json:"process_start_time,omitempty"`
	MasterNodeID     string                   `json:"master_node_id,omitempty"`
	MasterEndpoint   string                   `json:"master_endpoint,omitempty"`
	Slots            []SlotRange              `json:"slots,omitempty"`
	Completeness     string                   `json:"completeness"`
	Observed         bool                     `json:"observed"`
	ErrorClass       string                   `json:"error_class,omitempty"`
	Issues           []string                 `json:"issues,omitempty"`
	Evidence         map[string]FieldEvidence `json:"evidence,omitempty"`
	ObservedAt       *time.Time               `json:"observed_at,omitempty"`
}

// Identity is the stable member identity used in expected_members.
func (m Member) Identity() string {
	return m.HostID + ":" + fmt.Sprintf("%d", m.Port)
}

// Proxy is a proxy member observation.
type Proxy struct {
	HostID       string     `json:"host_id"`
	HostName     string     `json:"host_name,omitempty"`
	IDCID        string     `json:"idc_id"`
	Endpoint     string     `json:"endpoint"`
	Port         int        `json:"port"`
	Engine       string     `json:"engine"`
	Version      string     `json:"version,omitempty"`
	Role         string     `json:"role"`
	Backends     []string   `json:"backends,omitempty"`
	Completeness string     `json:"completeness"`
	ErrorClass   string     `json:"error_class,omitempty"`
	Issues       []string   `json:"issues,omitempty"`
	ObservedAt   *time.Time `json:"observed_at,omitempty"`
}

// Identity is the proxy member identity.
func (p Proxy) Identity() string {
	return p.HostID + ":" + fmt.Sprintf("%d", p.Port)
}

// Conflict explains why a candidate cannot be confirmed or warns about it.
type Conflict struct {
	Code      string   `json:"code"`
	Message   string   `json:"message"`
	Blocking  bool     `json:"blocking"`
	Endpoints []string `json:"endpoints,omitempty"`
	HostIDs   []string `json:"host_ids,omitempty"`
	Detail    string   `json:"detail,omitempty"`
}

// Candidate is a reviewable topology snapshot.
type Candidate struct {
	RunID          string      `json:"run_id,omitempty"`
	ProjectID      string      `json:"project_id"`
	Key            string      `json:"key,omitempty"`
	NameSuggest    string      `json:"name_suggest,omitempty"`
	Engine         string      `json:"engine"`
	Topology       string      `json:"topology"`
	PrimaryIDCID   string      `json:"primary_idc_id,omitempty"`
	Members        []Member    `json:"members"`
	Proxies        []Proxy     `json:"proxies"`
	Conflicts      []Conflict  `json:"conflicts"`
	MissingMembers []string    `json:"missing_members"`
	SlotRanges     []SlotRange `json:"slot_ranges,omitempty"`
	SnapshotDigest string      `json:"snapshot_digest,omitempty"`
}

// HostInfo locates a host in the metadata database.
type HostInfo struct {
	HostID   string
	HostName string
	IDCID    string
}

// BuildInput provides a run's observations and host metadata.
type BuildInput struct {
	RunID        string
	ProjectID    string
	Hosts        map[string]HostInfo
	Observations []Observation
}

// BlockingConflicts returns only blocking conflicts.
func (c Candidate) BlockingConflicts() []Conflict {
	var out []Conflict
	for _, cf := range c.Conflicts {
		if cf.Blocking {
			out = append(out, cf)
		}
	}
	return out
}

// Digest computes the canonical snapshot digest of a candidate.
func (c Candidate) Digest() string {
	copyC := c
	copyC.RunID = ""
	copyC.Key = ""
	copyC.NameSuggest = ""
	copyC.SnapshotDigest = ""
	raw, _ := json.Marshal(copyC)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func normalizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "master":
		return RoleMaster
	case "replica", "slave":
		return RoleReplica
	case "proxy":
		return RoleProxy
	case "standalone":
		return RoleStandalone
	default:
		return RoleUnknown
	}
}

func normalizeEngine(engine string) string {
	return strings.ToLower(strings.TrimSpace(engine))
}

func memberFromObservation(o Observation, host HostInfo) Member {
	role := normalizeRole(o.Role)
	engine := normalizeEngine(o.Engine)
	if engine == "" {
		engine = "unknown"
	}
	port := o.Port
	endpoint := o.Endpoint
	if endpoint == "" && port > 0 {
		endpoint = fmt.Sprintf("%s:%d", firstNonEmpty(o.ProbeAddr, o.AdvertiseAddr, "0.0.0.0"), port)
	}
	var observedAt *time.Time
	if !o.ObservedAt.IsZero() {
		t := o.ObservedAt.UTC()
		observedAt = &t
	}
	return Member{
		HostID:           firstNonEmpty(o.HostID, host.HostID),
		HostName:         firstNonEmpty(o.HostName, host.HostName),
		IDCID:            firstNonEmpty(o.IDCID, host.IDCID),
		Endpoint:         endpoint,
		ProbeAddr:        o.ProbeAddr,
		AdvertiseAddr:    o.AdvertiseAddr,
		Port:             port,
		Engine:           engine,
		Version:          o.Version,
		Role:             role,
		DataDir:          o.DataDir,
		NodeID:           o.NodeID,
		ProcessStartTime: o.ProcessStartTime,
		Slots:            append([]SlotRange(nil), o.Slots...),
		Completeness:     o.Completeness,
		Observed:         true,
		ErrorClass:       o.ErrorClass,
		Issues:           append([]string(nil), o.Issues...),
		Evidence:         o.Evidence,
		ObservedAt:       observedAt,
	}
}

func proxyFromObservation(o Observation, host HostInfo) Proxy {
	var observedAt *time.Time
	if !o.ObservedAt.IsZero() {
		t := o.ObservedAt.UTC()
		observedAt = &t
	}
	return Proxy{
		HostID:       firstNonEmpty(o.HostID, host.HostID),
		HostName:     firstNonEmpty(o.HostName, host.HostName),
		IDCID:        firstNonEmpty(o.IDCID, host.IDCID),
		Endpoint:     o.Endpoint,
		Port:         o.Port,
		Engine:       firstNonEmpty(normalizeEngine(o.Engine), "valkey-proxy"),
		Version:      o.Version,
		Role:         RoleProxy,
		Backends:     uniqueStrings(o.ProxyBackends),
		Completeness: o.Completeness,
		ErrorClass:   o.ErrorClass,
		Issues:       append([]string(nil), o.Issues...),
		ObservedAt:   observedAt,
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func uniqueStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func hostInfoFor(in BuildInput, hostID string) HostInfo {
	if h, ok := in.Hosts[hostID]; ok {
		return h
	}
	return HostInfo{HostID: hostID}
}

func sortMembers(members []Member) {
	sort.Slice(members, func(i, j int) bool {
		if members[i].Endpoint != members[j].Endpoint {
			return members[i].Endpoint < members[j].Endpoint
		}
		if members[i].HostID != members[j].HostID {
			return members[i].HostID < members[j].HostID
		}
		return members[i].Port < members[j].Port
	})
}

func sortConflicts(conflicts []Conflict) {
	sort.SliceStable(conflicts, func(i, j int) bool {
		if conflicts[i].Blocking != conflicts[j].Blocking {
			return conflicts[i].Blocking
		}
		if conflicts[i].Code != conflicts[j].Code {
			return conflicts[i].Code < conflicts[j].Code
		}
		return conflicts[i].Detail < conflicts[j].Detail
	})
}

func addConflict(c *Candidate, cf Conflict) {
	if cf.Code == "" || cf.Message == "" {
		return
	}
	cf.Endpoints = uniqueStrings(cf.Endpoints)
	cf.HostIDs = uniqueStrings(cf.HostIDs)
	for _, existing := range c.Conflicts {
		if existing.Code == cf.Code && existing.Detail == cf.Detail && strings.Join(existing.Endpoints, ",") == strings.Join(cf.Endpoints, ",") {
			return
		}
	}
	c.Conflicts = append(c.Conflicts, cf)
}

func candidateKey(topology string, members []Member) string {
	ids := make([]string, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.Identity())
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(topology + "|" + strings.Join(ids, ",")))
	return hex.EncodeToString(sum[:])
}

func isProxyObservation(o Observation) bool {
	return normalizeEngine(o.Engine) == "valkey-proxy" || normalizeRole(o.Role) == RoleProxy
}

func isClusterObservation(o Observation) bool {
	return o.ClusterEnabled || len(o.ClusterNodes) > 0 || strings.EqualFold(o.ClusterState, "ok")
}

// BuildCandidates converts one discovery run's observations into reviewable
// topology candidates. It never merges instances solely by port or version;
// grouping uses replication links, cluster node identities/address maps and
// explicit member evidence.
func BuildCandidates(in BuildInput) []Candidate {
	var instances []Observation
	var proxies []Observation
	for _, o := range in.Observations {
		if o.HostID == "" && o.Endpoint == "" && o.ErrorClass == "" {
			continue
		}
		if isProxyObservation(o) {
			proxies = append(proxies, o)
			continue
		}
		instances = append(instances, o)
	}
	var candidates []Candidate
	clusterObs, otherObs := []Observation{}, []Observation{}
	for _, o := range instances {
		if isClusterObservation(o) {
			clusterObs = append(clusterObs, o)
		} else {
			otherObs = append(otherObs, o)
		}
	}
	candidates = append(candidates, buildClusterCandidates(in, clusterObs)...)
	candidates = append(candidates, buildReplicationAndStandalone(in, otherObs)...)

	// Match proxy observations to unique cluster candidates by backend address
	// mapping. Unmatched/ambiguous proxies stay unassociated and never block
	// the backend cluster.
	var unassociatedProxies []Proxy
	for _, po := range proxies {
		p := proxyFromObservation(po, hostInfoFor(in, po.HostID))
		matches := matchProxyClusters(p, candidates)
		if len(matches) == 1 {
			idx := matches[0]
			candidates[idx].Proxies = append(candidates[idx].Proxies, p)
			continue
		}
		unassociatedProxies = append(unassociatedProxies, p)
	}
	if len(unassociatedProxies) > 0 {
		sort.Slice(unassociatedProxies, func(i, j int) bool { return unassociatedProxies[i].Identity() < unassociatedProxies[j].Identity() })
		members := make([]Member, 0, len(unassociatedProxies))
		for _, p := range unassociatedProxies {
			members = append(members, Member{
				HostID: p.HostID, HostName: p.HostName, IDCID: p.IDCID, Endpoint: p.Endpoint, Port: p.Port,
				Engine: p.Engine, Version: p.Version, Role: RoleProxy, Completeness: p.Completeness,
				Observed: true, ErrorClass: p.ErrorClass, Issues: p.Issues, ObservedAt: p.ObservedAt,
			})
		}
		c := Candidate{
			RunID: in.RunID, ProjectID: in.ProjectID, Topology: TopologyProxy, Engine: "valkey-proxy",
			Members: members, Proxies: unassociatedProxies,
		}
		addConflict(&c, Conflict{Code: ConflictProxyUnassociated, Message: "proxy backend mapping is ambiguous or unknown", Blocking: true,
			HostIDs: proxyHostIDs(unassociatedProxies), Detail: "proxy cannot be uniquely matched to a discovered native cluster"})
		finalizeCandidate(in, &c)
		candidates = append(candidates, c)
	}

	for i := range candidates {
		finalizeCandidate(in, &candidates[i])
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Topology != candidates[j].Topology {
			return candidates[i].Topology < candidates[j].Topology
		}
		return candidateKey(candidates[i].Topology, candidates[i].Members) < candidateKey(candidates[j].Topology, candidates[j].Members)
	})
	return candidates
}

func proxyHostIDs(ps []Proxy) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.HostID)
	}
	return uniqueStrings(out)
}

func proxyAliases(p Proxy) []string {
	return uniqueStrings([]string{p.Endpoint, fmt.Sprintf("%s:%d", p.HostID, p.Port)})
}

func matchProxyClusters(p Proxy, candidates []Candidate) []int {
	if len(p.Backends) == 0 {
		return nil
	}
	var matches []int
	proxyAddr := p.Endpoint
	for i := range candidates {
		if candidates[i].Topology != TopologyCluster {
			continue
		}
		aliases := map[string]bool{}
		for _, m := range candidates[i].Members {
			aliases[m.Endpoint] = true
			aliases[m.ProbeAddr] = true
			aliases[m.AdvertiseAddr] = true
			aliases[fmt.Sprintf("%s:%d", m.HostID, m.Port)] = true
			if m.AdvertiseAddr != "" {
				aliases[m.AdvertiseAddr] = true
			}
		}
		// Backend seeds may name a cluster node address. The proxy's own
		// listening address is also a seed alias when it matches a member's
		// advertise address (NAT/alias mapping).
		matched := false
		for _, b := range p.Backends {
			if aliases[b] || (proxyAddr != "" && b == proxyAddr) {
				matched = true
				break
			}
		}
		if matched {
			matches = append(matches, i)
		}
	}
	return matches
}

func finalizeCandidate(in BuildInput, c *Candidate) {
	if c.ProjectID == "" {
		c.ProjectID = in.ProjectID
	}
	if c.RunID == "" {
		c.RunID = in.RunID
	}
	// Deduplicate IDC and host lists.
	idcs := map[string]bool{}
	hosts := map[string]bool{}
	for _, m := range c.Members {
		if m.IDCID != "" {
			idcs[m.IDCID] = true
		}
		if m.HostID != "" {
			hosts[m.HostID] = true
		}
	}
	if len(idcs) == 1 {
		for id := range idcs {
			c.PrimaryIDCID = id
		}
	} else {
		c.PrimaryIDCID = ""
	}
	// Name suggestion is purely advisory and derived from redacted fields.
	if c.NameSuggest == "" && len(c.Members) > 0 {
		base := c.Members[0].HostName
		if base == "" {
			base = c.Members[0].HostID
		}
		if base == "" {
			base = "candidate"
		}
		c.Engine = firstNonEmpty(c.Engine, c.Members[0].Engine, "unknown")
		c.NameSuggest = sanitizeName(fmt.Sprintf("%s-%s-%s", c.Engine, c.Topology, base))
	}
	sortMembers(c.Members)
	if c.Proxies == nil {
		c.Proxies = []Proxy{}
	}
	sort.Slice(c.Proxies, func(i, j int) bool { return c.Proxies[i].Identity() < c.Proxies[j].Identity() })
	if c.MissingMembers == nil {
		c.MissingMembers = []string{}
	}
	sort.Strings(c.MissingMembers)
	c.Key = candidateKey(c.Topology, c.Members)
	sortConflicts(c.Conflicts)
	c.SnapshotDigest = c.Digest()
}

func sanitizeName(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
		if b.Len() >= 128 {
			break
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "candidate"
	}
	return out
}

// Replication/standalone ------------------------------------------------------

type replGraph struct {
	obs      []Observation
	aliases  map[string][]int
	dangling map[int][]string
	edges    map[int]map[int]bool
}

func buildReplicationAndStandalone(in BuildInput, obs []Observation) []Candidate {
	if len(obs) == 0 {
		return nil
	}
	g := &replGraph{obs: obs, aliases: map[string][]int{}, dangling: map[int][]string{}, edges: map[int]map[int]bool{}}
	for i, o := range obs {
		for _, a := range obsAliases(o) {
			g.aliases[a] = append(g.aliases[a], i)
		}
	}
	addEdge := func(a, b int) {
		if a == b {
			return
		}
		if g.edges[a] == nil {
			g.edges[a] = map[int]bool{}
		}
		if g.edges[b] == nil {
			g.edges[b] = map[int]bool{}
		}
		g.edges[a][b] = true
		g.edges[b][a] = true
	}
	// Build replication edges in both directions from replica master hints and
	// master replica hints.
	for i, o := range obs {
		if normalizeRole(o.Role) == RoleReplica && o.MasterAddr != "" {
			idxs := g.resolve(o.MasterAddr)
			if len(idxs) == 0 {
				g.dangling[i] = appendUniqueStr(g.dangling[i], o.MasterAddr)
			}
			for _, j := range idxs {
				addEdge(i, j)
			}
		}
		if normalizeRole(o.Role) == RoleMaster {
			for _, addr := range o.ReplicaAddrs {
				idxs := g.resolve(addr)
				if len(idxs) == 0 {
					g.dangling[i] = appendUniqueStr(g.dangling[i], addr)
				}
				for _, j := range idxs {
					addEdge(i, j)
				}
			}
		}
	}
	seen := make([]bool, len(obs))
	var candidates []Candidate
	for i := range obs {
		if seen[i] {
			continue
		}
		comp := []int{i}
		seen[i] = true
		for k := 0; k < len(comp); k++ {
			for j := range g.edges[comp[k]] {
				if !seen[j] {
					seen[j] = true
					comp = append(comp, j)
				}
			}
		}
		hasLink := len(comp) > 1
		if !hasLink {
			o := obs[i]
			if len(g.dangling[i]) > 0 || normalizeRole(o.Role) == RoleReplica || normalizeRole(o.Role) == RoleMaster {
				// Replica with missing master, or master with dangling replica
				// addresses counts as replication evidence.
				if len(g.dangling[i]) > 0 || normalizeRole(o.Role) == RoleReplica || len(o.ReplicaAddrs) > 0 {
					hasLink = true
				}
			}
		}
		if hasLink {
			candidates = append(candidates, buildReplicationCandidate(in, g, comp))
		} else {
			candidates = append(candidates, buildStandaloneCandidate(in, obs[i]))
		}
	}
	return candidates
}

func obsAliases(o Observation) []string {
	return uniqueStrings([]string{o.ProbeAddr, o.Endpoint, o.AdvertiseAddr})
}

func (g *replGraph) resolve(addr string) []int {
	return g.aliases[addr]
}

func buildStandaloneCandidate(in BuildInput, o Observation) Candidate {
	m := memberFromObservation(o, hostInfoFor(in, o.HostID))
	c := Candidate{
		RunID: in.RunID, ProjectID: in.ProjectID, Topology: TopologyStandalone,
		Engine: firstNonEmpty(m.Engine, "unknown"), Members: []Member{m},
	}
	if m.Role == RoleMaster {
		addConflict(&c, Conflict{Code: ConflictStandaloneDeclaration,
			Message:  "non-cluster master without online replicas requires explicit standalone confirmation",
			Blocking: false, HostIDs: []string{m.HostID}, Detail: "expected_members must explicitly declare the standalone member"})
	}
	if m.Role == RoleUnknown {
		addConflict(&c, Conflict{Code: ConflictIncompleteEvidence, Message: "instance role is unknown; live probe evidence is required",
			Blocking: true, HostIDs: []string{m.HostID}, Detail: "role=unknown"})
	}
	addEvidenceConflicts(&c, o, m)
	return c
}

func addEvidenceConflicts(c *Candidate, o Observation, m Member) {
	hostIDs := []string{m.HostID}
	if o.ErrorClass != "" {
		addConflict(c, Conflict{Code: ConflictIncompleteEvidence, Message: "instance evidence is incomplete: " + o.ErrorClass,
			Blocking: true, HostIDs: hostIDs, Detail: "error_class=" + o.ErrorClass})
	}
	if len(o.Issues) > 0 {
		addConflict(c, Conflict{Code: ConflictConfigIncomplete, Message: "configuration evidence is incomplete: " + strings.Join(o.Issues, ","),
			Blocking: true, HostIDs: hostIDs, Detail: "issues=" + strings.Join(o.Issues, ",")})
	}
	if m.Completeness != CompletenessComplete {
		addConflict(c, Conflict{Code: ConflictIncompleteEvidence, Message: "instance observation is not complete",
			Blocking: true, HostIDs: hostIDs, Detail: "completeness=" + m.Completeness})
	}
	if normalizeEngine(o.Engine) == "" || normalizeEngine(o.Engine) == "unknown" {
		addConflict(c, Conflict{Code: ConflictIncompleteEvidence, Message: "engine could not be identified",
			Blocking: true, HostIDs: hostIDs, Detail: "engine=unknown"})
	}
}

func buildReplicationCandidate(in BuildInput, g *replGraph, comp []int) Candidate {
	members := make([]Member, 0, len(comp))
	c := Candidate{RunID: in.RunID, ProjectID: in.ProjectID, Topology: TopologyReplication}
	var masterIdx = -1
	var hostSeen = map[string]bool{}
	var idcSet = map[string]bool{}
	masterCount, replicaCount := 0, 0
	for _, idx := range comp {
		o := g.obs[idx]
		m := memberFromObservation(o, hostInfoFor(in, o.HostID))
		if m.HostName == "" {
			m.HostName = in.Hosts[o.HostID].HostName
		}
		switch m.Role {
		case RoleMaster:
			masterCount++
			if masterIdx == -1 {
				masterIdx = idx
			}
		case RoleReplica:
			replicaCount++
		}
		members = append(members, m)
		if m.IDCID != "" {
			idcSet[m.IDCID] = true
		}
		if hostSeen[m.HostID] {
			addConflict(&c, Conflict{Code: ConflictSameHost, Message: "master and replica share one physical host",
				Blocking: false, HostIDs: []string{m.HostID}, Detail: "same host replication members"})
		}
		hostSeen[m.HostID] = true
		addEvidenceConflicts(&c, o, m)
		for _, addr := range g.dangling[idx] {
			c.MissingMembers = appendUniqueStr(c.MissingMembers, addr)
			addConflict(&c, Conflict{Code: ConflictMissingMembers, Message: "referenced replication member was not observed",
				Blocking: true, Endpoints: []string{addr}, HostIDs: []string{m.HostID}, Detail: "missing member " + addr})
		}
	}
	if len(idcSet) > 1 {
		var idcs []string
		for id := range idcSet {
			idcs = append(idcs, id)
		}
		sort.Strings(idcs)
		addConflict(&c, Conflict{Code: ConflictCrossIDC, Message: "replication members span multiple IDCs",
			Blocking: true, HostIDs: memberHostIDs(members), Detail: "idcs=" + strings.Join(idcs, ",")})
	}
	if masterCount != 1 || replicaCount == 0 {
		addConflict(&c, Conflict{Code: ConflictReplicationInconsistent, Message: "replication topology requires exactly one master with at least one replica",
			Blocking: true, HostIDs: memberHostIDs(members), Detail: fmt.Sprintf("masters=%d replicas=%d", masterCount, replicaCount)})
	}
	if masterIdx >= 0 {
		masterObs := g.obs[masterIdx]
		masterMember := memberFromObservation(masterObs, hostInfoFor(in, masterObs.HostID))
		masterAliases := map[string]bool{}
		for _, a := range obsAliases(masterObs) {
			masterAliases[a] = true
		}
		masterReplicaAddrs := map[string]bool{}
		for _, a := range masterObs.ReplicaAddrs {
			masterReplicaAddrs[a] = true
		}
		// Every replica must point at the master and be acknowledged by the
		// master's replica view. Every master replica address must map back.
		for i, idx := range comp {
			o := g.obs[idx]
			if idx == masterIdx {
				continue
			}
			if normalizeRole(o.Role) != RoleReplica {
				addConflict(&c, Conflict{Code: ConflictReplicationInconsistent, Message: "replica role evidence is inconsistent",
					Blocking: true, HostIDs: []string{members[i].HostID}, Detail: "member is not a replica"})
				continue
			}
			members[i].MasterNodeID = masterMember.NodeID
			members[i].MasterEndpoint = masterMember.AdvertiseAddr
			if members[i].MasterEndpoint == "" {
				members[i].MasterEndpoint = masterMember.ProbeAddr
			}
			if members[i].MasterEndpoint == "" {
				members[i].MasterEndpoint = masterMember.Endpoint
			}
			if !aliasInSet(o.MasterAddr, masterAliases) && o.MasterAddr != "" {
				addConflict(&c, Conflict{Code: ConflictReplicationInconsistent, Message: "replica does not point at the candidate master",
					Blocking: true, HostIDs: []string{members[i].HostID}, Detail: "replica master_addr=" + o.MasterAddr})
			}
			replicaAliases := obsAliases(o)
			ack := false
			for _, ra := range masterObs.ReplicaAddrs {
				if aliasInSet(ra, replicaAliasSet(replicaAliases)) {
					ack = true
					break
				}
			}
			if o.MasterAddr != "" && !ack {
				addConflict(&c, Conflict{Code: ConflictReplicationInconsistent, Message: "master view does not acknowledge the replica",
					Blocking: true, HostIDs: []string{members[i].HostID, masterMember.HostID}, Detail: "missing bidirectional replication evidence"})
			}
			for _, ra := range masterObs.ReplicaAddrs {
				if aliasInSet(ra, replicaAliasSet(replicaAliases)) {
					delete(masterReplicaAddrs, ra)
				}
			}
		}
		// Any master replica address not matched to an observed replica is
		// already reported as missing via g.dangling; make sure offline
		// replicas are never silently dropped.
		for ra := range masterReplicaAddrs {
			if len(g.resolve(ra)) == 0 {
				c.MissingMembers = appendUniqueStr(c.MissingMembers, ra)
				addConflict(&c, Conflict{Code: ConflictMissingMembers, Message: "master lists an unobserved replica",
					Blocking: true, Endpoints: []string{ra}, HostIDs: []string{masterMember.HostID}, Detail: "offline/unobserved member " + ra})
			}
		}
		// Ensure role evidence is reflected in member order by endpoint later.
		_ = masterAliases
	}
	// Engine consistency.
	engines := map[string]bool{}
	for _, m := range members {
		if m.Engine != "" && m.Engine != "unknown" {
			engines[m.Engine] = true
		}
	}
	if len(engines) > 1 {
		addConflict(&c, Conflict{Code: ConflictEngineMismatch, Message: "replication members run different engines",
			Blocking: true, HostIDs: memberHostIDs(members)})
	}
	if len(engines) == 1 {
		for e := range engines {
			c.Engine = e
		}
	} else {
		c.Engine = "unknown"
	}
	c.Members = members
	return c
}

func replicaAliasSet(aliases []string) map[string]bool {
	out := map[string]bool{}
	for _, a := range aliases {
		out[a] = true
	}
	return out
}

func aliasInSet(addr string, set map[string]bool) bool {
	if addr == "" {
		return false
	}
	if set[addr] {
		return true
	}
	return set[normalizeAddr(addr)]
}

func normalizeAddr(addr string) string {
	return strings.TrimSpace(addr)
}

func memberHostIDs(members []Member) []string {
	var out []string
	for _, m := range members {
		out = append(out, m.HostID)
	}
	return uniqueStrings(out)
}

func appendUniqueStr(list []string, item string) []string {
	for _, v := range list {
		if v == item {
			return list
		}
	}
	if item == "" {
		return list
	}
	return append(list, item)
}

// Cluster topology ------------------------------------------------------------

func buildClusterCandidates(in BuildInput, obs []Observation) []Candidate {
	if len(obs) == 0 {
		return nil
	}
	n := len(obs)
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
	}
	// Index node IDs and addresses reported by each observation's self view.
	nodeOwners := map[string][]int{}
	addrOwners := map[string][]int{}
	for i, o := range obs {
		if o.NodeID != "" {
			nodeOwners[o.NodeID] = append(nodeOwners[o.NodeID], i)
		}
		for _, a := range obsAliases(o) {
			addrOwners[a] = append(addrOwners[a], i)
		}
	}
	for i, o := range obs {
		for _, cn := range o.ClusterNodes {
			if cn.NodeID != "" {
				for _, j := range nodeOwners[cn.NodeID] {
					if j != i {
						union(i, j)
					}
				}
			}
			for _, a := range []string{cn.Addr, stripBusPort(cn.Addr)} {
				for _, j := range addrOwners[a] {
					if j != i {
						union(i, j)
					}
				}
			}
		}
		// Shared direct address also unions.
		for _, a := range obsAliases(o) {
			for _, j := range addrOwners[a] {
				if j != i {
					union(i, j)
				}
			}
		}
	}
	groups := map[int][]int{}
	for i := range obs {
		r := find(i)
		groups[r] = append(groups[r], i)
	}
	keys := make([]int, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	var out []Candidate
	for _, k := range keys {
		out = append(out, buildClusterCandidate(in, obs, groups[k]))
	}
	return out
}

func stripBusPort(addr string) string {
	if i := strings.Index(addr, "@"); i >= 0 {
		return addr[:i]
	}
	return addr
}

func nodeKeyForCluster(n ClusterNode) string {
	if n.NodeID != "" {
		return n.NodeID
	}
	return n.Addr
}

func buildClusterCandidate(in BuildInput, obs []Observation, idxs []int) Candidate {
	c := Candidate{RunID: in.RunID, ProjectID: in.ProjectID, Topology: TopologyCluster}
	// Canonical node table from all views.
	type nodeAgg struct {
		addr       string
		addrSet    map[string]bool
		roleSet    map[string]bool
		masterSet  map[string]bool
		linkSet    map[string]bool
		slots      map[string][]SlotRange
		migrating  bool
		views      map[int]bool
		observedAt bool
	}
	canon := map[string]*nodeAgg{}
	viewByObs := map[string]map[string]ClusterNode{}
	for _, idx := range idxs {
		o := obs[idx]
		view := map[string]ClusterNode{}
		nodes := append([]ClusterNode(nil), o.ClusterNodes...)
		if len(nodes) == 0 && o.NodeID != "" {
			// Self-reported evidence when CLUSTER NODES is unavailable is
			// incomplete and handled below, but keep the node for consistency.
			nodes = []ClusterNode{{NodeID: o.NodeID, Addr: firstNonEmpty(o.AdvertiseAddr, o.ProbeAddr, o.Endpoint), Role: normalizeRole(o.Role), Slots: o.Slots}}
		}
		for _, n := range nodes {
			key := nodeKeyForCluster(n)
			if key == "" {
				continue
			}
			n = normalizeClusterNode(n)
			if existing, ok := view[key]; ok && !sameNodeView(existing, n) {
				addConflict(&c, Conflict{Code: ConflictClusterView, Message: "CLUSTER NODES view is internally inconsistent",
					Blocking: true, HostIDs: []string{o.HostID}, Detail: "node " + key + " appears with conflicting attributes"})
			}
			view[key] = n
			agg := canon[key]
			if agg == nil {
				agg = &nodeAgg{addrSet: map[string]bool{}, roleSet: map[string]bool{}, masterSet: map[string]bool{}, linkSet: map[string]bool{}, slots: map[string][]SlotRange{}, views: map[int]bool{}}
				canon[key] = agg
			}
			if n.NodeID != "" {
				agg.addr = firstNonEmpty(agg.addr, n.Addr)
				agg.addrSet[n.Addr] = true
			}
			agg.roleSet[n.Role] = true
			if n.MasterID != "" {
				agg.masterSet[n.MasterID] = true
			}
			agg.linkSet[n.LinkState] = true
			agg.migrating = agg.migrating || n.Migrating
			slotsKey := slotsString(n.Slots)
			agg.slots[slotsKey] = append([]SlotRange(nil), n.Slots...)
			agg.views[idx] = true
			agg.observedAt = true
		}
		viewByObs[o.NodeID] = view
	}
	if len(canon) == 0 {
		addConflict(&c, Conflict{Code: ConflictIncompleteEvidence, Message: "cluster evidence is missing node identities", Blocking: true,
			HostIDs: obsHostIDs(obs)})
	}
	// Cross-view consistency.
	for key, agg := range canon {
		if len(agg.addrSet) > 1 && !onlyEmptyAddr(agg.addrSet) {
			addConflict(&c, Conflict{Code: ConflictClusterView, Message: "cluster nodes disagree on node address",
				Blocking: true, Detail: "node " + key + " addresses=" + strings.Join(sortedKeys(agg.addrSet), ",")})
		}
		if len(agg.roleSet) > 1 {
			addConflict(&c, Conflict{Code: ConflictClusterView, Message: "cluster nodes disagree on node role",
				Blocking: true, Detail: "node " + key + " roles=" + strings.Join(sortedKeys(agg.roleSet), ",")})
		}
		if len(agg.masterSet) > 1 {
			addConflict(&c, Conflict{Code: ConflictClusterView, Message: "cluster nodes disagree on replica master",
				Blocking: true, Detail: "node " + key + " masters=" + strings.Join(sortedKeys(agg.masterSet), ",")})
		}
		if len(agg.slots) > 1 {
			addConflict(&c, Conflict{Code: ConflictClusterView, Message: "cluster nodes disagree on slot assignment",
				Blocking: true, Detail: "node " + key})
		}
		if agg.migrating {
			addConflict(&c, Conflict{Code: ConflictSlotMigrating, Message: "cluster has migrating or importing slots",
				Blocking: true, Detail: "node " + key})
		}
	}
	// Map observed members.
	type observedMember struct {
		obsIdx int
		member Member
	}
	seenNodeIDs := map[string]int{}
	var members []Member
	idcSet := map[string]bool{}
	engineSet := map[string]bool{}
	hostSet := map[string]bool{}
	for _, idx := range idxs {
		o := obs[idx]
		m := memberFromObservation(o, hostInfoFor(in, o.HostID))
		if o.NodeID != "" {
			if prev, dup := seenNodeIDs[o.NodeID]; dup && prev != idx {
				addConflict(&c, Conflict{Code: ConflictIdentityConflict, Message: "same cluster node identity observed at multiple hosts/endpoints",
					Blocking: true, HostIDs: []string{obs[prev].HostID, o.HostID}, Detail: "node_id=" + o.NodeID})
			}
			seenNodeIDs[o.NodeID] = idx
		}
		if len(o.ClusterNodes) == 0 || o.NodeID == "" {
			addConflict(&c, Conflict{Code: ConflictIncompleteEvidence, Message: "cluster member requires direct CLUSTER NODES evidence",
				Blocking: true, HostIDs: []string{m.HostID}, Detail: "missing node_id or CLUSTER NODES"})
		}
		if o.ClusterState != "" && o.ClusterState != "ok" {
			addConflict(&c, Conflict{Code: ConflictClusterUnhealthy, Message: "cluster state is not ok",
				Blocking: true, HostIDs: []string{m.HostID}, Detail: "cluster_state=" + o.ClusterState})
		}
		if o.ClusterInfo != nil {
			if o.ClusterInfo["cluster_state"] != "" && o.ClusterInfo["cluster_state"] != "ok" {
				addConflict(&c, Conflict{Code: ConflictClusterUnhealthy, Message: "cluster state is not ok",
					Blocking: true, HostIDs: []string{m.HostID}, Detail: "cluster_state=" + o.ClusterInfo["cluster_state"]})
			}
			for _, k := range []string{"cluster_slots_pfail", "cluster_slots_fail"} {
				if v := o.ClusterInfo[k]; v != "" && v != "0" {
					addConflict(&c, Conflict{Code: ConflictClusterUnhealthy, Message: "cluster has failing slots",
						Blocking: true, HostIDs: []string{m.HostID}, Detail: k + "=" + v})
				}
			}
		} else if o.ClusterState == "" {
			addConflict(&c, Conflict{Code: ConflictIncompleteEvidence, Message: "cluster health evidence is missing",
				Blocking: true, HostIDs: []string{m.HostID}, Detail: "CLUSTER INFO cluster_state missing"})
		}
		if o.NodeID != "" {
			if agg := canon[o.NodeID]; agg != nil {
				// Member role must match canonical node role.
				if len(agg.roleSet) == 1 {
					for role := range agg.roleSet {
						if role != "" && role != m.Role {
							addConflict(&c, Conflict{Code: ConflictClusterView, Message: "member role does not match CLUSTER NODES view",
								Blocking: true, HostIDs: []string{m.HostID}, Detail: "role=" + m.Role + " view=" + role})
						}
					}
				}
				if len(agg.slots) == 1 {
					for _, sr := range agg.slots {
						m.Slots = append([]SlotRange(nil), sr...)
					}
				}
				for masterID := range agg.masterSet {
					m.MasterNodeID = masterID
				}
				if m.Role == RoleReplica {
					if m.MasterNodeID == "" {
						addConflict(&c, Conflict{Code: ConflictReplicationInconsistent, Message: "cluster replica has no master identity",
							Blocking: true, HostIDs: []string{m.HostID}, Detail: "node_id=" + o.NodeID})
					} else if _, ok := canon[m.MasterNodeID]; !ok {
						addConflict(&c, Conflict{Code: ConflictReplicationInconsistent, Message: "cluster replica references an unknown master",
							Blocking: true, HostIDs: []string{m.HostID}, Detail: "master_id=" + m.MasterNodeID})
					}
				}
			}
		}
		if m.Engine != "" && m.Engine != "unknown" {
			engineSet[m.Engine] = true
		}
		if m.IDCID != "" {
			idcSet[m.IDCID] = true
		}
		if hostSet[m.HostID] {
			addConflict(&c, Conflict{Code: ConflictSameHost, Message: "multiple cluster members share one physical host",
				Blocking: false, HostIDs: []string{m.HostID}, Detail: "same host cluster members"})
		}
		hostSet[m.HostID] = true
		addEvidenceConflicts(&c, o, m)
		members = append(members, m)
	}
	// Missing members: canonical nodes never directly observed; and addresses
	// referenced but absent. Map canonical node IDs to observed hosts.
	observedNodeIDs := map[string]bool{}
	for _, m := range members {
		if m.NodeID != "" {
			observedNodeIDs[m.NodeID] = true
		}
	}
	knownAddrs := map[string]bool{}
	for _, m := range members {
		for _, a := range uniqueStrings([]string{m.Endpoint, m.ProbeAddr, m.AdvertiseAddr}) {
			knownAddrs[a] = true
		}
	}
	for key, agg := range canon {
		if observedNodeIDs[key] {
			continue
		}
		addr := agg.addr
		if addr == "" {
			addr = key
		}
		c.MissingMembers = appendUniqueStr(c.MissingMembers, addr)
		addConflict(&c, Conflict{Code: ConflictMissingMembers, Message: "cluster member was not directly observed",
			Blocking: true, Endpoints: []string{addr}, Detail: "missing node " + key})
	}
	// Also detect nodes present in one view but absent from another view
	// (incomplete member sets).
	if len(idxs) > 1 {
		for _, m := range members {
			if m.NodeID == "" {
				continue
			}
			for _, idx := range idxs {
				o := obs[idx]
				if len(o.ClusterNodes) == 0 {
					continue
				}
				found := false
				for _, cn := range o.ClusterNodes {
					if cn.NodeID == m.NodeID {
						found = true
						break
					}
				}
				if !found {
					addConflict(&c, Conflict{Code: ConflictClusterView, Message: "cluster views disagree on member set",
						Blocking: true, HostIDs: []string{o.HostID}, Detail: "view missing node " + m.NodeID})
				}
			}
		}
	}
	// Slot ranges: collect from master nodes only.
	var allSlots []SlotRange
	for key, agg := range canon {
		roles := agg.roleSet
		if len(roles) != 1 || !roles[RoleMaster] {
			continue
		}
		// Prefer the longest slot set (must be single due consistency check).
		for _, srs := range agg.slots {
			if len(srs) > 0 {
				allSlots = append(allSlots, srs...)
			}
		}
		_ = key
	}
	if len(canon) > 0 {
		allSlots = mergeAndValidateSlots(allSlots, &c)
	}
	// Replica master endpoint resolution.
	nodeAddr := map[string]string{}
	for key, agg := range canon {
		nodeAddr[key] = firstNonEmpty(agg.addr)
	}
	for i := range members {
		if members[i].Role == RoleReplica && members[i].MasterNodeID != "" {
			members[i].MasterEndpoint = nodeAddr[members[i].MasterNodeID]
		}
	}
	// Cross-IDC and engine consistency.
	if len(idcSet) > 1 {
		var idcs []string
		for id := range idcSet {
			idcs = append(idcs, id)
		}
		sort.Strings(idcs)
		addConflict(&c, Conflict{Code: ConflictCrossIDC, Message: "cluster members span multiple IDCs",
			Blocking: true, HostIDs: memberHostIDs(members), Detail: "idcs=" + strings.Join(idcs, ",")})
	}
	if len(engineSet) > 1 {
		addConflict(&c, Conflict{Code: ConflictEngineMismatch, Message: "cluster members run different engines",
			Blocking: true, HostIDs: memberHostIDs(members)})
	}
	if len(engineSet) == 1 {
		for e := range engineSet {
			c.Engine = e
		}
	} else {
		c.Engine = "unknown"
	}
	if len(canon) > 0 {
		hasMaster := false
		for _, agg := range canon {
			if len(agg.roleSet) == 1 && agg.roleSet[RoleMaster] {
				hasMaster = true
			}
		}
		if !hasMaster {
			addConflict(&c, Conflict{Code: ConflictReplicationInconsistent, Message: "cluster has no master node",
				Blocking: true, HostIDs: memberHostIDs(members)})
		}
	}
	// Unobserved hosts from input are not added here; master records a
	// synthetic observation for failed scan targets.
	c.Members = members
	c.SlotRanges = allSlots
	return c
}

func normalizeClusterNode(n ClusterNode) ClusterNode {
	n.Role = normalizeRole(n.Role)
	if n.Role == RoleUnknown {
		if n.MasterID != "" {
			n.Role = RoleReplica
		} else {
			n.Role = RoleMaster
		}
	}
	if n.Role == RoleMaster {
		n.MasterID = ""
	}
	return n
}

func sameNodeView(a, b ClusterNode) bool {
	if a.Addr != b.Addr || a.Role != b.Role || a.MasterID != b.MasterID || a.LinkState != b.LinkState || a.Migrating != b.Migrating {
		return false
	}
	return slotsString(a.Slots) == slotsString(b.Slots)
}

func slotsString(slots []SlotRange) string {
	if len(slots) == 0 {
		return ""
	}
	cp := append([]SlotRange(nil), slots...)
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].Start != cp[j].Start {
			return cp[i].Start < cp[j].Start
		}
		return cp[i].End < cp[j].End
	})
	var b strings.Builder
	for _, s := range cp {
		fmt.Fprintf(&b, "%d-%d,", s.Start, s.End)
	}
	return b.String()
}

func onlyEmptyAddr(set map[string]bool) bool {
	for a := range set {
		if a != "" {
			return false
		}
	}
	return true
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func obsHostIDs(obs []Observation) []string {
	var out []string
	for _, o := range obs {
		out = append(out, o.HostID)
	}
	return uniqueStrings(out)
}

// mergeAndValidateSlots verifies complete, non-overlapping coverage of
// 0-16383 and returns the sorted merged ranges. It adds blocking conflicts and
// returns nil when coverage is invalid.
func mergeAndValidateSlots(slots []SlotRange, c *Candidate) []SlotRange {
	if len(slots) == 0 {
		addConflict(c, Conflict{Code: ConflictSlotGap, Message: "cluster slots do not cover 0-16383",
			Blocking: true, Detail: "no slot ranges observed"})
		return nil
	}
	cp := make([]SlotRange, 0, len(slots))
	for _, s := range slots {
		if s.Start < 0 || s.End > 16383 || s.Start > s.End {
			addConflict(c, Conflict{Code: ConflictSlotGap, Message: "cluster slot range is outside 0-16383",
				Blocking: true, Detail: fmt.Sprintf("slot %d-%d", s.Start, s.End)})
			return nil
		}
		cp = append(cp, s)
	}
	sort.Slice(cp, func(i, j int) bool {
		if cp[i].Start != cp[j].Start {
			return cp[i].Start < cp[j].Start
		}
		return cp[i].End < cp[j].End
	})
	var merged []SlotRange
	cursor := 0
	for _, s := range cp {
		if s.Start < cursor {
			addConflict(c, Conflict{Code: ConflictSlotOverlap, Message: "cluster slots overlap between masters",
				Blocking: true, Detail: fmt.Sprintf("overlap at slot %d", s.Start)})
			return nil
		}
		if s.Start > cursor {
			addConflict(c, Conflict{Code: ConflictSlotGap, Message: "cluster slots have a gap",
				Blocking: true, Detail: fmt.Sprintf("gap %d-%d", cursor, s.Start-1)})
		}
		if s.End+1 > cursor {
			cursor = s.End + 1
		}
		if len(merged) > 0 && merged[len(merged)-1].End+1 == s.Start {
			merged[len(merged)-1].End = s.End
		} else {
			merged = append(merged, s)
		}
	}
	if cursor <= 16383 {
		addConflict(c, Conflict{Code: ConflictSlotGap, Message: "cluster slots do not cover all 16384 slots",
			Blocking: true, Detail: fmt.Sprintf("missing %d-16383", cursor)})
	}
	if len(c.BlockingConflicts()) > 0 && len(merged) == 0 {
		return nil
	}
	if hasConflictCode(*c, ConflictSlotGap) || hasConflictCode(*c, ConflictSlotOverlap) {
		return nil
	}
	return merged
}

func hasConflictCode(c Candidate, code string) bool {
	for _, cf := range c.Conflicts {
		if cf.Code == code {
			return true
		}
	}
	return false
}

// BuildRecheck rebuilds a candidate from a recheck run's observations, compares
// it with the previously reviewed snapshot and returns the updated candidate
// plus whether identity/role/membership changed. Changed snapshots carry a
// blocking REVIEW_CHANGED conflict so a confirm with the old version/review is
// rejected and a fresh scan is required.
func BuildRecheck(prev Candidate, in BuildInput) (Candidate, bool) {
	built := BuildCandidates(in)
	var best *Candidate
	bestScore := -1
	prevIDs := map[string]bool{}
	for _, m := range prev.Members {
		prevIDs[m.Identity()] = true
	}
	for i := range built {
		if prev.Topology != "" && built[i].Topology != prev.Topology {
			// Allow fallback matching on members only when the previous
			// topology could not be rebuilt (e.g. scan failure).
			if len(built[i].Members) == 0 {
				continue
			}
		}
		score := 0
		for _, m := range built[i].Members {
			if prevIDs[m.Identity()] {
				score += 2
			}
			if prevRunHasHost(prev, m.HostID) {
				score++
			}
		}
		if score > bestScore {
			bestScore = score
			c := built[i]
			best = &c
		}
	}
	if best == nil || bestScore <= 0 {
		updated := prev
		updated.Conflicts = nil
		addConflict(&updated, Conflict{Code: ConflictMissingMembers, Message: "recheck could not locate the previous members",
			Blocking: true, HostIDs: memberHostIDs(prev.Members), Detail: "no matching observations returned"})
		addConflict(&updated, Conflict{Code: ConflictIncompleteEvidence, Message: "recheck produced no usable observation",
			Blocking: true, HostIDs: memberHostIDs(prev.Members), Detail: "missing all members"})
		sortConflicts(updated.Conflicts)
		updated.SnapshotDigest = updated.Digest()
		return updated, true
	}
	updated := *best
	updated.Key = prev.Key
	updated.RunID = prev.RunID
	updated.NameSuggest = prev.NameSuggest
	// Attached proxies are optional access-layer evidence and are not backend
	// members; a backend recheck that does not scan proxy hosts preserves the
	// previously matched proxy bindings.
	if len(updated.Proxies) == 0 && len(prev.Proxies) > 0 {
		updated.Proxies = append([]Proxy(nil), prev.Proxies...)
	}
	changed, details := compareSnapshots(prev, updated)
	if changed {
		addConflict(&updated, Conflict{Code: ConflictReviewChanged, Message: "topology changed between discovery and recheck; rescan required",
			Blocking: true, HostIDs: memberHostIDs(updated.Members), Detail: strings.Join(details, "; ")})
	}
	sortConflicts(updated.Conflicts)
	updated.SnapshotDigest = updated.Digest()
	return updated, changed
}

func prevRunHasHost(prev Candidate, hostID string) bool {
	for _, m := range prev.Members {
		if m.HostID == hostID {
			return true
		}
	}
	return false
}

func compareSnapshots(a, b Candidate) (bool, []string) {
	var diffs []string
	if a.Topology != b.Topology {
		diffs = append(diffs, "topology "+a.Topology+"->"+b.Topology)
	}
	if a.Engine != b.Engine {
		diffs = append(diffs, "engine "+a.Engine+"->"+b.Engine)
	}
	aMap := map[string]Member{}
	for _, m := range a.Members {
		aMap[m.Identity()] = m
	}
	bMap := map[string]Member{}
	for _, m := range b.Members {
		bMap[m.Identity()] = m
	}
	for id, am := range aMap {
		bm, ok := bMap[id]
		if !ok {
			diffs = append(diffs, "member removed "+id)
			continue
		}
		if am.Role != bm.Role {
			diffs = append(diffs, "role changed "+id+" "+am.Role+"->"+bm.Role)
		}
		if am.NodeID != bm.NodeID {
			diffs = append(diffs, "node_id changed "+id)
		}
		if am.Engine != bm.Engine {
			diffs = append(diffs, "engine changed "+id)
		}
		if normalizeDataDir(am.DataDir) != normalizeDataDir(bm.DataDir) {
			diffs = append(diffs, "data_dir changed "+id)
		}
		if am.MasterNodeID != bm.MasterNodeID || am.MasterEndpoint != bm.MasterEndpoint {
			diffs = append(diffs, "replication parent changed "+id)
		}
		if slotsString(am.Slots) != slotsString(bm.Slots) {
			diffs = append(diffs, "slots changed "+id)
		}
	}
	for id := range bMap {
		if _, ok := aMap[id]; !ok {
			diffs = append(diffs, "member added "+id)
		}
	}
	sort.Strings(diffs)
	return len(diffs) > 0, diffs
}

func normalizeDataDir(dir string) string {
	d := strings.TrimSpace(dir)
	if d == "" {
		return ""
	}
	d = strings.ReplaceAll(d, "\\", "/")
	for len(d) > 1 && strings.HasSuffix(d, "/") {
		d = strings.TrimSuffix(d, "/")
	}
	return d
}

// NormalizeDataDir is exported for identity comparisons.
func NormalizeDataDir(dir string) string { return normalizeDataDir(dir) }

// MemberIdentities returns sorted "host_id:port" identities for expected
// member comparison.
func MemberIdentities(members []Member) []string {
	out := make([]string, 0, len(members))
	for _, m := range members {
		out = append(out, m.Identity())
	}
	sort.Strings(out)
	return out
}
