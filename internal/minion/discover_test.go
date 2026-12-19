package minion

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeProber struct {
	fn    func(ctx context.Context, target ProbeTarget) (ProbeResult, error)
	calls []ProbeTarget
}

func (f *fakeProber) Probe(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
	f.calls = append(f.calls, target)
	return f.fn(ctx, target)
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func fixedClock(at time.Time) func() time.Time { return func() time.Time { return at } }

func TestDiscoverMultiVersionRedactionAndEvidence(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "redis-a.conf"), ""+
		"port 6379\n"+
		"bind 127.0.0.1\n"+
		"dir /var/lib/redis/a\n"+
		"requirepass supersecret-value\n"+
		"masterauth another-secret\n"+
		"unknown-directive secret-value-should-not-leak\n"+
		"include extra.conf\n")
	writeFile(t, filepath.Join(root, "extra.conf"), "cluster-enabled yes\ncluster-announce-ip 10.0.0.5\n")
	writeFile(t, filepath.Join(root, "valkey-b.conf"), "port 6380\nbind 127.0.0.1\ncluster-enabled yes\ndir /data/valkey\n")
	writeFile(t, filepath.Join(root, "proc", "4242", "cmdline"), strings.Join([]string{"/usr/bin/redis-server", filepath.Join(root, "redis-a.conf")}, "\x00")+"\x00")
	writeFile(t, filepath.Join(root, "proc", "sys", "kernel", "random", "boot_id"), "10000000-0000-4000-8000-000000000001\n")
	writeFile(t, filepath.Join(root, "proc", "4242", "stat"), "4242 (redis-server) S 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 987654 0 0\n")

	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	prober := &fakeProber{fn: func(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
		switch target.Port {
		case 6379:
			return ProbeResult{Engine: "redis", Version: "7.2.4", Role: "master", ClusterName: "", ClusterState: ""}, nil
		case 6380:
			return ProbeResult{
				Engine: "valkey", Version: "8.0.1", Role: "master", NodeID: "node-b",
				ClusterState: "ok",
				ClusterNodes: []ClusterNode{
					{NodeID: "node-b", Addr: "10.0.0.5:6380", Role: "master", LinkState: "connected", Slots: []SlotRange{{Start: 0, End: 16383}}},
				},
				Slots:       []SlotRange{{Start: 0, End: 16383}},
				ClusterInfo: map[string]string{"cluster_state": "ok", "cluster_slots_assigned": "16384"},
			}, nil
		default:
			t.Fatalf("unexpected probe target %+v", target)
			return ProbeResult{}, nil
		}
	}}
	d := &Discoverer{Prober: prober, Clock: fixedClock(now)}
	obs, err := d.Discover(context.Background(), []string{root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	if len(obs) != 2 {
		t.Fatalf("observations = %d, want 2: %+v", len(obs), obs)
	}
	// Sorted by endpoint: 127.0.0.1:6379 then 127.0.0.1:6380.
	redisObs, valkeyObs := obs[0], obs[1]
	if redisObs.Engine != "redis" || redisObs.Version != "7.2.4" || redisObs.Port != 6379 || redisObs.DataDir != "/var/lib/redis/a" || redisObs.Role != "master" {
		t.Fatalf("redis observation = %+v", redisObs)
	}
	if !redisObs.ClusterEnabled || redisObs.AdvertiseAddr != "10.0.0.5" {
		t.Fatalf("redis cluster include not merged: %+v", redisObs)
	}
	if valkeyObs.Engine != "valkey" || valkeyObs.Version != "8.0.1" || valkeyObs.NodeID != "node-b" || valkeyObs.ClusterState != "ok" {
		t.Fatalf("valkey observation = %+v", valkeyObs)
	}
	if len(valkeyObs.ClusterNodes) != 1 || len(valkeyObs.Slots) != 1 || valkeyObs.Slots[0].End != 16383 {
		t.Fatalf("valkey cluster evidence = %+v", valkeyObs)
	}
	if len(redisObs.Processes) != 1 || redisObs.Processes[0].PID != 4242 || redisObs.Processes[0].Exe != "redis-server" {
		t.Fatalf("process evidence = %+v", redisObs.Processes)
	}
	if redisObs.Processes[0].StartTime != "987654" || redisObs.ProcessStartTime != "boot:10000000-0000-4000-8000-000000000001:4242:987654" {
		t.Fatalf("process start identity = proc %+v obs %q", redisObs.Processes, redisObs.ProcessStartTime)
	}
	if redisObs.Evidence["version"].Source != "probe" || redisObs.Evidence["port"].Source == "" {
		t.Fatalf("evidence = %+v", redisObs.Evidence)
	}
	if !containsString(redisObs.UnrecognizedKeys, "unknown-directive") {
		t.Fatalf("unrecognized keys = %v", redisObs.UnrecognizedKeys)
	}
	if redisObs.Completeness != CompletenessComplete || len(redisObs.Issues) != 0 {
		t.Fatalf("redis completeness = %s issues=%v", redisObs.Completeness, redisObs.Issues)
	}
	raw, _ := json.Marshal(obs)
	for _, secret := range []string{"supersecret-value", "another-secret", "secret-value-should-not-leak", "requirepass", "masterauth"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("observation JSON leaked %q: %s", secret, raw)
		}
	}
	if !redisObs.ObservedAt.Equal(now) || len(redisObs.Fingerprint) != 64 {
		t.Fatalf("observed_at/fingerprint = %v %q", redisObs.ObservedAt, redisObs.Fingerprint)
	}
	if ObservationFingerprint(redisObs) != redisObs.Fingerprint {
		t.Fatalf("fingerprint mismatch")
	}
}

