import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

/** 登录本机测试账号，返回建立与清理临时资源的方法。只清理本测试成功创建的资源。 */
async function localContext(page: Page, baseURL?: string) {
  if (!baseURL || !['localhost', '127.0.0.1'].includes(new URL(baseURL).hostname)) throw new Error('请指定本机验收实例')
  const login = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  const { data: { contentScope, csrfToken } } = await login.json()
  const root = '/records/' + contentScope
  const api = '/api/v1/admin' + root
  const headers = { Origin: baseURL, 'X-CSRF-Token': csrfToken }
  const created: string[] = []
  async function create(kind: string, config: object) {
    const code = 'rulehub_check_' + randomUUID().slice(0, 12)
    const response = await page.request.post(api + '/' + kind, { headers, data: { code, config } })
    expect(response.status(), await response.text()).toBe(201)
    created.unshift(api + '/' + kind + '/' + code)
    return code
  }
  async function cleanup() {
    for (const url of created) expect.soft((await page.request.delete(url, { headers })).status()).toBe(200)
  }
  return { root, api, create, cleanup }
}

/** 真实触发：指定的唯一键有重复，编排前即失败，页面须写明数据集、重复的行、错误码与请求 ID。 */
test('分析单元编排失败时显示完整原因', async ({ page, baseURL }, info) => {
  const { root, api, create, cleanup } = await localContext(page, baseURL)
  const pilot = (await (await page.request.get(api + '/scenes/rulehub_v3_cross/versions/1')).json()).data.config
  try {
    const tables = (await (await page.request.get(api + '/result-tables')).json()).data.items
    // 验收数据集的 scenario 列有重复取值，用它作唯一键必然被拒绝。
    const dataset = pilot.datasets[0]
    const table = tables.find((item: { tableId: string }) => item.tableId === dataset.tableId)
    const field = table.fields.find((f: { columnName: string }) => f.columnName === 'scenario').fieldId
    const code = await create('scenes', {
      name: '失败原因检查', datasets: [{ ...dataset, uniqueKey: [field] }],
      agentLogicRules: [{ ruleId: 'r1', name: '汇总', instruction: '统计记录数', enabled: true }],
    })
    await page.goto(root + '/scenes/' + code + '?tab=rules')
    await page.getByRole('button', { name: /^(开始编排|重新编排)$/ }).first().click()
    await expect(page.getByText(/原因：.*唯一键.*重复/).first()).toBeVisible({ timeout: 60000 })
    await expect(page.getByText(/错误码 INVALID_\w+.*请求 ID req-/).first()).toBeVisible()
    await page.screenshot({ path: info.outputPath('unit-failure.png'), fullPage: true })
  } finally {
    await cleanup()
  }
})

/** 替换接口响应，核对各类失败都显示后端原因；INTERNAL_ERROR 等笼统说明补充排查方式。 */
test('主题预览失败时显示单元、原因、错误码与请求 ID', async ({ page, baseURL }, info) => {
  const { root, create, cleanup } = await localContext(page, baseURL)
  try {
    const code = await create('topics', { name: '失败原因检查', executionMode: 'deep', outputs: { conclusions: false },
      sections: [{ sectionCode: 'rulehub_v3_cross', sceneCode: 'rulehub_v3_cross', sceneVersion: 0, followCurrent: true, title: '跨源住院日' }] })
    let failure: object = {}
    await page.route('**/effect-preview', route => route.request().method() === 'POST'
      ? route.fulfill({ contentType: 'application/x-ndjson', body: [
        { type: 'data', data: { stage: 'executing', step: 'read', message: '正在读取', timestamp: new Date().toISOString() } }, failure,
      ].map(line => JSON.stringify(line) + '\n').join('') }) : route.continue())
    await page.goto(root + '/topics/' + code + '?tab=sections')
    const preview = page.getByRole('complementary', { name: '效果预览' })
    for (const [status, errorCode, message, shown] of [
      [504, 'SOURCE_TIMEOUT', '数据集「经营明细」：读取数据超时', '原因：数据集「经营明细」：读取数据超时'],
      [422, 'PLAN_VERIFICATION_FAILED', '算子链路执行失败：第 2 个结果集第 3 步「关联」失败', '原因：算子链路执行失败：第 2 个结果集第 3 步「关联」失败'],
      [403, 'FORBIDDEN', '当前授权不允许此操作', '原因：当前授权不允许此操作'],
      [500, 'INTERNAL_ERROR', '暂时无法完成操作', '原因：平台处理时发生内部错误'],
      [502, 'SOME_NEW_CODE', '新增的错误说明', '原因：新增的错误说明'],
    ] as const) {
      failure = { type: 'error', status, requestId: 'req-check', error: { code: errorCode, message, details: { sectionCode: 'rulehub_v3_cross', sectionTitle: '跨源住院日' } } }
      await preview.getByRole('button', { name: /(生成预览|按检索条件预览)$/ }).first().click()
      await expect(preview.getByText(shown)).toBeVisible()
      await expect(preview.getByText('分析单元「跨源住院日」未能完成')).toBeVisible()
      await expect(preview.getByText(`错误码 ${errorCode} · 请求 ID req-check`)).toBeVisible()
    }
    await page.screenshot({ path: info.outputPath('topic-failure.png'), fullPage: true })
  } finally {
    await cleanup()
  }
})
