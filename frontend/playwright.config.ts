import { defineConfig } from '@playwright/test'

const baseURL = process.env.RULEHUB_E2E_BASE_URL

export default defineConfig({
  testDir: './e2e',
  outputDir: '../output/playwright/parameter-editor',
  workers: 1,
  timeout: 90_000,
  // 自动保存每 3 秒一次，多个用例并行时写入更慢，默认的 5 秒不足以等到「已保存」。
  expect: { timeout: 15_000 },
  use: {
    baseURL,
    // 编辑页默认只显示编辑区。多数案例同时操作编辑区与预览，这里预先选好「并排」；默认视图由 interface.spec.ts 验证。
    storageState: baseURL ? { cookies: [], origins: [{ origin: new URL(baseURL).origin,
      localStorage: [{ name: 'rulehub.editor-view', value: 'split' }] }] } : undefined,
    channel: process.env.RULEHUB_E2E_BROWSER_CHANNEL,
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
})
