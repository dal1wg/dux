import { E2E_SKIP_REASON, e2eEnabled, expect, login, test } from './helpers';

test.describe('FE-01 工程、客户端与状态页（真实 API）', () => {
  test.skip(!e2eEnabled, E2E_SKIP_REASON);
  test('未登录访问状态页不泄露详情，管理员登录后展示角色、依赖、请求编号与 UTC 时间', async ({
    page,
  }) => {
    await page.goto('/system');
    await expect(page.getByTestId('login-form')).toBeVisible();
    await expect(page.getByText('元数据库')).toHaveCount(0);

    await login(page);
    await page.goto('/system');
    await expect(page.getByTestId('status-role')).toBeVisible();
    await expect(page.getByTestId('status-request-id')).not.toHaveText('—');
    await expect(page.getByTestId('status-updated-at')).toContainText('UTC');
    await expect(page.getByTestId('status-dependencies')).toBeVisible();
    const body = await page.locator('body').innerText();
    expect(body).not.toMatch(/(mysql|postgres|redis|valkey):\/\//i);
  });
});
