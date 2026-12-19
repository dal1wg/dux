import { describe, expect, it, vi } from 'vitest';
import { nextTick } from 'vue';
import { mount } from '@vue/test-utils';
import { http, HttpResponse } from 'msw';
import ElementPlus from 'element-plus';
import App from '@/App.vue';
import { api } from '@/api';
import { request } from '@/api/client';
import type { Candidate } from '@/api/schema';
import candidateConfirmExample from '@mocks/examples/candidate-confirm.json';
import candidateRecheckExample from '@mocks/examples/candidate-recheck.json';
import candidateExample from '@mocks/examples/candidate.json';
import detachClusterExample from '@mocks/examples/detach-cluster.json';
import detachProxyGroupExample from '@mocks/examples/detach-proxy-group.json';
import errorStaleReviewExample from '@mocks/examples/error-stale-review.json';
import errorValidationFailedExample from '@mocks/examples/error-validation-failed.json';
import { server } from '../mocks/server';
import { apiUrl, getMockState } from '@/mocks/handlers';
import { CANDIDATES, IDS } from '@/mocks/fixtures';
import { envelope, flushAll, mountApp, prepareApp, waitForCondition } from '../utils';

const replica = CANDIDATES.find((candidate) => candidate.id === IDS.candReplica)!;

async function flushMicro(rounds = 20): Promise<void> {
  for (let i = 0; i < rounds; i += 1) await Promise.resolve();
  await nextTick();
}

async function waitForConditionFake(condition: () => boolean, rounds = 80): Promise<void> {
  for (let i = 0; i < rounds; i += 1) {
    if (condition()) return;
    await Promise.resolve();
    await nextTick();
  }
  throw new Error('waitForConditionFake timed out');
}

