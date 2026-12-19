// Package minion discovery implements read-only, bounded host discovery:
// whitelisted Redis/Valkey configuration fields, allowed-root include
// resolution, optional process evidence and a minimal RESP probe. It never
// executes scripts, writes files, or returns credentials/raw config.
package minion

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"dux/internal/domain/asset"
)

// Discovery error classes (the five distinguishable categories required by
// S05.AC2).
const (
	ErrorUnreachable        = "UNREACHABLE"
	ErrorAuthFailed         = "AUTH_FAILED"
	ErrorACLDenied          = "ACL_DENIED"
	ErrorUnsupportedVersion = "UNSUPPORTED_VERSION"
	ErrorAddressAmbiguous   = "ADDRESS_AMBIGUOUS"
)

// Observation completeness values.
const (
	CompletenessComplete   = "complete"
	CompletenessIncomplete = "incomplete"
)

// SlotRange is an inclusive Redis Cluster slot interval.
type SlotRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// ClusterNode is one node entry parsed from CLUSTER NODES.
type ClusterNode struct {
	NodeID    string      `json:"node_id"`
	Addr      string      `json:"addr"`
	Role      string      `json:"role"` // master | replica
	MasterID  string      `json:"master_id,omitempty"`
	LinkState string      `json:"link_state,omitempty"`
	Slots     []SlotRange `json:"slots,omitempty"`
	Migrating bool        `json:"migrating,omitempty"`
}

// ProcessInfo is bounded process evidence (never full command lines).
type ProcessInfo struct {
	PID           int    `json:"pid"`
	Exe           string `json:"exe"`
	ConfigPath    string `json:"config_path,omitempty"`
	StartTime     string `json:"start_time,omitempty"`
	startIdentity string
}

// FieldEvidence records where a field came from.
type FieldEvidence struct {
	Source string `json:"source"`
	Detail string `json:"detail,omitempty"`
}

// Observation is one discovered instance candidate. It contains only
// whitelisted fields and redacted probe data.
type Observation struct {
	Endpoint         string                   `json:"endpoint"`
	ProbeAddr        string                   `json:"probe_addr"`
	AdvertiseAddr    string                   `json:"advertise_addr,omitempty"`
	Port             int                      `json:"port"`
	Bind             []string                 `json:"bind,omitempty"`
	Engine           string                   `json:"engine"`
	Version          string                   `json:"version,omitempty"`
	Role             string                   `json:"role,omitempty"`
	DataDir          string                   `json:"data_dir,omitempty"`
	ClusterEnabled   bool                     `json:"cluster_enabled"`
	ClusterName      string                   `json:"cluster_name,omitempty"`
	ClusterState     string                   `json:"cluster_state,omitempty"`
	NodeID           string                   `json:"node_id,omitempty"`
	Slots            []SlotRange              `json:"slots,omitempty"`
	MasterAddr       string                   `json:"master_addr,omitempty"`
	ReplicaAddrs     []string                 `json:"replica_addrs,omitempty"`
	ClusterNodes     []ClusterNode            `json:"cluster_nodes,omitempty"`
	ClusterInfo      map[string]string        `json:"cluster_info,omitempty"`
	ProxyBackends    []string                 `json:"proxy_backends,omitempty"`
	Processes        []ProcessInfo            `json:"processes,omitempty"`
	UnrecognizedKeys []string                 `json:"unrecognized_keys,omitempty"`
	Evidence         map[string]FieldEvidence `json:"evidence,omitempty"`
	Completeness     string                   `json:"completeness"`
	Issues           []string                 `json:"issues,omitempty"`
	ErrorClass       string                   `json:"error_class,omitempty"`
	ErrorCode        string                   `json:"error_code,omitempty"`
	ErrorMessage     string                   `json:"error_message,omitempty"`
	ObservedAt       time.Time                `json:"observed_at"`
	Fingerprint      string                   `json:"fingerprint"`
	RestartEvidence  bool                     `json:"restart_evidence,omitempty"`
	ProcessStartTime string                   `json:"process_start_time,omitempty"`
	ClusterKey       string                   `json:"cluster_key,omitempty"`
}

// ProbeTarget is the merged local evidence handed to a prober.
type ProbeTarget struct {
	Endpoint       string
	EngineHint     string
	ConfigPath     string
	Bind           []string
	Port           int
	AdvertiseAddr  string
	ClusterEnabled bool
	ProxyBackends  []string
	CredentialFile string
}

