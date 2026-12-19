import type { Route } from '@playwright/test';
import { createWriteGuard, isApiWriteRequest } from './policy';

type WriteGuard = ReturnType<typeof createWriteGuard>;

export function writeRoute(guard: WriteGuard, blocked: string[]) {
  return async (route: Route): Promise<void> => {
    const request = route.request();
    const method = request.method();
    const url = new URL(request.url());
    if (!isApiWriteRequest(method, url.href)) return route.continue();

    if (guard.permits(method, url, () => request.postDataJSON())) {
      const response = await route.fetch({ maxRedirects: 0 }).catch(() => null);
      if (response && (response.status() < 300 || response.status() >= 400)) {
        return route.fulfill({ response });
      }
    }

    blocked.push(`${method} ${url.pathname}`);
    await route.abort();
  };
}
