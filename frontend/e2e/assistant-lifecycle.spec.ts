import { randomUUID } from 'node:crypto'
import { expect,test } from '@playwright/test'
import { send } from './chat'

test('隔离平台：跨页创建目标、绑定、只读复验、任务审计以及规则草稿',async({page,baseURL})=>{
  test.skip(!process.env.RULEHUB_E2E_DATA,'requires isolated PostgreSQL fixture')
  const f=JSON.parse(process.env.RULEHUB_E2E_DATA!)
  await page.goto('/api/v1/admin/auth/login?account=primary&returnTo=%2Fsources')
  const {data:{csrfToken}}=await (await page.request.get('/api/v1/admin/session')).json()
  const base='/api/v1/admin/records/'+f.tenantId
  async function api(path:string,data?:object,method=data?'POST':'GET'){const r=await page.request.fetch(base+path,{method,data,headers:{Origin:baseURL!,'X-CSRF-Token':csrfToken,'Idempotency-Key':randomUUID()}});const v=await r.json();expect(r.ok(),path+' '+JSON.stringify(v.error)).toBe(true);return v.data}
  const table=(await api('/result-tables')).items.find((v:{tableId:string})=>v.tableId===f.tableId)
  const code='demo_'+randomUUID().slice(0,8);await api('/parameter-assets',{name:'助手筛选参数',code,type:'integer'})
  const trigger=page.getByRole('button',{name:'智能助手',exact:true}),log=page.getByRole('log');await trigger.click()
  const before=(await api('/scenes')).items.length
  await send(page,`新建分析单元，名为「月度复核」，使用结果表 ${table.tableId} 绑定参数 ${code} 到字段 ${f.fields.id}，等于，最后预览`)
  await send(page,'确认');await expect(page).toHaveURL(/\/scenes\/new$/);await expect(log).toContainText('已接续创建任务')
  await send(page,'确认');await expect(log).toContainText('配置数据集与参数');await send(page,'继续')
  await expect(log).toContainText('新增绑定');await send(page,'确认');await expect(log).toContainText('执行只读预览');await send(page,'继续');await expect(log).toContainText('本次样本')
  await send(page,'查询本次任务记录');await expect(log).toContainText('assistant.client.preview.verified');expect((await api('/scenes')).items.length).toBe(before)
  // Format repair uses the real parameter control and the production preview contract.
  await page.keyboard.press('Escape');const value=page.getByRole('form',{name:'数据预览查询'}).getByRole('textbox',{name:/助手筛选参数/});await value.fill('１２')
  await trigger.click();await send(page,'修正规范预览参数格式');await expect(log).toContainText('只规范以下预览参数');await send(page,'确认');await expect(value).toHaveValue('12');await expect(log.locator('article').last()).toContainText('本次样本')
  const scene=await api('/scenes',{config:{name:'助手规则验收',datasets:[{datasetId:'orders',sourceId:table.sourceId,tableId:f.tableId,name:'工单'}],dataScope:{tableId:f.tableId}}})
  await api(`/scenes/${scene.code}/publish`,{draftRevision:scene.draftRevision,expectedCurrentVersion:null,changeNote:'隔离验证'})
  await page.goto('/rule-configurations/'+scene.code);await trigger.click();await send(page,'添加逻辑规则，全部数据集，说明：只展示有库存的货品')
  await expect(log).toContainText('追加逻辑规则');await send(page,'确认');await expect(log).toContainText('已填入当前表单');await send(page,'撤销');await expect(log).toContainText('已撤销上次填充')
  await send(page,'添加样式规则，仅绑定工单数据集，说明：金额用红色展示');await send(page,'确认');await expect(log).toContainText('仅绑定 orders')
  await send(page,'修改样式规则 金额用红色展示，改为：金额加粗');await send(page,'确认');await expect(log.locator('article').last()).toContainText('已填入当前表单')
  const rules='/rule-configurations/'+scene.code, remote=await api(rules)
  await api(rules+'/draft',{draftRevision:remote.draftRevision,config:{analysisUnitCode:scene.code,analysisUnitVersion:1,agentStyleRules:[{ruleId:'separate',type:'other',name:'远端规则',enabled:true,instruction:'金额用整数展示'}]}},'PUT')
  await send(page,'比较远端草稿');await expect(log).toContainText('agentStyleRules：双方分别修改')
  await send(page,'添加逻辑规则，全部数据集，说明：保持数量大于零的行');await send(page,'确认');await expect(log).toContainText('草稿修订或编辑权限已变化')
  await page.reload();await trigger.click();await send(page,'添加逻辑规则，全部数据集，说明：仅显示正数')
  // Replace the authenticated session between proposal and confirmation; the old draft must not apply.
  await page.request.get('/api/v1/admin/auth/login?account=secondary&returnTo=%2F');await send(page,'确认');await expect(log).toContainText('会话已变化')
  expect([403,404]).toContain((await page.request.get(base+'/audit-logs?object=at_'+ '0'.repeat(32))).status())
})
