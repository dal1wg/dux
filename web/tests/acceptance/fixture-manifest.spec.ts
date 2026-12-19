import { describe, expect, it, vi } from 'vitest';
import { CANDIDATES, CLUSTER_A, CLUSTER_CONFLICT, HOSTS, IDCS, IDS, RUNS } from '@/mocks/fixtures';
import { loopbackBaseURL, resolveFixtures, type FixtureReader } from '../e2e/fixtureManifest';

function fixtureCatalog(duplicate = false) {
  const idc = IDCS.find((item) => item.id === IDS.idc1)!;
  const partial = RUNS[IDS.runDiscoveryPartial]!;
  const source = CANDIDATES.find((item) => item.id === IDS.candReplica)!;
  const valid = { ...source, expires_at: new Date(Date.now() + 60_000).toISOString() };
  const expired = { ...source, id: IDS.candStandalone, name_suggest: 'expired-fixture', expires_at: '2000-01-01T00:00:00Z' };
  const standalone = {
    ...CANDIDATES.find((item) => item.id === IDS.candStandalone)!,
    id: '30000000-0000-4000-8000-000000000301', name_suggest: 'standalone-fixture', expires_at: valid.expires_at,
  };
  const recheck = { ...valid, id: '30000000-0000-4000-8000-000000000302', name_suggest: 'recheck-fixture' };
  const host = HOSTS.find((item) => item.id === IDS.hostOnline)!;
  const audit = 'req-fixture-01';
  const manifest = {
    idcName: idc.name,
    sharedClusterName: CLUSTER_A.name,
    conflictClusterName: CLUSTER_CONFLICT.name,
    conflictProxyGroupName: CLUSTER_CONFLICT.proxies[0]!.name,
    auditRequestId: audit,
    discoveryHostName: host.name,
    hostNamePrefix: 'isolation-host',
    standaloneClusterNamePrefix: 'isolation-cluster',
    detachableClusterName: CLUSTER_A.name,
    runs: { detail: IDS.runDiscoveryDone, unknown: IDS.runDiscoveryReview, partial: IDS.runDiscoveryPartial },
    candidates: {
      valid: { runId: source.run_id, name: valid.name_suggest },
      expired: { runId: source.run_id, name: expired.name_suggest },
      standalone: { runId: source.run_id, name: standalone.name_suggest },
      recheck: { runId: source.run_id, name: recheck.name_suggest },
    },
  };
  const read = vi.fn(async (path: string, query?: Record<string, string>) => {
    switch (path) {
      case '/idcs':
        return query?.cursor ? { items: [idc], next_cursor: null } : { items: [IDCS[1]], next_cursor: 'page-2' };
      case '/clusters':
        return { items: [CLUSTER_A, CLUSTER_CONFLICT, ...(duplicate ? [CLUSTER_A] : [])], next_cursor: null };
      case `/clusters/${CLUSTER_A.id}`: return CLUSTER_A;
      case `/clusters/${CLUSTER_CONFLICT.id}`: return CLUSTER_CONFLICT;
      case `/runs/${IDS.runDiscoveryDone}`: return RUNS[IDS.runDiscoveryDone];
      case `/runs/${IDS.runDiscoveryReview}`: return RUNS[IDS.runDiscoveryReview];
      case `/runs/${IDS.runDiscoveryPartial}`: return partial;
      case '/candidates': return { items: [valid, expired, recheck, standalone], next_cursor: null };
      case '/audit-events': return { items: [{ request_id: audit }] };
      case '/hosts': return { items: [host], next_cursor: null };
      default: throw new Error(`意外读取 ${path}`);
    }
  });
  return { manifest, read, reader: read as FixtureReader };
}

describe('隔离联调夹具预检', () => {
  it('精确按名称与实际运行回执解析，读取跨页夹具，只读配置不解析写入目标', async () => {
    const { manifest, read, reader } = fixtureCatalog();
    const result = await resolveFixtures(manifest, reader, false);
    expect(result).toMatchObject({
      E2E_CLUSTER_ID: IDS.clusterA,
      E2E_CONFLICT_CLUSTER_ID: IDS.clusterConflict,
      E2E_UNKNOWN_RUN_ID: IDS.runDiscoveryReview,
      E2E_PARTIAL_RUN_ID: IDS.runDiscoveryPartial,
      E2E_EXPIRED_CANDIDATE_ID: IDS.candStandalone,
    });
    expect(result).not.toHaveProperty('E2E_HOST_ID');
    expect(read).toHaveBeenCalledWith('/idcs', { limit: '100', cursor: 'page-2' });
    expect(read.mock.calls.every(([path]) => path !== '/hosts')).toBe(true);
  });

  it('拒绝同名目标、错误运行状态和非回环地址', async () => {
    const duplicate = fixtureCatalog(true);
    await expect(resolveFixtures(duplicate.manifest, duplicate.reader, false)).rejects.toThrow('必须唯一匹配');
    const { manifest, reader } = fixtureCatalog();
    const wrongState = { ...manifest, runs: { ...manifest.runs, unknown: IDS.runDiscoveryDone } };
    await expect(resolveFixtures(wrongState, reader, false)).rejects.toThrow('needs_review');
    expect(loopbackBaseURL('http://127.0.0.1:5173')).toBe('http://127.0.0.1:5173');
    expect(() => loopbackBaseURL('https://localhost.example.invalid')).toThrow('回环');
  });

  it('显式允许变更后解析隔离主机和不同候选，拒绝共用重扫与确认快照', async () => {
    const { manifest, reader } = fixtureCatalog();
    const fixtures = await resolveFixtures(manifest, reader, true);
    expect(fixtures).toMatchObject({ E2E_IDC_ID: IDS.idc1, E2E_HOST_ID: IDS.hostOnline, E2E_DETACHABLE_CLUSTER_ID: IDS.clusterA });
    expect(fixtures.E2E_RECHECK_CANDIDATE_ID).not.toBe(fixtures.E2E_STANDALONE_CANDIDATE_ID);
    const reused = { ...manifest, candidates: { ...manifest.candidates, recheck: manifest.candidates.standalone } };
    await expect(resolveFixtures(reused, reader, true)).rejects.toThrow('独立');
  });
});
