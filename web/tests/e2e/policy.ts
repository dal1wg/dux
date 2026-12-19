/**
 * Pure E2E policy helpers (no Playwright imports) so local Vitest tests can
 * validate the same classification rules used by the real-API Playwright specs.
 */

export const E2E_SKIP_REASON =
  '待联调：设置 E2E_BASE_URL 指向真实隔离后端，并提供隔离测试账号（不改用 Mock 代替真实验收）';

export const MUTATION_SKIP_REASON =
  '写操作场景需显式设置 E2E_ALLOW_MUTATION=true，并提供对应的 E2E_* 隔离夹具；缺省跳过，不执行任何真实业务变更';

const BUSINESS_WRITE_METHODS = new Set(['POST', 'PUT', 'PATCH', 'DELETE']);

const SESSION_REQUESTS = new Set(['POST /api/v1/sessions', 'DELETE /api/v1/sessions/current']);

function apiPath(urlOrPath: string): string {
  return new URL(urlOrPath, 'http://localhost').pathname.replace(/\/+$/, '');
}

export function isApiWriteRequest(method: string, urlOrPath: string): boolean {
  const pathname = apiPath(urlOrPath);
  return BUSINESS_WRITE_METHODS.has(method.toUpperCase()) &&
    (pathname === '/api/v1' || pathname.startsWith('/api/v1/'));
}

export function isBusinessWriteRequest(method: string, urlOrPath: string): boolean {
  return isApiWriteRequest(method, urlOrPath) &&
    !SESSION_REQUESTS.has(`${method.toUpperCase()} ${apiPath(urlOrPath)}`);
}

type BodyCheck = (body: Record<string, unknown>) => boolean;

export function createWriteGuard(baseURL: string, mutationEnabled: boolean) {
  const origin = new URL(baseURL).origin;
  const allowedPosts = new Map<string, BodyCheck | undefined>();

  return {
    allowPost(path: string, checkBody?: BodyCheck) {
      if (!mutationEnabled) throw new Error(MUTATION_SKIP_REASON);
      allowedPosts.set(path, checkBody);
    },
    permits(method: string, url: URL, readBody: () => unknown) {
      if (url.origin !== origin) return false;
      if (!isBusinessWriteRequest(method, url.href)) return true;
      if (
        !mutationEnabled ||
        method !== 'POST' ||
        url.search ||
        !allowedPosts.has(url.pathname)
      ) return false;

      const checkBody = allowedPosts.get(url.pathname);
      if (!checkBody) return true;
      try {
        const body = readBody();
        return Boolean(body && typeof body === 'object' && !Array.isArray(body) &&
          checkBody(body as Record<string, unknown>));
      } catch {
        return false;
      }
    },
  };
}
