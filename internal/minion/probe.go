package minion

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// TCPProber probes a local Redis/Valkey instance over RESP using a bounded
// read timeout and an optional 0600 credential sidecar file. It only issues
// read-only commands: AUTH (when a credential is configured), INFO, ROLE,
// CLUSTER INFO and CLUSTER NODES.
type TCPProber struct {
	Timeout time.Duration
}

// Probe implements EngineProber.
func (p *TCPProber) Probe(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	deadline := time.Now().Add(timeout)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	dialer := &net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "tcp", target.Endpoint)
	if err != nil {
		if ctx.Err() != nil {
			return ProbeResult{}, &ProbeError{Class: ErrorUnreachable, Code: "probe_timeout", Message: "engine probe timed out"}
		}
		return ProbeResult{}, &ProbeError{Class: ErrorUnreachable, Code: "connection_refused", Message: "engine is not reachable"}
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(deadline)
	rc := &respConn{conn: conn, r: bufio.NewReaderSize(conn, 8192), w: bufio.NewWriterSize(conn, 4096)}

	if password := readCredentialFile(target.CredentialFile); password != "" {
		if _, err := rc.do("AUTH", password); err != nil {
			return ProbeResult{}, classifyProbeError(err)
		}
	}
	infoRaw, err := rc.do("INFO")
	if err != nil {
		return ProbeResult{}, classifyProbeError(err)
	}
	infoStr, ok := infoRaw.(string)
	if !ok {
		return ProbeResult{}, &ProbeError{Class: ErrorUnsupportedVersion, Code: "invalid_info_response", Message: "engine INFO response is not supported"}
	}
	info := parseInfoWhitelist(infoStr)
	res := ProbeResult{ClusterInfo: map[string]string{}, ProcessRunID: info["run_id"]}
	if v := strings.TrimSpace(info["valkey_version"]); v != "" {
		res.Engine = "valkey"
		res.Version = v
	} else if v := strings.TrimSpace(info["redis_version"]); v != "" {
		res.Engine = "redis"
		res.Version = v
	} else {
		return ProbeResult{}, &ProbeError{Class: ErrorUnsupportedVersion, Code: "version_unavailable", Message: "engine version is unavailable"}
	}
	if target.EngineHint == "valkey" || target.EngineHint == "redis" {
		// Prefer server-reported engine; config filename is only a hint.
	}
	// ROLE gives authoritative replication role and peers when allowed.
	roleRaw, roleErr := rc.do("ROLE")
	if roleErr != nil {
		var re respError
		if errors.As(roleErr, &re) {
			upper := strings.ToUpper(string(re))
			if strings.Contains(upper, "NOPERM") {
				return ProbeResult{}, &ProbeError{Class: ErrorACLDenied, Code: "role_acl_denied", Message: "read-only role is not permitted"}
			}
			if strings.Contains(upper, "NOAUTH") || strings.Contains(upper, "WRONGPASS") || strings.Contains(upper, "WRONG") {
				return ProbeResult{}, classifyProbeError(roleErr)
			}
		} else {
			return ProbeResult{}, classifyProbeError(roleErr)
		}
	}
	if roleRaw != nil {
		if role, master, replicas, ok := parseRoleReply(roleRaw); ok {
			res.Role = role
			if master != "" {
				res.MasterAddr = master
			}
			if len(replicas) > 0 {
				res.ReplicaAddrs = replicas
			}
		}
	}
	if res.Role == "" {
		switch strings.ToLower(strings.TrimSpace(info["role"])) {
		case "master":
			res.Role = "master"
		case "slave", "replica":
			res.Role = "replica"
		}
	}
	if res.Role == "replica" && res.MasterAddr == "" {
		if host := strings.TrimSpace(info["master_host"]); host != "" {
			if port, err := strconv.Atoi(strings.TrimSpace(info["master_port"])); err == nil && port > 0 {
				res.MasterAddr = joinHostPort(host, port)
			}
		}
	}
	if res.Role == "master" && len(res.ReplicaAddrs) == 0 {
		var replicas []string
		for i := 0; i < 64; i++ {
			raw, ok := info["slave"+strconv.Itoa(i)]
			if !ok {
				break
			}
			ip := infoField(raw, "ip")
			portStr := infoField(raw, "port")
			if ip == "" || portStr == "" {
				continue
			}
			port, err := strconv.Atoi(portStr)
			if err != nil || port <= 0 {
				continue
			}
			replicas = append(replicas, joinHostPort(ip, port))
		}
		res.ReplicaAddrs = replicas
	}
	clusterEnabled := target.ClusterEnabled || strings.TrimSpace(info["cluster_enabled"]) == "1"
	if clusterEnabled {
		ciRaw, err := rc.do("CLUSTER", "INFO")
		if err != nil {
			return ProbeResult{}, classifyProbeError(err)
		}
		if ciStr, ok := ciRaw.(string); ok {
			for k, v := range parseKVLines(ciStr) {
				switch k {
				case "cluster_state", "cluster_slots_assigned", "cluster_slots_ok", "cluster_slots_pfail", "cluster_slots_fail", "cluster_known_nodes", "cluster_size":
					res.ClusterInfo[k] = v
				}
			}
			res.ClusterState = res.ClusterInfo["cluster_state"]
		}
		cnRaw, err := rc.do("CLUSTER", "NODES")
		if err != nil {
			return ProbeResult{}, classifyProbeError(err)
		}
		cnStr, ok := cnRaw.(string)
		if !ok {
			return ProbeResult{}, &ProbeError{Class: ErrorUnsupportedVersion, Code: "invalid_cluster_nodes", Message: "CLUSTER NODES response is not supported"}
		}
		nodes, selfID, ok := parseClusterNodes(cnStr)
		if !ok {
			return ProbeResult{}, &ProbeError{Class: ErrorUnsupportedVersion, Code: "invalid_cluster_nodes", Message: "CLUSTER NODES response is not supported"}
		}
		res.ClusterNodes = nodes
		res.NodeID = selfID
		res.Role = "master"
		for _, n := range nodes {
			if n.NodeID == selfID {
				res.Role = n.Role
				res.Slots = append([]SlotRange(nil), n.Slots...)
				break
			}
		}
	}
	return res, nil
}

