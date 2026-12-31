import { randomUUID } from 'node:crypto'
import { expect, test, type APIRequestContext, type Page, type Response } from '@playwright/test'
import { addRuleDraft } from './ruleDrafts'

const sceneName = '统一参数混合类型回归'
const sectionCode = 'events'
type AssetSpec = {
  code: string; name: string; type: string; fields: string[]; operator?: string; mappings?: [string, string][]
}
const preferredLabels: [string, string][] = [['East, Inc.', 'preferred'], ['EAST', 'preferred']]
const assetSpecs: AssetSpec[] = [
  { code: 'operation_day', name: '经营日期', type: 'date', fields: ['day_value', 'display_day'] },
  { code: 'event_day', name: '发生日期', type: 'date', fields: ['event_at'] },
  { code: 'operation_time', name: '发生时间', type: 'timestamp', fields: ['event_at', 'alternate_event_at'] },
  { code: 'local_event_time', name: '时间文本', type: 'string', fields: ['event_at'] },
  { code: 'exact_label', name: '原值标签', type: 'string', fields: ['label'] },
  { code: 'label_code', name: '映射标签', type: 'string', fields: ['label'], mappings: [...preferredLabels, ['east', 'WEST']] },
  { code: 'selected_labels', name: '多选原值标签', type: 'string', fields: ['label'], operator: 'in' },
  { code: 'excluded_label_codes', name: '多选排除映射标签', type: 'string', fields: ['label'], operator: 'notIn',
    mappings: [...preferredLabels, ['WEST', 'west']] },
  { code: 'lookup_choice', name: '全部留空的映射', type: 'string', fields: ['lookup_code'], mappings: [] },
  { code: 'min_amount', name: '最低金额', type: 'decimal', fields: ['amount'], operator: 'gte' },
  { code: 'enabled', name: '启用状态', type: 'boolean', fields: ['active', 'active_flag'] },
]
type Asset = AssetSpec & { id: string }
type Fixture = { tenantId: string; tableId: string; fields: Record<string, string> }
type Draft = { code: string; draftRevision: number }
type Row = { id: number; display_day: string }

function fieldRow(page: Page, fieldRowIndex: number) {
  return page.getByRole('group', { name: `浏览器验收事件 可控字段 ${fieldRowIndex + 1}`, exact: true })
}

function panel(page: Page, fieldRowIndex: number, asset: Asset) {
  return fieldRow(page, fieldRowIndex).getByRole('group', { name: `${asset.name}（${asset.code}）`, exact: true })
}

async function checkBinding(page: Page, fieldRowIndex: number, asset: Asset, fieldNameKey: string, fieldId: string) {
  await expect(fieldRow(page, fieldRowIndex).getByRole('combobox', { name: `浏览器验收事件 可控字段 ${fieldRowIndex + 1}`, exact: true })).toHaveValue(fieldId)
  const binding = panel(page, fieldRowIndex, asset)
  const source = binding.getByRole('combobox', { name: '值来源', exact: true })
  await expect(source).toHaveValue(asset.mappings ? 'valueMap' : 'raw')
  const textToText = asset.type === 'string' && fieldNameKey !== 'event_at'
  if (textToText) {
    await expect(source).toBeEnabled()
    await expect(source.locator('option')).toHaveText(['原值', '按值映射'])
  } else {
    await expect(source).toBeDisabled()
    await expect(source.locator('option')).toHaveText(['原值'])
  }
  const comparison = binding.getByRole('combobox', { name: '比较方式', exact: true })
  await expect(comparison).toHaveValue(asset.operator ?? 'eq')
  if (textToText) await expect(comparison.locator('option')).toHaveText(['等于', '不等于', '属于清单（多选）', '不属于清单（多选）'])
}

function adminClient(request: APIRequestContext, origin: string, csrf: string, tenantId: string) {
  const base = `/api/v1/admin/records/${tenantId}`
  return async <T>(method: string, path: string, data: object, status = 200, key?: string): Promise<T> => {
    const response = await request.fetch(base + path, {
      method, data,
      headers: { Origin: origin, 'X-CSRF-Token': csrf, ...(key && { 'Idempotency-Key': key }) },
    })
    const result = await response.json()
    expect(response.status(), `${method} ${path}: ${JSON.stringify(result.error ?? {})}`).toBe(status)
    return result.data
  }
}

