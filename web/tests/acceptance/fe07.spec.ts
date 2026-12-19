import { describe, expect, it } from 'vitest';
import clusterExample from '@mocks/examples/cluster.json';
import clustersExample from '@mocks/examples/clusters.json';
import reconcileReplacementExample from '@mocks/examples/reconcile-replacement.json';
import reconcileSameExample from '@mocks/examples/reconcile-same.json';
import { http, HttpResponse } from 'msw';
import { server } from '../mocks/server';
import { apiUrl, getMockState } from '@/mocks/handlers';
import { IDS } from '@/mocks/fixtures';
import { flushAll, mountApp, waitForCondition } from '../utils';

function installMatchMedia(initialNarrow: boolean) {
  const original = window.matchMedia;
  let narrow = initialNarrow;
  const listeners = new Set<(event: MediaQueryListEvent) => void>();
  const legacyListeners = new Set<() => void>();
  const mql = {
    get matches() {
      return narrow;
    },
    media: '(max-width: 860px)',
    onchange: null,
    addEventListener: (_type: string, listener: (event: MediaQueryListEvent) => void) => {
      listeners.add(listener);
    },
    removeEventListener: (_type: string, listener: (event: MediaQueryListEvent) => void) => {
      listeners.delete(listener);
    },
    addListener: (listener: () => void) => legacyListeners.add(listener),
    removeListener: (listener: () => void) => legacyListeners.delete(listener),
    dispatchEvent: () => false,
  };
  window.matchMedia = (() => mql) as unknown as typeof window.matchMedia;
  return {
    set(next: boolean) {
      narrow = next;
      for (const listener of listeners) listener({ matches: next } as MediaQueryListEvent);
      for (const listener of legacyListeners) listener();
    },
    restore() {
      window.matchMedia = original;
    },
  };
}

