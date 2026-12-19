import { getCurrentScope, onScopeDispose, ref, watch, type Ref } from 'vue';

export interface CursorPage<T> {
  items: T[];
  next_cursor: string | null;
  request_id?: string;
}

export interface CursorListController<T> {
  items: Ref<T[]>;
  nextCursor: Ref<string | null>;
  loading: Ref<boolean>;
  loadingMore: Ref<boolean>;
  error: Ref<unknown>;
  requestId: Ref<string>;
  loaded: Ref<boolean>;
  reload: (options?: { clear?: boolean }) => Promise<void>;
  loadMore: () => Promise<void>;
  clear: () => void;
  cancel: () => void;
}

/**
 * Cursor pagination with request-sequence guards.
 * resetKey changes (scope, filters, refresh counter) cancel in-flight requests,
 * clear old rows, and reload. Late responses from earlier sequences are dropped.
 */
export function useCursorList<T>(options: {
  fetchPage: (cursor: string | undefined, signal: AbortSignal) => Promise<CursorPage<T>>;
  resetKey: () => string;
  auto?: boolean;
  enabled?: () => boolean;
}): CursorListController<T> {
  const items = ref([]) as Ref<T[]>;
  const nextCursor = ref<string | null>(null);
  const loading = ref(false);
  const loadingMore = ref(false);
  const error = ref<unknown>(null);
  const requestId = ref('');
  const loaded = ref(false);

  let seq = 0;
  let controller: AbortController | null = null;

  function cancel() {
    seq += 1;
    if (controller) {
      controller.abort();
      controller = null;
    }
    loading.value = false;
    loadingMore.value = false;
  }

  function clear() {
    cancel();
    items.value = [];
    nextCursor.value = null;
    error.value = null;
    requestId.value = '';
    loaded.value = false;
  }

  async function reload(reloadOptions: { clear?: boolean } = {}): Promise<void> {
    cancel();
    if (options.enabled && !options.enabled()) {
      if (reloadOptions.clear) {
        items.value = [];
        nextCursor.value = null;
        requestId.value = '';
        error.value = null;
        loaded.value = false;
      }
      return;
    }
    if (reloadOptions.clear) {
      items.value = [];
      nextCursor.value = null;
      requestId.value = '';
      error.value = null;
      loaded.value = false;
    }
    const mySeq = (seq = seq + 1);
    const myController = new AbortController();
    controller = myController;
    loading.value = true;
    error.value = null;
    try {
      const page = await options.fetchPage(undefined, myController.signal);
      if (mySeq !== seq) return;
      items.value = page.items;
      nextCursor.value = page.next_cursor;
      requestId.value = page.request_id ?? '';
      loaded.value = true;
    } catch (raw) {
      if (mySeq !== seq) return;
      error.value = raw;
      loaded.value = true;
    } finally {
      if (mySeq === seq) {
        loading.value = false;
        if (controller === myController) controller = null;
      }
    }
  }

  async function loadMore(): Promise<void> {
    const cursor = nextCursor.value;
    if (!cursor || loading.value || loadingMore.value) return;
    const mySeq = ++seq;
    const myController = new AbortController();
    controller = myController;
    loadingMore.value = true;
    error.value = null;
    try {
      const page = await options.fetchPage(cursor, myController.signal);
      if (mySeq !== seq) return;
      items.value = [...items.value, ...page.items];
      nextCursor.value = page.next_cursor;
      requestId.value = page.request_id ?? '';
    } catch (raw) {
      if (mySeq !== seq) return;
      error.value = raw;
    } finally {
      if (mySeq === seq) {
        loadingMore.value = false;
        if (controller === myController) controller = null;
      }
    }
  }

  watch(
    options.resetKey,
    () => {
      if (options.auto === false) return;
      if (options.enabled && !options.enabled()) {
        clear();
        return;
      }
      void reload({ clear: true });
    },
    { immediate: options.auto !== false },
  );

  if (getCurrentScope()) {
    onScopeDispose(() => cancel());
  }

  return {
    items,
    nextCursor,
    loading,
    loadingMore,
    error,
    requestId,
    loaded,
    reload,
    loadMore,
    clear,
    cancel,
  };
}