// ProbeResult is what a prober learned from a live engine. Missing fields are
// left empty and never guessed.
type ProbeResult struct {
	ProcessRunID  string
	Engine        string
	Version       string
	Role          string // master | replica | proxy
	NodeID        string
	ClusterName   string
	ClusterState  string
	Slots         []SlotRange
	MasterAddr    string
	ReplicaAddrs  []string
	ClusterNodes  []ClusterNode
	ClusterInfo   map[string]string
	ProxyBackends []string
	ErrorClass    string
	ErrorCode     string
	ErrorMessage  string
}

// EngineProber queries one local engine. Implementations must not mutate the
// engine or use privileged accounts.
type EngineProber interface {
	Probe(ctx context.Context, target ProbeTarget) (ProbeResult, error)
}

// ProbeError carries a classified probe failure.
type ProbeError struct {
	Class   string
	Code    string
	Message string
}

func (e *ProbeError) Error() string {
	if e.Code != "" {
		return e.Code
	}
	return e.Class
}

// Discovery options.
type Discoverer struct {
	Prober      EngineProber
	Clock       func() time.Time
	MaxFiles    int
	MaxFileSize int64
	MaxDepth    int
}

// NewDiscoverer builds a discoverer with the supplied prober (TCPProber if nil).
func NewDiscoverer(prober EngineProber) *Discoverer {
	return &Discoverer{Prober: prober, Clock: time.Now, MaxFiles: 2000, MaxFileSize: 1 << 20, MaxDepth: 8}
}

// Discover scans roots read-only and returns one observation per discovered
// instance candidate. Missing/invalid roots return an error.
func Discover(ctx context.Context, roots []string) ([]Observation, error) {
	return NewDiscoverer(nil).Discover(ctx, roots)
}

// Discover scans roots read-only.
func (d *Discoverer) Discover(ctx context.Context, roots []string) ([]Observation, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if d.Prober == nil {
		d.Prober = &TCPProber{Timeout: 2 * time.Second}
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.MaxFiles <= 0 {
		d.MaxFiles = 2000
	}
	if d.MaxFileSize <= 0 {
		d.MaxFileSize = 1 << 20
	}
	if d.MaxDepth <= 0 {
		d.MaxDepth = 8
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("discover: at least one allowed root is required")
	}
	resolved := make([]string, 0, len(roots))
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			return nil, fmt.Errorf("discover: empty allowed root")
		}
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, fmt.Errorf("discover: resolve root: %w", err)
		}
		info, err := os.Stat(abs)
		if err != nil {
			return nil, fmt.Errorf("discover: root %s is not accessible: %w", abs, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("discover: root %s is not a directory", abs)
		}
		if real, err := filepath.EvalSymlinks(abs); err == nil {
			abs = real
		}
		resolved = append(resolved, filepath.Clean(abs))
	}
	sc := &scanContext{
		ctx:         ctx,
		roots:       resolved,
		maxFiles:    d.MaxFiles,
		maxFileSize: d.MaxFileSize,
		maxDepth:    d.MaxDepth,
		visited:     map[string]bool{},
	}
	configPaths, err := sc.findConfigs()
	if err != nil {
		return nil, err
	}
	procEvidence := sc.findProcesses()
	now := d.Clock().UTC().Truncate(time.Microsecond)
	// Parse every discovered config (and its includes) first so files that
	// are only include fragments of another config are not reported as
	// separate instances.
	trees := make(map[string]*configTree, len(configPaths))
	includedByOther := map[string]bool{}
	for _, path := range configPaths {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		tree := sc.parseConfig(path)
		trees[path] = tree
		for _, inc := range tree.Includes {
			if inc != path {
				includedByOther[inc] = true
			}
		}
	}
	observations := make([]Observation, 0, len(configPaths))
	for _, path := range configPaths {
		tree := trees[path]
		// Include fragments without their own listener port are not separate
		// instances; a config that declares a port remains discoverable even
		// if another file includes it (e.g. include cycles).
		if includedByOther[path] && strings.TrimSpace(tree.Fields["port"]) == "" && strings.TrimSpace(tree.Fields["tls-port"]) == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		obs := d.buildObservation(ctx, sc, trees[path], procEvidence[path], now)
		observations = append(observations, obs)
	}
	// Duplicate endpoints (same probe address) are ambiguous and must not be
	// merged or treated as complete.
	byEndpoint := map[string][]int{}
	for i := range observations {
		if observations[i].ErrorClass == ErrorAddressAmbiguous {
			continue
		}
		byEndpoint[observations[i].Endpoint] = append(byEndpoint[observations[i].Endpoint], i)
	}
	for ep, idxs := range byEndpoint {
		if len(idxs) < 2 {
			continue
		}
		for _, i := range idxs {
			o := &observations[i]
			o.ErrorClass = ErrorAddressAmbiguous
			o.ErrorCode = "endpoint_shared_by_multiple_configs"
			o.ErrorMessage = "multiple configuration files resolve to the same endpoint"
			o.Completeness = CompletenessIncomplete
			o.Issues = appendUnique(o.Issues, "address_ambiguous")
			o.Evidence["error"] = FieldEvidence{Source: "discovery", Detail: "duplicate endpoint " + ep}
		}
	}
	sort.Slice(observations, func(i, j int) bool {
		if observations[i].Endpoint != observations[j].Endpoint {
			return observations[i].Endpoint < observations[j].Endpoint
		}
		return observations[i].NodeID < observations[j].NodeID
	})
	for i := range observations {
		observations[i].Fingerprint = observationFingerprint(observations[i])
	}
	return observations, nil
}

