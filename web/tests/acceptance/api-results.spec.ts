import { describe, expect, it } from 'vitest';
import { http, HttpResponse } from 'msw';
import { api } from '@/api';
import { apiUrl } from '@/mocks/handlers';
import { IDS, makeSession } from '@/mocks/fixtures';
import { server } from '../mocks/server';
import { envelope, mountApp, waitForCondition } from '../utils';

describe('关键操作成功响应校验', () => {
  it('非法登录响应保留登录页，核心身份或授权字段缺失均拒绝', async () => {
    const identity = makeSession('admin');
    const variants = [
      { ...identity, user: { ...identity.user, must_change_password: undefined } },
      { ...identity, user: { ...identity.user, role: 'other' } },
      { ...identity, actions: null },
      { ...identity, scopes: [{ action: 'host.read' }] },
      { ...identity, csrf_token: '' },
    ];
    for (const body of variants) {
      server.use(http.post(apiUrl('/sessions'), () => HttpResponse.json(envelope(body)), { once: true }));
      await expect(api.login('isolated-user', 'synthetic-password')).rejects.toMatchObject({ code: 'INVALID_RESPONSE' });
    }
    server.use(http.post(apiUrl('/sessions'), () => HttpResponse.json(envelope(variants[0]))));
    const { wrapper, session, router } = await mountApp({ user: null, route: '/login' });
    await wrapper.find('[data-testid="login-username"]').setValue('isolated-user');
    await wrapper.find('[data-testid="login-password"]').setValue('synthetic-password');
    await wrapper.find('[data-testid="login-form"]').trigger('submit');
    await waitForCondition(() => wrapper.find('[data-testid="login-error"]').exists());
    expect(session.authenticated).toBe(false);
    expect(router.currentRoute.value.name).toBe('login');
  });

  it('改密未明确返回成功及重新登录要求时不解除强制改密', async () => {
    server.use(http.post(apiUrl('/me/password'), () => HttpResponse.json(envelope({ changed: true, relogin_required: false }))));
    const { wrapper, router, session } = await mountApp({ user: 'mustChange', route: '/hosts' });
    await wrapper.find('[data-testid="current-password"]').setValue('initial-pass');
    await wrapper.find('[data-testid="new-password"]').setValue('synthetic-password');
    await wrapper.find('[data-testid="confirm-password"]').setValue('synthetic-password');
    await wrapper.find('[data-testid="change-password-form"]').trigger('submit');
    await waitForCondition(() => wrapper.find('[data-testid="change-password-error"]').exists());
    expect(session.mustChangePassword).toBe(true);
    expect(router.currentRoute.value.name).toBe('change-password');
    server.use(http.post(apiUrl('/me/password'), () => HttpResponse.json(envelope({ changed: false, relogin_required: true }))));
    await expect(api.changePassword('initial-pass', 'synthetic-password')).rejects.toMatchObject({ code: 'INVALID_RESPONSE' });
  });

  it('拒绝重扫和确认缺失 ID，以及解绑返回失败或其他对象', async () => {
    const options = { idempotencyKey: 'test-key' };
    const proxyId = '43000000-0000-4000-8000-000000000001';
    server.use(
      http.post(apiUrl(`/candidates/${IDS.candStandalone}/recheck`), () => HttpResponse.json(envelope({}), { status: 202 })),
      http.post(apiUrl(`/candidates/${IDS.candStandalone}/confirm`), () => HttpResponse.json(envelope({ cluster_id: 'invalid' }), { status: 201 })),
      http.post(apiUrl(`/clusters/${IDS.clusterA}/detach`), () => HttpResponse.json(envelope({ cluster_id: IDS.clusterB, detached: true }))),
      http.post(apiUrl(`/proxy-groups/${proxyId}/detach`), () => HttpResponse.json(envelope({ proxy_group_id: proxyId, detached: false }))),
    );
    await expect(api.recheckCandidate(IDS.candStandalone, { version: 4 }, options)).rejects.toMatchObject({ code: 'INVALID_RESPONSE' });
    await expect(api.confirmCandidate(IDS.candStandalone, {
      version: 4, name: 'fixture', topology: 'standalone', expected_members: [`${IDS.hostOnline}:6379`],
    }, options)).rejects.toMatchObject({ code: 'INVALID_RESPONSE' });
    await expect(api.detachCluster(IDS.clusterA, {}, options)).rejects.toMatchObject({ code: 'INVALID_RESPONSE' });
    await expect(api.detachProxyGroup(proxyId, {}, options)).rejects.toMatchObject({ code: 'INVALID_RESPONSE' });
  });
});