describe('FE-07 资产与差异', () => {
  it('集群列表按当前项目与 IDC 过滤，展示真实状态与新鲜度并保持筛选条件刷新', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: '/clusters' });
    await waitForCondition(() => wrapper.find('[data-testid="cluster-table"]').exists());
    expect(wrapper.find('[data-testid="mock-only-notice"]').exists()).toBe(false);
    const firstRequest = getMockState().requestLog.find(
      (entry) => entry.method === 'GET' && entry.path.endsWith('/clusters'),
    );
    const firstUrl = new URL(firstRequest!.url);
    expect(firstUrl.searchParams.get('project_id')).toBe(IDS.projectA);
    expect(firstUrl.searchParams.get('idc_id')).toBe(IDS.idc1);

    const tableText = wrapper.find('[data-testid="cluster-table"]').text();
    expect(tableText).toContain('cache-prod');
    expect(tableText).toContain('cache-identity-conflict');
    expect(tableText).toContain('cache-offline');
    expect(tableText).not.toContain('cache-north');
    expect(tableText).toContain('原生 Cluster');
    expect(wrapper.find(`[data-testid="cluster-freshness-${IDS.clusterOffline}"]`).text()).toContain('未知');
    expect(wrapper.find(`[data-testid="cluster-status-${IDS.clusterA}"]`).text()).toContain('活跃');
    expect(tableText).toContain('2026-12-17 09:59:30 UTC');
    expect(tableText).not.toContain('宕机');

    const before = getMockState().requestLog.filter(
      (entry) => entry.method === 'GET' && entry.path.endsWith('/clusters'),
    ).length;
    await wrapper.find('[data-testid="clusters-refresh"]').trigger('click');
    await waitForCondition(
      () =>
        getMockState().requestLog.filter(
          (entry) => entry.method === 'GET' && entry.path.endsWith('/clusters'),
        ).length > before,
    );
    const requests = getMockState().requestLog.filter(
      (entry) => entry.method === 'GET' && entry.path.endsWith('/clusters'),
    );
    const lastUrl = new URL(requests[requests.length - 1]!.url);
    expect(lastUrl.searchParams.get('project_id')).toBe(IDS.projectA);
    expect(lastUrl.searchParams.get('idc_id')).toBe(IDS.idc1);

    await wrapper.find('[data-testid="scope-select"]').setValue('1');
    await waitForCondition(() => wrapper.text().includes('cache-north'));
    const textB = wrapper.find('[data-testid="cluster-table"]').text();
    expect(textB).toContain('cache-north');
    expect(textB).not.toContain('cache-prod');
    const requestsB = getMockState().requestLog.filter(
      (entry) => entry.method === 'GET' && entry.path.endsWith('/clusters'),
    );
    const lastUrlB = new URL(requestsB[requestsB.length - 1]!.url);
    expect(lastUrlB.searchParams.get('project_id')).toBe(IDS.projectB);
    expect(lastUrlB.searchParams.get('idc_id')).toBe(IDS.idc2);
  });

  it('真实 clusters 样例按真实字段渲染集群列表', async () => {
    server.use(
      http.get(apiUrl('/clusters'), () => HttpResponse.json(clustersExample)),
    );
    const { wrapper } = await mountApp({ user: 'admin', route: '/clusters' });
    await waitForCondition(() => wrapper.find('[data-testid="cluster-table"]').exists());
    const row = wrapper.find(
      `[data-testid="cluster-row-${clustersExample.data.items[0]!.id}"]`,
    );
    expect(row.exists()).toBe(true);
    expect(row.text()).toContain('cache-a');
    expect(row.text()).toContain('Redis');
    expect(row.text()).toContain('单机');
    expect(row.text()).toContain('v1');
    expect(row.text()).toContain('1 分片 / 1 实例');
    expect(wrapper.find(`[data-testid="cluster-freshness-${clustersExample.data.items[0]!.id}"]`).text()).toContain('新鲜');
  });

  it('真实 cluster 样例展示主从分片、实例与配置差异', async () => {
    const exampleId = clusterExample.data.id;
    server.use(
      http.get(apiUrl(`/clusters/${exampleId}`), () => HttpResponse.json(clusterExample)),
    );
    const { wrapper } = await mountApp({ user: 'admin', route: `/clusters/${exampleId}` });
    await waitForCondition(() => wrapper.find('[data-testid="cluster-summary"]').exists());
    expect(wrapper.find('.page-title').text()).toContain('rep-a');
    expect(wrapper.find('[data-testid="cluster-summary"]').text()).toContain('Valkey');
    expect(wrapper.find('[data-testid="cluster-summary"]').text()).toContain('主从');
    await waitForCondition(() => wrapper.find('[data-testid="topology-shard-0"]').exists());
    expect(wrapper.find('[data-testid="topology-shard-0"]').text()).toContain('host-11');
    expect(wrapper.find('[data-testid="topology-shard-0"]').text()).toContain('host-12');
    await wrapper.find('[data-testid="tab-instances"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="instances-table"]').exists());
    expect(wrapper.find('[data-testid="instances-table"]').text()).toContain('host-11');
    expect(wrapper.find('[data-testid="instances-table"]').text()).toContain('host-12');
    await wrapper.find('[data-testid="tab-differences"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="diff-row-version"]').exists());
    expect(wrapper.find('[data-testid="diff-row-version"]').text()).toContain('8.0.1');
    expect(wrapper.find('[data-testid="diff-row-version"]').text()).toContain('8.0.0');
  });

  it('拓扑展示分片主从与代理组，窄屏切换为可读列表，节点可键盘定位', async () => {
    const media = installMatchMedia(false);
    try {
      const wide = await mountApp({ user: 'admin', route: `/clusters/${IDS.clusterA}` });
      await waitForCondition(() => wide.wrapper.find('[data-testid="topology-canvas"]').exists());
      expect(wide.wrapper.find('[data-testid="mock-only-notice"]').exists()).toBe(false);
      expect(wide.wrapper.find('[data-testid="topology-narrow-list"]').exists()).toBe(false);
      expect(wide.wrapper.findAll('[data-testid^="topology-shard-"]').length).toBe(3);
      expect(wide.wrapper.find('[data-testid="topology-proxies"]').text()).toContain('proxy-group-1');
      expect(wide.wrapper.find('[data-testid="topology-proxies"]').text()).toContain('host-online-1:8080');
      expect(wide.wrapper.find('[data-testid="topology-proxies"]').text()).toContain('已关联');
      expect(wide.wrapper.find('[data-testid="topology-shard-0"]').text()).toContain('Slot 0-5460');

      const node = wide.wrapper.find(`[data-testid="topology-node-${IDS.instAMaster}"]`);
      expect(node.element.tagName).toBe('BUTTON');
      await node.trigger('click');
      await flushAll(2);
      const nodeDetail = wide.wrapper.find('[data-testid="topology-node-detail"]');
      expect(nodeDetail.text()).toContain('host-online-1');
      expect(nodeDetail.text()).toContain(IDS.instAMaster);
      expect(nodeDetail.text()).toContain('/data/redis/6379');
      expect(nodeDetail.text()).toContain('7.2.5');
      expect(nodeDetail.text()).toContain('正常');
      wide.wrapper.unmount();

      media.set(true);
      const narrow = await mountApp({ user: 'admin', route: `/clusters/${IDS.clusterA}` });
      await waitForCondition(() => narrow.wrapper.find('[data-testid="topology-narrow-list"]').exists());
      expect(narrow.wrapper.find('[data-testid="topology-canvas"]').exists()).toBe(false);
      const listText = narrow.wrapper.find('[data-testid="topology-narrow-list"]').text();
      expect(listText).toContain('分片 1');
      expect(listText).toContain('分片 3');
      expect(listText).toContain('host-online-1:8080');
      expect(listText).toContain('proxy-group-1');
      expect(listText).toContain('host-online-2:6379');
      expect(narrow.wrapper.find('[data-testid="narrow-proxies"]').exists()).toBe(true);

      media.set(false);
      await flushAll(3);
      expect(narrow.wrapper.find('[data-testid="topology-canvas"]').exists()).toBe(true);
      expect(narrow.wrapper.find('[data-testid="topology-narrow-list"]').exists()).toBe(false);
      narrow.wrapper.unmount();
    } finally {
      media.restore();
    }
  });

  it('差异对照真实 confirmed/observed 字段并保留最近观测时间', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: `/clusters/${IDS.clusterA}` });
    await waitForCondition(() => wrapper.find('[data-testid="tab-differences"]').exists());
    await wrapper.find('[data-testid="tab-differences"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="drift-current-table"]').exists());
    const current = wrapper.find('[data-testid="drift-current-table"]');

    const matchRow = current.find('[data-testid="diff-row-data_dir"]');
    expect(matchRow.text()).toContain('/data/redis/6379');
    expect(matchRow.find('[data-testid="diff-status-data_dir"]').text()).toContain('一致');
    expect(matchRow.find('[data-testid="diff-time-data_dir"]').text()).toContain('2026-12-17 09:59:30 UTC');

    const changedRow = current.find('[data-testid="diff-row-version"]');
    expect(changedRow.text()).toContain('7.2.5');
    expect(changedRow.find('[data-testid="diff-observed-version"]').text()).toContain('7.2.4');
    expect(changedRow.find('[data-testid="diff-status-version"]').text()).toContain('有差异');
    expect(changedRow.find('[data-testid="diff-time-version"]').text()).toContain('2026-12-17 09:59:30 UTC');
    expect(wrapper.find('[data-testid="drift-archived"]').exists()).toBe(false);
  });

  it('主从角色翻转沿用实例 ID，退役记录独立展示且不与当前实例混合', async () => {
    const { wrapper } = await mountApp({
      user: 'admin',
      route: `/clusters/${IDS.clusterRoleFlip}`,
    });
    await waitForCondition(() => wrapper.find('[data-testid="tab-instances"]').exists());
    await wrapper.find('[data-testid="tab-instances"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="instances-table"]').exists());
    const instancesTable = wrapper.find('[data-testid="instances-table"]');
    expect(wrapper.find(`[data-testid="instance-row-${IDS.instFlip1}"]`).exists()).toBe(true);
    expect(wrapper.find(`[data-testid="instance-row-${IDS.instFlip2}"]`).exists()).toBe(true);
    expect(wrapper.find(`[data-testid="instance-row-${IDS.instFlip1}"]`).text()).toContain('从');
    expect(wrapper.find(`[data-testid="instance-row-${IDS.instFlip2}"]`).text()).toContain('主');
    expect(instancesTable.text()).toContain('v2');
    expect(instancesTable.text()).not.toContain(IDS.instRetired);
    expect(wrapper.find('[data-testid="retired-instance-note"]').text()).toContain('1 条已退役实例');

    await wrapper.find('[data-testid="tab-differences"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="diff-row-role"]').exists());
    const roleRow = wrapper.find('[data-testid="diff-row-role"]');
    expect(roleRow.text()).toContain('master');
    expect(roleRow.text()).toContain('replica');
    expect(roleRow.find('[data-testid="diff-status-role"]').text()).toContain('有差异');

    await wrapper.find('[data-testid="tab-retired"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="retired-table"]').exists());
    const retiredTable = wrapper.find('[data-testid="retired-table"]');
    expect(retiredTable.text()).toContain(IDS.instRetired);
    expect(retiredTable.text()).toContain('6382');
    expect(retiredTable.text()).toContain('确认替换');
    expect(wrapper.findAll('[data-testid="retired-row"]').length).toBe(1);
  });

  it('身份隔离横幅可见并禁用后续操作，对账 same_instance 恢复正常绑定', async () => {
    const { wrapper } = await mountApp({
      user: 'admin',
      route: `/clusters/${IDS.clusterConflict}`,
    });
    await waitForCondition(() => wrapper.find('[data-testid="identity-conflict-banner"]').exists());
    const banner = wrapper.find('[data-testid="identity-conflict-banner"]');
    expect(banner.text()).toContain('身份冲突');
    expect(banner.text()).toContain('禁止后续变更操作');
    expect(banner.text()).toContain('进程启动时间与节点 ID 均不匹配');
    expect(wrapper.find('[data-testid="conflict-detected-at"]').text()).toContain('2026-12-17 09:30:00 UTC');
    expect(wrapper.find('[data-testid="conflict-sources"]').text()).toContain(IDS.instIsolated);

    expect(wrapper.find('[data-testid="detach-open"]').attributes('disabled')).toBeDefined();
    expect(wrapper.find('[data-testid="detach-disabled-reason"]').text()).toContain('隔离实例');
    const proxyDetach = wrapper.find(`[data-testid="proxy-detach-${IDS.proxyGroupConflict}"]`);
    expect(proxyDetach.exists()).toBe(true);
    expect(proxyDetach.attributes('disabled')).toBeDefined();
    expect(proxyDetach.attributes('title')).toContain('隔离实例');

    await wrapper.find('[data-testid="tab-instances"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="instances-table"]').exists());
    const row = wrapper.find(`[data-testid="instance-row-${IDS.instIsolated}"]`);
    expect(row.text()).toContain('已隔离');
    expect(row.find('[data-testid="instance-process-start"]').text()).toBe('已确认：424242');
    expect(row.find('[data-testid="instance-observed-process-start"]').text()).toBe('观测：424243');
    expect(row.text()).toContain('进程启动时间与节点 ID 均不匹配');
    expect(row.text()).toContain('v3');

    await wrapper.find(`[data-testid="reconcile-open-${IDS.instIsolated}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="confirm-dialog"]').exists());
    expect(wrapper.find('[data-testid="confirm-dialog"]').text()).toContain('实例身份对账');
    await wrapper.find('[data-testid="reconcile-reason"]').setValue('核对重启证据确认同一实例');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="cluster-notice"]').exists());
    expect(wrapper.find('[data-testid="cluster-notice"]').text()).toContain('已完成同一实例身份对账');
    const reconcile = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith(`/instances/${IDS.instIsolated}/reconcile`),
    );
    expect(reconcile).toBeTruthy();
    expect(reconcile!.body).toEqual({
      decision: reconcileSameExample.data.decision,
      version: 3,
      reason: '核对重启证据确认同一实例',
    });
    expect(reconcileSameExample.data.instance_id).toBe(IDS.instIsolated);
    expect(reconcile!.headers['idempotency-key']).toBeTruthy();
    expect(reconcile!.headers['x-csrf-token']).toBe('test-csrf-token');
    await waitForCondition(() => !wrapper.find('[data-testid="identity-conflict-banner"]').exists());
    expect(wrapper.find(`[data-testid="instance-row-${IDS.instIsolated}"]`).text()).toContain('正常');
    expect(
      getMockState().requestLog.filter(
        (entry) => entry.method === 'POST' && entry.path.endsWith('/detach'),
      ).length,
    ).toBe(0);
  });

  it('对账 replacement 退役旧实例并创建新实例 ID，不继承旧授权', async () => {
    const { wrapper } = await mountApp({
      user: 'admin',
      route: `/clusters/${IDS.clusterConflict}`,
    });
    await waitForCondition(() => wrapper.find('[data-testid="tab-instances"]').exists());
    await wrapper.find('[data-testid="tab-instances"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="instances-table"]').exists());
    await wrapper.find(`[data-testid="reconcile-open-${IDS.instIsolated}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="confirm-dialog"]').exists());
    await wrapper.find('[data-testid="reconcile-decision-replacement"]').setValue();
    await wrapper.find('[data-testid="reconcile-reason"]').setValue('确认替换同端口新实例');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="cluster-notice"]').exists());
    expect(wrapper.find('[data-testid="cluster-notice"]').text()).toContain('已确认实例替换');
    expect(wrapper.find('[data-testid="cluster-notice"]').text()).toContain(
      reconcileReplacementExample.data.new_instance_id,
    );
    const reconcile = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith(`/instances/${IDS.instIsolated}/reconcile`),
    );
    expect(reconcile).toBeTruthy();
    expect(reconcile!.body).toEqual({
      decision: reconcileReplacementExample.data.decision,
      version: 3,
      reason: '确认替换同端口新实例',
    });
    expect(reconcileReplacementExample.data.instance_id).toBe(IDS.instIsolated);
    await waitForCondition(() => !wrapper.find('[data-testid="identity-conflict-banner"]').exists());
    await waitForCondition(() =>
      wrapper.find('[data-testid="instances-table"]').text().includes(
        reconcileReplacementExample.data.new_instance_id,
      ),
    );
    expect(wrapper.find('[data-testid="instances-table"]').text()).not.toContain(IDS.instIsolated);
    await wrapper.find('[data-testid="tab-retired"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="retired-table"]').exists());
    expect(wrapper.find('[data-testid="retired-table"]').text()).toContain(IDS.instIsolated);
    expect(wrapper.find('[data-testid="retired-table"]').text()).toContain('确认替换同端口新实例');
  });

  it('刷新发现代理实例隔离时关闭已打开的解绑对话框并禁止两类解绑', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: `/clusters/${IDS.clusterA}` });
    const detail = getMockState().clusters[IDS.clusterA]!;
    const group = detail.proxies[0]!;
    const proxyDetach = `[data-testid="proxy-detach-${group.id}"]`;
    await waitForCondition(() => wrapper.find(proxyDetach).exists());
    await wrapper.find(proxyDetach).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="confirm-dialog"]').exists());

    group.instances[0]!.management_state = 'isolated';
    await wrapper.find('[data-testid="cluster-refresh"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="identity-conflict-banner"]').exists());
    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="detach-open"]').attributes('disabled')).toBeDefined();
    expect(wrapper.find(proxyDetach).attributes('disabled')).toBeDefined();
    expect(getMockState().requestLog.filter((entry) => entry.method === 'POST' && entry.path.endsWith('/detach'))).toEqual([]);
  });

  it('服务端在解绑时报告隔离则刷新资产并阻止再次提交', async () => {
    const detail = getMockState().clusters[IDS.clusterA]!;
    let attempts = 0;
    server.use(http.post(apiUrl(`/clusters/${IDS.clusterA}/detach`), () => {
      attempts += 1;
      detail.instances[0]!.management_state = 'isolated';
      return HttpResponse.json({ error: { code: 'INSTANCE_ISOLATED' }, request_id: 'req-isolated-race' }, { status: 409 });
    }));
    const { wrapper } = await mountApp({ user: 'admin', route: `/clusters/${IDS.clusterA}` });
    await waitForCondition(() => wrapper.find('[data-testid="detach-open"]').exists());
    await wrapper.find('[data-testid="detach-open"]').trigger('click');
    await wrapper.find('[data-testid="detach-reason"]').setValue('核对隔离状态');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="identity-conflict-banner"]').exists());
    expect(wrapper.text()).toContain('请先完成身份对账');
    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="detach-open"]').attributes('disabled')).toBeDefined();
    expect(attempts).toBe(1);
  });

  it('登录仍有对账动作但发现开关关闭时关闭对账入口和已开的对话框', async () => {
    const { wrapper, session } = await mountApp({ user: 'admin', route: `/clusters/${IDS.clusterConflict}` });
    await waitForCondition(() => wrapper.find('[data-testid="tab-instances"]').exists());
    await wrapper.find('[data-testid="tab-instances"]').trigger('click');
    const opener = `[data-testid="reconcile-open-${IDS.instIsolated}"]`;
    await wrapper.find(opener).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="confirm-dialog"]').exists());
    const staleSubmit = wrapper.find('[data-testid="dialog-confirm"]');
    getMockState().systemStatus.features.discovery = false;
    expect(await session.refreshIdentity()).toBe(true);
    expect(session.can('instance.reconcile')).toBe(true);
    await waitForCondition(() => wrapper.text().includes('发现与复核未启用，暂不可对账'));
    await staleSubmit.trigger('click');
    expect(wrapper.find(opener).exists()).toBe(false);
    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false);
    expect(getMockState().requestLog.some((entry) => entry.method === 'POST' && entry.path.endsWith('/reconcile'))).toBe(false);
  });

  it('失联集群保留资产与来源时间，显示未知而非数据库宕机', async () => {
    const { wrapper } = await mountApp({
      user: 'admin',
      route: `/clusters/${IDS.clusterOffline}`,
    });
    await waitForCondition(() => wrapper.find('[data-testid="cluster-summary"]').exists());
    expect(wrapper.find('[data-testid="cluster-page"]').text()).toContain('cache-offline');
    expect(wrapper.find('[data-testid="cluster-freshness"]').text()).toContain('未知');
    expect(wrapper.find('[data-testid="cluster-freshness-detail"]').text()).toContain('不推断数据库状态');
    expect(wrapper.find('[data-testid="cluster-freshness-detail"]').text()).toContain('原资产保留');
    expect(wrapper.find('[data-testid="cluster-last-observed"]').text()).toContain('2026-12-16 08:00:00 UTC');
    expect(wrapper.text()).not.toContain('宕机');
    const node = wrapper.find(`[data-testid="topology-node-${IDS.instOffline1}"]`);
    expect(node.text()).toContain('未知');
    await node.trigger('click');
    await flushAll(2);
    const nodeDetail = wrapper.find('[data-testid="topology-node-detail"]');
    expect(nodeDetail.text()).toContain('未知');
    expect(nodeDetail.text()).toContain('2026-12-16 08:00:00 UTC');

    await wrapper.find('[data-testid="tab-instances"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="instances-table"]').exists());
    expect(wrapper.find(`[data-testid="instance-row-${IDS.instOffline1}"]`).text()).toContain('未知');
    expect(wrapper.find(`[data-testid="instance-row-${IDS.instOffline1}"]`).text()).toContain('2026-12-16 08:00:00 UTC');

    await wrapper.find('[data-testid="tab-differences"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="drift-current-table"]').exists());
    const missingRow = wrapper.find('[data-testid="diff-row-version"]');
    expect(missingRow.text()).toContain('7.2.5');
    expect(missingRow.find('[data-testid="diff-observed-version"]').text()).toContain('保留已确认事实');
    expect(missingRow.find('[data-testid="diff-status-version"]').text()).toContain('观测缺失');
  });
});
