import { describe, expect, it, vi } from 'vitest';
import { effectScope, nextTick, ref } from 'vue';
import { mount } from '@vue/test-utils';
import { http, HttpResponse } from 'msw';
import { ApiError, problemInfo } from '@/api/client';
import { api } from '@/api';
import type { RunDetail } from '@/api/schema';
import { server } from '../mocks/server';
import { apiUrl } from '@/mocks/handlers';
import { IDS, RUNS, resultPayload } from '@/mocks/fixtures';
import runExample from '@mocks/examples/run.json';
import { errorCopy, stateCopy } from '@/shared/errors';
import { useSubmit, type SubmitController } from '@/shared/useSubmit';
import { DISCOVERY_FINALIZATION_WAIT_MS, useRun, runBackoffMs, isTerminalRunState } from '@/features/runs/useRun';
import StateBlock from '@/shared/StateBlock.vue';
import { flushAll, mountApp, waitForCondition } from '../utils';

async function flushMicro(rounds = 12): Promise<void> {
  for (let i = 0; i < rounds; i += 1) await Promise.resolve();
  await nextTick();
}

function withRequestId(detail: RunDetail, requestId: string): RunDetail & { request_id: string } {
  return { ...detail, request_id: requestId };
}

describe('FE-04 运行详情与提交保护', () => {
  it('候选生成有轮询上限，手动重试可以恢复', async () => {
    const pending = structuredClone(RUNS[IDS.runDiscoveryDone]!);
    pending.run.discovery_finalized_at = null;
    const getter = vi.spyOn(api, 'getRun').mockImplementation(async () => ({ ...pending, request_id: 'req-finalization' }));
    vi.useFakeTimers();
    const effect = effectScope();
    try {
      const runner = effect.run(() => useRun(ref(IDS.runDiscoveryDone), { waitForDiscoveryFinalization: true }))!;
      await flushMicro();
      await vi.advanceTimersByTimeAsync(DISCOVERY_FINALIZATION_WAIT_MS + 10_000);
      expect(runner.error.value?.code).toBe('DISCOVERY_FINALIZATION_TIMEOUT');
      const beforeRetry = getter.mock.calls.length;
      await vi.advanceTimersByTimeAsync(20_000);
      expect(getter).toHaveBeenCalledTimes(beforeRetry);
      pending.run.discovery_finalized_at = '2026-12-18T08:01:13Z';
      await runner.refresh();
      expect(runner.error.value).toBeNull();
      expect(runner.run.value?.run.discovery_finalized_at).toBeTruthy();
    } finally {
      effect.stop();
      vi.useRealTimers();
    }
  });

  it('切换范围立刻清除上个运行快照并拒绝旧请求回填', async () => {
    const run = RUNS[IDS.runDiscoveryDone]!;
    let resolveOld!: (value: RunDetail & { request_id: string }) => void;
    const getter = vi.spyOn(api, 'getRun')
      .mockResolvedValueOnce(withRequestId(run, 'req-old-visible'))
      .mockImplementationOnce(() => new Promise((resolve) => { resolveOld = resolve; }))
      .mockRejectedValueOnce(new ApiError({ status: 404, code: 'NOT_FOUND', message: 'not found' }));
    const epoch = ref(0);
    const effect = effectScope();
    try {
      const runner = effect.run(() => useRun(ref(run.run.id), { scope: epoch }))!;
      await flushMicro();
      expect(runner.run.value?.request_id).toBe('req-old-visible');
      const oldFetch = runner.refresh();
      epoch.value += 1;
      expect(runner.run.value).toBeNull();
      await flushMicro();
      expect(runner.error.value?.status).toBe(404);
      resolveOld(withRequestId(run, 'req-old-late'));
      await oldFetch;
      expect(runner.run.value).toBeNull();
      expect(getter).toHaveBeenCalledTimes(3);
    } finally {
      effect.stop();
    }
  });
  it('双击同一意图只执行一次并使用同一个幂等键', async () => {
    const keys: string[] = [];
    let resolveFirst!: (value: { run_id: string; request_id: string }) => void;
    const firstPromise = new Promise<{ run_id: string; request_id: string }>((resolve) => {
      resolveFirst = resolve;
    });
    let call = 0;
    const execute = vi.fn((_intent: { host_ids: string[] }, ctx: { idempotencyKey: string; signal: AbortSignal }) => {
      keys.push(ctx.idempotencyKey);
      call += 1;
      if (call === 1) return firstPromise;
      return Promise.resolve({ run_id: 'run-replay', request_id: 'req-replay' });
    });
    const scope = effectScope();
    let ctrl!: SubmitController<{ run_id: string; request_id: string }>;
    scope.run(() => {
      ctrl = useSubmit({
        intent: () => ({ host_ids: ['h1'] }),
        execute,
      });
    });

    const p1 = ctrl.submit();
    const p2 = ctrl.submit();
    expect(execute).toHaveBeenCalledTimes(1);
    expect(ctrl.submitting).toBe(true);
    resolveFirst({ run_id: 'run-1', request_id: 'req-1' });
    await Promise.all([p1, p2]);
    expect(ctrl.status).toBe('succeeded');
    expect(ctrl.result?.run_id).toBe('run-1');
    expect(ctrl.requestId).toBe('req-1');
    expect(keys.length).toBe(1);
    const firstKey = keys[0]!;

    await ctrl.submit();
    expect(execute).toHaveBeenCalledTimes(2);
    expect(keys[1]).toBe(firstKey);
    scope.stop();
  });

  it('客户端超时保留原键与引用，重试复用原键；修改参数产生新键', async () => {
    vi.useFakeTimers();
    try {
      const intent = ref({ host_ids: ['h1'] });
      const keys: string[] = [];
      let calls = 0;
      const execute = vi.fn(
        (_intent: { host_ids: string[] }, ctx: { idempotencyKey: string; signal: AbortSignal }) => {
          keys.push(ctx.idempotencyKey);
          calls += 1;
          if (calls === 1) {
            return new Promise<{ run_id: string; request_id: string }>((_resolve, reject) => {
              ctx.signal.addEventListener('abort', () =>
                reject(new ApiError({ status: 0, code: 'CANCELED', message: '请求已取消' })),
              );
            });
          }
          return Promise.resolve({ run_id: `run-${calls}`, request_id: `req-${calls}` });
        },
      );
      const scope = effectScope();
      let ctrl!: SubmitController<{ run_id: string; request_id: string }>;
      scope.run(() => {
        ctrl = useSubmit({
          intent: () => intent.value,
          execute,
          timeoutMs: 1000,
        });
      });

      const pending = ctrl.submit();
      await flushMicro();
      expect(ctrl.idempotencyKey).toBeTruthy();
      const key1 = ctrl.idempotencyKey;
      await vi.advanceTimersByTimeAsync(1000);
      await pending;
      await flushMicro();
      expect(ctrl.status).toBe('timeout');
      expect(ctrl.resultUnknown).toBe(true);
      expect(ctrl.errorKind).toBe('timeout');
      expect(ctrl.errorMessage).toContain('结果未知');
      expect(ctrl.errorMessage).toContain('原请求键');
      expect(ctrl.idempotencyKey).toBe(key1);

      await ctrl.retry();
      expect(execute).toHaveBeenCalledTimes(2);
      expect(keys[1]).toBe(key1);
      expect(ctrl.status).toBe('succeeded');

      intent.value = { host_ids: ['h2'] };
      await nextTick();
      expect(ctrl.status).toBe('idle');
      await ctrl.submit();
      expect(execute).toHaveBeenCalledTimes(3);
      expect(keys[2]).not.toBe(key1);
      expect(ctrl.status).toBe('succeeded');
      scope.stop();
    } finally {
      vi.useRealTimers();
    }
  });

  it('409 重新加载最新差异并要求重新确认，确认后使用新键', async () => {
    const events: string[] = [];
    const keys: string[] = [];
    let calls = 0;
    const execute = vi.fn(
      (_intent: Record<string, unknown>, ctx: { idempotencyKey: string; signal: AbortSignal }) => {
        keys.push(ctx.idempotencyKey);
        calls += 1;
        if (calls === 1) {
          return Promise.reject(
            new ApiError({
              status: 409,
              code: 'VERSION_CONFLICT',
              message: '版本已变化',
              requestId: 'req-409',
              fields: { auth_version: '需重新确认' },
            }),
          );
        }
        return Promise.resolve({ cluster_id: 'cluster-new', request_id: 'req-ok' });
      },
    );
    const onConflict = vi.fn(async () => {
      events.push('reload-latest-diff');
    });
    const scope = effectScope();
    let ctrl!: SubmitController<{ cluster_id: string; request_id: string }>;
    scope.run(() => {
      ctrl = useSubmit({
        intent: () => ({ version: 4, name: 'cache-a' }),
        execute,
        onConflict,
      });
    });

    await ctrl.submit();
    expect(ctrl.status).toBe('conflict');
    expect(ctrl.requiresReconfirm).toBe(true);
    expect(onConflict).toHaveBeenCalledTimes(1);
    expect(events).toEqual(['reload-latest-diff']);
    expect(ctrl.error?.requestId).toBe('req-409');
    expect(ctrl.error?.fields.auth_version).toBe('需重新确认');

    await ctrl.submit();
    await ctrl.retry();
    expect(execute).toHaveBeenCalledTimes(1);

    ctrl.reconfirm();
    expect(ctrl.requiresReconfirm).toBe(false);
    await ctrl.submit();
    expect(execute).toHaveBeenCalledTimes(2);
    expect(keys[1]).not.toBe(keys[0]);
    expect(ctrl.status).toBe('succeeded');
    scope.stop();
  });

  it('401 失效不自动回放提交；needs_review 不允许再次提交', async () => {
    const execute401 = vi.fn(() =>
      Promise.reject(
        new ApiError({ status: 401, code: 'UNAUTHORIZED', message: '会话失效', requestId: 'req-401' }),
      ),
    );
    const scope = effectScope();
    let ctrl!: SubmitController<Record<string, unknown>>;
    scope.run(() => {
      ctrl = useSubmit({
        intent: () => ({ action: 'submit' }),
        execute: execute401,
      } as never);
    });
    await ctrl.submit();
    expect(execute401).toHaveBeenCalledTimes(1);
    expect(ctrl.status).toBe('failed');
    expect(ctrl.errorKind).toBe('unauthorized');
    expect(ctrl.errorMessage).toBe('会话已失效，请重新登录');
    await new Promise((resolve) => setTimeout(resolve, 30));
    expect(execute401).toHaveBeenCalledTimes(1);
    scope.stop();

    const executeNeedsReview = vi.fn(() =>
      Promise.resolve({ state: 'needs_review', request_id: 'req-nr' }),
    );
    const scope2 = effectScope();
    let ctrl2!: SubmitController<{ state: string; request_id: string }>;
    scope2.run(() => {
      ctrl2 = useSubmit({
        intent: () => ({ action: 'write' }),
        execute: executeNeedsReview,
        needsReview: (result) => result.state === 'needs_review',
      });
    });
    await ctrl2.submit();
    expect(ctrl2.status).toBe('needs_review');
    expect(ctrl2.resultUnknown).toBe(true);
    await ctrl2.submit();
    await ctrl2.retry();
    expect(executeNeedsReview).toHaveBeenCalledTimes(1);
    scope2.stop();
  });

  it('错误、空数据、无权限、未启用与部分失败文案独立，复制问题信息仅含请求编号与错误码', async () => {
    const forbidden = new ApiError({ status: 403, code: 'FORBIDDEN', message: 'secret detail' });
    const unavailable = new ApiError({ status: 503, code: 'DATABASE_UNAVAILABLE', message: 'db down' });
    const validation = new ApiError({ status: 422, code: 'VALIDATION_ERROR', message: 'bad input' });
    const network = new ApiError({ status: 0, code: 'NETWORK_ERROR', message: 'socket closed' });
    const timeout = new ApiError({ status: 0, code: 'CLIENT_TIMEOUT', message: 'timeout' });
    const copies = [forbidden, unavailable, validation, network, timeout].map(errorCopy);
    expect(new Set(copies).size).toBe(5);
    expect(copies[0]).toContain('无权');
    expect(copies[1]).toContain('依赖服务暂不可用');
    const states = ['empty', 'forbidden', 'disabled', 'partial', 'unknown'].map(
      (kind) => stateCopy(kind as 'empty').title,
    );
    expect(new Set(states).size).toBe(5);
    expect(errorCopy(null)).toContain('未预期');

    const info = problemInfo(
      new ApiError({
        status: 422,
        code: 'BAD_FIELD',
        message: 'password=topsecret',
        requestId: 'req-9',
        fields: { name: 'password=topsecret' },
      }),
    );
    expect(info.text).toBe('请求编号：req-9\n错误码：BAD_FIELD');
    expect(info.text).not.toContain('topsecret');

    const writeText = vi.fn().mockResolvedValue(undefined);
    Object.defineProperty(navigator, 'clipboard', {
      configurable: true,
      value: { writeText },
    });
    const wrapper = mount(StateBlock, {
      props: {
        kind: 'error',
        error: new ApiError({
          status: 422,
          code: 'BAD_FIELD',
          message: 'password=topsecret',
          requestId: 'req-9',
        }),
      },
    });
    await wrapper.find('[data-testid="copy-problem"]').trigger('click');
    await nextTick();
    expect(writeText).toHaveBeenCalledTimes(1);
    expect(writeText.mock.calls[0]![0]).toBe('请求编号：req-9\n错误码：BAD_FIELD');
    expect(writeText.mock.calls[0]![0]).not.toContain('topsecret');
    expect(wrapper.text()).toContain('加载失败');
  });

  it('useRun 基于 RunDetail.run.state 前台 2 秒轮询、终态停止并计算退避上限', async () => {
    vi.useFakeTimers();
    try {
      const base = RUNS[IDS.runDiscoveryDone]!;
      const runningDetail = withRequestId(
        { ...base, run: { ...base.run, state: 'running' } },
        'req-run-1',
      );
      const doneDetail = withRequestId(
        { ...base, run: { ...base.run, state: 'needs_review' } },
        'req-run-2',
      );
      const getRun = vi
        .spyOn(api, 'getRun')
        .mockResolvedValueOnce(runningDetail)
        .mockResolvedValueOnce(doneDetail);
      const runId = ref('run-1');
      const controller = useRun(runId);
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(1);
      expect(controller.run.value?.run.state).toBe('running');

      await vi.advanceTimersByTimeAsync(1999);
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(1);
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(2);
      expect(controller.run.value?.run.state).toBe('needs_review');

      await vi.advanceTimersByTimeAsync(60000);
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(2);
      controller.dispose();
      getRun.mockRestore();
      expect(runBackoffMs(1)).toBe(2000);
      expect(runBackoffMs(5)).toBe(30000);
      expect(runBackoffMs(50)).toBe(30000);
      expect(isTerminalRunState('partial')).toBe(true);
      expect(isTerminalRunState('failed')).toBe(true);
      expect(isTerminalRunState('canceled')).toBe(true);
      expect(isTerminalRunState('succeeded')).toBe(true);
      expect(isTerminalRunState('paused')).toBe(false);
      expect(isTerminalRunState('queued')).toBe(false);
    } finally {
      vi.useRealTimers();
    }
  });

  it('useRun 连续失败指数退避至 30 秒', async () => {
    vi.useFakeTimers();
    try {
      const getRun = vi
        .spyOn(api, 'getRun')
        .mockRejectedValue(
          new ApiError({ status: 503, code: 'DATABASE_UNAVAILABLE', message: '暂不可用', retryable: true }),
        );
      const runId = ref('run-fail');
      const controller = useRun(runId);
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(1);

      let expectedCalls = 1;
      const delays = [2000, 4000, 8000, 16000, 30000, 30000];
      for (const delay of delays) {
        await vi.advanceTimersByTimeAsync(delay - 1);
        await flushMicro();
        expect(getRun).toHaveBeenCalledTimes(expectedCalls);
        await vi.advanceTimersByTimeAsync(1);
        await flushMicro();
        expectedCalls += 1;
        expect(getRun).toHaveBeenCalledTimes(expectedCalls);
      }
      expect(controller.consecutiveFailures.value).toBe(delays.length + 1);
      expect(controller.error.value?.code).toBe('DATABASE_UNAVAILABLE');
      controller.dispose();
      getRun.mockRestore();
    } finally {
      vi.useRealTimers();
    }
  });

  it('useRun 进入后台暂停，重新可见立即刷新', async () => {
    vi.useFakeTimers();
    try {
      let hidden = false;
      Object.defineProperty(document, 'visibilityState', {
        configurable: true,
        get: () => (hidden ? 'hidden' : 'visible'),
      });
      Object.defineProperty(document, 'hidden', {
        configurable: true,
        get: () => hidden,
      });
      const base = RUNS[IDS.runDiscoveryDone]!;
      const runningDetail = withRequestId(
        { ...base, run: { ...base.run, state: 'running' } },
        'req-vis',
      );
      const getRun = vi.spyOn(api, 'getRun').mockResolvedValue(runningDetail);
      const runId = ref('run-vis');
      const controller = useRun(runId);
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(1);

      hidden = true;
      document.dispatchEvent(new Event('visibilitychange'));
      await flushMicro();
      await vi.advanceTimersByTimeAsync(15000);
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(1);

      hidden = false;
      document.dispatchEvent(new Event('visibilitychange'));
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(2);

      await vi.advanceTimersByTimeAsync(2000);
      await flushMicro();
      expect(getRun).toHaveBeenCalledTimes(3);
      controller.dispose();
      getRun.mockRestore();
    } finally {
      Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' });
      Object.defineProperty(document, 'hidden', { configurable: true, value: false });
      vi.useRealTimers();
    }
  });

  it('真实 run 样例：partial 展示 summary、逐目标结果、错误码与受限结果内容', async () => {
    server.use(http.get(apiUrl('/runs/:id'), () => HttpResponse.json(runExample)));
    const runId = runExample.data.run.id;
    const { wrapper } = await mountApp({ user: 'admin', route: `/runs/${runId}` });
    await waitForCondition(() => wrapper.find('[data-testid="run-results"]').exists());
    expect(wrapper.find('[data-testid="run-state"]').text()).toBe('部分失败');
    expect(wrapper.find('[data-testid="run-partial-banner"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="run-template"]').text()).toContain(runExample.data.run.template_id);
    expect(wrapper.find('[data-testid="run-deadline-at"]').text()).toBe('—');
    expect(wrapper.find('[data-testid="run-request-id"]').text()).toBe('req-run-01');
    expect(wrapper.find('[data-testid="summary-total"]').text()).toBe('2');
    expect(wrapper.find('[data-testid="summary-pending"]').text()).toBe('0');
    expect(wrapper.find('[data-testid="summary-succeeded"]').text()).toBe('1');
    expect(wrapper.find('[data-testid="summary-failed"]').text()).toBe('1');
    expect(wrapper.find('[data-testid="summary-unknown"]').text()).toBe('0');
    const okTarget = wrapper.find(
      '[data-testid="target-result-10000000-0000-4000-8000-000000000002"]',
    );
    expect(okTarget.find('[data-testid="target-state-10000000-0000-4000-8000-000000000002"]').text()).toBe('成功');
    expect(okTarget.find('[data-testid="target-result-json"]').text()).toContain('127.0.0.1:6379');
    expect(okTarget.text()).toContain('5c9c7f0e1b5f2a4a');
    const failedTarget = wrapper.find(
      '[data-testid="target-result-10000000-0000-4000-8000-000000000003"]',
    );
    expect(failedTarget.text()).toContain('Agent 本地磁盘已满');
    expect(failedTarget.text()).toContain('DISK_FULL');
    expect(failedTarget.find('[data-testid="target-state-10000000-0000-4000-8000-000000000003"]').text()).toBe('失败');
  });

  it('运行截止时间显示为 UTC，存在截止时间时仍以服务端运行状态为准', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: `/runs/${IDS.runRealExample}` });
    await waitForCondition(() => wrapper.find('[data-testid="run-state"]').exists());
    expect(wrapper.find('[data-testid="run-deadline-at"]').text()).toBe('2026-12-18 08:06:00 UTC');
    expect(wrapper.find('[data-testid="run-state"]').text()).toBe('部分失败');
  });

  it('运行页展示逐步逐机结果与证据；needs_review 不出现普通重试按钮', async () => {
    const detailsCtx = await mountApp({ user: 'admin', route: `/runs/${IDS.runDiscoveryDone}` });
    await waitForCondition(() => detailsCtx.wrapper.find('[data-testid="run-results"]').exists());
    const text = detailsCtx.wrapper.text();
    expect(detailsCtx.wrapper.find('[data-testid="run-state"]').text()).toBe('成功');
    expect(text).toContain('只读发现');
    expect(text).toContain(IDS.hostOnline);
    expect(text).toContain(IDS.hostOnlineB);
    expect(text).toContain('10.0.0.11:6379');
    expect(detailsCtx.wrapper.find('[data-testid="target-results-table"]').exists()).toBe(true);
    expect(detailsCtx.wrapper.find('[data-testid="run-summary-counts"]').text()).toContain('共 2');
    detailsCtx.wrapper.unmount();

    const reviewCtx = await mountApp({ user: 'admin', route: `/runs/${IDS.runDiscoveryReview}` });
    await waitForCondition(() => reviewCtx.wrapper.find('[data-testid="needs-review-banner"]').exists());
    const reviewText = reviewCtx.wrapper.find('[data-testid="needs-review-banner"]').text();
    expect(reviewText).toContain('现场核验');
    expect(reviewText).toContain('不会自动重放');
    expect(reviewCtx.wrapper.find('[data-testid="run-state"]').text()).toContain('结果未知');
    expect(
      reviewCtx.wrapper.find(`[data-testid="target-result-${IDS.unknownTarget}"]`).text(),
    ).toContain('写入结果未知');
    const retryButtons = reviewCtx.wrapper
      .findAll('button')
      .filter((button) => button.text().includes('重试') || (button.attributes('data-testid') ?? '').includes('retry'));
    expect(retryButtons.length).toBe(0);
    expect(reviewCtx.wrapper.find('[data-testid="run-retry"]').exists()).toBe(false);
    reviewCtx.wrapper.unmount();

    const partialCtx = await mountApp({ user: 'admin', route: `/runs/${IDS.runDiscoveryPartial}` });
    await waitForCondition(() => partialCtx.wrapper.find('[data-testid="run-partial-banner"]').exists());
    const partialText = partialCtx.wrapper.find('[data-testid="run-partial-banner"]').text();
    expect(partialText).toContain('部分失败');
    expect(partialCtx.wrapper.text()).toContain('连接失败');
    expect(partialCtx.wrapper.text()).toContain('Agent 本地磁盘已满');
    expect(partialCtx.wrapper.text()).toContain('写入结果未知');
    expect(partialCtx.wrapper.find(`[data-testid="target-result-${IDS.failConnect}"]`).text()).toContain('连接失败');
    expect(partialCtx.wrapper.find(`[data-testid="target-result-${IDS.failDisk}"]`).text()).toContain('DISK_FULL');
    expect(partialCtx.wrapper.find('[data-testid="summary-unknown"]').text()).toBe('1');
    partialCtx.wrapper.unmount();
  });

  it('受限结果内容展示前移除敏感字段', async () => {
    const detail: RunDetail = JSON.parse(JSON.stringify(RUNS[IDS.runDiscoveryDone])) as RunDetail;
    detail.target_results[0]!.result = resultPayload({
      observations: [{ endpoint: '10.0.0.11:6379' }],
      process_args: '--requirepass SUPER_SECRET_ARG',
      password: 'topsecret-password',
      nested: { access_token: 'tok-123', safe: 'visible-value' },
    });
    server.use(
      http.get(apiUrl('/runs/:id'), () =>
        HttpResponse.json({ data: detail, request_id: 'req-redact' }),
      ),
    );
    const { wrapper } = await mountApp({ user: 'admin', route: `/runs/${detail.run.id}` });
    await waitForCondition(() => wrapper.find('[data-testid="target-result-json"]').exists());
    const json = wrapper.find('[data-testid="target-result-json"]').text();
    expect(json).toContain('10.0.0.11:6379');
    expect(json).toContain('visible-value');
    expect(json).not.toContain('SUPER_SECRET_ARG');
    expect(json).not.toContain('topsecret-password');
    expect(json).not.toContain('tok-123');
    expect(json).not.toContain('process_args');
  });

  it('离开运行路由会取消在途请求', async () => {
    let capturedSignal: AbortSignal | undefined;
    const getRun = vi.spyOn(api, 'getRun').mockImplementation(
      (_id, signal) =>
        new Promise((_resolve, reject) => {
          capturedSignal = signal;
          signal?.addEventListener('abort', () =>
            reject(new ApiError({ status: 0, code: 'CANCELED', message: '取消' })),
          );
        }),
    );
    const ctx = await mountApp({ user: 'admin', route: '/runs/run-leave' });
    await waitForCondition(() => Boolean(capturedSignal));
    expect(capturedSignal!.aborted).toBe(false);
    await ctx.router.push('/forbidden');
    await flushAll(4);
    expect(capturedSignal!.aborted).toBe(true);
    getRun.mockRestore();
  });
});
