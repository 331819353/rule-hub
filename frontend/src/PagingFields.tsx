import type { Pagination } from './api'
import { HelpTip, Select, TextInput } from './ui'

export type PagingDraft = { cursorParameter: string; nextCursorPath: string; pagination?: Pagination }
type Props = {
  fields: PagingDraft
  change: (updates: Partial<PagingDraft>) => void
  readOnly: boolean
  fieldPath?: string
  issues: Partial<Record<keyof PagingDraft, string>>
}
const names = { page: '页码', offset: '偏移量', keyset: '末键', cursor: '游标' }

/** 展示分页参数和一致性条件，实际的游标及快照值不返回管理页面。 */
export function pagingSummary(fields: Partial<PagingDraft>) {
  const p = fields.pagination
  const mode = p?.mode && p.mode !== 'cursor'
    ? names[p.mode] + '分页 · 每页 ' + p.size + ' 笔 · 传入 ' + fields.cursorParameter
    : fields.nextCursorPath?.trim() ? '按 ' + fields.nextCursorPath.trim() + ' 续页，传入 ' + fields.cursorParameter : '仅读取单页'
  return mode + (p?.strict ? ' · 严格校验' : '')
}

/** 目录登记与源配置共用同一套字段。默认保留旧游标输入，也可两项留空读取单页。 */
export function PagingFields({ fields, change, readOnly, fieldPath, issues }: Props) {
  const p = fields.pagination ?? {}
  const cursor = !p.mode || p.mode === 'cursor'
  /** 切换协议时清除旧的翻页参数，保留快照、总数和稳定键配置。 */
  function switchMode(mode: Pagination['mode']) {
    const position = { page: 'page', offset: 'offset', keyset: 'after', cursor: 'after' }
    change({ nextCursorPath: '', cursorParameter: mode ? position[mode] : '',
      pagination: { ...p, mode, sizeKey: mode ? p.sizeKey || 'size' : undefined, size: mode ? p.size || 2000 : undefined } })
  }
  /** 独立更新取数契约，保持其他输入及鉴权配置。 */
  function update(values: Pagination) { change({ pagination: { ...p, ...values } }) }
  return <fieldset className="query-choices">
    <legend>分页与完整性<HelpTip label="分页与完整性说明" text={(p.strict ? '严格分页核对声明总数。快照版本必须固定，或确认数据不可变且唯一键始终递增。' : '按配置读到末页。来源可能变动时，请启用严格校验。') + '单页最多 16 MiB。'} /></legend>
    <div className="field-grid management-pair">
      <Select name="pageMode" label="分页方式" value={p.mode ?? ''} disabled={readOnly}
        onChange={e=>switchMode((e.target.value || undefined) as Pagination['mode'])}>
        <option value="">单页或原有游标</option>
        <option value="cursor">游标</option><option value="page">页码（从 1 开始）</option>
        <option value="offset">偏移量（从 0 开始）</option><option value="keyset">末键（严格升序）</option>
      </Select>
      <TextInput label={cursor?'游标查询参数':'分页位置参数'} name="cursorParameter" value={fields.cursorParameter} placeholder="after"
        readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath === '/options/cursorParameter' || !!issues.cursorParameter}
        hint={issues.cursorParameter ?? '下一页请求在 URL 中传入的位置参数。'} onChange={e=>change({ cursorParameter: e.target.value })}/>
      {cursor && <TextInput label="下页游标字段" name="nextCursorPath" value={fields.nextCursorPath} placeholder="page.next"
        readOnly={readOnly} spellCheck={false} aria-invalid={fieldPath === '/options/nextCursorPath' || !!issues.nextCursorPath}
        hint={issues.nextCursorPath ?? '末页返回 null 或空字符串。单页时游标两项留空。'} onChange={e=>change({ nextCursorPath: e.target.value })}/>}
      {(p.mode || p.sizeKey || p.size) && <>
        <TextInput label="每页笔数参数" name="sizeKey" readOnly={readOnly} value={p.sizeKey ?? ''} onChange={e=>update({sizeKey:e.target.value.trim()})}/>
        <TextInput label="每页笔数" name="pageSize" type="number" min={1} max={50000} readOnly={readOnly} value={p.size ?? ''} onChange={e=>update({size:e.target.value ? Number(e.target.value) : undefined})}/>
      </>}
      <TextInput label="总笔数字段" name="pageTotal" placeholder="data.total" value={p.total ?? ''} readOnly={readOnly} onChange={e=>update({total:e.target.value.trim()})}/>
      <TextInput label="快照版本字段" name="pageSnapshot" placeholder="data.snapshot" value={p.snapshot ?? ''} readOnly={readOnly} onChange={e=>update({snapshot:e.target.value.trim()})}/>
      <TextInput label="升序唯一键" name="pageKey" placeholder="id" value={p.key ?? ''} readOnly={readOnly} onChange={e=>update({key:e.target.value.trim()})}/>
    </div>
    {/* 完整性声明与输入表单分开，以换行小标注呈现，不占用字段网格。 */}
    <div className="paging-flags" role="group" aria-label="完整性声明">
      <label><input type="checkbox" checked={!!p.strict} disabled={readOnly} onChange={e=>update({strict:e.target.checked})}/> 严格校验完整性</label>
      <label><input type="checkbox" checked={!!p.immutable} disabled={readOnly} onChange={e=>update({immutable:e.target.checked})}/> 已确认范围封闭且数据不可变</label>
    </div>
    {issues.pagination && <p role="alert">{issues.pagination}</p>}
  </fieldset>
}
