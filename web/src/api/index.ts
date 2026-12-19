import { request, type RequestSpec, type WithMeta } from './client';
import { SYSTEM_STATUS_PATH } from './schema';
import { isRecord, isSession, isUuid } from './validation';
import type {
  AuditEventList,
  Candidate,
  CandidateList,
  Certificate,
  CertificateRegisterRequest,
  ClusterDetail,
  ClusterDetachResponse,
  ClusterList,
  ConfirmRequest,
  ConfirmResponse,
  DetachRequest,
  DiscoveryAcceptedResponse,
  DiscoverySubmitRequest,
  Host,
  HostCreateRequest,
  HostList,
  IDCList,
  LoginRequest,
  PasswordChangeRequest,
  PasswordChangeResponse,
  ProxyGroupDetachResponse,
  RecheckRequest,
  RecheckResponse,
  ReconcileRequest,
  ReconcileResponse,
  RevokedResponse,
  RoleList,
  RoleUpdateRequest,
  RoleView,
  RunDetail,
  SessionView,
  SystemStatus,
} from './schema';

export interface CallOptions {
  signal?: AbortSignal;
  idempotencyKey?: string;
  timeoutMs?: number;
  /** Sent as If-Match (used by PUT /roles/{id} with the role auth_version). */
  ifMatch?: string | number;
}

type IdempotentCallOptions = CallOptions & { idempotencyKey: string };

function call<T>(spec: RequestSpec, signal?: AbortSignal): Promise<WithMeta<T>> {
  return request<WithMeta<T>>(spec, signal);
}

