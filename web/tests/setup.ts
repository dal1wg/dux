import { afterAll, afterEach, beforeAll } from 'vitest';
import { enableAutoUnmount } from '@vue/test-utils';
import { server } from './mocks/server';
import { resetMockState } from '@/mocks/handlers';
import { resetClientForTests } from '@/api/client';
import { resetScopedCacheRegistry } from '@/shared/scopeCache';

beforeAll(() => {
  server.listen({ onUnhandledRequest: 'error' });
});

afterEach(() => {
  server.resetHandlers();
  resetMockState();
  resetClientForTests();
  resetScopedCacheRegistry();
  localStorage.clear();
  sessionStorage.clear();
  document.body.innerHTML = '';
});

afterAll(() => {
  server.close();
});

enableAutoUnmount(afterEach);

// jsdom has no matchMedia; individual tests can override this.
if (typeof window !== 'undefined' && typeof window.matchMedia !== 'function') {
  Object.defineProperty(window, 'matchMedia', {
    writable: true,
    configurable: true,
    value: (query: string) => ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: () => undefined,
      removeEventListener: () => undefined,
      addListener: () => undefined,
      removeListener: () => undefined,
      dispatchEvent: () => false,
    }),
  });
}

if (typeof Element !== 'undefined' && !Element.prototype.scrollIntoView) {
  Element.prototype.scrollIntoView = () => undefined;
}
