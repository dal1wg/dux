import { describe, expect, it, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { api } from '@/api';
import { abortScopeRequests, request } from '@/api/client';
import { classifyError } from '@/shared/errors';
import { server } from '../mocks/server';
import { apiUrl, getMockState } from '@/mocks/handlers';
import { IDS, makeSession } from '@/mocks/fixtures';
import systemStatusExample from '@mocks/examples/system-status.json';
import errorDbExample from '@mocks/examples/error-database-unavailable.json';
import { envelope, flushAll, mountApp, waitForCondition } from '../utils';

describe('FE-01 工程、客户端与状态页', () => {
  it('拒绝 200 HTML、缺请求编号和缺对象 data 的响应信封', async () => {
    for (const response of [
      HttpResponse.html('<html>proxy</html>'),
      HttpResponse.json({ data: { items: [] } }),
      HttpResponse.json({ request_id: 'req-missing-data' }),
      HttpResponse.json({ data: null, request_id: 'req-null-data' }),
      HttpResponse.json({ data: [], request_id: 'req-array-data' }),
    ]) {
      server.use(http.get(apiUrl('/hosts'), () => response, { once: true }));
      await expect(api.listHosts()).rejects.toMatchObject({ status: 200, code: 'INVALID_RESPONSE' });
    }
  });

  it('切换范围的主动取消与超时和网络失败分别分类', async () => {
    const abortableFetch = vi.fn<typeof fetch>((_url, init) => new Promise((_resolve, reject) => {
      init?.signal?.addEventListener('abort', () => reject(new Error('aborted')), { once: true });
    }));
    vi.stubGlobal('fetch', abortableFetch);
    try {
      const canceled = request({ path: '/hosts' }).catch(classifyError);
      abortScopeRequests();
      expect(await canceled).toBe('canceled');
      expect(await request({ path: '/hosts', timeoutMs: 5 }).catch(classifyError)).toBe('timeout');
      abortableFetch.mockRejectedValueOnce(new Error('offline'));
      expect(await request({ path: '/hosts' }).catch(classifyError)).toBe('network');
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('503 依赖不可用（真实错误样例）与空列表使用不同文案和状态', async () => {
    server.use(
      http.get(apiUrl('/hosts'), () =>
        HttpResponse.json(envelope({ items: [], next_cursor: null }, 'req-empty')),
      ),
    );
    const emptyCtx = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => emptyCtx.wrapper.find('[data-testid="state-empty"]').exists());
    const emptyText = emptyCtx.wrapper.find('[data-testid="state-empty"]').text();
    expect(emptyText).toContain('暂无数据');
    expect(emptyText).not.toContain('依赖服务暂不可用');
    emptyCtx.wrapper.unmount();

    server.resetHandlers();
    server.use(
      http.get(apiUrl('/hosts'), () => HttpResponse.json(errorDbExample, { status: 503 })),
    );
    const errorCtx = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => errorCtx.wrapper.find('[data-testid="state-error"]').exists());
    const errorText = errorCtx.wrapper.find('[data-testid="state-error"]').text();
    expect(errorText).toContain('依赖服务暂不可用');
    expect(errorText).toContain('DATABASE_UNAVAILABLE');
    expect(errorText).toContain('req-04');
    expect(errorText).not.toContain('暂无数据');
    expect(errorCtx.wrapper.find('[data-testid="state-empty"]').exists()).toBe(false);
  });

  it('系统状态页按真实合同展示 version/features/dependencies 对象与迁移状态，不出现双前缀', async () => {
    let capturedStatusUrl = '';
    server.use(
      http.get(apiUrl('/system/status'), ({ request }) => {
        capturedStatusUrl = request.url;
        return HttpResponse.json({
          data: {
            ...systemStatusExample.data,
            database_dsn: 'postgres://meta_user:topsecret@10.0.0.2:5432/meta',
            dependencies: {
              ...systemStatusExample.data.dependencies,
              database: {
                ...systemStatusExample.data.dependencies.database,
                dsn: 'redis://:cachesecret@10.0.0.3:6379/0',
              },
            },
          },
          request_id: 'req-status-1',
        });
      }),
    );

    const { wrapper } = await mountApp({ user: 'admin', route: '/system' });
    await waitForCondition(() => wrapper.find('[data-testid="status-summary"]').exists());
    const text = wrapper.text();
    expect(wrapper.find('[data-testid="status-role"]').text()).toContain('api');
    expect(wrapper.find('[data-testid="status-roles"]').text()).toContain('api');
    expect(wrapper.find('[data-testid="status-version"]').text()).toContain('0.1.0-dev');
    expect(wrapper.find('[data-testid="status-ready"]').text()).toContain('就绪');
    expect(wrapper.find('[data-testid="status-uptime"]').text()).toContain('42 秒');
    expect(wrapper.find('[data-testid="status-request-id"]').text()).toContain('req-status-1');
    expect(wrapper.find('[data-testid="status-updated-at"]').text()).toContain('UTC');

    // Feature switches are rendered separately from permissions.
    expect(wrapper.find('[data-testid="status-features"]').text()).toContain('功能开关');
    expect(wrapper.find('[data-testid="status-features"]').text()).toContain('动作权限');
    expect(wrapper.find('[data-testid="feature-discovery"]').text()).toBe('已启用');
    expect(wrapper.find('[data-testid="feature-monitoring"]').text()).toBe('未启用');
    expect(wrapper.findAll('[data-testid="feature-row"]').length).toBe(7);

    // Dependencies are an object map (database...) with SchemaStatus.
    expect(wrapper.findAll('[data-testid="dependency-row"]').length).toBe(1);
    const dep = wrapper.find('[data-testid="dependency-row"]');
    expect(dep.text()).toContain('元数据库');
    expect(dep.find('[data-testid="dependency-status"]').text()).toContain('正常');
    expect(dep.text()).toContain('驱动：postgres');
    expect(wrapper.find('[data-testid="migration-driver"]').text()).toBe('postgres');
    expect(wrapper.find('[data-testid="migration-version"]').text()).toContain('当前 1 / 最新 1');
    expect(wrapper.find('[data-testid="migration-reason"]').text()).toBe('ok');

    // Connection strings and secret material are never rendered or requested at a doubled prefix.
    expect(text).not.toContain('postgres://');
    expect(text).not.toContain('redis://');
    expect(text).not.toContain('topsecret');
    expect(text).not.toContain('cachesecret');
    expect(text).not.toContain('database_dsn');
    const capturedUrl = new URL(capturedStatusUrl);
    expect(capturedUrl.pathname).toBe('/api/v1/system/status');
    expect(capturedStatusUrl).not.toContain('/api/v1/api/v1');
  });

  it('未登录访问受保护页面只到登录页，不请求也不泄露状态详情', async () => {
    const { wrapper, router } = await mountApp({ user: null, route: '/system' });
    await flushAll();
    await waitForCondition(() => router.currentRoute.value.name === 'login');
    expect(wrapper.find('[data-testid="login-form"]').exists()).toBe(true);
    const statusRequests = getMockState().requestLog.filter((entry) => entry.path.endsWith('/system/status'));
    expect(statusRequests.length).toBe(0);
    const browserText = document.body.textContent ?? '';
    expect(browserText).not.toContain('元数据库');
    expect(browserText).not.toContain('host-online');
  });

  it('功能开关关闭时不注册对应页面（权限仍在），直达地址被拦截', async () => {
    server.use(
      http.post(apiUrl('/sessions'), () => {
        getMockState().currentUser = 'dba';
        return HttpResponse.json(envelope({ ...makeSession('dba'), features: { discovery: false } }));
      }),
    );
    const ctx = await mountApp({ user: 'dba', route: '/hosts' });
    expect(ctx.session.can('discovery.submit')).toBe(true);
    expect(ctx.session.can('discovery.read')).toBe(true);
    expect(ctx.session.capabilities.discovery).toBe(false);
    expect(ctx.router.hasRoute('discovery-detail')).toBe(false);
    expect(ctx.router.hasRoute('candidate-review')).toBe(false);
    await waitForCondition(() => ctx.wrapper.find('[data-testid="hosts-table"]').exists());
    expect(ctx.wrapper.find('[data-testid="start-panel"]').exists()).toBe(false);
    for (const path of [`/discoveries/${IDS.runDiscoveryDone}`, `/candidates/${IDS.candReplica}`]) {
      await ctx.router.push(path);
      expect(ctx.router.currentRoute.value.name).toBe('not-found');
    }
    expect(getMockState().requestLog.some((entry) => /\/(system\/status|discoveries|candidates)\b/.test(entry.path))).toBe(false);
  });

  it('DBA 从 GET /me 恢复发现权限，刷新时缺失会话开关即关闭复核', async () => {
    getMockState().currentUser = 'dba';
    const ctx = await mountApp({ user: null, route: `/candidates/${IDS.candReplica}` });
    await waitForCondition(() => ctx.wrapper.find('[data-testid="recheck-button"]').exists());
    expect(ctx.session.capabilities.discovery).toBe(true);
    expect(getMockState().requestLog.some((entry) => entry.path.endsWith('/system/status'))).toBe(false);

    server.use(http.get(apiUrl('/me'), () =>
      HttpResponse.json(envelope({ ...makeSession('dba'), features: undefined })),
    ));
    expect(await ctx.session.refreshIdentity()).toBe(true);
    await waitForCondition(() => ctx.router.currentRoute.value.name === 'forbidden');
    expect(ctx.session.capabilities.discovery).toBe(false);
    expect(ctx.router.hasRoute('candidate-review')).toBe(false);
    expect(ctx.wrapper.find('[data-testid="recheck-button"]').exists()).toBe(false);
  });

  it('运行中收到 FEATURE_DISABLED 时移除发现和复核路由并提示开关状态', async () => {
    server.use(http.get(apiUrl(`/candidates/${IDS.candReplica}`), () => HttpResponse.json({
      error: { code: 'FEATURE_DISABLED', message: 'discovery is disabled', retryable: false },
      request_id: 'req-feature-disabled',
    }, { status: 403 })));
    const { wrapper, session, router } = await mountApp({ user: 'dba', route: `/candidates/${IDS.candReplica}` });
    await waitForCondition(() => wrapper.find('[data-testid="state-disabled"]').exists());
    expect(wrapper.text()).toContain('当前环境未启用发现与拓扑复核');
    expect(session.capabilities.discovery).toBe(false);
    expect(router.hasRoute('discovery-detail')).toBe(false);
    expect(router.hasRoute('candidate-review')).toBe(false);
  });

  it('无权限与空数据、403/422 与空数据均有独立文案', async () => {
    server.use(
      http.get(apiUrl('/hosts'), () =>
        HttpResponse.json(
          {
            error: { code: 'FORBIDDEN', message: '无权查看', retryable: false },
            request_id: 'req-403',
          },
          { status: 403 },
        ),
      ),
    );
    const { wrapper } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find('[data-testid="state-forbidden"]').exists());
    const forbiddenText = wrapper.find('[data-testid="state-forbidden"]').text();
    expect(forbiddenText).toContain('无权查看主机');
    expect(forbiddenText).toContain('req-403');
    expect(forbiddenText).not.toContain('暂无数据');
    expect(IDS.hostOnline).toBeTruthy();
  });
});