func readCredentialFile(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > 4096 {
		return ""
	}
	if info.Mode().Perm()&0o077 != 0 {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
	if len(line) > 1024 {
		return ""
	}
	return line
}

type respError string

func (e respError) Error() string { return string(e) }

type respConn struct {
	conn net.Conn
	r    *bufio.Reader
	w    *bufio.Writer
}

func (rc *respConn) do(args ...string) (any, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "*%d\r\n", len(args))
	for _, a := range args {
		fmt.Fprintf(&b, "$%d\r\n%s\r\n", len(a), a)
	}
	if _, err := rc.w.WriteString(b.String()); err != nil {
		return nil, err
	}
	if err := rc.w.Flush(); err != nil {
		return nil, err
	}
	return readResp(rc.r, 0)
}

func readResp(r *bufio.Reader, depth int) (any, error) {
	if depth > 4 {
		return nil, errors.New("resp nesting too deep")
	}
	line, err := r.ReadString('\n')
	if err != nil {
		return nil, err
	}
	line = strings.TrimRight(line, "\r\n")
	if line == "" {
		return nil, errors.New("empty resp line")
	}
	switch line[0] {
	case '+':
		return line[1:], nil
	case '-':
		return nil, respError(line[1:])
	case ':':
		n, err := strconv.ParseInt(line[1:], 10, 64)
		if err != nil {
			return nil, err
		}
		return n, nil
	case '$':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		if n > 8<<20 {
			return nil, errors.New("resp bulk too large")
		}
		buf := make([]byte, n+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return nil, err
		}
		return string(buf[:n]), nil
	case '*':
		n, err := strconv.Atoi(line[1:])
		if err != nil {
			return nil, err
		}
		if n < 0 {
			return nil, nil
		}
		if n > 1024 {
			return nil, errors.New("resp array too large")
		}
		out := make([]any, 0, n)
		for i := 0; i < n; i++ {
			v, err := readResp(r, depth+1)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	default:
		return nil, errors.New("unsupported resp type")
	}
}

func classifyProbeError(err error) *ProbeError {
	var re respError
	if errors.As(err, &re) {
		upper := strings.ToUpper(string(re))
		switch {
		case strings.Contains(upper, "NOAUTH"), strings.Contains(upper, "WRONGPASS"), strings.Contains(upper, "WRONG"), strings.Contains(upper, "INVALID PASSWORD"):
			return &ProbeError{Class: ErrorAuthFailed, Code: "auth_failed", Message: "engine authentication failed"}
		case strings.Contains(upper, "NOPERM"), strings.Contains(upper, "ACL"):
			return &ProbeError{Class: ErrorACLDenied, Code: "acl_denied", Message: "engine ACL denied read-only probe"}
		case strings.Contains(upper, "UNKNOWN COMMAND"), strings.Contains(upper, "UNSUPPORTED"):
			return &ProbeError{Class: ErrorUnsupportedVersion, Code: "command_unsupported", Message: "engine does not support required command"}
		default:
			return &ProbeError{Class: ErrorUnsupportedVersion, Code: "engine_error", Message: "engine rejected read-only probe"}
		}
	}
	if ne, ok := err.(net.Error); ok {
		if ne.Timeout() {
			return &ProbeError{Class: ErrorUnreachable, Code: "probe_timeout", Message: "engine probe timed out"}
		}
		return &ProbeError{Class: ErrorUnreachable, Code: "connection_failed", Message: "engine is not reachable"}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &ProbeError{Class: ErrorUnreachable, Code: "connection_closed", Message: "engine closed connection"}
	}
	return &ProbeError{Class: ErrorUnreachable, Code: "probe_failed", Message: "engine probe failed"}
}

func parseInfoWhitelist(raw string) map[string]string {
	out := map[string]string{}
	allowed := map[string]bool{
		"redis_version": true, "valkey_version": true, "server_name": true,
		"role": true, "master_host": true, "master_port": true, "connected_slaves": true,
		"cluster_enabled": true, "cluster_my_epoch": true, "run_id": true,
		"config_file": true, "tcp_port": true,
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		key := strings.ToLower(line[:idx])
		if allowed[key] || strings.HasPrefix(key, "slave") {
			if len(strings.TrimSpace(line[idx+1:])) <= 512 {
				out[key] = strings.TrimSpace(line[idx+1:])
			}
		}
	}
	return out
}

func parseKVLines(raw string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		if len(k) <= 64 && len(v) <= 256 {
			out[k] = v
		}
	}
	return out
}

