import { http, HttpResponse } from 'msw';
import type {
  AuditEvent,
  Candidate,
  CandidateMember,
  Certificate,
  ClusterDetail,
  ClusterInstance,
  ClusterSummary,
  Grant,
  Host,
  IDC,
  RoleView,
  RunDetail,
  RunSummary,
  SystemStatus,
  TargetResult,
} from '@/api/schema';
import {
  ALL_CLUSTERS,
  AUDIT_EVENTS,
  CANDIDATES,
  HOSTS,
  IDCS,
  IDS,
  ROLES,
  RUNS,
  SYSTEM_STATUS,
  TEST_USERS,
  actionsFor,
  grantsFor,
  makeSession,
  makeUser,
  resultPayload,
  toClusterSummary,
  type TestUserKey,
} from './fixtures';

const ORIGIN =
  typeof window !== 'undefined' && window.location && window.location.origin !== 'null'
    ? window.location.origin
    : 'http://localhost:3000';

export function apiUrl(path: string): string {
  return `${ORIGIN}/api/v1${path}`;
}

export interface LoggedRequest {
  method: string;
  url: string;
  path: string;
  headers: Record<string, string>;
  body?: unknown;
}

interface IdemEntry {
  digest: string;
  status: number;
  data: unknown;
  requestId: string;
}

export interface MockState {
  currentUser: TestUserKey | null;
  passwords: Record<TestUserKey, string>;
  mustChangeUsers: Set<TestUserKey>;
  hosts: Host[];
  idcs: IDC[];
  roles: RoleView[];
  candidates: Candidate[];
  clusters: Record<string, ClusterDetail>;
  runs: Record<string, RunDetail>;
  systemStatus: SystemStatus;
  auditEvents: AuditEvent[];
  discoveryCounter: number;
  recheckCounter: number;
  confirmCounter: number;
  hostCounter: number;
  certificateCounter: number;
  runCounter: number;
  idempotency: Map<string, IdemEntry>;
  requestLog: LoggedRequest[];
  logoutCalls: number;
  instanceCounter: number;
}

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

function createInitialState(): MockState {
  const clusters: Record<string, ClusterDetail> = {};
  for (const cluster of clone(ALL_CLUSTERS)) clusters[cluster.id] = cluster;
  const passwords = {} as Record<TestUserKey, string>;
  const mustChangeUsers = new Set<TestUserKey>();
  for (const key of Object.keys(TEST_USERS) as TestUserKey[]) {
    passwords[key] = TEST_USERS[key].password;
    if (TEST_USERS[key].mustChangePassword) mustChangeUsers.add(key);
  }
  return {
    currentUser: null,
    passwords,
    mustChangeUsers,
    hosts: clone(HOSTS),
    idcs: clone(IDCS),
    roles: clone(ROLES),
    candidates: clone(CANDIDATES),
    clusters,
    runs: clone(RUNS),
    systemStatus: clone(SYSTEM_STATUS),
    auditEvents: clone(AUDIT_EVENTS),
    discoveryCounter: 0,
    recheckCounter: 0,
    confirmCounter: 0,
    hostCounter: 0,
    certificateCounter: 0,
    runCounter: 0,
    idempotency: new Map(),
    requestLog: [],
    logoutCalls: 0,
    instanceCounter: 0,
  };
}

let state: MockState = createInitialState();

export function getMockState(): MockState {
  return state;
}

export function resetMockState(): void {
  state = createInitialState();
}

let requestSeq = 0;

function nextRequestId(): string {
  requestSeq += 1;
  return `req-mock-${requestSeq}`;
}

function ok(data: unknown, status = 200) {
  return HttpResponse.json({ data, request_id: nextRequestId() }, { status });
}

function fail(
  status: number,
  code: string,
  message: string,
  fields?: Record<string, string>,
) {
  return HttpResponse.json(
    {
      error: {
        code,
        message,
        ...(fields ? { fields } : {}),
        retryable: status >= 500,
      },
      request_id: nextRequestId(),
    },
    { status },
  );
}

interface Auth {
  key: TestUserKey;
  user: ReturnType<typeof makeUser>;
  role: string;
  actions: string[];
  grants: Grant[];
}

function currentSessionFor(key: TestUserKey) {
  const session = makeSession(key);
  session.user.must_change_password = state.mustChangeUsers.has(key);
  session.features.discovery = state.systemStatus.features?.discovery === true;
  return session;
}

function authorize(
  action?: string,
  options: { allowDuringPasswordChange?: boolean } = {},
): Auth | Response {
  if (!state.currentUser) return fail(401, 'UNAUTHORIZED', 'authentication required');
  const key = state.currentUser;
  if (state.mustChangeUsers.has(key) && !options.allowDuringPasswordChange) {
    return fail(403, 'PASSWORD_CHANGE_REQUIRED', 'password change required');
  }
  const actions = actionsFor(key);
  if (action && !actions.includes(action)) {
    return fail(403, 'FORBIDDEN', 'permission denied for this action');
  }
  const user = makeUser(key);
  user.must_change_password = state.mustChangeUsers.has(key);
  return {
    key,
    user,
    role: TEST_USERS[key].role,
    actions,
    grants: grantsFor(key),
  };
}

function isAuth(value: Auth | Response): value is Auth {
  return Boolean(value && typeof value === 'object' && 'user' in value && 'actions' in value);
}

const ACCEPTED_CSRF_TOKENS = new Set(['test-csrf-token', 'csrf-redacted-example-token']);

function requireCsrf(request: Request): Response | null {
  const token = request.headers.get('x-csrf-token');
  if (!token || !ACCEPTED_CSRF_TOKENS.has(token)) {
    return fail(403, 'CSRF_INVALID', 'missing or invalid CSRF token');
  }
  return null;
}

const SENSITIVE_BODY_KEYS = new Set([
  'password',
  'current_password',
  'new_password',
  'confirm_password',
]);

function redactBody(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(redactBody);
  if (value && typeof value === 'object') {
    const out: Record<string, unknown> = {};
    for (const [key, item] of Object.entries(value as Record<string, unknown>)) {
      out[key] = SENSITIVE_BODY_KEYS.has(key) ? '[REDACTED]' : redactBody(item);
    }
    return out;
  }
  return value;
}

function log(request: Request, body?: unknown) {
  // Passwords are never retained in the mock request log.
  state.requestLog.push({
    method: request.method,
    url: request.url,
    path: new URL(request.url).pathname,
    headers: Object.fromEntries(request.headers.entries()),
    body: body === undefined ? undefined : redactBody(body),
  });
}

async function readBody<T = Record<string, unknown>>(request: Request): Promise<T | null> {
  try {
    const cloneRequest = request.clone();
    const parsed = await cloneRequest.json();
    return parsed && typeof parsed === 'object' ? (parsed as T) : null;
  } catch {
    return null;
  }
}

function paginate<T>(items: T[], request: Request) {
  const url = new URL(request.url);
  const rawLimit = Number(url.searchParams.get('limit') ?? '50');
  const limit = Number.isFinite(rawLimit) ? Math.min(200, Math.max(1, Math.trunc(rawLimit))) : 50;
  const cursor = url.searchParams.get('cursor');
  let offset = 0;
  if (cursor && cursor.startsWith('offset:')) {
    const parsed = Number(cursor.slice('offset:'.length));
    if (Number.isFinite(parsed) && parsed >= 0) offset = Math.trunc(parsed);
  }
  const slice = items.slice(offset, offset + limit);
  const nextOffset = offset + limit;
  return {
    items: slice,
    next_cursor: nextOffset < items.length ? `offset:${nextOffset}` : null,
  };
}

function digestBody(body: unknown): string {
  return JSON.stringify(body ?? null);
}

function checkIdempotency(scope: string, request: Request, body: unknown) {
  const key = request.headers.get('idempotency-key');
  if (!key) return null;
  const entry = state.idempotency.get(`${scope}:${key}`);
  if (!entry) return null;
  if (entry.digest !== digestBody(body)) return { conflict: true as const };
  return { replay: entry };
}