type scanContext struct {
	ctx         context.Context
	roots       []string
	maxFiles    int
	maxFileSize int64
	maxDepth    int
	visited     map[string]bool
}

func (sc *scanContext) withinRoots(abs string) bool {
	abs = filepath.Clean(abs)
	for _, root := range sc.roots {
		rel, err := filepath.Rel(root, abs)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return true
		}
	}
	return false
}

func (sc *scanContext) realWithinRoots(abs string) (string, bool) {
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return abs, sc.withinRoots(abs)
	}
	real = filepath.Clean(real)
	return real, sc.withinRoots(real)
}

// findConfigs walks allowed roots (never following symlinked directories or
// symlinks escaping the roots) for *.conf files.
func (sc *scanContext) findConfigs() ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, root := range sc.roots {
		baseDepth := strings.Count(root, string(filepath.Separator))
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				if path == root {
					return walkErr
				}
				return nil
			}
			if err := sc.ctx.Err(); err != nil {
				return err
			}
			if path == root {
				return nil
			}
			depth := strings.Count(path, string(filepath.Separator)) - baseDepth
			if depth > sc.maxDepth {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.Type()&os.ModeSymlink != 0 {
				if entry.IsDir() {
					return filepath.SkipDir
				}
				if _, ok := sc.realWithinRoots(path); !ok {
					return nil
				}
			}
			if entry.IsDir() {
				return nil
			}
			if !strings.HasSuffix(strings.ToLower(entry.Name()), ".conf") {
				return nil
			}
			if len(out) >= sc.maxFiles {
				return filepath.SkipAll
			}
			abs, err := filepath.Abs(path)
			if err != nil {
				return nil
			}
			real, ok := sc.realWithinRoots(abs)
			if !ok {
				return nil
			}
			if seen[real] {
				return nil
			}
			seen[real] = true
			out = append(out, real)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("discover: scan root %s: %w", root, err)
		}
	}
	sort.Strings(out)
	return out, nil
}

