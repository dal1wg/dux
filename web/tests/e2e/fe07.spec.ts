import { E2E_SKIP_REASON, e2eEnabled, expect, login, requireEnv, test } from './helpers';

test.describe('FE-07 资产与差异（真实 API）', () => {
  test.skip(!e2eEnabled, E2E_SKIP_REASON);

  test('集群详情展示拓扑、差异与退役记录页签', async ({ page }) => {
    const clusterId = requireEnv('E2E_CLUSTER_ID');
    await login(page);
    await page.goto('/clusters');
    await expect(page.getByTestId('cluster-table').or(page.getByTestId('state-empty'))).toBeVisible();
    await page.goto(`/clusters/${clusterId}`);
    await expect(page.getByTestId('cluster-summary')).toBeVisible();
    await expect(page.getByTestId('topology-canvas').or(page.getByTestId('topology-narrow-list'))).toBeVisible();
    await page.getByTestId('tab-differences').click();
    await expect(page.getByTestId('drift-panel')).toBeVisible();
    await page.getByTestId('tab-retired').click();
    await expect(page.getByTestId('tabpanel-retired')).toBeVisible();
  });

  test('身份冲突集群（显式夹具）：隔离横幅可见且禁止解绑等后续操作', async ({ page }) => {
    const clusterId = requireEnv('E2E_CONFLICT_CLUSTER_ID');
    const proxyGroupId = requireEnv('E2E_CONFLICT_PROXY_GROUP_ID');
    await login(page);
    await page.goto(`/clusters/${clusterId}`);
    await expect(page.getByTestId('cluster-summary')).toBeVisible();
    await expect(page.getByTestId('identity-conflict-banner')).toBeVisible();
    await expect(page.getByTestId('detach-open')).toBeDisabled();
    await expect(page.getByTestId('detach-disabled-reason')).toContainText('隔离实例');
    const proxyDetach = page.getByTestId(`proxy-detach-${proxyGroupId}`);
    await expect(proxyDetach).toBeVisible();
    await expect(proxyDetach).toBeDisabled();
    await page.getByTestId('tab-instances').click();
    await expect(page.getByTestId('instances-table')).toContainText('已隔离');
  });

  test('窄屏以可读列表展示分片与代理组', async ({ page }) => {
    const clusterId = requireEnv('E2E_CLUSTER_ID');
    await login(page);
    await page.setViewportSize({ width: 600, height: 900 });
    await page.goto(`/clusters/${clusterId}`);
    await expect(page.getByTestId('topology-narrow-list')).toBeVisible();
    await expect(page.getByTestId('topology-canvas')).toHaveCount(0);
    await expect(page.getByTestId('narrow-proxies')).toBeVisible();
  });
});