function saveIdempotency(scope: string, request: Request, body: unknown, status: number, data: unknown) {
  const key = request.headers.get('idempotency-key');
  if (!key) return;
  state.idempotency.set(`${scope}:${key}`, {
    digest: digestBody(body),
    status,
    data,
    requestId: nextRequestId(),
  });
}

function idemConflict() {
  return fail(409, 'IDEMPOTENCY_CONFLICT', 'same idempotency key with different request body');
}

function idemReplay(entry: IdemEntry) {
  return HttpResponse.json({ data: entry.data, request_id: entry.requestId }, { status: entry.status });
}

function allowedProjects(auth: Auth): Set<string> {
  return new Set(auth.grants.map((grant) => grant.project_id).filter((id): id is string => Boolean(id)));
}

function allowedIdcs(auth: Auth): Set<string> {
  return new Set(auth.grants.map((grant) => grant.idc_id).filter((id): id is string => Boolean(id)));
}

function hostVisibleTo(host: Host, auth: Auth): boolean {
  const idcs = allowedIdcs(auth);
  return idcs.size === 0 || idcs.has(host.idc_id);
}

function clusterVisibleTo(cluster: ClusterDetail, auth: Auth): boolean {
  const projects = allowedProjects(auth);
  const idcs = allowedIdcs(auth);
  const projectOk = projects.size === 0 || projects.has(cluster.project_id);
  const idcOk = idcs.size === 0 || idcs.has(cluster.idc_id);
  return projectOk && idcOk;
}

function candidateVisibleTo(candidate: Candidate, auth: Auth): boolean {
  const projects = allowedProjects(auth);
  const idcs = allowedIdcs(auth);
  const projectOk = projects.size === 0 || projects.has(candidate.project_id);
  const idcOk = idcs.size === 0 || idcs.has(candidate.primary_idc_id);
  return projectOk && idcOk;
}

function requireIdempotency(request: Request): Response | null {
  const key = request.headers.get('idempotency-key');
  if (!key || !key.trim() || key.length > 128) {
    return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
      'Idempotency-Key': '必须提供不超过 128 字符的幂等键',
    });
  }
  return null;
}

function validMemberKey(value: string): boolean {
  return /^[0-9a-fA-F-]{36}:[0-9]+$/.test(value);
}

function memberKey(member: { host_id: string; port: number }): string {
  return `${member.host_id}:${member.port}`;
}

function candidateNeedsRecheck(candidate: Candidate): boolean {
  return (
    candidate.status !== 'reviewed' ||
    candidate.review_status !== 'passed' ||
    candidate.conflicts.some((conflict) => conflict.blocking) ||
    candidate.missing_members.length > 0 ||
    candidate.members.some((member) => !member.observed || member.completeness !== 'complete')
  );
}

function candidateBlockingConflict(candidate: Candidate): string {
  return (
    candidate.conflicts.find((conflict) => conflict.blocking)?.code ??
    (candidate.missing_members.length > 0
      ? 'MISSING_MEMBERS'
      : candidate.members.some((member) => !member.observed || member.completeness !== 'complete')
        ? 'INCOMPLETE_EVIDENCE'
        : '')
  );
}

function projectForHost(host: Host, auth: Auth): string {
  const grant = auth.grants.find((item) => item.idc_id === host.idc_id);
  return grant?.project_id || auth.grants[0]?.project_id || IDS.projectA;
}

function hostById(id: string): Host | undefined {
  return state.hosts.find((host) => host.id === id);
}

function nowIso(): string {
  return new Date().toISOString();
}

function newHostId(): string {
  state.hostCounter += 1;
  return `20000000-0000-4000-8000-${String(state.hostCounter).padStart(12, '0')}`;
}

function newCertificateId(): string {
  state.certificateCounter += 1;
  return `30000000-0000-4000-8000-${String(state.certificateCounter).padStart(12, '0')}`;
}

function makeSnapshotDigest(seed: string): string {
  const hex = '0123456789abcdef';
  let out = '';
  for (let i = 0; i < 64; i += 1) {
    out += hex[(seed.charCodeAt(i % seed.length) + i * 7) % 16];
  }
  return out;
}

function newRunId(): string {
  state.runCounter += 1;
  return `40000000-0000-4000-8000-${String(state.runCounter).padStart(12, '0')}`;
}

function newUuid(prefix: number, seq: number): string {
  return `${prefix}0000000-0000-4000-8000-${String(seq).padStart(12, '0')}`;
}

function publicHost(host: Host, includeCertificates: boolean): Host {
  const copy = clone(host);
  if (!includeCertificates) delete copy.certificates;
  return copy;
}

function emptyConnection(): Host['connection'] {
  return {
    status: 'never_connected',
    online: false,
    epoch: 0,
    gateway_id: '',
    last_seen: null,
    certificate_fingerprint: '',
  };
}

function summarizeTargets(results: TargetResult[]): RunSummary {
  const summary: RunSummary = { total: results.length, pending: 0, succeeded: 0, failed: 0, unknown: 0 };
  for (const result of results) {
    if (result.state === 'succeeded') summary.succeeded += 1;
    else if (result.state === 'failed') summary.failed += 1;
    else if (result.state === 'unknown') summary.unknown += 1;
    else summary.pending += 1;
  }
  return summary;
}

function parseIfMatch(request: Request): number | null {
  const raw = request.headers.get('if-match');
  if (!raw) return null;
  const match = raw.trim().match(/^"?(\d+)"?$/);
  if (!match) return null;
  const parsed = Number(match[1]);
  return Number.isSafeInteger(parsed) ? parsed : null;
}

function validateGrantInput(value: unknown): { grant?: Grant; errors: Record<string, string> } {
  const errors: Record<string, string> = {};
  if (!value || typeof value !== 'object' || Array.isArray(value)) {
    return { errors: { grants: '授权项必须是对象' } };
  }
  const raw = value as Record<string, unknown>;
  const allowed = ['action', 'project_id', 'idc_id', 'target_id', 'expires_at'];
  for (const key of Object.keys(raw)) {
    if (!allowed.includes(key)) errors.grants = `不支持的授权字段：${key}`;
  }
  if (typeof raw.action !== 'string' || !raw.action.trim()) {
    errors.grants = 'action 必须是非空字符串';
  }
  for (const key of ['project_id', 'idc_id', 'target_id'] as const) {
    if (raw[key] !== undefined && (typeof raw[key] !== 'string' || raw[key].length > 64)) {
      errors.grants = `${key} 必须是不超过 64 字符的字符串`;
    }
  }
  if (raw.expires_at !== undefined && raw.expires_at !== null) {
    if (typeof raw.expires_at !== 'string' || Number.isNaN(Date.parse(raw.expires_at))) {
      errors.grants = 'expires_at 必须是 RFC3339 时间或 null';
    }
  }
  if (Object.keys(errors).length > 0) return { errors };
  return {
    errors,
    grant: {
      action: String(raw.action).trim(),
      project_id: typeof raw.project_id === 'string' ? raw.project_id : '',
      idc_id: typeof raw.idc_id === 'string' ? raw.idc_id : '',
      target_id: typeof raw.target_id === 'string' ? raw.target_id : '',
      expires_at: typeof raw.expires_at === 'string' ? raw.expires_at : null,
    },
  };
}

