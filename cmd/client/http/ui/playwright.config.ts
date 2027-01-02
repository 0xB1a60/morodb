import { defineConfig } from '@playwright/test';

export default defineConfig({
  testDir: 'tests',
  globalSetup: './tests/setup.ts',
  fullyParallel: true,
  reporter: [['list'], ['html', { open: 'never' }]],
  use: {
    baseURL: 'http://127.0.0.1:18080',
    channel: 'chrome', // the installed one, so no browser is downloaded
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
});
