import { ArrowRight, CheckCircle2, Database, CloudDownload, FilePenLine, GitFork, PenLine, ListFilter, Plus, Save, SquareTerminal, Table2 } from 'lucide-react'
import { useEffect, useState } from 'react'
import { admin, byName, collect, ensureSourceDatasets, formatTime, getTables, isAPITable, listSourceDatasets, permitted, type Field, type QueryInputFormats, type Source, type SourceTable } from './api'
import { Badge, Button, Card, ConfirmAction, ConfirmDialog, Empty, ErrorNotice, Guidance, Loading, PageHead, SearchInput, Select, Success, TableScroll, TextInput, useLoad } from './ui'
import { SearchSelect } from './SearchSelect'
import { inputFormatHint } from './FixedQueryInputs'
import { OwnerTransfer } from './WorkspaceAdmin'
import type { CenterProps } from './Centers'
import { parseParameterInteger, type ParameterAsset } from './parameterAssetConfig'
import { comparisonName, comparisonOptions, DatasetPreview, multiValueOperator, ValuesInput, type TrialParameters } from './DatasetPreview'
import { SQLDatasetForm, SQLParameters, type SQLDefinition } from './SQLDataset'

/** rightFieldId：与同一数据集内另一同类型字段比较。 */
type Condition = {all?: Condition[]; any?: Condition[]; fieldId?: string; operator?: string; value?: unknown; parameter?: string; valueSource?: string; rightFieldId?: string}
type Column = {id: string; name: string; unit?: string; description?: string}
type Spec = {
  code: string; name: string; parent: string; kind: 'base'|'filtered'|'sql'|'processed'; fields: Column[]
  category?: string; description?: string; tags?: string; filter?: Condition; inputs?: Record<string,unknown>
  /** 从对外参数中移除的字段标识；对外参数默认是全部已选字段，接口为全部入参。 */
  externalExcluded?: string[]
  sql?: SQLDefinition
}
type Asset = Spec & {table: SourceTable; chain: string; revision: number; created: string; parents: string[]; owner: string}
// assist 为 DeerFlow 补齐结果：completed 已补齐，partial 有空白项，failed 报错，unavailable 未配置智能体。
type Assist = {status: 'completed'|'partial'|'failed'|'unavailable'; message?: string}
type Draft = Spec & {queryInputs?: string[]; queryInputFormats?: QueryInputFormats; assist?: Assist}
/** 可见的下游引用。分析单元区分草稿是否仍在引用，以及是否已发布。 */
type DatasetReference = { kind: 'scenes' | 'datasets' | 'workflows'; code: string; name: string; id?: string; draft?: boolean; published?: boolean }
type Entry = {asset: Asset; parentNames: string[]; sourceName: string; sourceManageable?: boolean; children?: string[]; references?: DatasetReference[]; restrictedChildren?: boolean; editable: boolean; available: boolean; previewParameters?: TrialParameters; queryInputs?: string[]; queryInputFormats?: QueryInputFormats}
// 直取：来源对象经自动补齐、人工确认后生成，一个来源对象只保留一份；定制：基于已有数据集追加过滤；
// SQL：在选定的数据库上编写查询，自行定义参数与输出字段；加工：由流程发布。
const kinds = {base:'直取',filtered:'定制',sql:'SQL',processed:'加工'}
const methods = {base:'直取 · 从数据源获取', filtered:'定制 · 基于已有数据集', sql:'SQL · 编写查询语句', processed:'加工 · 由流程发布'}

/** 保留小数精度，整数和布尔参数使用引擎约定的 JSON 类型。 */
function literal(text: string, type?: string) {
  if (!text) return undefined
  if (type === 'integer') return parseParameterInteger(text) ?? text
  return type === 'boolean' ? text === 'true' : text
}