// findProcesses reads bounded /proc-style cmdline fixtures under the roots to
// attach process evidence (exe + config path) without retaining full command
// lines.
func (sc *scanContext) findProcesses() map[string][]ProcessInfo {
	out := map[string][]ProcessInfo{}
	for _, root := range sc.roots {
		baseDepth := strings.Count(root, string(filepath.Separator))
		_ = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() {
				return nil
			}
			if entry.Name() != "cmdline" {
				return nil
			}
			depth := strings.Count(path, string(filepath.Separator)) - baseDepth
			if depth > sc.maxDepth+2 {
				return nil
			}
			parent := filepath.Base(filepath.Dir(path))
			pid, err := strconv.Atoi(parent)
			if err != nil || pid <= 0 {
				return nil
			}
			raw, err := os.ReadFile(path)
			if err != nil || len(raw) > 4096 {
				return nil
			}
			parts := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
			if len(parts) == 0 {
				return nil
			}
			exe := filepath.Base(parts[0])
			engine := engineFromName(exe)
			if engine == "" {
				return nil
			}
			info := ProcessInfo{PID: pid, Exe: exe, StartTime: readProcStartTime(filepath.Join(filepath.Dir(path), "stat"))}
			if info.StartTime != "" {
				procRoot := filepath.Dir(filepath.Dir(path))
				boot, err := readProcBootID(procRoot)
				if err == nil {
					token := fmt.Sprintf("boot:%s:%d:%s", boot, pid, info.StartTime)
					if asset.ValidProcessIdentity(token) {
						info.startIdentity = token
					}
				}
			}
			for _, arg := range parts[1:] {
				if !strings.HasSuffix(strings.ToLower(arg), ".conf") {
					continue
				}
				cfgPath := arg
				if !filepath.IsAbs(cfgPath) {
					continue
				}
				real, ok := sc.realWithinRoots(cfgPath)
				if !ok {
					continue
				}
				info.ConfigPath = real
				out[real] = append(out[real], info)
				break
			}
			if info.ConfigPath == "" {
				// A process without config evidence is kept as an unrecognized
				// process candidate only if it references allowed roots.
				for _, arg := range parts[1:] {
					if strings.HasPrefix(arg, "--") || strings.HasPrefix(arg, "-") || strings.Contains(arg, "=") {
						continue
					}
					if real, ok := sc.realWithinRoots(arg); ok {
						out[real+"#process"] = append(out[real+"#process"], info)
						break
					}
				}
			}
			return nil
		})
	}
	return out
}

// readProcBootID bounds the read even for procfs files whose size reports zero.
func readProcBootID(root string) (string, error) {
	f, err := os.Open(filepath.Join(root, "sys", "kernel", "random", "boot_id"))
	if err != nil {
		return "", err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 64))
	return strings.TrimSpace(string(raw)), err
}

