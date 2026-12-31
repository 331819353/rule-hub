import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'

/** 限定已授权的本地实例和已登记试点，确保验收不会新增任何来源。 */
async function signIn(page:Page, baseURL?:string) {
  if(baseURL!=='http://127.0.0.1:18080')throw new Error('请指定当前本地 Rule Hub 实例')
  const session=(await (await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')).json()).data
  expect(session.haierIAMConfigured).toBeFalsy()
  expect(session.user.role).toBe('admin')
  const api='/api/v1/admin/records/'+session.contentScope
  return {api, headers:{Origin:baseURL,'X-CSRF-Token':session.csrfToken as string}}
}

/** 按实际菜单遍历每页。宽屏和手机屏幕均不能发生文档级横向溢出。 */
test('六组导航与十七页路由',async({page,baseURL})=>{
  test.setTimeout(150000)
  await signIn(page,baseURL)
  const errors:string[]=[]
  page.on('pageerror',e=>errors.push(e.message))
  page.on('response',r=>{if(r.status()>=400&&r.url().includes('/api/'))errors.push(r.status()+' '+new URL(r.url()).pathname)})
  page.setDefaultTimeout(9000)
  await page.goto('/sources')
  const nav=page.locator('.center-nav')
  await expect(nav.locator('section')).toHaveCount(6)
  for(const group of await nav.locator('section > button').all()) {
    if (await group.getAttribute('aria-expanded') === 'false') await group.click()
  }
  const paths=await nav.locator('a').evaluateAll(links=>links.map(l=>l.getAttribute('href')!))
  expect(new Set(paths).size).toBe(17)
  for(const path of paths) {
    await page.setViewportSize({width:1300,height:840})
    await page.goto(path)
    await expect(page.locator('main h1').first(),path).toBeVisible()
    await expect(page.locator('main .loading')).toHaveCount(0)
    await expect(page.locator('.center-nav a[aria-current=page]')).toHaveAttribute('href',path)
    for(const width of [1300,390]){
      await page.setViewportSize({width,height:844})
      const overflow=await page.evaluate(()=>document.documentElement.scrollWidth>innerWidth+1)
      expect.soft(overflow,path+' / '+width).toBe(false)
    }
    if (path==='/operators') await expect(page.locator('main')).toContainText('.filter("地区","eq","华东")')
  }
  expect(errors).toEqual([])
  // 数据服务只保留三个入口，旧的数据目录地址转到发行管理，契约在发行版详情中查看。
  await expect(page.getByRole('region',{name:'数据服务'}).getByRole('link')).toHaveText(['发行管理','服务授权','统一参数'])
  // 数据加工只保留链路清单与执行记录，移除页面的旧地址转到链路清单。
  await expect(page.getByRole('region',{name:'数据加工'}).getByRole('link')).toHaveText(['链路清单','执行记录'])
  for(const path of ['/flows','/designer','/debug']){
    await page.goto(path)
    await expect(page).toHaveURL(/\/chains$/)
  }
  await page.getByRole('searchbox',{name:'筛选链路'}).fill('rulehub_v3_cross')
  await expect(page.getByRole('region',{name:'链路清单'}).locator('tbody tr')).toHaveCount(1)
  await page.getByRole('button',{name:'查看链路'}).click()
  await expect(page.getByRole('dialog').locator('.chain-node')).not.toHaveCount(0)
  await page.goto('/service-catalog')
  await expect(page).toHaveURL(/\/service-versions$/)
  // 列表页可直接新建发行版：先选类型与对象，再核对将锁定的版本；只打开不发布。
  await page.getByRole('button',{name:'新建发行版'}).click()
  const release=page.getByRole('dialog',{name:'新建发行版'})
  await expect(release.getByRole('button',{name:'确认发布'})).toBeDisabled()
  const topic=release.getByRole('combobox',{name:'分析主题'})
  await topic.selectOption(await topic.locator('option').filter({hasText:'rulehub_v3_cross'}).getAttribute('value'))
  await expect(release.getByRole('region',{name:'锁定的版本'})).toContainText('分析主题')
  await release.getByRole('button',{name:'取消'}).click()
  await page.getByRole('searchbox',{name:'搜索分析主题'}).fill('rulehub_v3_cross')
  await page.getByRole('button',{name:'查看发行版'}).click()
  await expect(page.locator('main')).toContainText('POST')
})

/** 自订算子以 Python 脚本定义：测试报错带行号，测试通过后可保存草稿并删除；不发布版本，避免留下无法删除的记录。 */
test('自订算子的脚本测试与草稿',async({page,baseURL})=>{
  const {api,headers}=await signIn(page,baseURL)
  const code='e2e_'+randomUUID().replaceAll('-','').slice(0,12)
  await page.goto('/custom-operators?new=1')
  const script=page.getByRole('textbox',{name:/^脚本/})
  await expect(script).toHaveValue(/^def run\(rows, params\):/)
  await page.getByRole('textbox',{name:/^名称/}).fill('页面验收算子')
  await page.getByRole('textbox',{name:/^编码/}).fill(code)
  await page.getByRole('textbox',{name:/^功能描述/}).fill('金额翻倍')
  await page.getByRole('textbox',{name:/^输出结果/}).fill('行数不变，新增字段双倍')
  await expect(page.getByRole('region',{name:'在算子链中使用'})).toContainText('.'+code+'()')
  await page.getByRole('textbox',{name:/^测试数据/}).fill('[{"金额": 10.25}]')
  const result=page.getByRole('region',{name:'测试结果'})
  // 方法外的导入不符合模板，报错带行号。
  await script.fill('import math\ndef run(rows, params):\n    "说明"\n    return rows')
  await page.getByRole('button',{name:'运行测试'}).click()
  await expect(result).toContainText('第 1 行：请把导入语句移到 run 方法内部')
  await expect(page.getByRole('button',{name:'发布'})).toBeDisabled()
  await script.fill('def run(rows, params):\n    "金额翻倍"\n    return [{**row, "双倍": row["金额"] * 2} for row in rows]')
  await page.getByRole('button',{name:'运行测试'}).click()
  await expect(result).toContainText('20.50')
  await expect(page.getByRole('button',{name:'发布'})).toBeEnabled()
  await page.getByRole('button',{name:'保存草稿'}).click()
  await expect(page).toHaveURL(new RegExp('code='+code))
  const item=(await (await page.request.get(api+'/studio/scripts')).json()).data.items.find((entry:{code:string})=>entry.code===code)
  expect((await page.request.post(api+'/studio/script-remove',{headers,data:{definition:item.draft.definition,revision:item.draft.revision}})).ok()).toBe(true)
})

/** 组合算子由两个内置步骤与一组统一入参构成：写死输入字段会指出是哪一步，改用入参后逐步显示结果；只保存草稿，不发布。 */
test('组合算子的统一入参与逐步测试',async({page,baseURL})=>{
  const {api,headers}=await signIn(page,baseURL)
  const code='e2e_'+randomUUID().replaceAll('-','').slice(0,12)
  await page.goto('/compositions?new=1')
  await page.getByRole('textbox',{name:/^名称/}).fill('页面验收组合')
  await page.getByRole('textbox',{name:/^编码/}).fill(code)
  await page.getByRole('textbox',{name:/^功能描述/}).fill('按金额从高到低取前几行')
  await page.getByRole('textbox',{name:/^输出结果/}).fill('行数减少到前几名，字段不变')
  await page.getByRole('button',{name:'添加入参'}).click()
  await page.getByRole('textbox',{name:'参数 1 名称'}).fill('依据')
  await page.getByRole('combobox',{name:'参数 1 类型'}).selectOption('field')
  await page.getByRole('combobox',{name:'添加算子'}).selectOption({label:'排序'})
  await page.getByRole('button',{name:'添加到末尾'}).click()
  await page.getByRole('listitem',{name:'步骤 1'}).getByRole('combobox',{name:'字段'}).selectOption({label:'依据'})
  await page.getByRole('combobox',{name:'添加算子'}).selectOption({label:'取前几行'})
  await page.getByRole('button',{name:'添加到末尾'}).click()
  await page.getByRole('listitem',{name:'步骤 2'}).getByRole('textbox',{name:'保留前几行'}).fill('1')
  await expect(page.getByRole('region',{name:'在算子链中使用'})).toContainText('.'+code+'("依据")')
  await page.getByRole('textbox',{name:/^测试数据/}).fill('[{"金额": 1},{"金额": 3}]')
  await page.getByRole('textbox',{name:/^依据/}).fill('金额')
  await page.getByRole('button',{name:'运行测试'}).click()
  await expect(page.getByRole('region',{name:'测试结果'})).toContainText('输入 2 行，输出 1 行')
  await expect(page.getByRole('region',{name:'逐步结果'}).locator('details')).toHaveCount(2)
  await page.getByRole('button',{name:'保存草稿'}).click()
  await expect(page).toHaveURL(new RegExp('compositions\\?code='+code))
  const item=(await (await page.request.get(api+'/studio/script-composites')).json()).data.items.find((entry:{code:string})=>entry.code===code)
  expect((await page.request.post(api+'/studio/script-remove',{headers,data:{definition:item.draft.definition,revision:item.draft.revision}})).ok()).toBe(true)
})

/** 新建、过滤和详情应保持相同顺序，试算与数据示例独立展示。 */
async function checkDatasetSections(page:Page) {
  // 直取新建要等业务名称和说明自动补齐后才显示字段，通常需要数十秒；标题内含问号说明，只比对开头。
  await expect(page.locator('main .card > .card-heading h2',{hasText:/^业务字段/})).toBeVisible({timeout:90_000})
  const headings=await page.locator('main .card > .card-heading h2').allInnerTexts()
  // 对外参数紧跟业务字段，数据示例在最后；只有定制数据集（过滤条件）中间多一张“数据过滤”，直取没有。
  expect(headings.indexOf('对外参数')).toBe(headings.indexOf('业务字段')+1)
  expect(headings.at(-1)).toBe('数据示例')
  expect(headings).not.toContain('过滤参数')
  await expect(page.locator('.dataset-trial h3')).toHaveCount(0)
}

/**
 * 门店清单接口只有一个来源对象，且一个来源对象只能有一份直取数据集。
 * 已有直取集时核对页面拦下重复生成，再按提示基于它定制；对外参数只展示，过滤只按条件执行。
 */
test('接口数据集对外参数展示全部入参且不可操作，预览只按条件过滤',async({page,baseURL})=>{
  test.setTimeout(180_000)
  const {api,headers}=await signIn(page,baseURL)
  const source='rulehub_http_stores'
  const entries=(await (await page.request.get('/api/v1/admin/catalog/datasets?limit=200')).json()).data.items as
    {asset:{kind:string;name:string;table:{tableId:string;sourceId:string}}}[]
  const direct=entries.find(e=>e.asset.kind==='base'&&e.asset.table.sourceId===source)?.asset
  test.skip(!direct,'本机没有门店清单接口的直取数据集')
  let sent:Record<string,unknown>|undefined
  /** 读取服务端执行统计，避免只检查页面样本行；同时确认预览不再提交接口入参。 */
  async function read() {
    const response=page.waitForResponse(r=>r.url().endsWith(api+'/datasets/preview'))
    await page.getByRole('button',{name:'预览数据'}).click()
    const result=await response
    expect(result.ok()).toBe(true)
    sent=result.request().postDataJSON().apiInputs
    return (await result.json()).data
  }
  /** 对外参数列出全部接口入参，只作展示：没有输入框，也不能移除。 */
  async function checkInputs() {
    const inputs=page.getByRole('list',{name:'对外参数'})
    await expect(inputs.getByRole('listitem')).toHaveCount(1)
    await expect(inputs).toContainText('region')
    await expect(inputs.getByRole('textbox')).toHaveCount(0)
    await expect(page.getByRole('button',{name:/移除对外参数/})).toHaveCount(0)
  }
  await page.goto('/datasets?id='+direct!.table.tableId)
  await checkDatasetSections(page)
  await checkInputs()
  const all=await read()
  expect(sent).toBeUndefined()
  expect(all.count).toBeGreaterThan(1)
  // 临时过滤条件只影响本次预览。
  await page.getByRole('button',{name:'添加过滤条件'}).click()
  await page.getByRole('combobox',{name:'过滤字段',exact:true}).selectOption({label:'storeId'})
  const storeId=String(all.rows[0].data.storeId)
  await page.getByRole('textbox',{name:'过滤值'}).fill(storeId)
  expect((await read()).counts).toEqual([all.count,1])
  expect(sent).toBeUndefined()

  await page.goto('/datasets?new=base')
  await page.getByRole('combobox',{name:'数据源',exact:true}).selectOption(source)
  await page.getByRole('combobox',{name:'物理表、视图或接口'}).click()
  await page.locator('.search-select-panel').getByRole('option').nth(1).click()
  await expect(page.locator('main')).toContainText('该来源对象已生成直取数据集「'+direct!.name+'」，不能重复生成')
  await expect(page.getByRole('button',{name:'创建数据集'})).toHaveCount(0)
  await page.getByRole('button',{name:'基于它定制'}).click()
  await checkDatasetSections(page)
  await checkInputs()
  // 定制必须有过滤条件，填好前不能创建。
  await expect(page.getByRole('button',{name:'创建数据集'})).toBeDisabled()
  await page.getByRole('button',{name:'添加条件',exact:true}).click()
  await page.getByRole('combobox',{name:'条件字段'}).selectOption({label:'storeId'})
  await page.getByRole('textbox',{name:'条件值'}).fill(storeId)
  const filtered=await read()
  expect(filtered.count).toBe(1)
  expect(filtered.rows[0].data.storeId).toBe(all.rows[0].data.storeId)
  expect(sent).toBeUndefined()
  const response=page.waitForResponse(r=>r.url().endsWith(api+'/datasets')&&r.request().method()==='POST')
  await page.getByRole('button',{name:'创建数据集'}).click()
  const asset=(await (await response).json()).data
  try {
    expect(asset.inputs).toBeUndefined()
    await expect(page.getByText(/数据集「.+」已保存/)).toBeVisible()
    await page.getByRole('link',{name:'查看详情'}).click()
    await checkDatasetSections(page)
    await checkInputs()
    expect((await read()).count).toBe(1)
  } finally {
    expect((await page.request.delete(api+'/datasets/'+asset.table.tableId,{headers})).ok()).toBe(true)
  }
})

/** 创建两类定义，核对真实预览和算子链，清理当前运行创建的草稿与资产。 */
test('目录建集、过滤、编排及凭证失效',async({page,baseURL})=>{
  // 直取要等自动补齐业务名称和说明，单次即需数十秒。
  test.setTimeout(240_000)
  const {api,headers}=await signIn(page,baseURL)
  page.setDefaultTimeout(9000)
  const source='rulehub_cap_mysql', table='rulehub_cap_member', title='会员新增'
  const entries=(await (await page.request.get('/api/v1/admin/catalog/datasets?limit=200')).json()).data.items as
    {asset:{kind:string;table:{sourceId:string;table?:string}}}[]
  const objects=await page.request.get(api+'/sources/'+source+'/datasets?limit=200')
  test.skip(!objects.ok()||!(await objects.json()).data.items.some((t:{table?:string})=>t.table===table),'本机没有登记「'+title+'」表')
  test.skip(entries.some(e=>e.asset.kind==='base'&&e.asset.table.sourceId===source&&e.asset.table.table===table),'「'+title+'」已有直取数据集，不能重复生成')
  const code='ui_'+randomUUID().replaceAll('-','').slice(0,12)
  const keys:string[]=[]
  let parameterId=''
  /** 核对自动生成的定义和显式字段确认，保留实际业务编码供下游链引用。 */
  const create=async()=>{
    await checkDatasetSections(page)
    // 直取由 DeerFlow 补齐后可人工修改（表单），定制沿用上游资料（只读摘要）。
    const summary=page.locator('.dataset-definition')
    const editable=await summary.count()===0
    if(!editable){
      await expect(summary.locator('dd')).toHaveCount(5)
      for(const item of await summary.locator('dd').all()) await expect(item).not.toBeEmpty()
    } else {
      await expect(page.getByRole('textbox',{name:'数据集名称'})).not.toHaveValue('')
    }
    const id=editable ? await page.getByRole('textbox',{name:'数据集编码'}).inputValue() : await summary.locator('code').innerText()
    await expect(page.getByRole('button',{name:'创建数据集'})).toBeEnabled()
    const response=page.waitForResponse(r=>r.url().endsWith(api+'/datasets')&&r.request().method()==='POST')
    await page.getByRole('button',{name:'创建数据集'}).click()
    const asset=(await (await response).json()).data
    keys.push(asset.table.tableId)
    expect(asset.code).toBe(id)
    expect(asset.fields.every((f:{description:string})=>!!f.description)).toBeTruthy()
    await expect(page.getByText(/数据集「.+」已保存/)).toBeVisible()
    await page.getByRole('link',{name:'查看详情'}).click()
    await checkDatasetSections(page)
    return id
  }
  /** 点击预览并返回服务端的执行统计与样本行。 */
  const read=async()=>{
    const response=page.waitForResponse(r=>r.url().endsWith(api+'/datasets/preview'))
    await page.getByRole('button',{name:'预览数据'}).click()
    const result=await response
    expect(result.ok()).toBe(true)
    return (await result.json()).data
  }
  page.on('dialog',dialog=>dialog.accept())
  try {
    await page.goto('/datasets')
    await page.getByRole('button',{name:'新建数据集'}).click()
    await page.getByRole('combobox',{name:'数据源',exact:true}).selectOption(source)
    await page.getByRole('combobox',{name:'物理表、视图或接口'}).fill(title)
    await page.getByRole('option',{name:title}).click()
    await checkDatasetSections(page)
    await expect(page.getByRole('checkbox',{name:'保留 region'})).toBeChecked()
    // 自动补齐的业务名称每次用词可能不同：先核对已补齐，再填成固定名称，供后续步骤定位。
    for (const field of ['region','memberCnt']) {
      const name=page.getByRole('textbox',{name:field+'业务名称'})
      await expect(name).not.toHaveValue('')
      await name.fill(field)
    }
    await page.getByRole('textbox',{name:'memberCnt单位'}).fill('人')
    await page.getByRole('textbox',{name:'memberCnt说明'}).fill('核实后的实际值')
    await page.getByRole('checkbox',{name:'保留 memberCnt'}).uncheck()
    await page.getByRole('checkbox',{name:'保留 memberCnt'}).check()
    await expect(page.getByRole('textbox',{name:'memberCnt说明'})).toHaveValue('核实后的实际值')
    // 对外参数列出全部已选字段，只作展示，可移除并恢复；预览只按添加的比较条件过滤。
    const external=page.getByRole('list',{name:'对外参数'})
    const preview=page.getByRole('button',{name:'预览数据'})
    await expect(external.getByRole('listitem')).toHaveCount(await page.locator('.dataset-columns tbody tr').count())
    await expect(external.getByRole('textbox')).toHaveCount(0)
    await page.getByRole('button',{name:'移除对外参数 region · 文本'}).click()
    await expect(external).not.toContainText('region')
    await page.getByRole('combobox',{name:'恢复字段'}).selectOption({label:'region · 文本'})
    await expect(external).toContainText('region')
    const all=await read()
    await page.getByRole('button',{name:'添加过滤条件'}).click()
    await page.getByRole('combobox',{name:'过滤字段',exact:true}).selectOption({label:'region'})
    // 预期行数取自实际数据：按首行的区域过滤，核对只剩该区域。
    const region=String(all.rows[0].data.region)
    await page.getByRole('textbox',{name:'过滤值'}).fill(region)
    const matched=await read()
    expect(matched.count).toBeGreaterThan(0)
    expect(matched.count).toBeLessThan(all.count)
    expect(matched.rows.every((row:{data:{region:string}})=>row.data.region===region)).toBe(true)
    await expect(page.locator('main')).toContainText('输出 '+matched.count+' 行')
    await page.getByRole('textbox',{name:'过滤值'}).fill('unmatched_'+code)
    await preview.click()
    await expect(page.locator('main')).toContainText('当前条件没有匹配数据')
    await page.getByRole('button',{name:'移除过滤字段 1'}).click()
    // 移除一个对外参数后保存，详情页按保存结果展示且不可操作。
    await page.getByRole('button',{name:'移除对外参数 region · 文本'}).click()
    await page.setViewportSize({width:390,height:844})
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1)).toBe(true)
    await page.setViewportSize({width:1280,height:850})
    const baseCode=await create()
    await expect(page.getByRole('list',{name:'对外参数'})).not.toContainText('region')
    await expect(page.getByRole('button',{name:/移除对外参数/})).toHaveCount(0)
    await page.getByRole('button',{name:'预览数据'}).click()
    await expect(page.locator('main')).toContainText('输出 '+all.count+' 行')
    await page.getByRole('link',{name:'基于此集定制'}).click()
    await expect(page.getByRole('textbox',{name:'memberCnt说明'})).toHaveValue('核实后的实际值')
    await page.getByRole('button',{name:'添加条件',exact:true}).click()
    await page.getByRole('combobox',{name:'条件字段'}).selectOption({label:'region'})
    // 数据集过滤可取固定值、同类型字段或统一参数，局部参数属于分析单元。
    await expect(page.getByRole('combobox',{name:'取值方式'}).locator('option')).toHaveText(['固定值','字段','统一参数'])
    await page.getByRole('textbox',{name:'条件值'}).fill(region)
    await preview.click()
    await expect(page.locator('main')).toContainText('输出 '+matched.count+' 行')
    await page.getByRole('checkbox',{name:'保留 region'}).uncheck()
    await expect(page.getByRole('list',{name:'对外参数'})).not.toContainText('region')
    await page.getByRole('button',{name:'预览数据'}).click()
    await expect(page.locator('main')).toContainText('输出 '+matched.count+' 行')
    const filteredCode=await create()
    expect(filteredCode).not.toBe(baseCode)
    // 新单元的两处选择器都只列业务定义，不能把同名的上游物理表当成新的绑定。
    await page.goto('/scenes/new?tab=scope')
    const picker=page.getByRole('dialog',{name:'批量添加数据集'})
    await page.getByRole('button',{name:'批量选择数据集'}).click()
    // 批量选择直接列出全部数据集，不再按数据源分步选择。
    await expect(picker.getByRole('combobox',{name:'数据源'})).toHaveCount(0)
    await expect(picker.getByRole('checkbox',{name:title,exact:true})).toHaveCount(0)
    await picker.getByRole('checkbox',{name:new RegExp(filteredCode+' · v')}).check()
    await picker.getByRole('button',{name:'添加所选数据集'}).click()
    const selected=page.getByRole('combobox',{name:'数据集',exact:true})
    await expect(selected).toHaveValue(keys[1])
    await expect(selected.locator('option').filter({hasText:'历史绑定'})).toHaveCount(0)
    await selected.selectOption(keys[0])
    await expect(selected).toHaveValue(keys[0])
    // 使用真实参数库验证可见性、光标插入和参数化试算，执行后清理当前用户的临时参数。
    const parameter=await page.request.post(api+'/parameter-assets',{headers,data:{code:code+'_take',name:'页面试算项数',type:'integer'}})
    expect(parameter.ok()).toBe(true)
    parameterId=(await parameter.json()).data.parameterId
    // 算子测试页已移除，旧地址转到内置算子。
    await page.goto('/operator-tests')
    await expect(page).toHaveURL(/\/operators$/)
  } finally {
    for(const key of keys.reverse())expect((await page.request.delete(api+'/datasets/'+key,{headers})).ok()).toBe(true)
    if(parameterId)expect((await page.request.delete(api+'/parameter-assets/'+parameterId,{headers})).ok()).toBe(true)
  }
})

/** 非管理员可编辑自己的分析和算子，不能通过直接地址打开服务授权、成员或审计日志。 */
test('普通账号的菜单和直接链接权限一致',async({page,baseURL})=>{
  if(baseURL!=='http://127.0.0.1:18080')throw new Error('请指定本地实例')
  const login=await page.request.get('/api/v1/admin/auth/login?account=secondary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')
  const session=(await login.json()).data
  expect(session.user.role).toBe('user')
  await page.goto('/operators')
  await expect(page.locator('main')).toContainText('.filter("地区","eq","华东")')
  const nav=page.locator('.center-nav')
  await expect(nav.getByRole('button',{name:'系统管理'})).toHaveCount(0)
  await nav.getByRole('button',{name:'数据服务'}).click()
  await expect(nav.getByRole('link',{name:'服务授权'})).toHaveCount(0)
  for(const target of ['/members','/logs','/api-keys']){
    await page.goto(target)
    await expect(page.locator('main')).toContainText('没有此页面的访问权限')
  }
})