/** 递归编辑条件组，用户切换字段或取值来源时丢弃失效参数，避免隐式扩大过滤范围。 */
function Filters({fields, assets, value, change, depth = 0}: {
  fields: Field[]; assets: ParameterAsset[]; value?: Condition; change: (v?: Condition) => void; depth?: number
}) {
  const mode = value?.any ? 'any':'all'
  const rows: Condition[] = value?.[mode] ?? (value ? [value] : [])
  const write = (next: Condition[]) => change(next.length ? {[mode]:next} : undefined)
  const blank = {fieldId: fields[0]?.fieldId,operator:fields[0]?.type==='stringList'?'isNotNull':'eq'}
  return <div className="hub-filter">
    <div className="actions filter-mode">
      <Select label="条件组合" value={mode} onChange={e=>change({[e.target.value]:rows})}>
        <option value="all">全部满足（且）</option><option value="any">任意满足（或）</option></Select>
      <Button onClick={()=>write([...rows,blank])}><Plus size={16} aria-hidden />添加条件</Button>
      {depth < 5 && <Button onClick={()=>write([...rows,{any:[blank]}])}><Plus size={16} aria-hidden />添加条件组</Button>}
    </div>
    {rows.map((row,i)=>{
      const replace = (next?:Condition) => write(next ? rows.map((old,j)=>i===j?next:old) : rows.filter((_,j)=>i!==j))
      if (row.any || row.all) return <Filters key={i} fields={fields} assets={assets} value={row} depth={depth+1} change={replace}/>
      const field = fields.find(f=>f.fieldId===row.fieldId)
      const op = row.operator ?? 'eq'
      const noValue = op === 'isNull' || op === 'isNotNull'
      const choices = assets.filter(a=>a.type===field?.type && (!a.shape || a.shape==='scalar'))
      const shared = row.valueSource==='shared' ? choices.find(a=>a.parameterId===row.parameter) : undefined
      // 与当前字段同类型的其他字段，可作为字段间比较的右侧。
      const peers = fields.filter(f=>f.fieldId!==row.fieldId && f.type===field?.type)
      const mode = row.rightFieldId!==undefined ? 'field' : row.valueSource||''
      const multi = multiValueOperator(op)
      return <div className="hub-line" key={i}>
        <Select label="条件字段" value={row.fieldId} onChange={e=>replace({fieldId:e.target.value,operator:fields.find(f=>f.fieldId===e.target.value)?.type==='stringList'?'isNotNull':'eq'})}>
          {fields.map(f=><option key={f.fieldId} value={f.fieldId}>{f.alias || f.fieldId}</option>)}</Select>
        {/* 切换比较方式时保留取值方式（比较字段、统一参数），只清空固定值；为空/非空不需要取值，一并清除。 */}
        <Select label="比较方式" value={op} onChange={e=>{
          const operator=e.target.value
          // 多值运算符只能填固定值；单值与多值之间切换时清空取值，避免把单值误当列表。
          if (operator==='isNull'||operator==='isNotNull'||multiValueOperator(operator)) replace({fieldId:row.fieldId,operator})
          else replace({fieldId:row.fieldId,operator,rightFieldId:row.rightFieldId,valueSource:row.valueSource,parameter:row.parameter,
            value:multiValueOperator(op)?undefined:row.value})
        }}>
          {comparisonOptions(field?.type).map(([k,n])=><option key={k} value={k}>{n}</option>)}</Select>
        {!noValue && <>
          {/* 取值方式：固定值、同一数据集内的同类型字段（rightFieldId）或统一参数。
              数据集没有局部参数定义（局部参数属于分析单元），不提供局部参数。 */}
          <Select label="取值方式" value={mode} onChange={e=>{
            const next=e.target.value
            if (next==='field') replace({fieldId:row.fieldId,operator:op,rightFieldId:peers[0]?.fieldId??''})
            else replace({fieldId:row.fieldId,operator:op,valueSource:next||undefined})
          }}>
            <option value="">固定值</option>{!multi && <><option value="field">字段</option><option value="shared">统一参数</option></>}</Select>
          {mode==='field' && <Select label="比较字段" value={row.rightFieldId||''} onChange={e=>replace({fieldId:row.fieldId,operator:op,rightFieldId:e.target.value})}>
            <option value="">{peers.length?'请选择':'暂无同类型字段'}</option>{peers.map(f=><option key={f.fieldId} value={f.fieldId}>{f.alias || f.fieldId}</option>)}</Select>}
          {row.valueSource==='shared' && <Select label="统一参数" value={row.parameter || ''} onChange={e=>replace({...row,parameter:e.target.value,value:undefined})}>
            <option value="">{choices.length?'请选择':'暂无同类型参数'}</option>{choices.map(a=><option key={a.parameterId} value={a.parameterId}>{a.name} · {a.code}</option>)}</Select>}
          {mode==='field' ? null : multi && !row.valueSource ?
            <ValuesInput label="条件值" values={Array.isArray(row.value)?row.value.map(String):[]}
              change={next=>replace({...row,value:next.length?next.map(v=>literal(v,field?.type)):undefined})}/> :
            shared?.default != null ? <span>默认值 {String(shared.default)}</span> : field?.type==='boolean' ?
            <Select label="布尔值" value={String(row.value??'')} onChange={e=>replace({...row,value:literal(e.target.value,'boolean')})}><option value="">请选择</option><option value="true">是</option><option value="false">否</option></Select> :
            <TextInput label={row.valueSource?'默认值':'条件值'} type={field?.type==='date'?'date':'text'} value={String(row.value??'')} onChange={e=>replace({...row,value:literal(e.target.value,field?.type)})}/>}
        </>}
        <Button data-danger onClick={()=>replace()}>移除</Button>
      </div>
    })}
  </div>
}

/** 来源清单使用物理关系名定位。首次选中未登记的表时只同步字段。 */
function relation(t: SourceTable) {
  // 同一接口下多个数组共用 URL，只能按登记标识区分。数据库表仍按模式和表名定位。
  return isAPITable(t) ? t.tableId : (t.schema||'')+'.'+(t.table||t.tableId)
}

/** 保留结构化默认值的 JSON 文本，避免编辑时变成逗号串或对象占位符。 */
function defaultInputText(value: unknown) {
  return value != null && typeof value === 'object' ? JSON.stringify(value) : String(value ?? '')
}

/** 仅发送允许编辑的配置，排除当前资产的权限、血缘和执行快照。 */
function assetSpec(a: Asset): Spec {
  const {code,name,kind,parent,fields,description,category,tags,filter,inputs,externalExcluded}=a
  return {code,name,kind,parent,fields,description,category,tags,filter,inputs,externalExcluded}
}

/** 展开当前条件树，区分临时可填的参数和保存时必须具备的默认值。 */
function filterInputs(filter: Condition | undefined, fields: Field[], assets: ParameterAsset[], inherited?: TrialParameters) {
  const parameters = {...inherited}
  let needsDefault = false
  /** 统一参数在定义中存资产标识，在预览请求中使用业务编码。 */
  function visit(c: Condition) {
    for (const child of c.all || c.any || []) visit(child)
    if (!c.parameter) return
    const field = fields.find(f=>f.fieldId===c.fieldId)
    const asset = c.valueSource==='shared' ? assets.find(a=>a.parameterId===c.parameter) : undefined
    const code = c.valueSource==='local' ? c.parameter : asset?.code
    if (!field || !code) return
    const required = (asset?.default ?? c.value) == null
    needsDefault ||= required
    parameters[code] = {type:field.type, required:required||parameters[code]?.required}
  }
  if (filter) visit(filter)
  return {parameters,needsDefault}
}

/** 直取的业务定义由 DeerFlow 预先补齐，人工核对、修改或补全空白项后再保存；编码固定不可改。只读模式用于详情页和定制。 */
type Profile = Pick<Spec,'name'|'category'|'tags'|'description'>

/**
 * 业务定义卡片。表单模式（patch）下全部可编辑；详情模式默认只读，提供 save 时卡片右上角有“编辑”，
 * 点开后名称、分类、标签、说明都可就地修改，保存只提交改动项，所有修订同步更新、不产生新修订。
 * 编码是稳定标识，任何模式下都不可改。
 */
