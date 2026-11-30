import { defineConfig } from '@playwright/test'

export default defineConfig({
  testDir: './e2e',
  outputDir: '../output/playwright/parameter-editor',
  workers: 1,
  timeout: 90_000,
  use: {
    baseURL: process.env.RULEHUB_E2E_BASE_URL,
    channel: process.env.RULEHUB_E2E_BROWSER_CHANNEL,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
})
