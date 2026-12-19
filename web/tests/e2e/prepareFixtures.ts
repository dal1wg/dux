import { readFile } from 'node:fs/promises';
import { request, type APIResponse } from '@playwright/test';
import { isRecord, isSession } from '../../src/api/validation';
import { loopbackBaseURL, resolveFixtures, type FixtureReader } from './fixtureManifest';

async function responseData(response: APIResponse, label: string): Promise<Record<string, unknown>> {
  if (!response.ok()) throw new Error(`${label} 预检返回 HTTP ${response.status()}`);
  const envelope: unknown = await response.json().catch(() => null);
  if (!isRecord(envelope) || !isRecord(envelope.data) || typeof envelope.request_id !== 'string') {
    throw new Error(`${label} 未返回 API 契约信封`);
  }
  return envelope.data;
}

export default async function prepareFixtures() {
  const manifestPath = process.env.E2E_FIXTURE_MANIFEST;
  if (!manifestPath) return;
  const baseURL = loopbackBaseURL(process.env.E2E_BASE_URL);
  const username = process.env.E2E_USERNAME?.trim();
  const password = process.env.E2E_PASSWORD;
  const readonly = process.env.E2E_READONLY_USERNAME?.trim();
  if (!username || !password || !readonly || readonly === username || !process.env.E2E_READONLY_PASSWORD) {
    throw new Error('请在环境变量中提供独立的管理员和只读账号凭据');
  }
  const allowMutation = process.env.E2E_ALLOW_MUTATION === 'true';
  if (allowMutation && (!process.env.E2E_MUST_CHANGE_USERNAME?.trim() ||
    !process.env.E2E_MUST_CHANGE_PASSWORD || !process.env.E2E_MUST_CHANGE_NEW_PASSWORD)) {
    throw new Error('启用写入时必须提供专用首次改密账号和新旧密码');
  }
  const manifest: unknown = JSON.parse(await readFile(manifestPath, 'utf8'));
  const context = await request.newContext({ baseURL, timeout: 10000 });
  let csrfToken: string | undefined;
  try {
    const login = await context.post('/api/v1/sessions', {
      data: { username, password }, maxRedirects: 0,
    }).catch(() => { throw new Error('隔离环境登录预检连接失败'); });
    const session = await responseData(login, '/sessions');
    if (typeof session.csrf_token === 'string') csrfToken = session.csrf_token;
    const user = session.user;
    if (!isSession(session) || !isRecord(user) || user.role !== 'admin' || user.must_change_password !== false ||
      !isRecord(session.features) || session.features.discovery !== true) {
      throw new Error('预检要求已完成首次改密、已启用发现的隔离管理员账号');
    }
    const read: FixtureReader = async <Data>(path: string, params?: Record<string, string>) => {
      const response = await context.get(`/api/v1${path}`, { params, maxRedirects: 0 })
        .catch(() => { throw new Error(`${path} 只读预检连接失败`); });
      return await responseData(response, path) as Data;
    };
    Object.assign(process.env, await resolveFixtures(manifest, read, allowMutation));
  } finally {
    try {
      if (csrfToken) {
        const revoked = await context.delete('/api/v1/sessions/current', {
          headers: { 'X-CSRF-Token': csrfToken }, maxRedirects: 0,
        }).catch(() => null);
        if (!revoked || (!revoked.ok() && revoked.status() !== 401)) {
          throw new Error('预检无法确认隔离账号会话已注销');
        }
      }
    } finally {
      await context.dispose();
    }
  }
}
