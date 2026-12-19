import { CONTRACT_ROLE_ACTIONS } from '@/api/schema';
import type {
  AuditEvent,
  Candidate,
  CandidateConflict,
  CandidateMember,
  CandidateProxy,
  Certificate,
  ClusterDetail,
  ClusterInstance,
  ClusterSummary,
  Connection,
  Grant,
  ProxyGroup,
  Host,
  IDC,
  RoleView,
  Run,
  RunDetail,
  SessionView,
  SystemStatus,
  TargetResult,
  User,
} from '@/api/schema';

export function resultPayload(value: Record<string, unknown>): NonNullable<TargetResult['result']> {
  // The real contract types `result` as a free-form object; openapi-typescript emits
  // Record<string, never> without additionalProperties, so adapt at the boundary.
  return value as unknown as NonNullable<TargetResult['result']>;
}

export const IDS = {
  idc1: '10000000-0000-4000-8000-000000000001',
  idc2: '10000000-0000-4000-8000-000000000009',
  projectA: 'proj-a',
  projectB: 'proj-b',
  userAdmin: '10000000-0000-4000-8000-000000000011',
  userDba: '10000000-0000-4000-8000-000000000010',
  userReadonly: '10000000-0000-4000-8000-000000000012',
  userMustChange: '10000000-0000-4000-8000-000000000013',
  hostPending: '10000000-0000-4000-8000-000000000001',
  hostMismatch: '10000000-0000-4000-8000-000000000002',
  hostAwaiting: '10000000-0000-4000-8000-000000000003',
  hostOnline: '10000000-0000-4000-8000-000000000004',
  hostOnlineB: '10000000-0000-4000-8000-000000000005',
  hostOffline: '10000000-0000-4000-8000-000000000006',
  hostDisabled: '10000000-0000-4000-8000-000000000007',
  hostCross: '10000000-0000-4000-8000-000000000099',
  failConnect: '10000000-0000-4000-8000-000000000050',
  failDisk: '10000000-0000-4000-8000-000000000051',
  unknownTarget: '10000000-0000-4000-8000-000000000052',
  runRealExample: '20000000-0000-4000-8000-000000000001',
  runDiscoveryDone: '20000000-0000-4000-8000-000000000101',
  runDiscoveryPartial: '20000000-0000-4000-8000-000000000102',
  runDiscoveryReview: '20000000-0000-4000-8000-000000000103',
  runRunning: '20000000-0000-4000-8000-000000000104',
  templateDiscovery: '11111111-1111-4111-8111-111111111111',
  clusterA: '40000000-0000-4000-8000-000000000001',
  clusterB: '40000000-0000-4000-8000-000000000002',
  clusterConflict: '40000000-0000-4000-8000-000000000003',
  clusterOffline: '40000000-0000-4000-8000-000000000004',
  clusterRoleFlip: '40000000-0000-4000-8000-000000000005',
  candStandalone: '30000000-0000-4000-8000-000000000011',
  candReplica: '30000000-0000-4000-8000-000000000012',
  candProxyUnknown: '30000000-0000-4000-8000-000000000013',
  candSlotGap: '30000000-0000-4000-8000-000000000014',
  candMulti: '30000000-0000-4000-8000-000000000015',
  candIncomplete: '30000000-0000-4000-8000-000000000016',
  instAMaster: '42000000-0000-4000-8000-000000000101',
  instAReplica: '42000000-0000-4000-8000-000000000102',
  instBMaster: '42000000-0000-4000-8000-000000000103',
  instCMaster: '42000000-0000-4000-8000-000000000104',
  instCReplica: '42000000-0000-4000-8000-000000000105',
  instNorth: '42000000-0000-4000-8000-0000000000b1',
  instIsolated: '42000000-0000-4000-8000-000000000003',
  instOffline1: '42000000-0000-4000-8000-0000000000d1',
  instFlip1: '42000000-0000-4000-8000-0000000000e1',
  instFlip2: '42000000-0000-4000-8000-0000000000e2',
  proxyGroup2: '43000000-0000-4000-8000-000000000002',
  proxyGroupConflict: '43000000-0000-4000-8000-000000000003',
  instRetired: '42000000-0000-4000-8000-0000000000f1',
} as const;

/** Real backend x-role-actions matrix (generated from the contract). */
export const ACTION_SETS: Record<'admin' | 'dba' | 'readonly', string[]> = {
  admin: [...CONTRACT_ROLE_ACTIONS.admin],
  dba: [...CONTRACT_ROLE_ACTIONS.dba],
  readonly: [...CONTRACT_ROLE_ACTIONS.readonly],
};

export const TEST_USERS = {
  admin: {
    username: 'admin',
    password: 'admin-pass',
    role: 'admin' as const,
    mustChangePassword: false,
  },
  dba: {
    username: 'dba',
    password: 'dba-pass',
    role: 'dba' as const,
    mustChangePassword: false,
  },
  readonly: {
    username: 'readonly',
    password: 'readonly-pass',
    role: 'readonly' as const,
    mustChangePassword: false,
  },
  mustChange: {
    username: 'must-change',
    password: 'initial-pass',
    role: 'dba' as const,
    mustChangePassword: true,
  },
} as const;

export type TestUserKey = keyof typeof TEST_USERS;

export function actionsFor(key: TestUserKey): string[] {
  return [...ACTION_SETS[TEST_USERS[key].role]];
}

export function grantsFor(key: TestUserKey): Grant[] {
  const role = TEST_USERS[key].role;
  if (role === 'admin') {
    return [
      { action: '*', project_id: IDS.projectA, idc_id: IDS.idc1, target_id: '', expires_at: null },
      { action: '*', project_id: IDS.projectB, idc_id: IDS.idc2, target_id: '', expires_at: null },
    ];
  }
  return [
    { action: '*', project_id: IDS.projectA, idc_id: IDS.idc1, target_id: '', expires_at: null },
  ];
}

export function makeUser(key: TestUserKey): User {
  const info = TEST_USERS[key];
  const id =
    key === 'admin'
      ? IDS.userAdmin
      : key === 'dba'
        ? IDS.userDba
        : key === 'readonly'
          ? IDS.userReadonly
          : IDS.userMustChange;
  return {
    id,
    username: info.username,
    role: info.role,
    must_change_password: info.mustChangePassword,
  };
}

