import { describe, expect, it, vi } from 'vitest';
import type { Route } from '@playwright/test';
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { CONTRACT_ROLE_ACTIONS } from '@/api/schema';
import { getMockState } from '@/mocks/handlers';
import { IDS } from '@/mocks/fixtures';
import { flushAll, mountApp, waitForCondition } from '../utils';
import { createWriteGuard, isBusinessWriteRequest } from '../e2e/policy';
import { writeRoute } from '../e2e/writeRoute';

const webRoot = process.cwd();

function read(relativePath: string): string {
  return readFileSync(path.join(webRoot, relativePath), 'utf8');
}

function specSources(): Record<string, string> {
  return {
    'fe01.spec.ts': read('tests/e2e/fe01.spec.ts'),
    'fe02.spec.ts': read('tests/e2e/fe02.spec.ts'),
    'fe03.spec.ts': read('tests/e2e/fe03.spec.ts'),
    'fe04.spec.ts': read('tests/e2e/fe04.spec.ts'),
    'fe05.spec.ts': read('tests/e2e/fe05.spec.ts'),
    'fe06.spec.ts': read('tests/e2e/fe06.spec.ts'),
    'fe07.spec.ts': read('tests/e2e/fe07.spec.ts'),
  };
}

function testBlocks(source: string): string[] {
  return source
    .split(/\n  test\(/)
    .slice(1)
    .map((block) => `test(${block}`);
}

const mockOrigin = 'http://127.0.0.1:5173';

function interceptedRequest(method: string, path: string, body?: unknown, status = 200) {
  const continueRequest = vi.fn();
  const fetch = vi.fn().mockResolvedValue({ status: () => status });
  const abort = vi.fn();
  const fulfill = vi.fn();
  const readBody = vi.fn(() => body);
  const route = {
    request: () => ({ method: () => method, url: () => new URL(path, mockOrigin).href, postDataJSON: readBody }),
    continue: continueRequest,
    fetch,
    abort,
    fulfill,
  } as unknown as Route;
  return { route, continueRequest, fetch, abort, fulfill, readBody };
}

describe('E2E 安全门禁与无授权零业务写请求', () => {
  it('业务写请求分类覆盖所有非会话 /api/v1 变更，排除登录与注销', () => {
    const writes: Array<[string, string]> = [
      ['POST', '/api/v1/hosts'],
      ['POST', `/api/v1/hosts/${IDS.hostPending}/approve`],
      ['POST', `/api/v1/hosts/${IDS.hostPending}/certificates`],
      ['POST', `/api/v1/hosts/${IDS.hostOnline}/disable`],
      ['POST', '/api/v1/me/password'],
      ['POST', '/api/v1/discoveries'],
      ['POST', `/api/v1/candidates/${IDS.candReplica}/recheck`],
      ['POST', `/api/v1/candidates/${IDS.candReplica}/confirm`],
      ['POST', `/api/v1/clusters/${IDS.clusterA}/detach`],
      ['POST', '/api/v1/proxy-groups/43000000-0000-4000-8000-000000000001/detach'],
      ['POST', `/api/v1/instances/${IDS.instIsolated}/reconcile`],
      ['PUT', '/api/v1/roles/admin'],
      ['POST', '/api/v1/idcs'],
      ['PATCH', 'http://127.0.0.1:8080/api/v1/hosts/1'],
      ['DELETE', '/api/v1/hosts/1'],
      ['DELETE', '/api/v1/sessions'],
      ['POST', '/api/v1/sessions/current'],
    ];
    for (const [method, url] of writes) {
      expect(isBusinessWriteRequest(method, url), `${method} ${url}`).toBe(true);
    }
    for (const [method, url] of [
      ['GET', '/api/v1/hosts'],
      ['GET', '/api/v1/clusters'],
      ['POST', '/api/v1/sessions'],
      ['DELETE', '/api/v1/sessions/current'],
      ['POST', 'https://example.invalid/hooks'],
      ['POST', '/api/v10/hosts'],
      ['POST', '/healthz'],
      ['OPTIONS', '/api/v1/hosts'],
    ] as Array<[string, string]>) {
      expect(isBusinessWriteRequest(method, url), `${method} ${url}`).toBe(false);
    }
  });

  it('未授权业务变更在 Playwright 路由层被拦截，且不会读取请求体或调用网络转发', async () => {
    for (const optIn of [false, true]) {
      const blocked: string[] = [];
      const guard = createWriteGuard(mockOrigin, optIn);
      const handle = writeRoute(guard, blocked);
      if (!optIn) expect(() => guard.allowPost('/api/v1/hosts')).toThrow('E2E_ALLOW_MUTATION=true');
      const paths = [
        '/api/v1/hosts?token=opaque',
        '/api/v1/me/password',
        '/api/v1/discoveries',
        `/api/v1/candidates/${IDS.candReplica}/recheck`,
        `/api/v1/candidates/${IDS.candReplica}/confirm`,
        `/api/v1/clusters/${IDS.clusterA}/detach`,
        `/api/v1/instances/${IDS.instIsolated}/reconcile`,
      ];
      for (const path of paths) {
        const request = interceptedRequest('POST', path);
        await handle(request.route);
        expect(request.abort).toHaveBeenCalledOnce();
        expect(request.continueRequest).not.toHaveBeenCalled();
        expect(request.fetch).not.toHaveBeenCalled();
        expect(request.readBody).not.toHaveBeenCalled();
      }
      expect(blocked).toEqual(paths.map((path) => `POST ${new URL(path, mockOrigin).pathname}`));
    }
  });

  it('显式放行仅转发同源隔离夹具，API 变更不跟随重定向', async () => {
    const blocked: string[] = [];
    const guard = createWriteGuard(mockOrigin, true);
    const path = '/api/v1/discoveries';
    guard.allowPost(path, (body) => Array.isArray(body.host_ids) &&
      body.host_ids.length === 1 && body.host_ids[0] === IDS.hostOnline);
    const handle = writeRoute(guard, blocked);
    const fixtureBody = { host_ids: [IDS.hostOnline] };
    for (const request of [
      interceptedRequest('POST', path, fixtureBody),
      interceptedRequest('POST', '/api/v1/sessions'),
      interceptedRequest('DELETE', '/api/v1/sessions/current'),
    ]) {
      await handle(request.route);
      expect(request.fetch).toHaveBeenCalledWith({ maxRedirects: 0 });
      expect(request.fulfill).toHaveBeenCalledOnce();
    }
    for (const request of [
      interceptedRequest('POST', path, { host_ids: [IDS.hostOnline, IDS.hostCross] }),
      interceptedRequest('POST', `http://127.0.0.1:8080${path}`, fixtureBody),
      interceptedRequest('POST', path, null),
      interceptedRequest('POST', `${path}?host_id=${IDS.hostCross}`, fixtureBody),
      interceptedRequest('PUT', path, fixtureBody),
    ]) {
      await handle(request.route);
      expect(request.fetch).not.toHaveBeenCalled();
      expect(request.abort).toHaveBeenCalledOnce();
    }
    const redirected = interceptedRequest('POST', path, fixtureBody, 307);
    await handle(redirected.route);
    expect(redirected.fetch).toHaveBeenCalledWith({ maxRedirects: 0 });
    expect(redirected.fulfill).not.toHaveBeenCalled();
    expect(redirected.abort).toHaveBeenCalledOnce();
  });

  it('只读角色动作矩阵不包含资源变更权限', () => {
    const mutationActions = [
      'host.manage',
      'host.approve',
      'host.cert.manage',
      'host.disable',
      'idc.manage',
      'roles.manage',
      'discovery.submit',
      'candidate.recheck',
      'candidate.confirm',
      'cluster.detach',
      'instance.reconcile',
    ];
    for (const action of mutationActions) {
      expect(CONTRACT_ROLE_ACTIONS.readonly, action).not.toContain(action);
    }
    for (const action of [
      'host.read',
      'idc.read',
      'discovery.read',
      'candidate.read',
      'cluster.read',
      'instance.read',
      'run.read',
    ]) {
      expect(CONTRACT_ROLE_ACTIONS.readonly).toContain(action);
    }
  });

  it('仅本地 MSW：只读账号遍历页面与操作入口不发出业务写请求', async () => {
    const { wrapper, router } = await mountApp({ user: 'readonly', route: '/hosts' });
    await waitForCondition(() => wrapper.find('[data-testid="hosts-table"]').exists());
    getMockState().requestLog.length = 0;

    expect(wrapper.find('[data-testid="host-register-open"]').exists()).toBe(false);
    expect(wrapper.findAll('[data-testid^="host-approve-"]').length).toBe(0);
    expect(wrapper.findAll('[data-testid^="host-cert-summary"]').length).toBeGreaterThan(0);
    expect(wrapper.findAll('[data-testid^="host-disable-"]').length).toBe(0);

    await router.push('/clusters');
    await flushAll(4);
    await waitForCondition(() => wrapper.find('[data-testid="cluster-table"]').exists());

    await router.push(`/clusters/${IDS.clusterA}`);
    await flushAll(4);
    await waitForCondition(() => wrapper.find('[data-testid="cluster-summary"]').exists());
    expect(wrapper.find('[data-testid="detach-open"]').attributes('disabled')).toBeDefined();
    expect(wrapper.findAll('[data-testid^="proxy-detach-"]').length).toBe(0);

    await router.push(`/clusters/${IDS.clusterConflict}`);
    await flushAll(4);
    await waitForCondition(() => wrapper.find('[data-testid="cluster-summary"]').exists());
    expect(wrapper.find('[data-testid="identity-conflict-banner"]').exists()).toBe(true);
    expect(wrapper.findAll('[data-testid^="reconcile-open-"]').length).toBe(0);

    await router.push(`/discoveries/${IDS.runDiscoveryDone}`);
    await flushAll(4);
    await waitForCondition(() => wrapper.find('[data-testid="candidates-panel"]').exists());
    expect(wrapper.find('[data-testid="start-panel"]').exists()).toBe(false);

    await router.push(`/candidates/${IDS.candReplica}`);
    await flushAll(4);
    await waitForCondition(() => wrapper.find('[data-testid="review-summary"]').exists());
    expect(wrapper.find('[data-testid="recheck-button"]').exists()).toBe(false);
    expect(wrapper.find('[data-testid="confirm-submit"]').attributes('disabled')).toBeDefined();

    const writes = getMockState().requestLog.filter((entry) =>
      isBusinessWriteRequest(entry.method, entry.url),
    );
    expect(writes).toEqual([]);
  });

  it('静态审计：写操作 E2E 在首次变更前要求 E2E_ALLOW_MUTATION 与显式隔离夹具，关键场景无静默绕过', () => {
    const specs = specSources();
    for (const [file, source] of Object.entries(specs)) {
      expect(source, file).toContain("from './helpers'");
      expect(source, file).not.toContain("from '@playwright/test'");
      expect(source, file).not.toMatch(/if\s*\([^)]*\.count\(\)/);
      expect(source, file).not.toMatch(/if\s*\([^)]*isEnabled\(\)/);
      expect(source, file).not.toContain('process.env.E2E_ALLOW_MUTATION');
    }

    const mutationMarkers = [
      "host-register-open').click()",
      'start-discovery-button',
      'standalone-declare',
      'confirm-name',
      'change-password-submit',
      'dialog-cancel',
      'allowPost(',
    ];
    for (const [file, source] of Object.entries(specs)) {
      for (const block of testBlocks(source)) {
        const hit = mutationMarkers.filter((marker) => block.includes(marker));
        if (hit.length === 0) continue;
        const guardAt = block.indexOf('test.skip(!mutationEnabled, MUTATION_SKIP_REASON)');
        expect(guardAt, `${file} 写操作块缺少 E2E_ALLOW_MUTATION 门禁`).toBeGreaterThanOrEqual(0);
        const fixtureAt = block.indexOf('requireEnv(');
        expect(fixtureAt, `${file} 写操作块缺少显式隔离夹具`).toBeGreaterThan(guardAt);
        for (const marker of hit) {
          expect(guardAt, `${file} ${marker} 前须检查 E2E_ALLOW_MUTATION`).toBeLessThan(
            block.indexOf(marker),
          );
          expect(fixtureAt, `${file} ${marker} 前须声明隔离夹具`).toBeLessThan(
            block.indexOf(marker),
          );
        }
      }
    }

    const fe02 = specs['fe02.spec.ts']!;
    expect(fe02).toContain("requireEnv('E2E_MUST_CHANGE_USERNAME')");
    expect(fe02).toContain("requireEnv('E2E_MUST_CHANGE_PASSWORD')");
    expect(fe02).toContain("requireEnv('E2E_MUST_CHANGE_NEW_PASSWORD')");
    expect(fe02).toContain('trackBusinessWrites(page)');
    expect(fe02).toContain('logout(page)');
    expect(fe02).toContain("page.goto('/hosts')");
    expect(fe02.indexOf("test.skip(!mutationEnabled, MUTATION_SKIP_REASON)")).toBeLessThan(
      fe02.indexOf("requireEnv('E2E_MUST_CHANGE_USERNAME')"),
    );
    expect(fe02.indexOf("requireEnv('E2E_MUST_CHANGE_USERNAME')")).toBeLessThan(
      fe02.indexOf("fillSecret(page, 'current-password'"),
    );

    const fe03 = specs['fe03.spec.ts']!;
    const fe03Guard = fe03.indexOf('test.skip(!mutationEnabled, MUTATION_SKIP_REASON)');
    expect(fe03Guard).toBeGreaterThanOrEqual(0);
    expect(fe03Guard).toBeLessThan(fe03.indexOf("getByTestId('host-register-open')"));
    expect(fe03Guard).toBeLessThan(fe03.indexOf("getByTestId('dialog-confirm')"));
    expect(fe03).toContain("requireEnv('E2E_IDC_ID')");
    expect(fe03).toContain("requireEnv('E2E_HOST_NAME_PREFIX')");
    expect(fe03).toContain('body.rack_id === undefined');
    expect(fe03.indexOf("requireEnv('E2E_IDC_ID')")).toBeLessThan(
      fe03.indexOf("getByTestId('host-register-open')"),
    );
    expect(fe03).toContain("selectOption(idcId)");
    expect(fe03).toContain("toHaveValue('')");
    expect(fe03).not.toMatch(/if\s*\(\s*idcId/);
    expect(fe03).not.toContain('if (process.env.E2E_ALLOW_MUTATION');

    const fe04 = specs['fe04.spec.ts']!;
    expect(fe04).toContain("requireEnv('E2E_UNKNOWN_RUN_ID')");
    expect(fe04).toContain("toContainText('结果未知')");
    expect(fe04).toContain("getByTestId('needs-review-banner')");
    expect(fe04).not.toContain('state.includes');

    const fe05 = specs['fe05.spec.ts']!;
    expect(fe05.indexOf('test.skip(!mutationEnabled, MUTATION_SKIP_REASON)')).toBeLessThan(
      fe05.indexOf("getByTestId('start-discovery-button')"),
    );
    expect(fe05.indexOf("requireEnv('E2E_HOST_ID')")).toBeLessThan(
      fe05.indexOf("getByTestId('start-discovery-button')"),
    );
    expect(fe05).toContain('trackBusinessWrites(page)');

    const fe06 = specs['fe06.spec.ts']!;
    expect(fe06).toContain("requireEnv('E2E_EXPIRED_CANDIDATE_ID')");
    expect(fe06).toContain("toContainText('复核已过期')");
    expect(fe06).toContain("getByTestId('expired-banner')");
    expect(fe06).toContain("requireEnv('E2E_STANDALONE_CANDIDATE_ID')");
    expect(fe06).toContain("requireEnv('E2E_STANDALONE_CLUSTER_NAME_PREFIX')");
    expect(fe06).toContain("requireEnv('E2E_DETACHABLE_CLUSTER_ID')");
    expect(fe06).not.toContain('if (await page.getByTestId');
    expect(fe06).not.toContain('.count())');

    const fe07 = specs['fe07.spec.ts']!;
    expect(fe07).toContain("requireEnv('E2E_CONFLICT_CLUSTER_ID')");
    expect(fe07).toContain("getByTestId('identity-conflict-banner')");
    expect(fe07).toContain('toBeDisabled()');
    expect(fe07).not.toContain("identity-conflict-banner').count()");

    const helpers = read('tests/e2e/helpers.ts');
    expect(helpers).not.toContain("?? 'admin'");
    expect(helpers).not.toContain("?? ''");
    expect(helpers).toContain('cleanupSession');
    expect(helpers).toContain('clearCredentialFields');
    expect(helpers).toContain('fillSecret');
    expect(helpers).toContain('trackBusinessWrites');
    expect(helpers).toContain('E2E_USERNAME');
    expect(helpers).toContain('E2E_PASSWORD');

    const config = read('playwright.config.ts');
    expect(config).toContain("trace: 'off'");
    expect(config).toContain("screenshot: 'off'");
    expect(config).toContain("video: 'off'");
    expect(config).toContain("serviceWorkers: 'block'");

    const hostRegisterDialog = read('src/features/hosts/HostRegisterDialog.vue');
    expect(hostRegisterDialog).not.toContain('props.idcs[0]');
    expect(hostRegisterDialog).toContain('请选择 IDC');
  });
});