// readProcStartTime extracts field 22 (starttime, clock ticks since boot) from
// a bounded /proc-style stat file. It returns "" when the evidence is missing
// or malformed rather than guessing a process generation.
func readProcStartTime(statPath string) string {
	info, err := os.Stat(statPath)
	if err != nil || info.IsDir() || info.Size() > 8192 {
		return ""
	}
	raw, err := os.ReadFile(statPath)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(string(raw))
	closeIdx := strings.LastIndexByte(line, ')')
	if closeIdx < 0 || closeIdx+2 >= len(line) {
		return ""
	}
	fields := strings.Fields(line[closeIdx+1:])
	// After the comm field, fields[0] is field 3 (state), so field 22 is index 19.
	if len(fields) <= 19 {
		return ""
	}
	start := fields[19]
	if start == "" {
		return ""
	}
	for _, r := range start {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return start
}

// configTree is the redacted result of parsing one config file and its
// includes.
type configTree struct {
	Path       string
	Fields     map[string]string
	Multi      map[string][]string
	Sources    map[string]FieldEvidence
	Unrec      map[string]bool
	Issues     []string
	Incomplete bool
	Includes   []string
}

var whitelistedConfigKeys = map[string]bool{
	"port":                      true,
	"tls-port":                  true,
	"bind":                      true,
	"dir":                       true,
	"cluster-enabled":           true,
	"cluster-config-file":       true,
	"cluster-announce-ip":       true,
	"cluster-announce-port":     true,
	"cluster-announce-bus-port": true,
	"cluster-announce-hostname": true,
	"replicaof":                 true,
	"slaveof":                   true,
	"include":                   true,
	// Proxy backend seed hints (Valkey Proxy deployments vary by version;
	// unknown layouts fall back to unresolved proxy candidates).
	"proxy-backend": true,
	"backend":       true,
	"backends":      true,
}

func (sc *scanContext) parseConfig(path string) *configTree {
	tree := &configTree{
		Path:    path,
		Fields:  map[string]string{},
		Multi:   map[string][]string{},
		Sources: map[string]FieldEvidence{},
		Unrec:   map[string]bool{},
	}
	sc.parseInto(tree, path, nil, 0)
	sort.Strings(tree.Includes)
	unrec := make([]string, 0, len(tree.Unrec))
	for k := range tree.Unrec {
		unrec = append(unrec, k)
	}
	sort.Strings(unrec)
	if len(unrec) > 32 {
		unrec = unrec[:32]
	}
	tree.Fields["__unrecognized"] = strings.Join(unrec, ",")
	if tree.Incomplete {
		tree.Fields["__completeness"] = CompletenessIncomplete
	}
	return tree
}

func (sc *scanContext) parseInto(tree *configTree, path string, stack map[string]bool, depth int) {
	if depth > sc.maxDepth {
		tree.Incomplete = true
		tree.Issues = appendUnique(tree.Issues, "include_depth_exceeded")
		return
	}
	if stack == nil {
		stack = map[string]bool{}
	}
	if stack[path] {
		tree.Incomplete = true
		tree.Issues = appendUnique(tree.Issues, "include_cycle")
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		tree.Incomplete = true
		tree.Issues = appendUnique(tree.Issues, "config_unreadable")
		return
	}
	if info.Size() > sc.maxFileSize {
		tree.Incomplete = true
		tree.Issues = appendUnique(tree.Issues, "config_too_large")
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		tree.Incomplete = true
		tree.Issues = appendUnique(tree.Issues, "config_unreadable")
		return
	}
	stack[path] = true
	defer delete(stack, path)
	if !containsString(tree.Includes, path) {
		tree.Includes = append(tree.Includes, path)
	}
	lines := strings.Split(string(raw), "\n")
	for lineNo, line := range lines {
		if err := sc.ctx.Err(); err != nil {
			tree.Incomplete = true
			tree.Issues = appendUnique(tree.Issues, "discovery_canceled")
			return
		}
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := splitConfigLine(line)
		if !ok {
			continue
		}
		keyLower := strings.ToLower(key)
		if !whitelistedConfigKeys[keyLower] {
			// Never retain values of unrecognized/secret directives. Sensitive
			// directive names are also omitted so redacted payloads do not
			// advertise credential material.
			if !isSensitiveDirective(keyLower) {
				tree.Unrec[keyLower] = true
			}
			continue
		}
		src := FieldEvidence{Source: path, Detail: fmt.Sprintf("line %d", lineNo+1)}
		if keyLower == "include" {
			incPath := value
			if !filepath.IsAbs(incPath) {
				incPath = filepath.Join(filepath.Dir(path), incPath)
			}
			incPath = filepath.Clean(incPath)
			if real, ok := sc.realWithinRoots(incPath); !ok {
				tree.Incomplete = true
				tree.Issues = appendUnique(tree.Issues, "include_outside_root")
				continue
			} else {
				incPath = real
			}
			if _, err := os.Stat(incPath); err != nil {
				tree.Incomplete = true
				tree.Issues = appendUnique(tree.Issues, "include_missing")
				continue
			}
			sc.parseInto(tree, incPath, stack, depth+1)
			continue
		}
		if strings.HasPrefix(value, "`") && strings.HasSuffix(value, "`") && len(value) >= 2 {
			value = value[1 : len(value)-1]
		}
		switch keyLower {
		case "proxy-backend", "backend", "backends":
			for _, part := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
				part = strings.TrimSpace(part)
				if part != "" {
					tree.Multi["proxy_backends"] = append(tree.Multi["proxy_backends"], part)
				}
			}
			tree.Sources["proxy_backends"] = src
		case "include":
			// handled above
		default:
			tree.Fields[keyLower] = value
			tree.Sources[keyLower] = src
		}
	}
}