export function makeSession(key: TestUserKey): SessionView {
  return {
    user: makeUser(key),
    actions: actionsFor(key),
    scopes: grantsFor(key).map((grant) => ({ ...grant })),
    features: { discovery: true },
    csrf_token: 'test-csrf-token',
    expires_at: '2030-01-01T00:00:00Z',
  };
}

export const IDCS: IDC[] = [
  {
    id: IDS.idc1,
    name: '华东一区',
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  },
  {
    id: IDS.idc2,
    name: '华北一区',
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-01T00:00:00Z',
  },
];

function makeFingerprint(seed: string): string {
  const hex = '0123456789abcdef';
  let out = '';
  for (let i = 0; i < 64; i += 1) {
    out += hex[(seed.charCodeAt(i % seed.length) + i * 7) % 16];
  }
  return out;
}

export const FP = {
  pendingRegister: makeFingerprint('pending-register'),
  mismatchRuntime: makeFingerprint('mismatch-runtime'),
  mismatchConnection: makeFingerprint('mismatch-connection'),
  awaitingRegister: makeFingerprint('awaiting-register'),
  onlineRuntime: makeFingerprint('online-runtime'),
  onlineRegister: makeFingerprint('online-register'),
  onlineBRuntime: makeFingerprint('online-b-runtime'),
  offlineRuntime: makeFingerprint('offline-runtime'),
  disabledRegister: makeFingerprint('disabled-register'),
  crossRuntime: makeFingerprint('cross-runtime'),
} as const;

function cert(
  hostId: string,
  purpose: Certificate['purpose'],
  fingerprint: string,
  overrides: Partial<Certificate> = {},
): Certificate {
  return {
    id: `cert-${hostId.slice(-4)}-${purpose}-${overrides.revoked_at ? 'revoked' : 'active'}`,
    host_id: hostId,
    fingerprint,
    purpose,
    not_before: purpose === 'runtime' ? '2026-12-17T08:00:00Z' : '2026-12-15T08:00:00Z',
    not_after: purpose === 'runtime' ? '2027-06-17T08:00:00Z' : '2027-01-15T08:00:00Z',
    registered_at: '2026-12-15T08:00:00Z',
    registered_by: IDS.userAdmin,
    revoked_at: null,
    revoked_by: '',
    ...overrides,
  };
}

function connection(overrides: Partial<Connection> = {}): Connection {
  return {
    status: 'never_connected',
    online: false,
    epoch: 0,
    gateway_id: '',
    last_seen: null,
    certificate_fingerprint: '',
    ...overrides,
  };
}

const baseHost = {
  idc_id: IDS.idc1,
  rack_id: 'rack-a1',
  mode: 'shared' as const,
  maintenance: false,
  agent_version: '0.1.0-dev',
  protocol_major: 1,
  protocol_minor: 0,
  capabilities: ['discovery'],
  created_at: '2026-12-10T00:00:00Z',
  updated_at: '2026-12-17T09:00:00Z',
  approved_at: null as string | null,
  approved_by: '',
  disabled_at: null as string | null,
  disabled_by: '',
  has_runtime_certificate: false,
};

export const HOSTS: Host[] = [
  {
    ...baseHost,
    id: IDS.hostPending,
    name: 'host-pending',
    rack_id: 'rack-a1',
    status: 'pending_approval',
    connection: connection(),
    certificates: [cert(IDS.hostPending, 'register', FP.pendingRegister)],
  },
  {
    ...baseHost,
    id: IDS.hostMismatch,
    name: 'host-cert-mismatch',
    rack_id: 'rack-a2',
    status: 'approved',
    approved_at: '2026-12-17T08:05:00Z',
    approved_by: IDS.userAdmin,
    has_runtime_certificate: true,
    connection: connection({
      status: 'online',
      online: true,
      epoch: 2,
      gateway_id: 'gateway-1',
      last_seen: '2026-12-18T08:00:25Z',
      certificate_fingerprint: FP.mismatchConnection,
    }),
    certificates: [
      cert(IDS.hostMismatch, 'runtime', FP.mismatchRuntime),
      cert(IDS.hostMismatch, 'register', FP.mismatchRuntime, {
        revoked_at: '2026-12-17T08:05:00Z',
        revoked_by: 'system:rotation',
      }),
    ],
  },
  {
    ...baseHost,
    id: IDS.hostAwaiting,
    name: 'host-awaiting-cert',
    rack_id: 'rack-a3',
    status: 'approved',
    approved_at: '2026-12-17T08:10:00Z',
    approved_by: IDS.userAdmin,
    has_runtime_certificate: false,
    connection: connection(),
    certificates: [cert(IDS.hostAwaiting, 'register', FP.awaitingRegister)],
  },
  {
    ...baseHost,
    id: IDS.hostOnline,
    name: 'host-online-1',
    rack_id: 'rack-a4',
    status: 'approved',
    approved_at: '2026-12-17T08:15:00Z',
    approved_by: IDS.userAdmin,
    has_runtime_certificate: true,
    connection: connection({
      status: 'online',
      online: true,
      epoch: 3,
      gateway_id: 'gateway-1',
      last_seen: '2026-12-18T08:00:25Z',
      certificate_fingerprint: FP.onlineRuntime,
    }),
    certificates: [
      cert(IDS.hostOnline, 'runtime', FP.onlineRuntime),
      cert(IDS.hostOnline, 'register', FP.onlineRegister, {
        revoked_at: '2026-12-17T08:15:00Z',
        revoked_by: 'system:rotation',
      }),
    ],
  },
  {
    ...baseHost,
    id: IDS.hostOnlineB,
    name: 'host-online-2',
    rack_id: 'rack-a5',
    status: 'approved',
    approved_at: '2026-12-17T08:20:00Z',
    approved_by: IDS.userAdmin,
    has_runtime_certificate: true,
    connection: connection({
      status: 'online',
      online: true,
      epoch: 2,
      gateway_id: 'gateway-1',
      last_seen: '2026-12-18T08:00:20Z',
      certificate_fingerprint: FP.onlineBRuntime,
    }),
    certificates: [cert(IDS.hostOnlineB, 'runtime', FP.onlineBRuntime)],
  },
  {
    ...baseHost,
    id: IDS.hostOffline,
    name: 'host-offline',
    rack_id: 'rack-a6',
    status: 'approved',
    approved_at: '2026-12-17T08:25:00Z',
    approved_by: IDS.userAdmin,
    has_runtime_certificate: true,
    connection: connection({
      status: 'unknown',
      online: false,
      epoch: 5,
      gateway_id: 'gateway-1',
      last_seen: '2026-12-17T09:55:00Z',
      certificate_fingerprint: FP.offlineRuntime,
    }),
    certificates: [cert(IDS.hostOffline, 'runtime', FP.offlineRuntime)],
  },
  {
    ...baseHost,
    id: IDS.hostDisabled,
    name: 'host-disabled',
    rack_id: 'rack-a7',
    status: 'disabled',
    approved_at: '2026-12-10T08:00:00Z',
    approved_by: IDS.userAdmin,
    disabled_at: '2026-12-16T08:00:00Z',
    disabled_by: IDS.userAdmin,
    has_runtime_certificate: false,
    connection: connection({
      status: 'disabled',
      online: false,
      epoch: 1,
      last_seen: '2026-12-16T07:59:00Z',
    }),
    certificates: [cert(IDS.hostDisabled, 'register', FP.disabledRegister)],
  },
  {
    ...baseHost,
    id: IDS.hostCross,
    idc_id: IDS.idc2,
    name: 'cross-scope-host',
    rack_id: 'rack-b1',
    status: 'approved',
    approved_at: '2026-12-17T08:30:00Z',
    approved_by: IDS.userAdmin,
    has_runtime_certificate: true,
    connection: connection({
      status: 'online',
      online: true,
      epoch: 1,
      gateway_id: 'gateway-2',
      last_seen: '2026-12-18T08:00:00Z',
      certificate_fingerprint: FP.crossRuntime,
    }),
    certificates: [cert(IDS.hostCross, 'runtime', FP.crossRuntime)],
  },
];

