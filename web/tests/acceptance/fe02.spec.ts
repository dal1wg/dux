import { describe, expect, it, vi } from 'vitest';
import { http, HttpResponse } from 'msw';
import { server } from '../mocks/server';
import { api } from '@/api';
import { isApiError } from '@/api/client';
import { apiUrl, getMockState } from '@/mocks/handlers';
import { CLUSTER_A, CLUSTER_B, IDS, ROLES, toClusterSummary } from '@/mocks/fixtures';
import { registerScopedCache } from '@/shared/scopeCache';
import sessionExample from '@mocks/examples/session.json';
import meExample from '@mocks/examples/me.json';
import hostsExample from '@mocks/examples/hosts.json';
import auditExample from '@mocks/examples/audit-events.json';
import errorCsrfExample from '@mocks/examples/error-csrf.json';
import errorInvalidCurrentExample from '@mocks/examples/error-invalid-current-password.json';
import errorPasswordChangeExample from '@mocks/examples/error-password-change-required.json';
import { deferred, envelope, flushAll, mountApp, prepareApp, waitForCondition } from '../utils';

function clusterListResponse(cluster: typeof CLUSTER_A, requestId: string) {
  return HttpResponse.json(
    envelope({ items: [toClusterSummary(cluster)], next_cursor: null }, requestId),
  );
}

async function waitForLoginForm(wrapper: Awaited<ReturnType<typeof mountApp>>['wrapper']) {
  await waitForCondition(() => wrapper.find('[data-testid="login-form"]').exists());
}