func TestDiscoverIncludeCycleOutsideRootAndMissing(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "secret.conf"), "port 7000\n")
	writeFile(t, filepath.Join(root, "cycle-a.conf"), "port 7001\ninclude cycle-b.conf\n")
	writeFile(t, filepath.Join(root, "cycle-b.conf"), "include cycle-a.conf\n")
	writeFile(t, filepath.Join(root, "escape.conf"), "port 7002\ninclude "+filepath.Join(outside, "secret.conf")+"\n")
	writeFile(t, filepath.Join(root, "missing.conf"), "port 7003\ninclude not-there.conf\n")

	prober := &fakeProber{fn: func(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
		return ProbeResult{Engine: "redis", Version: "7.0.0", Role: "master"}, nil
	}}
	obs, err := (&Discoverer{Prober: prober, Clock: fixedClock(time.Now())}).Discover(context.Background(), []string{root})
	if err != nil {
		t.Fatalf("discover: %v", err)
	}
	byPort := map[int]Observation{}
	for _, o := range obs {
		byPort[o.Port] = o
	}
	if o := byPort[7001]; o.Completeness != CompletenessIncomplete || !containsString(o.Issues, "include_cycle") {
		t.Fatalf("cycle observation = %+v", o)
	}
	if o := byPort[7002]; o.Completeness != CompletenessIncomplete || !containsString(o.Issues, "include_outside_root") {
		t.Fatalf("outside-root observation = %+v", o)
	}
	if o := byPort[7003]; o.Completeness != CompletenessIncomplete || !containsString(o.Issues, "include_missing") {
		t.Fatalf("missing-include observation = %+v", o)
	}
	// The outside file must never be discovered as a root entry.
	for _, o := range obs {
		if o.Port == 7000 {
			t.Fatalf("outside config leaked into observations: %+v", o)
		}
	}
	// Incomplete configs are never reported as complete.
	for _, o := range obs {
		if o.Completeness == CompletenessComplete {
			t.Fatalf("incomplete config treated as complete: %+v", o)
		}
	}
}

func TestDiscoverFiveErrorClasses(t *testing.T) {
	t.Run("unreachable", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "redis.conf"), "port 6381\n")
		prober := &fakeProber{fn: func(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
			return ProbeResult{}, &ProbeError{Class: ErrorUnreachable, Code: "connection_refused", Message: "engine is not reachable"}
		}}
		obs, err := (&Discoverer{Prober: prober, Clock: fixedClock(time.Now())}).Discover(context.Background(), []string{root})
		if err != nil || len(obs) != 1 || obs[0].ErrorClass != ErrorUnreachable || obs[0].Completeness != CompletenessIncomplete {
			t.Fatalf("unreachable = %+v err=%v", obs, err)
		}
	})
	t.Run("auth_failed", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "redis.conf"), "port 6382\n")
		prober := &fakeProber{fn: func(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
			return ProbeResult{}, &ProbeError{Class: ErrorAuthFailed, Code: "auth_failed", Message: "engine authentication failed"}
		}}
		obs, _ := (&Discoverer{Prober: prober, Clock: fixedClock(time.Now())}).Discover(context.Background(), []string{root})
		if len(obs) != 1 || obs[0].ErrorClass != ErrorAuthFailed {
			t.Fatalf("auth failed = %+v", obs)
		}
	})
	t.Run("acl_denied", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "redis.conf"), "port 6383\n")
		prober := &fakeProber{fn: func(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
			return ProbeResult{}, &ProbeError{Class: ErrorACLDenied, Code: "role_acl_denied", Message: "read-only role is not permitted"}
		}}
		obs, _ := (&Discoverer{Prober: prober, Clock: fixedClock(time.Now())}).Discover(context.Background(), []string{root})
		if len(obs) != 1 || obs[0].ErrorClass != ErrorACLDenied {
			t.Fatalf("acl denied = %+v", obs)
		}
	})
	t.Run("unsupported_version", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "redis.conf"), "port 6384\n")
		prober := &fakeProber{fn: func(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
			return ProbeResult{Engine: "redis", Version: "4.0.14", Role: "master"}, nil
		}}
		obs, _ := (&Discoverer{Prober: prober, Clock: fixedClock(time.Now())}).Discover(context.Background(), []string{root})
		if len(obs) != 1 || obs[0].ErrorClass != ErrorUnsupportedVersion || obs[0].Completeness != CompletenessIncomplete {
			t.Fatalf("unsupported version = %+v", obs)
		}
	})
	t.Run("address_ambiguous", func(t *testing.T) {
		root := t.TempDir()
		writeFile(t, filepath.Join(root, "redis-a.conf"), "port 6385\nbind 127.0.0.1\n")
		writeFile(t, filepath.Join(root, "redis-b.conf"), "port 6385\nbind 127.0.0.1\n")
		prober := &fakeProber{fn: func(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
			return ProbeResult{Engine: "redis", Version: "7.0.0", Role: "master"}, nil
		}}
		obs, err := (&Discoverer{Prober: prober, Clock: fixedClock(time.Now())}).Discover(context.Background(), []string{root})
		if err != nil || len(obs) != 2 {
			t.Fatalf("ambiguous = %+v err=%v", obs, err)
		}
		for _, o := range obs {
			if o.ErrorClass != ErrorAddressAmbiguous || o.Completeness != CompletenessIncomplete {
				t.Fatalf("ambiguous observation = %+v", o)
			}
		}
	})
}

