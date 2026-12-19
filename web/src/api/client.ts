import { isRecord } from './validation';

// Unified network layer for /api/v1.
// Handles request_id, CSRF, Idempotency-Key, If-Match, UTC JSON envelopes,
// scope cancellation, client timeouts and 401/403/404/409/422/429/503 errors.

export type HttpMethod = 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';

export interface RequestSpec {
  method?: HttpMethod;
  /** Path relative to /api/v1, e.g. /system/status */
  path: string;
  query?: Record<string, string | number | boolean | null | undefined>;
  body?: unknown;
  headers?: Record<string, string>;
  /** Reused across retries of the same intent. */
  idempotencyKey?: string;
  /** Sent as If-Match for optimistic concurrency edits. */
  version?: string | number;
  csrfToken?: string;
  /** Client-side timeout in milliseconds. */
  timeoutMs?: number;
  validateData?: (data: Record<string, unknown>) => boolean;
}

export interface RequestMeta {
  request_id: string;
}

export type WithMeta<T> = T & RequestMeta;

export interface ApiErrorInit {
  status: number;
  code: string;
  message: string;
  requestId?: string;
  fields?: Record<string, string>;
  retryable?: boolean;
}

export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly requestId: string;
  readonly fields: Record<string, string>;
  readonly retryable: boolean;

  constructor(init: ApiErrorInit) {
    super(init.message);
    this.name = 'ApiError';
    this.status = init.status;
    this.code = init.code;
    this.requestId = init.requestId ?? '';
    this.fields = init.fields ?? {};
    this.retryable = init.retryable ?? false;
  }
}

export function isApiError(error: unknown): error is ApiError {
  return error instanceof ApiError;
}

export function isCanceled(error: unknown): boolean {
  return isApiError(error) && error.code === 'CANCELED';
}

/** Clipboard-safe problem information: request_id and error code only. */
export function problemInfo(error: unknown): { requestId: string; code: string; text: string } {
  if (isApiError(error)) {
    const requestId = error.requestId || '无';
    return {
      requestId,
      code: error.code,
      text: `请求编号：${requestId}\n错误码：${error.code}`,
    };
  }
  return { requestId: '无', code: 'UNKNOWN_ERROR', text: '请求编号：无\n错误码：UNKNOWN_ERROR' };
}

export interface ClientHooks {
  getCsrfToken?: () => string | undefined;
  onUnauthorized?: (error: ApiError) => void;
  onScopeRevoked?: (error: ApiError) => void;
  onPasswordChangeRequired?: (error: ApiError) => void;
  onDiscoveryDisabled?: () => void;
}

let hooks: ClientHooks = {};
let scopeController = new AbortController();

export function configureClient(next: ClientHooks): void {
  hooks = { ...hooks, ...next };
}

/** Aborts every in-flight request bound to the previous scope and starts a new scope. */
export function abortScopeRequests(): void {
  scopeController.abort();
  scopeController = new AbortController();
}

export function resetClientForTests(): void {
  scopeController = new AbortController();
  hooks = {};
}

const DEFAULT_MESSAGES: Record<number, string> = {
  401: '会话已失效，请重新登录',
  403: '无权执行该操作或访问该内容',
  404: '对象不存在或不在当前授权范围',
  409: '资源状态已变化，请重新加载',
  422: '请求参数不正确',
  429: '请求过于频繁，请稍后重试',
  503: '依赖服务暂不可用，请稍后重试',
};

const DEFAULT_CODES: Record<number, string> = {
  401: 'UNAUTHORIZED',
  403: 'FORBIDDEN',
  404: 'NOT_FOUND',
  409: 'CONFLICT',
  422: 'VALIDATION_ERROR',
  429: 'RATE_LIMITED',
  503: 'DEPENDENCY_UNAVAILABLE',
};

function originBase(): string {
  if (typeof location !== 'undefined' && location.origin && location.origin !== 'null') {
    return location.origin;
  }
  return 'http://localhost';
}

/**
 * Normalizes an API path to exactly one `/api/v1` prefix.
 * Accepts both `/system/status` and contract paths such as `/api/v1/system/status`,
 * and collapses accidental repeated prefixes like `/api/v1/api/v1/system/status`.
 */
export function normalizeApiPath(path: string): string {
  const raw = path.startsWith('/') ? path : `/${path}`;
  const withoutPrefix = raw.replace(/^(?:\/api\/v1)+(?=\/|$)/, '');
  return `/api/v1${withoutPrefix === '/' ? '' : withoutPrefix}`;
}

export function buildUrl(path: string, query?: RequestSpec['query']): string {
  const base = normalizeApiPath(path);
  let url = `${originBase()}${base}`;
  if (query) {
    const params = new URLSearchParams();
    for (const [key, value] of Object.entries(query)) {
      if (value === undefined || value === null || value === '') continue;
      params.set(key, String(value));
    }
    const qs = params.toString();
    if (qs) url += `?${qs}`;
  }
  return url;
}

interface ErrorEnvelope {
  error?: {
    code?: unknown;
    message?: unknown;
    fields?: unknown;
    retryable?: unknown;
  };
  request_id?: unknown;
}

