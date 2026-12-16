import { ArrowRight, CheckCircle2, Database, FilePenLine, GitFork, ListFilter, Plus, Save, Table2 } from 'lucide-react'
import { useEffect, useState } from 'react'
import { admin, collect, ensureSourceDatasets, formatTime, getTables, isAPITable, listSourceDatasets, permitted, type Field, type Source, type SourceTable } from './api'
import { Badge, Button, Card, ConfirmAction, ConfirmDialog, Empty, ErrorNotice, Guidance, Loading, PageHead, SearchInput, Select, Success, TableScroll, TextInput, useLoad } from './ui'
import { OwnerTransfer } from './WorkspaceAdmin'
import type { CenterProps } from './Centers'
import { parseParameterInteger, type ParameterAsset } from './parameterAssetConfig'
import { comparisonName, comparisonOptions, DatasetPreview, type TrialParameters } from './DatasetPreview'

type Condition = {all?: Condition[]; any?: Condition[]; fieldId?: string; operator?: string; value?: unknown; parameter?: string; valueSource?: string}
type Column = {id: string; name: string; unit?: string; description?: string}
type Spec = {
  code: string; name: string; parent: string; kind: 'base'|'filtered'|'processed'; fields: Column[]
  category?: string; description?: string; tags?: string; filter?: Condition; inputs?: Record<string,unknown>
}
type Asset = Spec & {table: SourceTable; chain: string; revision: number; created: string; parents: string[]; owner: string}
type Draft = Spec & {queryInputs?: string[]}
type Entry = {asset: Asset; parentNames: string[]; sourceName: string; sourceManageable?: boolean; children?: string[]; restrictedChildren?: boolean; editable: boolean; available: boolean; previewParameters?: TrialParameters; queryInputs?: string[]}
const kinds = {base:'基础',filtered:'过滤',processed:'加工'}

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
      return <div className="hub-line" key={i}>
        <Select label="条件字段" value={row.fieldId} onChange={e=>replace({fieldId:e.target.value,operator:fields.find(f=>f.fieldId===e.target.value)?.type==='stringList'?'isNotNull':'eq'})}>
          {fields.map(f=><option key={f.fieldId} value={f.fieldId}>{f.alias || f.fieldId}</option>)}</Select>
        <Select label="比较方式" value={op} onChange={e=>replace({fieldId:row.fieldId,operator:e.target.value})}>
          {comparisonOptions(field?.type).map(([k,n])=><option key={k} value={k}>{n}</option>)}</Select>
        {!noValue && <>
          <Select label="取值方式" value={row.valueSource||''} onChange={e=>replace({fieldId:row.fieldId,operator:op,valueSource:e.target.value||undefined})}>
            <option value="">固定值</option><option value="local">局部参数</option><option value="shared">统一参数</option></Select>
          {row.valueSource==='local' && <TextInput label="参数编码" value={row.parameter || ''} onChange={e=>replace({...row,parameter:e.target.value})}/>}
          {row.valueSource==='shared' && <Select label="统一参数" value={row.parameter || ''} onChange={e=>replace({...row,parameter:e.target.value,value:undefined})}>
            <option value="">{choices.length?'请选择':'暂无同类型参数'}</option>{choices.map(a=><option key={a.parameterId} value={a.parameterId}>{a.name} · {a.code}</option>)}</Select>}
          {shared?.default != null ? <span>默认值 {String(shared.default)}</span> : field?.type==='boolean' ?
            <Select label="布尔值" value={String(row.value??'')} onChange={e=>replace({...row,value:literal(e.target.value,'boolean')})}><option value="">请选择</option><option value="true">是</option><option value="false">否</option></Select> :
            <TextInput label={row.valueSource?'默认值':'条件值'} type={field?.type==='date'?'date':'text'} value={String(row.value??'')} onChange={e=>replace({...row,value:literal(e.target.value,field?.type)})}/>}
        </>}
        <Button data-danger onClick={()=>replace()}>移除</Button>
      </div>
    })}
  </div>
}

/** 来源清单使用物理关系名定位。首次选中未登记的表时只同步字段。 */
function relation(t: SourceTable) { return (t.schema||'')+'.'+(t.table||t.tableId) }

