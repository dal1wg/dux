import {
  computed,
  getCurrentScope,
  onScopeDispose,
  ref,
  shallowRef,
  watch,
} from 'vue';
import { ApiError, isApiError, problemInfo } from '@/api/client';
import type { WithMeta } from '@/api/client';
import { classifyError, errorCopy, type ErrorKind } from './errors';

export type SubmitStatus =
  | 'idle'
  | 'submitting'
  | 'succeeded'
  | 'timeout'
  | 'failed'
  | 'conflict'
  | 'needs_review'
  | 'canceled';

export interface SubmitContext {
  idempotencyKey: string;
  signal: AbortSignal;
}

export interface UseSubmitOptions<TIntent, TResult> {
  /** Returns the current intent parameters (reactive). Changes invalidate the old key/result. */
  intent: () => TIntent;
  /** Performs the POST/PUT/DELETE. Must pass ctx.signal and ctx.idempotencyKey to the API call. */
  execute: (intent: TIntent, ctx: SubmitContext) => Promise<TResult>;
  /** Client-side timeout for the submission; keeps the same key on retry. Default 15s. */
  timeoutMs?: number;
  onSuccess?: (result: TResult, intent: TIntent) => void | Promise<void>;
  /** 409 handler: reload the latest version/diff before asking the user to confirm again. */
  onConflict?: (error: ApiError, intent: TIntent) => void | Promise<void>;
  /** Determines if a resolved result requires manual review (no generic retry). */
  needsReview?: (result: TResult) => boolean;
}

export interface SubmitController<TResult> {
  status: SubmitStatus;
  submitting: boolean;
  error: ApiError | null;
  errorKind: ErrorKind | null;
  errorMessage: string;
  result: TResult | null;
  requestId: string;
  idempotencyKey: string;
  intentDigest: string;
  requiresReconfirm: boolean;
  resultUnknown: boolean;
  problemText: string;
  submit: () => Promise<SubmitStatus>;
  retry: () => Promise<SubmitStatus>;
  cancel: () => void;
  reconfirm: () => void;
  reset: () => void;
}

function sortValue(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(sortValue);
  if (value && typeof value === 'object') {
    const out: Record<string, unknown> = {};
    for (const key of Object.keys(value as Record<string, unknown>).sort()) {
      const item = (value as Record<string, unknown>)[key];
      if (item !== undefined) out[key] = sortValue(item);
    }
    return out;
  }
  return value;
}

export function stableStringify(value: unknown): string {
  try {
    return JSON.stringify(sortValue(value)) ?? 'null';
  } catch {
    return String(value);
  }
}

export function digestIntent(intent: unknown): string {
  const text = stableStringify(intent);
  // FNV-1a 32-bit is deterministic across browsers and test environments.
  let hash = 0x811c9dc5;
  for (let i = 0; i < text.length; i += 1) {
    hash ^= text.charCodeAt(i);
    hash = Math.imul(hash, 0x01000193) >>> 0;
  }
  return hash.toString(16).padStart(8, '0');
}

function randomToken(): string {
  const cryptoObj = (globalThis as { crypto?: Crypto }).crypto;
  if (cryptoObj && typeof cryptoObj.randomUUID === 'function') {
    return cryptoObj.randomUUID();
  }
  return `${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 12)}`;
}

function makeKey(digest: string): string {
  return `idem-${digest}-${randomToken()}`;
}