function BusinessDefinition({spec,revision,patch,assist,save}: {spec:Spec; revision?:boolean; patch?:(change:Partial<Spec>)=>void; assist?:Assist; save?:(changes:Partial<Profile>)=>Promise<void>}) {
  const [draft,setDraft] = useState<Profile>()
  const [saving,setSaving] = useState(false)
  const [saveError,setSaveError] = useState<unknown>()
  const editing = draft!==undefined
  const values: Profile = draft || spec
  /** 表单模式写回草稿；详情编辑模式只改本卡片的临时值。 */
  const change = (c: Partial<Profile>) => patch ? patch(c) : setDraft(d=>d && {...d,...c})
  const keys = ['name','category','tags','description'] as const
  const changed = draft ? Object.fromEntries(keys.filter(k=>(draft[k]||'').trim()!==(spec[k]||'')).map(k=>[k,(draft[k]||'').trim()])) as Partial<Profile> : {}
  /** 只提交有变化的项；失败时保留输入并展示原因。 */
  async function submit() {
    if (!save || !draft) return
    setSaving(true); setSaveError(undefined)
    try { await save(changed); setDraft(undefined) }
    catch (e) { setSaveError(e) }
    finally { setSaving(false) }
  }
  const badge = assist && !revision && (assist.status==='completed'
    ? <Badge tone="primary">DeerFlow 已补齐 · 待确认</Badge>
    : <Badge tone="warning">{assist.status==='partial'?'部分补齐 · 待人工补全':'待人工补全'}</Badge>)
  const actions = patch ? badge : save && (editing
    ? <><Button onClick={()=>{setDraft(undefined);setSaveError(undefined)}}>取消</Button>
        <Button primary busy={saving} disabled={!Object.keys(changed).length || !values.name.trim()} onClick={submit}><Save size={16} aria-hidden/>保存</Button></>
    : <Button onClick={()=>setDraft({name:spec.name,category:spec.category||'',tags:spec.tags||'',description:spec.description||''})}><PenLine size={16} aria-hidden/>编辑</Button>)
  return <Card icon={FilePenLine} title="业务定义" actions={actions}
    help={save ? '名称、分类、标签和说明可随时修改，所有修订同步更新，不生成新修订；编码不可修改。' : undefined}>
    {assist?.message && !revision && <Guidance tone={assist.status==='partial'?'info':'warning'}>{assist.message}</Guidance>}
    {saveError!==undefined && <ErrorNotice error={saveError}/>}
    {patch || editing ? <div className="hub-grid">
      <TextInput label="数据集名称" required maxLength={40} value={values.name} disabled={!patch && spec.kind==='processed'}
        hint={!patch && spec.kind==='processed' ? '加工结果的名称随来源定义，不能在此修改' : undefined} onChange={e=>change({name:e.target.value})}/>
      <TextInput label="数据集编码" disabled value={spec.code}/>
      <TextInput label="分类" value={values.category||''} onChange={e=>change({category:e.target.value})}/>
      <TextInput label="标签" value={values.tags||''} onChange={e=>change({tags:e.target.value})}/>
      <TextInput label="业务说明" value={values.description||''} onChange={e=>change({description:e.target.value})}/>
    </div> : <dl className="dataset-definition">
      <div><dt>数据集名称</dt><dd>{spec.name}</dd></div>
      <div><dt>数据集编码</dt><dd><code>{spec.code}</code></dd></div>
      <div><dt>分类</dt><dd>{spec.category || '—'}</dd></div>
      <div><dt>标签</dt><dd>{spec.tags || '—'}</dd></div>
      <div><dt>业务说明</dt><dd>{spec.description || '—'}</dd></div>
    </dl>}
  </Card>
}

