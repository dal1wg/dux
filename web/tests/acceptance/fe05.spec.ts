import { describe, expect, it } from 'vitest';
import { mount } from '@vue/test-utils';
import ElementPlus from 'element-plus';
import { http, HttpResponse } from 'msw';
import App from '@/App.vue';
import candidatesExample from '@mocks/examples/candidates.json';
import discoveryAcceptedExample from '@mocks/examples/discovery-accepted.json';
import { server } from '../mocks/server';
import { apiUrl, getMockState } from '@/mocks/handlers';
import { IDS } from '@/mocks/fixtures';
import { deferred, flushAll, mountApp, prepareApp, waitForCondition } from '../utils';

describe('FE-05 批量发现', () => {
  it('终态运行先等待候选物化，后台完成后自动加载候选', async () => {
    const runId = IDS.runDiscoveryDone;
    const run = getMockState().runs[runId]!.run;
    run.discovery_finalized_at = null;
    const { wrapper } = await mountApp({ user: 'admin', route: `/discoveries/${runId}` });
    await waitForCondition(() => wrapper.find('[data-testid="discovery-finalizing"]').exists());
    expect(wrapper.find('[data-testid="discovery-run-state"]').text()).toBe('成功');
    expect(wrapper.find('[data-testid="candidates-panel"]').exists()).toBe(false);
    expect(getMockState().requestLog.some((entry) => entry.path.endsWith('/candidates'))).toBe(false);
    run.discovery_finalized_at = '2026-12-18T08:01:13Z';
    await waitForCondition(() => wrapper.find(`[data-testid="candidate-${IDS.candReplica}"]`).exists(), { timeout: 5000 });
    expect(wrapper.find('[data-testid="discovery-finalizing"]').exists()).toBe(false);
  });

  it('复核运行物化后读取对应候选详情，不按复核运行列原始候选', async () => {
    const runId = IDS.runDiscoveryDone;
    const candidate = getMockState().candidates.find((item) => item.id === IDS.candReplica)!;
    candidate.review_run_id = runId;
    candidate.run_id = IDS.runDiscoveryPartial;
    const run = getMockState().runs[runId]!.run;
    run.discovery_finalized_at = null;
    const { wrapper } = await mountApp({ user: 'admin', route: `/discoveries/${runId}?candidate_id=${candidate.id}` });
    await waitForCondition(() => wrapper.find('[data-testid="discovery-finalizing"]').exists());
    const candidateReads = () => getMockState().requestLog.filter((entry) => entry.path.includes('/candidates'));
    expect(candidateReads()).toHaveLength(0);
    run.discovery_finalized_at = '2026-12-18T08:01:13Z';
    await waitForCondition(() => wrapper.find(`[data-testid="candidate-${candidate.id}"]`).exists(), { timeout: 5000 });
    expect(candidateReads().map((entry) => entry.path)).toEqual([`/api/v1/candidates/${candidate.id}`]);
  });

  it('202 缺少 run_id 时显示错误且保留原页面，不跳到 undefined', async () => {
    server.use(http.post(apiUrl('/discoveries'), () => HttpResponse.json({ data: {}, request_id: 'req-bad-run-id' }, { status: 202 })));
    const { wrapper, router } = await mountApp({ user: 'admin', route: '/hosts' });
    const host = `[data-testid="host-select-${IDS.hostOnline}"]`;
    await waitForCondition(() => wrapper.find(host).exists());
    await wrapper.find(host).setValue(true);
    await wrapper.find('[data-testid="start-discovery-button"]').trigger('click');
    await waitForCondition(() => wrapper.text().includes('INVALID_RESPONSE'));
    expect(router.currentRoute.value.path).toBe('/hosts');
    expect(wrapper.find('[data-testid="start-panel-key"]').exists()).toBe(true);
  });
  it('StartPanel 按 discovery.submit 提交 hostIds，创建后按真实 run_id 跳转，双击只提交一次', async () => {
    let postCalls = 0;
    let postBody: unknown = null;
    let postHeaders: Record<string, string> = {};
    const gate = deferred<Response>();
    server.use(
      http.post(apiUrl('/discoveries'), async ({ request }) => {
        postCalls += 1;
        postBody = await request.clone().json();
        postHeaders = Object.fromEntries(request.headers.entries());
        return gate.promise;
      }),
    );
    const { wrapper, router } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() =>
      wrapper.find(`[data-testid="host-select-${IDS.hostOnline}"]`).exists(),
    );
    await wrapper.find(`[data-testid="host-select-${IDS.hostOnline}"]`).setValue(true);
    await flushAll(2);
    expect(wrapper.find('[data-testid="start-panel-summary"]').text()).toContain(IDS.hostOnline);

    const button = wrapper.find('[data-testid="start-discovery-button"]');
    await button.trigger('click');
    await button.trigger('click');
    await waitForCondition(() => postCalls === 1);
    await flushAll(3);
    expect(postCalls).toBe(1);
    expect(postBody).toEqual({ host_ids: [IDS.hostOnline] });
    expect(postHeaders['idempotency-key']).toBeTruthy();
    expect(postHeaders['x-csrf-token']).toBe('test-csrf-token');

    gate.resolve(HttpResponse.json(discoveryAcceptedExample, { status: 202 }));
    const runId = discoveryAcceptedExample.data.run_id;
    await waitForCondition(
      () => router.currentRoute.value.fullPath === `/discoveries/${runId}`,
    );
    expect(postCalls).toBe(1);
    await waitForCondition(() => wrapper.find('[data-testid="discovery-page"]').exists());
    await waitForCondition(() =>
      wrapper.find(`[data-testid="candidate-${IDS.candStandalone}"]`).exists(),
    );
    expect(wrapper.find('[data-testid="mock-only-notice"]').exists()).toBe(false);
    expect(postBody).toEqual({ host_ids: [IDS.hostOnline] });
    expect(postHeaders['idempotency-key']).toBeTruthy();
    expect(postHeaders['x-csrf-token']).toBe('test-csrf-token');
  });

  it('部分失败定位具体目标，真实候选按观测与冲突状态展示并仅补扫获准目标', async () => {
    let rescanBody: { host_ids?: string[] } | null = null;
    server.use(
      http.post(apiUrl('/discoveries'), async ({ request }) => {
        rescanBody = (await request.clone().json()) as { host_ids?: string[] };
        return HttpResponse.json(
          { data: { run_id: IDS.runDiscoveryDone }, request_id: 'req-rescan-9' },
          { status: 202 },
        );
      }),
    );
    const { wrapper, router } = await mountApp({
      user: 'admin',
      route: `/discoveries/${IDS.runDiscoveryPartial}`,
    });
    await waitForCondition(() => wrapper.find('[data-testid="discovery-run-state"]').exists());
    expect(wrapper.find('[data-testid="discovery-run-state"]').text()).toContain('部分失败');
    expect(wrapper.find('[data-testid="discovery-partial-banner"]').text()).toContain('部分失败');

    const failureRows: Array<[string, string]> = [
      [IDS.failConnect, '连接失败'],
      [IDS.failDisk, 'Agent 本地磁盘已满'],
      [IDS.hostCross, '写入结果未知'],
    ];
    for (const [targetId, category] of failureRows) {
      const row = wrapper.find(`[data-testid="failed-host-${targetId}"]`);
      expect(row.exists()).toBe(true);
      expect(row.text()).toContain(category);
    }
    expect(wrapper.findAll('[data-testid^="failed-host-"]').length).toBe(3);

    await wrapper.find(`[data-testid="locate-target-${IDS.failConnect}"]`).trigger('click');
    await flushAll(2);
    const focused = wrapper.find('[data-testid="focused-target"]');
    expect(focused.exists()).toBe(true);
    expect(focused.text()).toContain(IDS.failConnect);
    expect(focused.text()).toContain('连接失败');

    await waitForCondition(() => wrapper.find(`[data-testid="candidate-${IDS.candMulti}"]`).exists());
    await waitForCondition(() => wrapper.find(`[data-testid="candidate-${IDS.candIncomplete}"]`).exists());
    expect(wrapper.find('[data-testid="mock-only-notice"]').exists()).toBe(false);

    const multi = wrapper.find(`[data-testid="candidate-${IDS.candMulti}"]`);
    const multiMembers = multi.find(`[data-testid="candidate-members-${IDS.candMulti}"]`).text();
    expect(multiMembers).toContain('6379');
    expect(multiMembers).toContain('6380');
    expect(multi.find(`[data-testid="candidate-review-link-${IDS.candMulti}"]`).exists()).toBe(true);
    // Non-blocking conflicts stay visible without blocking review.
    expect(multi.find('[data-testid="conflict-SAME_HOST"]').text()).toContain('提示');
    expect(multi.find('[data-testid="conflict-PROXY_UNASSOCIATED"]').text()).toContain('提示');

    const incomplete = wrapper.find(`[data-testid="candidate-${IDS.candIncomplete}"]`);
    expect(incomplete.find(`[data-testid="candidate-review-link-${IDS.candIncomplete}"]`).exists()).toBe(false);
    const blocked = incomplete.find(`[data-testid="candidate-blocked-${IDS.candIncomplete}"]`);
    expect(blocked.exists()).toBe(true);
    expect(blocked.text()).toContain('证据');
    const incompleteMembers = incomplete.find(`[data-testid="candidate-members-${IDS.candIncomplete}"]`).text();
    expect(incompleteMembers).toContain('未观测');
    expect(incompleteMembers).toContain('不完整');
    expect(incompleteMembers).toContain('role');
    expect(incompleteMembers).toContain('replica_of');

    const missingPanel = incomplete.find('[data-testid="missing-members-panel"]');
    expect(missingPanel.exists()).toBe(true);
    expect(missingPanel.text()).toContain(IDS.hostOnlineB);
    expect(missingPanel.text()).toContain('host-missing-unauth');
    expect(
      incomplete.find(`[data-testid="missing-member-${IDS.hostOnlineB}"]`).text(),
    ).toContain('可补扫');
    expect(
      incomplete.find('[data-testid="missing-member-host-missing-unauth"]').text(),
    ).toContain('无权重扫');

    const proxiesPanel = incomplete.find(`[data-testid="candidate-proxies-${IDS.candIncomplete}"]`);
    expect(proxiesPanel.exists()).toBe(true);
    expect(proxiesPanel.text()).toContain('后端未关联');
    expect(incomplete.find('[data-testid="conflict-INCOMPLETE_EVIDENCE"]').text()).toContain('阻断');

    const bodyText = wrapper.text();
    expect(bodyText).not.toContain('SUPER_SECRET_PROCESS_ARG');
    expect(bodyText).not.toContain('--requirepass');
    expect(bodyText).not.toContain('/secret');

    await waitForCondition(() =>
      wrapper.find('[data-testid="start-panel-summary"]').text().includes(IDS.hostOnlineB),
    );
    const expectedRescan = [
      IDS.failConnect,
      IDS.failDisk,
      IDS.hostCross,
      IDS.hostOnlineB,
    ].sort();
    const startPanel = wrapper.find('[data-testid="start-panel"]');
    expect(startPanel.exists()).toBe(true);
    const summary = startPanel.find('[data-testid="start-panel-summary"]').text();
    for (const id of expectedRescan) expect(summary).toContain(id);
    expect(summary).not.toContain('host-missing-unauth');
    const unauthorizedNote = wrapper.find('[data-testid="rescan-unauthorized"]').text();
    expect(unauthorizedNote).toContain('host-missing-unauth');

    await wrapper.find('[data-testid="start-discovery-button"]').trigger('click');
    await waitForCondition(() => rescanBody !== null);
    expect(rescanBody!.host_ids).toEqual(expectedRescan);
    expect(rescanBody!.host_ids).not.toContain('host-missing-unauth');
    await waitForCondition(
      () => router.currentRoute.value.fullPath === `/discoveries/${IDS.runDiscoveryDone}`,
    );
  });

  it('真实 candidates 样例按真实字段渲染候选状态、版本与成员', async () => {
    server.use(
      http.get(apiUrl('/candidates'), () => HttpResponse.json(candidatesExample)),
    );
    const exampleCandidate = candidatesExample.data.items[0]!;
    const { wrapper } = await mountApp({
      user: 'admin',
      route: `/discoveries/${IDS.runDiscoveryDone}`,
    });
    await waitForCondition(() =>
      wrapper.find(`[data-testid="candidate-${exampleCandidate.id}"]`).exists(),
    );
    const card = wrapper.find(`[data-testid="candidate-${exampleCandidate.id}"]`);
    expect(card.text()).toContain('redis-standalone-host-a');
    expect(card.text()).toContain('版本 v2');
    expect(card.text()).toContain('已复核');
    expect(card.text()).toContain('复核通过');
    expect(card.text()).toContain('host-a');
    expect(card.text()).toContain('127.0.0.1:6379');
    expect(card.text()).toContain(exampleCandidate.snapshot_digest);
    expect(card.find(`[data-testid="candidate-review-link-${exampleCandidate.id}"]`).exists()).toBe(true);
  });

  it('只读角色依据真实动作可查看候选但不可发起发现；无 candidate.read 时不请求候选接口', async () => {
    const readonly = await mountApp({
      user: 'readonly',
      route: `/discoveries/${IDS.runDiscoveryDone}`,
    });
    await waitForCondition(() => readonly.wrapper.find('[data-testid="discovery-run-state"]').exists());
    await waitForCondition(() => readonly.wrapper.find('[data-testid="candidates-panel"]').exists());
    expect(readonly.wrapper.find(`[data-testid="candidate-${IDS.candStandalone}"]`).exists()).toBe(true);
    expect(readonly.wrapper.find('[data-testid="start-panel"]').exists()).toBe(false);
    readonly.wrapper.unmount();
    getMockState().requestLog.length = 0;

    const ctx = await prepareApp({ user: 'readonly', route: '/forbidden' });
    const index = ctx.session.actions.indexOf('candidate.read');
    if (index >= 0) ctx.session.actions.splice(index, 1);
    await ctx.router.push(`/discoveries/${IDS.runDiscoveryDone}`);
    await flushAll(6);
    await waitForCondition(() => ctx.router.currentRoute.value.name === 'discovery-detail');
    const wrapper = mount(App, {
      attachTo: document.body,
      global: {
        plugins: [ctx.pinia, ctx.router, ElementPlus],
      },
    });
    await flushAll(4);
    await waitForCondition(() => wrapper.find('[data-testid="state-forbidden"]').exists());
    expect(wrapper.find('[data-testid="state-forbidden"]').text()).toContain('无权查看候选');
    expect(wrapper.text()).not.toContain('cache-a');
    const candidateRequests = getMockState().requestLog.filter(
      (entry) => entry.path.endsWith('/candidates') && entry.method === 'GET',
    );
    expect(candidateRequests.length).toBe(0);
    wrapper.unmount();
  });
});
