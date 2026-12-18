import path from 'node:path';
import { defineConfig } from '@playwright/test';

const channel = process.env.DENV_PLAYWRIGHT_CHANNEL || 'chrome';
const executablePath = process.env.DENV_PLAYWRIGHT_EXECUTABLE || undefined;
const baseURL = process.env.DENV_PWA_URL || 'http://127.0.0.1:4173';
const outputDir = path.resolve(import.meta.dir, '.e2e-tmp', 'playwright', 'test-results');
const reportDir = path.resolve(import.meta.dir, '.e2e-tmp', 'playwright', 'report');

export default defineConfig({
  testDir: './tests',
  timeout: 30_000,
  retries: 0,
  workers: 1,
  outputDir,
  reporter: [['html', { outputFolder: reportDir, open: 'never' }], ['list']],
  use: {
    baseURL,
    headless: true,
    channel: executablePath ? undefined : channel,
    launchOptions: executablePath ? { executablePath } : undefined,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
  projects: [
    {
      name: 'chromium-desktop',
      use: {
        viewport: { width: 1440, height: 900 },
        channel: executablePath ? undefined : channel,
        launchOptions: executablePath ? { executablePath } : undefined,
      },
    },
  ],
});
