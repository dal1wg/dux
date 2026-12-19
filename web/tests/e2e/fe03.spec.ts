import {
  E2E_SKIP_REASON,
  MUTATION_SKIP_REASON,
  e2eEnabled,
  expect,
  login,
  mutationEnabled,
  requireEnv,
  test,
} from './helpers';

test.describe('FE-03 IDC、主机与 Minion（真实 API）', () => {
  test.skip(!e2eEnabled, E2E_SKIP_REASON);

  test('登记隔离测试主机、审核并观察状态与可用动作刷新', async ({ page, allowPost }) => {
    test.skip(!mutationEnabled, MUTATION_SKIP_REASON);
    const idcId = requireEnv('E2E_IDC_ID');
    const hostNamePrefix = requireEnv('E2E_HOST_NAME_PREFIX');
    const unique = `${hostNamePrefix}-${Date.now()}`;
    allowPost('/api/v1/hosts', (body) =>
      body.idc_id === idcId && body.rack_id === undefined && body.name === unique && body.mode === 'shared',
    );

    await login(page);
    await page.goto('/hosts');
    await expect(page.getByTestId('hosts-table').or(page.getByTestId('state-empty'))).toBeVisible();
    await page.getByTestId('host-register-open').click();

    const idcSelect = page.getByTestId('host-register-idc');
    await expect(idcSelect).toBeVisible();
    await expect(idcSelect).toHaveValue('');
    await idcSelect.selectOption(idcId);
    await page.getByTestId('host-register-name').fill(unique);
    await page.getByTestId('host-register-mode').selectOption('shared');
    await page.getByTestId('dialog-confirm').click();
    await expect(page.getByTestId('confirm-dialog')).toHaveCount(0);
    await expect(page.getByTestId('hosts-table')).toContainText(unique);
    const row = page.locator('[data-testid^="host-row-"]').filter({
      has: page.getByText(unique, { exact: true }),
    });
    await expect(row).toContainText('待审核');

    const rowId = await row.getAttribute('data-testid');
    const hostId = rowId?.match(/^host-row-([0-9a-f-]{36})$/i)?.[1];
    if (!hostId) throw new Error('新登记的隔离主机缺少有效主机 ID');
    allowPost(`/api/v1/hosts/${hostId}/approve`);
    await row.locator('[data-testid^="host-approve-"]').click();
    await expect(row).toContainText('已批准');
  });
});