export const SYSTEM_STATUS: SystemStatus = {
  version: '0.1.0-dev',
  role: 'api',
  roles: ['api'],
  started_at: '2026-12-17T08:00:00Z',
  uptime_seconds: 42,
  ready: true,
  features: {
    automation: false,
    data: false,
    deployment: false,
    discovery: true,
    monitoring: false,
    operations: false,
    self_service: false,
  },
  dependencies: {
    database: {
      status: 'ok',
      driver: 'postgres',
      migrations: {
        driver: 'postgres',
        current_version: 1,
        latest_version: 1,
        applied_count: 1,
        pending_count: 0,
        compatible: true,
        reason: 'ok',
      },
    },
  },
  migrations: {
    driver: 'postgres',
    current_version: 1,
    latest_version: 1,
    applied_count: 1,
    pending_count: 0,
    compatible: true,
    reason: 'ok',
  },
};

function grant(
  action: string,
  projectId: string,
  idcId: string,
  targetId = '',
  expiresAt: string | null = null,
): Grant {
  return { action, project_id: projectId, idc_id: idcId, target_id: targetId, expires_at: expiresAt };
}

export const ROLES: RoleView[] = [
  {
    id: '10000000-0000-4000-8000-000000000020',
    account_id: IDS.userAdmin,
    username: 'admin',
    role: 'admin',
    auth_version: 3,
    account_disabled: false,
    grants: [grant('*', IDS.projectA, IDS.idc1), grant('*', IDS.projectB, IDS.idc2)],
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-17T08:00:00Z',
  },
  {
    id: '10000000-0000-4000-8000-000000000021',
    account_id: IDS.userDba,
    username: 'dba',
    role: 'dba',
    auth_version: 2,
    account_disabled: false,
    grants: [grant('*', IDS.projectA, IDS.idc1)],
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-17T08:00:00Z',
  },
  {
    id: '10000000-0000-4000-8000-000000000022',
    account_id: IDS.userReadonly,
    username: 'readonly',
    role: 'readonly',
    auth_version: 1,
    account_disabled: false,
    grants: [grant('*', IDS.projectA, IDS.idc1)],
    created_at: '2026-12-01T00:00:00Z',
    updated_at: '2026-12-17T08:00:00Z',
  },
];

export const AUDIT_EVENTS: AuditEvent[] = [
  {
    id: '10000000-0000-4000-8000-000000000041',
    request_id: 'req-discovery-01',
    actor_id: IDS.userDba,
    actor_name: 'dba',
    action: 'discovery.submit',
    target_id: IDS.runDiscoveryDone,
    target_type: 'workflow_run',
    idc_id: IDS.idc1,
    project_id: IDS.projectA,
    result: 'success',
    reason_code: '',
    occurred_at: '2026-12-18T08:01:00Z',
  },
  {
    id: '10000000-0000-4000-8000-000000000042',
    request_id: 'req-denied-01',
    actor_id: IDS.userDba,
    actor_name: 'dba',
    action: 'discovery.submit',
    target_id: IDS.hostCross,
    target_type: 'host',
    idc_id: IDS.idc2,
    project_id: '',
    result: 'denied',
    reason_code: 'OUT_OF_SCOPE',
    occurred_at: '2026-12-18T08:00:30Z',
  },
  {
    id: '10000000-0000-4000-8000-000000000043',
    request_id: 'req-approve-01',
    actor_id: IDS.userAdmin,
    actor_name: 'admin',
    action: 'host.approve',
    target_id: IDS.hostPending,
    target_type: 'host',
    idc_id: IDS.idc1,
    project_id: IDS.projectA,
    result: 'success',
    reason_code: '',
    occurred_at: '2026-12-18T07:59:00Z',
  },
  {
    id: '10000000-0000-4000-8000-000000000044',
    request_id: 'req-approve-02',
    actor_id: IDS.userAdmin,
    actor_name: 'admin',
    action: 'host.approve',
    target_id: IDS.hostMismatch,
    target_type: 'host',
    idc_id: IDS.idc1,
    project_id: IDS.projectA,
    result: 'denied',
    reason_code: 'HOST_STATE_CONFLICT',
    occurred_at: '2026-12-18T07:58:00Z',
  },
];