function builtCreatedCluster(
  candidate: Candidate,
  name: string,
  topology: 'standalone' | 'replication' | 'cluster',
  expectedMembers: string[],
  auth: Auth,
): ClusterDetail {
  const now = nowIso();
  const clusterId = newUuid(5, state.confirmCounter);
  const projectId = candidate.project_id || auth.grants[0]?.project_id || IDS.projectA;
  const expectedSet = new Set(expectedMembers);
  const selectedMembers = candidate.members.filter((member) =>
    expectedSet.size === 0 ? true : expectedSet.has(memberKey(member)),
  );
  const roleFor = (member: CandidateMember): string => {
    if (topology === 'standalone') return 'standalone';
    if (member.role === 'master' || member.role === 'replica' || member.role === 'standalone') {
      return member.role;
    }
    return 'master';
  };

  const makeInstance = (
    member: CandidateMember,
    shardId: string,
    role: string,
    bindingVersion: number,
  ): ClusterInstance => ({
    id: newUuid(6, ++state.instanceCounter + 5000),
    host_id: member.host_id,
    host_name: member.host_name,
    idc_id: member.idc_id,
    cluster_id: clusterId,
    shard_id: shardId,
    port: member.port,
    engine: member.engine,
    version: member.version || 'unknown',
    role,
    observed_role: member.role,
    node_id: member.node_id || '',
    data_dir: member.data_dir || '',
    management_state: 'active',
    binding_version: bindingVersion,
    observed_at: candidate.reviewed_at || candidate.updated_at || now,
    freshness: {
      state: 'fresh',
      last_observed_at: candidate.reviewed_at || candidate.updated_at || now,
    },
  });

  const shards: ClusterDetail['shards'] = [];
  if (topology === 'cluster') {
    const masters = selectedMembers.filter((member) => member.role === 'master');
    const masterList = masters.length > 0 ? masters : selectedMembers.slice(0, 1);
    for (const [index, masterMember] of masterList.entries()) {
      const shardId = newUuid(7, index + 1);
      const replicas = selectedMembers.filter((member) => {
        if (member === masterMember) return false;
        if (masters.length === 0) return member.role === 'replica';
        if (member.role !== 'replica') return false;
        return (
          member.master_endpoint === masterMember.endpoint ||
          (member.master_node_id && masterMember.node_id && member.master_node_id === masterMember.node_id) ||
          (!member.master_endpoint && !member.master_node_id && index === 0)
        );
      });
      const masterInstance = makeInstance(masterMember, shardId, 'master', 1);
      const replicaInstances = replicas.map((member) =>
        makeInstance(member, shardId, 'replica', 1),
      );
      const slots =
        masterMember.slots && masterMember.slots.length > 0
          ? masterMember.slots
          : candidate.slot_ranges[index]
            ? [candidate.slot_ranges[index]!]
            : [];
      shards.push({
        id: shardId,
        index,
        slots,
        master: masterInstance,
        replicas: replicaInstances,
      });
    }
  } else if (topology === 'standalone') {
    const shardId = newUuid(7, 1);
    const master = selectedMembers[0] ?? candidate.members[0];
    if (master) {
      shards.push({
        id: shardId,
        index: 0,
        slots: [],
        master: makeInstance(master, shardId, 'standalone', 1),
        replicas: [],
      });
    }
  } else {
    const shardId = newUuid(7, 1);
    const masterMember =
      selectedMembers.find((member) => member.role === 'master' || member.role === 'standalone') ??
      selectedMembers[0];
    const replicas = selectedMembers.filter(
      (member) => masterMember && member !== masterMember,
    );
    if (masterMember) {
      shards.push({
        id: shardId,
        index: 0,
        slots: [],
        master: makeInstance(masterMember, shardId, 'master', 1),
        replicas: replicas.map((member) => makeInstance(member, shardId, 'replica', 1)),
      });
    }
  }

  const instances: ClusterInstance[] = [];
  for (const shard of shards) {
    instances.push(shard.master, ...shard.replicas);
  }
  for (const member of selectedMembers) {
    if (instances.some((item) => item.host_id === member.host_id && item.port === member.port)) {
      continue;
    }
    const shardId = shards[0]?.id ?? newUuid(7, 1);
    instances.push(makeInstance(member, shardId, roleFor(member), 1));
  }

  const proxies: ClusterDetail['proxies'] = [];
  for (const [index, proxy] of candidate.proxies.entries()) {
    if (proxy.completeness !== 'complete' || (proxy.backends && proxy.backends.length === 0)) {
      continue;
    }
    const groupId = newUuid(8, index + 1);
    proxies.push({
      id: groupId,
      name: `${proxy.host_name || proxy.host_id}:${proxy.port}`,
      status: 'active',
      binding_version: 1,
      instances: [
        {
          id: newUuid(8, index + 101),
          host_id: proxy.host_id,
          host_name: proxy.host_name,
          port: proxy.port,
          engine: proxy.engine,
          version: proxy.version || 'unknown',
          management_state: 'active',
          binding_version: 1,
        },
      ],
    });
  }

  return {
    id: clusterId,
    project_id: projectId,
    idc_id: candidate.primary_idc_id,
    name,
    engine: candidate.engine,
    topology,
    status: 'active',
    binding_version: 1,
    shard_count: shards.length,
    instance_count: instances.length,
    freshness: {
      state: 'fresh',
      last_observed_at: candidate.reviewed_at || candidate.updated_at || now,
    },
    created_at: now,
    updated_at: now,
    detached_at: null,
    detach_reason: '',
    shards,
    instances,
    proxies,
    differences: [],
  };
}

function newInstanceId(): string {
  state.instanceCounter += 1;
  return `42000000-0000-4000-8000-${String(3 + state.instanceCounter).padStart(12, '0')}`;
}

