import type { AuditEventList, Candidate, ClusterDetail, ClusterSummary, Host, IDC, RunDetail } from '../../src/api/schema';
import { isNonemptyString, isRecord, isUuid } from '../../src/api/validation';

export type FixtureReader = <Data>(path: string, query?: Record<string, string>) => Promise<Data>;

export function loopbackBaseURL(value: string | undefined): string {
  const invalid = 'E2E_BASE_URL 必须明确指定本机回环 HTTP(S) 源';
  let url: URL;
  try {
    url = new URL(value?.trim() ?? '');
  } catch {
    throw new Error(invalid);
  }
  if (!['http:', 'https:'].includes(url.protocol) ||
    !['127.0.0.1', '[::1]', 'localhost'].includes(url.hostname) ||
    url.username || url.password || url.pathname !== '/' || url.search || url.hash) {
    throw new Error(invalid);
  }
  return url.origin;
}

function field(input: unknown, key: string): unknown {
  return isRecord(input) ? input[key] : undefined;
}

function text(input: unknown, key: string): string {
  const value = field(input, key);
  if (!isNonemptyString(value)) throw new Error(`夹具清单缺少有效的 ${key}`);
  return value.trim();
}

function uuid(value: unknown, label: string): string {
  if (!isUuid(value)) throw new Error(`${label} 缺少来自隔离夹具的有效 UUID`);
  return value;
}

function exactlyOne<Item>(items: Item[], match: (item: Item) => boolean, label: string): Item {
  const matches = items.filter(match);
  if (matches.length !== 1) throw new Error(`${label} 必须唯一匹配隔离夹具，当前匹配 ${matches.length} 项`);
  return matches[0]!;
}

async function pages<Item>(read: FixtureReader, path: string, query: Record<string, string> = {}) {
  const items: Item[] = [];
  const seen = new Set<string>();
  let cursor: string | null = null;
  do {
    const page: { items: Item[]; next_cursor: string | null } = await read(path, {
      ...query, limit: '100', ...(cursor ? { cursor } : {}),
    });
    if (!Array.isArray(page.items)) throw new Error(`${path} 预检未返回列表`);
    items.push(...page.items);
    cursor = page.next_cursor;
    if (cursor !== null && (!isNonemptyString(cursor) || seen.has(cursor) || seen.size >= 100)) {
      throw new Error(`${path} 预检分页游标无效或超过上限`);
    }
    if (cursor) seen.add(cursor);
  } while (cursor);
  return items;
}