function parseErrorEnvelope(status: number, body: unknown, headerRequestId: string | null): ApiError {
  const env = (body && typeof body === 'object' ? body : {}) as ErrorEnvelope;
  const detail = env.error && typeof env.error === 'object' ? env.error : {};
  const code = typeof detail.code === 'string' && detail.code ? detail.code : (DEFAULT_CODES[status] ?? `HTTP_${status}`);
  const message =
    typeof detail.message === 'string' && detail.message
      ? detail.message
      : (DEFAULT_MESSAGES[status] ?? `请求失败（HTTP ${status}）`);
  const fields: Record<string, string> = {};
  if (detail.fields && typeof detail.fields === 'object') {
    for (const [key, value] of Object.entries(detail.fields as Record<string, unknown>)) {
      if (typeof value === 'string') fields[key] = value;
    }
  }
  return new ApiError({
    status,
    code,
    message,
    requestId: typeof env.request_id === 'string' ? env.request_id : (headerRequestId ?? ''),
    fields,
    retryable: typeof detail.retryable === 'boolean' ? detail.retryable : status >= 500,
  });
}

export async function request<T>(input: RequestSpec, signal?: AbortSignal): Promise<T> {
  const method = input.method ?? (input.body === undefined ? 'GET' : 'POST');
  const controller = new AbortController();
  const scopeSignal = scopeController.signal;
  let timedOut = false;
  let timer: ReturnType<typeof setTimeout> | undefined;

  const abortFromScope = () => controller.abort();
  const abortFromCaller = () => controller.abort();

  function transportError() {
    if (timedOut) {
      return new ApiError({ status: 0, code: 'CLIENT_TIMEOUT', message: '请求超时，结果未知', retryable: true });
    }
    if (scopeSignal.aborted || signal?.aborted) {
      return new ApiError({ status: 0, code: 'CANCELED', message: '请求已取消' });
    }
    return new ApiError({ status: 0, code: 'NETWORK_ERROR', message: '网络连接失败', retryable: true });
  }
  if (signal?.aborted || scopeSignal.aborted) throw transportError();
  scopeSignal.addEventListener('abort', abortFromScope, { once: true });
  signal?.addEventListener('abort', abortFromCaller, { once: true });

  if (input.timeoutMs && input.timeoutMs > 0) {
    timer = setTimeout(() => {
      timedOut = true;
      controller.abort();
    }, input.timeoutMs);
  }

  const headers: Record<string, string> = {
    Accept: 'application/json',
    ...input.headers,
  };
  if (input.body !== undefined) headers['Content-Type'] = 'application/json';
  const mutating = method !== 'GET';
  const csrf = input.csrfToken ?? hooks.getCsrfToken?.();
  if (mutating && csrf) headers['X-CSRF-Token'] = csrf;
  if (input.idempotencyKey) headers['Idempotency-Key'] = input.idempotencyKey;
  if (input.version !== undefined) headers['If-Match'] = String(input.version);

  const url = buildUrl(input.path, input.query);

  try {
    let response: Response;
    let text: string;
    try {
      response = await fetch(url, {
        method,
        headers,
        body: input.body === undefined ? undefined : JSON.stringify(input.body),
        credentials: 'same-origin',
        signal: controller.signal,
      });
      text = await response.text();
    } catch {
      throw transportError();
    }
    if (controller.signal.aborted) throw transportError();

    const headerRequestId = response.headers.get('x-request-id');
    let parsed: unknown = null;
    if (text) {
      try {
        parsed = JSON.parse(text);
      } catch {
        parsed = null;
      }
    }

    if (!response.ok) {
      const apiError = parseErrorEnvelope(response.status, parsed, headerRequestId);
      if (apiError.status === 401) {
        // Invalid credentials on the login endpoint must not be treated as an expired session.
        const loginRequest = normalizeApiPath(input.path) === '/api/v1/sessions';
        if (!loginRequest) hooks.onUnauthorized?.(apiError);
      } else if (apiError.status === 403 && apiError.code === 'PASSWORD_CHANGE_REQUIRED') {
        hooks.onPasswordChangeRequired?.(apiError);
      } else if (apiError.status === 403 && apiError.code === 'FEATURE_DISABLED' &&
        /^\/api\/v1\/(?:(discoveries|candidates)(\/|$)|instances\/[^/]+\/reconcile$)/.test(normalizeApiPath(input.path))) {
        hooks.onDiscoveryDisabled?.();
      } else if (
        apiError.status === 403 &&
        ['AUTH_REVOKED', 'PERMISSION_REVOKED', 'SCOPE_REVOKED'].includes(apiError.code)
      ) {
        hooks.onScopeRevoked?.(apiError);
      }
      throw apiError;
    }

    const envelope = (parsed && typeof parsed === 'object' ? parsed : {}) as {
      data?: unknown;
      request_id?: unknown;
    };
    const requestId = envelope.request_id;
    const data = envelope.data;
    const mediaType = response.headers.get('content-type')?.split(';')[0]?.trim().toLowerCase();
    if (
      (mediaType !== 'application/json' && !mediaType?.endsWith('+json')) ||
      typeof requestId !== 'string' || !requestId.trim() ||
      !isRecord(data) || (input.validateData && !input.validateData(data))
    ) {
      throw new ApiError({
        status: response.status,
        code: 'INVALID_RESPONSE',
        message: '服务端未返回有效的 JSON 响应',
        requestId: typeof requestId === 'string' ? requestId : (headerRequestId ?? ''),
      });
    }
    return { ...data, request_id: requestId } as T;
  } finally {
    if (timer) clearTimeout(timer);
    scopeSignal.removeEventListener('abort', abortFromScope);
    signal?.removeEventListener('abort', abortFromCaller);
  }
}
