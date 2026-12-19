import {
  E2E_SKIP_REASON,
  MUTATION_SKIP_REASON,
  e2eEnabled,
  expect,
  login,
  mutationEnabled,
  requireEnv,
  test,
  trackBusinessWrites,
} from './helpers';

test.describe('FE-05 批量发现（真实 API）', () => {
  test.skip(!e2eEnabled, E2E_SKIP_REASON);

  test('勾选授权主机发起发现，按 run_id 跳转并展示逐机结果与候选', async ({ page, allowPost }) => {
    test.skip(!mutationEnabled, MUTATION_SKIP_REASON);
    const hostId = requireEnv('E2E_HOST_ID');
    allowPost('/api/v1/discoveries', (body) =>
      Array.isArray(body.host_ids) && body.host_ids.length === 1 && body.host_ids[0] === hostId,
    );
    await login(page);
    await page.goto('/hosts');
    const checkbox = page.getByTestId(`host-select-${hostId}`);
    await expect(checkbox).toBeVisible();
    await checkbox.check();
    const startButton = page.getByTestId('start-discovery-button');
    await expect(startButton).toBeEnabled();
    await startButton.click();
    await expect(page).toHaveURL(/\/discoveries\/[^/]+$/);
    await expect(page.getByTestId('discovery-page')).toBeVisible();
    await expect(page.getByTestId('discovery-run-state')).toBeVisible();
    await expect(page.getByTestId(`target-result-${hostId}`)).toBeVisible();
    await expect(page.getByTestId('candidates-panel').locator('article').first()).toBeVisible({ timeout: 45_000 });
    const body = await page.locator('body').innerText();
    expect(body).not.toContain('--requirepass');
    expect(body).not.toContain('process_args');
  });

  test('部分失败夹具可定位主机并展示候选，不产生业务写请求', async ({ page }) => {
    const runId = requireEnv('E2E_PARTIAL_RUN_ID');
    const writes = trackBusinessWrites(page);
    await login(page);
    await page.goto(`/discoveries/${runId}`);
    await expect(page.getByTestId('discovery-partial-banner')).toBeVisible();
    await expect(page.getByTestId('failed-hosts-panel')).toBeVisible();
    await expect(page.getByTestId('candidates-panel').locator('article').first()).toBeVisible({ timeout: 45_000 });
    expect(writes, `只读查看发现详情不应发出业务写请求：${writes.join(', ')}`).toEqual([]);
  });
});