const generate = (page: Page) => page.getByRole('button', { name: /^((生成|重新生成)预览|按检索条件预览)$/ }).first()

/** 主题只在点击后生成。以固定结论代替模型，返回实际送出的请求，用于核对参数与预览身份。 */
async function mockTopicPreview(page: Page) {
  await page.route('**/topics/**/effect-preview', route => route.request().method() !== 'POST' ? route.fallback()
    : route.fulfill({ json: { data: { preview: null, notices: [], topicConclusion: { title: '参数核对', sections: [] } } } }))
}

/** 真实生成的结果分段返回，页面读完后浏览器不再保留正文，因此由测试代为请求并留存。返回读取正文的方法。 */
async function captureTopicPreview(page: Page) {
  let body = ''
  await page.route('**/topics/**/effect-preview', async route => {
    if (route.request().method() !== 'POST') return route.fallback()
    const response = await route.fetch({ timeout: 300_000 })
    body = await response.text()
    await route.fulfill({ response, body })
  })
  return () => body
}

async function topicPreviewPayload(response: Response, body?: string) {
  if (!response.headers()['content-type']?.startsWith('application/x-ndjson')) return response.json()
  const messages = (body ?? await response.text()).split('\n').filter(line => line.trim()).map(line => JSON.parse(line))
  const final = messages.at(-1)
  expect(final?.type, JSON.stringify(final?.error ?? {})).toBe('complete')
  return final
}

