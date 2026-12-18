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
test('六组导航与十八页路由',async({page,baseURL})=>{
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
  expect(new Set(paths).size).toBe(18)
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
  // 列表页可直接新建发行版：先选主题，再核对将锁定的版本；只打开不发布。
  await page.getByRole('button',{name:'新建发行版'}).click()
  const release=page.getByRole('dialog',{name:'新建发行版'})
  await expect(release.getByRole('button',{name:'确认发布'})).toBeDisabled()
  const topic=release.getByRole('combobox',{name:'分析主题'})
  await topic.selectOption(await topic.locator('option').filter({hasText:'rulehub_v3_cross'}).getAttribute('value'))
  await expect(release.getByRole('region',{name:'锁定的版本'})).toContainText('分析主题')
  await release.getByRole('button',{name:'取消'}).click()
  await page.getByRole('searchbox',{name:'搜索主题'}).fill('rulehub_v3_cross')
  await page.getByRole('button',{name:'查看发行版'}).click()
  await expect(page.locator('main')).toContainText('POST')
})

/** 自订算子以 Python 脚本定义：测试报错带行号，测试通过后可保存草稿并删除；不发布版本，避免留下无法删除的记录。 */
test('自订算子的脚本测试与草稿',async({page,baseURL})=>{
  const {api,headers}=await signIn(page,baseURL)
  const code='e2e_'+randomUUID().replaceAll('-','').slice(0,12)
  await page.goto('/custom-operators?new=1')
  await page.getByRole('textbox',{name:/^名称/}).fill('页面验收算子')
  await page.getByRole('textbox',{name:/^编码/}).fill(code)
  await page.getByRole('textbox',{name:/^功能描述/}).fill('金额翻倍')
  await page.getByRole('textbox',{name:/^使用示例/}).fill('金额 10 得到 20')
  const script=page.getByRole('textbox',{name:/^脚本/})
  const result=page.getByRole('region',{name:'测试结果'})
  await script.fill('def run(rows, params):\n    return rows[99]')
  await page.getByRole('button',{name:'运行测试'}).click()
  await expect(result).toContainText('第 2 行')
  await expect(page.getByRole('button',{name:'发布'})).toBeDisabled()
  await script.fill('def run(rows, params):\n    return [{**row, "双倍": row["金额"] * 2} for row in rows]')
  await page.getByRole('textbox',{name:/^测试数据/}).fill('[{"金额": 10.25}]')
  await page.getByRole('button',{name:'运行测试'}).click()
  await expect(result).toContainText('20.50')
  await expect(page.getByRole('button',{name:'发布'})).toBeEnabled()
  await page.getByRole('button',{name:'保存草稿'}).click()
  await expect(page).toHaveURL(new RegExp('code='+code))
  const item=(await (await page.request.get(api+'/studio/scripts')).json()).data.items.find((entry:{code:string})=>entry.code===code)
  expect((await page.request.post(api+'/studio/script-remove',{headers,data:{definition:item.draft.definition,revision:item.draft.revision}})).ok()).toBe(true)
})

/** 新建、过滤和详情应保持相同顺序，试算与数据示例独立展示。 */
async function checkDatasetSections(page:Page) {
  const headings=await page.locator('main .card > .card-heading h2').allInnerTexts()
  // 对外参数紧跟业务字段，数据示例在最后；只有定制数据集（过滤条件）中间多一张“数据过滤”，直取没有。
  expect(headings.indexOf('对外参数')).toBe(headings.indexOf('业务字段')+1)
  expect(headings.at(-1)).toBe('数据示例')
  expect(headings).not.toContain('过滤参数')
  await expect(page.locator('.dataset-trial h3')).toHaveCount(0)
}

