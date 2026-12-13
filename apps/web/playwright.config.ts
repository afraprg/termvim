import { defineConfig, devices } from '@playwright/test';

/**
 * End-to-end tests against a real termvimd (see e2e/harness.ts). Build first:
 *   (cd core && go build -o ../build/termvimd ./cmd/termvimd && go build -o ../build/termvimctl ./cmd/termvimctl)
 *   (cd apps/web && npm run build)
 * Uses the installed Google Chrome, so no browser download is needed.
 */
export default defineConfig({
  testDir: './e2e',
  timeout: 30_000,
  workers: 1,
  reporter: [['list']],
  use: { channel: 'chrome', trace: 'retain-on-failure' },
  projects: [
    { name: 'desktop', use: { ...devices['Desktop Chrome'], channel: 'chrome' } },
    { name: 'mobile', use: { ...devices['Pixel 7'], channel: 'chrome' } },
  ],
});
