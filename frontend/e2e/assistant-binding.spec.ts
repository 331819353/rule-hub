import { send } from './chat'
import { expect, test } from '@playwright/test'

test('数据配置按目录消歧、预览、填入并可在编辑器撤销，不写服务端', async ({ page }) => {
  const assets = ['region', 'area'].map(code => ({ code, parameterId:'p_'+code, name:'区域', type:'string', shape:'list' }))
  const table = { tableId:'orders', sourceId:'s_orders', sourceName:'工单库', name:'工单明细', fields:[{ fieldId:'f_area', label:'区域名称', type:'string' }] }
  const writes:string[] = []
  await page.route('**/api/v1/admin/**', async route => {
    const path = new URL(route.request().url()).pathname
    const reply = (data:unknown) => route.fulfill({json:{data}})
    if (path.endsWith('/session')) return reply({user:{userId:'demo',role:'admin'},contentScope:'demo',csrfToken:'demo',capabilities:['scene.read','scene.create']})
    if (path.endsWith('/assistant/contexts')) return reply({contextId:'ctx',pageTitle:'项目',quickActions:[]})
    if (path.endsWith('/assistant/events')) return reply({})
    // A preview is a read-only query the editor fires on its own; only state writes
    // count as "writing to the server".
    if (route.request().method()!=='GET' && !path.endsWith('/preview')) writes.push(path)
    return reply({items:path.endsWith('/result-tables')?[table]:path.endsWith('/parameter-assets')?assets:[]})
  })
  await page.goto('/scenes/new')
  const trigger = page.getByRole('button',{name:'智能助手',exact:true})
  await trigger.click()
  async function plan(){await send(page,'在工单明细中按区域筛选'); await expect(page.getByRole('log')).toContainText('请选择统一参数'); await send(page,'region'); await send(page,'f_area'); await send(page,'属于清单')}
  await plan()
  await expect(page.getByRole('log')).toContainText('新增绑定：区域 → 区域名称（属于清单，原值自动转换）')
  await send(page,'确认')
  await expect(page.getByRole('log')).toContainText('已填入当前表单')
  await page.keyboard.press('Escape')
  await page.getByRole('link',{name:'统一参数',exact:true}).click()
  await expect(page.getByRole('group',{name:'区域（region）',exact:true})).toBeVisible()
  await expect(page.getByRole('combobox',{name:'结果表字段',exact:true})).toHaveValue('f_area')
  await trigger.click()
  await plan()
  await expect(page.getByText('此参数在目标数据集已有绑定或排除设置，请在统一参数页核对，不自动覆盖。')).toBeVisible()
  await expect(page.getByRole('button',{name:'应用数据配置（不保存）'})).toHaveCount(0)
  await page.keyboard.press('Escape')
  await page.getByRole('button',{name:'撤销上次助手填充'}).click()
  await expect(page.getByRole('group',{name:'区域（region）',exact:true})).toHaveCount(0)
  expect(writes).toEqual([])
})
