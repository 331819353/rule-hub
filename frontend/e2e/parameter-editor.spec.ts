import { randomUUID } from 'node:crypto'
import { expect, test, type APIRequestContext, type Page, type Response } from '@playwright/test'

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
  return page.getByRole('group', { name: `postgresql events 可控字段 ${fieldRowIndex + 1}`, exact: true })
}

function panel(page: Page, fieldRowIndex: number, asset: Asset) {
  return fieldRow(page, fieldRowIndex).getByRole('group', { name: `${asset.name}（${asset.code}）`, exact: true })
}

async function checkBinding(page: Page, fieldRowIndex: number, asset: Asset, fieldNameKey: string, fieldId: string) {
  await expect(fieldRow(page, fieldRowIndex).getByRole('combobox', { name: `postgresql events 可控字段 ${fieldRowIndex + 1}`, exact: true })).toHaveValue(fieldId)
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

async function topicPreviewPayload(response: Response) {
  if (!response.headers()['content-type']?.startsWith('application/x-ndjson')) return response.json()
  const messages = (await response.text()).split('\n').filter(line => line.trim()).map(line => JSON.parse(line))
  const final = messages.at(-1)
  expect(final?.type, JSON.stringify(final?.error ?? {})).toBe('complete')
  return final
}

test('统一参数经配置、保存、刷新和发布后按类型筛选', async ({ page, browser, baseURL }) => {
  const fixtureData = process.env.RULEHUB_E2E_DATA
  if (!baseURL || !fixtureData) throw new Error('Run this test with npm run test:e2e --prefix frontend')
  const fixture = JSON.parse(fixtureData) as Fixture
  const scenesPath = `/workspaces/${fixture.tenantId}/scenes`
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2F')
  const session = await page.request.get('/api/v1/admin/session')
  expect(session.ok()).toBe(true)
  const { data: { csrfToken } } = await session.json()
  const admin = adminClient(page.request, baseURL, csrfToken, fixture.tenantId)

  await test.step('平台管理统一显示核心入口，普通用户只管理自己的内容', async () => {
    expect((await page.request.get('/api/v1/admin/tenants')).status()).toBe(404)
    const sidebar = page.getByRole('complementary', { name: '主导航' })
    await expect(sidebar.getByRole('link')).toHaveText(['资产管理', '分析单元', '分析主题', '平台管理'])
    const entry = sidebar.getByRole('link', { name: '平台管理', exact: true })
    await entry.click()
    await expect(page).toHaveURL('/platform')
    await expect(page.getByLabel('切换工作区')).toHaveCount(0)
    const navigation = page.getByRole('navigation', { name: '平台管理页签', exact: true })
    await expect(navigation.getByRole('link')).toHaveText(['API Key', '版本', '成员', '日志'])
    for (const [label, heading] of [['API Key', 'API Key 管理'], ['版本', '版本记录'], ['成员', '成员管理'], ['日志', '操作日志']]) {
      const tab = navigation.getByRole('link', { name: label, exact: true })
      await tab.click()
      await expect(tab).toHaveAttribute('aria-current', 'page')
      await expect(entry).toHaveAttribute('aria-current', 'page')
      await expect(page.getByRole('heading', { name: heading, exact: true })).toBeVisible()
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
      const source = await memberAPI<{ sourceId: string; ownerId: string }>('POST', '/sources', {
        name: '普通用户数据源', connectorType: 'api', baseUrl: 'http://127.0.0.1:9999', authType: 'none',
      }, 201)
      expect(source.ownerId).toBe(memberSession.user.userId)
      await memberAPI('PATCH', '/sources/' + source.sourceId, { name: '普通用户已编辑数据源' })
      await memberAPI('PUT', '/parameter-assets/' + asset.parameterId, { name: '普通用户已编辑参数' })
      await memberAPI('DELETE', '/sources/' + source.sourceId, {})

      await memberPage.goto('/platform')
      await expect(memberPage.getByRole('navigation', { name: '平台管理页签' }).getByRole('link')).toHaveText(['版本'])
      await memberPage.goto('/members')
      await expect(memberPage.getByText('当前账号没有此管理页面的访问权限。')).toBeVisible()

      await page.goto('/topics')
      await expect(page.getByRole('link', { name: privateTopic, exact: true })).toBeVisible()
      await page.getByRole('link', { name: adminTopic, exact: true }).click()
      await page.getByRole('button', { name: '移交所属人', exact: true }).click()
      const transfer = page.getByRole('dialog', { name: '移交所属人' })
      await transfer.getByLabel('新所属人').selectOption(memberSession.user.userId)
      await transfer.getByRole('button', { name: '确认移交', exact: true }).click()
      await expect(page.getByRole('status')).toContainText(memberSession.user.userId)
      await memberPage.goto('/topics')
      await memberPage.getByRole('link', { name: adminTopic, exact: true }).click()
      await expect(memberPage.getByRole('button', { name: '保存草稿', exact: true })).toBeVisible()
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
    await picker.getByRole('checkbox', { name: /postgresql events/ }).check()
    await picker.getByRole('button', { name: '添加所选数据集', exact: true }).click()
    await expect(page.getByRole('combobox', { name: '数据集', exact: true })).toHaveValue(fixture.tableId)
    await page.getByRole('button', { name: '保存', exact: true }).click()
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
      await row.getByRole('combobox', { name: `postgresql events 可控字段 ${rowIndex + 1}`, exact: true }).selectOption(fixture.fields[field])
      const fieldAssets = assetsByField.get(field)!
      await row.getByRole('button', { name: `postgresql events 可控字段 ${rowIndex + 1} 添加统一参数`, exact: true }).click()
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
    await page.getByRole('button', { name: '保存', exact: true }).click()
    await expect(page.getByText('已保存。', { exact: true })).toBeVisible()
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
    await expect(page.getByRole('button', { name: '保存', exact: true })).toBeDisabled()
  })

  await test.step('在分析单元预览中输入多个文本值', async () => {
    const editorURL = page.url()
    await page.goto(`${scenesPath}/${sceneCode}?tab=preview`)
    const input = page.getByRole('textbox', { name: '多选原值标签', exact: true })
    await expect(input).toHaveAttribute('placeholder', '逗号分隔或 JSON 数组')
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
    await expect(page.getByText('已发布 v1。', { exact: true })).toBeVisible()
    await page.reload()
    await expect(page.getByText('已发布 v1', { exact: true })).toBeVisible()
  })

  const topic = await admin<Draft>('POST', '/topics', { config: {
    name: sceneName, sections: [{ sectionCode, title: '事件', sceneCode, sceneVersion: 1 }],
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
      await editor.goto(`/workspaces/${fixture.tenantId}${topicPath}?tab=outputs`)
      const report = editor.getByRole('article', { name: '主题结论' })
      const positive = report.getByText('110.00%', { exact: true })
      const negative = report.getByText('90.00%', { exact: true })
      await expect(positive).toHaveClass('budget-met')
      await expect(negative).toHaveClass('budget-below')
      const rgb = (element: Element) => getComputedStyle(element).color.match(/\d+/g)!.map(Number)
      const [red, green, blue] = await positive.evaluate(rgb)
      expect(green).toBeGreaterThan(Math.max(red, blue))
      const [r, g, b] = await negative.evaluate(rgb)
      expect(r).toBeGreaterThan(Math.max(g, b))
      await expect(report.getByRole('cell', { name: '-10.00' }).locator('.budget-below')).toHaveText('-10.00')
      await expect(report.getByText('同期也为 90.00%。', { exact: true }).locator('span')).toHaveCount(0)
    } finally {
      await editor.close()
    }
  })

  await test.step('主题用默认参数预览并自动应用输入，规则和结论可独立勾选和保存', async () => {
    function isTopicPreview(response: Response) {
      return new URL(response.url()).pathname.endsWith(`${topicPath}/effect-preview`) && response.request().method() === 'POST'
    }
    const initialPreview = page.waitForResponse(response => isTopicPreview(response) &&
      Object.keys(response.request().postDataJSON().params ?? {}).length === 0)
    await page.goto(`/workspaces/${fixture.tenantId}${topicPath}?tab=outputs`)
    const initial = await initialPreview
    expect(initial.request().headers()['x-rulehub-preview-editor']).toBeUndefined()
    const initialResult = await topicPreviewPayload(initial)
    expect(initial.status(), JSON.stringify(initialResult.error ?? {})).toBe(200)
    expect(initialResult.data.otherData).toBeUndefined()
    await expect(page.getByRole('button', { name: '处理后数据', exact: true })).toHaveCount(0)
    const tabs = page.getByRole('navigation', { name: '分析主题页签' })
    await expect(tabs.getByRole('link')).toHaveText(['基本信息', '单元配置', '对外输出', '接口文档'])

    const selectedLabels = page.getByRole('form', { name: '预览检索条件' }).locator('[name="selected_labels"]')
    await expect(selectedLabels).toBeVisible()
    const commaPreview = page.waitForResponse(response => isTopicPreview(response) &&
      response.request().postDataJSON().params?.selected_labels === 'EAST,WEST')
    await selectedLabels.fill('EAST， WEST, ')
    expect((await commaPreview).status()).toBe(200)

    const filteredPreview = page.waitForResponse(response => isTopicPreview(response) &&
      Array.isArray(response.request().postDataJSON().params?.selected_labels))
    await selectedLabels.fill(JSON.stringify(['East, Inc.', 'WEST']))
    const filtered = await filteredPreview
    const result = await topicPreviewPayload(filtered)
    expect(filtered.status(), JSON.stringify(result.error ?? {})).toBe(200)
    expect(result.data.otherData).toBeUndefined()
    expect(filtered.request().postDataJSON().params.selected_labels).toEqual(['East, Inc.', 'WEST'])

    const resetPreview = page.waitForResponse(response => isTopicPreview(response) && response.request().postDataJSON().params === undefined)
    await selectedLabels.clear()
    expect((await resetPreview).status()).toBe(200)
    await expect(page.getByRole('region', { name: '处理后数据', exact: true })).toHaveCount(0)

    const outputs = page.locator('.card').filter({ has: page.getByRole('heading', { name: '对外输出', exact: true }) })
    const choices = ['结论'].map(name => outputs.getByRole('checkbox', { name, exact: true }))
    for (const choice of choices) await choice.check()
    await expect(outputs.getByRole('checkbox')).toHaveCount(1)
    await expect(outputs.locator('details, code')).toHaveCount(0)
    const saveDraft = async () => {
      await page.getByRole('button', { name: '保存草稿', exact: true }).click()
      await expect(page.getByText(/已保存草稿修订 \d+。/)).toBeVisible()
    }
    await saveDraft()
    await page.reload()
    for (const choice of choices) await expect(choice).toBeChecked()
    for (const choice of choices) await choice.uncheck()
    await saveDraft()
  })

  await test.step('已有主题的必填检索参数也可留空自动预览', async () => {
    const parameterId = assets.find(asset => asset.code === 'selected_labels')!.id
    const historical = await admin<Draft>('POST', '/topics', { config: {
      name: '必填参数预览回归', sections: [{ sectionCode, title: '事件', sceneCode, sceneVersion: 1 }],
      unifiedSearchParameters: [{ parameterId, required: true }],
    } }, 201)
    const preview = page.waitForResponse(response => new URL(response.url()).pathname.endsWith(`/topics/${historical.code}/effect-preview`)
      && response.request().method() === 'POST')
    await page.goto(`/workspaces/${fixture.tenantId}/topics/${historical.code}?tab=outputs`)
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
        await expect(versions.getByRole('button', { name: '补存效果预览' })).toBeVisible()
        await versions.getByRole('button', { name: '返回版本列表' }).click()
        await expect(versions.getByRole('button', { name: '查看 v1 详情' })).toBeVisible()
        await versions.getByRole('button', { name: '关闭' }).click()
        await ruleEditor.goto(`/workspaces/${fixture.tenantId}${rulesPath}?tab=versions`)
        await expect(versions.getByRole('button', { name: '查看 v1 详情' })).toBeVisible()
        await versions.getByRole('button', { name: '关闭' }).click()
        await ruleEditor.goto(`/workspaces/${fixture.tenantId}${rulesPath}?tab=rules`)
      })
      await ruleEditor.getByRole('button', { name: '添加逻辑规则草稿', exact: true }).click()
      await expect(ruleEditor.getByText('条件、动作与验收样例', { exact: true })).toHaveCount(0)
      const instruction = '当 amount 小于 7 时，标记为 复核'
      await ruleEditor.getByRole('textbox', { name: '逻辑规则草稿 1', exact: true }).fill(instruction)
      await ruleEditor.getByRole('button', { name: '保存', exact: true }).click()
      await expect(ruleEditor.getByText('已保存。', { exact: true })).toBeVisible()
      const edited = await admin<{ config: { agentLogicRules: { instruction: string; testCases?: unknown }[] } }>('GET', rulesPath, {})
      expect(edited.config.agentLogicRules[0].instruction).toBe(instruction)
      expect(edited.config.agentLogicRules[0].testCases).toBeUndefined()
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
      await editor.goto(url)
      await editor.getByRole('button', { name: '添加单元', exact: true }).click()
      const preview = awaitPreview(editor)
      await editor.getByRole('dialog', { name: '添加单元' }).getByRole('button', { name: '添加' + sceneName, exact: true }).click()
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

  await test.step('接口文档不再提供数据输出', async () => {
    const draft = await admin<Draft>('GET', topicPath, {})
    await admin('POST', topicPath + '/publish', {
      draftRevision: draft.draftRevision, expectedCurrentVersion: null, changeNote: '数据输出停用验收',
    }, 200, randomUUID())
    await page.goto(`/workspaces/${fixture.tenantId}${topicPath}?tab=api-document`)
    await expect(page.getByRole('textbox', { name: '分析主题编码', exact: true })).toHaveValue(topic.code)
    await expect(page.getByText(`/api/v1/topics/${topic.code}/data`, { exact: true })).toHaveCount(0)
  })
})
