import { expect, test, type Page } from '@playwright/test'

/** 只读本机已配置的 HTTP 示例。所有预览均走真实授权链，不新增来源或保存业务配置。 */
async function localSession(page: Page, baseURL?: string) {
  if (baseURL !== 'http://127.0.0.1:18080') throw new Error('请指定当前本地 Rule Hub 实例')
  page.setDefaultTimeout(12000)
  const response = await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  const {data} = await response.json()
  expect(data.user.role).toBe('admin')
  return {api: '/api/v1/admin/records/'+data.contentScope, headers: {Origin: baseURL, 'X-CSRF-Token': data.csrfToken as string}}
}

/** 核对当前示例的主路径。已有多个定义的销售来源必须仍然可选。 */
async function baseIds(page: Page, api: string, source: string): Promise<string[]> {
  const response = await page.request.get(api+'/sources/rulehub_http_'+source+'/datasets')
  expect(response.ok()).toBeTruthy()
  const {data} = await response.json()
  const primary = data.items.find((row: {additionalRecords?: boolean}) => !row.additionalRecords)
  expect(primary.baseDatasetIds.length).toBeGreaterThan(0)
  return primary.baseDatasetIds
}

/** 真实预览验证补建结果能取数，重复同步不会创建另一个目录定义。 */
test('接口基础数据集可预览，重复同步保留目录标识', async ({page,baseURL}) => {
  const {api,headers} = await localSession(page,baseURL)
  for (const source of ['orders','stores','product_ranking']) {
    const ids = await baseIds(page,api,source)
    expect(ids).toHaveLength(1)
    const preview = await page.request.post(api+'/datasets/preview',{headers,data:{id:ids[0]}})
    expect(preview.status(),source).toBe(200)
    const {data} = await preview.json()
    expect(data.count,source).toBeGreaterThan(0)
  }
  const orders = await baseIds(page,api,'orders')
  await page.goto('/sources/rulehub_http_orders')
  const link = page.getByRole('link',{name:'查看数据集',exact:true})
  await expect(link).toHaveAttribute('href',new RegExp('id='+orders[0]+'$'))
  await expect(page.getByRole('link',{name:'新建数据集',exact:true})).toHaveCount(0)
  await page.getByRole('button',{name:'重新同步接口字段'}).click()
  await expect(page.getByText(/已核对 .* 个接口结果/)).toBeVisible()
  expect(await baseIds(page,api,'orders')).toEqual(orders)
  await link.click()
  await page.getByRole('button',{name:'预览数据'}).click()
  await expect(page.locator('main')).toContainText(/输出 [1-9]\d* 行/)
})

/** 用主路径的等价写法验证去重。编辑只测试草稿，取消后不改变已存格式。 */
test('拒绝重复记录路径，逐项设置传值格式', async ({page,baseURL}) => {
  const {api} = await localSession(page,baseURL)
  const ids = await baseIds(page,api,'orders')
  await page.goto('/sources/rulehub_http_orders')
  await page.getByRole('button',{name:'添加记录路径'}).click()
  await page.getByRole('textbox',{name:'新增记录路径'}).fill('$.data.records')
  for (const width of [390,1300]) {
    await page.setViewportSize({width,height:850})
    expect(await page.evaluate(()=>document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
  }
  const rejection = page.waitForResponse(r=>r.url().endsWith('/datasets/ensure'))
  await page.getByRole('button',{name:'识别并添加'}).click()
  expect((await rejection).status()).toBe(409)
  await expect(page.locator('main')).toContainText('该记录路径已登记')
  await page.getByRole('button',{name:'取消',exact:true}).click()
  expect(await baseIds(page,api,'orders')).toEqual(ids)
  await page.getByRole('button',{name:'编辑数据源',exact:true}).click()
  const dialog = page.getByRole('dialog',{name:'编辑数据源'})
  const status = dialog.getByRole('combobox',{name:'status 的入参格式'})
  await expect(status).toHaveValue('text')
  await status.selectOption('array')
  await dialog.getByRole('combobox',{name:'storeId 的入参格式'}).selectOption('json')
  await expect(dialog.getByRole('combobox',{name:'after 的入参格式'})).toHaveCount(0)
  for (const width of [390,1300]) {
    await page.setViewportSize({width,height:850})
    expect(await dialog.evaluate(el=>el.scrollWidth-el.clientWidth)).toBeLessThanOrEqual(1)
  }
  const testDraft = page.waitForResponse(r=>r.url().endsWith('/rulehub_http_orders/test'))
  await dialog.getByRole('button',{name:'测试连接',exact:true}).click()
  const result = await testDraft
  expect(result.request().postDataJSON().queryInputFormats).toEqual({'/status':'array','/storeId':'json'})
  expect(result.status()).toBe(200)
  expect((await result.json()).data.status).toBe('passed')
  await dialog.getByRole('button',{name:'取消',exact:true}).click()
})

/** 分析单元只预选唯一可用的接口数据集，多份定义时保留显式选择。 */
test('单数据集自动选取，多数据集按需选择', async ({page,baseURL}) => {
  const {api} = await localSession(page,baseURL)
  const orders = await baseIds(page,api,'orders')
  const sales = await baseIds(page,api,'store_sales')
  expect(sales.length).toBeGreaterThan(1)
  await page.goto('/sources/rulehub_http_store_sales')
  await page.getByRole('link',{name:'查看数据集（'+sales.length+'）'}).click()
  await expect(page).toHaveURL(/datasets\?upstream=/)
  await expect(page.locator('main tbody tr')).toHaveCount(sales.length)
  await page.goto('/scenes/new?tab=scope')
  // 先用批量选择加入一个订单数据集，再在卡片上切换来源核对候选清单。
  await page.getByRole('button',{name:'批量选择数据集',exact:true}).click()
  const picker=page.getByRole('dialog',{name:'批量添加数据集'})
  await picker.getByRole('combobox',{name:'数据源',exact:true}).selectOption('rulehub_http_orders')
  await picker.getByRole('checkbox').first().check()
  await picker.getByRole('button',{name:'添加所选数据集'}).click()
  const source = page.getByRole('combobox',{name:'数据源',exact:true}).first()
  const dataset = page.getByRole('combobox',{name:'数据集',exact:true}).first()
  await source.selectOption('rulehub_http_orders')
  await expect(dataset).toHaveValue(orders[0])
  await source.selectOption('rulehub_http_store_sales')
  await expect(dataset).toHaveValue('')
  await expect(dataset.locator('option')).toHaveCount(sales.length+1)
})
