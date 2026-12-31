import { defineConfig, devices } from '@playwright/test';

const ci = Boolean(process.env.CI);

export default defineConfig({
  testDir: './e2e',
  globalSetup: './e2e/global-setup.ts',
  // Each test owns a disposable Bonnyread deployment on random loopback ports.
  fullyParallel: true,
  workers: ci ? 2 : undefined,
  forbidOnly: ci,
  retries: 0,
  timeout: 150_000,
  expect: { timeout: 20_000 },
  outputDir: './test-results',
  reporter: ci ? [['list'], ['html', { open: 'never', outputFolder: './playwright-report' }]] : 'list',
  use: {
    ...devices['Desktop Chrome'],
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
    video: 'off',
    serviceWorkers: 'block',
    // Same override as `npm run smoke`: use an installed Chromium instead of Playwright's download.
    launchOptions: { executablePath: process.env.CHROMIUM_EXECUTABLE || undefined }
  },
  projects: [
    { name: 'chromium' },
    ...(process.env.BONNYREAD_E2E_WEBKIT ? [{
      name: 'webkit',
      testMatch: 'auth.spec.ts',
      grep: /Owner bootstrap shows sign-in/,
      use: { ...devices['Desktop Safari'], launchOptions: {} }
    }] : [])
  ]
});
