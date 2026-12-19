import { flushPromises, mount, type VueWrapper } from '@vue/test-utils';
import { createPinia, setActivePinia, type Pinia } from 'pinia';
import { nextTick } from 'vue';
import { createMemoryHistory, type Router } from 'vue-router';
import ElementPlus from 'element-plus';
import App from '@/App.vue';
import { bindRouterToSession, createAppRouter } from '@/router';
import { useSessionStore } from '@/stores/session';
import { TEST_USERS, type TestUserKey } from '@/mocks/fixtures';

export async function flushAll(cycles = 6): Promise<void> {
  for (let i = 0; i < cycles; i += 1) {
    await flushPromises();
    await nextTick();
  }
}

export async function waitForCondition(
  condition: () => boolean,
  options: { timeout?: number; interval?: number } = {},
): Promise<void> {
  const timeout = options.timeout ?? 3000;
  const interval = options.interval ?? 10;
  const start = Date.now();
  while (!condition()) {
    if (Date.now() - start > timeout) {
      throw new Error('waitForCondition timed out');
    }
    await new Promise((resolve) => setTimeout(resolve, interval));
    await flushPromises();
    await nextTick();
  }
  await flushAll(3);
}

export interface AppContext {
  wrapper: VueWrapper;
  router: Router;
  session: ReturnType<typeof useSessionStore>;
  pinia: Pinia;
}

/** Creates a router + pinia and optionally logs in through the real REST session endpoint (MSW). */
export async function prepareApp(options: {
  user?: TestUserKey | null;
  route?: string;
} = {}): Promise<{ pinia: Pinia; router: Router; session: ReturnType<typeof useSessionStore> }> {
  const pinia = createPinia();
  setActivePinia(pinia);
  const session = useSessionStore(pinia);
  const router = createAppRouter(createMemoryHistory());
  bindRouterToSession(router, session);

  const userKey = options.user === undefined ? 'admin' : options.user;
  if (userKey) {
    const info = TEST_USERS[userKey];
    await session.login(info.username, info.password);
  }

  await router.push(options.route ?? '/hosts');
  await router.isReady();
  await flushAll();
  return { pinia, router, session };
}

export async function mountApp(options: {
  user?: TestUserKey | null;
  route?: string;
} = {}): Promise<AppContext> {
  const { pinia, router, session } = await prepareApp(options);
  const wrapper = mount(App, {
    attachTo: document.body,
    global: {
      plugins: [pinia, router, ElementPlus],
    },
  });
  await flushAll();
  return { wrapper, router, session, pinia };
}

export function envelope<T>(data: T, requestId = 'req-test') {
  return { data, request_id: requestId };
}

export function errorEnvelope(
  code: string,
  message: string,
  options: { fields?: Record<string, string>; retryable?: boolean } = {},
) {
  return {
    error: {
      code,
      message,
      ...(options.fields ? { fields: options.fields } : {}),
      retryable: options.retryable ?? false,
    },
  };
}

export function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}