func infoField(raw, key string) string {
	for _, part := range strings.Split(raw, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) == 2 && kv[0] == key {
			return kv[1]
		}
	}
	return ""
}

func parseRoleReply(raw any) (role, master string, replicas []string, ok bool) {
	arr, isArr := raw.([]any)
	if !isArr || len(arr) == 0 {
		return "", "", nil, false
	}
	first, isStr := arr[0].(string)
	if !isStr {
		return "", "", nil, false
	}
	switch strings.ToLower(first) {
	case "master":
		for _, item := range arr[1:] {
			peer, ok := item.([]any)
			if !ok || len(peer) < 2 {
				continue
			}
			ip, _ := peer[0].(string)
			port, _ := peer[1].(int64)
			if ip != "" && port > 0 {
				replicas = append(replicas, joinHostPort(ip, int(port)))
			}
		}
		return "master", "", replicas, true
	case "slave", "replica":
		if len(arr) >= 3 {
			ip, _ := arr[1].(string)
			port, _ := arr[2].(int64)
			if ip != "" && port > 0 {
				master = joinHostPort(ip, int(port))
			}
		}
		return "replica", master, nil, true
	default:
		return "", "", nil, false
	}
}

func parseClusterNodes(raw string) ([]ClusterNode, string, bool) {
	var nodes []ClusterNode
	self := ""
	anyLine := false
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 8 {
			return nil, "", false
		}
		anyLine = true
		node := ClusterNode{NodeID: parts[0], Addr: normalizeClusterAddr(parts[1]), MasterID: parts[3], LinkState: parts[7]}
		if node.MasterID == "-" {
			node.MasterID = ""
		}
		flags := strings.Split(parts[2], ",")
		isMaster := false
		for _, f := range flags {
			if f == "myself" {
				self = node.NodeID
			}
			if f == "master" {
				isMaster = true
			}
		}
		if isMaster {
			node.Role = "master"
		} else {
			node.Role = "replica"
		}
		for _, tok := range parts[8:] {
			if strings.HasPrefix(tok, "[") {
				if strings.Contains(tok, "->-") || strings.Contains(tok, "->") {
					node.Migrating = true
				}
				if sr, ok := parseSlotToken(strings.Trim(tok, "[]")); ok {
					node.Slots = append(node.Slots, sr)
				}
				continue
			}
			if sr, ok := parseSlotToken(tok); ok {
				node.Slots = append(node.Slots, sr)
			}
		}
		nodes = append(nodes, node)
	}
	if !anyLine {
		return nil, "", false
	}
	sortClusterNodes(nodes)
	return nodes, self, true
}

func parseSlotToken(tok string) (SlotRange, bool) {
	if i := strings.IndexAny(tok, "-"); i > 0 {
		a, err1 := strconv.Atoi(tok[:i])
		b, err2 := strconv.Atoi(tok[i+1:])
		if err1 == nil && err2 == nil && a >= 0 && b <= 16383 && a <= b {
			return SlotRange{Start: a, End: b}, true
		}
		return SlotRange{}, false
	}
	if n, err := strconv.Atoi(tok); err == nil && n >= 0 && n <= 16383 {
		return SlotRange{Start: n, End: n}, true
	}
	return SlotRange{}, false
}

func normalizeClusterAddr(raw string) string {
	addr := raw
	if i := strings.Index(addr, "@"); i >= 0 {
		addr = addr[:i]
	}
	if i := strings.Index(addr, ","); i >= 0 {
		addr = addr[:i]
	}
	// Redis may report ":port" for unknown ip or host:port; keep as-is except
	// stripping empty host marker.
	if strings.HasPrefix(addr, ":") {
		return addr
	}
	return addr
}

func sortClusterNodes(nodes []ClusterNode) {
	for i := 1; i < len(nodes); i++ {
		for j := i; j > 0 && nodes[j].NodeID < nodes[j-1].NodeID; j-- {
			nodes[j], nodes[j-1] = nodes[j-1], nodes[j]
		}
	}
}
