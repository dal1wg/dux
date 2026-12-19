import {
  E2E_SKIP_REASON,
  MUTATION_SKIP_REASON,
  clearCredentialFields,
  currentSessionToken,
  e2eEnabled,
  expect,
  expectRevokedSession,
  fillSecret,
  login,
  loginWithCredentials,
  logout,
  mutationEnabled,
  requireEnv,
  test,
  trackBusinessWrites,
} from './helpers';

test.describe('FE-02 登录、授权和审计（真实 API）', () => {
  test.skip(!e2eEnabled, E2E_SKIP_REASON);

  test('登录后按请求编号检索审计，注销后会话与页面内容清空', async ({ page }) => {
    const requestId = requireEnv('E2E_AUDIT_REQUEST_ID');
    await login(page);
    await page.goto('/system/access');
    await page.getByTestId('audit-request-id-input').fill(requestId);
    await page.getByTestId('audit-search').click();
    await expect(page).toHaveURL(new RegExp(`request_id=${encodeURIComponent(requestId)}`));
    await expect(page.getByTestId('audit-table')).toContainText(requestId);

    await logout(page);
    await expect(page.getByTestId('login-form')).toBeVisible();
    await expect(page.getByTestId('audit-table')).toHaveCount(0);
    expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
  });

  test('只读账号看不到管理员菜单，直达系统状态页被拦截且不产生业务写请求', async ({ page }) => {
    const username = requireEnv('E2E_READONLY_USERNAME');
    const password = requireEnv('E2E_READONLY_PASSWORD');
    const clusterId = requireEnv('E2E_CLUSTER_ID');
    const writes = trackBusinessWrites(page);
    await loginWithCredentials(page, username, password);
    await expect(page.getByTestId('main-nav')).not.toContainText('系统状态');

    await page.goto('/hosts');
    await expect(page.getByTestId('hosts-table').or(page.getByTestId('state-empty'))).toBeVisible();
    await expect(page.getByTestId('host-register-open')).toHaveCount(0);
    await expect(page.locator('[data-testid^="host-approve-"]')).toHaveCount(0);
    await expect(page.locator('[data-testid^="host-cert-summary"]').first()).toBeVisible();
    await expect(page.locator('[data-testid^="host-disable-"]')).toHaveCount(0);

    await page.goto('/clusters');
    await expect(page.getByTestId('cluster-table').or(page.getByTestId('state-empty'))).toBeVisible();
    await page.goto(`/clusters/${clusterId}`);
    await expect(page.getByTestId('cluster-summary')).toBeVisible();
    await expect(page.getByTestId('detach-open')).toBeDisabled();
    await expect(page.locator('[data-testid^="proxy-detach-"]')).toHaveCount(0);
    await expect(page.locator('[data-testid^="reconcile-open-"]')).toHaveCount(0);

    await page.goto('/system');
    await expect(page.getByTestId('state-forbidden')).toBeVisible();
    await page.goto('/system/access');
    await expect(page.getByTestId('state-forbidden')).toBeVisible();

    expect(writes, `只读账号不应发出业务写请求：${writes.join(', ')}`).toEqual([]);
    await logout(page);
  });

  test('首次改密：强制改密页仅保留改密与注销，成功后清理会话并用新密码重新登录', async ({
    page,
    allowPost,
  }) => {
    test.skip(!mutationEnabled, MUTATION_SKIP_REASON);
    const username = requireEnv('E2E_MUST_CHANGE_USERNAME');
    const initialPassword = requireEnv('E2E_MUST_CHANGE_PASSWORD');
    const newPassword = requireEnv('E2E_MUST_CHANGE_NEW_PASSWORD');
    if (newPassword === initialPassword) {
      throw new Error('E2E_MUST_CHANGE_NEW_PASSWORD 必须与初始密码不同');
    }
    if (username === process.env.E2E_USERNAME?.trim() || username === process.env.E2E_READONLY_USERNAME?.trim()) {
      throw new Error('E2E_MUST_CHANGE_USERNAME 必须是专用的可重置改密账号');
    }

    const writes = trackBusinessWrites(page);
    await loginWithCredentials(page, username, initialPassword, 'change-password-page');
    const oldToken = await currentSessionToken(page);
    const me = await page.request.get('/api/v1/me', { maxRedirects: 0 });
    expect(me.status()).toBe(200);
    const { data } = await me.json();
    expect(data?.user?.username === username, '需登录明确指定的改密账号').toBe(true);
    expect(data?.user?.must_change_password).toBe(true);

    await page.goto('/hosts');
    await expect(page).toHaveURL(/\/change-password$/);
    await expect(page.getByTestId('change-password-form')).toBeVisible();
    await expect(page.getByTestId('main-nav')).toHaveCount(0);
    await expect(page.getByTestId('scope-select')).toHaveCount(0);
    await expect(page.getByTestId('logout-button')).toBeVisible();
    expect(writes).toEqual([]);

    allowPost('/api/v1/me/password');
    try {
      await fillSecret(page, 'current-password', initialPassword);
      await fillSecret(page, 'new-password', newPassword);
      await fillSecret(page, 'confirm-password', newPassword);
      await page.getByTestId('change-password-submit').click();
      await expect(page.getByTestId('login-form')).toBeVisible();
    } finally {
      await clearCredentialFields(page);
    }
    await expect(page.getByTestId('change-password-page')).toHaveCount(0);
    await expect(page.getByTestId('login-notice')).toContainText('密码已修改');
    expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);

    await expectRevokedSession(page, oldToken);
    await page.goto('/hosts');
    await expect(page.getByTestId('login-form')).toBeVisible();

    await loginWithCredentials(page, username, newPassword, 'main-nav');
    await logout(page);
    await expect(page.getByTestId('login-form')).toBeVisible();
    expect(await page.evaluate(() => localStorage.length + sessionStorage.length)).toBe(0);
    await page.goto('/system');
    await expect(page.getByTestId('login-form')).toBeVisible();
    expect(writes).toEqual(['POST /api/v1/me/password']);
  });
});