func isSensitiveDirective(key string) bool {
	for _, part := range []string{"pass", "secret", "auth", "acl", "user", "key", "token", "cert", "credential"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

func splitConfigLine(line string) (key, value string, ok bool) {
	i := 0
	for i < len(line) && line[i] != ' ' && line[i] != '\t' {
		i++
	}
	if i == 0 {
		return "", "", false
	}
	key = line[:i]
	rest := strings.TrimSpace(line[i:])
	if rest == "" {
		return key, "", true
	}
	if rest[0] == '"' || rest[0] == '\'' {
		q := rest[0]
		if end := strings.IndexByte(rest[1:], q); end >= 0 {
			return key, rest[1 : 1+end], true
		}
	}
	return key, rest, true
}

func engineFromName(name string) string {
	l := strings.ToLower(name)
	switch {
	case strings.Contains(l, "valkey-proxy") || strings.Contains(l, "valkey_proxy") || strings.Contains(l, "valkeyproxy"):
		return "valkey-proxy"
	case strings.Contains(l, "valkey"):
		return "valkey"
	case strings.Contains(l, "redis"):
		return "redis"
	default:
		return ""
	}
}

func configEngineHint(path string) string {
	base := strings.ToLower(filepath.Base(path))
	if e := engineFromName(base); e != "" {
		return e
	}
	return engineFromName(filepath.Base(filepath.Dir(path)))
}

func (d *Discoverer) buildObservation(ctx context.Context, sc *scanContext, cfg *configTree, procs []ProcessInfo, now time.Time) Observation {
	port := 6379
	if raw := strings.TrimSpace(cfg.Fields["port"]); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 65535 {
			port = n
		}
	}
	if raw := strings.TrimSpace(cfg.Fields["tls-port"]); raw != "" && cfg.Fields["port"] == "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 && n <= 65535 {
			port = n
		}
	}
	binds := strings.Fields(cfg.Fields["bind"])
	probeHost := ""
	advertise := strings.TrimSpace(cfg.Fields["cluster-announce-ip"])
	for _, b := range binds {
		b = strings.TrimPrefix(b, "-")
		if b == "" || b == "*" || b == "0.0.0.0" || b == "::" {
			continue
		}
		if probeHost == "" {
			probeHost = b
		}
	}
	if probeHost == "" {
		probeHost = "127.0.0.1"
	}
	endpoint := joinHostPort(probeHost, port)
	if advertise == "" && probeHost != "127.0.0.1" && !strings.HasPrefix(probeHost, "127.") {
		advertise = probeHost
	}
	engineHint := configEngineHint(cfg.Path)
	clusterEnabled := strings.EqualFold(cfg.Fields["cluster-enabled"], "yes") || cfg.Fields["cluster-enabled"] == "1"
	obs := Observation{
		Endpoint:       endpoint,
		ProbeAddr:      endpoint,
		AdvertiseAddr:  advertise,
		Port:           port,
		Bind:           binds,
		Engine:         "unknown",
		Role:           "unknown",
		DataDir:        cfg.Fields["dir"],
		ClusterEnabled: clusterEnabled,
		ClusterState:   "",
		Evidence:       map[string]FieldEvidence{},
		Completeness:   CompletenessComplete,
		ObservedAt:     now,
	}
	for k, src := range cfg.Sources {
		obs.Evidence[k] = src
	}
	obs.UnrecognizedKeys = splitNonEmpty(cfg.Fields["__unrecognized"], ",")
	obs.Issues = append([]string(nil), cfg.Issues...)
	if len(cfg.Includes) > 1 || (len(cfg.Includes) == 1 && cfg.Includes[0] != cfg.Path) {
		obs.Evidence["config_files"] = FieldEvidence{Source: "discovery", Detail: fmt.Sprintf("%d files", len(cfg.Includes))}
	}
	if cfg.Incomplete {
		obs.Completeness = CompletenessIncomplete
	}
	if procs != nil {
		obs.Processes = append(obs.Processes, procs...)
		obs.Evidence["process"] = FieldEvidence{Source: "proc", Detail: fmt.Sprintf("%d process(es)", len(procs))}
		if len(procs) == 1 {
			obs.ProcessStartTime = procs[0].startIdentity
		}
		if engineHint == "" {
			for _, p := range procs {
				if e := engineFromName(p.Exe); e != "" {
					engineHint = e
					break
				}
			}
		}
	}
	if engineHint != "" {
		obs.Engine = engineHint
	}
	// Config-only hints for replica role and proxy backends; live probes
	// override these when available.
	if replicaOf := strings.TrimSpace(cfg.Fields["replicaof"]); replicaOf != "" {
		parts := strings.Fields(replicaOf)
		if len(parts) == 2 {
			if p, err := strconv.Atoi(parts[1]); err == nil && p > 0 {
				obs.Role = "replica"
				obs.MasterAddr = joinHostPort(parts[0], p)
				obs.Evidence["role"] = FieldEvidence{Source: cfg.Sources["replicaof"].Source, Detail: "replicaof directive"}
			}
		}
	} else if slaveOf := strings.TrimSpace(cfg.Fields["slaveof"]); slaveOf != "" {
		parts := strings.Fields(slaveOf)
		if len(parts) == 2 {
			if p, err := strconv.Atoi(parts[1]); err == nil && p > 0 {
				obs.Role = "replica"
				obs.MasterAddr = joinHostPort(parts[0], p)
				obs.Evidence["role"] = FieldEvidence{Source: cfg.Sources["slaveof"].Source, Detail: "slaveof directive"}
			}
		}
	}
	if backs := cfg.Multi["proxy_backends"]; len(backs) > 0 {
		obs.ProxyBackends = uniqueStrings(backs)
		if obs.Engine == "unknown" {
			obs.Engine = "valkey-proxy"
		}
		obs.Evidence["proxy_backends"] = cfg.Sources["proxy_backends"]
	}
	if obs.Engine == "valkey-proxy" {
		obs.Role = "proxy"
	}
	if advPortRaw := strings.TrimSpace(cfg.Fields["cluster-announce-port"]); advPortRaw != "" && obs.AdvertiseAddr != "" {
		if p, err := strconv.Atoi(advPortRaw); err == nil && p > 0 {
			obs.AdvertiseAddr = joinHostPort(obs.AdvertiseAddr, p)
		}
	}

	// Live probe. Proxy configs are handled by proxy-specific probers/testing
	// seeds; the default RESP prober targets Redis/Valkey only.
	target := ProbeTarget{
		Endpoint:       obs.ProbeAddr,
		EngineHint:     obs.Engine,
		ConfigPath:     cfg.Path,
		Bind:           binds,
		Port:           port,
		AdvertiseAddr:  obs.AdvertiseAddr,
		ClusterEnabled: clusterEnabled,
		ProxyBackends:  append([]string(nil), obs.ProxyBackends...),
	}
	if cred := restrictedCredentialFile(cfg.Path + ".probe-auth"); cred != "" {
		target.CredentialFile = cred
	}
	_, isDefaultTCP := d.Prober.(*TCPProber)
	// The generic RESP prober does not speak proxy protocols; proxy configs
	// are reported as process/listener candidates unless a proxy-aware prober
	// is supplied.
	if obs.Engine != "valkey-proxy" || !isDefaultTCP {
		res, err := d.Prober.Probe(ctx, target)
		if err != nil {
			var pe *ProbeError
			if asProbeError(err, &pe) {
				obs.ErrorClass = pe.Class
				obs.ErrorCode = pe.Code
				obs.ErrorMessage = pe.Message
			} else {
				obs.ErrorClass = ErrorUnreachable
				obs.ErrorCode = "probe_failed"
				obs.ErrorMessage = "engine probe failed"
			}
			obs.Completeness = CompletenessIncomplete
			obs.Issues = appendUnique(obs.Issues, "probe_"+strings.ToLower(obs.ErrorClass))
		} else {
			applyProbeResult(&obs, res)
		}
	}
	// Validate version support only when a probe supplied a version/engine.
	if obs.ErrorClass == "" && obs.Version != "" {
		if !supportedVersion(obs.Engine, obs.Version) {
			obs.ErrorClass = ErrorUnsupportedVersion
			obs.ErrorCode = "unsupported_engine_version"
			obs.ErrorMessage = "engine version is not supported"
			obs.Completeness = CompletenessIncomplete
			obs.Issues = appendUnique(obs.Issues, "unsupported_version")
		}
	}
	if obs.ErrorClass != "" {
		obs.Completeness = CompletenessIncomplete
	}
	if obs.Engine == "" {
		obs.Engine = "unknown"
	}
	if obs.Role == "" {
		obs.Role = "unknown"
	}
	return obs
}