/** 仅发送允许编辑的配置，排除当前资产的权限、血缘和执行快照。 */
function assetSpec(a: Asset): Spec {
  const {code,name,kind,parent,fields,description,category,tags,filter,inputs}=a
  return {code,name,kind,parent,fields,description,category,tags,filter,inputs}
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

/** 新定义只展示服务器的建议。修订已有数据集时保留原有信息和固定编码。 */
function BusinessDefinition({spec,revision,patch}: {spec:Spec; revision?:boolean; patch?:(change:Partial<Spec>)=>void}) {
  return <Card icon={FilePenLine} title="业务定义" actions={patch && !revision && <Badge tone="primary">自动生成</Badge>}>
    {revision && patch ? <div className="hub-grid">
      <TextInput label="数据集名称" required maxLength={40} value={spec.name} onChange={e=>patch({name:e.target.value})}/>
      <TextInput label="数据集编码" disabled value={spec.code}/>
      <TextInput label="分类" value={spec.category||''} onChange={e=>patch({category:e.target.value})}/>
      <TextInput label="标签" value={spec.tags||''} onChange={e=>patch({tags:e.target.value})}/>
      <TextInput label="业务说明" value={spec.description||''} onChange={e=>patch({description:e.target.value})}/>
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
function DatasetDefinition({base,root,csrf,navigate,setDirty,link,old,current,draft:{queryInputs,...draft},parent,setBusy}: CenterProps & {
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
  const [confirmed,setConfirmed] = useState(false)
  const [saving,setSaving] = useState(false)
  const [error,setError] = useState<unknown>()
  const byId = new Map((current.fields||[]).map(f=>[f.fieldId,f]))
  const fields = draft.fields.flatMap(col=>byId.get(col.id) || [])
  const columns = new Map(form.fields.map(f=>[f.id,f]))
  const spec = {...form,fields:form.fields.filter(c=>!excluded.has(c.id))}
  const output = spec.fields.flatMap(c=>{
    const field = byId.get(c.id)
    return field ? [{...field,alias:c.name.trim() || field.alias}] : []
  })
  const names = spec.fields.map(c=>c.name.trim())
  const invalidNames = names.some(n=>!n || n==='__rowKey' || Array.from(n).length>80) || new Set(names).size!==names.length
  const missing = !spec.fields.length || output.length!==spec.fields.length || invalidNames || filtered&&!spec.filter
  const {parameters,needsDefault} = filterInputs(spec.filter,fields,assets.data||[],parent?.previewParameters)
  const visible = fields.filter(f=>[f.alias,f.columnName,f.fieldId,columns.get(f.fieldId)?.name].join(' ').toLowerCase().includes(search.trim().toLowerCase()))

  /** 只要修改字段内容或范围，就须重新确认。变更试算值不影响已确认的字段。 */
  function patch(changes: Partial<Spec>) {
    setForm(prev=>({...prev,...changes}))
    if (changes.fields) setConfirmed(false)
    setError(undefined)
    setDirty(true)
  }
  /** 保留完整草稿及字段顺序，只在预览和保存时排除未选列。 */
  function select(next: Set<string>) {
    setExcluded(next)
    setConfirmed(false)
    setError(undefined)
    setDirty(true)
  }
  /** 新建只发送上游、所选字段和持久条件，让服务端在当前目录中分配唯一编码。 */
  async function save() {
    setBusy(true)
    setSaving(true)
    setError(undefined)
    try {
      const {kind,parent,fields,inputs,filter} = spec
      const definition = old ? spec : {kind,parent,fields,inputs,filter}
      const a = await admin<Asset>(base+'/datasets',{method:'POST',csrf,body:{spec:definition,previous:old?.table.tableId}})
      setDirty(false)
      navigate(root+'/datasets?id='+a.table.tableId+'&saved=1',{force:true})
    } catch(e) {
      setError(e)
    } finally {
      setSaving(false)
      setBusy(false)
    }
  }

  return <>
    <BusinessDefinition spec={spec} revision={!!old} patch={patch}/>
    <Card className="dataset-columns" icon={Table2} title="业务字段"
      subtitle={'数据字段已选 '+spec.fields.length+' / '+fields.length+'。请核对名称、单位和说明，单位不适用时可留空。'} actions={<>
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
      <label className="check dataset-confirm"><input type="checkbox" disabled={!spec.fields.length||invalidNames} checked={confirmed} onChange={e=>setConfirmed(e.target.checked)}/>
        我已确认所选字段的业务名称、单位和说明</label>
    </Card>
    <DatasetPreview base={base} csrf={csrf} body={{spec}} fields={output} parameters={parameters} disabled={missing} queryInputs={paths}
      parameterFields={!filtered && !!paths?.length && <details>
        <summary>接口默认值（可选，随数据集保存）</summary>
        <div className="hub-grid">{paths.map(p=><TextInput label={'默认值 '+p} key={p} value={String(spec.inputs?.[p]??'')}
          onChange={e=>patch({inputs:{...spec.inputs,[p]:e.target.value||undefined}})}/>)}</div>
      </details>}
      filterFields={filtered && <>
        <ErrorNotice error={assets.error} retry={assets.reload}/>
        <Filters fields={fields} assets={assets.data||[]} value={spec.filter} change={filter=>patch({filter})}/>
        {needsDefault && <Guidance tone="warning">可先填写试算参数预览。保存前请补齐过滤条件的默认值。</Guidance>}
      </>}/>
    <ErrorNotice error={error}/>
    <div className="actions dataset-submit">{link(root+'/datasets','取消')}
      <Button busy={saving} primary disabled={missing || needsDefault || !spec.name.trim() || !confirmed} onClick={save}>
        <Save size={16} aria-hidden />{old?'保存新修订':'创建数据集'}</Button>
    </div>
  </>
}

/** 来源直达、目录新建及创建修订共用一个选择器。只对选定的已登记上游读取建议，不执行数据查询。 */
function DatasetForm(props: CenterProps & {entries: Entry[]}) {
  const {base,root,csrf,query,entries,setDirty,link} = props
  const old = entries.find(e=>e.asset.table.tableId===query.get('edit'))?.asset
  const [filtered,setFiltered] = useState(old ? old.kind==='filtered' : query.has('parent') || query.get('new')==='filtered')
  const [source,setSource] = useState(old?.table.sourceId || query.get('source') || '')
  const [picked,setPicked] = useState(query.get('relation') || '')
  const [parentId,setParentId] = useState(old?.parent || query.get('parent') || '')
  const [loaded,setLoaded] = useState<SourceTable>()
  const [busy,setBusy] = useState(false)
  const [error,setError] = useState<unknown>()
  const [edited,setEdited] = useState(false)
  const [pending,setPending] = useState<() => void>()
  // 连接管理与数据使用是两种不同的权限。非持有人只复用分析单元可见的登记结果，
  // 不请求连接详情、库表发现或同步。业务修订只能通过“基于已有数据集过滤”选用。
  const sources = useLoad(signal=>collect<Source>(base+'/sources',signal),base)
  const tables = useLoad(signal=>getTables(base,signal),base)
  const managed = (sources.data || []).filter(s=>s.status!=='disabled')
  const ownSource = managed.some(s=>s.sourceId===source)
  const managedIds = new Set(sources.data?.map(s=>s.sourceId))
  const shared = (tables.data || []).filter(t=>!t.assetKind && t.fields?.length && !managedIds.has(t.sourceId))
  const sharedNames = new Map(shared.map(t=>[t.sourceId,t.sourceName]))
  const inventory = useLoad(signal=>!filtered && ownSource ? listSourceDatasets(base,source,'',signal) : Promise.resolve([]),
    JSON.stringify([base,source,filtered,ownSource]))
  const choices = ownSource ? (inventory.data || []).filter(t=>t.sourceId===source) : shared.filter(t=>t.sourceId===source)
  const loading = sources.loading || tables.loading
  const parent = filtered ? entries.find(e=>e.asset.table.tableId===parentId) : undefined
  const target = choices.find(t=>picked ? relation(t)===picked : parentId ? t.tableId===parentId : !ownSource && choices.length===1)
  const current = filtered ? parent?.asset.table : loaded || target
  const id = current?.tableId
  const draft = useLoad(signal=>id ? admin<Draft>(base+'/datasets/draft?parent='+encodeURIComponent(id),{signal}) : Promise.resolve(undefined),base+'/'+id)
  useEffect(()=>()=>setDirty(false),[setDirty])

  /** 浏览上游不改动业务定义。只有切换会丢失编辑内容时才请求确认，取消后保留原表单。 */
  function reset(next: {filtered?: boolean; source?: string; parent?: string; relation?: string}) {
    const apply = () => {
      setLoaded(undefined)
      setPicked(next.relation || '')
      setParentId(next.parent || '')
      setFiltered(next.filtered ?? filtered)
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
    <PageHead title={old?'创建新修订':'新建数据集'} breadcrumb={link(root+'/datasets','数据集目录')}
      description={old?'核对来源和业务字段，保存为新修订。':'选择上游后自动生成业务定义和字段建议，确认后即可创建。'}/>
    <fieldset disabled={busy} className="hub-stack hub-fieldset">
      <Card icon={Database} title="获取方式">
        <div className="hub-stack"><div className="hub-grid dataset-methods">
          {(['base','filtered'] as const).map(k=><button className="hub-tile" type="button" key={k} aria-pressed={filtered===(k==='filtered')}
            onClick={()=>{if (filtered!==(k==='filtered')) reset({filtered:k==='filtered'})}}>
            <strong>{k==='base'?<Database size={20} aria-hidden />:<ListFilter size={20} aria-hidden />}{k==='base'?'从数据源直接获取':'基于已有数据集过滤'}<CheckCircle2 size={18} aria-hidden /></strong>
            <span>{k==='base'?'选择已加载的物理表、视图或 API 结果。':'继承上游修订的范围，追加筛选条件。'}</span></button>)}
        </div>
        {filtered ? entries.some(e=>e.available) ? <Select label="上游数据集" value={parentId} onChange={e=>reset({parent:e.target.value})}>
          <option value="">选择已有数据集与修订</option>{entries.filter(e=>e.available).map(({asset:a})=><option key={a.table.tableId} value={a.table.tableId}>{a.name} · {a.code} · v{a.revision}</option>)}</Select>
          : <Guidance>还没有可过滤的数据集。请先选择「从数据源直接获取」，建立基础数据集。</Guidance> :
          <><div className="hub-line"><Select label="数据源" value={source} disabled={loading} onChange={e=>reset({source:e.target.value})}>
            <option value="">选择来源</option>{managed.map(s=><option key={s.sourceId} value={s.sourceId}>{s.name} · {s.connectorType}</option>)}
            {[...sharedNames].map(([key,name])=><option key={key} value={key}>{name} · 已授权</option>)}</Select>
            <Select label="物理表、视图或接口" disabled={!source||loading||inventory.loading||!choices.length} value={picked || (current ? relation(current):'')} onChange={e=>reset({relation:e.target.value})}>
              <option value="">选择来源对象</option>{choices.map(t=><option value={relation(t)} key={relation(t)}>{t.name || t.table} {t.tableId||loaded&&relation(loaded)===relation(t)?'':'· 待加载字段'}</option>)}</Select>
            {ownSource && target && !id && <Button onClick={sync}>加载字段</Button>}
          </div>
          {(loading || inventory.loading) && <Loading label="正在读取可选来源"/>}
          <ErrorNotice error={sources.error||tables.error||inventory.error} retry={sources.error?sources.reload:tables.error?tables.reload:inventory.reload}/>
          {!loading && !inventory.loading && !sources.error && !tables.error && !inventory.error &&
            (source ? !choices.length : !managed.length && !sharedNames.size) &&
            <Guidance>暂无可选数据。请联系数据负责人核对授权和已加载的字段，或选择其他可用来源。</Guidance>}</>}
        <ErrorNotice error={error}/>
        </div>
      </Card>
      {id && draft.loading && <Loading/>}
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
  const value = c.parameter ? (c.valueSource==='shared'?'统一参数':'参数 '+c.parameter)+(c.value==null?'':'（默认 '+String(c.value)+'）') : String(c.value??'')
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
    const method = {base:'从数据源直接获取', filtered:'基于已有数据集过滤', processed:'由加工流程发布'}[a.kind]
    return <>
      <PageHead title={a.name} breadcrumb={link(href,'数据集目录')} status={<Badge tone={current.available?'success':'warning'}>{kinds[a.kind]} · v{a.revision}</Badge>}
        description={a.code+' · '+formatTime(a.created)} actions={<>
          {write&&current.available&&link(href+'?parent='+id,'基于此集过滤')}
          {write&&current.editable&&latest(a)&&a.kind!=='processed'&&link(href+'?edit='+id,'创建新修订')}
          {permitted(capabilities,'content.transfer')&&<OwnerTransfer base={base} csrf={csrf} kind="datasets" code={id} ownerId={a.owner} onTransfer={result.reload}/>}
          {current.editable&& <ConfirmAction danger title="删除该修订？" description="有下游引用时无法删除。上游来源不受影响。" confirmLabel="确认删除" pendingLabel="删除中" action={async()=>{await admin(path+'/'+id,{method:'DELETE',csrf});navigate(href)}}>删除</ConfirmAction>}
        </>}/>
      {query.has('saved')&&<Success>数据集已保存。</Success>}
      {!current.available&&<Guidance tone="warning">上游结构、状态或授权已变更。请核对后创建新修订。</Guidance>}
      <Card icon={GitFork} title="获取方式" subtitle={method+' · '+current.sourceName}>
        <div className="hub-stack"><div className="actions lineage">{a.parents.map((p,i)=>{
          const name=current.parentNames[i]||p
          return <span key={p}>{entries.some(e=>e.asset.table.tableId===p) ? link(href+'?id='+p,name)
            : current.sourceManageable ? link(root+'/sources/'+a.table.sourceId,name) : name}</span>
        })} <ArrowRight size={18} aria-label="上游指向" /><b>{a.name}</b> <ArrowRight size={18} aria-label="下游指向" />
          {current.children?.join('、') || (!current.restrictedChildren && '暂无下游引用')}
          {current.restrictedChildren && <Badge>含受限引用</Badge>}</div>
          {a.chain && <details><summary>查看取数逻辑</summary><code className="hub-code">{a.chain}</code></details>}
          <div className="actions revision-links">修订记录 {entries.filter(e=>e.asset.code===a.code).map(({asset:v})=><span key={v.table.tableId}>{link(href+'?id='+v.table.tableId,'v'+v.revision+' · '+formatTime(v.created))}</span>)}</div>
        </div>
      </Card>
      <BusinessDefinition spec={a}/>
      <Card icon={Table2} title="业务字段" subtitle={'数据字段 · '+a.fields.length}><TableScroll label="数据字段"><table><thead><tr><th>业务字段</th><th>标识</th><th>类型</th><th>单位</th><th>说明</th></tr></thead><tbody>
        {a.fields.map((f,i)=><tr key={f.id}><td>{f.name}</td><td>{f.id}</td><td>{a.table.fields?.[i]?.type}</td><td>{f.unit||'—'}</td><td>{f.description||'—'}</td></tr>)}
      </tbody></table></TableScroll></Card>
      <DatasetPreview key={id} base={base} csrf={csrf} body={{id}} fields={a.table.fields||[]} parameters={current.previewParameters}
        queryInputs={isAPITable(a.table)?current.queryInputs||[]:undefined}
        unavailable={!current.available}
        parameterFields={a.inputs && <div className="hub-grid">
          {Object.entries(a.inputs).map(([path,value])=><TextInput key={path} readOnly label={'已保存的接口入参 '+path} value={String(value)}/>)}
        </div>}
        savedFilter={a.filter && <Guidance>已保存的过滤条件　{savedCondition(a.filter,parent?.table.fields||[])}</Guidance>}/>
    </>
  }
  const rows=entries.filter(({asset:a,sourceName})=>(history||latest(a))&&(!kind||a.kind===kind)&&[a.name,a.code,a.category,a.tags,a.description,sourceName].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  return <>
    <PageHead title="数据集目录" description="从来源新建基础数据集，或对已有数据集追加过滤。加工结果由流程发布。" actions={<>{link(root+'/flows','加工流程')}{write&&<Button primary onClick={()=>navigate(href+'?new=base')}><Plus size={16} aria-hidden />新建数据集</Button>}</>}/>
    <Card icon={Table2} title={'数据集 · '+rows.length} actions={<>
      <SearchInput label="搜索数据集" placeholder="名称、编码、来源或标签" value={search} onChange={e=>setSearch(e.target.value)}/>
      <Select label="类型" value={kind} onChange={e=>setKind(e.target.value)}><option value="">全部类型</option>{Object.entries(kinds).map(([k,v])=><option value={k} key={k}>{v}</option>)}</Select>
      <label className="check"><input type="checkbox" checked={history} onChange={e=>setHistory(e.target.checked)}/> 历史修订</label></>}>
      {rows.length?<TableScroll label="数据集"><table><thead><tr><th>数据集</th><th>来源与上游</th><th>类型</th><th className="numeric">字段</th><th className="numeric">修订</th><th className="numeric">引用</th><th>操作</th></tr></thead><tbody>{rows.map(({asset:a,sourceName,parentNames,children,restrictedChildren,available})=><tr key={a.table.tableId}>
        <td>{link(href+'?id='+a.table.tableId,a.name)}<small className="subline">{[a.code,a.category,a.tags].filter(Boolean).join(' · ')}</small></td>
        <td>{sourceName}<small className="subline">{parentNames.join('、')}</small></td><td><Badge tone={available?'primary':'warning'}>{available?kinds[a.kind]:'上游不可用'}</Badge></td>
        <td className="numeric">{a.fields.length}</td><td className="numeric">v{a.revision}</td><td className="numeric">{restrictedChildren?'含受限引用':children?.length||0}</td><td><div className="actions">{link(href+'?id='+a.table.tableId,'详情与预览')}{available&&write&&link(href+'?parent='+a.table.tableId,'过滤')}</div></td>
      </tr>)}</tbody></table></TableScroll>:<Empty kind={entries.length?'filter':'empty'}>{entries.length?'没有匹配的数据集。':write?'还没有数据集。点击「新建数据集」选择已授权的来源，核对字段后即可创建。':'当前没有可用的数据集，请联系数据负责人核对授权。'}</Empty>}
    </Card>
  </>
}