describe('FE-06 拓扑复核与确认', () => {
  it('单机需明确声明，确认请求仅含真实字段并消费 candidate-confirm 样例进入集群详情', async () => {
    let confirmBody: unknown = null;
    let confirmHeaders: Record<string, string> = {};
    server.use(
      http.post(apiUrl(`/candidates/${IDS.candStandalone}/confirm`), async ({ request }) => {
        confirmBody = await request.clone().json();
        confirmHeaders = Object.fromEntries(request.headers.entries());
        return HttpResponse.json(candidateConfirmExample, { status: 201 });
      }),
    );
    const { wrapper, router } = await mountApp({
      user: 'admin',
      route: `/candidates/${IDS.candStandalone}`,
    });
    await waitForCondition(() => wrapper.find('[data-testid="review-summary"]').exists());
    expect(wrapper.find('[data-testid="mock-only-notice"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="review-version"]').text()).toContain('v4');
    expect(wrapper.find(`[data-testid="review-member-${IDS.hostOnline}-6379"]`).exists()).toBe(true);
    expect(wrapper.find('[data-testid="review-process-start"]').text()).toContain('424242');
    expect(wrapper.find('[data-testid="review-validity"]').text()).toContain('复核有效剩余');
    expect(wrapper.find('[data-testid="review-conflict-STANDALONE_REQUIRES_DECLARATION"]').text()).toContain('提示');

    const submit = wrapper.find('[data-testid="confirm-submit"]');
    expect(submit.attributes('disabled')).toBeDefined();
    expect(wrapper.find('[data-testid="confirm-disabled-reason"]').text()).toContain('单机部署必须显式声明');
    await wrapper.find('[data-testid="standalone-declare"]').setValue(true);
    await flushAll(2);
    expect(wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeUndefined();

    await wrapper.find('[data-testid="confirm-submit"]').trigger('click');
    await waitForCondition(
      () => router.currentRoute.value.fullPath === `/clusters/${candidateConfirmExample.data.cluster_id}`,
    );
    expect(wrapper.find('[data-testid="cluster-page"]').exists()).toBe(true);
    await waitForCondition(() => wrapper.text().includes('cache-prod'));

    expect(confirmBody).toEqual({
      version: 4,
      name: 'cache-a',
      topology: 'standalone',
      expected_members: [`${IDS.hostOnline}:6379`],
    });
    expect(Object.keys(confirmBody as Record<string, unknown>).sort()).toEqual([
      'expected_members',
      'name',
      'topology',
      'version',
    ]);
    expect(confirmHeaders['idempotency-key']).toBeTruthy();
    expect(confirmHeaders['x-csrf-token']).toBe('test-csrf-token');
  });

  it('真实 candidate 样例按真实字段展示，单机声明前不可确认', async () => {
    server.use(
      http.get(apiUrl(`/candidates/${candidateExample.data.id}`), () =>
        HttpResponse.json(candidateExample),
      ),
    );
    vi.useFakeTimers();
    try {
      vi.setSystemTime(new Date('2026-12-18T08:05:00Z'));
      const { pinia, router } = await prepareApp({
        user: 'admin',
        route: `/candidates/${candidateExample.data.id}`,
      });
      const wrapper = mount(App, {
        attachTo: document.body,
        global: { plugins: [pinia, router, ElementPlus] },
      });
      await waitForConditionFake(() => wrapper.find('[data-testid="review-summary"]').exists());
      expect(wrapper.find('[data-testid="review-summary"]').text()).toContain('redis-standalone-host-a');
      expect(wrapper.find('[data-testid="review-version"]').text()).toContain('v2');
      expect(wrapper.find('[data-testid="review-validity"]').text()).toContain('复核有效剩余 02:05');
      expect(wrapper.find('[data-testid="review-members"]').text()).toContain('host-a');
      expect(wrapper.find('[data-testid="review-members"]').text()).toContain('127.0.0.1:6379');
      expect(wrapper.find('[data-testid="review-conflicts"]').text()).toContain('STANDALONE_REQUIRES_DECLARATION');
      expect(wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeDefined();
      wrapper.unmount();
    } finally {
      vi.useRealTimers();
    }
  });

  it('假时钟前移 5 分钟后旧确认被禁用', async () => {
    const { pinia, router } = await prepareApp({
      user: 'admin',
      route: `/candidates/${IDS.candReplica}`,
    });
    const candidateWithFiveMinuteExpiry: Candidate & { request_id: string } = {
      ...replica,
      expires_at: '2026-12-17T10:05:00Z',
      review_expires_at: '2026-12-17T10:05:00Z',
      reviewed_at: '2026-12-17T10:00:00Z',
      updated_at: '2026-12-17T10:00:00Z',
      request_id: 'req-cand-expire',
    };
    vi.useFakeTimers();
    try {
      vi.setSystemTime(new Date('2026-12-17T10:00:00Z'));
      const getCandidate = vi
        .spyOn(api, 'getCandidate')
        .mockResolvedValue(candidateWithFiveMinuteExpiry);
      const confirmCandidate = vi.spyOn(api, 'confirmCandidate');
      const wrapper = mount(App, {
        attachTo: document.body,
        global: { plugins: [pinia, router, ElementPlus] },
      });
      await flushMicro();
      await waitForConditionFake(() => wrapper.find('[data-testid="confirm-submit"]').exists());
      expect(wrapper.find('[data-testid="review-validity"]').text()).toContain('复核有效剩余 05:00');
      expect(wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeUndefined();

      await vi.advanceTimersByTimeAsync(5 * 60 * 1000);
      await flushMicro();
      expect(wrapper.find('[data-testid="review-validity"]').text()).toContain('复核已过期');
      expect(wrapper.find('[data-testid="expired-banner"]').exists()).toBe(true);
      expect(wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeDefined();
      expect(wrapper.find('[data-testid="confirm-disabled-reason"]').text()).toContain('已过期');

      await wrapper.find('[data-testid="confirm-submit"]').trigger('click');
      await flushMicro();
      expect(confirmCandidate).not.toHaveBeenCalled();
      wrapper.unmount();
      expect(getCandidate).toHaveBeenCalled();
      getCandidate.mockRestore();
      confirmCandidate.mockRestore();
    } finally {
      vi.useRealTimers();
    }
  });

  it('服务端返回 STALE_REVIEW 样例时禁止强制提交，重新扫提交真实 version 请求体', async () => {
    let confirmCalls = 0;
    let recheckBody: unknown = null;
    let recheckHeaders: Record<string, string> = {};
    server.use(
      http.post(apiUrl(`/candidates/${IDS.candReplica}/confirm`), async () => {
        confirmCalls += 1;
        return HttpResponse.json(errorStaleReviewExample, { status: 409 });
      }),
      http.post(apiUrl(`/candidates/${IDS.candReplica}/recheck`), async ({ request }) => {
        recheckBody = await request.clone().json();
        recheckHeaders = Object.fromEntries(request.headers.entries());
        return HttpResponse.json(candidateRecheckExample, { status: 202 });
      }),
    );
    const { wrapper, router } = await mountApp({
      user: 'admin',
      route: `/candidates/${IDS.candReplica}`,
    });
    await waitForCondition(() => wrapper.find('[data-testid="confirm-submit"]').exists());
    expect(wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeUndefined();
    await wrapper.find('[data-testid="confirm-submit"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="stale-review-banner"]').exists());
    expect(confirmCalls).toBe(1);
    expect(wrapper.find('[data-testid="review-stale-banner"]').text()).toContain('STALE_REVIEW');
    expect(wrapper.find('[data-testid="review-stale-banner"]').text()).toContain('重新扫');
    expect(wrapper.find('[data-testid="stale-review-banner"]').text()).toContain('不能强制提交');
    expect(wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeDefined();
    await wrapper.find('[data-testid="confirm-submit"]').trigger('click');
    await flushAll(3);
    expect(confirmCalls).toBe(1);

    await waitForCondition(() => wrapper.find('[data-testid="recheck-button"]').exists());
    await wrapper.find('[data-testid="recheck-button"]').trigger('click');
    await waitForCondition(
      () =>
        router.currentRoute.value.path ===
        `/discoveries/${candidateRecheckExample.data.run_id}`,
    );
    expect(router.currentRoute.value.query.candidate_id).toBe(IDS.candReplica);
    expect(recheckBody).toEqual({ version: 3 });
    expect(recheckHeaders['idempotency-key']).toBeTruthy();
    expect(recheckHeaders['x-csrf-token']).toBe('test-csrf-token');
  });

  it('服务端返回 VALIDATION_FAILED 样例时展示阻断原因并要求重新确认', async () => {
    let confirmCalls = 0;
    server.use(
      http.post(apiUrl(`/candidates/${IDS.candReplica}/confirm`), async () => {
        confirmCalls += 1;
        return HttpResponse.json(errorValidationFailedExample, { status: 409 });
      }),
    );
    const { wrapper } = await mountApp({
      user: 'admin',
      route: `/candidates/${IDS.candReplica}`,
    });
    await waitForCondition(() => wrapper.find('[data-testid="confirm-submit"]').exists());
    await wrapper.find('[data-testid="confirm-submit"]').trigger('click');
    await waitForCondition(() => {
      const el = wrapper.find('[data-testid="confirm-conflict-notice"]');
      return el.exists() && el.text().includes('VALIDATION_FAILED');
    });
    expect(wrapper.find('[data-testid="confirm-conflict-notice"]').text()).toContain(
      'candidate has blocking conflicts and cannot be confirmed',
    );
    expect(wrapper.find('[data-testid="confirm-reconfirm-box"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeDefined();
    await wrapper.find('[data-testid="confirm-submit"]').trigger('click');
    await flushAll(3);
    expect(confirmCalls).toBe(1);
  });

  it('重扫返回 409 时刷新观测，等待用户用新版本和新请求键重新提交', async () => {
    const attempts: Array<{ body: unknown; key: string | null }> = [];
    const latest = { ...replica, version: replica.version + 1 };
    let candidateReads = 0;
    server.use(
      http.get(apiUrl(`/candidates/${replica.id}`), () => {
        candidateReads += 1;
        return HttpResponse.json(envelope(candidateReads === 1 ? replica : latest));
      }),
      http.post(apiUrl(`/candidates/${replica.id}/recheck`), async ({ request }) => {
        attempts.push({ body: await request.json(), key: request.headers.get('idempotency-key') });
        return attempts.length === 1
          ? HttpResponse.json({ error: { code: 'REVIEW_PENDING' }, request_id: 'req-recheck-409' }, { status: 409 })
          : HttpResponse.json(candidateRecheckExample, { status: 202 });
      }),
    );
    const { wrapper, router } = await mountApp({ user: 'admin', route: `/candidates/${replica.id}` });
    await waitForCondition(() => wrapper.find('[data-testid="review-version"]').exists());
    await wrapper.find('[data-testid="recheck-button"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="review-version"]').text().includes(`v${latest.version}`));
    expect(wrapper.find('[data-testid="recheck-conflict"]').exists()).toBe(true);
    expect(attempts).toHaveLength(1);
    await wrapper.find('[data-testid="recheck-button"]').trigger('click');
    await waitForCondition(() => router.currentRoute.value.path === `/discoveries/${candidateRecheckExample.data.run_id}`);
    expect(router.currentRoute.value.query.candidate_id).toBe(replica.id);
    expect(attempts.map((attempt) => attempt.body)).toEqual([{ version: replica.version }, { version: latest.version }]);
    expect(attempts.every((attempt) => Boolean(attempt.key))).toBe(true);
    expect(attempts[0]?.key).not.toBe(attempts[1]?.key);
  });

  it('重扫缺少版本或幂等键不会创建运行，旧版本返回 STALE_VERSION', async () => {
    await prepareApp({ user: 'admin', route: `/candidates/${replica.id}` });
    const path = `/candidates/${replica.id}/recheck`;
    await expect(request({ path, body: {}, idempotencyKey: 'missing-version' }))
      .rejects.toMatchObject({ status: 422, code: 'INVALID_ARGUMENT' });
    await expect(request({ path, body: { version: replica.version } })).rejects.toMatchObject({ status: 422 });
    await expect(api.recheckCandidate(replica.id, { version: replica.version - 1 }, { idempotencyKey: 'stale-version' }))
      .rejects.toMatchObject({ status: 409, code: 'STALE_VERSION' });
    expect(getMockState().recheckCounter).toBe(0);
  });

  it('Slot 缺口阻断确认，代理不明仅提示且不阻断后端确认', async () => {
    const gapCtx = await mountApp({ user: 'admin', route: `/candidates/${IDS.candSlotGap}` });
    await waitForCondition(() =>
      gapCtx.wrapper.find('[data-testid="review-conflict-SLOT_GAP"]').exists(),
    );
    expect(gapCtx.wrapper.find('[data-testid="review-conflict-SLOT_GAP"]').text()).toContain('阻断');
    expect(gapCtx.wrapper.find('[data-testid="review-blockers"]').text()).toContain('SLOT_GAP');
    expect(gapCtx.wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeDefined();
    expect(gapCtx.wrapper.find('[data-testid="confirm-disabled-reason"]').text()).toContain('SLOT_GAP');
    expect(gapCtx.wrapper.find('[data-testid="proxy-warning-panel"]').text()).toContain('不阻塞');
    expect(gapCtx.wrapper.find('[data-testid="recheck-button"]').exists()).toBe(true);
    gapCtx.wrapper.unmount();

    const proxyCtx = await mountApp({ user: 'admin', route: `/candidates/${IDS.candProxyUnknown}` });
    await waitForCondition(() =>
      proxyCtx.wrapper.find('[data-testid="proxy-warning-panel"]').exists(),
    );
    expect(proxyCtx.wrapper.find('[data-testid="proxy-warning-panel"]').text()).toContain('不阻塞');
    expect(proxyCtx.wrapper.find('[data-testid="review-conflict-PROXY_UNASSOCIATED"]').text()).toContain('提示');
    expect(proxyCtx.wrapper.find('[data-testid="review-blockers"]').exists()).toBe(false);
    expect(proxyCtx.wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeUndefined();
    await proxyCtx.wrapper.find('[data-testid="confirm-submit"]').trigger('click');
    await waitForCondition(() =>
      proxyCtx.router.currentRoute.value.fullPath.startsWith('/clusters/'),
    );
    const post = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith(`/candidates/${IDS.candProxyUnknown}/confirm`),
    );
    expect(post).toBeTruthy();
    const body = post!.body as Record<string, unknown>;
    expect(body).toEqual({
      version: 2,
      name: 'session-cluster',
      topology: 'cluster',
      expected_members: [
        `${IDS.hostOnline}:6379`,
        `${IDS.hostOnlineB}:6379`,
        `${IDS.hostOffline}:6379`,
      ],
    });
    expect('standalone_declared' in body).toBe(false);
    expect(Object.keys(body).sort()).toEqual([
      'expected_members',
      'name',
      'topology',
      'version',
    ]);
    expect(post!.headers['idempotency-key']).toBeTruthy();
    expect(post!.headers['x-csrf-token']).toBe('test-csrf-token');
    await waitForCondition(() => proxyCtx.wrapper.find('[data-testid="cluster-summary"]').exists());
    expect(proxyCtx.wrapper.text()).toContain('session-cluster');
    expect(proxyCtx.wrapper.findAll('[data-testid^="topology-shard-"]').length).toBe(3);
    proxyCtx.wrapper.unmount();
  });

  it('解除平台关联对话框明确不会停机，默认聚焦取消，请求体仅含 reason', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: `/clusters/${IDS.clusterA}` });
    await waitForCondition(() => wrapper.find('[data-testid="cluster-summary"]').exists());
    await wrapper.find('[data-testid="detach-open"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="confirm-dialog"]').exists());
    await flushAll(2);
    const description = wrapper.find('[data-testid="dialog-description"]').text();
    expect(description).toContain('不会停止实例');
    expect(description).toContain('不会删除文件或历史');
    expect(description).toContain('不会向被管实例发送任何变更指令');
    expect(wrapper.find('[data-testid="dialog-hint"]').text()).toContain('不会停机');
    expect(document.activeElement).toBe(wrapper.find('[data-testid="dialog-cancel"]').element);

    await wrapper.find('[data-testid="dialog-cancel"]').trigger('click');
    await flushAll(2);
    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false);
    expect(
      getMockState().requestLog.filter((entry) => entry.path.includes('/detach')).length,
    ).toBe(0);

    await wrapper.find('[data-testid="detach-open"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="detach-reason"]').exists());
    await wrapper.find('[data-testid="detach-reason"]').setValue('归属调整，需要重新确认绑定');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="cluster-notice"]').exists());
    expect(wrapper.find('[data-testid="cluster-notice"]').text()).toContain('未发送停止指令');
    const detach = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith(`/clusters/${IDS.clusterA}/detach`),
    );
    expect(detach).toBeTruthy();
    expect(detach!.body).toEqual({ reason: '归属调整，需要重新确认绑定' });
    expect(Object.keys(detach!.body as Record<string, unknown>)).toEqual(['reason']);
    expect(detach!.headers['idempotency-key']).toBeTruthy();
    expect(detach!.headers['x-csrf-token']).toBe('test-csrf-token');
    const postPaths = getMockState().requestLog
      .filter((entry) => entry.method === 'POST' && !entry.path.endsWith('/sessions'))
      .map((entry) => entry.path);
    expect(postPaths.length).toBeGreaterThan(0);
    expect(postPaths.every((path) => path.endsWith('/detach'))).toBe(true);
    await waitForCondition(() =>
      wrapper.find('[data-testid="detach-open"]').attributes('disabled') !== undefined,
    );
    await waitForCondition(() =>
      wrapper.find('[data-testid="cluster-status"]').text().includes('已解除平台关联'),
    );
    expect(wrapper.find('[data-testid="detach-disabled-reason"]').text()).toContain('已解除平台关联');
    expect(detachClusterExample.data).toEqual({ cluster_id: IDS.clusterA, detached: true });
    expect(getMockState().clusters[IDS.clusterA]!.status).toBe('detached');
  });

  it('代理组可独立解除绑定，调用 proxy-groups 路径且不停止后端实例', async () => {
    const groupId = '43000000-0000-4000-8000-000000000001';
    const { wrapper } = await mountApp({ user: 'admin', route: `/clusters/${IDS.clusterA}` });
    await waitForCondition(() => wrapper.find(`[data-testid="topology-proxy-${groupId}"]`).exists());
    await wrapper.find(`[data-testid="proxy-detach-${groupId}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="confirm-dialog"]').exists());
    expect(wrapper.find('[data-testid="confirm-dialog"]').text()).toContain('解除代理关联');
    expect(wrapper.find('[data-testid="dialog-description"]').text()).toContain('仅解除该代理组与集群的绑定');
    expect(wrapper.find('[data-testid="dialog-description"]').text()).toContain('不会停止代理或后端实例');
    await wrapper.find('[data-testid="detach-reason"]').setValue('代理归属调整');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="cluster-notice"]').exists());
    expect(wrapper.find('[data-testid="cluster-notice"]').text()).toContain('已解除代理组平台关联');
    const detach = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith(`/proxy-groups/${groupId}/detach`),
    );
    expect(detach).toBeTruthy();
    expect(detach!.body).toEqual({ reason: '代理归属调整' });
    expect(detach!.headers['idempotency-key']).toBeTruthy();
    expect(detach!.headers['x-csrf-token']).toBe('test-csrf-token');
    expect(
      getMockState().requestLog.filter(
        (entry) => entry.method === 'POST' && entry.path.endsWith(`/clusters/${IDS.clusterA}/detach`),
      ).length,
    ).toBe(0);
    await waitForCondition(() =>
      wrapper.find(`[data-testid="topology-proxy-${groupId}"]`).text().includes('已解除关联'),
    );
    expect(wrapper.find(`[data-testid="proxy-detach-${groupId}"]`).exists()).toBe(false);
    expect(detachProxyGroupExample.data).toEqual({ proxy_group_id: groupId, detached: true });
    expect(
      getMockState().clusters[IDS.clusterA]!.proxies.find((group) => group.id === groupId)!.status,
    ).toBe('detached');
  });
});