func asProbeError(err error, target **ProbeError) bool {
	return errors.As(err, target)
}

func applyProbeResult(obs *Observation, res ProbeResult) {
	if res.ErrorClass != "" {
		obs.ErrorClass = res.ErrorClass
		obs.ErrorCode = res.ErrorCode
		obs.ErrorMessage = res.ErrorMessage
		obs.Completeness = CompletenessIncomplete
		obs.Issues = appendUnique(obs.Issues, "probe_"+strings.ToLower(res.ErrorClass))
		return
	}
	if token := "run:" + strings.ToLower(res.ProcessRunID); asset.ValidProcessIdentity(token) {
		obs.ProcessStartTime = token
	}

	if res.Engine != "" {
		obs.Engine = res.Engine
	}
	if res.Version != "" {
		obs.Version = res.Version
		obs.Evidence["version"] = FieldEvidence{Source: "probe", Detail: "INFO server"}
	}
	if res.Role != "" {
		obs.Role = res.Role
		obs.Evidence["role"] = FieldEvidence{Source: "probe", Detail: "ROLE/INFO replication"}
	}
	if res.NodeID != "" {
		obs.NodeID = res.NodeID
		obs.Evidence["node_id"] = FieldEvidence{Source: "probe", Detail: "CLUSTER NODES"}
	}
	if res.ClusterName != "" {
		obs.ClusterName = res.ClusterName
	}
	if res.ClusterState != "" {
		obs.ClusterState = res.ClusterState
		obs.Evidence["cluster_state"] = FieldEvidence{Source: "probe", Detail: "CLUSTER INFO"}
	}
	if res.Slots != nil {
		obs.Slots = res.Slots
	}
	if res.MasterAddr != "" {
		obs.MasterAddr = res.MasterAddr
	}
	if res.ReplicaAddrs != nil {
		obs.ReplicaAddrs = res.ReplicaAddrs
	}
	if res.ClusterNodes != nil {
		obs.ClusterNodes = res.ClusterNodes
	}
	if res.ClusterInfo != nil {
		obs.ClusterInfo = res.ClusterInfo
	}
	if res.ProxyBackends != nil {
		obs.ProxyBackends = res.ProxyBackends
	}
	if obs.ClusterEnabled || len(obs.ClusterNodes) > 0 {
		obs.ClusterEnabled = true
	}
}