describe('FE-02 登录、授权和审计', () => {
  it('使用真实 session 样例登录：单值 role、Grant.idc_id 字符串范围与真实动作菜单', async () => {
    server.use(
      http.post(apiUrl('/sessions'), () => {
        getMockState().currentUser = 'dba';
        return HttpResponse.json(sessionExample);
      }),
      http.get(apiUrl('/me'), () => HttpResponse.json(meExample)),
      http.get(apiUrl('/hosts'), () => HttpResponse.json(hostsExample)),
    );
    const ctx = await mountApp({ user: null, route: '/login' });
    await waitForLoginForm(ctx.wrapper);
    await ctx.wrapper.find('[data-testid="login-username"]').setValue('dba-a');
    await ctx.wrapper.find('[data-testid="login-password"]').setValue('any-password');
    await ctx.wrapper.find('[data-testid="login-form"]').trigger('submit');
    await waitForCondition(() => ctx.router.currentRoute.value.fullPath === '/hosts');
    await waitForCondition(() => ctx.wrapper.find('[data-testid="host-row-10000000-0000-4000-8000-000000000002"]').exists());

    expect(ctx.session.user?.username).toBe('dba-a');
    expect(ctx.session.user?.role).toBe('dba');
    expect(ctx.session.user?.must_change_password).toBe(false);
    expect(ctx.session.grants[0]?.idc_id).toBe(IDS.idc1);
    expect(ctx.session.scopes).toEqual([{ project_id: '', idc_id: IDS.idc1 }]);
    expect(ctx.session.scopeLabel).toContain(IDS.idc1);
    expect(ctx.wrapper.find('[data-testid="current-user"]').text()).toContain('dba-a（dba）');
    const nav = ctx.wrapper.find('[data-testid="main-nav"]').text();
    expect(nav).toContain('IDC 与主机');
    expect(nav).toContain('集群资产');
    // DBA has audit.read (so access nav exists) but not roles.read; no system.status.read.
    expect(nav).toContain('角色与审计');
    expect(nav).not.toContain('系统状态');
    expect(ctx.session.can('audit.read')).toBe(true);
    expect(ctx.session.can('roles.read')).toBe(false);
    // Example host is approved + connection online (separate fields).
    const row = ctx.wrapper.find('[data-testid="host-row-10000000-0000-4000-8000-000000000002"]');
    expect(row.find('[data-testid="host-status-10000000-0000-4000-8000-000000000002"]').text()).toBe('已批准');
    expect(row.find('[data-testid="host-connection-10000000-0000-4000-8000-000000000002"]').text()).toBe('在线');
    expect(row.text()).toContain('redis-host-01');
  });

  it('真实 me 样例恢复会话（GET /me）并读取 features 权限与开关分离', async () => {
    getMockState().currentUser = 'dba';
    server.use(
      http.get(apiUrl('/me'), () => HttpResponse.json(meExample)),
      http.get(apiUrl('/hosts'), () => HttpResponse.json(hostsExample)),
    );
    const ctx = await prepareApp({ user: null, route: '/hosts' });
    expect(ctx.session.can('host.read')).toBe(true);
    expect(ctx.session.can('discovery.submit')).toBe(true);
    expect(ctx.session.can('host.approve')).toBe(false);
    expect(ctx.session.can('roles.manage')).toBe(false);
    // DBA cannot read /system/status (system.status.read is admin-only), so no request is made.
    expect(
      getMockState().requestLog.filter((entry) => entry.path.endsWith('/system/status')).length,
    ).toBe(0);
  });

  it('两个项目乱序响应时只展示当前项目，迟到旧项目结果被丢弃', async () => {
    const pending: Array<{ project: string; resolve: (response: Response) => void }> = [];
    server.use(
      http.get(apiUrl('/clusters'), async ({ request }) => {
        const url = new URL(request.url);
        const project = url.searchParams.get('project_id') ?? '';
        const gate = deferred<Response>();
        pending.push({ project, resolve: gate.resolve });
        return gate.promise;
      }),
    );

    const { wrapper } = await mountApp({ user: 'admin', route: '/clusters' });
    await waitForCondition(() => pending.length === 1);
    expect(pending[0]!.project).toBe(IDS.projectA);

    await wrapper.find('[data-testid="scope-select"]').setValue('1');
    await waitForCondition(() => pending.length === 2);
    expect(pending[1]!.project).toBe(IDS.projectB);

    pending[1]!.resolve(clusterListResponse(CLUSTER_B, 'req-b'));
    await waitForCondition(() => wrapper.text().includes('cache-north'));
    expect(wrapper.text()).not.toContain('cache-prod');

    pending[0]!.resolve(clusterListResponse(CLUSTER_A, 'req-a'));
    await flushAll(8);
    expect(wrapper.text()).toContain('cache-north');
    expect(wrapper.text()).not.toContain('cache-prod');
    expect(wrapper.findAll('[data-testid^="cluster-row-"]').length).toBe(1);
  });

  it('注销后清空会话与缓存，迟到响应无残留内容且不写入浏览器存储', async () => {
    const gate = deferred<Response>();
    let clusterCalls = 0;
    server.use(
      http.get(apiUrl('/clusters'), async () => {
        clusterCalls += 1;
        return gate.promise;
      }),
    );
    const ctx = await mountApp({ user: 'admin', route: '/clusters' });
    await waitForCondition(() => clusterCalls === 1);
    expect(ctx.session.authenticated).toBe(true);

    await ctx.wrapper.find('[data-testid="logout-button"]').trigger('click');
    await waitForCondition(() => ctx.router.currentRoute.value.name === 'login');
    expect(ctx.session.authenticated).toBe(false);
    expect(ctx.session.actions).toEqual([]);
    expect(ctx.session.scopes).toEqual([]);
    expect(ctx.session.grants).toEqual([]);
    expect(ctx.session.csrfToken).toBe('');
    expect(ctx.wrapper.find('[data-testid="login-form"]').exists()).toBe(true);
    expect(ctx.router.hasRoute('hosts')).toBe(false);

    gate.resolve(clusterListResponse(CLUSTER_A, 'req-late'));
    await flushAll(8);
    expect(ctx.wrapper.find('[data-testid="login-form"]').exists()).toBe(true);
    expect(document.body.textContent ?? '').not.toContain('cache-prod');
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);
    expect(getMockState().logoutCalls).toBe(1);
    const logoutRequest = getMockState().requestLog.find(
      (entry) => entry.method === 'DELETE' && entry.path.endsWith('/sessions/current'),
    );
    expect(logoutRequest?.headers['x-csrf-token']).toBe('test-csrf-token');
  });

  it('401 失效会清除会话回登录且不回放提交', async () => {
    const postGate = deferred<Response>();
    let postCalls = 0;
    server.use(
      http.post(apiUrl('/discoveries'), async ({ request }) => {
        postCalls += 1;
        getMockState().requestLog.push({
          method: request.method,
          url: request.url,
          path: new URL(request.url).pathname,
          headers: Object.fromEntries(request.headers.entries()),
        });
        return postGate.promise;
      }),
    );
    const { wrapper, router, session } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => wrapper.find(`[data-testid="host-select-${IDS.hostOnline}"]`).exists());
    await wrapper.find(`[data-testid="host-select-${IDS.hostOnline}"]`).setValue(true);
    await wrapper.find('[data-testid="start-discovery-button"]').trigger('click');
    await waitForCondition(() => postCalls === 1);

    getMockState().currentUser = null;
    postGate.resolve(
      HttpResponse.json(
        {
          error: { code: 'SESSION_REVOKED', message: '会话已被吊销', retryable: false },
          request_id: 'req-401',
        },
        { status: 401 },
      ),
    );
    await waitForCondition(() => router.currentRoute.value.name === 'login');
    expect(session.authenticated).toBe(false);
    expect(wrapper.find('[data-testid="login-form"]').exists()).toBe(true);
    expect(postCalls).toBe(1);
    await new Promise((resolve) => setTimeout(resolve, 60));
    await flushAll(4);
    expect(postCalls).toBe(1);
    expect(router.currentRoute.value.name).toBe('login');
  });

  it.each([503, 'offline'])('注销失败（%s）锁定本地状态，刷新不会恢复旧会话，可明确重试', async (failure) => {
    const first = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => first.wrapper.find('[data-testid="hosts-table"]').exists());
    server.use(http.delete(apiUrl('/sessions/current'), () =>
      failure === 503
        ? HttpResponse.json({ error: { code: 'DATABASE_UNAVAILABLE' }, request_id: 'req-logout-failed' }, { status: 503 })
        : HttpResponse.error(),
    { once: true }));

    await first.wrapper.find('[data-testid="logout-button"]').trigger('click');
    await waitForCondition(() => first.wrapper.find('[data-testid="logout-warning"]').exists());
    expect(first.session.authenticated).toBe(false);
    expect(first.session.csrfToken).toBe('');
    expect(first.wrapper.find('[data-testid="hosts-table"]').exists()).toBe(false);
    expect(first.wrapper.find('[data-testid="login-form"]').exists()).toBe(false);
    expect(getMockState().currentUser).toBe('admin');

    first.wrapper.unmount();
    const reloaded = await mountApp({ user: null, route: '/system/access' });
    expect(reloaded.router.currentRoute.value.name).toBe('login');
    expect(reloaded.wrapper.find('[data-testid="logout-warning"]').exists()).toBe(true);
    expect(getMockState().requestLog.some((entry) => entry.path.endsWith('/me'))).toBe(false);

    await reloaded.wrapper.find('[data-testid="logout-retry"]').trigger('click');
    await waitForLoginForm(reloaded.wrapper);
    expect(getMockState().logoutCalls).toBe(1);
    expect(getMockState().currentUser).toBeNull();
    expect(localStorage.length).toBe(0);
  });

  it('切换范围清除旧缓存、中止在途请求并递增范围代次', async () => {
    const clearSpy = vi.fn();
    registerScopedCache(clearSpy);
    const { session } = await prepareApp({ user: 'admin', route: '/hosts' });
    expect(session.can('host.read')).toBe(true);
    expect(session.can('roles.manage')).toBe(true);
    expect(session.can('roles.update')).toBe(false);
    expect(session.can('hosts.read')).toBe(false);
    clearSpy.mockClear();
    const beforeEpoch = session.scopeEpoch;
    session.switchScope(1);
    expect(clearSpy).toHaveBeenCalledTimes(1);
    expect(session.scopeEpoch).toBeGreaterThan(beforeEpoch);
    expect(session.scopeKey).toContain(IDS.projectB);
    expect(session.scopeKey).toContain(IDS.idc2);
  });

  it('无权菜单隐藏、直达被拦截，无权限与空数据文案不同', async () => {
    server.use(
      http.get(apiUrl('/hosts'), () =>
        HttpResponse.json(envelope({ items: [], next_cursor: null }, 'req-empty')),
      ),
    );
    const { wrapper, router } = await mountApp({ user: 'readonly', route: '/hosts' });
    await waitForCondition(() => wrapper.find('[data-testid="state-empty"]').exists());
    expect(wrapper.find('[data-testid="state-empty"]').text()).toContain('暂无数据');
    const navText = wrapper.find('[data-testid="main-nav"]').text();
    expect(navText).not.toContain('系统状态');
    expect(navText).not.toContain('角色与审计');
    expect(wrapper.find('[data-testid="host-register-open"]').exists()).toBe(false);
    const statusRequestsBefore = getMockState().requestLog.filter((entry) => entry.path.endsWith('/system/status')).length;

    await router.push('/system');
    await flushAll();
    expect(router.currentRoute.value.name).toBe('forbidden');
    await waitForCondition(() => wrapper.find('[data-testid="state-forbidden"]').exists());
    const forbiddenText = wrapper.find('[data-testid="state-forbidden"]').text();
    expect(forbiddenText).toContain('无权访问');
    expect(forbiddenText).not.toContain('暂无数据');
    const statusRequestsAfter = getMockState().requestLog.filter((entry) => entry.path.endsWith('/system/status')).length;
    expect(statusRequestsAfter).toBe(statusRequestsBefore);

    await router.push('/system/access');
    await flushAll();
    expect(router.currentRoute.value.name).toBe('forbidden');
  });

  it('真实审计样例按当前范围过滤，表格使用 reason_code 与 target_id', async () => {
    server.use(http.get(apiUrl('/audit-events'), () => HttpResponse.json(auditExample)));
    const { wrapper } = await mountApp({ user: 'admin', route: '/system/access' });
    await waitForCondition(() => wrapper.findAll('[data-testid="audit-row"]').length === 1);
    let tableText = wrapper.find('[data-testid="audit-table"]').text();
    expect(tableText).toContain('req-discovery-01');
    expect(tableText).toContain('discovery.submit');
    expect(tableText).toContain('workflow_run');
    expect(tableText).toContain('成功');
    expect(tableText).not.toContain('req-denied-01');
    expect(tableText).not.toContain('OUT_OF_SCOPE');

    await wrapper.find('[data-testid="scope-select"]').setValue('1');
    await waitForCondition(() => wrapper.findAll('[data-testid="audit-row"]').length === 1);
    await waitForCondition(() =>
      wrapper.find('[data-testid="audit-table"]').text().includes('req-denied-01'),
    );
    tableText = wrapper.find('[data-testid="audit-table"]').text();
    expect(tableText).toContain('拒绝');
    expect(tableText).toContain('OUT_OF_SCOPE');
    expect(tableText).toContain('host');
    expect(tableText).not.toContain('req-discovery-01');
    expect(wrapper.find('[data-testid="audit-reason-code"]').text()).toBe('OUT_OF_SCOPE');
  });

  it('审计按 request_id 与 target_id 过滤并写入 URL', async () => {
    const { wrapper, router } = await mountApp({ user: 'admin', route: '/system/access' });
    await waitForCondition(() => wrapper.findAll('[data-testid="audit-row"]').length === 3);
    expect(wrapper.find('[data-testid="audit-table"]').text()).not.toContain('OUT_OF_SCOPE');

    await wrapper.find('[data-testid="audit-request-id-input"]').setValue('req-approve-01');
    await wrapper.find('[data-testid="audit-filter-form"]').trigger('submit');
    await waitForCondition(() => wrapper.findAll('[data-testid="audit-row"]').length === 1);
    expect(router.currentRoute.value.query.request_id).toBe('req-approve-01');
    const auditRequests = getMockState().requestLog.filter((entry) => entry.path.endsWith('/audit-events'));
    expect(auditRequests[auditRequests.length - 1]!.url).toContain('request_id=req-approve-01');

    await wrapper.find('[data-testid="audit-request-id-input"]').setValue('');
    await wrapper.find('[data-testid="audit-target-id-input"]').setValue(IDS.hostMismatch);
    await wrapper.find('[data-testid="audit-filter-form"]').trigger('submit');
    await waitForCondition(() => wrapper.findAll('[data-testid="audit-row"]').length === 1);
    expect(wrapper.find('[data-testid="audit-table"]').text()).toContain('req-approve-02');
    expect(wrapper.find('[data-testid="audit-table"]').text()).toContain('HOST_STATE_CONFLICT');
    expect(router.currentRoute.value.query.target_id).toBe(IDS.hostMismatch);
    const last = getMockState().requestLog.filter((entry) => entry.path.endsWith('/audit-events')).pop()!;
    expect(new URL(last.url).searchParams.get('target_id')).toBe(IDS.hostMismatch);
  });

  it('审计接口 403 与空列表文案不同，DBA 无角色面板', async () => {
    server.use(
      http.get(apiUrl('/audit-events'), () =>
        HttpResponse.json(
          {
            error: { code: 'FORBIDDEN', message: '无权读取审计', retryable: false },
            request_id: 'req-audit-403',
          },
          { status: 403 },
        ),
      ),
    );
    const { wrapper } = await mountApp({ user: 'dba', route: '/system/access' });
    await waitForCondition(() => wrapper.find('[data-testid="state-forbidden"]').exists());
    const text = wrapper.find('[data-testid="state-forbidden"]').text();
    expect(text).toContain('无权查看审计');
    expect(text).toContain('req-audit-403');
    expect(text).not.toContain('暂无');
    expect(wrapper.find('[data-testid="state-empty"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="roles-panel"]').exists()).toBe(false);
  });

  it('管理员编辑角色按 {role,grants} + If-Match(auth_version) 提交，不多字段', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: '/system/access' });
    const readonly = ROLES.find((role) => role.username === 'readonly')!;
    await waitForCondition(() => wrapper.find('[data-testid="role-row-readonly"]').exists());
    expect(wrapper.find('[data-testid="role-row-readonly"]').text()).toContain(`v${readonly.auth_version}`);
    await wrapper.find(`[data-testid="edit-role-${readonly.id}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="role-role-select"]').exists());

    await wrapper.find('[data-testid="role-role-select"]').setValue('dba');
    await wrapper.find('[data-testid="grant-action-0"]').setValue('host.read');
    await wrapper.find('[data-testid="grant-expires-0"]').setValue('2027-01-01T00:00:00Z');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="roles-notice"]').exists());

    const put = getMockState().requestLog.find(
      (entry) => entry.method === 'PUT' && entry.path.endsWith(`/roles/${readonly.id}`),
    );
    expect(put).toBeTruthy();
    expect(put!.headers['x-csrf-token']).toBe('test-csrf-token');
    expect(put!.headers['if-match']).toBe(String(readonly.auth_version));
    expect(put!.headers['idempotency-key']).toBeUndefined();
    const body = put!.body as Record<string, unknown>;
    expect(Object.keys(body).sort()).toEqual(['grants', 'role']);
    expect(body.role).toBe('dba');
    const grants = body.grants as Array<Record<string, unknown>>;
    expect(grants).toEqual([
      {
        action: 'host.read',
        project_id: IDS.projectA,
        idc_id: IDS.idc1,
        target_id: '',
        expires_at: '2027-01-01T00:00:00Z',
      },
    ]);
    await waitForCondition(() =>
      wrapper.find('[data-testid="role-row-readonly"]').text().includes(`v${readonly.auth_version + 1}`),
    );
    expect(wrapper.find('[data-testid="role-row-readonly"]').text()).toContain('dba');
  });

  it('角色编辑 409 版本冲突时关闭对话框并重新加载最新授权版本', async () => {
    server.use(
      http.put(apiUrl('/roles/:id'), () =>
        HttpResponse.json(
          {
            error: { code: 'VERSION_CONFLICT', message: 'role authorization version conflict', retryable: false },
            request_id: 'req-role-409',
          },
          { status: 409 },
        ),
      ),
    );
    const { wrapper } = await mountApp({ user: 'admin', route: '/system/access' });
    const readonly = ROLES.find((role) => role.username === 'readonly')!;
    await waitForCondition(() => wrapper.find(`[data-testid="edit-role-${readonly.id}"]`).exists());
    await wrapper.find(`[data-testid="edit-role-${readonly.id}"]`).trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="role-role-select"]').exists());
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="roles-notice"]').exists());
    expect(wrapper.find('[data-testid="roles-notice"]').text()).toContain('冲突');
    expect(wrapper.find('[data-testid="confirm-dialog"]').exists()).toBe(false);
  });

  it('移除最后一条授权后提交空 grants 并显示无授权范围', async () => {
    const { wrapper } = await mountApp({ user: 'admin', route: '/system/access' });
    const readonly = ROLES.find((role) => role.username === 'readonly')!;
    const edit = `[data-testid="edit-role-${readonly.id}"]`;
    await waitForCondition(() => wrapper.find(edit).exists());
    await wrapper.find(edit).trigger('click');
    await wrapper.find('[data-testid="grant-remove-0"]').trigger('click');
    expect(wrapper.find('[data-testid="role-no-grants"]').text()).toContain('无授权范围');
    await wrapper.find('[data-testid="dialog-confirm"]').trigger('click');
    await waitForCondition(() => wrapper.find('[data-testid="roles-notice"]').exists());
    const put = getMockState().requestLog.find((entry) => entry.method === 'PUT');
    expect(put?.body).toEqual({ role: 'readonly', grants: [] });
    expect(put?.headers['if-match']).toBe(String(readonly.auth_version));
  });

  it('CSRF 缺失/错误时按真实错误样例返回 CSRF_INVALID 且不提交', async () => {
    let capturedHeaders: Record<string, string> = {};
    server.use(
      http.post(apiUrl('/hosts'), ({ request }) => {
        capturedHeaders = Object.fromEntries(request.headers.entries());
        return HttpResponse.json(errorCsrfExample, { status: 403 });
      }),
    );
    const { session } = await mountApp({ user: 'admin', route: '/hosts' });
    session.csrfToken = '';
    let caught: unknown;
    try {
      await api.registerHost({ idc_id: IDS.idc1, name: 'csrf-check', mode: 'shared' }, { idempotencyKey: 'csrf-check' });
    } catch (raw) {
      caught = raw;
    }
    expect(isApiError(caught)).toBe(true);
    if (isApiError(caught)) {
      expect(caught.status).toBe(403);
      expect(caught.code).toBe('CSRF_INVALID');
      expect(caught.requestId).toBe('req-csrf-01');
    }
    expect(capturedHeaders['x-csrf-token']).toBeUndefined();
  });

  it('服务端 403 PASSWORD_CHANGE_REQUIRED 时强制进入改密页并只保留改密与注销', async () => {
    server.use(
      http.get(apiUrl('/hosts'), () =>
        HttpResponse.json(errorPasswordChangeExample, { status: 403 }),
      ),
    );
    const { wrapper, router, session } = await mountApp({ user: 'admin', route: '/hosts' });
    await waitForCondition(() => router.currentRoute.value.name === 'change-password');
    expect(session.mustChangePassword).toBe(true);
    expect(wrapper.find('[data-testid="change-password-form"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="logout-button"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="main-nav"]').exists()).toBe(false);
  });

  it('强制改密只显示改密与注销，其它路由被拦截；注销回到登录', async () => {
    const { wrapper, router, session } = await mountApp({ user: 'mustChange', route: '/hosts' });
    await waitForCondition(() => router.currentRoute.value.name === 'change-password');
    expect(session.mustChangePassword).toBe(true);
    expect(wrapper.find('[data-testid="change-password-form"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="logout-button"]').exists()).toBe(true);
    expect(wrapper.find('[data-testid="main-nav"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="scope-select"]').exists()).toBe(false);
    expect(wrapper.text()).not.toContain('IDC 与主机');
    expect(
      getMockState().requestLog.filter(
        (entry) => entry.path.endsWith('/hosts') || entry.path.endsWith('/system/status'),
      ).length,
    ).toBe(0);

    await router.push('/hosts');
    await flushAll();
    expect(router.currentRoute.value.name).toBe('change-password');

    await wrapper.find('[data-testid="logout-button"]').trigger('click');
    await waitForCondition(() => router.currentRoute.value.name === 'login');
    expect(session.authenticated).toBe(false);
    expect(wrapper.find('[data-testid="login-form"]').exists()).toBe(true);
  });

  it('改密提交仅含 current_password/new_password 并携带 CSRF；成功后清空会话回登录且不缓存敏感值', async () => {
    const { wrapper, router, session } = await mountApp({ user: 'mustChange', route: '/hosts' });
    await waitForCondition(() => router.currentRoute.value.name === 'change-password');
    await wrapper.find('[data-testid="current-password"]').setValue('initial-pass');
    await wrapper.find('[data-testid="new-password"]').setValue('NewPassw0rd!');
    await wrapper.find('[data-testid="confirm-password"]').setValue('NewPassw0rd!');
    await wrapper.find('[data-testid="change-password-form"]').trigger('submit');
    await waitForCondition(() => router.currentRoute.value.name === 'login');

    const post = getMockState().requestLog.find(
      (entry) => entry.method === 'POST' && entry.path.endsWith('/me/password'),
    );
    expect(post).toBeTruthy();
    expect(post!.headers['x-csrf-token']).toBe('test-csrf-token');
    const body = post!.body as Record<string, unknown>;
    expect(Object.keys(body).sort()).toEqual(['current_password', 'new_password']);
    expect(body.current_password).toBe('[REDACTED]');
    expect(body.new_password).toBe('[REDACTED]');
    expect(JSON.stringify(getMockState().requestLog)).not.toContain('initial-pass');
    expect(JSON.stringify(getMockState().requestLog)).not.toContain('NewPassw0rd!');
    expect(session.authenticated).toBe(false);
    expect(session.user).toBeNull();
    expect(session.csrfToken).toBe('');
    expect(session.grants).toEqual([]);
    expect(localStorage.length).toBe(0);
    expect(sessionStorage.length).toBe(0);
    expect(document.body.textContent ?? '').not.toContain('initial-pass');
    expect(document.body.textContent ?? '').not.toContain('NewPassw0rd!');
    expect(wrapper.find('[data-testid="login-notice"]').text()).toContain('密码已修改');

    // Old password fails; new password logs in normally with must_change_password cleared.
    await wrapper.find('[data-testid="login-username"]').setValue('must-change');
    await wrapper.find('[data-testid="login-password"]').setValue('initial-pass');
    await wrapper.find('[data-testid="login-form"]').trigger('submit');
    await waitForCondition(() => wrapper.find('[data-testid="login-error"]').exists());
    expect(router.currentRoute.value.name).toBe('login');

    await wrapper.find('[data-testid="login-username"]').setValue('must-change');
    await wrapper.find('[data-testid="login-password"]').setValue('NewPassw0rd!');
    await wrapper.find('[data-testid="login-form"]').trigger('submit');
    await waitForCondition(() => router.currentRoute.value.name === 'hosts');
    expect(session.authenticated).toBe(true);
    expect(session.user?.must_change_password).toBe(false);
  });

  it('改密错误样例（当前密码错误）保留在改密页并显示字段提示，不保留密码值', async () => {
    server.use(
      http.post(apiUrl('/me/password'), async ({ request }) => {
        const body = (await request.clone().json()) as Record<string, unknown>;
        expect(Object.keys(body).sort()).toEqual(['current_password', 'new_password']);
        return HttpResponse.json(errorInvalidCurrentExample, { status: 422 });
      }),
    );
    const { wrapper, router, session } = await mountApp({ user: 'mustChange', route: '/hosts' });
    await waitForCondition(() => router.currentRoute.value.name === 'change-password');
    await wrapper.find('[data-testid="current-password"]').setValue('wrong-password');
    await wrapper.find('[data-testid="new-password"]').setValue('NewPassw0rd!');
    await wrapper.find('[data-testid="confirm-password"]').setValue('NewPassw0rd!');
    await wrapper.find('[data-testid="change-password-form"]').trigger('submit');
    await waitForCondition(() => wrapper.find('[data-testid="change-password-error"]').exists());
    expect(wrapper.find('[data-testid="change-password-error"]').text()).toContain('当前密码不正确');
    expect(router.currentRoute.value.name).toBe('change-password');
    expect(session.authenticated).toBe(true);
    expect((wrapper.find('[data-testid="current-password"]').element as HTMLInputElement).value).toBe('');
    expect((wrapper.find('[data-testid="new-password"]').element as HTMLInputElement).value).toBe('');
  });
});
