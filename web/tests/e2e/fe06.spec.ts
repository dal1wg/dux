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

test.describe('FE-06 拓扑复核与确认（真实 API）', () => {
  test.skip(!e2eEnabled, E2E_SKIP_REASON);

  test('展示观测版本、成员、冲突与过期时间，重新扫入口可用', async ({ page }) => {
    const candidateId = requireEnv('E2E_CANDIDATE_ID');
    await login(page);
    await page.goto(`/candidates/${candidateId}`);
    await expect(page.getByTestId('review-version')).toContainText('观测版本');
    await expect(page.getByTestId('review-validity')).toBeVisible();
    await expect(page.getByTestId('review-validity')).not.toContainText('复核已过期');
    await expect(page.getByTestId('review-members')).toBeVisible();
    await expect(page.getByTestId('confirm-panel')).toBeVisible();
    await expect(page.getByTestId('recheck-button')).toBeVisible();
  });

  test('复核过期候选（显式夹具）：展示已过期并禁用确认', async ({ page }) => {
    const candidateId = requireEnv('E2E_EXPIRED_CANDIDATE_ID');
    await login(page);
    await page.goto(`/candidates/${candidateId}`);
    await expect(page.getByTestId('review-validity')).toContainText('复核已过期');
    await expect(page.getByTestId('expired-banner')).toBeVisible();
    await expect(page.getByTestId('confirm-submit')).toBeDisabled();
    await expect(page.getByTestId('confirm-disabled-reason')).toContainText('已过期');
  });

  test('指定候选重新扫后进入新运行', async ({ page, allowPost }) => {
    test.skip(!mutationEnabled, MUTATION_SKIP_REASON);
    const candidateId = requireEnv('E2E_RECHECK_CANDIDATE_ID');
    allowPost(`/api/v1/candidates/${encodeURIComponent(candidateId)}/recheck`, (body) =>
      typeof body.version === 'number' && Number.isInteger(body.version) && body.version >= 1,
    );
    await login(page);
    await page.goto(`/candidates/${candidateId}`);
    const recheck = page.getByTestId('recheck-button');
    await expect(recheck).toBeEnabled();
    const [response] = await Promise.all([
      page.waitForResponse((item) => item.request().method() === 'POST' &&
        new URL(item.url()).pathname === `/api/v1/candidates/${encodeURIComponent(candidateId)}/recheck`),
      recheck.click(),
    ]);
    expect(response.status()).toBe(202);
    expect(Boolean(await response.request().headerValue('idempotency-key'))).toBe(true);
    await expect(page).toHaveURL((url) => /^\/discoveries\/[^/]+$/.test(url.pathname) &&
      url.searchParams.get('candidate_id') === candidateId);
    await expect(page.getByTestId('discovery-run-state')).toBeVisible();
    await expect(page.getByTestId(`candidate-${candidateId}`)).toBeVisible({ timeout: 45_000 });
  });

  test('单机确认必须显式声明，确认成功后进入集群详情', async ({ page, allowPost }) => {
    test.skip(!mutationEnabled, MUTATION_SKIP_REASON);
    const candidateId = requireEnv('E2E_STANDALONE_CANDIDATE_ID');
    const clusterNamePrefix = requireEnv('E2E_STANDALONE_CLUSTER_NAME_PREFIX');
    const name = `${clusterNamePrefix}-${Date.now()}`;
    allowPost(`/api/v1/candidates/${encodeURIComponent(candidateId)}/confirm`, (body) =>
      body.name === name && body.topology === 'standalone',
    );
    await login(page);
    await page.goto(`/candidates/${candidateId}`);
    const submit = page.getByTestId('confirm-submit');
    await expect(submit).toBeDisabled();
    await page.getByTestId('standalone-declare').check();
    await expect(submit).toBeEnabled();
    await page.getByTestId('confirm-name').fill(name);
    await submit.click();
    await expect(page).toHaveURL(/\/clusters\/[^/]+$/);
    await expect(page.getByTestId('cluster-page')).toBeVisible();
  });

  test('解除平台关联对话框明确不会停机且默认聚焦取消，取消不发送解绑请求', async ({
    page,
  }) => {
    test.skip(!mutationEnabled, MUTATION_SKIP_REASON);
    const clusterId = requireEnv('E2E_DETACHABLE_CLUSTER_ID');
    const writes = trackBusinessWrites(page);
    await login(page);
    await page.goto(`/clusters/${clusterId}`);
    const detach = page.getByTestId('detach-open');
    await expect(detach).toBeVisible();
    await expect(detach).toBeEnabled();
    await detach.click();
    await expect(page.getByTestId('confirm-dialog')).toBeVisible();
    await expect(page.getByTestId('dialog-description')).toContainText('不会停止实例');
    await expect(page.getByTestId('dialog-cancel')).toBeFocused();
    await page.getByTestId('dialog-cancel').click();
    await expect(page.getByTestId('confirm-dialog')).toHaveCount(0);
    expect(writes, `取消解除关联不应发出业务写请求：${writes.join(', ')}`).toEqual([]);
  });
});
