import { test as base, expect, type Page } from '@playwright/test';
import {
  E2E_SKIP_REASON,
  MUTATION_SKIP_REASON,
  createWriteGuard,
  isBusinessWriteRequest,
} from './policy';
import { writeRoute } from './writeRoute';

export { E2E_SKIP_REASON, MUTATION_SKIP_REASON, expect, isBusinessWriteRequest };

export const e2eEnabled = Boolean(process.env.E2E_BASE_URL?.trim());
export const mutationEnabled = process.env.E2E_ALLOW_MUTATION === 'true';

export function requireEnv(name: string): string {
  const value = process.env[name];
  if (!value?.trim()) {
    throw new Error(`缺少隔离联调夹具环境变量 ${name}（不使用默认值或首个选项，请在隔离环境显式提供）`);
  }
  return name.endsWith('_PASSWORD') ? value : value.trim();
}

export async function clearCredentialFields(page: Page): Promise<void> {
  await page
    .locator('input[type="password"], [data-testid="login-username"]')
    .evaluateAll((elements) => {
      for (const element of elements) {
        const input = element as HTMLInputElement;
        input.value = '';
        input.dispatchEvent(new Event('input', { bubbles: true }));
      }
    })
    .catch(() => undefined);
}

/** Fills a sensitive field without echoing its value in helper errors. */
export async function fillSecret(page: Page, testId: string, value: string): Promise<void> {
  try {
    await page.getByTestId(testId).fill(value);
  } catch {
    await clearCredentialFields(page);
    throw new Error(`填写敏感输入框 ${testId} 失败（凭据值不记录）`);
  }
}

export async function clearSensitiveBrowserState(page: Page): Promise<void> {
  await clearCredentialFields(page);
  await page
    .evaluate(() => {
      try {
        window.localStorage.clear();
        window.sessionStorage.clear();
      } catch {
        // Storage can be unavailable on error pages; nothing else to clear.
      }
    })
    .catch(() => undefined);
  await page.context().clearCookies().catch(() => undefined);
}

const SESSION_COOKIE = 'dux_session';

async function sessionCookie(page: Page, origin: string) {
  return (await page.context().cookies(origin)).find((cookie) => cookie.name === SESSION_COOKIE);
}

export async function currentSessionToken(page: Page): Promise<string> {
  const cookie = await sessionCookie(page, new URL('/api/v1/me', page.url()).href);
  if (!cookie?.value) throw new Error('隔离账号登录后缺少会话 cookie');
  return cookie.value;
}

export async function expectRevokedSession(page: Page, token: string): Promise<void> {
  const response = await page.request.get('/api/v1/me', {
    headers: { Cookie: `${SESSION_COOKIE}=${token}` },
    maxRedirects: 0,
  }).catch(() => { throw new Error('无法校验旧会话状态'); });
  expect(response.status(), '旧会话必须在服务端失效').toBe(401);
}

async function cleanupSession(page: Page, baseURL: string): Promise<void> {
  try {
    if (!await sessionCookie(page, new URL('/api/v1/me', baseURL).href)) return;
    const options = { maxRedirects: 0, timeout: 3000, failOnStatusCode: false };
    const me = await page.request.get('/api/v1/me', options);
    if (me.status() === 401) return;
    if (!me.ok()) throw new Error();
    const identity = await me.json();
    const csrfToken: unknown = identity.data?.csrf_token;
    if (typeof csrfToken !== 'string' || !csrfToken) throw new Error();
    const revoked = await page.request.delete('/api/v1/sessions/current', {
      ...options,
      headers: { 'X-CSRF-Token': csrfToken },
    });
    if (!revoked.ok() && revoked.status() !== 401) throw new Error();
  } catch {
    throw new Error('清理隔离账号时无法确认服务端会话已注销');
  } finally {
    await clearSensitiveBrowserState(page);
  }
}

type WriteGuard = ReturnType<typeof createWriteGuard>;

export const test = base.extend<{ allowPost: WriteGuard['allowPost'] }>({
  allowPost: async ({ context, baseURL, trace, screenshot, video }, use) => {
    if (!baseURL) throw new Error(E2E_SKIP_REASON);
    if (trace !== 'off' || screenshot !== 'off' || video !== 'off') {
      throw new Error('真实 E2E 涉及凭据，必须关闭 trace、截图和视频');
    }

    const guard = createWriteGuard(baseURL, mutationEnabled);
    const blocked: string[] = [];
    await context.route('**/*', writeRoute(guard, blocked));
    try {
      await use(guard.allowPost);
    } finally {
      expect(blocked, '检测到未授权或重定向的业务写请求').toEqual([]);
    }
  },
  page: async ({ page, baseURL, allowPost: _allowPost }, use) => {
    if (!baseURL) throw new Error(E2E_SKIP_REASON);
    try {
      await use(page);
    } finally {
      await cleanupSession(page, baseURL);
    }
  },
});

export async function loginWithCredentials(
  page: Page,
  username: string,
  password: string,
  expectedTestId = 'main-nav',
): Promise<void> {
  await page.goto('/login');
  try {
    await fillSecret(page, 'login-username', username);
    await fillSecret(page, 'login-password', password);
    await page.getByTestId('login-submit').click();
    await expect(page.getByTestId(expectedTestId)).toBeVisible();
  } finally {
    await clearCredentialFields(page);
  }
}

export async function login(page: Page): Promise<void> {
  const username = requireEnv('E2E_USERNAME');
  const password = requireEnv('E2E_PASSWORD');
  await loginWithCredentials(page, username, password);
}

export async function logout(page: Page): Promise<void> {
  const logoutButton = page.getByTestId('logout-button');
  await expect(logoutButton).toBeVisible();
  const token = await currentSessionToken(page);
  const [response] = await Promise.all([
    page.waitForResponse((item) =>
      item.request().method() === 'DELETE' && new URL(item.url()).pathname === '/api/v1/sessions/current',
    ),
    logoutButton.click(),
  ]);
  expect(response.status()).toBe(200);
  await expect(page.getByTestId('login-form')).toBeVisible();
  await expectRevokedSession(page, token);
  await clearSensitiveBrowserState(page);
}

/**
 * Records business write requests (method + pathname only, never bodies or
 * credentials) so tests can assert an unauthorized or cancelled flow issues none.
 */
export function trackBusinessWrites(page: Page): string[] {
  const writes: string[] = [];
  page.on('request', (request) => {
    if (!isBusinessWriteRequest(request.method(), request.url())) return;
    let pathname = request.url();
    try {
      pathname = new URL(request.url()).pathname;
    } catch {
      // Keep raw URL if parsing fails.
    }
    writes.push(`${request.method().toUpperCase()} ${pathname}`);
  });
  return writes;
}