/** 用上游标识隔离草稿状态。只在首次装载时合并建议与已有修订，编辑和重新勾选不会丢失已确认的元数据。 */
function DatasetDefinition({base,root,csrf,navigate,setDirty,link,old,current,draft:{queryInputs,queryInputFormats,assist,...draft},parent,setBusy}: CenterProps & {
  old?: Asset; current: SourceTable; draft: Draft; parent?: Entry; setBusy:(busy:boolean)=>void
}) {
  const filtered = draft.kind==='filtered'
  // 接口没有可控参数时仍保留空列表，不能退回到使用响应字段作为请求入参。
  const paths = isAPITable(current) ? queryInputs || [] : undefined
  const editingSameParent = old?.parent===draft.parent
  const assets = useLoad(signal=>filtered ? collect<ParameterAsset>(base+'/parameter-assets',signal) : Promise.resolve([]),base+filtered)
  const [form,setForm] = useState<Spec>(()=>{
    if (!old) return draft
    if (!editingSameParent) return {...assetSpec(old),kind:draft.kind,parent:draft.parent,fields:draft.fields,inputs:undefined,filter:undefined}
    const known = new Set(old.fields.map(f=>f.id))
    return {...assetSpec(old),fields:[...old.fields,...draft.fields.filter(f=>!known.has(f.id))]}
  })
  const [excluded,setExcluded] = useState(()=>new Set(editingSameParent
    ? draft.fields.filter(f=>!old?.fields.some(c=>c.id===f.id)).map(f=>f.id) : []))
  const [search,setSearch] = useState('')
  const [saving,setSaving] = useState(false)
  const [error,setError] = useState<unknown>()
  const byId = new Map((current.fields||[]).map(f=>[f.fieldId,f]))
  const fields = draft.fields.flatMap(col=>byId.get(col.id) || [])
  const columns = new Map(form.fields.map(f=>[f.id,f]))
  const kept = form.fields.filter(c=>!excluded.has(c.id))
  // 只保留仍在所选字段中的对外参数移除项，取消保留的字段不再记作移除。
  const externalExcluded = (form.externalExcluded||[]).filter(id=>kept.some(c=>c.id===id))
  const spec = {...form,fields:kept,externalExcluded:externalExcluded.length?externalExcluded:undefined}
  const output = spec.fields.flatMap(c=>{
    const field = byId.get(c.id)
    return field ? [{...field,alias:c.name.trim() || field.alias}] : []
  })
  const names = spec.fields.map(c=>c.name.trim())
  const invalidNames = names.some(n=>!n || n==='__rowKey' || Array.from(n).length>80) || new Set(names).size!==names.length
  const missing = !spec.fields.length || output.length!==spec.fields.length || invalidNames || filtered&&!spec.filter
  const {parameters,needsDefault} = filterInputs(spec.filter,fields,assets.data||[],parent?.previewParameters)
  const visible = fields.filter(f=>[f.alias,f.columnName,f.fieldId,columns.get(f.fieldId)?.name].join(' ').toLowerCase().includes(search.trim().toLowerCase()))

  /** 修改字段内容或范围后标记为未保存，保存时直接提交当前所选字段。 */
  function patch(changes: Partial<Spec>) {
    setForm(prev=>({...prev,...changes}))
    setError(undefined)
    setDirty(true)
  }
  /** 保留完整草稿及字段顺序，只在预览和保存时排除未选列。 */
  function select(next: Set<string>) {
    setExcluded(next)
    setError(undefined)
    setDirty(true)
  }
  /** 直取新建时发送人工确认后的完整业务定义；定制新建发送上游、字段、条件和可编辑的业务资料，编码由服务端分配。 */
  async function save() {
    setBusy(true)
    setSaving(true)
    setError(undefined)
    try {
      const {kind,parent,fields,inputs,filter,externalExcluded,name,category,tags,description} = spec
      const definition = old || !filtered ? spec : {kind,parent,fields,inputs,filter,externalExcluded,name,category,tags,description}
      const a = await admin<Asset>(base+'/datasets',{method:'POST',csrf,body:{spec:definition,previous:old?.table.tableId}})
      setDirty(false)
      // 创建或修订成功后回到数据集清单，由清单顶部提示保存结果并提供详情入口。
      navigate(root+'/datasets?saved='+encodeURIComponent(a.table.tableId),{force:true})
    } catch(e) {
      setError(e)
    } finally {
      setSaving(false)
      setBusy(false)
    }
  }

  return <>
    <BusinessDefinition spec={spec} revision={!!old} patch={patch} assist={assist}/>
    <Card className="dataset-columns" icon={Table2} title="业务字段"
      subtitle={'数据字段已选 '+spec.fields.length+' / '+fields.length} help="请核对名称、单位和说明，单位不适用时可留空。" actions={<>
      <SearchInput label="搜索字段" value={search} onChange={e=>setSearch(e.target.value)} placeholder="字段或别名"/>
      <Button onClick={()=>select(new Set())}>全选</Button>
      <Button onClick={()=>select(new Set(form.fields.map(c=>c.id)))}>清空选择</Button></>}>
      {visible.length ? <TableScroll label="业务字段"><table><thead><tr><th>保留</th><th>上游字段</th><th>业务名称</th><th>单位</th><th>说明</th></tr></thead><tbody>
        {visible.map(f=>{
          const col = columns.get(f.fieldId)!
          const selected = !excluded.has(f.fieldId)
          const title = f.alias || f.columnName || f.fieldId
          return <tr key={f.fieldId} aria-selected={selected}>
            <td><input type="checkbox" checked={selected} aria-label={'保留 '+title} onChange={e=>{
              const next = new Set(excluded)
              if (e.target.checked) next.delete(f.fieldId)
              else next.add(f.fieldId)
              select(next)
            }}/></td>
            <td>{title}<small className="subline">{f.columnName||f.fieldId} · {f.type}</small></td>
            {(['name','unit','description'] as const).map((k,i)=><td key={k} data-label={['业务名称','单位','说明'][i]}>
              <input aria-label={title+['业务名称','单位','说明'][i]} className="hub-cell" disabled={!selected}
                value={col[k]||''} placeholder={k==='unit'?'无单位':undefined}
                onChange={e=>patch({fields:form.fields.map(c=>c.id===f.fieldId?{...c,[k]:e.target.value}:c)})}/>
            </td>)}
          </tr>
        })}
      </tbody></table></TableScroll> : <Empty kind="filter">没有匹配的字段。</Empty>}
      {invalidNames && <Guidance tone="warning">业务名称须非空且不重复，最长 80 个字符，不能使用 __rowKey。</Guidance>}
      {output.length!==spec.fields.length && <Guidance tone="warning">上游字段已变更，请重新选择需要保留的字段。</Guidance>}
    </Card>
    <DatasetPreview base={base} csrf={csrf} body={{spec}} fields={output} parameters={parameters} disabled={missing} queryInputs={paths} queryInputFormats={queryInputFormats}
      external={spec.externalExcluded} onExternalChange={paths ? undefined : next=>patch({externalExcluded:next})}
      parameterFields={!filtered && !!paths?.length && <details>
        <summary>接口默认值（可选，随数据集保存）</summary>
        <div className="hub-grid">{paths.map(p=><TextInput label={'默认值 '+p} key={p} value={defaultInputText(spec.inputs?.[p])} hint={inputFormatHint(queryInputFormats?.[p])}
          onChange={e=>patch({inputs:{...spec.inputs,[p]:e.target.value||undefined}})}/>)}</div>
      </details>}
      filterFields={filtered && <>
        <ErrorNotice error={assets.error} retry={assets.reload}/>
        <Filters fields={fields} assets={assets.data||[]} value={spec.filter} change={filter=>patch({filter})}/>
        {needsDefault && <Guidance tone="warning">可先填写试算参数预览。保存前请补齐过滤条件的默认值。</Guidance>}
      </>}/>
    <ErrorNotice error={error}/>
    <div className="actions dataset-submit">{link(root+'/datasets','取消')}
      <Button busy={saving} primary disabled={missing || needsDefault || !spec.name.trim()} onClick={save}
        tooltip={!spec.name.trim() ? '请填写数据集名称' : undefined}>
        <Save size={16} aria-hidden />{old?'保存修改':'创建数据集'}</Button>
    </div>
  </>
}

