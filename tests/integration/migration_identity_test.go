package integration

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"dux/internal/domain/access"
	"dux/internal/store"
)

func TestNodeMigrationRequiresDestinationOnboarding(t *testing.T) {
	runForTargets(t, func(t *testing.T, target databaseTarget) {
		for _, scenario := range []string{"same-idc", "cross-idc"} {
			t.Run(scenario, func(t *testing.T) {
				env := newDiscoveryEnv(t, target)
				ctx := context.Background()
				identity := map[string]any{"node_id": "stable-migrated-node"}
				oldCluster, oldID, oldHost := confirmStandaloneForBE07(t, env, env.admin, env.idcA, "migration-source", "10.0.80.1", 6379, "redis", "master", "/data/source", identity)
				_, _ = seedAccount(t, env.db, env.driver, "source-dba", "source-pass-1", access.RoleDBA, []store.GrantScope{
					{Action: access.ActionInstanceReconcile, TargetID: oldID},
					{Action: access.ActionInstanceReconcile, TargetID: oldHost},
					{Action: access.ActionInstanceReconcile, TargetID: oldCluster},
				})
				sourceDBA := newAPIClient(t, env.server.URL)
				sourceDBA.login(t, "source-dba", "source-pass-1")
				destIDC := env.idcA
				if scenario == "cross-idc" {
					destIDC = env.idcB
				}
				env.advance(time.Second)
				destCluster, destID, destHost := confirmStandaloneForBE07(t, env, env.admin, destIDC, "migration-destination", "10.0.80.2", 6380, "redis", "master", "/data/destination", identity)
				if destID == oldID || destCluster == oldCluster || destHost == oldHost {
					t.Fatal("destination inherited source identity or placement")
				}
				source, err := store.GetInstance(ctx, env.db, env.driver, oldID)
				if err != nil || source.ManagementState != store.InstanceStateIsolated || source.BindingVersion != 2 ||
					source.IsolationReason != "cross_host_migration" || source.IsolationObservation != "{}" ||
					source.HostID != oldHost || source.IDCID != env.idcA || source.ClusterID != oldCluster {
					t.Fatalf("isolated source = %+v err=%v", source, err)
				}
				dest, err := store.GetInstance(ctx, env.db, env.driver, destID)
				if err != nil || dest.ManagementState != store.InstanceStateActive || dest.BindingVersion != 1 ||
					dest.HostID != destHost || dest.IDCID != destIDC || dest.ClusterID != destCluster {
					t.Fatalf("independently onboarded destination = %+v err=%v", dest, err)
				}
				history, err := store.ListBindingHistoryByInstance(ctx, env.db, env.driver, oldID)
				if err != nil {
					t.Fatalf("source binding history: %v", err)
				}
				isolationCount := 0
				for _, event := range history {
					if event.Action != "isolate" {
						continue
					}
					isolationCount++
					if event.ObservationJSON != "{}" {
						t.Fatal("source binding history discloses destination evidence")
					}
				}
				if isolationCount != 1 {
					t.Fatalf("source isolation count = %d, want 1", isolationCount)
				}
				if scenario == "cross-idc" {
					_, _ = seedAccount(t, env.db, env.driver, "dest-dba", "destination-pass", access.RoleDBA, []store.GrantScope{{Action: "*", IDCID: destIDC}})
					destDBA := newAPIClient(t, env.server.URL)
					destDBA.login(t, "dest-dba", "destination-pass")
					status, obj, _ := destDBA.do(t, http.MethodGet, "/api/v1/clusters/"+oldCluster, nil, nil)
					if status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
						t.Fatalf("destination scope read source cluster: %d %#v", status, obj)
					}
				}
				for i, client := range []*apiClient{sourceDBA, env.admin} {
					for _, decision := range []string{"same_instance", "replacement"} {
						key := scenario + "-" + decision + "-" + strconv.Itoa(i)
						status, obj, raw := client.do(t, http.MethodPost, "/api/v1/instances/"+oldID+"/reconcile", map[string]any{"decision": decision, "version": 2}, map[string]string{"Idempotency-Key": key})
						if status != http.StatusConflict || errorCode(t, obj) != "MIGRATION_REQUIRES_ONBOARDING" || strings.Contains(string(raw), destHost) || strings.Contains(string(raw), destCluster) {
							t.Fatalf("migration reconcile = %d %s", status, raw)
						}
					}
				}
				status, obj := reconcileCall(t, sourceDBA, destID, "source-grant-on-destination", map[string]any{"decision": "same_instance", "version": 1})
				if status != http.StatusNotFound || errorCode(t, obj) != "NOT_FOUND" {
					t.Fatalf("source grant applied to destination: %d %#v", status, obj)
				}
				if countRows(t, env, `SELECT COUNT(*) FROM instance WHERE cluster_id = ?`, oldCluster) != 1 ||
					countRows(t, env, `SELECT COUNT(*) FROM instance WHERE id = ? AND management_state = 'isolated' AND binding_version = 2`, oldID) != 1 ||
					countRows(t, env, `SELECT COUNT(*) FROM endpoint_binding WHERE host_id = ? AND owner_id = ? AND status = 'active'`, oldHost, oldID) != 1 ||
					countRows(t, env, `SELECT COUNT(*) FROM port_claim WHERE host_id = ? AND port = ? AND owner_id = ?`, destHost, 6380, destID) != 1 {
					t.Fatal("rejected reconcile changed instances or endpoint bindings")
				}
			})
		}
	})
}