const runBase = (
  id: string,
  state: Run['state'],
  overrides: Partial<Run> = {},
): Run => ({
  id,
  template_id: IDS.templateDiscovery,
  template_version: 1,
  state,
  allowed_partial: true,
  created_by: IDS.userDba,
  created_at: '2026-12-18T08:00:00Z',
  updated_at: '2026-12-18T08:01:12Z',
  started_at: '2026-12-18T08:00:01Z',
  completed_at: null,
  discovery_finalized_at: ['succeeded', 'partial', 'failed', 'needs_review', 'canceled'].includes(state)
    ? '2026-12-18T08:01:12Z' : null,
  ...overrides,
});

const stepBase = (
  id: string,
  stepKey: string,
  state: 'pending' | 'ready' | 'running' | 'succeeded' | 'failed' | 'skipped' | 'unknown',
  overrides: Partial<RunDetail['steps'][number]> = {},
): RunDetail['steps'][number] => ({
  id,
  step_key: stepKey,
  position: 0,
  state,
  attempt: 1,
  started_at: '2026-12-18T08:00:01Z',
  completed_at: '2026-12-18T08:01:12Z',
  ...overrides,
});

const targetBase = (
  jobId: string,
  targetId: string,
  state: RunDetail['target_results'][number]['state'],
  overrides: Partial<RunDetail['target_results'][number]> = {},
): RunDetail['target_results'][number] => ({
  job_id: jobId,
  step_key: 'discover',
  target_id: targetId,
  target_type: 'host',
  action_key: 'discover',
  state,
  attempt: 1,
  dispatched_at: '2026-12-18T08:00:02Z',
  completed_at: null,
  ...overrides,
});

export const RUNS: Record<string, RunDetail> = {
  [IDS.runRealExample]: {
    run: runBase(IDS.runRealExample, 'partial', {
      created_at: '2026-12-18T08:01:00Z',
      updated_at: '2026-12-18T08:01:12Z',
      started_at: '2026-12-18T08:01:01Z',
      completed_at: '2026-12-18T08:01:12Z',
      deadline_at: '2026-12-18T08:06:00Z',
    }),
    steps: [
      stepBase('20000000-0000-4000-8000-000000000002', 'discover', 'failed', {
        started_at: '2026-12-18T08:01:01Z',
        completed_at: '2026-12-18T08:01:12Z',
      }),
    ],
    target_results: [
      targetBase('20000000-0000-4000-8000-000000000003', IDS.hostMismatch, 'succeeded', {
        result_id: '30000000-0000-4000-8000-000000000001',
        outcome: 'succeeded',
        evidence_digest: '5c9c7f0e1b5f2a4a1f5e6a0f4d1b2c3d4e5f60718293a4b5c6d7e8f901234567',
        result: resultPayload({
          observations: [
            {
              endpoint: '127.0.0.1:6379',
              engine: 'redis',
              version: '7.2.4',
              port: 6379,
              role: 'master',
              completeness: 'complete',
            },
          ],
        }),
        dispatched_at: '2026-12-18T08:01:02Z',
        completed_at: '2026-12-18T08:01:03Z',
      }),
      targetBase('20000000-0000-4000-8000-000000000004', IDS.hostAwaiting, 'failed', {
        result_id: '30000000-0000-4000-8000-000000000002',
        outcome: 'failed',
        error_code: 'DISK_FULL',
        dispatched_at: '2026-12-18T08:01:02Z',
        completed_at: '2026-12-18T08:01:12Z',
      }),
    ],
    summary: { total: 2, pending: 0, succeeded: 1, failed: 1, unknown: 0 },
  },
  [IDS.runDiscoveryDone]: {
    run: runBase(IDS.runDiscoveryDone, 'succeeded', {
      created_at: '2026-12-18T08:00:00Z',
      updated_at: '2026-12-18T08:01:00Z',
      started_at: '2026-12-18T08:00:01Z',
      completed_at: '2026-12-18T08:01:00Z',
    }),
    steps: [
      stepBase('20000000-0000-4000-8000-000000000011', 'discover', 'succeeded', {
        completed_at: '2026-12-18T08:01:00Z',
      }),
    ],
    target_results: [
      targetBase('20000000-0000-4000-8000-000000000021', IDS.hostOnline, 'succeeded', {
        outcome: 'succeeded',
        result_id: '30000000-0000-4000-8000-000000000011',
        evidence_digest: makeFingerprint('evidence-online-1'),
        result: resultPayload({ observations: [{ endpoint: '10.0.0.11:6379', engine: 'redis', version: '7.2.5', role: 'standalone' }] }),
        completed_at: '2026-12-18T08:00:20Z',
      }),
      targetBase('20000000-0000-4000-8000-000000000022', IDS.hostOnlineB, 'succeeded', {
        outcome: 'succeeded',
        result_id: '30000000-0000-4000-8000-000000000012',
        evidence_digest: makeFingerprint('evidence-online-2'),
        result: resultPayload({ observations: [{ endpoint: '10.0.0.12:6379', engine: 'redis', version: '7.2.5', role: 'standalone' }] }),
        completed_at: '2026-12-18T08:00:40Z',
      }),
    ],
    summary: { total: 2, pending: 0, succeeded: 2, failed: 0, unknown: 0 },
  },
  [IDS.runDiscoveryPartial]: {
    run: runBase(IDS.runDiscoveryPartial, 'partial', {
      created_at: '2026-12-18T07:40:00Z',
      updated_at: '2026-12-18T07:45:00Z',
      started_at: '2026-12-18T07:40:01Z',
      completed_at: '2026-12-18T07:45:00Z',
    }),
    steps: [
      stepBase('20000000-0000-4000-8000-000000000012', 'discover', 'failed', {
        started_at: '2026-12-18T07:40:01Z',
        completed_at: '2026-12-18T07:45:00Z',
      }),
    ],
    target_results: [
      targetBase('20000000-0000-4000-8000-000000000023', IDS.hostOnline, 'succeeded', {
        outcome: 'succeeded',
        result_id: '30000000-0000-4000-8000-000000000013',
        result: resultPayload({ observations: [{ endpoint: '10.0.0.11:6379', engine: 'redis', version: '7.2.5' }] }),
        completed_at: '2026-12-18T07:40:20Z',
      }),
      targetBase('20000000-0000-4000-8000-000000000024', IDS.failConnect, 'failed', {
        outcome: 'failed',
        error_code: 'CONNECT_FAILED',
        completed_at: '2026-12-18T07:41:00Z',
      }),
      targetBase('20000000-0000-4000-8000-000000000025', IDS.failDisk, 'failed', {
        outcome: 'failed',
        error_code: 'DISK_FULL',
        completed_at: '2026-12-18T07:42:00Z',
      }),
      targetBase('20000000-0000-4000-8000-000000000026', IDS.hostCross, 'unknown', {
        outcome: 'unknown',
        error_code: 'WRITE_UNKNOWN',
        completed_at: '2026-12-18T07:45:00Z',
      }),
    ],
    summary: { total: 4, pending: 0, succeeded: 1, failed: 2, unknown: 1 },
  },
  [IDS.runDiscoveryReview]: {
    run: runBase(IDS.runDiscoveryReview, 'needs_review', {
      created_at: '2026-12-18T07:20:00Z',
      updated_at: '2026-12-18T07:25:00Z',
      started_at: '2026-12-18T07:20:01Z',
      completed_at: '2026-12-18T07:25:00Z',
    }),
    steps: [
      stepBase('20000000-0000-4000-8000-000000000013', 'discover', 'unknown', {
        started_at: '2026-12-18T07:20:01Z',
        completed_at: '2026-12-18T07:25:00Z',
      }),
    ],
    target_results: [
      targetBase('20000000-0000-4000-8000-000000000027', IDS.unknownTarget, 'unknown', {
        outcome: 'unknown',
        error_code: 'WRITE_UNKNOWN',
        completed_at: '2026-12-18T07:25:00Z',
      }),
    ],
    summary: { total: 1, pending: 0, succeeded: 0, failed: 0, unknown: 1 },
  },
  [IDS.runRunning]: {
    run: runBase(IDS.runRunning, 'running', {
      created_at: '2026-12-18T08:05:00Z',
      updated_at: '2026-12-18T08:05:02Z',
      started_at: '2026-12-18T08:05:01Z',
      completed_at: null,
    }),
    steps: [
      stepBase('20000000-0000-4000-8000-000000000014', 'discover', 'running', {
        started_at: '2026-12-18T08:05:01Z',
        completed_at: null,
      }),
    ],
    target_results: [
      targetBase('20000000-0000-4000-8000-000000000028', IDS.hostOnline, 'running', {
        dispatched_at: '2026-12-18T08:05:02Z',
        completed_at: null,
      }),
    ],
    summary: { total: 1, pending: 1, succeeded: 0, failed: 0, unknown: 0 },
  },
};