test('统一参数经配置、保存、刷新和发布后按类型筛选', async ({ page, browser, baseURL }) => {
  const fixtureData = process.env.RULEHUB_E2E_DATA
  if (!baseURL || !fixtureData) throw new Error('先运行 scripts/browser_fixture.py --prepare，将输出写入 RULEHUB_E2E_DATA')
  // 包含一次真实的主题生成与一次单元编排，会调用配置的模型。
  test.setTimeout(600_000)
  const fixture = JSON.parse(fixtureData) as Fixture
  const scenesPath = `/workspaces/${fixture.tenantId}/scenes`
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const session = await page.request.get('/api/v1/admin/session')
  expect(session.ok()).toBe(true)
  const { data: { csrfToken } } = await session.json()
  const admin = adminClient(page.request, baseURL, csrfToken, fixture.tenantId)

  await test.step('管理员可打开各管理页面，普通用户只管理自己的内容', async () => {
    expect((await page.request.get('/api/v1/admin/tenants')).status()).toBe(404)
    for (const [path, heading] of [['/api-keys', 'API Key 管理'], ['/versions', '版本记录'], ['/members', '成员管理'], ['/logs', '操作日志']]) {
      await page.goto(path)
      await expect(page.getByRole('heading', { name: heading, exact: true })).toBeVisible()
      await expect(page.getByRole('complementary', { name: '主导航' }).locator('[aria-current="page"]')).toHaveCount(1)
    }
    await page.getByRole('button', { name: '审计日志', exact: true }).click()
    await expect(page.getByRole('heading', { name: '审计记录', exact: true })).toBeVisible()

    const adminTopic = '待移交主题'
    const privateTopic = '普通用户自己的主题'
    await admin<Draft>('POST', '/topics', { code: 'ownership_admin', config: { name: adminTopic, sections: [] } }, 201)
    const member = await browser.newContext({ baseURL })
    try {
      const memberPage = await member.newPage()
      await memberPage.goto('/api/v1/admin/auth/login?account=secondary&returnTo=%2F')
      const login = await memberPage.request.get('/api/v1/admin/session')
      const { data: memberSession } = await login.json()
      expect(memberSession.user.role).toBe('user')
      expect(memberSession.contentScope).toBe(fixture.tenantId)
      const memberAPI = adminClient(memberPage.request, baseURL, memberSession.csrfToken, fixture.tenantId)
      await memberAPI<Draft>('POST', '/topics', { code: 'ownership_member', config: { name: privateTopic, sections: [] } }, 201)
      await memberPage.goto('/topics')
      await expect(memberPage.getByRole('link', { name: privateTopic, exact: true })).toBeVisible()
      await expect(memberPage.getByRole('link', { name: adminTopic, exact: true })).toHaveCount(0)
      await memberAPI('PUT', '/topics/ownership_admin/draft', { draftRevision: 1, config: { name: '越权更改', sections: [] } }, 404)
      await memberAPI('PUT', '/owners/topics/ownership_member', { ownerId: 'user_support_a' }, 403)
      const asset = await memberAPI<{ parameterId: string; ownerId: string }>('POST', '/parameter-assets', {
        code: 'ownership_parameter', name: '普通用户参数', type: 'string',
      }, 201)
      expect(asset.ownerId).toBe(memberSession.user.userId)
      // 只有已开通的接口基址才能登记，沿用现有接口数据源的基址。
      const { items: sources } = await admin<{ items: { connectorType: string; baseUrl?: string }[] }>('GET', '/sources', {})
      const approved = sources.find(item => item.connectorType === 'api' && item.baseUrl)
      const source = await memberAPI<{ sourceId: string; ownerId: string }>('POST', '/sources', {
        name: '普通用户数据源', connectorType: 'api', baseUrl: approved!.baseUrl, authType: 'none',
      }, 201)
      expect(source.ownerId).toBe(memberSession.user.userId)
      await memberAPI('PATCH', '/sources/' + source.sourceId, { name: '普通用户已编辑数据源' })
      await memberAPI('PUT', '/parameter-assets/' + asset.parameterId, { name: '普通用户已编辑参数' })
      await memberAPI('DELETE', '/sources/' + source.sourceId, {})

      await memberPage.goto('/platform')
      // 普通用户只有版本记录，看不到成员、日志与 API Key 管理。
      await expect(memberPage.getByRole('heading', { name: '版本记录', exact: true })).toBeVisible()
      await memberPage.goto('/members')
      await expect(memberPage.getByText('当前账号没有此页面的访问权限。')).toBeVisible()

      await page.goto('/topics')
      await expect(page.getByRole('link', { name: privateTopic, exact: true })).toBeVisible()
      await page.getByRole('link', { name: adminTopic, exact: true }).click()
      await page.getByRole('button', { name: '更多', exact: true }).click()
      await page.getByRole('button', { name: '移交所属人', exact: true }).click()
      const transfer = page.getByRole('dialog', { name: '移交所属人' })
      await transfer.getByLabel('新所属人').selectOption(memberSession.user.userId)
      await transfer.getByRole('button', { name: '确认移交', exact: true }).click()
      await expect(page.getByRole('status').filter({ hasText: memberSession.user.userId })).toBeVisible()
      await memberPage.goto('/topics')
      await memberPage.getByRole('link', { name: adminTopic, exact: true }).click()
      await expect(memberPage.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
      await memberPage.getByRole('button', { name: '更多', exact: true }).click()
      await expect(memberPage.getByRole('button', { name: '移交所属人', exact: true })).toHaveCount(0)
      await memberAPI('PUT', '/topics/ownership_admin/draft', { draftRevision: 1, config: { name: '已移交后修改', sections: [] } })

      await admin('PUT', '/owners/topics/ownership_admin', { ownerId: 'user_support_a' })
      await memberAPI('PUT', '/topics/ownership_admin/draft', { draftRevision: 2, config: { name: '旧所属人更改', sections: [] } }, 404)
      await page.goto('/members')
      const memberRow = page.getByRole('row', { name: /secondary/ })
      await expect(memberRow.getByText('普通用户', { exact: true })).toBeVisible()
      await memberRow.getByRole('button', { name: '设为管理员', exact: true }).click()
      await page.getByRole('dialog').getByRole('button', { name: '确认', exact: true }).click()
      await expect(memberRow.getByText('管理员', { exact: true })).toBeVisible()
      const promoted = await (await memberPage.request.get('/api/v1/admin/session')).json()
      expect(promoted.data.user.role).toBe('admin')
      await memberRow.getByRole('button', { name: '设为普通用户', exact: true }).click()
      await page.getByRole('dialog').getByRole('button', { name: '确认', exact: true }).click()
      await expect(memberRow.getByText('普通用户', { exact: true })).toBeVisible()
    } finally {
      await member.close()
    }
  })

  const assets: Asset[] = []
  for (const spec of assetSpecs) {
    const { parameterId } = await admin<{ parameterId: string }>('POST', '/parameter-assets', {
      code: spec.code, name: spec.name, type: spec.type, shape: 'scalar',
    }, 201)
    assets.push({ ...spec, id: parameterId })
  }

  await test.step('在页面创建分析单元和唯一数据集', async () => {
    await page.goto(scenesPath)
    await page.locator('.page-head').getByRole('button', { name: '新建分析单元', exact: true }).click()
    await page.getByRole('textbox', { name: '名称', exact: true }).fill(sceneName)
    await page.getByRole('link', { name: '数据范围', exact: true }).click()
    await page.getByRole('button', { name: '批量选择数据集', exact: true }).click()
    const picker = page.getByRole('dialog', { name: '批量添加数据集' })
    await picker.getByRole('checkbox', { name: /浏览器验收事件/ }).check()
    await picker.getByRole('button', { name: '添加所选数据集', exact: true }).click()
    await expect(page.getByRole('combobox', { name: '数据集', exact: true })).toHaveValue(fixture.tableId)
    await page.getByRole('button', { name: '创建', exact: true }).click()
    await expect(page).toHaveURL(/\/scenes\/scene_[a-zA-Z0-9_-]+\?tab=scope$/)
    await expect(page.getByRole('button', { name: '发布版本', exact: true })).toBeEnabled()
  })

  const sceneCode = new URL(page.url()).pathname.split('/').at(-1)!
  await test.step('逐类配置原值和文本按值映射，保存后刷新', async () => {
    await page.getByRole('link', { name: '统一参数', exact: true }).click()
    // Group expected bindings by result-table field to match the field-first layout.
    const fieldOrder: string[] = []
    const assetsByField = new Map<string, Asset[]>()
    for (const asset of assets) {
      for (const field of asset.fields) {
        if (!assetsByField.has(field)) {
          fieldOrder.push(field)
          assetsByField.set(field, [])
        }
        assetsByField.get(field)!.push(asset)
      }
    }
    for (const [rowIndex, field] of fieldOrder.entries()) {
      await page.getByRole('button', { name: '添加可控字段', exact: true }).click()
      const row = fieldRow(page, rowIndex)
      await row.getByRole('combobox', { name: `浏览器验收事件 可控字段 ${rowIndex + 1}`, exact: true }).selectOption(fixture.fields[field])
      const fieldAssets = assetsByField.get(field)!
      await row.getByRole('button', { name: `浏览器验收事件 可控字段 ${rowIndex + 1} 添加统一参数`, exact: true }).click()
      const picker = page.getByRole('dialog', { name: /添加统一参数$/ })
      for (const asset of fieldAssets) {
        await picker.getByRole('checkbox', { name: `${asset.name}（${asset.code}）`, exact: true }).check()
      }
      await picker.getByRole('button', { name: `添加所选参数（${fieldAssets.length}）`, exact: true }).click()
      for (const asset of fieldAssets) {
        const binding = panel(page, rowIndex, asset)
        if (asset.operator) {
          await binding.getByRole('combobox', { name: '比较方式', exact: true }).selectOption(asset.operator)
        }
        if (asset.mappings) {
          await binding.getByRole('combobox', { name: '值来源', exact: true }).selectOption('valueMap')
          const table = binding.getByRole('region', { name: '字段值映射' })
          await expect(table.getByRole('textbox')).toHaveCount(asset.code === 'lookup_choice' ? 103 : 6)
          await expect(table.getByRole('checkbox')).toHaveCount(0)
          for (const [value, input] of asset.mappings) {
            await binding.getByRole('textbox', { name: `${value} 对应的参数值`, exact: true }).fill(input)
          }
          if (asset.code === 'label_code') {
            const blank = table.getByRole('textbox', { name: '华东 对应的参数值', exact: true })
            await blank.fill('temporary')
            await blank.clear()
            await expect(blank).toHaveAttribute('placeholder', '留空取原值')
          }
          if (asset.code === 'lookup_choice') {
            await expect(table.getByRole('textbox', { name: 'C-102 对应的参数值', exact: true })).toHaveValue('')
          }
        }
        await checkBinding(page, rowIndex, asset, field, fixture.fields[field])
      }
    }
    await expect(page.getByRole('combobox', { name: '参数转换', exact: true })).toHaveCount(0)
    await expect(page.getByRole('textbox', { name: '业务时区', exact: true })).toHaveCount(0)
    await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
    await page.reload()
    for (const [rowIndex, field] of fieldOrder.entries()) {
      for (const asset of assetsByField.get(field)!) {
        await checkBinding(page, rowIndex, asset, field, fixture.fields[field])
        const binding = panel(page, rowIndex, asset)
        for (const [value, input] of asset.mappings ?? []) {
          await expect(binding.getByRole('textbox', { name: `${value} 对应的参数值`, exact: true })).toHaveValue(input)
        }
        if (asset.code === 'label_code') await expect(binding.getByRole('textbox', { name: '华东 对应的参数值', exact: true })).toHaveValue('')
        if (asset.code === 'lookup_choice') await expect(binding.getByRole('textbox', { name: 'C-102 对应的参数值', exact: true })).toHaveValue('')
      }
    }
    await expect(page.getByRole('textbox', { name: '业务时区', exact: true })).toHaveCount(0)
    await expect(page.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
  })

  await test.step('在分析单元预览中输入多个文本值', async () => {
    const editorURL = page.url()
    await page.goto(`${scenesPath}/${sceneCode}?tab=parameters`)
    const input = page.getByRole('textbox', { name: '多选原值标签', exact: true })
    await expect(input).toHaveAttribute('placeholder', '多个值用逗号分隔，例如 a,b,c')
    const preview = page.waitForResponse(response => new URL(response.url()).pathname.endsWith(`/scenes/${sceneCode}/preview`) &&
      response.request().method() === 'POST' && Array.isArray(response.request().postDataJSON().params.selected_labels))
    await input.fill(JSON.stringify(['East, Inc.', 'WEST']))
    const response = await preview
    expect(response.ok()).toBe(true)
    const { data } = await response.json()
    expect(data.rows.map((row: { data: Row }) => row.data.id)).toEqual([12000, 12001])
    await page.goto(editorURL)
  })

  await test.step('从页面发布已保存的分析单元', async () => {
    await page.getByRole('button', { name: '发布版本', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: '发布分析单元', exact: true })
    await expect(dialog.getByText('配置校验通过。', { exact: true })).toBeVisible()
    await dialog.getByRole('textbox', { name: '变更说明', exact: true }).fill('混合类型前端回归')
    await dialog.getByRole('button', { name: '确认发布', exact: true }).click()
    await expect(page.getByText(/^已发布 v1。/)).toBeVisible()
    await page.reload()
    await expect(page.getByText('已发布 v1', { exact: true })).toBeVisible()
  })

  const topic = await admin<Draft>('POST', '/topics', { config: {
    name: sceneName, sections: [{ sectionCode, title: '事件', sceneCode, sceneVersion: 0, followCurrent: true }],
  } }, 201)
  const topicPath = `/topics/${topic.code}`

  await test.step('主题结论的段落和表格只给有样式依据的数值着色', async () => {
    const editor = await page.context().newPage()
    try {
      await editor.route('**' + topicPath + '/effect-preview', route => route.fulfill({ json: { data: {
        preview: null, notices: [],
        topicConclusion: {
          title: '预算核对', sections: [
            { heading: '渠道达成率', layout: 'paragraphs', items: ['线上 110.00%，线下 90.00%。', '同期也为 90.00%。'] },
            { heading: '预算差额', layout: 'table', columns: ['渠道', '金额'], rows: [['线下', '-10.00']] },
          ],
          styledText: {
            '/sections/0/items/0': [{ text: '线上 ' }, { text: '110.00%', tone: 'met' }, { text: '，线下 ' }, { text: '90.00%', tone: 'below' }, { text: '。' }],
            '/sections/1/rows/0/1': [{ text: '-10.00', tone: 'below' }],
          },
        },
      } } }))
      await editor.goto(`/workspaces/${fixture.tenantId}${topicPath}`)
      await generate(editor).click()
      const report = editor.getByRole('article', { name: '主题结论' })
      const positive = report.getByText('110.00%', { exact: true })
      const negative = report.getByText('90.00%', { exact: true })
      await expect(positive).toHaveClass('report-met')
      await expect(negative).toHaveClass('report-below')
      const rgb = (element: Element) => getComputedStyle(element).color.match(/\d+/g)!.map(Number)
      const [red, green, blue] = await positive.evaluate(rgb)
      expect(green).toBeGreaterThan(Math.max(red, blue))
      const [r, g, b] = await negative.evaluate(rgb)
      expect(r).toBeGreaterThan(Math.max(g, b))
      await expect(report.getByRole('cell', { name: '-10.00' }).locator('.report-below')).toHaveText('-10.00')
      await expect(report.getByText('同期也为 90.00%。', { exact: true }).locator('span')).toHaveCount(0)
    } finally {
      await editor.close()
    }
  })

  await test.step('主题点击后按默认参数生成，修改检索条件后提交才更新', async () => {
    function isTopicPreview(response: Response) {
      return new URL(response.url()).pathname.endsWith(`${topicPath}/effect-preview`) && response.request().method() === 'POST'
    }
    const initialPreview = page.waitForResponse(response => isTopicPreview(response) &&
      Object.keys(response.request().postDataJSON().params ?? {}).length === 0, { timeout: 300_000 })
    const captured = await captureTopicPreview(page)
    await page.goto(`/workspaces/${fixture.tenantId}${topicPath}`)
    await generate(page).click()
    const initial = await initialPreview
    expect(initial.request().headers()['x-rulehub-preview-editor']).toBeUndefined()
    const initialResult = await topicPreviewPayload(initial, captured())
    expect(initial.status(), JSON.stringify(initialResult.error ?? {})).toBe(200)
    expect(initialResult.data.otherData).toBeUndefined()
    await expect(page.getByRole('button', { name: '处理后数据', exact: true })).toHaveCount(0)
    const tabs = page.getByRole('navigation', { name: '分析主题页签' })
    await expect(tabs.getByRole('link')).toHaveText(['基本信息', '单元配置'])

    const selectedLabels = page.getByRole('form', { name: '预览检索条件' }).locator('[name="selected_labels"]')
    await expect(selectedLabels).toBeVisible()
    await expect(generate(page)).toBeEnabled({ timeout: 300_000 })
    await mockTopicPreview(page)
    const submit = page.getByRole('button', { name: '按检索条件预览', exact: true })
    const commaPreview = page.waitForResponse(response => isTopicPreview(response) &&
      response.request().postDataJSON().params?.selected_labels === 'EAST,WEST')
    await selectedLabels.fill('EAST， WEST, ')
    await submit.click()
    expect((await commaPreview).status()).toBe(200)

    const filteredPreview = page.waitForResponse(response => isTopicPreview(response) &&
      Array.isArray(response.request().postDataJSON().params?.selected_labels))
    await selectedLabels.fill(JSON.stringify(['East, Inc.', 'WEST']))
    await submit.click()
    const filtered = await filteredPreview
    const result = await topicPreviewPayload(filtered)
    expect(filtered.status(), JSON.stringify(result.error ?? {})).toBe(200)
    expect(result.data.otherData).toBeUndefined()
    expect(filtered.request().postDataJSON().params.selected_labels).toEqual(['East, Inc.', 'WEST'])

    const resetPreview = page.waitForResponse(response => isTopicPreview(response) && response.request().postDataJSON().params === undefined)
    await selectedLabels.clear()
    await submit.click()
    expect((await resetPreview).status()).toBe(200)
    await expect(page.getByRole('region', { name: '处理后数据', exact: true })).toHaveCount(0)
  })

  await test.step('已有主题的必填检索参数也可留空预览', async () => {
    const parameterId = assets.find(asset => asset.code === 'selected_labels')!.id
    const historical = await admin<Draft>('POST', '/topics', { config: {
      name: '必填参数预览回归', sections: [{ sectionCode, title: '事件', sceneCode, sceneVersion: 0, followCurrent: true }],
      unifiedSearchParameters: [{ parameterId, required: true }],
    } }, 201)
    const preview = page.waitForResponse(response => new URL(response.url()).pathname.endsWith(`/topics/${historical.code}/effect-preview`)
      && response.request().method() === 'POST')
    await page.goto(`/workspaces/${fixture.tenantId}/topics/${historical.code}`)
    await generate(page).click()
    const result = await preview
    expect(result.request().postDataJSON().params).toBeUndefined()
    const payload = await topicPreviewPayload(result)
    expect(result.status(), JSON.stringify(payload.error ?? {})).toBe(200)
    expect(payload.data.otherData).toBeUndefined()
    await expect(page.getByRole('form', { name: '预览检索条件' }).locator('[name="selected_labels"]')).toHaveValue('')
  })

  await test.step('未保存主题各自使用独立的预览身份', async () => {
    const rulesPath = `/scenes/${sceneCode}`
    const unitDraft = await admin<Draft & { config: object; currentVersion: number }>('GET', rulesPath, {})
    const draft = await admin<Draft>('PUT', rulesPath + '/draft', {
      draftRevision: unitDraft.draftRevision, config: { ...unitDraft.config, agentLogicRules: [{
        ruleId: 'count', type: 'aggregation', weight: 50, name: '总数', instruction: '统计记录总数', enabled: true,
      }] },
    })
    const { ruleReview } = await admin<{ ruleReview: { digest: string } }>('POST', rulesPath + '/validate', { draftRevision: draft.draftRevision })
    await admin('POST', rulesPath + '/publish', {
      ruleReviewDigest: ruleReview.digest,
      draftRevision: draft.draftRevision, expectedCurrentVersion: unitDraft.currentVersion, changeNote: '预览身份回归',
    }, 200, randomUUID())
    const ruleEditor = await page.context().newPage()
    try {
      await ruleEditor.goto(`/workspaces/${fixture.tenantId}${rulesPath}?tab=rules`)
      await test.step('分析单元统一从版本入口查看详情，兼容原版本历史链接', async () => {
        await expect(ruleEditor.getByRole('link', { name: '版本历史' })).toHaveCount(0)
        await ruleEditor.getByRole('button', { name: '版本', exact: true }).click()
        const versions = ruleEditor.getByRole('dialog', { name: '分析单元版本' })
        await versions.getByRole('button', { name: '查看 v1 详情' }).click()
        await versions.getByRole('button', { name: '比较差异' }).click()
        await expect(versions.getByRole('heading', { name: '版本差异' })).toBeVisible()
        await expect(versions.getByRole('button', { name: '检查恢复' })).toBeVisible()
        await versions.getByRole('button', { name: '返回版本列表' }).click()
        await expect(versions.getByRole('button', { name: '查看 v1 详情' })).toBeVisible()
        await versions.getByRole('button', { name: '关闭窗口', exact: true }).click()
        await ruleEditor.goto(`/workspaces/${fixture.tenantId}${rulesPath}?tab=versions`)
        await expect(versions.getByRole('button', { name: '查看 v1 详情' })).toBeVisible()
        await versions.getByRole('button', { name: '关闭窗口', exact: true }).click()
        await ruleEditor.goto(`/workspaces/${fixture.tenantId}${rulesPath}?tab=rules`)
      })
      const instruction = '当 amount 小于 7 时，标记为 复核'
      await addRuleDraft(ruleEditor, instruction)
      await expect(ruleEditor.getByText('条件、动作与验收样例', { exact: true })).toHaveCount(0)
      await expect(ruleEditor.getByRole('status', { name: '已保存', exact: true })).toBeVisible()
      const edited = await admin<{ config: { agentLogicRules: { instruction: string; testCases?: unknown }[] } }>('GET', rulesPath, {})
      // 新规则追加在已有规则之后，已有规则保持不变。
      expect(edited.config.agentLogicRules.map(rule => rule.instruction)).toEqual(['统计记录总数', instruction])
      expect(edited.config.agentLogicRules[1].testCases).toBeUndefined()
      await expect(ruleEditor.getByRole('button', { name: '校验当前草稿' })).toHaveCount(0)
    } finally {
      await ruleEditor.close()
    }
    const url = `/workspaces/${fixture.tenantId}/topics/new?tab=sections`
    const previewEditorHeader = 'x-rulehub-preview-editor'
    const awaitPreview = (editor: Page) => editor.waitForResponse(response => response.request().method() === 'POST' &&
      new URL(response.url()).pathname.endsWith('/topics/effect-preview'))
    const first = await page.context().newPage()
    const second = await page.context().newPage()
    async function addUnit(editor: Page) {
      await mockTopicPreview(editor)
      await editor.goto(url)
      await editor.getByRole('button', { name: '添加单元', exact: true }).click()
      const preview = awaitPreview(editor)
      const picker = editor.getByRole('dialog', { name: '添加单元' })
      await picker.getByRole('checkbox', { name: '选择' + sceneName, exact: true }).check()
      await picker.getByRole('button', { name: '添加所选单元（1）' }).click()
      await generate(editor).click()
      const response = await preview
      expect(response.ok()).toBe(true)
      await topicPreviewPayload(response)
      return response.request().headers()[previewEditorHeader]
    }
    try {
      const firstId = await addUnit(first)
      const secondId = await addUnit(second)
      const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/
      expect(firstId).toMatch(uuid)
      expect(secondId).toMatch(uuid)
      expect(secondId).not.toBe(firstId)
      await first.getByRole('region', { name: '分析结论', exact: true }).waitFor()
      const again = awaitPreview(first)
      await first.getByRole('button', { name: '按检索条件预览', exact: true }).click()
      expect((await again).request().headers()[previewEditorHeader]).toBe(firstId)
    } finally {
      await first.close()
      await second.close()
    }
  })

  await test.step('未开放数据接口的发行版，接口文档不列出它', async () => {
    // 发行要求每个单元都有链路：保留一条统计规则，在页面编排后随单元发布。
    const rulesPath = `/scenes/${sceneCode}`
    const unit = await admin<Draft & { config: { agentLogicRules: unknown[] } }>('GET', rulesPath, {})
    await admin('PUT', rulesPath + '/draft', { draftRevision: unit.draftRevision,
      config: { ...unit.config, agentLogicRules: unit.config.agentLogicRules.slice(0, 1) } })
    await page.goto(`/workspaces/${fixture.tenantId}${rulesPath}?tab=rules`)
    await page.getByRole('button', { name: /^(开始|重新)编排$/ }).click()
    await expect(page.getByRole('button', { name: '重新编排', exact: true })).toBeEnabled({ timeout: 300_000 })
    await page.getByRole('button', { name: '发布版本', exact: true }).click()
    const publishing = page.getByRole('dialog', { name: '发布分析单元', exact: true })
    await publishing.getByRole('textbox', { name: '变更说明', exact: true }).fill('发布统计链路')
    await publishing.getByRole('button', { name: '确认发布', exact: true }).click()
    await expect(page.getByText(/^已发布 v\d+。/)).toBeVisible()
    const draft = await admin<Draft>('GET', topicPath, {})
    await admin('POST', topicPath + '/publish', {
      draftRevision: draft.draftRevision, expectedCurrentVersion: null, changeNote: '未开放数据接口验收',
    }, 200, randomUUID())
    const releases = await admin<{ candidate: { digest: string } }>('GET', topicPath + '/releases', {})
    await admin('POST', topicPath + '/releases', { expectedCurrentVersion: null, digest: releases.candidate.digest, outputTypes: ['conclusion'], changeNote: '' }, 200, randomUUID())
    await page.goto('/service-versions?topic=' + topic.code)
    await expect(page.getByRole('textbox', { name: '分析主题编码', exact: true })).toHaveValue(topic.code)
    await expect(page.getByText(`/api/v1/topics/${topic.code}/data`, { exact: true })).toHaveCount(0)
  })
})