/** 来源直达、目录新建及创建修订共用一个选择器。只对选定的已登记上游读取建议，不执行数据查询。 */
function DatasetForm(props: CenterProps & {entries: Entry[]}) {
  const {base,root,csrf,query,entries,setDirty,link} = props
  const old = entries.find(e=>e.asset.table.tableId===query.get('edit'))?.asset
  const [mode,setMode] = useState<'base'|'filtered'|'sql'>(old ? (old.kind==='sql' ? 'sql' : old.kind==='filtered' ? 'filtered' : 'base')
    : query.has('parent') || query.get('new')==='filtered' ? 'filtered' : query.get('new')==='sql' ? 'sql' : 'base')
  const filtered = mode==='filtered'
  const statement = mode==='sql'
  // SQL 的字段来自语句，已保存后不能与其他方式互换。
  const modes = !old ? ['base','filtered','sql'] as const : old.kind==='sql' ? ['sql'] as const : ['base','filtered'] as const
  const [source,setSource] = useState(old?.table.sourceId || query.get('source') || '')
  const [picked,setPicked] = useState(query.get('relation') || '')
  const [parentId,setParentId] = useState(old?.parent || query.get('parent') || '')
  const [loaded,setLoaded] = useState<SourceTable>()
  const [busy,setBusy] = useState(false)
  const [error,setError] = useState<unknown>()
  const [edited,setEdited] = useState(false)
  const [pending,setPending] = useState<() => void>()
  // 连接管理与数据使用是两种不同的权限。非持有人只复用分析单元可见的登记结果，
  // 不请求连接详情、库表发现或同步。业务修订只能通过“定制”选用。
  const sources = useLoad(signal=>collect<Source>(base+'/sources',signal),base)
  const tables = useLoad(signal=>getTables(base,signal),base)
  const managed = (sources.data || []).filter(s=>s.status!=='disabled').sort((a,b)=>byName(a.name,b.name))
  const databases = managed.filter(s=>['mysql','oracle','starrocks'].includes(s.connectorType))
  const database = databases.find(s=>s.sourceId===source)
  const ownSource = managed.some(s=>s.sourceId===source)
  const managedIds = new Set(sources.data?.map(s=>s.sourceId))
  const shared = (tables.data || []).filter(t=>!t.assetKind && t.fields?.length && !managedIds.has(t.sourceId))
  const sharedNames = new Map(shared.map(t=>[t.sourceId,t.sourceName]))
  const inventory = useLoad(signal=>mode==='base' && ownSource ? listSourceDatasets(base,source,'',signal) : Promise.resolve([]),
    JSON.stringify([base,source,mode,ownSource]))
  const choices = ownSource ? (inventory.data || []).filter(t=>t.sourceId===source) : shared.filter(t=>t.sourceId===source)
  const loading = sources.loading || tables.loading
  const parent = filtered ? entries.find(e=>e.asset.table.tableId===parentId) : undefined
  // 直取与来源对象一一对应：按上游标识找出已生成的直取集（修订自身时跳过同编码），已有的不能再生成。
  const direct = new Map(entries.filter(e=>e.asset.kind==='base' && e.asset.code!==old?.code).map(e=>[e.asset.parent,e]))
  const target = choices.find(t=>picked ? relation(t)===picked : parentId ? t.tableId===parentId : choices.length===1 && (!ownSource || isAPITable(t)))
  const current = statement ? undefined : filtered ? parent?.asset.table : loaded || target
  const existing = !filtered && current?.tableId ? direct.get(current.tableId) : undefined
  const id = existing ? undefined : current?.tableId
  // 编辑已保存的数据集且上游未变：沿用已保存的业务资料，只取上游字段清单，不再请 DeerFlow 补齐；
  // 新建或改选了上游才需要补齐。
  const keepSaved = !!old && old.parent===id
  const draft = useLoad(signal=>id ? admin<Draft>(base+'/datasets/draft?parent='+encodeURIComponent(id)+(keepSaved?'&assist=0':''),{signal}) : Promise.resolve(undefined),base+'/'+id+keepSaved)
  useEffect(()=>()=>setDirty(false),[setDirty])

  /** 浏览上游不改动业务定义。只有切换会丢失编辑内容时才请求确认，取消后保留原表单。 */
  function reset(next: {mode?: typeof mode; source?: string; parent?: string; relation?: string}) {
    const apply = () => {
      setLoaded(undefined)
      setPicked(next.relation || '')
      setParentId(next.parent || '')
      setMode(next.mode ?? mode)
      setSource(next.source ?? source)
      setError(undefined)
      setPending(undefined)
      setEdited(false)
      setDirty(false)
    }
    if (edited) setPending(()=>apply)
    else apply()
  }
  /** 未登记的表需先经来源服务鉴权并装载结构。 */
  async function sync() {
    if (!ownSource || !target?.table) return
    setBusy(true)
    setError(undefined)
    try {
      const [item] = await ensureSourceDatasets(base,source,csrf,{items:[{schema:target.schema||'',table:target.table,name:target.name}]})
      if (!item?.tableId) throw new Error('当前关系没有可读字段。')
      setLoaded(item)
    } catch(e) {
      setError(e)
    } finally {
      setBusy(false)
    }
  }
  if (query.has('edit')&&!old) return <Empty>数据集已不可用。</Empty>
  return <>
    <PageHead title={old?'编辑数据集':'新建数据集'} breadcrumb={link(root+'/datasets','数据集目录')}
      help={old?'可修改名称、业务字段和过滤条件，保存后生成新修订，旧修订保留可查。':'直取：选择来源对象后自动补齐业务定义和字段说明，人工确认后生成，每个来源对象只能生成一份。定制：基于已有数据集，额外追加数据过滤条件。SQL：选择数据库后编写查询语句，自行定义参数和输出字段。'}/>
    <fieldset disabled={busy} className="hub-stack hub-fieldset">
      <Card icon={Database} title="获取方式">
        <div className="hub-stack"><div className="hub-grid dataset-methods">
          {modes.map(k=><button className="hub-tile" type="button" key={k} aria-pressed={mode===k}
            onClick={()=>{if (mode!==k) reset({mode:k})}}>
            <strong>{k==='base'?<Database size={20} aria-hidden />:k==='sql'?<SquareTerminal size={20} aria-hidden />:<ListFilter size={20} aria-hidden />}{methods[k]}<CheckCircle2 size={18} aria-hidden /></strong>
            <span>{k==='base'?'从表、视图或接口直接获取，自动补齐信息后人工确认生成。':k==='sql'?'选择数据库后编写查询，定义对外参数和输出字段。':'继承已有数据集的字段，额外增加数据过滤。'}</span></button>)}
        </div>
        {statement ? <>
          <Select label="数据源" value={source} disabled={loading||!!old} onChange={e=>reset({source:e.target.value})}>
            <option value="">选择数据库</option>{databases.map(s=><option key={s.sourceId} value={s.sourceId}>{s.name} · {s.connectorType}</option>)}</Select>
          {loading && <Loading label="正在读取可选来源"/>}
          <ErrorNotice error={sources.error} retry={sources.reload}/>
          {!loading && !sources.error && !databases.length && <Guidance>还没有可用的数据库数据源。请先在「数据源」中添加 MySQL、Oracle 或 StarRocks 连接，接口数据源不支持编写 SQL。</Guidance>}
          {!loading && !!source && !!databases.length && !database && <Guidance tone="warning">当前数据源已停用、不是数据库，或不由你负责，不能编写 SQL。</Guidance>}
        </> : filtered ? entries.some(e=>e.available) ? <SearchSelect label="上游数据集" placeholder="选择已有数据集与修订" searchHint="输入名称或编码搜索"
          value={parentId} onChange={value=>reset({parent:value})}
          // 同名的不同修订都可选，版本号放在名称中，选中收起后仍能分辨。
          options={entries.filter(e=>e.available).map(({asset:a})=>({value:a.table.tableId,label:a.name+' · v'+a.revision,detail:a.code}))}/>
          : <Guidance>还没有可定制的数据集。请先选择「直取」，从数据源生成数据集。</Guidance> :
          <><div className="hub-line"><Select label="数据源" value={source} disabled={loading} onChange={e=>reset({source:e.target.value})}>
            <option value="">选择来源</option>{managed.map(s=><option key={s.sourceId} value={s.sourceId}>{s.name} · {s.connectorType}</option>)}
            {[...sharedNames].map(([key,name])=><option key={key} value={key}>{name} · 已授权</option>)}</Select>
            <SearchSelect label="物理表、视图或接口" placeholder="选择来源对象" searchHint="输入名称或表名搜索" disabled={!source||loading||inventory.loading||!choices.length}
              value={picked || (current ? relation(current):'')} onChange={value=>reset({relation:value})}
              options={choices.map(t=>({value:relation(t) || '',label:t.name || t.table || t.tableId || '',
                // 名称取自数据库说明时，同时给出物理表名，便于核对和按表名搜索。
                detail:!isAPITable(t)&&t.table ? [t.schema,t.table].filter(Boolean).join('.') : undefined,
                note:t.tableId&&direct.has(t.tableId)?'已生成':t.tableId||loaded&&relation(loaded)===relation(t)?undefined:'待加载字段'}))}/>
            {/* 未登记的表必须先加载字段才能继续：用主按钮加图标突出，并在下方说明下一步。 */}
            {ownSource && target && !current?.tableId && <Button primary busy={busy} onClick={sync}><CloudDownload size={16} aria-hidden/>加载字段</Button>}
          </div>
          {ownSource && target && !current?.tableId && !busy && <Guidance className="dataset-load-hint">
            「{target.name || target.table}」尚未加载字段。点击右侧「加载字段」读取表结构，之后会自动补齐业务名称和说明。</Guidance>}
          {(loading || inventory.loading) && <Loading label="正在读取可选来源"/>}
          <ErrorNotice error={sources.error||tables.error||inventory.error} retry={sources.error?sources.reload:tables.error?tables.reload:inventory.reload}/>
          {!loading && !inventory.loading && !sources.error && !tables.error && !inventory.error &&
            (source ? !choices.length : !managed.length && !sharedNames.size) &&
            <Guidance>暂无可选数据。请联系数据负责人核对授权和已加载的字段，或选择其他可用来源。</Guidance>}
          {existing && <Guidance tone="warning">该来源对象已生成直取数据集「{existing.asset.name}」，不能重复生成。
            <span className="actions">{link(root+'/datasets?id='+existing.asset.table.tableId,'查看数据集')}
              {existing.available && <Button onClick={()=>reset({mode:'filtered',parent:existing.asset.table.tableId})}>基于它定制</Button>}</span></Guidance>}</>}
        <ErrorNotice error={error}/>
        </div>
      </Card>
      {statement && database && <SQLDatasetForm key={source} {...props} source={source} old={old?.sql ? {...old,sql:old.sql} : undefined}
        setDirty={value=>{setEdited(value);setDirty(value)}} setBusy={setBusy}/>}
      {id && draft.loading && <Loading label={filtered ? undefined : '正在自动补齐业务名称和字段说明，通常需要数十秒'}/>}
      {id && <ErrorNotice error={draft.error} retry={draft.reload}/>}
      {current && id && draft.data?.parent===id && <DatasetDefinition key={id} {...props} draft={draft.data}
        setDirty={value=>{setEdited(value);setDirty(value)}}
        current={current} parent={parent} old={old} setBusy={setBusy}/>}
    </fieldset>
    <ConfirmDialog open={!!pending} title="切换数据来源？" description="切换后将清除未保存的字段和条件。取消可继续编辑。"
      danger confirmLabel="放弃改动并切换" onConfirm={()=>pending?.()} onDismiss={()=>setPending(undefined)}/>
  </>
}