const member = (overrides: Partial<CandidateMember>): CandidateMember => ({
  host_id: IDS.hostOnline,
  host_name: 'host-online-1',
  idc_id: IDS.idc1,
  endpoint: '10.0.0.11:6379',
  probe_addr: '10.0.0.11:6379',
  port: 6379,
  engine: 'redis',
  version: '7.2.5',
  role: 'standalone',
  data_dir: '/data/redis/6379',
  node_id: '',
  completeness: 'complete',
  observed: true,
  issues: [],
  observed_at: '2026-12-18T08:00:00Z',
  ...overrides,
});

const proxy = (overrides: Partial<CandidateProxy>): CandidateProxy => ({
  host_id: IDS.hostOnline,
  host_name: 'host-online-1',
  idc_id: IDS.idc1,
  endpoint: '10.0.0.11:8080',
  port: 8080,
  engine: 'proxy',
  version: '1.0.0',
  role: 'proxy',
  backends: ['redis-cluster'],
  completeness: 'complete',
  observed_at: '2026-12-18T08:00:00Z',
  ...overrides,
});

const conflict = (overrides: Partial<CandidateConflict>): CandidateConflict => ({
  code: 'PROXY_UNASSOCIATED',
  message: '代理未关联，不阻塞后端确认',
  blocking: false,
  host_ids: [IDS.hostOnline],
  ...overrides,
});

const candidateBase = {
  project_id: IDS.projectA,
  engine: 'redis' as const,
  topology: 'standalone' as const,
  primary_idc_id: IDS.idc1,
  name_suggest: 'cache-candidate',
  version: 1,
  snapshot_digest: makeFingerprint('candidate-snapshot'),
  status: 'reviewed' as const,
  review_status: 'passed' as const,
  review_run_id: IDS.runDiscoveryDone,
  review_requested_at: '2026-12-18T07:50:00Z',
  reviewed_at: '2026-12-18T07:55:00Z',
  review_expires_at: '2030-01-01T00:00:00Z',
  expires_at: '2030-01-01T00:00:00Z',
  members: [] as CandidateMember[],
  proxies: [] as CandidateProxy[],
  conflicts: [] as CandidateConflict[],
  missing_members: [] as string[],
  slot_ranges: [] as { start: number; end: number }[],
  created_at: '2026-12-18T07:49:00Z',
  updated_at: '2026-12-18T07:55:00Z',
};