export const handlers = [
  // ---------- Session ----------
  http.post(apiUrl('/sessions'), async ({ request }) => {
    const body = await readBody<{ username?: string; password?: string }>(request);
    log(request, body);
    const match = (Object.keys(TEST_USERS) as TestUserKey[]).find((key) => {
      const user = TEST_USERS[key];
      return user.username === body?.username && state.passwords[key] === body?.password;
    });
    if (!match) {
      return fail(401, 'INVALID_CREDENTIALS', 'invalid username or password');
    }
    state.currentUser = match;
    return ok(currentSessionFor(match));
  }),

  http.get(apiUrl('/me'), ({ request }) => {
    log(request);
    const auth = authorize(undefined, { allowDuringPasswordChange: true });
    if (!isAuth(auth)) return auth;
    return ok(currentSessionFor(auth.key));
  }),

  http.post(apiUrl('/me/password'), async ({ request }) => {
    const body = await readBody<{ current_password?: unknown; new_password?: unknown }>(request);
    log(request, body);
    const auth = authorize(undefined, { allowDuringPasswordChange: true });
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;

    const fields: Record<string, string> = {};
    const allowedKeys = ['current_password', 'new_password'];
    for (const key of Object.keys(body ?? {})) {
      if (!allowedKeys.includes(key)) fields[key] = '不支持的字段';
    }
    if (typeof body?.current_password !== 'string' || !body.current_password) {
      fields.current_password = '请输入当前密码';
    }
    if (typeof body?.new_password !== 'string' || body.new_password.length < 8) {
      fields.new_password = '新密码至少 8 位';
    } else if (body.new_password.length > 1024) {
      fields.new_password = '新密码过长';
    }
    if (Object.keys(fields).length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    }
    if (body!.current_password !== state.passwords[auth.key]) {
      return fail(422, 'INVALID_CURRENT_PASSWORD', 'current password is incorrect', {
        current_password: 'invalid',
      });
    }
    state.passwords[auth.key] = body!.new_password as string;
    state.mustChangeUsers.delete(auth.key);
    // All sessions for the account are revoked; the caller must re-login.
    state.currentUser = null;
    return ok({ changed: true, relogin_required: true });
  }),

  http.delete(apiUrl('/sessions/current'), ({ request }) => {
    log(request);
    const auth = authorize(undefined, { allowDuringPasswordChange: true });
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    state.currentUser = null;
    state.logoutCalls += 1;
    return ok({ revoked: true });
  }),

  // ---------- System ----------
  http.get(apiUrl('/system/status'), ({ request }) => {
    log(request);
    const auth = authorize('system.status.read');
    if (!isAuth(auth)) return auth;
    return ok(clone(state.systemStatus));
  }),

  http.get(apiUrl('/audit-events'), ({ request }) => {
    log(request);
    const auth = authorize('audit.read');
    if (!isAuth(auth)) return auth;
    const url = new URL(request.url);
    const requestId = url.searchParams.get('request_id');
    const targetId = url.searchParams.get('target_id');
    let events = state.auditEvents;
    if (requestId) events = events.filter((event) => event.request_id === requestId);
    if (targetId) events = events.filter((event) => event.target_id === targetId);
    return ok(paginate(events, request));
  }),

  http.get(apiUrl('/roles'), ({ request }) => {
    log(request);
    const auth = authorize('roles.read');
    if (!isAuth(auth)) return auth;
    return ok(paginate(state.roles, request));
  }),

  http.put(apiUrl('/roles/:id'), async ({ request, params }) => {
    const body = await readBody<Record<string, unknown>>(request);
    log(request, body);
    const auth = authorize('roles.manage');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const role = state.roles.find((item) => item.id === params.id);
    if (!role) return fail(404, 'NOT_FOUND', 'role binding not found');

    const ifMatch = parseIfMatch(request);
    if (ifMatch === null) {
      return fail(422, 'VALIDATION_ERROR', 'If-Match header with auth_version is required', {
        'If-Match': '缺少或格式无效的 auth_version',
      });
    }
    if (ifMatch !== role.auth_version) {
      return fail(409, 'VERSION_CONFLICT', 'role authorization version conflict', {
        auth_version: '版本已变化，请重新加载',
      });
    }

    const fields: Record<string, string> = {};
    const allowedKeys = ['role', 'grants'];
    for (const key of Object.keys(body ?? {})) {
      if (!allowedKeys.includes(key)) fields[key] = '不支持的字段';
    }
    let nextRole = role.role;
    if (body?.role !== undefined) {
      if (body.role !== 'admin' && body.role !== 'dba' && body.role !== 'readonly') {
        fields.role = '角色必须是 admin、dba 或 readonly';
      } else {
        nextRole = body.role;
      }
    }
    let nextGrants = role.grants;
    if (body?.grants !== undefined) {
      if (!Array.isArray(body.grants)) {
        fields.grants = 'grants 必须是数组';
      } else {
        const parsed: Grant[] = [];
        for (const item of body.grants) {
          const result = validateGrantInput(item);
          if (Object.keys(result.errors).length > 0) {
            Object.assign(fields, result.errors);
            break;
          }
          parsed.push(result.grant!);
        }
        if (Object.keys(fields).length === 0) nextGrants = parsed;
      }
    }
    if (Object.keys(fields).length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    }

    role.role = nextRole;
    role.grants = nextGrants;
    role.auth_version += 1;
    role.updated_at = nowIso();
    return ok(clone(role));
  }),

  http.get(apiUrl('/idcs'), ({ request }) => {
    log(request);
    const auth = authorize('idc.read');
    if (!isAuth(auth)) return auth;
    const idcs = state.idcs.filter((idc) => allowedIdcs(auth).size === 0 || allowedIdcs(auth).has(idc.id));
    return ok({ items: clone(idcs), next_cursor: null });
  }),

  http.post(apiUrl('/idcs'), async ({ request }) => {
    const body = await readBody<{ name?: unknown }>(request);
    log(request, body);
    const auth = authorize('idc.manage');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const fields: Record<string, string> = {};
    for (const key of Object.keys(body ?? {})) {
      if (key !== 'name') fields[key] = '不支持的字段';
    }
    if (typeof body?.name !== 'string' || !body.name.trim() || body.name.trim().length > 128) {
      fields.name = '名称必须是 1–128 个字符';
    }
    if (Object.keys(fields).length > 0) return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    const name = (body!.name as string).trim();
    if (state.idcs.some((idc) => idc.name === name)) {
      return fail(409, 'IDC_NAME_CONFLICT', 'IDC 名称已存在');
    }
    const now = nowIso();
    const idc: IDC = { id: newHostId(), name, created_at: now, updated_at: now };
    state.idcs.push(idc);
    return ok(clone(idc), 201);
  }),

  // ---------- Hosts ----------
  http.get(apiUrl('/hosts'), ({ request }) => {
    log(request);
    const auth = authorize('host.read');
    if (!isAuth(auth)) return auth;
    const url = new URL(request.url);
    const idcId = url.searchParams.get('idc_id');
    const status = url.searchParams.get('status');
    if (status && !['pending_approval', 'approved', 'disabled'].includes(status)) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', { status: '无效的主机状态筛选' });
    }
    const idcs = allowedIdcs(auth);
    let hosts = state.hosts.filter((host) => hostVisibleTo(host, auth));
    if (idcId) hosts = hosts.filter((host) => host.idc_id === idcId && (idcs.size === 0 || idcs.has(idcId)));
    if (status) hosts = hosts.filter((host) => host.status === status);
    const page = paginate(hosts, request);
    return ok({
      items: page.items.map((host) => publicHost(host, false)),
      next_cursor: page.next_cursor,
    });
  }),

  http.get(apiUrl('/hosts/:id'), ({ request, params }) => {
    log(request);
    const auth = authorize('host.read');
    if (!isAuth(auth)) return auth;
    const host = hostById(String(params.id));
    if (!host || !hostVisibleTo(host, auth)) return fail(404, 'NOT_FOUND', '主机不存在或不在授权范围');
    return ok(publicHost(host, true));
  }),

  http.post(apiUrl('/hosts'), async ({ request }) => {
    const body = await readBody<Record<string, unknown>>(request);
    log(request, body);
    const auth = authorize('host.manage');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const missingKey = requireIdempotency(request);
    if (missingKey) return missingKey;
    const idem = checkIdempotency('host-create', request, body);
    if (idem?.conflict) return idemConflict();
    if (idem?.replay) return idemReplay(idem.replay);

    const fields: Record<string, string> = {};
    const allowedKeys = ['idc_id', 'rack_id', 'name', 'mode'];
    for (const key of Object.keys(body ?? {})) {
      if (!allowedKeys.includes(key)) {
        fields[key] = key.includes('private') ? '不接受私钥' : '不支持的字段';
      }
    }
    if (typeof body?.idc_id !== 'string' || !body.idc_id) {
      fields.idc_id = '请选择 IDC';
    } else {
      const idc = state.idcs.find((item) => item.id === body.idc_id);
      if (!idc) return fail(404, 'NOT_FOUND', 'IDC 不存在');
      if (allowedIdcs(auth).size > 0 && !allowedIdcs(auth).has(body.idc_id)) {
        return fail(403, 'FORBIDDEN', '目标 IDC 不在当前授权范围');
      }
    }
    if (typeof body?.name !== 'string' || !body.name.trim()) {
      fields.name = '请填写主机名称';
    } else if (body.name.trim().length > 128) {
      fields.name = '主机名称不能超过 128 个字符';
    }
    if (body?.rack_id !== undefined && typeof body.rack_id !== 'string') {
      fields.rack_id = 'rack_id 必须是字符串';
    }
    if (
      body?.mode !== undefined &&
      body.mode !== 'shared' &&
      body.mode !== 'exclusive' &&
      body.mode !== 'forbidden'
    ) {
      fields.mode = 'mode 必须是 shared、exclusive 或 forbidden';
    }
    if (Object.keys(fields).length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    }

    const id = newHostId();
    const now = nowIso();
    const host: Host = {
      id,
      idc_id: body!.idc_id as string,
      rack_id: typeof body!.rack_id === 'string' ? body!.rack_id.trim() : '',
      name: (body!.name as string).trim(),
      mode: (body!.mode as Host['mode']) ?? 'shared',
      maintenance: false,
      status: 'pending_approval',
      agent_version: '',
      protocol_major: 1,
      protocol_minor: 0,
      capabilities: [],
      created_at: now,
      updated_at: now,
      approved_at: null,
      approved_by: '',
      disabled_at: null,
      disabled_by: '',
      connection: emptyConnection(),
      has_runtime_certificate: false,
      certificates: [],
    };
    state.hosts.push(host);
    const responseHost = publicHost(host, true);
    saveIdempotency('host-create', request, body, 201, responseHost);
    return ok(responseHost, 201);
  }),

  http.post(apiUrl('/hosts/:id/approve'), async ({ request, params }) => {
    log(request);
    const auth = authorize('host.approve');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const host = hostById(String(params.id));
    if (!host || !hostVisibleTo(host, auth)) return fail(404, 'NOT_FOUND', '主机不存在或不在授权范围');
    if (host.status === 'disabled') return fail(409, 'HOST_DISABLED', '已禁用主机不能批准');
    if (host.status !== 'pending_approval') {
      return fail(409, 'INVALID_STATE', '主机当前状态不是 pending_approval');
    }
    host.status = 'approved';
    host.approved_at = nowIso();
    host.approved_by = auth.user.id;
    host.updated_at = nowIso();
    return ok(publicHost(host, true));
  }),

  http.post(apiUrl('/hosts/:id/certificates'), async ({ request, params }) => {
    const body = await readBody<Record<string, unknown>>(request);
    log(request, body);
    const auth = authorize('host.cert.manage');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const host = hostById(String(params.id));
    if (!host || !hostVisibleTo(host, auth)) return fail(404, 'NOT_FOUND', '主机不存在或不在授权范围');

    const fields: Record<string, string> = {};
    const allowedKeys = ['purpose', 'fingerprint', 'not_before', 'not_after'];
    for (const key of Object.keys(body ?? {})) {
      if (!allowedKeys.includes(key)) {
        fields[key] = key.includes('private') ? '不接受私钥' : '不支持的字段';
      }
    }
    if (body?.purpose !== 'register' && body?.purpose !== 'runtime') {
      fields.purpose = 'purpose 必须是 register 或 runtime';
    }
    if (typeof body?.fingerprint !== 'string' || !/^[0-9a-fA-F]{64}$/.test(body.fingerprint)) {
      fields.fingerprint = 'fingerprint 必须是 64 位十六进制 SHA-256';
    }
    if (typeof body?.not_after !== 'string' || Number.isNaN(Date.parse(body.not_after))) {
      fields.not_after = 'not_after 必须是有效的 RFC3339 时间';
    }
    if (
      body?.not_before !== undefined &&
      (typeof body.not_before !== 'string' || Number.isNaN(Date.parse(body.not_before)))
    ) {
      fields.not_before = 'not_before 必须是有效的 RFC3339 时间';
    }
    if (Object.keys(fields).length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    }
    if (host.status === 'disabled') {
      return fail(409, 'HOST_DISABLED', '已禁用主机不能登记证书');
    }
    const purpose = body!.purpose as Certificate['purpose'];
    if (purpose === 'runtime' && host.status !== 'approved') {
      return fail(409, 'HOST_NOT_APPROVED', '运行证书仅可登记到已批准主机');
    }
    const fingerprint = (body!.fingerprint as string).toLowerCase();
    const duplicate = state.hosts.some((item) =>
      (item.certificates ?? []).some(
        (certificate) => certificate.fingerprint.toLowerCase() === fingerprint,
      ),
    );
    if (duplicate) {
      return fail(409, 'FINGERPRINT_CONFLICT', '证书指纹已被使用');
    }
    if (purpose === 'runtime') {
      const activeRuntime = (host.certificates ?? []).filter(
        (certificate) =>
          certificate.purpose === 'runtime' &&
          !certificate.revoked_at &&
          Date.parse(certificate.not_after) > Date.now(),
      );
      if (activeRuntime.length >= 2) {
        return fail(409, 'CERTIFICATE_OVERLAP_LIMIT', '运行证书轮换重叠数量已达上限');
      }
    }
    const now = nowIso();
    const certificate: Certificate = {
      id: newCertificateId(),
      host_id: host.id,
      fingerprint,
      purpose,
      not_before:
        typeof body!.not_before === 'string' ? new Date(body!.not_before).toISOString() : now,
      not_after: new Date(body!.not_after as string).toISOString(),
      registered_at: now,
      registered_by: auth.user.id,
      revoked_at: null,
      revoked_by: '',
    };
    host.certificates = host.certificates ?? [];
    host.certificates.push(certificate);
    if (purpose === 'runtime') host.has_runtime_certificate = true;
    host.updated_at = now;
    return ok(clone(certificate), 201);
  }),

  http.post(apiUrl('/hosts/:id/disable'), async ({ request, params }) => {
    log(request);
    const auth = authorize('host.disable');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const host = hostById(String(params.id));
    if (!host || !hostVisibleTo(host, auth)) return fail(404, 'NOT_FOUND', '主机不存在或不在授权范围');
    if (host.status !== 'disabled') {
      host.status = 'disabled';
      host.disabled_at = nowIso();
      host.disabled_by = auth.user.id;
    }
    host.connection = {
      ...host.connection,
      status: 'disabled',
      online: false,
    };
    host.updated_at = nowIso();
    return ok(publicHost(host, true));
  }),

  // ---------- Discovery, runs, candidates ----------
  http.post(apiUrl('/discoveries'), async ({ request }) => {
    const body = await readBody<{ host_ids?: unknown }>(request);
    log(request, body);
    const auth = authorize('discovery.submit');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const idemKey = requireIdempotency(request);
    if (idemKey) return idemKey;
    const idem = checkIdempotency('discovery', request, body);
    if (idem?.conflict) return idemConflict();
    if (idem?.replay) return idemReplay(idem.replay);

    const extraKeys = body ? Object.keys(body).filter((key) => key !== 'host_ids') : [];
    if (
      !body ||
      typeof body.host_ids !== 'object' ||
      !Array.isArray(body.host_ids) ||
      extraKeys.length > 0
    ) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
        host_ids: '请求体只能包含 host_ids 数组',
      });
    }
    const rawHostIds = body.host_ids as unknown[];
    const fields: Record<string, string> = {};
    if (rawHostIds.length === 0) fields.host_ids = '请选择至少一台主机';
    if (rawHostIds.length > 200) fields.host_ids = '一次最多选择 200 台主机';
    if (rawHostIds.some((id) => typeof id !== 'string' || !id)) {
      fields.host_ids = '主机 ID 必须是字符串';
    }
    if (typeof rawHostIds[0] === 'string' && rawHostIds.length > 0) {
      const ids = rawHostIds as string[];
      if (new Set(ids).size !== ids.length) fields.host_ids = '主机不能重复';
    }
    if (Object.keys(fields).length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    }
    const hostIds = rawHostIds as string[];
    const idcs = allowedIdcs(auth);
    const hosts: Host[] = [];
    for (const hostId of hostIds) {
      const host = hostById(hostId);
      if (!host) return fail(404, 'NOT_FOUND', '主机不存在或不在当前授权范围');
      if (idcs.size > 0 && !idcs.has(host.idc_id)) {
        return fail(403, 'FORBIDDEN', '包含不在授权范围的主机，整批拒绝，零任务');
      }
      if (host.status === 'disabled') {
        return fail(409, 'HOST_DISABLED', '主机已禁用，整批拒绝，零任务');
      }
      if (host.status !== 'approved') {
        return fail(409, 'HOST_NOT_APPROVED', '主机尚未批准，整批拒绝，零任务');
      }
      hosts.push(host);
    }

    state.discoveryCounter += 1;
    const runId = newRunId();
    const now = nowIso();
    const targetResults: TargetResult[] = hostIds.map((hostId, index) => ({
      job_id: newUuid(5, state.runCounter * 100 + index + 1),
      step_key: 'discover',
      target_id: hostId,
      target_type: 'host',
      action_key: 'discover',
      state: 'succeeded',
      attempt: 1,
      result_id: newUuid(6, state.runCounter * 100 + index + 1),
      outcome: 'succeeded',
      evidence_digest: '0'.repeat(64),
      result: resultPayload({ observations: [] }),
      dispatched_at: now,
      completed_at: now,
    }));
    const detail: RunDetail = {
      run: {
        id: runId,
        template_id: IDS.templateDiscovery,
        template_version: 1,
        state: 'succeeded',
        allowed_partial: true,
        created_by: auth.user.id,
        created_at: now,
        updated_at: now,
        started_at: now,
        completed_at: now,
        discovery_finalized_at: now,
      },
      steps: [
        {
          id: newUuid(7, state.runCounter),
          step_key: 'discover',
          position: 0,
          state: 'succeeded',
          attempt: 1,
          started_at: now,
          completed_at: now,
        },
      ],
      target_results: targetResults,
      summary: summarizeTargets(targetResults),
    };
    state.runs[runId] = detail;
    const firstHost = hosts[0]!;
    const candidateBase = clone(CANDIDATES[0]!);
    const candidate: Candidate = {
      ...candidateBase,
      id: newUuid(3, state.discoveryCounter),
      run_id: runId,
      project_id: projectForHost(firstHost, auth),
      primary_idc_id: firstHost.idc_id,
      name_suggest: `${firstHost.name || 'redis'}-${state.discoveryCounter}`,
      version: 1,
      snapshot_digest: makeSnapshotDigest(runId),
      status: 'pending_review',
      review_status: '',
      review_run_id: undefined,
      review_requested_at: null,
      reviewed_at: null,
      review_expires_at: null,
      expires_at: null,
      members: hosts.map((host, index) => ({
        host_id: host.id,
        host_name: host.name,
        idc_id: host.idc_id,
        endpoint: `10.0.0.${11 + index}:6379`,
        probe_addr: `10.0.0.${11 + index}:6379`,
        port: 6379,
        engine: 'redis',
        version: '7.2.5',
        role: hosts.length === 1 ? 'standalone' : index === 0 ? 'master' : 'replica',
        data_dir: '/data/redis/6379',
        node_id: '',
        completeness: 'complete',
        observed: true,
        issues: [],
        observed_at: now,
      })),
      proxies: [],
      conflicts:
        hosts.length === 1
          ? [
              {
                code: 'STANDALONE_REQUIRES_DECLARATION',
                message: '单机实例需显式声明并确认期望成员',
                blocking: false,
                host_ids: [firstHost.id],
                detail: 'expected_members must explicitly declare the standalone member',
              },
            ]
          : [],
      missing_members: [],
      slot_ranges: [],
      created_at: now,
      updated_at: now,
    };
    state.candidates.push(candidate);
    const data = { run_id: runId };
    saveIdempotency('discovery', request, body, 202, data);
    return ok(data, 202);
  }),

  http.get(apiUrl('/runs/:id'), ({ request, params }) => {
    log(request);
    const auth = authorize('run.read');
    if (!isAuth(auth)) return auth;
    const stored = state.runs[String(params.id)];
    if (!stored) return fail(404, 'NOT_FOUND', '运行不存在或不在当前授权范围');
    const cloned = clone(stored);
    const visibleResults = cloned.target_results.filter((target) => {
      if (target.target_type !== 'host') return true;
      const host = hostById(target.target_id);
      return !host || hostVisibleTo(host, auth);
    });
    if (cloned.target_results.length > 0 && visibleResults.length === 0) {
      return fail(404, 'NOT_FOUND', '运行不存在或不在当前授权范围');
    }
    if (visibleResults.length !== cloned.target_results.length) {
      cloned.target_results = visibleResults;
      cloned.summary = summarizeTargets(visibleResults);
    }
    return ok(cloned);
  }),

  http.get(apiUrl('/candidates'), ({ request }) => {
    log(request);
    const auth = authorize('candidate.read');
    if (!isAuth(auth)) return auth;
    const url = new URL(request.url);
    const runId = url.searchParams.get('run_id');
    const status = url.searchParams.get('status');
    if (status && !['pending_review', 'reviewed', 'confirmed'].includes(status)) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
        status: '只能是 pending_review、reviewed 或 confirmed',
      });
    }
    let items = state.candidates.filter((candidate) => candidateVisibleTo(candidate, auth));
    if (runId) {
      items = items.filter((candidate) => candidate.run_id === runId);
    }
    if (status) items = items.filter((candidate) => candidate.status === status);
    return ok(paginate(items, request));
  }),

  http.get(apiUrl('/candidates/:id'), ({ request, params }) => {
    log(request);
    const auth = authorize('candidate.read');
    if (!isAuth(auth)) return auth;
    const candidate = state.candidates.find((item) => item.id === params.id);
    if (!candidate || !candidateVisibleTo(candidate, auth)) {
      return fail(404, 'NOT_FOUND', '候选不存在或不在当前授权范围');
    }
    return ok(clone(candidate));
  }),

  http.post(apiUrl('/candidates/:id/recheck'), async ({ request, params }) => {
    let body: { version?: unknown } | null = null;
    try {
      const raw = await request.clone().text();
      body = raw ? ((JSON.parse(raw) as { version?: unknown }) ?? null) : {};
    } catch {
      body = null;
    }
    log(request, body);
    const auth = authorize('candidate.recheck');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const idemKey = requireIdempotency(request);
    if (idemKey) return idemKey;
    const idem = checkIdempotency('recheck', request, body ?? {});
    if (idem?.conflict) return idemConflict();
    if (idem?.replay) return idemReplay(idem.replay);

    const candidate = state.candidates.find((item) => item.id === params.id);
    if (!candidate || !candidateVisibleTo(candidate, auth)) {
      return fail(404, 'NOT_FOUND', '候选不存在或不在当前授权范围');
    }
    if (body === null || typeof body !== 'object' || Array.isArray(body)) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确');
    }
    const extraKeys = Object.keys(body).filter((key) => key !== 'version');
    if (extraKeys.length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
        version: `不支持的字段：${extraKeys.join(', ')}`,
      });
    }
    if (typeof body.version !== 'number' || !Number.isInteger(body.version) || body.version < 1) {
      return fail(422, 'INVALID_ARGUMENT', '请求参数不正确', {
        version: 'version 必须是大于等于 1 的整数',
      });
    }
    if (body.version !== candidate.version) {
      return fail(409, 'STALE_VERSION', 'review snapshot version is stale', { version: 'stale' });
    }
    if (candidate.status === 'confirmed') {
      return fail(409, 'ALREADY_CONFIRMED', '候选已确认，不能重新扫');
    }
    if (candidate.review_status === 'pending') {
      return fail(409, 'REVIEW_PENDING', '候选复核进行中');
    }
    for (const member of candidate.members) {
      const host = hostById(member.host_id);
      if (!host) continue;
      if (host.status === 'disabled') {
        return fail(409, 'HOST_DISABLED', '成员主机已禁用，不能发起复核');
      }
      if (host.status !== 'approved') {
        return fail(409, 'HOST_NOT_APPROVED', '成员主机尚未批准，不能发起复核');
      }
    }

    state.recheckCounter += 1;
    const runId = newRunId();
    const now = nowIso();
    const targetResults: TargetResult[] = candidate.members.map((member, index) => ({
      job_id: newUuid(5, state.runCounter * 100 + index + 1),
      step_key: 'recheck',
      target_id: member.host_id,
      target_type: 'host',
      action_key: 'recheck',
      state: 'succeeded',
      attempt: 1,
      result_id: newUuid(6, state.runCounter * 100 + index + 1),
      outcome: 'succeeded',
      result: resultPayload({ observations: [] }),
      dispatched_at: now,
      completed_at: now,
    }));
    state.runs[runId] = {
      run: {
        id: runId,
        template_id: IDS.templateDiscovery,
        template_version: 1,
        state: 'succeeded',
        allowed_partial: true,
        created_by: auth.user.id,
        created_at: now,
        updated_at: now,
        started_at: now,
        completed_at: now,
        discovery_finalized_at: now,
      },
      steps: [
        {
          id: newUuid(7, state.runCounter),
          step_key: 'recheck',
          position: 0,
          state: 'succeeded',
          attempt: 1,
          started_at: now,
          completed_at: now,
        },
      ],
      target_results: targetResults,
      summary: summarizeTargets(targetResults),
    };
    const expires = new Date(Date.now() + 5 * 60 * 1000).toISOString();
    candidate.review_run_id = runId;
    candidate.version += 1;
    candidate.status = 'reviewed';
    candidate.review_requested_at = now;
    candidate.reviewed_at = now;
    candidate.review_expires_at = expires;
    candidate.expires_at = expires;
    candidate.updated_at = now;
    candidate.review_status = candidateNeedsRecheck(candidate) ? 'failed' : 'passed';
    const data = { run_id: runId };
    saveIdempotency('recheck', request, body, 202, data);
    return ok(data, 202);
  }),

  http.post(apiUrl('/candidates/:id/confirm'), async ({ request, params }) => {
    const body = await readBody<Record<string, unknown>>(request);
    log(request, body);
    const auth = authorize('candidate.confirm');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const idemKey = requireIdempotency(request);
    if (idemKey) return idemKey;
    const idem = checkIdempotency('confirm', request, body);
    if (idem?.conflict) return idemConflict();
    if (idem?.replay) return idemReplay(idem.replay);

    const candidate = state.candidates.find((item) => item.id === params.id);
    if (!candidate || !candidateVisibleTo(candidate, auth)) {
      return fail(404, 'NOT_FOUND', '候选不存在或不在当前授权范围');
    }
    if (!body || typeof body !== 'object' || Array.isArray(body)) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确');
    }
    const allowedKeys = ['version', 'name', 'topology', 'expected_members'];
    const extraKeys = Object.keys(body).filter((key) => !allowedKeys.includes(key));
    if (extraKeys.length > 0) {
      const fields: Record<string, string> = {};
      for (const key of extraKeys) {
        fields[key] = key === 'private_key' ? '不接受私钥' : '不支持的字段';
      }
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    }
    const fields: Record<string, string> = {};
    if (
      typeof body.version !== 'number' ||
      !Number.isInteger(body.version) ||
      body.version < 1
    ) {
      fields.version = 'version 必须是大于等于 1 的整数';
    }
    if (typeof body.name !== 'string' || body.name.trim().length === 0) {
      fields.name = '请填写集群名称';
    } else if (body.name.trim().length > 128) {
      fields.name = '集群名称不能超过 128 字符';
    }
    if (!['standalone', 'replication', 'cluster'].includes(String(body.topology))) {
      fields.topology = '拓扑只能是 standalone、replication 或 cluster';
    }
    if (!Array.isArray(body.expected_members) || body.expected_members.length === 0) {
      fields.expected_members = '至少确认一个期望成员';
    } else if (
      body.expected_members.some((item) => typeof item !== 'string' || !validMemberKey(item))
    ) {
      fields.expected_members = '期望成员格式必须为 host_id:port';
    } else if (new Set(body.expected_members).size !== body.expected_members.length) {
      fields.expected_members = '期望成员不能重复';
    }
    if (Object.keys(fields).length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    }

    if (candidate.status === 'confirmed' && candidate.confirmed_cluster_id) {
      const data = { cluster_id: candidate.confirmed_cluster_id };
      saveIdempotency('confirm', request, body, 200, data);
      return ok(data, 200);
    }
    if (body.version !== candidate.version) {
      return fail(409, 'STALE_REVIEW', 'review snapshot version is stale', {
        version: 'stale',
      });
    }
    if (candidate.status === 'pending_review') {
      return fail(409, 'REVIEW_REQUIRED', '候选尚未完成复核，请先重新扫');
    }
    if (candidate.review_status === 'pending') {
      return fail(409, 'REVIEW_PENDING', '候选复核进行中');
    }
    const expiryRaw = candidate.expires_at ?? candidate.review_expires_at;
    const expiryMs = expiryRaw ? Date.parse(expiryRaw) : NaN;
    if (Number.isNaN(expiryMs) || expiryMs <= Date.now()) {
      return fail(409, 'STALE_REVIEW', 'review snapshot version or expiry is stale; recheck is required', {
        version: 'stale',
      });
    }
    if (candidate.review_status !== 'passed') {
      const blocking = candidateBlockingConflict(candidate) || 'REVIEW_FAILED';
      return fail(409, 'VALIDATION_FAILED', 'candidate has blocking conflicts and cannot be confirmed', {
        conflicts: blocking,
      });
    }
    const blocking = candidateBlockingConflict(candidate);
    if (blocking) {
      return fail(409, 'VALIDATION_FAILED', 'candidate has blocking conflicts and cannot be confirmed', {
        conflicts: blocking,
      });
    }
    if (body.topology !== candidate.topology) {
      return fail(409, 'TOPOLOGY_MISMATCH', '确认拓扑与候选观测不一致');
    }
    const observedKeys = new Set(candidate.members.map((member) => memberKey(member)));
    const expected = body.expected_members as string[];
    if (expected.some((key) => !observedKeys.has(key))) {
      return fail(409, 'MEMBER_MISMATCH', '期望成员必须来自本次复核观测', {
        expected_members: '包含未观测成员',
      });
    }
    const expectedSet = new Set(expected);
    const allObservedExpected = [...observedKeys].every((key) => expectedSet.has(key));
    if (
      !allObservedExpected ||
      (body.topology === 'standalone' && expected.length !== observedKeys.size)
    ) {
      return fail(409, 'MEMBER_MISMATCH', '期望成员必须完整覆盖本次复核成员', {
        expected_members:
          body.topology === 'standalone'
            ? '单机部署必须显式确认全部已观测成员'
            : '期望成员与复核观测不一致',
      });
    }

    state.confirmCounter += 1;
    const cluster = builtCreatedCluster(
      candidate,
      String(body.name).trim(),
      body.topology as 'standalone' | 'replication' | 'cluster',
      expected,
      auth,
    );
    state.clusters[cluster.id] = cluster;
    candidate.status = 'confirmed';
    candidate.confirmed_cluster_id = cluster.id;
    candidate.updated_at = nowIso();
    const data = { cluster_id: cluster.id };
    saveIdempotency('confirm', request, body, 201, data);
    return ok(data, 201);
  }),

  // ---------- Clusters, proxy groups, reconcile ----------
  http.get(apiUrl('/clusters'), ({ request }) => {
    log(request);
    const auth = authorize('cluster.read');
    if (!isAuth(auth)) return auth;
    const url = new URL(request.url);
    const projectId = url.searchParams.get('project_id');
    const idcId = url.searchParams.get('idc_id');
    let items: ClusterSummary[] = Object.values(state.clusters)
      .filter((cluster) => clusterVisibleTo(cluster, auth))
      .map(toClusterSummary);
    if (projectId) items = items.filter((cluster) => cluster.project_id === projectId);
    if (idcId) items = items.filter((cluster) => cluster.idc_id === idcId);
    const page = paginate(items, request);
    return ok(page);
  }),

  http.get(apiUrl('/clusters/:id'), ({ request, params }) => {
    log(request);
    const auth = authorize('cluster.read');
    if (!isAuth(auth)) return auth;
    const cluster = state.clusters[String(params.id)];
    if (!cluster || !clusterVisibleTo(cluster, auth)) {
      return fail(404, 'NOT_FOUND', '集群不存在或不在当前授权范围');
    }
    return ok(clone(cluster));
  }),

  http.post(apiUrl('/clusters/:id/detach'), async ({ request, params }) => {
    const body = await readBody<{ reason?: unknown }>(request);
    log(request, body);
    const auth = authorize('cluster.detach');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const idemKey = requireIdempotency(request);
    if (idemKey) return idemKey;
    const idem = checkIdempotency('detach-cluster', request, body ?? {});
    if (idem?.conflict) return idemConflict();
    if (idem?.replay) return idemReplay(idem.replay);
    const cluster = state.clusters[String(params.id)];
    if (!cluster || !clusterVisibleTo(cluster, auth)) {
      return fail(404, 'NOT_FOUND', '集群不存在或不在当前授权范围');
    }
    if (body && typeof body === 'object' && !Array.isArray(body)) {
      const extraKeys = Object.keys(body).filter((key) => key !== 'reason');
      if (extraKeys.length > 0) {
        return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
          reason: `不支持的字段：${extraKeys.join(', ')}`,
        });
      }
      if (body.reason !== undefined) {
        if (typeof body.reason !== 'string' || body.reason.length > 255) {
          return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
            reason: '解除原因必须是不超过 255 字符的字符串',
          });
        }
      }
    } else if (body !== null) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确');
    }
    if (cluster.instances.some((instance) => instance.management_state === 'isolated')) {
      return fail(409, 'IDENTITY_CONFLICT', '存在隔离实例，禁止解除集群关联，请先完成实例对账');
    }
    if (cluster.status !== 'detached') {
      cluster.status = 'detached';
      cluster.detached_at = nowIso();
      cluster.detach_reason = typeof body?.reason === 'string' ? body.reason.trim() : '';
      cluster.updated_at = nowIso();
    }
    const data = { cluster_id: cluster.id, detached: true };
    saveIdempotency('detach-cluster', request, body ?? {}, 200, data);
    return ok(data);
  }),

  http.post(apiUrl('/proxy-groups/:id/detach'), async ({ request, params }) => {
    const body = await readBody<{ reason?: unknown }>(request);
    log(request, body);
    const auth = authorize('cluster.detach');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const idemKey = requireIdempotency(request);
    if (idemKey) return idemKey;
    const idem = checkIdempotency('detach-proxy-group', request, body ?? {});
    if (idem?.conflict) return idemConflict();
    if (idem?.replay) return idemReplay(idem.replay);
    if (body && typeof body === 'object' && !Array.isArray(body)) {
      const extraKeys = Object.keys(body).filter((key) => key !== 'reason');
      if (extraKeys.length > 0) {
        return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
          reason: `不支持的字段：${extraKeys.join(', ')}`,
        });
      }
      if (body.reason !== undefined) {
        if (typeof body.reason !== 'string' || body.reason.length > 255) {
          return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
            reason: '解除原因必须是不超过 255 字符的字符串',
          });
        }
      }
    } else if (body !== null) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确');
    }
    let foundCluster: ClusterDetail | null = null;
    let foundGroup: ClusterDetail['proxies'][number] | null = null;
    for (const cluster of Object.values(state.clusters)) {
      if (!clusterVisibleTo(cluster, auth)) continue;
      const group = cluster.proxies.find((item) => item.id === params.id);
      if (group) {
        foundCluster = cluster;
        foundGroup = group;
        break;
      }
    }
    if (!foundCluster || !foundGroup) {
      return fail(404, 'NOT_FOUND', '代理组不存在或不在当前授权范围');
    }
    if (foundCluster.instances.some((instance) => instance.management_state === 'isolated')) {
      return fail(409, 'IDENTITY_CONFLICT', '存在隔离实例，禁止解除代理关联');
    }
    if (foundGroup.status !== 'detached') {
      foundGroup.status = 'detached';
      foundCluster.updated_at = nowIso();
    }
    const data = { proxy_group_id: foundGroup.id, detached: true };
    saveIdempotency('detach-proxy-group', request, body ?? {}, 200, data);
    return ok(data);
  }),

  http.post(apiUrl('/instances/:id/reconcile'), async ({ request, params }) => {
    const body = await readBody<{
      decision?: unknown;
      version?: unknown;
      reason?: unknown;
    }>(request);
    log(request, body);
    const auth = authorize('instance.reconcile');
    if (!isAuth(auth)) return auth;
    const csrf = requireCsrf(request);
    if (csrf) return csrf;
    const idemKey = requireIdempotency(request);
    if (idemKey) return idemKey;
    const idem = checkIdempotency('reconcile', request, body);
    if (idem?.conflict) return idemConflict();
    if (idem?.replay) return idemReplay(idem.replay);

    if (!body || typeof body !== 'object' || Array.isArray(body)) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确');
    }
    const extraKeys = Object.keys(body).filter(
      (key) => !['decision', 'version', 'reason'].includes(key),
    );
    if (extraKeys.length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', {
        decision: `不支持的字段：${extraKeys.join(', ')}`,
      });
    }
    const fields: Record<string, string> = {};
    if (!['same_instance', 'replacement'].includes(String(body.decision))) {
      fields.decision = 'decision 只能是 same_instance 或 replacement';
    }
    if (
      typeof body.version !== 'number' ||
      !Number.isInteger(body.version) ||
      body.version < 1
    ) {
      fields.version = 'version 必须是大于等于 1 的整数';
    }
    if (body.reason !== undefined) {
      if (typeof body.reason !== 'string' || body.reason.length > 500) {
        fields.reason = 'reason 必须是不超过 500 字符的字符串';
      }
    }
    if (Object.keys(fields).length > 0) {
      return fail(422, 'VALIDATION_ERROR', '请求参数不正确', fields);
    }
    let foundCluster: ClusterDetail | null = null;
    let foundInstance: ClusterInstance | null = null;
    for (const cluster of Object.values(state.clusters)) {
      if (!clusterVisibleTo(cluster, auth)) continue;
      const instance = cluster.instances.find((item) => item.id === params.id);
      if (instance) {
        foundCluster = cluster;
        foundInstance = instance;
        break;
      }
    }
    if (!foundCluster || !foundInstance) {
      return fail(404, 'NOT_FOUND', '实例不存在或不在当前授权范围');
    }
    if (foundInstance.management_state !== 'isolated') {
      return fail(409, 'INVALID_STATE', '仅隔离状态实例需要身份对账');
    }
    if (body.version !== foundInstance.binding_version) {
      return fail(409, 'STALE_VERSION', '实例绑定版本已变化，请重新加载', {
        version: 'stale',
      });
    }
    const now = nowIso();
    if (body.decision === 'same_instance') {
      foundInstance.management_state = 'active';
      delete foundInstance.isolation_reason;
      foundInstance.freshness = { state: 'fresh', last_observed_at: now };
      foundInstance.observed_at = now;
      foundCluster.binding_version = Math.max(
        foundCluster.binding_version,
        foundInstance.binding_version,
      );
      foundCluster.freshness = { state: 'fresh', last_observed_at: now };
      foundCluster.updated_at = now;
      const data = {
        instance_id: foundInstance.id,
        decision: 'same_instance' as const,
        binding_version: foundInstance.binding_version,
      };
      saveIdempotency('reconcile', request, body, 200, data);
      return ok(data);
    }
    const oldInstance = foundInstance;
    const reason = typeof body.reason === 'string' ? body.reason.trim() : '';
    oldInstance.management_state = 'retired';
    oldInstance.isolation_reason = reason || '确认替换实例，旧实例退役';
    const replacement: ClusterInstance = {
      ...clone(oldInstance),
      id: newInstanceId(),
      management_state: 'active',
      binding_version: 1,
      observed_at: now,
      freshness: { state: 'fresh', last_observed_at: now },
    };
    delete replacement.isolation_reason;
    foundCluster.instances.push(replacement);
    for (const shard of foundCluster.shards) {
      if (shard.master.id === oldInstance.id) shard.master = replacement;
      const index = shard.replicas.findIndex((item) => item.id === oldInstance.id);
      if (index >= 0) shard.replicas[index] = replacement;
    }
    foundCluster.instance_count = foundCluster.instances.filter(
      (item) => item.management_state !== 'retired',
    ).length;
    foundCluster.freshness = { state: 'fresh', last_observed_at: now };
    foundCluster.updated_at = now;
    const data = {
      instance_id: oldInstance.id,
      decision: 'replacement' as const,
      new_instance_id: replacement.id,
      binding_version: replacement.binding_version,
    };
    saveIdempotency('reconcile', request, body, 200, data);
    return ok(data);
  }),
];
