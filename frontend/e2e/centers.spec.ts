import { randomUUID } from 'node:crypto'
import { expect, test, type Page } from '@playwright/test'
import { chainSteps } from '../src/Studio'

/** 限定已授权的本地实例和已登记试点，确保验收不会新增任何来源。 */
async function signIn(page:Page, baseURL?:string) {
  if(baseURL!=='http://127.0.0.1:18080')throw new Error('请指定当前本地 Rule Hub 实例')
  const session=(await (await page.request.get('/api/v1/admin/auth/login?account=primary&returnTo=%2Fapi%2Fv1%2Fadmin%2Fsession')).json()).data
  expect(session.haierIAMConfigured).toBeFalsy()
  expect(session.user.role).toBe('admin')
  const api='/api/v1/admin/records/'+session.contentScope
  return {api, headers:{Origin:baseURL,'X-CSRF-Token':session.csrfToken as string}}
}

/** 测试带引号、歧义点号、转义和嵌套双侧链的拆分和拼接。 */
test('算子节点拆分保留右侧链和字面量',()=>{
  const input='datasource("a.b").filter("field","a.\\"b").sum("v").ratio(datasource("x").sum("y")).scale("0.1")'
  const calls=chainSteps(input)
  expect(calls).toHaveLength(5)
  expect(calls[3]).toBe('.ratio(datasource("x").sum("y"))')
  expect(calls.join('')).toBe(input)
})

/** 按实际菜单遍历每页。宽屏和手机屏幕均不能发生文档级横向溢出。 */
test('六组导航与二十一页路由',async({page,baseURL})=>{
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
  expect(new Set(paths).size).toBe(21)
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
    if (path==='/operators') await expect(page.locator('main')).toContainText('.filter("field","華東")')
  }
  expect(errors).toEqual([])
  await page.goto('/service-catalog')
  await page.getByRole('searchbox',{name:'搜索主题'}).fill('rulehub_v3_cross')
  await page.getByRole('button',{name:'查看契约'}).click()
  await expect(page.locator('main')).toContainText('POST')
  await page.goto('/parameter-assets?tab=output')
  await expect(page.getByRole('heading',{name:'主题契约'})).toBeVisible()
})

/** 新建、过滤和详情应保持相同顺序，试算与数据示例独立展示。 */
async function checkDatasetSections(page:Page) {
  await expect(page.locator('main .card > .card-heading h2')).toHaveText(['获取方式','业务定义','业务字段','过滤参数','数据示例'])
  await expect(page.locator('.dataset-trial h3')).toHaveCount(0)
}

/** 直接试算已登记的接口。用首次读取的区域核对后续请求确实在上游筛选，保存时不写入试算值。 */
test('接口数据集只使用接口入参试算，返回字段只用于过滤',async({page,baseURL})=>{
  const {api,headers}=await signIn(page,baseURL)
  const source='rulehub_http_stores'
  const sources=(await (await page.request.get(api+'/sources?limit=100')).json()).data.items
  test.skip(!sources.some((s:{sourceId:string;baseUrl:string})=>s.sourceId===source&&s.baseUrl==='http://127.0.0.1:8080/api/v1/local-demo/stores'),'本机没有登记门店查询接口')
  await page.goto('/datasets?new=base')
  await page.getByRole('combobox',{name:'数据源',exact:true}).selectOption(source)
  await page.getByRole('combobox',{name:'物理表、视图或接口'}).selectOption({index:1})
  await checkDatasetSections(page)
  // 全部接口入参默认竖排列出且为空值，留空时不随预览请求发送。
  const inputs=page.getByRole('list',{name:'过滤参数'})
  await expect(page.getByRole('list',{name:'返回字段'})).toHaveCount(0)
  await expect(inputs.getByRole('listitem')).toHaveCount(1)
  const value=inputs.getByRole('textbox',{name:'region',exact:true})
  await expect(value).toHaveValue('')
  let sent:Record<string,unknown>={}
  /** 读取服务端执行统计，避免只检查页面样本行；同时记录本次实际提交的接口入参。 */
  async function read() {
    const response=page.waitForResponse(r=>r.url().endsWith(api+'/datasets/preview'))
    await page.getByRole('button',{name:'预览数据'}).click()
    const result=await response
    expect(result.ok()).toBe(true)
    sent=result.request().postDataJSON().apiInputs
    return (await result.json()).data
  }
  const all=await read()
  expect(sent).toEqual({})
  // 移除后不再列出，可从恢复列表找回且值仍为空。
  await page.getByRole('button',{name:'移除过滤参数 region'}).click()
  await expect(value).toHaveCount(0)
  await page.getByRole('combobox',{name:'恢复接口入参'}).selectOption('/region')
  await expect(value).toHaveValue('')
  const region=all.rows[0].data.region
  const matching=all.rows.filter((r:{data:{region:string}})=>r.data.region===region).length
  expect(matching).toBeLessThan(all.count)
  await value.fill(region)
  expect((await read()).counts).toEqual([matching,matching])
  expect(sent).toEqual({'/region':region})
  await page.getByRole('button',{name:'添加过滤条件'}).click()
  await page.getByRole('combobox',{name:'过滤字段',exact:true}).selectOption({label:'storeId'})
  await page.getByRole('textbox',{name:'过滤值'}).fill(String(all.rows[0].data.storeId))
  expect((await read()).counts).toEqual([matching,1])
  await page.getByRole('checkbox',{name:/我已确认所选字段/}).check()
  const response=page.waitForResponse(r=>r.url().endsWith(api+'/datasets')&&r.request().method()==='POST')
  await page.getByRole('button',{name:'创建数据集'}).click()
  const asset=(await (await response).json()).data
  try {
    expect(asset.inputs).toBeUndefined()
    await expect(page.getByText('数据集已保存。')).toBeVisible()
    await checkDatasetSections(page)
    await expect(value).toHaveValue('')
    expect((await read()).count).toBe(all.count)
    await value.fill(region)
    expect((await read()).counts).toEqual([matching,matching])
  } finally {
    expect((await page.request.delete(api+'/datasets/'+asset.table.tableId,{headers})).ok()).toBe(true)
  }
})