export const CANDIDATES: Candidate[] = [
  {
    ...candidateBase,
    id: IDS.candStandalone,
    run_id: IDS.runDiscoveryDone,
    version: 4,
    name_suggest: 'cache-a',
    topology: 'standalone',
    conflicts: [
      conflict({
        code: 'STANDALONE_REQUIRES_DECLARATION',
        message: '单机实例需显式声明并确认期望成员',
        blocking: false,
        detail: 'expected_members must explicitly declare the standalone member',
      }),
    ],
    members: [member({ role: 'master', process_start_time: '424242' })],
  },
  {
    ...candidateBase,
    id: IDS.candReplica,
    run_id: IDS.runDiscoveryDone,
    version: 3,
    name_suggest: 'orders-cache',
    topology: 'replication',
    conflicts: [],
    proxies: [proxy({})],
    members: [
      member({ role: 'master', endpoint: '10.0.0.11:6379', issues: [] }),
      member({
        host_id: IDS.hostOnlineB,
        host_name: 'host-online-2',
        endpoint: '10.0.0.12:6379',
        probe_addr: '10.0.0.12:6379',
        role: 'replica',
        issues: ['复制链路已由 INFO replication 核对'],
      }),
    ],
  },
  {
    ...candidateBase,
    id: IDS.candProxyUnknown,
    run_id: IDS.runDiscoveryDone,
    version: 2,
    name_suggest: 'session-cluster',
    topology: 'cluster',
    conflicts: [
      conflict({
        code: 'PROXY_UNASSOCIATED',
        message: '代理无法唯一匹配后端集群，保持未关联，不阻塞确认',
        blocking: false,
      }),
    ],
    proxies: [
      proxy({
        completeness: 'incomplete',
        backends: [],
        observed_at: '2026-12-18T07:59:00Z',
      }),
    ],
    members: [
      member({ role: 'master', endpoint: '10.0.0.11:6379' }),
      member({
        host_id: IDS.hostOnlineB,
        host_name: 'host-online-2',
        endpoint: '10.0.0.12:6379',
        role: 'master',
      }),
      member({
        host_id: IDS.hostOffline,
        host_name: 'host-offline',
        endpoint: '10.0.0.13:6379',
        role: 'master',
      }),
    ],
    slot_ranges: [
      { start: 0, end: 5460 },
      { start: 5461, end: 10922 },
      { start: 10923, end: 16383 },
    ],
  },
  {
    ...candidateBase,
    id: IDS.candSlotGap,
    run_id: IDS.runDiscoveryDone,
    version: 5,
    name_suggest: 'broken-cluster',
    topology: 'cluster',
    conflicts: [
      conflict({
        code: 'SLOT_GAP',
        message: 'Slot 5461–10922 缺失，16384 个 Slot 未完整覆盖',
        blocking: true,
        detail: 'slots 5461-10922 missing',
      }),
      conflict({ code: 'PROXY_UNASSOCIATED', blocking: false }),
    ],
    proxies: [proxy({ completeness: 'incomplete', backends: [] })],
    members: [
      member({ role: 'master', endpoint: '10.0.0.11:6379' }),
      member({
        host_id: IDS.hostOnlineB,
        host_name: 'host-online-2',
        endpoint: '10.0.0.12:6379',
        role: 'master',
      }),
    ],
    slot_ranges: [{ start: 0, end: 5460 }],
  },
  {
    ...candidateBase,
    id: IDS.candMulti,
    run_id: IDS.runDiscoveryPartial,
    review_run_id: IDS.runDiscoveryPartial,
    version: 1,
    name_suggest: 'multi-instance-host',
    topology: 'replication',
    conflicts: [
      conflict({
        code: 'SAME_HOST',
        message: '主从位于同一主机（历史观测，仅提示）',
        blocking: false,
      }),
      conflict({ code: 'PROXY_UNASSOCIATED', blocking: false }),
    ],
    proxies: [proxy({})],
    members: [
      member({ role: 'master', port: 6379, endpoint: '10.0.0.11:6379', data_dir: '/data/redis/6379' }),
      member({
        role: 'replica',
        port: 6380,
        endpoint: '10.0.0.11:6380',
        probe_addr: '10.0.0.11:6380',
        data_dir: '/data/redis/6380',
        issues: ['第二实例独立目录'],
      }),
    ],
  },
  {
    ...candidateBase,
    id: IDS.candIncomplete,
    run_id: IDS.runDiscoveryPartial,
    review_run_id: IDS.runDiscoveryPartial,
    version: 2,
    name_suggest: 'incomplete-cluster',
    topology: 'cluster',
    status: 'pending_review',
    review_status: 'pending',
    reviewed_at: null,
    review_expires_at: null,
    expires_at: null,
    missing_members: [IDS.hostOnlineB, 'host-missing-unauth'],
    conflicts: [
      conflict({
        code: 'MISSING_MEMBERS',
        message: '缺少成员，需要补扫后再复核',
        blocking: true,
        host_ids: [IDS.hostOnlineB, 'host-missing-unauth'],
        detail: '1 member missing from observation',
      }),
      conflict({
        code: 'INCOMPLETE_EVIDENCE',
        message: '部分成员缺少直接观测证据',
        blocking: true,
        host_ids: [IDS.hostOnline],
        detail: 'member observed=false',
      }),
      conflict({ code: 'PROXY_UNASSOCIATED', blocking: false }),
    ],
    proxies: [proxy({ completeness: 'incomplete', backends: [] })],
    members: [
      member({ role: 'master', endpoint: '10.0.0.11:6379' }),
      member({
        role: 'unknown',
        port: 6380,
        endpoint: '10.0.0.11:6380',
        probe_addr: '10.0.0.11:6380',
        observed: false,
        completeness: 'incomplete',
        issues: ['role', 'replica_of', 'node_id'],
        observed_at: null,
      }),
    ],
  },
];

const inst = (overrides: Partial<ClusterInstance>): ClusterInstance => ({
  id: '42000000-0000-4000-8000-000000000001',
  host_id: IDS.hostOnline,
  host_name: 'host-online-1',
  idc_id: IDS.idc1,
  cluster_id: IDS.clusterA,
  shard_id: '41000000-0000-4000-8000-000000000001',
  port: 6379,
  engine: 'redis',
  version: '7.2.5',
  role: 'master',
  observed_role: 'master',
  node_id: '',
  data_dir: '/data/redis/6379',
  management_state: 'active',
  binding_version: 2,
  observed_at: '2026-12-17T09:59:30Z',
  freshness: { state: 'fresh', last_observed_at: '2026-12-17T09:59:30Z' },
  ...overrides,
});

const proxyInstance = (
  overrides: Partial<{
    id: string;
    host_id: string;
    host_name: string;
    port: number;
    engine: string;
    version: string;
    management_state: 'active' | 'isolated' | 'retired';
    binding_version: number;
  }> = {},
) => ({
  id: '43000000-0000-4000-8000-000000001001',
  host_id: IDS.hostOnline,
  host_name: 'host-online-1',
  port: 8080,
  engine: 'proxy',
  version: '1.0.0',
  management_state: 'active' as const,
  binding_version: 1,
  ...overrides,
});

const proxyGroup = (overrides: Partial<ProxyGroup>): ProxyGroup => ({
  id: '43000000-0000-4000-8000-000000000001',
  name: 'proxy-group-1',
  status: 'active',
  binding_version: 1,
  instances: [proxyInstance()],
  ...overrides,
});