export async function resolveFixtures(manifest: unknown, read: FixtureReader, allowMutation: boolean) {
  const idcName = text(manifest, 'idcName');
  const idc = exactlyOne(await pages<IDC>(read, '/idcs'), (item) => item.name === idcName, 'idcName');
  const idcId = uuid(idc.id, 'IDC');
  const clusters = await pages<ClusterSummary>(read, '/clusters', { idc_id: idcId });
  const clusterFor = async (key: string) => {
    const name = text(manifest, key);
    const cluster = exactlyOne(clusters, (item) => item.name === name && item.idc_id === idcId, key);
    return read<ClusterDetail>(`/clusters/${uuid(cluster.id, key)}`);
  };
  const shared = await clusterFor('sharedClusterName');
  const conflict = await clusterFor('conflictClusterName');
  if (conflict.status !== 'active' || !conflict.instances.some((item) => item.management_state === 'isolated')) {
    throw new Error('conflictClusterName 须指向存在隔离实例的活跃集群');
  }
  const proxyName = text(manifest, 'conflictProxyGroupName');
  const proxy = exactlyOne(conflict.proxies, (item) => item.name === proxyName && item.status === 'active', 'conflictProxyGroupName');
  const receipts = field(manifest, 'runs');
  const runReceipt = async (key: string) => {
    const id = uuid(field(receipts, key), `runs.${key}`);
    const detail = await read<RunDetail>(`/runs/${id}`);
    if (detail.run?.id !== id) throw new Error(`runs.${key} 回执与运行详情不匹配`);
    return detail.run;
  };
  const run = await runReceipt('detail');
  const unknown = await runReceipt('unknown');
  const partial = await runReceipt('partial');
  if (unknown.state !== 'needs_review') throw new Error('runs.unknown 必须为 needs_review');
  if (partial.state !== 'partial' || !partial.discovery_finalized_at) {
    throw new Error('runs.partial 必须为 partial 且已生成候选');
  }
  if (!(await pages<Candidate>(read, '/candidates', { run_id: partial.id })).length) {
    throw new Error('runs.partial 必须有可见候选');
  }
  const candidateFor = async (key: string) => {
    const selector = field(field(manifest, 'candidates'), key);
    const runId = uuid(field(selector, 'runId'), `candidates.${key}.runId`);
    const name = text(selector, 'name');
    const items = await pages<Candidate>(read, '/candidates', { run_id: runId });
    return exactlyOne(items, (item) => item.name_suggest === name && item.primary_idc_id === idcId, `candidates.${key}`);
  };
  const valid = await candidateFor('valid');
  const expired = await candidateFor('expired');
  function checkReview(candidate: Candidate, expiredExpected: boolean, label: string) {
    const deadline = Date.parse(candidate.expires_at ?? candidate.review_expires_at ?? '');
    if (candidate.status !== 'reviewed' || candidate.review_status !== 'passed' || !Number.isFinite(deadline) ||
      (deadline <= Date.now()) !== expiredExpected) throw new Error(`${label} 夹具复核状态或有效期不符`);
  }
  checkReview(valid, false, 'candidates.valid');
  checkReview(expired, true, 'candidates.expired');

  const audit = text(manifest, 'auditRequestId');
  const audits = await read<AuditEventList>('/audit-events', { request_id: audit });
  if (!audits.items.some((item) => item.request_id === audit)) throw new Error('auditRequestId 对应的审计不可见');
  const environment: Record<string, string> = {
    E2E_CLUSTER_ID: uuid(shared.id, 'sharedClusterName'),
    E2E_CONFLICT_CLUSTER_ID: uuid(conflict.id, 'conflictClusterName'),
    E2E_CONFLICT_PROXY_GROUP_ID: uuid(proxy.id, 'conflictProxyGroupName'),
    E2E_RUN_ID: run.id,
    E2E_UNKNOWN_RUN_ID: unknown.id,
    E2E_PARTIAL_RUN_ID: partial.id,
    E2E_CANDIDATE_ID: uuid(valid.id, 'candidates.valid'),
    E2E_EXPIRED_CANDIDATE_ID: uuid(expired.id, 'candidates.expired'),
    E2E_AUDIT_REQUEST_ID: audit,
  };
  if (!allowMutation) return environment;

  const hostName = text(manifest, 'discoveryHostName');
  const host = exactlyOne(await pages<Host>(read, '/hosts', { idc_id: idcId }),
    (item) => item.name === hostName && item.idc_id === idcId, 'discoveryHostName');
  if (host.status !== 'approved' || !host.connection.online) throw new Error('discoveryHostName 必须为已批准且在线的 Minion 主机');
  const recheck = await candidateFor('recheck');
  const standalone = await candidateFor('standalone');
  const detachable = await clusterFor('detachableClusterName');
  if (detachable.status !== 'active' || detachable.instances.some((item) => item.management_state === 'isolated') ||
    detachable.proxies.some((group) => group.instances.some((item) => item.management_state === 'isolated'))) {
    throw new Error('detachableClusterName 必须为无隔离实例的活跃集群');
  }
  checkReview(standalone, false, 'candidates.standalone');
  if (standalone.topology !== 'standalone' || standalone.members.length !== 1 ||
    !standalone.members[0]?.observed || standalone.members[0].completeness !== 'complete' ||
    standalone.missing_members.length || standalone.conflicts.some((item) => item.blocking)) {
    throw new Error('candidates.standalone 须为无阻断的单机候选');
  }
  if (recheck.status === 'confirmed' || recheck.review_status === 'pending' || [valid.id, expired.id, standalone.id].includes(recheck.id)) {
    throw new Error('candidates.recheck 须为可重扫且独立的候选');
  }
  return {
    ...environment,
    E2E_IDC_ID: idcId,
    E2E_HOST_ID: uuid(host.id, 'discoveryHostName'),
    E2E_HOST_NAME_PREFIX: text(manifest, 'hostNamePrefix'),
    E2E_RECHECK_CANDIDATE_ID: uuid(recheck.id, 'candidates.recheck'),
    E2E_STANDALONE_CANDIDATE_ID: uuid(standalone.id, 'candidates.standalone'),
    E2E_STANDALONE_CLUSTER_NAME_PREFIX: text(manifest, 'standaloneClusterNamePrefix'),
    E2E_DETACHABLE_CLUSTER_ID: uuid(detachable.id, 'detachableClusterName'),
  };
}