export const api = {
  login(username: string, password: string, signal?: AbortSignal) {
    const body: LoginRequest = { username, password };
    return call<SessionView>(
      { method: 'POST', path: '/sessions', body, validateData: isSession, timeoutMs: 10000 },
      signal,
    );
  },

  getMe(signal?: AbortSignal, timeoutMs?: number) {
    return call<SessionView>({ method: 'GET', path: '/me', timeoutMs, validateData: isSession }, signal);
  },

  changePassword(currentPassword: string, newPassword: string, options?: CallOptions) {
    const body: PasswordChangeRequest = {
      current_password: currentPassword,
      new_password: newPassword,
    };
    return call<PasswordChangeResponse>(
      {
        method: 'POST', path: '/me/password', body, timeoutMs: options?.timeoutMs ?? 10000,
        validateData: (data) => data.changed === true && data.relogin_required === true,
      },
      options?.signal,
    );
  },

  logout(csrfToken: string) {
    return call<RevokedResponse>({
      method: 'DELETE', path: '/sessions/current', csrfToken, timeoutMs: 5000,
      validateData: (data) => data.revoked === true,
    });
  },

  getSystemStatus(signal?: AbortSignal) {
    // SYSTEM_STATUS_PATH comes from the active contract ('/api/v1/system/status' for the
    // real backend); the client normalizes the prefix so it never becomes /api/v1/api/v1.
    return call<SystemStatus>({ method: 'GET', path: SYSTEM_STATUS_PATH }, signal);
  },

  listAuditEvents(
    params: { request_id?: string; target_id?: string; limit?: number; cursor?: string } = {},
    signal?: AbortSignal,
  ) {
    return call<AuditEventList>(
      { method: 'GET', path: '/audit-events', query: params },
      signal,
    );
  },

  listRoles(signal?: AbortSignal) {
    return call<RoleList>({ method: 'GET', path: '/roles' }, signal);
  },

  updateRole(id: string, body: RoleUpdateRequest, options?: CallOptions) {
    return call<RoleView>(
      {
        method: 'PUT',
        path: `/roles/${encodeURIComponent(id)}`,
        body,
        version: options?.ifMatch,
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },

  listIdcs(signal?: AbortSignal) {
    return call<IDCList>({ method: 'GET', path: '/idcs' }, signal);
  },

  listHosts(
    params: { idc_id?: string; status?: string; limit?: number; cursor?: string } = {},
    signal?: AbortSignal,
  ) {
    return call<HostList>(
      { method: 'GET', path: '/hosts', query: params },
      signal,
    );
  },

  getHost(id: string, signal?: AbortSignal) {
    return call<Host>({ method: 'GET', path: `/hosts/${encodeURIComponent(id)}` }, signal);
  },

  registerHost(body: HostCreateRequest, options: IdempotentCallOptions) {
    return call<Host>(
      {
        method: 'POST',
        path: '/hosts',
        body,
        idempotencyKey: options.idempotencyKey,
        timeoutMs: options.timeoutMs,
      },
      options.signal,
    );
  },

  approveHost(id: string, options?: CallOptions) {
    return call<Host>(
      {
        method: 'POST',
        path: `/hosts/${encodeURIComponent(id)}/approve`,
        body: {},
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },

  registerHostCertificate(id: string, body: CertificateRegisterRequest, options?: CallOptions) {
    return call<Certificate>(
      {
        method: 'POST',
        path: `/hosts/${encodeURIComponent(id)}/certificates`,
        body,
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },

  disableHost(id: string, options?: CallOptions) {
    return call<Host>(
      {
        method: 'POST',
        path: `/hosts/${encodeURIComponent(id)}/disable`,
        body: {},
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },

  createDiscovery(body: DiscoverySubmitRequest, options?: CallOptions) {
    return call<DiscoveryAcceptedResponse>(
      {
        method: 'POST',
        path: '/discoveries',
        validateData: (data) => isUuid(data.run_id),
        body,
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },

  getRun(id: string, signal?: AbortSignal) {
    return call<RunDetail>(
      {
        method: 'GET', path: `/runs/${encodeURIComponent(id)}`, timeoutMs: 8000,
        validateData: (data) => {
          if (!isRecord(data.run) || data.run.id !== id || !Array.isArray(data.steps) || !Array.isArray(data.target_results)) return false;
          const finalized = data.run.discovery_finalized_at;
          return finalized === null || (typeof finalized === 'string' && finalized.endsWith('Z') && Number.isFinite(Date.parse(finalized)));
        },
      },
      signal,
    );
  },

  listCandidates(
    params: {
      run_id?: string;
      status?: 'pending_review' | 'reviewed' | 'confirmed';
      limit?: number;
      cursor?: string;
    } = {},
    signal?: AbortSignal,
  ) {
    return call<CandidateList>(
      { method: 'GET', path: '/candidates', query: params },
      signal,
    );
  },

  getCandidate(id: string, signal?: AbortSignal) {
    return call<Candidate>(
      { method: 'GET', path: `/candidates/${encodeURIComponent(id)}` },
      signal,
    );
  },

  recheckCandidate(id: string, body: RecheckRequest, options: IdempotentCallOptions) {
    return call<RecheckResponse>(
      {
        method: 'POST',
        path: `/candidates/${encodeURIComponent(id)}/recheck`,
        validateData: (data) => isUuid(data.run_id),
        body,
        idempotencyKey: options.idempotencyKey,
        timeoutMs: options.timeoutMs,
      },
      options.signal,
    );
  },

  confirmCandidate(id: string, body: ConfirmRequest, options?: CallOptions) {
    return call<ConfirmResponse>(
      {
        method: 'POST',
        path: `/candidates/${encodeURIComponent(id)}/confirm`,
        validateData: (data) => isUuid(data.cluster_id),
        body,
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },

  listClusters(
    params: { project_id?: string; idc_id?: string; limit?: number; cursor?: string } = {},
    signal?: AbortSignal,
  ) {
    return call<ClusterList>(
      { method: 'GET', path: '/clusters', query: params },
      signal,
    );
  },

  getCluster(id: string, signal?: AbortSignal) {
    return call<ClusterDetail>(
      { method: 'GET', path: `/clusters/${encodeURIComponent(id)}` },
      signal,
    );
  },

  detachCluster(id: string, body: DetachRequest, options?: CallOptions) {
    return call<ClusterDetachResponse>(
      {
        method: 'POST',
        path: `/clusters/${encodeURIComponent(id)}/detach`,
        validateData: (data) => data.detached === true && data.cluster_id === id,
        body,
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },

  detachProxyGroup(id: string, body: DetachRequest, options?: CallOptions) {
    return call<ProxyGroupDetachResponse>(
      {
        method: 'POST',
        path: `/proxy-groups/${encodeURIComponent(id)}/detach`,
        validateData: (data) => data.detached === true && data.proxy_group_id === id,
        body,
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },

  reconcileInstance(id: string, body: ReconcileRequest, options?: CallOptions) {
    return call<ReconcileResponse>(
      {
        method: 'POST',
        path: `/instances/${encodeURIComponent(id)}/reconcile`,
        validateData: (data) => data.instance_id === id && data.decision === body.decision &&
          (body.decision !== 'replacement' || isUuid(data.new_instance_id)),
        body,
        idempotencyKey: options?.idempotencyKey,
        timeoutMs: options?.timeoutMs,
      },
      options?.signal,
    );
  },
};