export const CLUSTER_A: ClusterDetail = {
  id: IDS.clusterA,
  project_id: IDS.projectA,
  idc_id: IDS.idc1,
  name: 'cache-prod',
  engine: 'redis',
  topology: 'cluster',
  status: 'active',
  binding_version: 2,
  shard_count: 3,
  instance_count: 6,
  freshness: { state: 'fresh', last_observed_at: '2026-12-17T09:59:30Z' },
  created_at: '2026-12-10T09:00:00Z',
  updated_at: '2026-12-17T09:59:30Z',
  detached_at: null,
  detach_reason: '',
  shards: [
    {
      id: '41000000-0000-4000-8000-000000000001',
      index: 0,
      slots: [{ start: 0, end: 5460 }],
      master: inst({
        id: IDS.instAMaster,
        role: 'master',
        observed_role: 'master',
        port: 6379,
      }),
      replicas: [
        inst({
          id: IDS.instAReplica,
          host_id: IDS.hostOnlineB,
          host_name: 'host-online-2',
          idc_id: IDS.idc1,
          port: 6379,
          role: 'replica',
          observed_role: 'replica',
          data_dir: '/data/redis/6379',
        }),
      ],
    },
    {
      id: '41000000-0000-4000-8000-000000000002',
      index: 1,
      slots: [{ start: 5461, end: 10922 }],
      master: inst({
        id: IDS.instBMaster,
        host_id: IDS.hostOnlineB,
        host_name: 'host-online-2',
        shard_id: '41000000-0000-4000-8000-000000000002',
        port: 6380,
      }),
      replicas: [],
    },
    {
      id: '41000000-0000-4000-8000-000000000003',
      index: 2,
      slots: [{ start: 10923, end: 16383 }],
      master: inst({
        id: IDS.instCMaster,
        shard_id: '41000000-0000-4000-8000-000000000003',
        port: 6381,
      }),
      replicas: [
        inst({
          id: IDS.instCReplica,
          host_id: IDS.hostOnlineB,
          host_name: 'host-online-2',
          shard_id: '41000000-0000-4000-8000-000000000003',
          port: 6381,
          role: 'replica',
          observed_role: 'replica',
        }),
      ],
    },
  ],
  instances: [
    inst({ id: IDS.instAMaster }),
    inst({
      id: IDS.instAReplica,
      host_id: IDS.hostOnlineB,
      host_name: 'host-online-2',
      port: 6379,
      role: 'replica',
      observed_role: 'replica',
    }),
    inst({
      id: IDS.instBMaster,
      host_id: IDS.hostOnlineB,
      host_name: 'host-online-2',
      shard_id: '41000000-0000-4000-8000-000000000002',
      port: 6380,
    }),
    inst({
      id: IDS.instCMaster,
      shard_id: '41000000-0000-4000-8000-000000000003',
      port: 6381,
    }),
    inst({
      id: IDS.instCReplica,
      host_id: IDS.hostOnlineB,
      host_name: 'host-online-2',
      shard_id: '41000000-0000-4000-8000-000000000003',
      port: 6381,
      role: 'replica',
      observed_role: 'replica',
    }),
  ],
  proxies: [
    proxyGroup({}),
    proxyGroup({
      id: IDS.proxyGroup2,
      name: 'proxy-group-2',
      binding_version: 1,
      instances: [
        proxyInstance({
          id: '43000000-0000-4000-8000-000000001002',
          host_id: IDS.hostOnlineB,
          host_name: 'host-online-2',
          port: 8081,
        }),
      ],
    }),
  ],
  differences: [
    {
      instance_id: IDS.instAMaster,
      host_id: IDS.hostOnline,
      field: 'data_dir',
      confirmed: '/data/redis/6379',
      observed: '/data/redis/6379',
      observed_at: '2026-12-17T09:59:30Z',
    },
    {
      instance_id: IDS.instCReplica,
      host_id: IDS.hostOnlineB,
      field: 'version',
      confirmed: '7.2.5',
      observed: '7.2.4',
      observed_at: '2026-12-17T09:59:30Z',
    },
  ],
};

export const CLUSTER_B: ClusterDetail = {
  ...CLUSTER_A,
  id: IDS.clusterB,
  project_id: IDS.projectB,
  idc_id: IDS.idc2,
  name: 'cache-north',
  topology: 'replication',
  binding_version: 1,
  shard_count: 1,
  instance_count: 1,
  freshness: { state: 'fresh', last_observed_at: '2026-12-17T09:59:00Z' },
  updated_at: '2026-12-17T09:59:00Z',
  shards: [
    {
      id: '41000000-0000-4000-8000-0000000000b1',
      index: 0,
      slots: [],
      master: inst({
        id: IDS.instNorth,
        host_id: IDS.hostCross,
        host_name: 'cross-scope-host',
        idc_id: IDS.idc2,
        cluster_id: IDS.clusterB,
        shard_id: '41000000-0000-4000-8000-0000000000b1',
        binding_version: 1,
        observed_at: '2026-12-17T09:59:00Z',
        freshness: { state: 'fresh', last_observed_at: '2026-12-17T09:59:00Z' },
      }),
      replicas: [],
    },
  ],
  instances: [
    inst({
      id: IDS.instNorth,
      host_id: IDS.hostCross,
      host_name: 'cross-scope-host',
      idc_id: IDS.idc2,
      cluster_id: IDS.clusterB,
      shard_id: '41000000-0000-4000-8000-0000000000b1',
      binding_version: 1,
      observed_at: '2026-12-17T09:59:00Z',
      freshness: { state: 'fresh', last_observed_at: '2026-12-17T09:59:00Z' },
    }),
  ],
  proxies: [],
  differences: [],
};

