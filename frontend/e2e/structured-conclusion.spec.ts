import { randomUUID } from 'node:crypto'
import { expect, test } from '@playwright/test'

test('分析单元保留数据预览，主题预览展示带结构与样式的结论', async ({ page, baseURL }) => {
  const fixture = JSON.parse(process.env.RULEHUB_E2E_DATA!) as {
    tenantId: string; tableId: string; fields: Record<string, string>
  }
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const base = '/api/v1/admin/records/' + fixture.tenantId
  const { data: { csrfToken } } = await (await page.request.get('/api/v1/admin/session')).json()
  async function admin(method: string, path: string, data?: object) {
    const response = await page.request.fetch(base + path, {
      method, data, headers: { Origin: baseURL!, 'X-CSRF-Token': csrfToken, 'Idempotency-Key': randomUUID() },
    })
    const result = await response.json()
    expect(response.ok(), JSON.stringify(result.error)).toBe(true)
    return result.data
  }
  const table = (await admin('GET', '/result-tables')).items.find(
    (item: { tableId: string }) => item.tableId === fixture.tableId)
  const unit = await admin('POST', '/scenes', { config: {
    name: '分析单元数据预览', datasets: [{ datasetId: 'stock', name: '样本', tableId: fixture.tableId, sourceId: table.sourceId }],
  } })
  await admin('POST', '/scenes/' + unit.code + '/publish',
    { draftRevision: unit.draftRevision, expectedCurrentVersion: null, changeNote: '分析单元数据预览验收' })
  const unitPreview = page.waitForResponse(response =>
    new URL(response.url()).pathname.endsWith('/scenes/' + unit.code + '/preview') && response.request().method() === 'POST')
  await page.goto('/records/' + fixture.tenantId + '/scenes/' + unit.code + '?tab=scope')
  const sample = await unitPreview
  expect(sample.ok()).toBe(true)
  const { data } = await sample.json()
  expect(data.rows.length).toBeGreaterThan(0)
  await expect(page.getByRole('table').first()).toBeVisible()

  const topic = await admin('POST', '/topics', { config: {
    name: '分析主题结论预览', sections: [{ sectionCode: 'inventory', title: '库存明细', sceneCode: unit.code, sceneVersion: 0, followCurrent: true }],
  } })
  const dataMarker = '旧版独立数据显示标记'
  await page.route('**/topics/' + topic.code + '/effect-preview', route => route.fulfill({ json: { data: {
    preview: null, notices: [],
    otherData: [{ name: dataMarker, columns: [{ field: 'id', label: '流水' }], rows: [{ data: { id: '旧版明细' } }] }],
    topicConclusion: {
      title: '库存核对', sections: [{ heading: '核对结果', layout: 'table', columns: ['发现'], rows: [['库存差额需要复核']] },
        { heading: '', layout: 'paragraphs', items: ['华东库存正常'] }],
      styledText: { '/sections/0/rows/0/0': [{ text: '库存差额需要复核', tone: 'warning' }] },
      missingLines: [
        { line: 2, text: '—国内：{产业}-{X}%', reason: 'no_match', detail: '按「收入同比 < 0」查询，没有命中的行' },
        { line: 3, text: '—海外：{区域}增量{X}', reason: 'unexplained' },
      ],
    },
  } } }))
  await page.goto('/workspaces/' + fixture.tenantId + '/topics/' + topic.code + '')
  // 主题只在点击后生成，打开页面不会自动预览。
  await page.getByRole('button', { name: '生成预览', exact: true }).click()
  const conclusions = page.getByRole('region', { name: '分析结论', exact: true })
  await expect(conclusions.getByRole('cell', { name: '库存差额需要复核' })).toBeVisible()
  // 固定骨架中没有写出的行在结论下方提示作者，区分未命中与漏写。
  await expect(conclusions.getByText('设计思路要求的输出有 2 行没有写入结论')).toBeVisible()
  await expect(conclusions.getByRole('listitem').filter({ hasText: '第 2 行' })).toContainText('本次未命中')
  await expect(conclusions.getByRole('listitem').filter({ hasText: '第 3 行' })).toContainText('漏写')
  // 没有标题的板块只显示正文，不留空标题。
  await expect(conclusions.getByText('华东库存正常')).toBeVisible()
  await expect(conclusions.locator('.topic-conclusion-unit h4')).toHaveCount(1)
  await expect(page.getByRole('button', { name: '处理后数据', exact: true })).toHaveCount(0)
  await expect(page.getByText(dataMarker)).toHaveCount(0)
  // 对外输出已移到数据服务的 Release 管理。
  await expect(page.getByRole('heading', { name: '对外输出', exact: true })).toHaveCount(0)
})