/** 将已经保存的条件组还原为可阅读的说明，保留嵌套的且或关系与参数默认值。 */
function savedCondition(c:Condition, fields:Field[]):string {
  const group = c.any || c.all
  if (group) return '（'+group.map(child=>savedCondition(child,fields)).join(c.any?' 或 ':' 且 ')+'）'
  const field = fields.find(f=>f.fieldId===c.fieldId)
  const right = c.rightFieldId ? fields.find(f=>f.fieldId===c.rightFieldId) : undefined
  const value = Array.isArray(c.value) ? c.value.map(String).join('、') : c.rightFieldId ? '字段 '+(right?.alias || c.rightFieldId)
    : c.parameter ? (c.valueSource==='shared'?'统一参数':'参数 '+c.parameter)+(c.value==null?'':'（默认 '+String(c.value)+'）') : String(c.value??'')
  return [field?.alias || c.fieldId,comparisonName(c.operator||'eq'),value].filter(Boolean).join(' ')
}

/** 上游可逐层追溯，修订可独立打开，删除必须先解除所有依赖。 */
export function DatasetCatalog(props: CenterProps) {
  const {base,csrf,query,root,link,navigate,capabilities}=props
  const path=base+'/datasets'
  const href=root+'/datasets'
  const result=useLoad(signal=>collect<Entry>(path,signal),path)
  const [search,setSearch]=useState('')
  const [kind,setKind]=useState('')
  const [history,setHistory]=useState(false)
  const entries=result.data||[]
  const write=permitted(capabilities,'source.create')
  const latestRevisions=new Map<string,number>()
  for(const {asset} of entries) latestRevisions.set(asset.code,Math.max(asset.revision,latestRevisions.get(asset.code)??0))
  const latest=(a:Asset)=>latestRevisions.get(a.code)===a.revision
  const current=entries.find(e=>e.asset.table.tableId===query.get('id'))
  if (result.loading) return <Loading/>
  if (result.error) return <ErrorNotice error={result.error} retry={result.reload}/>
  if (write && ['new','source','parent','edit'].some(k=>query.has(k))) return <DatasetForm {...props} entries={entries}/>
  if (query.has('id')&&!current) return <Empty action={link(href,'返回目录')}>数据集已失效或不可访问。</Empty>
  if (current) {
    const a=current.asset
    const id=a.table.tableId
    const parent = entries.find(e=>e.asset.table.tableId===a.parent)?.asset
    const method = methods[a.kind]
    // 可编辑：有写权限、是负责人或管理员、为最新修订；加工结果不可编辑。
    const editable = write&&current.editable&&latest(a)&&a.kind!=='processed'
    return <>
      <PageHead title={a.name} breadcrumb={link(href,'数据集目录')} status={<Badge tone={current.available?'success':'warning'}>{kinds[a.kind]} · v{a.revision}</Badge>}
        description={a.code+' · '+formatTime(a.created)} actions={<>
          {current.available&&latest(a)&&permitted(capabilities,'scene.create')&&link(root+'/scenes/new?tab=scope&dataset='+encodeURIComponent(id),'用它新建分析单元')}
          {write&&current.available&&link(href+'?parent='+id,'基于此集定制')}
          {editable&&link(href+'?edit='+id,'编辑')}
          {permitted(capabilities,'content.transfer')&&<OwnerTransfer base={base} csrf={csrf} kind="datasets" code={id} ownerId={a.owner} onTransfer={result.reload}/>}
          {current.editable&& <ConfirmAction danger title="删除该修订？" description="有下游引用时无法删除。上游来源不受影响。" confirmLabel="确认删除" pendingLabel="删除中" action={async()=>{await admin(path+'/'+id,{method:'DELETE',csrf});navigate(href)}}>删除</ConfirmAction>}
        </>}/>
      {!current.available&&<Guidance tone="warning">上游结构、状态或授权已变更。请点“编辑”核对后保存。</Guidance>}
      <Card icon={GitFork} title="获取方式" subtitle={method+' · '+current.sourceName}>
        <div className="hub-stack"><div className="actions lineage">{a.parents.map((p,i)=>{
          // SQL 数据集直接读取数据库，上游显示数据源名称。
          const name=a.kind==='sql'?current.sourceName:current.parentNames[i]||p
          return <span key={p}>{entries.some(e=>e.asset.table.tableId===p) ? link(href+'?id='+p,name)
            : current.sourceManageable ? link(root+'/sources/'+a.table.sourceId,name) : name}</span>
        })} <ArrowRight size={18} aria-label="上游指向" /><b>{a.name}</b> <ArrowRight size={18} aria-label="下游指向" />
          {current.references?.length ? current.references.map(item => <span key={item.kind + item.code}>
            {item.kind === 'scenes' ? link(root + '/scenes/' + encodeURIComponent(item.code), '分析单元 · ' + item.name) : item.kind === 'datasets' && item.id ? link(href + '?id=' + item.id, '数据集 · ' + item.name) : '加工流程 · ' + item.name}
            {item.kind === 'scenes' && <> <Badge tone={item.published ? 'success' : 'neutral'}>{!item.draft ? '仅历史版本引用' : item.published ? '已发布' : '草稿'}</Badge></>}</span>)
            : !current.restrictedChildren && '暂无下游引用'}
          {current.restrictedChildren && <Badge>含受限引用</Badge>}</div>
          {a.chain && <details open={a.kind==='sql'}><summary>{a.kind==='sql'?'SQL 语句':'查看取数逻辑'}</summary><code className="hub-code">{a.chain}</code></details>}
          {/* 修订记录：当前修订以纯文字标注，不做成按钮；其他修订为文字链接，悬停才显示下划线。 */}
          <div className="revision-links"><span className="revision-links-label">修订记录</span>
            {entries.filter(e=>e.asset.code===a.code).map(({asset:v})=>{
              const text='v'+v.revision+' · '+formatTime(v.created)
              return v.table.tableId===a.table.tableId
                ? <span key={v.table.tableId} className="revision-current" aria-current="page">{text}（当前）</span>
                : <span key={v.table.tableId}>{link(href+'?id='+v.table.tableId,text)}</span>
            })}</div>
        </div>
      </Card>
      <BusinessDefinition spec={a} save={write&&current.editable&&latest(a) ? async changes=>{
        await admin(path+'/'+id,{method:'PATCH',csrf,body:changes}); result.reload()
      } : undefined}/>
      <Card icon={Table2} title="业务字段" subtitle={'数据字段 · '+a.fields.length}
        help={editable ? '字段、单位、说明、对外参数和过滤条件会影响数据，点“编辑”修改后保存为新修订。' : undefined}
        actions={editable && link(href+'?edit='+id,'编辑')}><TableScroll label="数据字段"><table className="business-fields-table"><thead><tr><th>业务字段</th><th>标识</th><th>类型</th><th>单位</th><th>说明</th></tr></thead><tbody>
        {a.fields.map((f,i)=><tr key={f.id}><td>{f.name}</td><td>{f.id}</td><td>{a.table.fields?.[i]?.type}</td><td>{f.unit||'—'}</td><td>{f.description||'—'}</td></tr>)}
      </tbody></table></TableScroll></Card>
      {a.sql && <SQLParameters parameters={a.sql.parameters} filters={a.sql.filters}/>}
      <DatasetPreview key={id} statement={!!a.sql} base={base} csrf={csrf} body={{id}} fields={a.table.fields||[]} parameters={current.previewParameters} external={a.externalExcluded}
        queryInputs={isAPITable(a.table)?current.queryInputs||[]:undefined} queryInputFormats={current.queryInputFormats}
        unavailable={!current.available}
        parameterFields={a.inputs && <div className="hub-grid">
          {Object.entries(a.inputs).map(([path,value])=><TextInput key={path} readOnly label={'默认值 '+path} value={defaultInputText(value)} hint={inputFormatHint(current.queryInputFormats?.[path])}/>)}
        </div>}
        savedFilter={a.filter && <Guidance>已保存的过滤条件　{savedCondition(a.filter,parent?.table.fields||[])}</Guidance>}/>
    </>
  }
  // 接口详情按物理结果限定目录，保留已有多份业务定义的选择权。
  const upstream=query.get('upstream')
  // 保存成功后跳回清单时带上新修订标识，用于顶部的保存提示。
  const saved=entries.find(e=>e.asset.table.tableId===query.get('saved'))
  const rows=entries.filter(({asset:a,sourceName})=>(!upstream || a.parent===upstream)&&(history||latest(a))&&(!kind||a.kind===kind)&&[a.name,a.code,a.category,a.tags,a.description,sourceName].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  return <>
    <PageHead title="数据集目录" help="直取：从数据源获取，自动补齐信息并人工确认后生成，每个来源对象一份。定制：基于已有数据集追加数据过滤。SQL：编写查询语句，自行定义参数和输出字段。加工结果由流程发布。" actions={<>{write&&<Button primary onClick={()=>navigate(href+'?new=base')}><Plus size={16} aria-hidden />新建数据集</Button>}</>}/>
    {saved && <Success>数据集「{saved.asset.name}」已保存。{link(href+'?id='+saved.asset.table.tableId,'查看详情')}</Success>}
    <Card icon={Table2} title={'数据集 · '+rows.length} actions={<>
      {upstream && link(href,'查看全部数据集')}
      <SearchInput label="搜索数据集" placeholder="名称、编码、来源或标签" value={search} onChange={e=>setSearch(e.target.value)}/>
      <Select label="类型" value={kind} onChange={e=>setKind(e.target.value)}><option value="">全部类型</option>{Object.entries(kinds).map(([k,v])=><option value={k} key={k}>{v}</option>)}</Select>
      <label className="check"><input type="checkbox" checked={history} onChange={e=>setHistory(e.target.checked)}/> 历史修订</label></>}>
      {rows.length?<TableScroll label="数据集"><table className="dataset-catalog-table"><thead><tr><th>数据集</th><th>来源与上游</th><th>类型</th><th className="numeric">字段</th><th className="numeric">修订</th><th className="numeric">引用</th><th>操作</th></tr></thead><tbody>{rows.map(({asset:a,sourceName,parentNames,children,restrictedChildren,available,editable})=><tr key={a.table.tableId}>
        <td>{link(href+'?id='+a.table.tableId,a.name)}<small className="subline">{[a.code,a.category,a.tags].filter(Boolean).join(' · ')}</small></td>
        <td>{sourceName}<small className="subline">{a.kind==='sql'?'SQL 语句':parentNames.join('、')}</small></td><td><Badge tone={available?'primary':'warning'}>{available?kinds[a.kind]:'上游不可用'}</Badge></td>
        <td className="numeric">{a.fields.length}</td><td className="numeric">v{a.revision}</td><td className="numeric">{restrictedChildren?'含受限引用':children?.length||0}</td><td><div className="actions">{link(href+'?id='+a.table.tableId,'详情与预览')}{write&&editable&&latest(a)&&a.kind!=='processed'&&link(href+'?edit='+a.table.tableId,'编辑')}{available&&write&&link(href+'?parent='+a.table.tableId,'定制')}</div></td>
      </tr>)}</tbody></table></TableScroll>:<Empty kind={entries.length?'filter':'empty'}>{entries.length?'没有匹配的数据集。':write?'还没有数据集。点击「新建数据集」选择已授权的来源，核对字段后即可创建。':'当前没有可用的数据集，请联系数据负责人核对授权。'}</Empty>}
    </Card>
  </>
}