/** 创建两类定义，核对真实预览和算子链，清理当前运行创建的草稿与资产。 */
test('目录建集、过滤、编排及凭证失效',async({page,baseURL})=>{
  test.setTimeout(90000)
  const {api,headers}=await signIn(page,baseURL)
  page.setDefaultTimeout(9000)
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
    await expect(page.getByRole('button',{name:'创建数据集'})).toBeDisabled()
    await page.getByRole('checkbox',{name:/我已确认所选字段/}).check()
    const response=page.waitForResponse(r=>r.url().endsWith(api+'/datasets')&&r.request().method()==='POST')
    await page.getByRole('button',{name:'创建数据集'}).click()
    const asset=(await (await response).json()).data
    keys.push(asset.table.tableId)
    expect(asset.code).toBe(id)
    expect(asset.fields.every((f:{description:string})=>!!f.description)).toBeTruthy()
    await expect(page.getByText('数据集已保存。')).toBeVisible()
    await checkDatasetSections(page)
    return id
  }
  page.on('dialog',dialog=>dialog.accept())
  try {
    await page.goto('/datasets')
    await page.getByRole('button',{name:'新建数据集'}).click()
    await page.getByRole('combobox',{name:'数据源',exact:true}).selectOption('rulehub_v3_mysql')
    await page.getByRole('combobox',{name:'物理表、视图或接口'}).selectOption({label:'床日总数'})
    await expect(page.getByRole('checkbox',{name:'保留 scenario'})).toBeChecked()
    await expect(page.getByRole('textbox',{name:'actualAmt单位'})).toHaveValue('床日')
    const confirmation=page.getByRole('checkbox',{name:/我已确认所选字段/})
    await confirmation.check()
    await page.getByRole('textbox',{name:'actualAmt说明'}).fill('核实后的实际值')
    await expect(confirmation).not.toBeChecked()
    await page.getByRole('checkbox',{name:'保留 actualAmt'}).uncheck()
    await page.getByRole('checkbox',{name:'保留 actualAmt'}).check()
    await expect(page.getByRole('textbox',{name:'actualAmt说明'})).toHaveValue('核实后的实际值')
    // 用返回字段筛选真实明细，验证多值交集、无匹配结果及变更后的失效行为。
    // 全部返回字段默认竖排列出，留空的字段不参与检索。
    const trial=(label:string)=>page.getByRole('list',{name:'返回字段'}).getByLabel(label,{exact:true})
    const preview=page.getByRole('button',{name:'预览数据'})
    await expect(page.getByRole('list',{name:'返回字段'}).getByRole('listitem')).toHaveCount(await page.locator('.dataset-columns tbody tr').count())
    await expect(trial('scenario · 文本')).toHaveValue('')
    await trial('scenario · 文本').fill('factory')
    await preview.click()
    await expect(page.locator('main')).toContainText('输出 4 行')
    const firstId=await page.getByRole('region',{name:'预览结果'}).locator('tbody tr').first().locator('td').first().innerText()
    await page.getByRole('button',{name:'添加过滤条件'}).click()
    await page.getByRole('combobox',{name:'过滤字段',exact:true}).selectOption({label:'rowId'})
    await page.getByRole('combobox',{name:'比较方式'}).selectOption('gt')
    await page.getByRole('textbox',{name:'过滤值'}).fill(firstId)
    await preview.click()
    await expect(page.locator('main')).toContainText('输出 3 行 ·')
    await page.getByRole('button',{name:'移除过滤字段 1'}).click()
    await trial('rowId · 整数').fill('1.5')
    await preview.click()
    await expect(page.getByRole('alert')).toContainText('整数')
    await trial('rowId · 整数').fill(firstId)
    await preview.click()
    await expect(page.locator('main')).toContainText('输出 1 行 ·')
    await trial('scenario · 文本').fill('unmatched_'+code)
    await expect(page.getByRole('region',{name:'预览结果'})).toHaveCount(0)
    await preview.click()
    await expect(page.locator('main')).toContainText('当前条件没有匹配数据')
    await page.setViewportSize({width:390,height:844})
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1)).toBe(true)
    await page.setViewportSize({width:1280,height:850})
    const baseCode=await create()
    await preview.click()
    await expect(page.locator('main')).toContainText('输出 12 行')
    await page.getByRole('link',{name:'基于此集定制'}).click()
    await expect(page.getByRole('textbox',{name:'actualAmt说明'})).toHaveValue('核实后的实际值')
    await page.getByRole('button',{name:'添加条件',exact:true}).click()
    await page.getByRole('combobox',{name:'条件字段'}).selectOption({label:'scenario'})
    await page.getByRole('combobox',{name:'取值方式'}).selectOption('local')
    await page.getByRole('textbox',{name:'参数编码'}).fill('trialScope')
    await page.getByRole('textbox',{name:/试算参数 trialScope/}).fill('factory')
    await preview.click()
    await expect(page.locator('main')).toContainText('输出 4 行')
    await page.getByRole('combobox',{name:'取值方式'}).selectOption('')
    await page.getByRole('textbox',{name:'条件值'}).fill('factory')
    await trial('scenario · 文本').fill('unmatched_'+code)
    await page.getByRole('checkbox',{name:'保留 scenario'}).uncheck()
    await expect(trial('scenario · 文本')).toHaveCount(0)
    await page.getByRole('button',{name:'预览数据'}).click()
    await expect(page.locator('main')).toContainText('输出 4 行')
    const filteredCode=await create()
    expect(filteredCode).not.toBe(baseCode)
    // 新单元的两处选择器都只列业务定义，不能把同名的上游物理表当成新的绑定。
    await page.goto('/scenes/new?tab=scope')
    const picker=page.getByRole('dialog',{name:'批量添加数据集'})
    await page.getByRole('button',{name:'批量选择数据集'}).click()
    await picker.getByRole('combobox',{name:'数据源'}).selectOption('rulehub_v3_mysql')
    await expect(picker.getByRole('checkbox',{name:'床日总数',exact:true})).toHaveCount(0)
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
    await page.goto('/designer')
    await page.getByRole('combobox',{name:'选择数据集'}).selectOption(keys[1])
    await page.getByRole('button',{name:'重设输入'}).click()
    const pickerHeading=page.getByText('引用参数与 API 入参',{exact:true})
    await pickerHeading.click()
    await page.getByRole('combobox',{name:'统一参数',exact:true}).selectOption(code+'_take')
    const expression=page.getByRole('textbox',{name:'算子链',exact:true})
    const ranked='datasource("'+filteredCode+'").group("objectKey").sum("actualAmt").rank("desc").limit('
    await expression.fill(ranked+')')
    await expression.press('End')
    await expression.press('ArrowLeft')
    await page.getByRole('button',{name:'插入参数引用'}).click()
    await expect(expression).toHaveValue(ranked+'param("'+code+'_take"))')
    const params=page.getByRole('textbox',{name:/试算参数/})
    await params.fill('1')
    await page.getByRole('button',{name:'完整试算'}).click()
    const output=page.getByRole('region',{name:'试算输出',exact:true})
    await expect(output.locator('tbody tr')).toHaveCount(1)
    await expect(output).toContainText('190.00')
    await page.getByText('参数使用明细 · 1 处').click()
    await expect(page.locator('.chain-parameters li')).toContainText('limit · 本次传入')
    await params.clear()
    await pickerHeading.click()
    // 多列试算后的表头、结果顺序和窄屏溢出均以真实读取的工厂明细核对。
    await page.getByRole('textbox',{name:'算子链',exact:true}).fill('datasource("'+filteredCode+'").where("actualAmt IS NOT NULL").group("objectKey").aggregate("sum(actualAmt) AS total","count(*) AS records").window("position","dense_rank()","","total DESC").orderBy("position ASC")')
    await page.getByRole('button',{name:'完整试算'}).click()
    const grid=page.getByRole('region',{name:'多列试算输出'})
    await expect(grid.locator('tbody tr')).toHaveCount(2)
    await expect(grid.locator('thead')).toContainText('position')
    await expect(grid.locator('tbody tr').first()).toContainText('190')
    // 后台和同步路径必须核对相同的多列结果，不能把进度页当作最终输出。
    await page.getByRole('button',{name:'后台试算',exact:true}).click()
    await expect(page.getByText('后台试算完成，已核验全量输入。')).toBeVisible({timeout:30000})
    await expect(grid.locator('tbody tr')).toHaveCount(2)
    await expect(grid.locator('tbody tr').first()).toContainText('190')
    await page.setViewportSize({width:390,height:844})
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1)).toBe(true)
    await page.setViewportSize({width:1280,height:850})
    await page.getByRole('button',{name:'重设输入'}).click()
    await page.getByRole('button',{name:'预览输入'}).click()
    await expect(page.getByRole('region',{name:'输入样本'}).locator('tbody tr')).toHaveCount(4)
    const field=page.getByRole('combobox',{name:'插入用字段'})
    for(const [id,method] of [['objectKey','group'],['actualAmt','sum']]){
      const option=field.locator('option').filter({hasText:id})
      await field.selectOption(await option.getAttribute('value'))
      await page.getByRole('button',{name:'插入 '+method,exact:true}).click()
    }
    const nodes=page.locator('.hub-chain button')
    await expect(nodes).toHaveCount(3)
    await expect(page.getByRole('textbox',{name:'算子链',exact:true})).toHaveValue('datasource("'+filteredCode+'").group("objectKey").sum("actualAmt")')
    if(process.env.RULEHUB_UI_REVIEW){
      await nodes.first().evaluate(el=>el.scrollIntoView({block:'center'}))
      await page.evaluate(()=>document.fonts.ready)
      await page.screenshot({path:process.env.RULEHUB_UI_REVIEW+'/designer.png',animations:'disabled'})
    }
    await page.getByRole('button',{name:'执行至此'}).click()
    await expect(page.getByRole('region',{name:'试算输出'})).toContainText('180.00')
    const publish=page.getByRole('button',{name:'发布为数据集'})
    await page.getByRole('textbox',{name:'流程名称'}).fill('页面验收汇总')
    await page.getByRole('textbox',{name:'输出数据集编码'}).fill(code+'_flow')
    await expect(publish).toBeDisabled()
    await page.getByRole('button',{name:'完整试算'}).click()
    await expect(publish).toBeEnabled()
    await expect(page.getByRole('region',{name:'试算输出'})).toContainText('190.00')
    await page.setViewportSize({width:390,height:844})
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1)).toBe(true)
    await page.getByRole('textbox',{name:'单位'}).fill('元')
    await expect(publish).toBeDisabled()
    await page.setViewportSize({width:1280,height:850})
    // 从清单拖入再调整节点顺序，验证文本和节点保持同步。
    const search=page.getByRole('searchbox',{name:'查找算子'})
    await search.fill('sort')
    await nodes.last().evaluate(el=>el.scrollIntoView({block:'center'}))
    const card=page.locator('.hub-library article').filter({has:page.getByRole('button',{name:'插入 sort',exact:true})})
    await card.dragTo(nodes.last(),{sourcePosition:{x:12,y:12}})
    await expect(nodes.last()).toContainText('.sort(')
    await search.clear()
    await page.getByRole('button',{name:'插入 limit',exact:true}).click()
    await nodes.last().dragTo(nodes.nth(3))
    await expect(page.getByRole('textbox',{name:'算子链',exact:true})).toHaveValue(/\.limit\(5,false\)\.sort\("desc"\)$/)
    await nodes.last().dragTo(nodes.nth(3))
    await expect(nodes.last()).toContainText('.limit(')
    await page.locator('.hub-chain button').filter({hasText:'.sort('}).click()
    await page.getByRole('button',{name:'封装至链尾'}).click()
    await expect(page.getByRole('textbox',{name:'封装步骤'})).toHaveValue('.sort("desc").limit(5,false)')
    await page.getByRole('textbox',{name:'算子名称'}).fill('界面验收组合')
    await page.getByRole('textbox',{name:'算子编码'}).fill(code+'_combo')
    await page.getByRole('button',{name:'完整试算'}).click()
    await expect(page.getByRole('button',{name:'注册发布'})).toBeEnabled()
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
  await expect(page.locator('main')).toContainText('.filter("field","華東")')
  const nav=page.locator('.center-nav')
  await expect(nav.getByRole('button',{name:'系统管理'})).toHaveCount(0)
  await nav.getByRole('button',{name:'数据服务'}).click()
  await expect(nav.getByRole('link',{name:'服务授权'})).toHaveCount(0)
  for(const target of ['/members','/logs','/api-keys']){
    await page.goto(target)
    await expect(page.locator('main')).toContainText('没有此页面的访问权限')
  }
})
