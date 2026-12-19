import { getCurrentScope, onScopeDispose, ref, watch, type Ref } from 'vue';
import { api } from '@/api';
import { ApiError, isApiError } from '@/api/client';
import type { Run, RunDetail } from '@/api/schema';

export type RunWithMeta = RunDetail & { request_id?: string };

export const RUN_POLL_FOREGROUND_MS = 2000;
export const RUN_POLL_MAX_BACKOFF_MS = 30_000;
export const DISCOVERY_FINALIZATION_WAIT_MS = 30_000;

const TERMINAL_STATES: ReadonlySet<Run['state']> = new Set([
  'succeeded',
  'failed',
  'partial',
  'needs_review',
  'canceled',
]);

export function isTerminalRunState(state: Run['state'] | undefined | null): boolean {
  return !!state && TERMINAL_STATES.has(state);
}

export function runBackoffMs(consecutiveFailures: number): number {
  if (consecutiveFailures <= 0) return RUN_POLL_FOREGROUND_MS;
  const delay = RUN_POLL_FOREGROUND_MS * 2 ** (consecutiveFailures - 1);
  return Math.min(RUN_POLL_MAX_BACKOFF_MS, delay);
}

function documentHidden(): boolean {
  if (typeof document === 'undefined') return false;
  return document.visibilityState === 'hidden' || document.hidden === true;
}

export interface UseRunController {
  run: Ref<RunWithMeta | null>;
  loading: Ref<boolean>;
  error: Ref<ApiError | null>;
  consecutiveFailures: Ref<number>;
  stopped: Ref<boolean>;
  refresh: () => Promise<void>;
  stop: () => void;
  dispose: () => void;
}

/**
 * Polls GET /runs/{id} (RunDetailEnvelope): every 2s while foreground, exponential
 * backoff up to 30s on consecutive failures, paused while the page is hidden,
 * immediate refresh when visible again, stops on terminal run states and on route leave.
 */
export function useRun(runId: Ref<string>, options: {
  enabled?: Ref<boolean>;
  scope?: Ref<number>;
  waitForDiscoveryFinalization?: boolean;
} = {}): UseRunController {
  const run = ref<RunWithMeta | null>(null);
  const loading = ref(false);
  const error = ref<ApiError | null>(null);
  const consecutiveFailures = ref(0);
  const stopped = ref(false);

  let timer: ReturnType<typeof setTimeout> | undefined;
  let controller: AbortController | null = null;
  let generation = 0;
  let rerunRequested = false;
  let finalizationDeadline: number | undefined;

  function clearTimer() {
    if (timer !== undefined) {
      clearTimeout(timer);
      timer = undefined;
    }
  }

  function abortInFlight() {
    if (controller) {
      controller.abort();
      controller = null;
      loading.value = false;
    }
  }

  function schedule(delay: number) {
    clearTimer();
    if (stopped.value || documentHidden() || options.enabled?.value === false) return;
    if (finalizationDeadline !== undefined) {
      const remaining = finalizationDeadline - Date.now();
      if (remaining <= 0) {
        error.value = new ApiError({
          status: 0, code: 'DISCOVERY_FINALIZATION_TIMEOUT', message: '候选生成尚未完成', retryable: true,
        });
        return;
      }
      delay = Math.min(delay, remaining);
    }
    timer = setTimeout(() => {
      timer = undefined;
      if (finalizationDeadline !== undefined && Date.now() >= finalizationDeadline) schedule(0);
      else void fetchOnce();
    }, delay);
  }

  async function fetchOnce(): Promise<void> {
    const id = runId.value;
    if (!id || stopped.value || options.enabled?.value === false) return;
    if (documentHidden()) {
      abortInFlight();
      return;
    }
    if (controller) {
      rerunRequested = true;
      controller.abort();
      return;
    }

    const myGeneration = generation;
    const myController = new AbortController();
    controller = myController;
    loading.value = true;

    try {
      const data = await api.getRun(id, myController.signal);
      if (myGeneration !== generation || myController.signal.aborted || stopped.value) return;
      consecutiveFailures.value = 0;
      error.value = null;
      run.value = data;
      if (options.enabled && !options.enabled.value) return;
      if (isTerminalRunState(data.run?.state)) {
        if (options.waitForDiscoveryFinalization && !data.run.discovery_finalized_at) {
          finalizationDeadline ??= Date.now() + DISCOVERY_FINALIZATION_WAIT_MS;
          schedule(RUN_POLL_FOREGROUND_MS);
          return;
        }
        finalizationDeadline = undefined;
        clearTimer();
        return;
      }
      schedule(RUN_POLL_FOREGROUND_MS);
    } catch (raw) {
      if (myGeneration !== generation || myController.signal.aborted || stopped.value) return;
      if (isApiError(raw) && raw.code === 'CANCELED') return;
      const apiError = isApiError(raw)
        ? raw
        : new ApiError({ status: 0, code: 'NETWORK_ERROR', message: '网络连接失败', retryable: true });
      error.value = apiError;
      if (options.enabled && !options.enabled.value) return;
      if ([401, 403, 404].includes(apiError.status)) {
        run.value = null;
        clearTimer();
        return;
      }
      consecutiveFailures.value += 1;
      schedule(runBackoffMs(consecutiveFailures.value));
    } finally {
      if (controller === myController) {
        controller = null;
        loading.value = false;
      }
      if (rerunRequested && myGeneration === generation && !stopped.value) {
        rerunRequested = false;
        if (!documentHidden()) {
          // Defer to avoid recursion within the same microtask chain.
          schedule(0);
        }
      }
    }
  }

  function stop() {
    stopped.value = true;
    generation += 1;
    rerunRequested = false;
    finalizationDeadline = undefined;
    clearTimer();
    abortInFlight();
    loading.value = false;
  }

  function start() {
    stop();
    stopped.value = false;
    generation += 1;
    if (!runId.value) return;
    if (options.enabled && !options.enabled.value) return;
    void fetchOnce();
  }

  async function refresh(): Promise<void> {
    if (stopped.value) stopped.value = false;
    clearTimer();
    finalizationDeadline = undefined;
    await fetchOnce();
  }

  function onVisibilityChange() {
    if (!runId.value || stopped.value) return;
    if (documentHidden()) {
      clearTimer();
      rerunRequested = false;
      abortInFlight();
      return;
    }
    if (options.enabled && !options.enabled.value) return;
    clearTimer();
    if (finalizationDeadline !== undefined && Date.now() >= finalizationDeadline) {
      schedule(0);
      return;
    }
    void fetchOnce();
  }

  watch(
    () => [runId.value, options.scope?.value],
    () => {
      run.value = null;
      error.value = null;
      loading.value = false;
      consecutiveFailures.value = 0;
      start();
    },
    { immediate: true, flush: 'sync' },
  );

  if (options.enabled) {
    watch(options.enabled, (enabled) => {
      if (enabled) {
        if (!stopped.value) start();
      } else {
        clearTimer();
        abortInFlight();
      }
    });
  }

  if (typeof document !== 'undefined') {
    document.addEventListener('visibilitychange', onVisibilityChange);
  }

  const cleanup = () => {
    if (typeof document !== 'undefined') {
      document.removeEventListener('visibilitychange', onVisibilityChange);
    }
    stop();
  };

  if (getCurrentScope()) {
    onScopeDispose(cleanup);
  }

  return {
    run,
    loading,
    error,
    consecutiveFailures,
    stopped,
    refresh,
    stop,
    dispose: cleanup,
  };
}
