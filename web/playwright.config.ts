import { defineConfig } from '@playwright/test';

// Real-API end-to-end tests (FE-01..FE-07). Pending backend integration:
// run with E2E_BASE_URL pointed at a real isolated environment and explicit
// E2E_* fixtures. Write scenarios additionally require E2E_ALLOW_MUTATION=true.
// Without E2E_BASE_URL the specs are skipped, never silently treated as passed evidence.
//
// Trace/screenshots/video are intentionally disabled for all runs: login,
// first password change and isolated fixtures involve credentials, and
// retaining browser artifacts could copy secrets into failure reports.
export default defineConfig({
  testDir: './tests/e2e',
  globalSetup: './tests/e2e/prepareFixtures.ts',
  timeout: 60_000,
  retries: 0,
  fullyParallel: false,
  use: {
    baseURL: process.env.E2E_BASE_URL?.trim() || undefined,
    serviceWorkers: 'block',
    trace: 'off',
    screenshot: 'off',
    video: 'off',
    locale: 'zh-CN',
    timezoneId: 'UTC',
  },
  reporter: [['list']],
});