export function useSubmit<TIntent, TResult>(
  options: UseSubmitOptions<TIntent, TResult>,
): SubmitController<TResult> {
  const status = ref<SubmitStatus>('idle');
  const error = shallowRef<ApiError | null>(null);
  const result = shallowRef<TResult | null>(null);
  const requestId = ref('');
  const idempotencyKey = ref('');
  const requiresReconfirm = ref(false);
  const resultUnknown = ref(false);

  const keysByDigest = new Map<string, string>();
  let controller: AbortController | null = null;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let runSeq = 0;
  let inFlight: Promise<SubmitStatus> | null = null;

  const currentDigest = computed(() => digestIntent(options.intent()));

  function clearTimer() {
    if (timer !== undefined) {
      clearTimeout(timer);
      timer = undefined;
    }
  }

  function newKeyForDigest(digest: string): string {
    const key = makeKey(digest);
    keysByDigest.set(digest, key);
    return key;
  }

  function keyForDigest(digest: string): string {
    return keysByDigest.get(digest) ?? newKeyForDigest(digest);
  }

  function resetTransient() {
    error.value = null;
    result.value = null;
    requestId.value = '';
    requiresReconfirm.value = false;
    resultUnknown.value = false;
  }

  function cancel() {
    runSeq += 1;
    if (controller) {
      controller.abort();
      controller = null;
    }
    clearTimer();
    inFlight = null;
    if (status.value === 'submitting') {
      status.value = 'canceled';
    }
  }

  function reset() {
    cancel();
    status.value = 'idle';
    idempotencyKey.value = '';
    resetTransient();
    keysByDigest.clear();
  }

  // Parameter changes cancel any in-flight submission and require a new key.
  watch(currentDigest, (next, prev) => {
    if (prev !== undefined && next !== prev) {
      if (controller) {
        runSeq += 1;
        controller.abort();
        controller = null;
      }
      clearTimer();
      inFlight = null;
      status.value = 'idle';
      idempotencyKey.value = '';
      resetTransient();
    }
  });

  async function submit(): Promise<SubmitStatus> {
    if (status.value === 'submitting' && inFlight) return inFlight;
    if (requiresReconfirm.value) return status.value;
    // Unknown/needs_review results must never be replayed automatically or via generic retry.
    if (status.value === 'needs_review') return status.value;

    const intent = options.intent();
    const digest = digestIntent(intent);
    const key = keyForDigest(digest);
    idempotencyKey.value = key;
    status.value = 'submitting';
    error.value = null;
    result.value = null;
    requestId.value = '';
    resultUnknown.value = false;

    const seq = (runSeq += 1);
    const localController = new AbortController();
    controller = localController;
    let timedOut = false;

    const timeoutMs = options.timeoutMs ?? 15_000;
    if (timeoutMs > 0) {
      timer = setTimeout(() => {
        if (seq !== runSeq) return;
        timedOut = true;
        localController.abort();
      }, timeoutMs);
    }

    const run = (async (): Promise<SubmitStatus> => {
      try {
        const resolved = await options.execute(intent, {
          idempotencyKey: key,
          signal: localController.signal,
        });
        if (seq !== runSeq) return status.value;
        result.value = resolved;
        requestId.value = (resolved as { request_id?: string } | null)?.request_id ?? '';
        if (options.needsReview?.(resolved)) {
          status.value = 'needs_review';
          resultUnknown.value = true;
          return status.value;
        }
        status.value = 'succeeded';
        await options.onSuccess?.(resolved, intent);
        return status.value;
      } catch (raw) {
        if (seq !== runSeq) return status.value;
        if (timedOut) {
          status.value = 'timeout';
          resultUnknown.value = true;
          error.value = new ApiError({
            status: 0,
            code: 'CLIENT_TIMEOUT',
            message: '提交超时，结果未知',
            retryable: true,
          });
          return status.value;
        }
        if (!isApiError(raw)) {
          status.value = 'failed';
          resultUnknown.value = true;
          error.value = new ApiError({
            status: 0,
            code: 'UNKNOWN_ERROR',
            message: raw instanceof Error ? raw.message : String(raw),
            retryable: true,
          });
          return status.value;
        }
        if (raw.code === 'CANCELED') {
          status.value = 'canceled';
          error.value = null;
          return status.value;
        }
        error.value = raw;
        requestId.value = raw.requestId;
        if (raw.status === 409) {
          status.value = 'conflict';
          requiresReconfirm.value = true;
          // A reconfirmed intent must use a fresh idempotency key.
          keysByDigest.delete(digest);
          try {
            await options.onConflict?.(raw, intent);
          } catch {
            // Reload failure is surfaced by the page's own state; conflict remains blocking.
          }
          return status.value;
        }
        status.value = 'failed';
        resultUnknown.value = raw.status === 0 || raw.status >= 500 || raw.code === 'INVALID_RESPONSE';
        return status.value;
      } finally {
        if (seq === runSeq) {
          clearTimer();
          controller = null;
          inFlight = null;
        }
      }
    })();

    inFlight = run;
    const finalState = await run;
    if (inFlight === run) inFlight = null;
    return finalState;
  }

  async function retry(): Promise<SubmitStatus> {
    if (status.value === 'submitting') return status.value;
    if (requiresReconfirm.value) return status.value;
    return submit();
  }

  function reconfirm() {
    if (!requiresReconfirm.value) return;
    requiresReconfirm.value = false;
    error.value = null;
    resultUnknown.value = false;
    status.value = 'idle';
  }

  const errorKind = computed<ErrorKind | null>(() =>
    error.value ? classifyError(error.value) : null,
  );
  const errorMessage = computed(() => (error.value ? errorCopy(error.value) : ''));
  const problemText = computed(() => problemInfo(error.value).text);

  if (getCurrentScope()) {
    onScopeDispose(() => {
      cancel();
    });
  }

  return {
    get status() {
      return status.value;
    },
    get submitting() {
      return status.value === 'submitting';
    },
    get error() {
      return error.value;
    },
    get result() {
      return result.value;
    },
    get requestId() {
      return requestId.value;
    },
    get idempotencyKey() {
      return idempotencyKey.value;
    },
    get requiresReconfirm() {
      return requiresReconfirm.value;
    },
    get resultUnknown() {
      return resultUnknown.value;
    },
    get errorKind() {
      return errorKind.value;
    },
    get errorMessage() {
      return errorMessage.value;
    },
    get intentDigest() {
      return currentDigest.value;
    },
    get problemText() {
      return problemText.value;
    },
    submit,
    retry,
    cancel,
    reconfirm,
    reset,
  };
}

export type SubmitResultWithMeta<T> = WithMeta<T>;