/** 直接试算已登记的接口。用首次读取的区域核对后续请求确实在上游筛选，保存时不写入试算值。 */
test('接口数据集对外参数展示全部入参且不可操作，预览只按条件过滤',async({page,baseURL})=>{
  const {api,headers}=await signIn(page,baseURL)
  const source='rulehub_http_stores'
  const sources=(await (await page.request.get(api+'/sources?limit=100')).json()).data.items
  test.skip(!sources.some((s:{sourceId:string;baseUrl:string})=>s.sourceId===source&&s.baseUrl==='http://127.0.0.1:8080/api/v1/local-demo/stores'),'本机没有登记门店查询接口')
  await page.goto('/datasets?new=base')
  await page.getByRole('combobox',{name:'数据源',exact:true}).selectOption(source)
  await page.getByRole('combobox',{name:'物理表、视图或接口'}).selectOption({index:1})
  await checkDatasetSections(page)
  // 对外参数列出全部接口入参，只作展示：没有输入框，也不能移除。
  const inputs=page.getByRole('list',{name:'对外参数'})
  await expect(inputs.getByRole('listitem')).toHaveCount(1)
  await expect(inputs).toContainText('region')
  await expect(inputs.getByRole('textbox')).toHaveCount(0)
  await expect(page.getByRole('button',{name:/移除对外参数/})).toHaveCount(0)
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
  const all=await read()
  expect(sent).toBeUndefined()
  const matching=all.count
  await page.getByRole('button',{name:'添加过滤条件'}).click()
  await page.getByRole('combobox',{name:'过滤字段',exact:true}).selectOption({label:'storeId'})
  await page.getByRole('textbox',{name:'过滤值'}).fill(String(all.rows[0].data.storeId))
  expect((await read()).counts).toEqual([matching,1])
  expect(sent).toBeUndefined()
  const response=page.waitForResponse(r=>r.url().endsWith(api+'/datasets')&&r.request().method()==='POST')
  await page.getByRole('button',{name:'创建数据集'}).click()
  const asset=(await (await response).json()).data
  try {
    expect(asset.inputs).toBeUndefined()
    await expect(page.getByText(/数据集「.+」已保存/)).toBeVisible()
    await page.getByRole('link',{name:'查看详情'}).click()
    await checkDatasetSections(page)
    await expect(page.getByRole('list',{name:'对外参数'})).toContainText('region')
    await expect(page.getByRole('button',{name:/移除对外参数/})).toHaveCount(0)
    expect((await read()).count).toBe(all.count)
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
  page.on('dialog',dialog=>dialog.accept())
  try {
    await page.goto('/datasets')
    await page.getByRole('button',{name:'新建数据集'}).click()
    await page.getByRole('combobox',{name:'数据源',exact:true}).selectOption('rulehub_v3_mysql')
    await page.getByRole('combobox',{name:'物理表、视图或接口'}).selectOption({label:'床日总数'})
    await expect(page.getByRole('checkbox',{name:'保留 scenario'})).toBeChecked()
    await expect(page.getByRole('textbox',{name:'actualAmt单位'})).toHaveValue('床日')
    await page.getByRole('textbox',{name:'actualAmt说明'}).fill('核实后的实际值')
    await page.getByRole('checkbox',{name:'保留 actualAmt'}).uncheck()
    await page.getByRole('checkbox',{name:'保留 actualAmt'}).check()
    await expect(page.getByRole('textbox',{name:'actualAmt说明'})).toHaveValue('核实后的实际值')
    // 对外参数列出全部已选字段，只作展示，可移除并恢复；预览只按添加的比较条件过滤。
    const external=page.getByRole('list',{name:'对外参数'})
    const preview=page.getByRole('button',{name:'预览数据'})
    await expect(external.getByRole('listitem')).toHaveCount(await page.locator('.dataset-columns tbody tr').count())
    await expect(external.getByRole('textbox')).toHaveCount(0)
    await page.getByRole('button',{name:'移除对外参数 scenario · 文本'}).click()
    await expect(external).not.toContainText('scenario')
    await page.getByRole('combobox',{name:'恢复字段'}).selectOption({label:'scenario · 文本'})
    await expect(external).toContainText('scenario')
    await page.getByRole('button',{name:'添加过滤条件'}).click()
    await page.getByRole('combobox',{name:'过滤字段',exact:true}).selectOption({label:'scenario'})
    await page.getByRole('textbox',{name:'过滤值'}).fill('factory')
    await preview.click()
    await expect(page.locator('main')).toContainText('输出 4 行')
    await page.getByRole('textbox',{name:'过滤值'}).fill('unmatched_'+code)
    await preview.click()
    await expect(page.locator('main')).toContainText('当前条件没有匹配数据')
    await page.getByRole('button',{name:'移除过滤字段 1'}).click()
    // 移除一个对外参数后保存，详情页按保存结果展示且不可操作。
    await page.getByRole('button',{name:'移除对外参数 scenario · 文本'}).click()
    await page.setViewportSize({width:390,height:844})
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1)).toBe(true)
    await page.setViewportSize({width:1280,height:850})
    const baseCode=await create()
    await expect(page.getByRole('list',{name:'对外参数'})).not.toContainText('scenario')
    await expect(page.getByRole('button',{name:/移除对外参数/})).toHaveCount(0)
    await page.getByRole('button',{name:'预览数据'}).click()
    await expect(page.locator('main')).toContainText('输出 12 行')
    await page.getByRole('link',{name:'基于此集定制'}).click()
    await expect(page.getByRole('textbox',{name:'actualAmt说明'})).toHaveValue('核实后的实际值')
    await page.getByRole('button',{name:'添加条件',exact:true}).click()
    await page.getByRole('combobox',{name:'条件字段'}).selectOption({label:'scenario'})
    // 数据集过滤只提供固定值与统一参数，局部参数属于分析单元。
    await expect(page.getByRole('combobox',{name:'取值方式'}).locator('option')).toHaveText(['固定值','统一参数'])
    await page.getByRole('textbox',{name:'条件值'}).fill('factory')
    await preview.click()
    await expect(page.locator('main')).toContainText('输出 4 行')
    await page.getByRole('checkbox',{name:'保留 scenario'}).uncheck()
    await expect(page.getByRole('list',{name:'对外参数'})).not.toContainText('scenario')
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
    await page.goto('/operator-tests')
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
      await page.screenshot({path:process.env.RULEHUB_UI_REVIEW+'/operator-tests.png',animations:'disabled'})
    }
    await page.getByRole('button',{name:'执行至此'}).click()
    await expect(page.getByRole('region',{name:'试算输出'})).toContainText('180.00')
    // 算子测试只核对结果，不能保存流程或发布为数据集。
    await expect(page.getByRole('button',{name:/发布为数据集|保存草稿/})).toHaveCount(0)
    await page.getByRole('button',{name:'完整试算'}).click()
    await expect(page.getByRole('region',{name:'试算输出'})).toContainText('190.00')
    await page.setViewportSize({width:390,height:844})
    expect(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth+1)).toBe(true)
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
