import { spawnSync } from 'node:child_process';
import { createRequire } from 'node:module';

const [manifest, ...extra] = process.argv.slice(2);
if (!manifest || extra.length || !process.env.E2E_BASE_URL?.trim()) {
  console.error('用法：先设置回环地址 E2E_BASE_URL，再执行 npm run e2e:isolated -- <夹具清单.json.local>');
  process.exit(1);
}

const require = createRequire(import.meta.url);
const result = spawnSync(process.execPath, [require.resolve('@playwright/test/cli'), 'test'], {
  env: { ...process.env, E2E_FIXTURE_MANIFEST: manifest, DEBUG: '', PWDEBUG: '' },
  stdio: 'inherit',
});
process.exit(result.status ?? 1);