func TestDiscoverRootValidationAndProxySeeds(t *testing.T) {
	if _, err := Discover(context.Background(), nil); err == nil {
		t.Fatalf("empty roots accepted")
	}
	if _, err := Discover(context.Background(), []string{filepath.Join(t.TempDir(), "missing")}); err == nil {
		t.Fatalf("missing root accepted")
	}
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "valkey-proxy.conf"), "port 8080\nbind 127.0.0.1\nproxy-backend 127.0.0.1:6379\nproxy-backend 127.0.0.1:6380\n")
	prober := &fakeProber{fn: func(ctx context.Context, target ProbeTarget) (ProbeResult, error) {
		if target.EngineHint != "valkey-proxy" || len(target.ProxyBackends) != 2 {
			t.Fatalf("proxy target = %+v", target)
		}
		return ProbeResult{Engine: "valkey-proxy", Version: "1.0.0", Role: "proxy", ProxyBackends: target.ProxyBackends}, nil
	}}
	obs, err := (&Discoverer{Prober: prober, Clock: fixedClock(time.Now())}).Discover(context.Background(), []string{root})
	if err != nil || len(obs) != 1 {
		t.Fatalf("proxy discover = %+v err=%v", obs, err)
	}
	if obs[0].Engine != "valkey-proxy" || obs[0].Role != "proxy" || len(obs[0].ProxyBackends) != 2 {
		t.Fatalf("proxy observation = %+v", obs[0])
	}
}

func TestClassifyProbeError(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{respError("NOAUTH Authentication required"), ErrorAuthFailed},
		{respError("WRONGPASS invalid username-password pair"), ErrorAuthFailed},
		{respError("NOPERM this user has no permissions to run the 'role' command"), ErrorACLDenied},
		{respError("ERR unknown command 'CLUSTER'"), ErrorUnsupportedVersion},
		{respError("ERR something else"), ErrorUnsupportedVersion},
	}
	for _, tc := range cases {
		if pe := classifyProbeError(tc.err); pe.Class != tc.want {
			t.Errorf("classify %q = %s, want %s", tc.err, pe.Class, tc.want)
		}
	}
}

func TestReadProcStartTimeMalformedAndMissing(t *testing.T) {
	root := t.TempDir()
	cases := map[string]string{
		"missing":   filepath.Join(root, "missing"),
		"empty":     "",
		"noparen":   "4242 redis-server S 1 2 3\n",
		"short":     "4242 (redis) S 1 2 3\n",
		"malformed": "4242 (redis) S 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 abc 0 0\n",
		"parens":    "4242 (redis) (x) S 1 1 1 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 12345 0 0\n",
	}
	for name, content := range cases {
		path := filepath.Join(root, name+".stat")
		if content != "" {
			writeFile(t, path, content)
		}
		got := readProcStartTime(path)
		if name == "parens" {
			if got != "12345" {
				t.Fatalf("%s: got %q, want 12345", name, got)
			}
			continue
		}
		if got != "" {
			t.Fatalf("%s: got %q, want empty", name, got)
		}
	}
}