func restrictedCredentialFile(path string) string {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > 4096 {
		return ""
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		// Refuse credentials readable by group/other; never log the path.
		return ""
	}
	return path
}

func parseMajor(version string) (int, bool) {
	v := strings.TrimSpace(version)
	if v == "" {
		return 0, false
	}
	// Strip suffixes such as "-rc1" or "+".
	for i, r := range v {
		if r == '.' {
			n, err := strconv.Atoi(v[:i])
			if err != nil {
				return 0, false
			}
			return n, true
		}
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return 0, false
	}
	return n, true
}

func supportedVersion(engine, version string) bool {
	major, ok := parseMajor(version)
	if !ok {
		return false
	}
	switch strings.ToLower(engine) {
	case "redis":
		return major >= 5
	case "valkey":
		return major >= 7
	case "valkey-proxy":
		return major >= 0
	default:
		return false
	}
}

func joinHostPort(host string, port int) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]:" + strconv.Itoa(port)
	}
	return host + ":" + strconv.Itoa(port)
}

func appendUnique(list []string, item string) []string {
	if item == "" || containsString(list, item) {
		return list
	}
	return append(list, item)
}

func containsString(list []string, item string) bool {
	for _, v := range list {
		if v == item {
			return true
		}
	}
	return false
}

func uniqueStrings(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range list {
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

func splitNonEmpty(s, sep string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, sep) {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func observationFingerprint(o Observation) string {
	o.Fingerprint = ""
	o.ObservedAt = time.Time{}
	o.ErrorMessage = ""
	o.Evidence = nil
	raw, _ := json.Marshal(o)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ObservationFingerprint computes the canonical evidence fingerprint of an
// observation. The master recomputes it when persisting.
func ObservationFingerprint(o Observation) string {
	return observationFingerprint(o)
}

// AsProbeError extracts a *ProbeError from err.
func AsProbeError(err error) (*ProbeError, bool) {
	var pe *ProbeError
	if asProbeError(err, &pe) {
		return pe, true
	}
	return nil, false
}

// RegisterDiscoveryAction registers the read-only discovery executor. It
// reads only the locally configured allowed roots and accepts no raw
// commands, paths or credentials through task parameters.
func RegisterDiscoveryAction(exec *Executor, allowedRoots []string) {
	roots := append([]string(nil), allowedRoots...)
	exec.Register("discover", ActionClassRead, func(ctx context.Context, _ Dispatch) (string, []byte, string, error) {
		obs, err := Discover(ctx, roots)
		if err != nil {
			payload := []byte(`{"error_code":"DISCOVERY_FAILED"}`)
			return OutcomeFailed, payload, "DISCOVERY_FAILED", nil
		}
		payload, err := json.Marshal(map[string]any{"observations": obs})
		if err != nil {
			return OutcomeFailed, []byte(`{"error_code":"DISCOVERY_FAILED"}`), "DISCOVERY_FAILED", nil
		}
		if len(payload) > 1<<20 {
			// The control result bound is 1 MiB; never truncate topology and
			// present it as complete. Return an error plus payload digest.
			sum := sha256.Sum256(payload)
			small, _ := json.Marshal(map[string]any{
				"error_code":      "RESULT_TOO_LARGE",
				"evidence_digest": hex.EncodeToString(sum[:]),
				"size_bytes":      len(payload),
			})
			return OutcomeFailed, small, "RESULT_TOO_LARGE", nil
		}
		return OutcomeSucceeded, payload, "", nil
	})
}
