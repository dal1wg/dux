import { E2E_SKIP_REASON, e2eEnabled, expect, login, requireEnv, test } from './helpers';

test.describe('FE-04 运行详情与提交保护（真实 API）', () => {
  test.skip(!e2eEnabled, E2E_SKIP_REASON);

  test('运行页展示步骤、逐机结果与证据', async ({ page }) => {
    const runId = requireEnv('E2E_RUN_ID');
    await login(page);
    await page.goto(`/runs/${runId}`);
    await expect(page.getByTestId('run-state')).toBeVisible();
    await expect(page.getByTestId('run-results')).toBeVisible();
    await page.goto('/forbidden');
    await expect(page.getByTestId('state-forbidden')).toBeVisible();
  });

  test('未知结果运行（显式夹具）：提示需现场核验且不出现普通重试按钮', async ({ page }) => {
    const runId = requireEnv('E2E_UNKNOWN_RUN_ID');
    await login(page);
    await page.goto(`/runs/${runId}`);
    await expect(page.getByTestId('run-state')).toContainText('结果未知');
    await expect(page.getByTestId('needs-review-banner')).toBeVisible();
    await expect(page.getByRole('button', { name: /重试/ })).toHaveCount(0);
  });
});
