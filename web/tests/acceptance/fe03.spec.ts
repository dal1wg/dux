import { describe, expect, it, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from '../mocks/server';
import { apiUrl, getMockState } from '@/mocks/handlers';
import { api } from '@/api';
import { FP, HOSTS, IDS } from '@/mocks/fixtures';
import type { Host } from '@/api/schema';
import hostExample from '@mocks/examples/host.json';
import hostsExample from '@mocks/examples/hosts.json';
import { envelope, flushAll, mountApp, waitForCondition } from '../utils';

const HOST_ID = {
  pending: IDS.hostPending,
  mismatch: IDS.hostMismatch,
  awaiting: IDS.hostAwaiting,
  online: IDS.hostOnline,
  onlineB: IDS.hostOnlineB,
  offline: IDS.hostOffline,
  disabled: IDS.hostDisabled,
  cross: IDS.hostCross,
};

const NEW_FP = 'deadbeef'.repeat(8);
const NEW_FP_2 = 'feedface'.repeat(8);

describe('FE-03 IDC、主机与 Minion', () => {
  it('真实 hosts/host 样例：主机状态与连接状态分离，证书展示 purpose/fingerprint/not_after', async () => {
    let detailUrl = '';
    server.use(
      http.get(apiUrl('/hosts'), () => HttpResponse.json(hostsExample)),
      http.get(apiUrl('/hosts/:id'), ({ request }) => {
        detailUrl = request.url;
        return HttpResponse.json(hostExample);
      }),
    );
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    const rowId = '10000000-0000-4000-8000-000000000002';
    await waitForCondition(() => wrapper.find(`[data-testid="host-row-${rowId}"]`).exists());
    const row = wrapper.find(`[data-testid="host-row-${rowId}"]`);
    expect(row.text()).toContain('redis-host-01');
    expect(row.find(`[data-testid="host-status-${rowId}"]`).text()).toBe('已批准');
    expect(row.find(`[data-testid="host-connection-${rowId}"]`).text()).toBe('在线');
    expect(row.find('[data-testid="host-cert-summary"]').text()).toContain('已登记运行证书');
    await row.find(`[data-testid="host-cert-${rowId}"]`).trigger('click');
    const panel = wrapper.find('[data-testid="certificate-panel"]');
    await waitForCondition(() => panel.exists() && panel.text().includes('运行证书'));
    const certTable = panel.find('[data-testid="cert-table"]');
    expect(certTable.text()).toContain('运行证书');
    expect(certTable.text()).toContain('注册证书');
    expect(certTable.text()).toContain('8f434346648f6b96df89dda901c5176b10a6d83961dd3c1ac88b59b2dc327aa4');
    expect(certTable.text()).toContain('2026-12-24 08:05:00 UTC');
    expect(certTable.text()).toContain('已撤销');
    expect(panel.find('[data-testid="cert-mismatch-warning"]').exists()).toBe(false);
    expect(new URL(detailUrl).pathname).toBe(`/api/v1/hosts/${rowId}`);
    const certFormInputs = panel.findAll('[data-testid="cert-form"] input, [data-testid="cert-form"] select');
    expect(certFormInputs.every((input) => !(input.attributes('data-testid') ?? '').includes('private'))).toBe(true);
  });

  it('三类主机状态与四类连接状态独立展示；筛选仅 pending_approval/approved/disabled', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find(`[data-testid="host-row-${HOST_ID.pending}"]`).exists());

    const statusText = (id: string) => wrapper.find(`[data-testid="host-status-${id}"]`).text();
    const connText = (id: string) => wrapper.find(`[data-testid="host-connection-${id}"]`).text();
    expect(statusText(HOST_ID.pending)).toBe('待审核');
    expect(statusText(HOST_ID.mismatch)).toBe('已批准');
    expect(statusText(HOST_ID.awaiting)).toBe('已批准');
    expect(statusText(HOST_ID.online)).toBe('已批准');
    expect(statusText(HOST_ID.offline)).toBe('已批准');
    expect(statusText(HOST_ID.disabled)).toBe('已禁用');

    expect(connText(HOST_ID.pending)).toBe('从未连接');
    expect(connText(HOST_ID.awaiting)).toBe('从未连接');
    expect(connText(HOST_ID.mismatch)).toBe('在线');
    expect(connText(HOST_ID.online)).toBe('在线');
    expect(connText(HOST_ID.offline)).toBe('未知 / 失联');
    expect(connText(HOST_ID.disabled)).toBe('已禁用');

    const options = wrapper
      .findAll('[data-testid="host-status-filter"] option')
      .map((option) => option.attributes('value'));
    expect(options).toEqual(['', 'pending_approval', 'approved', 'disabled']);

    // Available actions follow real x-role-actions and host status.
    expect(wrapper.find(`[data-testid="host-approve-${HOST_ID.pending}"]`).exists()).toBe(true);
    expect(wrapper.find(`[data-testid="host-approve-${HOST_ID.mismatch}"]`).exists()).toBe(false);
    expect(wrapper.find(`[data-testid="host-disable-${HOST_ID.offline}"]`).exists()).toBe(true);
    expect(wrapper.find(`[data-testid="host-disable-${HOST_ID.online}"]`).exists()).toBe(true);
    expect(wrapper.find(`[data-testid="host-disable-${HOST_ID.disabled}"]`).exists()).toBe(false);
    expect(wrapper.find(`[data-testid="host-cert-${HOST_ID.awaiting}"]`).text()).toContain('登记运行证书');

    // Certificate mismatch is derived in detail while host status stays approved.
    await wrapper.find(`[data-testid="host-cert-${HOST_ID.mismatch}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="cert-mismatch-warning"]').exists());
    expect(wrapper.find('[data-testid="cert-host-status"]').text()).toBe('approved');
    expect(wrapper.find('[data-testid="cert-connection-status"]').text()).toContain('online');
    expect(wrapper.find('[data-testid="cert-mismatch-warning"]').text()).toContain('不一致');
    expect(wrapper.find('[data-testid="cert-mismatch-warning"]').text()).toContain('approved');
    expect(document.body.textContent ?? '').not.toContain('宕机');
  });

  it('IDC/主机状态筛选写入非敏感 URL 参数，刷新后保留筛选条件', async () => {
    const { wrapper, router } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find('[data-testid="hosts-table"]').exists());
    const firstHostRequest = getMockState().requestLog.find(
      (entry) => entry.method === 'GET' && entry.path.endsWith('/hosts'),
    );
    expect(firstHostRequest).toBeTruthy();
    expect(new URL(firstHostRequest!.url).searchParams.get('idc_id')).toBe(IDS.idc1);

    await wrapper.find('[data-testid="host-status-filter"]').setValue('approved');
    await waitForCondition(() => {
      const requests = getMockState().requestLog.filter(
        (entry) => entry.method === 'GET' && entry.path.endsWith('/hosts'),
      );
      const last = requests[requests.length - 1];
      return Boolean(last && new URL(last.url).searchParams.get('status') === 'approved');
    });
    expect(router.currentRoute.value.query.status).toBe('approved');
    expect(router.currentRoute.value.query.idc_id).toBe(IDS.idc1);
    await waitForCondition(() => {
      const rows = wrapper.findAll('[data-testid^="host-row-"]');
      return rows.length === 5 && rows.every((row) => row.find('[data-testid^="host-status-"]').text() === '已批准');
    });

    const beforeRefresh = getMockState().requestLog.filter(
      (entry) => entry.method === 'GET' && entry.path.endsWith('/hosts'),
    ).length;
    await wrapper.find('[data-testid="hosts-refresh"]').trigger('click');
    await waitForCondition(
      () =>
        getMockState().requestLog.filter(
          (entry) => entry.method === 'GET' && entry.path.endsWith('/hosts'),
        ).length > beforeRefresh,
    );
    const requests = getMockState().requestLog.filter(
      (entry) => entry.method === 'GET' && entry.path.endsWith('/hosts'),
    );
    const last = requests[requests.length - 1]!;
    const url = new URL(last.url);
    expect(url.searchParams.get('idc_id')).toBe(IDS.idc1);
    expect(url.searchParams.get('status')).toBe('approved');
    expect((wrapper.find('[data-testid="host-status-filter"]').element as HTMLSelectElement).value).toBe('approved');
    expect((wrapper.find('[data-testid="host-idc-filter"]').element as HTMLSelectElement).value).toBe(IDS.idc1);
  });

  it('登记主机仅提交 idc_id/rack_id/name/mode，不接受私钥或 hostname/cert 字段', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find('[data-testid="hosts-table"]').exists());
    await wrapper.find('[data-testid="host-register-open"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="host-register-name"]').exists());

    const idcSelect = wrapper.find('[data-testid="host-register-idc"]');
    expect((idcSelect.element as HTMLSelectElement).value).toBe('');
    const idcOptions = wrapper.findAll('[data-testid="host-register-idc"] option');
    expect(idcOptions.length).toBe(2);
    expect(idcOptions[0]!.text()).toContain('请选择 IDC');
    expect(idcOptions[1]!.text()).toContain('华东一区');
    await wrapper.find('[data-testid="host-register-name"]').setValue('new-host-0');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await flushAll(2);
    expect(wrapper.find('[data-testid="host-register-error"]').text()).toContain('请选择 IDC');
    expect(
      getMockState().requestLog.filter(
        (entry) => entry.method === 'POST' && entry.path.endsWith('/hosts'),
      ).length,
    ).toBe(0);
    await idcSelect.setValue(IDS.idc1);
    await wrapper.find('[data-testid="host-register-name"]').setValue('');
    expect(wrapper.find('[data-testid="host-register-hostname"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="host-register-fingerprint"]').exists()).toBe(false);
    const inputs = wrapper.findAll('[data-testid="confirm-dialog"] input, [data-testid="confirm-dialog"] textarea');
    for (const input of inputs) {
      const identity = `${input.attributes('id') ?? ''} ${input.attributes('name') ?? ''} ${input.attributes('data-testid') ?? ''}`.toLowerCase();
      expect(identity).not.toContain('private');
      expect(identity).not.toContain('key');
    }

    await wrapper.find('[data-testid="host-register-name"]').setValue('new-host-1');
    await wrapper.find('[data-testid="host-register-rack-id"]').setValue('rack-z9');
    await wrapper.find('[data-testid="host-register-mode"]').setValue('exclusive');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => !wrapper.find('[data-testid="confirm-dialog"]').exists());
    await waitForCondition(() => wrapper.text().includes('new-host-1'));

    const post = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith('/hosts'),
    );
    expect(post).toBeTruthy();
    const body = post!.body as Record<string, unknown>;
    expect(Object.keys(body).sort()).toEqual(['idc_id', 'mode', 'name', 'rack_id']);
    expect(body.idc_id).toBe(IDS.idc1);
    expect(body.name).toBe('new-host-1');
    expect(body.rack_id).toBe('rack-z9');
    expect(body.mode).toBe('exclusive');
    expect(post!.headers['x-csrf-token']).toBe('test-csrf-token');
    expect(post!.headers['idempotency-key']).toBeTruthy();
    expect(wrapper.find('[data-testid="hosts-notice"]').text()).toContain('pending_approval');

    const created = getMockState().hosts.find((host) => host.name === 'new-host-1')!;
    const row = wrapper.find(`[data-testid="host-row-${created.id}"]`);
    expect(row.find(`[data-testid="host-status-${created.id}"]`).text()).toBe('待审核');
    expect(row.find(`[data-testid="host-connection-${created.id}"]`).text()).toBe('从未连接');
    expect(row.find(`[data-testid="host-cert-${created.id}"]`).text()).toContain('登记注册证书');

    // Optional rack_id is omitted when blank; IDC still must be chosen explicitly.
    await wrapper.find('[data-testid="host-register-open"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="host-register-name"]').exists());
    expect((wrapper.find('[data-testid="host-register-idc"]').element as HTMLSelectElement).value).toBe('');
    await wrapper.find('[data-testid="host-register-idc"]').setValue(IDS.idc1);
    await wrapper.find('[data-testid="host-register-name"]').setValue('new-host-2');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.text().includes('new-host-2'));
    const posts = getMockState().requestLog.filter(
      (entry) => entry.method === 'POST' && entry.path.endsWith('/hosts'),
    );
    const secondBody = posts[posts.length - 1]!.body as Record<string, unknown>;
    expect(Object.keys(secondBody).sort()).toEqual(['idc_id', 'mode', 'name']);
  });

  it('证书面板按 purpose=register|runtime、fingerprint、not_after 登记，返回后重新读取主机详情', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find(`[data-testid="host-cert-${HOST_ID.awaiting}"]`).exists());
    await wrapper.find(`[data-testid="host-cert-${HOST_ID.awaiting}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="certificate-panel"]').exists());
    await waitForCondition(() => wrapper.find('[data-testid="cert-table"]').text().includes(FP.awaitingRegister));
    const panel = wrapper.find('[data-testid="certificate-panel"]');
    expect(panel.find('[data-testid="cert-table"]').text()).toContain('注册证书');

    // Invalid fingerprint is rejected locally without a request.
    await panel.find('[data-testid="cert-purpose"]').setValue('runtime');
    await panel.find('[data-testid="cert-fingerprint"]').setValue('not-a-hex-fingerprint');
    await panel.find('[data-testid="cert-not-after"]').setValue('2027-12-31T00:00:00Z');
    await panel.find('[data-testid="cert-form"]').trigger('submit');
    await flushAll(2);
    expect(panel.find('[data-testid="cert-local-error"]').text()).toContain('64');
    expect(
      getMockState().requestLog.filter(
        (entry) => entry.method === 'POST' && entry.path.endsWith('/certificates'),
      ).length,
    ).toBe(0);

    await panel.find('[data-testid="cert-fingerprint"]').setValue(NEW_FP);
    await panel.find('[data-testid="cert-form"]').trigger('submit');
    await waitForCondition(() => wrapper.find('[data-testid="cert-saved"]').exists());

    const post = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith(`/hosts/${HOST_ID.awaiting}/certificates`),
    );
    expect(post).toBeTruthy();
    const body = post!.body as Record<string, unknown>;
    expect(Object.keys(body).sort()).toEqual(['fingerprint', 'not_after', 'purpose']);
    expect(body.purpose).toBe('runtime');
    expect(body.fingerprint).toBe(NEW_FP);
    expect(body.not_after).toBe('2027-12-31T00:00:00Z');
    expect('private_key' in body).toBe(false);
    expect(post!.headers['x-csrf-token']).toBe('test-csrf-token');
    expect(post!.headers['idempotency-key']).toBeTruthy();
    await waitForCondition(() => wrapper.find('[data-testid="cert-table"]').text().includes(NEW_FP));
    expect(wrapper.find('[data-testid="cert-table"]').text()).toContain('运行证书');
    expect(wrapper.find('[data-testid="cert-has-runtime"]').text()).toBe('已登记');
    // Host approval status and connection state remain independent; registering a cert does not fake an online connection.
    expect(wrapper.find('[data-testid="cert-host-status"]').text()).toBe('approved');
    expect(wrapper.find('[data-testid="cert-connection-status"]').text()).toContain('never_connected');
    const detailCalls = getMockState().requestLog.filter(
      (entry) => entry.method === 'GET' && entry.path.endsWith(`/hosts/${HOST_ID.awaiting}`),
    );
    expect(detailCalls.length).toBeGreaterThanOrEqual(2);

    // Runtime certificate on a pending host is rejected by the server contract rule.
    await wrapper.find('[data-testid="cert-close"]').trigger('click');
    await waitForCondition(() => !wrapper.find('[data-testid="certificate-panel"]').exists());
    await wrapper.find(`[data-testid="host-cert-${HOST_ID.pending}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="certificate-panel"]').exists());
    const pendingPanel = wrapper.find('[data-testid="certificate-panel"]');
    await waitForCondition(() => pendingPanel.find('[data-testid="cert-purpose"]').exists());
    await pendingPanel.find('[data-testid="cert-purpose"]').setValue('runtime');
    await pendingPanel.find('[data-testid="cert-fingerprint"]').setValue(NEW_FP_2);
    await pendingPanel.find('[data-testid="cert-not-after"]').setValue('2027-12-31T00:00:00Z');
    await pendingPanel.find('[data-testid="cert-form"]').trigger('submit');
    await waitForCondition(() => wrapper.find('[data-testid="state-error"]').exists());
    expect(wrapper.find('[data-testid="state-error"]').text()).toContain('HOST_NOT_APPROVED');
  });

  it('登记超时只重试原意图并沿用同一 Idempotency-Key', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find('[data-testid="hosts-table"]').exists());
    await wrapper.find('[data-testid="host-register-open"]').trigger('click');
    await wrapper.find('[data-testid="host-register-idc"]').setValue(IDS.idc1);
    await wrapper.find('[data-testid="host-register-name"]').setValue('timeout-host');

    const register = vi.spyOn(api, 'registerHost').mockImplementationOnce((_body, options) =>
      new Promise((_resolve, reject) => {
        options?.signal?.addEventListener('abort', () => reject(new Error('aborted')), { once: true });
      }),
    );
    vi.useFakeTimers();
    try {
      await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
      await vi.advanceTimersByTimeAsync(15_000);
      expect(wrapper.find('[data-testid="host-register-retry"]').exists()).toBe(true);
      expect(register).toHaveBeenCalledOnce();
    } finally {
      vi.useRealTimers();
    }

    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.text().includes('timeout-host') &&
      !wrapper.find('[data-testid="confirm-dialog"]').exists());
    const firstKey = register.mock.calls[0]?.[1]?.idempotencyKey;
    expect(firstKey).toBeTruthy();
    expect(register.mock.calls[1]?.[0]).toEqual(register.mock.calls[0]?.[0]);
    const post = getMockState().requestLog.find((entry) => entry.method === 'POST' && entry.path.endsWith('/hosts'));
    expect(post?.headers['idempotency-key']).toBe(firstKey);
  });

  it('批准与禁用后刷新状态与可用动作，禁用确认默认聚焦取消', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find(`[data-testid="host-approve-${HOST_ID.pending}"]`).exists());
    await wrapper.find(`[data-testid="host-approve-${HOST_ID.pending}"]`).trigger('click');
    await waitForCondition(() =>
      wrapper.find(`[data-testid="host-status-${HOST_ID.pending}"]`).text().includes('已批准'),
    );
    expect(wrapper.find(`[data-testid="host-approve-${HOST_ID.pending}"]`).exists()).toBe(false);
    expect(wrapper.find(`[data-testid="host-connection-${HOST_ID.pending}"]`).text()).toBe('从未连接');
    expect(wrapper.find(`[data-testid="host-cert-${HOST_ID.pending}"]`).text()).toContain('登记运行证书');
    const approveReq = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith(`/hosts/${HOST_ID.pending}/approve`),
    );
    expect(approveReq?.headers['x-csrf-token']).toBe('test-csrf-token');

    await wrapper.find(`[data-testid="host-disable-${HOST_ID.online}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="confirm-dialog"]').exists());
    await flushAll(2);
    expect(document.activeElement).toBe(wrapper.find('[data-testid="dialog-cancel"]').element);
    expect(wrapper.find('[data-testid="dialog-description"]').text()).toContain('禁用后立即断开会话并拒绝重连');
    expect(wrapper.find('[data-testid="dialog-hint"]').text()).toContain('不会停止被管数据库实例');

    await wrapper.find('[data-testid="dialog-cancel"]').trigger('click');
    await flushAll(2);
    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false);
    expect(
      getMockState().requestLog.filter(
        (entry) => entry.method === 'POST' && entry.path.endsWith(`/hosts/${HOST_ID.online}/disable`),
      ).length,
    ).toBe(0);

    await wrapper.find(`[data-testid="host-disable-${HOST_ID.online}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="confirm-dialog"]').exists());
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() =>
      wrapper.find(`[data-testid="host-status-${HOST_ID.online}"]`).text().includes('已禁用'),
    );
    expect(wrapper.find(`[data-testid="host-connection-${HOST_ID.online}"]`).text()).toBe('已禁用');
    expect(wrapper.find(`[data-testid="host-disable-${HOST_ID.online}"]`).exists()).toBe(false);
    expect(wrapper.find(`[data-testid="host-row-${HOST_ID.online}"]`).text()).toContain('无可用动作');
  });

  it('按真实 x-role-actions 控制按钮：DBA 可发现不可审批/登记/禁用，只读无发现与操作', async () => {
    const dba = await mountApp({ user: 'dba', route: '/hosts' });
    await waitForCondition(() => dba.wrapper.find('[data-testid="hosts-table"]').exists());
    expect(dba.wrapper.find('[data-testid="host-register-open"]').exists()).toBe(false);
    expect(dba.wrapper.find(`[data-testid="host-approve-${HOST_ID.pending}"]`).exists()).toBe(false);
    expect(dba.wrapper.find(`[data-testid="host-disable-${HOST_ID.online}"]`).exists()).toBe(false);
    expect(dba.wrapper.find('[data-testid="start-panel"]').exists()).toBe(true);
    expect(dba.wrapper.find(`[data-testid="host-select-${HOST_ID.online}"]`).exists()).toBe(true);
    await dba.wrapper.find(`[data-testid="host-cert-${HOST_ID.awaiting}"]`).trigger('click');
    await waitForCondition(() => dba.wrapper.find('[data-testid="certificate-panel"]').exists());
    expect(dba.wrapper.find('[data-testid="cert-form"]').exists()).toBe(false);
    expect(dba.wrapper.find('[data-testid="certificate-panel"]').text()).toContain('只读');
    dba.wrapper.unmount();

    const readonly = await mountApp({ user: 'readonly', route: '/hosts' });
    await waitForCondition(() => readonly.wrapper.find('[data-testid="hosts-table"]').exists());
    expect(readonly.wrapper.find('[data-testid="start-panel"]').exists()).toBe(false);
    expect(readonly.wrapper.find(`[data-testid="host-select-${HOST_ID.online}"]`).exists()).toBe(false);
    expect(readonly.wrapper.find('[data-testid="host-register-open"]').exists()).toBe(false);
    expect(readonly.wrapper.find(`[data-testid="host-approve-${HOST_ID.pending}"]`).exists()).toBe(false);
    expect(readonly.wrapper.find(`[data-testid="host-disable-${HOST_ID.online}"]`).exists()).toBe(false);
  });

  it('真实重连后刷新仍定位同一主机，主机状态不变而连接状态更新', async () => {
    const offline = HOSTS.find((host) => host.id === HOST_ID.offline)!;
    const reconnected: Host = {
      ...offline,
      connection: {
        ...offline.connection,
        status: 'online',
        online: true,
        epoch: 6,
        last_seen: '2026-12-18T10:01:00Z',
      },
    };
    let calls = 0;
    server.use(
      http.get(apiUrl('/hosts'), () => {
        calls += 1;
        const items = calls === 1 ? [offline] : [reconnected];
        return HttpResponse.json(envelope({ items, next_cursor: null }, `req-reconnect-${calls}`));
      }),
    );
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => {
      const badge = wrapper.find(`[data-testid="host-connection-${HOST_ID.offline}"]`);
      return badge.exists() && badge.text().includes('失联');
    });
    await wrapper.find('[data-testid="hosts-refresh"]').trigger('click');
    await waitForCondition(() => {
      const badge = wrapper.find(`[data-testid="host-connection-${HOST_ID.offline}"]`);
      return badge.exists() && badge.text().includes('在线');
    });
    expect(wrapper.find(`[data-testid="host-status-${HOST_ID.offline}"]`).text()).toBe('已批准');
    expect(wrapper.findAll(`[data-testid="host-row-${HOST_ID.offline}"]`).length).toBe(1);
    expect(wrapper.find(`[data-testid="host-row-${HOST_ID.offline}"]`).text()).toContain('会话代次 6');
    expect(calls).toBeGreaterThanOrEqual(2);
  });

  it('不展示也不选择跨范围主机，不可选主机禁选且不进入提交', async () => {
    server.use(
      http.get(apiUrl('/hosts'), () =>
        HttpResponse.json(envelope({ items: HOSTS, next_cursor: null }, 'req-cross')),
      ),
    );
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find(`[data-testid="host-row-${HOST_ID.online}"]`).exists());
    expect(wrapper.find(`[data-testid="host-row-${HOST_ID.cross}"]`).exists()).toBe(false);
    expect(wrapper.text()).not.toContain('cross-scope-host');
    expect(wrapper.find('[data-testid="hosts-ignored-note"]').text()).toContain('1 条');
    expect(
      wrapper.find(`[data-testid="host-select-${HOST_ID.pending}"]`).attributes('disabled'),
    ).toBeDefined();
    expect(
      wrapper.find(`[data-testid="host-select-${HOST_ID.disabled}"]`).attributes('disabled'),
    ).toBeDefined();

    await wrapper.find(`[data-testid="host-select-${HOST_ID.online}"]`).setValue(true);
    await flushAll(2);
    const summary = wrapper.find('[data-testid="start-panel-summary"]').text();
    expect(summary).toContain(HOST_ID.online);
    expect(summary).not.toContain(HOST_ID.cross);
    expect(summary).toContain('1 台主机');
  });
});