export const CLUSTER_CONFLICT: ClusterDetail = {
  ...CLUSTER_A,
  id: IDS.clusterConflict,
  name: 'cache-identity-conflict',
  binding_version: 3,
  updated_at: '2026-12-17T09:30:00Z',
  shards: [
    {
      id: '41000000-0000-4000-8000-0000000000c1',
      index: 0,
      slots: [{ start: 0, end: 16383 }],
      master: inst({
        id: IDS.instIsolated,
        host_id: IDS.hostOnline,
        host_name: 'host-online-1',
        cluster_id: IDS.clusterConflict,
        shard_id: '41000000-0000-4000-8000-0000000000c1',
        management_state: 'isolated',
        isolation_reason: '同端口替换实例检测到身份不一致：进程启动时间与节点 ID 均不匹配',
        process_start_time: '424242',
        observed_process_start_time: '424243',
        binding_version: 3,
        observed_at: '2026-12-17T09:30:00Z',
      }),
      replicas: [],
    },
  ],
  instances: [
    inst({
      id: IDS.instIsolated,
      host_id: IDS.hostOnline,
      host_name: 'host-online-1',
      cluster_id: IDS.clusterConflict,
      shard_id: '41000000-0000-4000-8000-0000000000c1',
      management_state: 'isolated',
      isolation_reason: '同端口替换实例检测到身份不一致：进程启动时间与节点 ID 均不匹配',
      process_start_time: '424242',
      observed_process_start_time: '424243',
      binding_version: 3,
      observed_at: '2026-12-17T09:30:00Z',
    }),
  ],
  proxies: [
    proxyGroup({
      id: IDS.proxyGroupConflict,
      name: 'proxy-group-conflict',
    }),
  ],
  differences: [
    {
      instance_id: IDS.instIsolated,
      host_id: IDS.hostOnline,
      field: 'role',
      confirmed: 'master',
      observed: 'replica',
      observed_at: '2026-12-17T09:30:00Z',
    },
  ],
};

export const CLUSTER_OFFLINE: ClusterDetail = {
  ...CLUSTER_A,
  id: IDS.clusterOffline,
  name: 'cache-offline',
  freshness: { state: 'unknown', last_observed_at: '2026-12-16T08:00:00Z' },
  updated_at: '2026-12-16T08:00:00Z',
  shards: [
    {
      id: '41000000-0000-4000-8000-0000000000d1',
      index: 0,
      slots: [{ start: 0, end: 16383 }],
      master: inst({
        id: IDS.instOffline1,
        host_id: IDS.hostOffline,
        host_name: 'host-offline',
        cluster_id: IDS.clusterOffline,
        shard_id: '41000000-0000-4000-8000-0000000000d1',
        port: 6379,
        observed_at: '2026-12-16T08:00:00Z',
        freshness: { state: 'unknown', last_observed_at: '2026-12-16T08:00:00Z' },
      }),
      replicas: [],
    },
  ],
  instances: [
    inst({
      id: IDS.instOffline1,
      host_id: IDS.hostOffline,
      host_name: 'host-offline',
      cluster_id: IDS.clusterOffline,
      shard_id: '41000000-0000-4000-8000-0000000000d1',
      port: 6379,
      observed_at: '2026-12-16T08:00:00Z',
      freshness: { state: 'unknown', last_observed_at: '2026-12-16T08:00:00Z' },
    }),
  ],
  proxies: [],
  differences: [
    {
      instance_id: IDS.instOffline1,
      host_id: IDS.hostOffline,
      field: 'version',
      confirmed: '7.2.5',
      observed: '',
      observed_at: null,
    },
  ],
};

export const CLUSTER_ROLE_FLIP: ClusterDetail = {
  ...CLUSTER_A,
  id: IDS.clusterRoleFlip,
  name: 'cache-role-flip',
  binding_version: 2,
  instance_count: 3,
  shards: [
    {
      id: '41000000-0000-4000-8000-0000000000e1',
      index: 0,
      slots: [{ start: 0, end: 8191 }],
      master: inst({
        id: IDS.instFlip2,
        host_id: IDS.hostOnlineB,
        host_name: 'host-online-2',
        cluster_id: IDS.clusterRoleFlip,
        shard_id: '41000000-0000-4000-8000-0000000000e1',
        role: 'master',
        observed_role: 'master',
      }),
      replicas: [
        inst({
          id: IDS.instFlip1,
          host_id: IDS.hostOnline,
          host_name: 'host-online-1',
          cluster_id: IDS.clusterRoleFlip,
          shard_id: '41000000-0000-4000-8000-0000000000e1',
          role: 'replica',
          observed_role: 'replica',
        }),
      ],
    },
  ],
  instances: [
    inst({
      id: IDS.instFlip1,
      cluster_id: IDS.clusterRoleFlip,
      shard_id: '41000000-0000-4000-8000-0000000000e1',
      role: 'replica',
      observed_role: 'replica',
    }),
    inst({
      id: IDS.instFlip2,
      host_id: IDS.hostOnlineB,
      host_name: 'host-online-2',
      cluster_id: IDS.clusterRoleFlip,
      shard_id: '41000000-0000-4000-8000-0000000000e1',
      role: 'master',
      observed_role: 'master',
    }),
    inst({
      id: IDS.instRetired,
      host_id: IDS.hostOnline,
      host_name: 'host-online-1',
      cluster_id: IDS.clusterRoleFlip,
      shard_id: '41000000-0000-4000-8000-0000000000e1',
      port: 6382,
      version: '7.2.4',
      role: 'replica',
      observed_role: 'replica',
      management_state: 'retired',
      binding_version: 2,
      isolation_reason: '确认替换：旧实例退役，旧 ID 不复用',
      observed_at: '2026-12-16T08:00:00Z',
      freshness: { state: 'fresh', last_observed_at: '2026-12-16T08:00:00Z' },
    }),
  ],
  proxies: [],
  differences: [
    {
      instance_id: IDS.instFlip1,
      host_id: IDS.hostOnline,
      field: 'role',
      confirmed: 'master',
      observed: 'replica',
      observed_at: '2026-12-17T09:59:30Z',
    },
  ],
};

export const ALL_CLUSTERS: ClusterDetail[] = [
  CLUSTER_A,
  CLUSTER_B,
  CLUSTER_CONFLICT,
  CLUSTER_OFFLINE,
  CLUSTER_ROLE_FLIP,
];

export function toClusterSummary(cluster: ClusterDetail): ClusterSummary {
  return {
    id: cluster.id,
    project_id: cluster.project_id,
    idc_id: cluster.idc_id,
    name: cluster.name,
    engine: cluster.engine,
    topology: cluster.topology,
    status: cluster.status,
    binding_version: cluster.binding_version,
    shard_count: cluster.shard_count,
    instance_count: cluster.instance_count,
    freshness: { ...cluster.freshness },
    created_at: cluster.created_at,
    updated_at: cluster.updated_at,
    detached_at: cluster.detached_at,
  };
}

export const SUMMARY_LIST: ClusterSummary[] = ALL_CLUSTERS.map(toClusterSummary);
