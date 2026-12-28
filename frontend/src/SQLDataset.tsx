import { Braces, FilePenLine, Pencil, Plus, Save, SquareTerminal, Table2, Trash2, Wand2 } from 'lucide-react'
import { useId, useRef, useState, type KeyboardEvent } from 'react'
import { admin, listSourceDatasets, type Field, type SourceTable } from './api'
import type { CenterProps } from './Centers'
import { DatasetPreview, TrialInput, trialValue, type TrialParameters } from './DatasetPreview'
import { formatParameterValue, parameterShapes, parameterTypes, type ParameterAsset, type ParameterType } from './parameterAssetConfig'
import { buildFilters, operatorsFor, separateFilters, sqlOperators, suggestName, validName, type FilterChoice, type SQLFilter } from './sqlFilter'
import { Badge, Button, Card, ConfirmAction, DialogHeading, Empty, ErrorNotice, Guidance, Loading, Select, TableScroll, TextInput, useLoad } from './ui'

/** 语句中的一个 :参数名。parameterId 表示已关联统一参数，由分析主题对外提供取值。 */
export type SQLParameter = {name: string; label?: string; type: ParameterType; shape?: ''|'list'; default?: unknown; parameterId?: string; assetDefault?: unknown; /** 过滤参数，或只出现在 [[AND …]] 中的参数，不传时不筛选。由服务端判定。 */ optional?: boolean}
export type SQLDefinition = {sourceId: string; text: string; parameters: SQLParameter[]; filters?: SQLFilter[]}
type Column = {id: string; name: string; unit?: string; description?: string}
type Profile = {name: string; category?: string; tags?: string; description?: string}
/** 编辑中的参数以文本保存默认值，提交时才按类型转换，输入过程中不丢失内容。 */
type EditingParameter = SQLParameter & {text: string}
type DraftColumn = Column & {columnName: string; type: string}
type SQLDraft = Profile & {code: string; parameters: SQLParameter[]; fields: DraftColumn[]; error?: string}
/** 编辑已有数据集时传入的已保存定义。 */
export type SavedSQL = Profile & {code: string; fields: Column[]; sql: SQLDefinition; table: SourceTable}

/** 已保存的时间点换成本地时间，供日期时间控件显示。 */
function defaultText(p: SQLParameter) {
  if (p.default == null) return ''
  if (p.type==='timestamp' && !p.shape) {
    const at = new Date(String(p.default))
    return new Date(at.valueOf()-at.getTimezoneOffset()*60000).toISOString().slice(0,19)
  }
  return formatParameterValue(p.default,p.shape)
}

/** 关联统一参数的默认值来自参数库，其余使用本页填写的默认值。 */
function definition({text,...p}: EditingParameter): SQLParameter {
  const {name,label,type,shape,parameterId} = p
  return {name,label:label?.trim()||undefined,type,shape:shape||undefined,parameterId,
    default:parameterId||!text.trim() ? undefined : trialValue('参数 '+name+' 的默认值',{type,shape},text)}
}

/** 参数类型说明，清单参数附带取值形式。 */
function typeName(p: SQLParameter) {
  return parameterTypes[p.type]+(p.shape==='list' ? ' · '+parameterShapes.list : '')
}

/** 没有默认值时的说明，可选参数不传即不筛选。 */
function emptyDefault(p: SQLParameter) { return p.optional ? '不传时不筛选' : '无，须传入' }

/** 过滤参数的条件与匹配字段；写在语句中的参数没有独立定义。 */
function filterText(filter: SQLFilter|undefined, columns: DraftColumn[] = []) {
  if (!filter) return '语句内使用'
  return sqlOperators[filter.operator]+'：'+filter.columns.map(name=>columns.find(c=>c.columnName===name)?.name||name).join('、')
}

/** 详情页只读展示语句参数，区分由外部传入和只在内部使用。 */
export function SQLParameters({parameters,filters=[]}: {parameters: SQLParameter[]; filters?: SQLFilter[]}) {
  const external = parameters.filter(p=>p.parameterId)
  return <Card icon={Braces} title="对外参数" subtitle={'可传入 '+external.length+' · 仅内部使用 '+(parameters.length-external.length)}
    help="已关联统一参数的，调用分析主题时可以传入取值；仅内部使用的，始终采用默认值。">
    {parameters.length ? <TableScroll label="对外参数"><table className="centered-table"><thead><tr><th>参数</th><th>条件</th><th>说明</th><th>类型</th><th>默认值</th><th>对外提供</th></tr></thead><tbody>
      {parameters.map(p=>{
        const value = p.parameterId ? p.assetDefault : p.default
        return <tr key={p.name}><td><code>{p.name}</code></td><td className="sql-filter-rule">{filterText(filters.find(f=>f.name===p.name))}</td><td>{p.label||'—'}</td><td>{typeName(p)}</td>
          <td>{value==null ? emptyDefault(p) : formatParameterValue(value,p.shape)}</td>
          <td><Badge tone={p.parameterId?'primary':'neutral'}>{p.parameterId?'可传入':'仅内部使用'}</Badge></td></tr>
      })}
    </tbody></table></TableScroll> : <p className="muted">没有定义参数。</p>}
  </Card>
}

/**
 * 定义或修改一个过滤参数：选择匹配字段、条件与参数名。只保存定义，不改写 SQL 语句。
 * 数据库核对通过后才写回表单；失败时原因显示在窗口中，原有设置保持不变。
 */
function FilterEditor({columns,used,blocked,save,current,parameter}: {
  columns: DraftColumn[]; used: string[]; blocked?: string
  save: (filters: SQLFilter[], parameters: EditingParameter[], replaced?: string) => Promise<void>
  /** 修改已有过滤参数时传入。 */
  current?: SQLFilter; parameter?: EditingParameter
}) {
  const titleId = useId()
  const dialog = useRef<HTMLDialogElement>(null)
  const [open,setOpen] = useState(false)
  const [columnId,setColumnId] = useState('')
  const [operator,setOperator] = useState<FilterChoice>('eq')
  const [others,setOthers] = useState<string[]>([])
  const [name,setName] = useState('')
  const [values,setValues] = useState(['',''])
  const [pending,setPending] = useState(false)
  const [error,setError] = useState<unknown>()
  const taken = used.filter(v=>v!==current?.name)
  const column = columns.find(c=>c.id===columnId)
  const type = (column && Object.hasOwn(parameterTypes,column.type) ? column.type : 'string') as ParameterType
  const list = operator==='in' || operator==='any'
  const texts = columns.filter(c=>c.type==='string' && c.id!==columnId)
  /** 参与匹配的全部字段，只有模糊匹配可以同时选择多个。 */
  const targets = column ? [column,...(operator==='contains' ? texts.filter(c=>others.includes(c.id)) : [])] : []
  const filters = buildFilters(operator,targets.map(c=>c.columnName),name.trim())
  const repeated = filters.find(f=>taken.some(v=>v.toLowerCase()===f.name.toLowerCase()))
  const nameProblem = !name.trim() ? '' : !validName(name.trim()) ? '参数名须以英文字母开头，只能包含字母、数字和下划线。'
    : repeated ? '参数名 '+repeated.name+' 已被使用，请换一个名称。' : ''
  const heading = current ? '修改过滤参数' : '添加过滤参数'

  /** 打开窗口。修改时带出原设置，添加时从空白开始。 */
  function start() {
    const chosen = (current?.columns||[]).map(v=>columns.find(c=>c.columnName===v)?.id).filter(v=>v!==undefined)
    setColumnId(chosen[0]||''); setOthers(chosen.slice(1)); setOperator(current?.operator||'eq')
    setName(current?.name||''); setValues([parameter?.text||'','']); setError(undefined)
    setOpen(true); dialog.current?.showModal()
  }
  /** 增减同时匹配的字段。参数名仍是自动给出的名称时，多字段改用 keyword。 */
  function match(id: string, checked: boolean) {
    const next = checked ? [...others,id] : others.filter(v=>v!==id)
    const single = suggestName(column!.columnName,taken), keyword = suggestName('keyword',taken)
    if (name===single && next.length) setName(keyword)
    else if (name===keyword && !next.length) setName(single)
    setOthers(next); setError(undefined)
  }
  /** 换字段后条件与默认值重新开始，避免类型不符。修改已有参数时保留参数名，不影响调用方。 */
  function pick(id: string) {
    const next = columns.find(c=>c.id===id)
    setColumnId(id); setOperator('eq'); setOthers([]); setValues(['','']); setError(undefined)
    if (!current) setName(next ? suggestName(next.columnName,taken) : '')
  }
  async function submit() {
    if (!column || pending) return
    setPending(true); setError(undefined)
    try {
      const label = targets.map(c=>c.name).join('、').slice(0,190)
      const sameFields = current?.columns.join('\n')===targets.map(c=>c.columnName).join('\n')
      const parameters = filters.map((f,i): EditingParameter=>({name:f.name,type,shape:list?'list':'',text:values[i],
        label:sameFields && parameter?.label ? parameter.label : label+(operator==='between' ? ['起始值','结束值'][i] : '')}))
      // 先核对默认值，填写有误时不请求数据库。
      parameters.forEach(definition)
      await save(filters,parameters,current?.name)
      dialog.current?.close()
    } catch (e) { setError(e) }
    finally { setPending(false) }
  }

  return <>
    {current ? <Button className="icon-button" aria-label={'修改过滤参数 '+current.name} title={blocked||'修改条件与字段'} disabled={!!blocked} aria-haspopup="dialog" onClick={start}><Pencil size={16} aria-hidden/></Button>
      : <Button disabled={!!blocked} tooltip={blocked} aria-haspopup="dialog" onClick={start}><Plus size={16} aria-hidden/>添加过滤参数</Button>}
    <dialog className="dialog management-form-dialog sql-filter-dialog" ref={dialog} aria-labelledby={titleId} onCancel={e=>{if (pending) e.preventDefault()}} onClose={()=>setOpen(false)}>
      <DialogHeading id={titleId} icon={Braces} pending={pending}>{heading}</DialogHeading>
      {open && <div className="hub-stack">
        <div className="hub-grid">
          <Select label="匹配字段" required value={columnId} disabled={pending} onChange={e=>pick(e.target.value)}
            hint="从语句的输出字段中选择。要按未输出的字段筛选，例如汇总前的月份，请在语句中写 :参数名。">
            <option value="">选择输出字段</option>
            {columns.map(c=><option key={c.id} value={c.id}>{c.name===c.columnName ? c.name : c.name+' · '+c.columnName}</option>)}</Select>
          <Select label="条件" required value={operator} disabled={!column||pending} hint="“模糊匹配”相当于 LIKE '%取值%'，可同时匹配多个字段。“属于任一”用于一格只有一个值的字段；“多值字段命中任一”用于一格写了多个值的字段，例如“冰箱,洗衣机”，按完整的值比对。"
            onChange={e=>{setOperator(e.target.value as FilterChoice);setOthers([]);setValues(['','']);setError(undefined)}}>
            {operatorsFor(type).filter(k=>!current||k!=='between').map(k=><option key={k} value={k}>{sqlOperators[k]}</option>)}</Select>
          <TextInput label="参数名" required maxLength={60} value={name} disabled={!column||pending} aria-invalid={!!nameProblem||undefined}
            hint="调用时按此名称传入取值。已有同名统一参数时自动关联，并采用它的类型和默认值。" onChange={e=>{setName(e.target.value);setError(undefined)}}/>
          {filters.map((_,i)=><TrialInput key={operator+i} parameter={{type,shape:list?'list':undefined}} disabled={!column||pending}
            label={(operator==='between' ? ['默认起始值','默认结束值'][i] : '默认值')+'（留空则不传时不筛选）'} value={values[i]}
            change={value=>{setValues(items=>items.map((v,k)=>k===i?value:v));setError(undefined)}}/>)}
        </div>
        {operator==='contains' && !!texts.length && <fieldset className="sql-parameter-fields" disabled={pending}><legend>同时匹配这些字段（任一包含即命中）</legend>
          <div>{texts.map(c=><label key={c.id}><input type="checkbox" checked={others.includes(c.id)} onChange={e=>match(c.id,e.target.checked)}/>{c.name}</label>)}</div></fieldset>}
        {nameProblem && <Guidance tone="warning">{nameProblem}</Guidance>}
        {/* 出错时滚动到提示处，矮窗口中也不会被底部按钮遮住。 */}
        {!!error && <div className="sql-parameter-error" ref={node=>node?.scrollIntoView({block:'nearest'})}><ErrorNotice error={error}/></div>}
      </div>}
      <div className="dialog-actions"><Button disabled={pending} onClick={()=>dialog.current?.close()}>取消</Button>
        <Button primary busy={pending} disabled={!column||!name.trim()||!!nameProblem} onClick={()=>void submit()}>{current?'保存':'添加'}</Button></div>
    </dialog>
  </>
}

/**
 * SQL 数据集的编写表单：编辑语句 → 解析字段 → 定义参数与输出字段 → 预览 → 保存。
 * 语句改动后须重新解析，避免用旧字段保存新语句。已填写的参数与字段资料按名称保留。
 */
export function SQLDatasetForm({base,root,csrf,navigate,setDirty,link,source,old,setBusy}: CenterProps & {
  source: string; old?: SavedSQL & {table: SourceTable}; setBusy: (busy: boolean) => void
}) {
  // 早期保存的数据集把条件写进了语句，打开时还原为原语句与独立的过滤参数，保存后生效。
  const [initial] = useState(()=>{
    const saved = old?.sql
    if (!saved || saved.filters?.length) return {text:saved?.text||'',filters:saved?.filters||[],restored:false}
    const separated = separateFilters(saved.text,name=>saved.parameters.some(p=>p.name===name && (p.default??p.assetDefault)!=null))
    return {...separated,restored:!!separated.filters.length}
  })
  const [text,setText] = useState(initial.text)
  const [filters,setFilters] = useState<SQLFilter[]>(initial.filters)
  const [parsed,setParsed] = useState(old && initial.text)
  const [parameters,setParameters] = useState<EditingParameter[]>(()=>(old?.sql.parameters||[]).map(p=>({...p,optional:p.optional||initial.filters.some(f=>f.name===p.name),text:defaultText(p)})))
  const [columns,setColumns] = useState<DraftColumn[]>(()=>(old?.fields||[]).map(f=>{
    const field = old!.table.fields?.find(v=>v.fieldId===f.id)
    return {...f,columnName:field?.columnName||f.name,type:field?.type||''}
  }))
  const [excluded,setExcluded] = useState<Set<string>>(new Set())
  const [profile,setProfile] = useState<Profile>({name:old?.name||'',category:old?.category,tags:old?.tags,description:old?.description})
  const [parsing,setParsing] = useState(false)
  const [saving,setSaving] = useState(false)
  const [rejected,setRejected] = useState<string>()
  const [error,setError] = useState<unknown>()
  // 解析失败紧贴编辑框显示，与保存失败分开。
  const [parseError,setParseError] = useState<unknown>()
  const editor = useRef<HTMLTextAreaElement>(null)
  const tables = useLoad(signal=>listSourceDatasets(base,source,'',signal),base+source)

  const stale = !!text.trim() && parsed!==text
  const kept = columns.filter(c=>!excluded.has(c.id))
  const names = kept.map(c=>c.name.trim())
  const invalidNames = names.some(n=>!n || n==='__rowKey' || Array.from(n).length>80) || new Set(names).size!==names.length

  /** 任何改动都标记为未保存。 */
  function changed() { setError(undefined); setDirty(true) }
  function patchParameter(name: string, change: Partial<EditingParameter>) {
    setParameters(list=>list.map(p=>p.name===name ? {...p,...change} : p)); changed()
  }
  function patchColumn(id: string, change: Partial<Column>) {
    setColumns(list=>list.map(c=>c.id===id ? {...c,...change} : c)); changed()
  }

  /** 逐个转换默认值，填写有误时给出提示并停在当前页。 */
  let sealed: SQLParameter[] = []
  let parameterError = ''
  try { sealed = parameters.map(definition) } catch (e) { parameterError = (e as Error).message }
  const noDefault = parameters.filter(p=>!p.parameterId && !p.optional && !p.text.trim())

  /** 请求解析。填写有误的默认值不随请求提交，由表单另行提示。 */
  function describe(nextText: string, list: EditingParameter[], nextFilters: SQLFilter[]) {
    const current = list.map(p=>{
      try { return definition(p) } catch { return definition({...p,text:''}) }
    })
    return admin<SQLDraft>(base+'/datasets/sql-draft',{method:'POST',csrf,body:{sourceId:source,text:nextText,parameters:current,filters:nextFilters}})
  }
  /** 采用服务端识别的参数，保留已填写的默认值。返回顺序与语句中首次出现的顺序一致。 */
  function acceptParameters(draft: SQLDraft, list: EditingParameter[]) {
    setParameters(draft.parameters.map(p=>{
      const previous = list.find(v=>v.name===p.name)
      return {...p,text:p.parameterId ? '' : previous?.text ?? defaultText(p)}
    }))
  }
  /** 采用识别出的输出字段。已填写的资料保留；名称仍是原列名时，改用注释中的业务名称并补齐空白的单位与说明。 */
  function acceptColumns(draft: SQLDraft, nextText: string) {
    const known = new Map(columns.map(c=>[c.id,c]))
    setColumns(draft.fields.map(f=>{
      const previous = known.get(f.id)
      if (!previous) return f
      return previous.name===previous.columnName ? {...f,unit:previous.unit||f.unit,description:previous.description||f.description}
        : {...f,name:previous.name,unit:previous.unit,description:previous.description}
    }))
    setExcluded(set=>new Set([...set].filter(id=>draft.fields.some(f=>f.id===id))))
    setProfile(p=>({...p,name:p.name||draft.name,category:p.category||draft.category,tags:p.tags||draft.tags}))
    setParsed(nextText)
    setDirty(true)
  }

  /** 解析编辑框中的语句。数据库拒绝执行时仍列出参数，便于先改正类型。 */
  async function parse() {
    setParsing(true); setBusy(true); setError(undefined); setParseError(undefined); setRejected(undefined)
    try {
      const draft = await describe(text,parameters,filters)
      acceptParameters(draft,parameters)
      if (draft.error) { setRejected(draft.error); setParsed(undefined); return }
      acceptColumns(draft,text)
    } catch (e) { setParseError(e) }
    finally { setParsing(false); setBusy(false) }
  }

  /** 添加或替换过滤参数。数据库核对通过后才写回，SQL 语句始终不变。 */
  async function saveFilter(added: SQLFilter[], values: EditingParameter[], replaced?: string) {
    const at = filters.findIndex(f=>f.name===replaced)
    const next = at<0 ? [...filters,...added] : [...filters.slice(0,at),...added,...filters.slice(at+1)]
    const list = [...parameters.filter(p=>p.name!==replaced),...values]
    const draft = await describe(text,list,next)
    if (draft.error) throw new Error(draft.error)
    setFilters(next); acceptParameters(draft,list); acceptColumns(draft,text); setError(undefined)
  }
  /** 移除过滤参数，语句与输出字段不受影响。 */
  function dropFilter(name: string) {
    setFilters(list=>list.filter(f=>f.name!==name)); setParameters(list=>list.filter(p=>p.name!==name)); setRejected(undefined); changed()
  }
  const written = parameters.filter(p=>!filters.some(f=>f.name===p.name))

  /** 把未关联的参数登记到参数库，之后分析主题即可传入取值。 */
  async function publish(p: EditingParameter) {
    const {name,label,type,shape,default:value} = definition(p)
    const asset = await admin<ParameterAsset>(base+'/parameter-assets',{method:'POST',csrf,
      body:{code:name,name:label||name,description:'',type,shape:shape||'scalar',default:value}})
    patchParameter(name,{parameterId:asset.parameterId,label:asset.name,assetDefault:asset.default,text:''})
  }

  /** 在光标处插入表名，保留语句其余内容和撤销位置。 */
  function insert(name: string) {
    const node = editor.current
    const at = node?.selectionStart ?? text.length
    setText(text.slice(0,at)+name+text.slice(node?.selectionEnd ?? at))
    changed()
    requestAnimationFrame(()=>{ node?.focus(); node?.setSelectionRange(at+name.length,at+name.length) })
  }
  /** Tab 用于缩进，Ctrl 或 Cmd 加回车直接解析。按 Shift+Tab 仍可离开编辑框。 */
  function keys(e: KeyboardEvent<HTMLTextAreaElement>) {
    if (e.key==='Enter' && (e.metaKey||e.ctrlKey)) { e.preventDefault(); if (text.trim()&&!parsing) void parse() }
    else if (e.key==='Tab' && !e.shiftKey) { e.preventDefault(); insert('  ') }
  }

  const spec = {kind:'sql',code:old?.code||'',parent:'',...profile,
    fields:kept.map(({id,name,unit,description})=>({id,name,unit,description})),sql:{sourceId:source,text,parameters:sealed,filters}}
  const output: Field[] = kept.map(c=>({fieldId:c.id,alias:c.name,columnName:c.columnName,type:c.type}))
  const trial: TrialParameters = Object.fromEntries(parameters.map(p=>[p.name,{type:p.type,shape:p.shape||undefined,
    required:!p.optional && (p.parameterId ? p.assetDefault==null : !p.text.trim()),
    optional:p.optional && (p.parameterId ? p.assetDefault==null : !p.text.trim())}]))
  const incomplete = stale || !kept.length || invalidNames || !!parameterError
  const blocked = incomplete ? (stale ? '语句已修改，请重新解析字段' : '请先完成字段与参数设置')
    : noDefault.length ? '请为参数 '+noDefault.map(p=>p.name).join('、')+' 设置默认值，或设为对外参数' : !profile.name.trim() ? '请填写数据集名称' : undefined

  async function save() {
    setSaving(true); setBusy(true); setError(undefined)
    try {
      const a = await admin<{table: SourceTable}>(base+'/datasets',{method:'POST',csrf,body:{spec,previous:old?.table.tableId}})
      setDirty(false)
      navigate(root+'/datasets?saved='+encodeURIComponent(a.table.tableId),{force:true})
    } catch (e) { setError(e) }
    finally { setSaving(false); setBusy(false) }
  }

  const filterBlocked = parsing ? '正在解析字段' : stale||!columns.length ? '请先解析字段，再选择匹配字段' : undefined
  /** 过滤参数与语句参数共用的单元格。关联统一参数后，说明与默认值以参数库为准。 */
  const labelInput = (p: EditingParameter) => <input className="hub-cell" aria-label={p.name+' 说明'} maxLength={200} disabled={!!p.parameterId} value={p.label||''} onChange={e=>patchParameter(p.name,{label:e.target.value})}/>
  const defaultInput = (p: EditingParameter) => p.parameterId ? <span className="muted">{p.assetDefault==null ? emptyDefault(p) : formatParameterValue(p.assetDefault,p.shape)}</span>
    : p.type==='boolean' && !p.shape ? <select className="hub-cell" aria-label={p.name+' 默认值'} value={p.text} onChange={e=>patchParameter(p.name,{text:e.target.value})}>
      <option value="">{p.optional ? '不传时不筛选' : '请选择'}</option><option value="true">是</option><option value="false">否</option></select>
    : <input className="hub-cell" aria-label={p.name+' 默认值'} type={p.shape ? 'text' : p.type==='date' ? 'date' : p.type==='timestamp' ? 'datetime-local' : 'text'} step={p.type==='timestamp'?1:undefined}
      placeholder={p.optional ? '不传时不筛选' : p.shape ? '多个值用逗号分隔' : undefined} value={p.text} onChange={e=>patchParameter(p.name,{text:e.target.value})}/>
  const exposure = (p: EditingParameter) => p.parameterId ? <Badge tone="primary">可传入</Badge>
    : <ConfirmAction title={'将 '+p.name+' 设为对外参数？'} description={'会在「统一参数」中新建参数 '+p.name+'，类型为'+typeName(p)+'，之后可在分析主题中传入取值。'}
      confirmLabel="设为对外参数" pendingLabel="正在创建" action={()=>publish(p)}>设为对外</ConfirmAction>

  const relations = tables.data||[]
  return <>
    <Card icon={SquareTerminal} title="SQL 语句" help="只能填写一条 SELECT 查询。读取其他库或 Schema 的表时写作 库名.表名，数据源账号须有读取权限。用 :参数名 声明参数，例如 where region in (:region)。不传时要跳过的条件写作 [[AND region = :region]]，前面须已有 WHERE 条件，例如 WHERE 1 = 1。一格写了多个值的字段可用 HAS_ANY(category, :category) 匹配任一值。取数时会按字段重新排序，语句末尾的 ORDER BY 只在配合 LIMIT 时起作用。"
      actions={<><Select label="插入表名" value="" disabled={!relations.length} onChange={e=>insert(e.target.value)}>
          <option value="">{tables.loading?'正在读取':relations.length?'选择表或视图':'没有可选的表'}</option>
          {relations.filter(t=>t.table).map(t=><option key={(t.schema||'')+'.'+t.table} value={t.table}>{t.table}</option>)}</Select>
        <Button primary={stale||!columns.length} busy={parsing} disabled={!text.trim()} onClick={parse}><Wand2 size={16} aria-hidden/>解析字段</Button></>}>
      <div className="hub-stack">
        <textarea ref={editor} className="sql-editor" aria-label="SQL 语句" aria-invalid={!!rejected||!!parseError||undefined} spellCheck={false} autoCapitalize="off" autoCorrect="off" wrap="off"
          rows={Math.min(24,Math.max(10,text.split('\n').length+1))} value={text} onKeyDown={keys}
          placeholder={'SELECT region AS 区域, SUM(amount) AS 销售额\nFROM sales\nWHERE sale_date >= :start_date\nGROUP BY region'}
          onChange={e=>{setText(e.target.value);setParseError(undefined);setRejected(undefined);changed()}}/>
        {rejected && <Guidance tone="warning">{rejected}</Guidance>}
        {stale && !rejected && !!columns.length && <Guidance>语句已修改，请重新解析字段后再预览或保存。</Guidance>}
        {parsing && <Loading label="正在连接数据源并识别输出字段"/>}
        <ErrorNotice error={tables.error} retry={tables.reload}/>
        <ErrorNotice error={parseError}/>
      </div>
    </Card>
    <Card className="sql-parameters" icon={Braces} title="对外参数" subtitle={'过滤参数 '+filters.length+' · 语句参数 '+written.length}
      actions={<FilterEditor columns={columns} used={parameters.map(p=>p.name)} save={saveFilter} blocked={filterBlocked}/>}
      help="过滤参数按输出字段筛选结果，在这里单独定义，不改写 SQL 语句。语句参数由语句中的 :参数名 自动识别。设为对外参数后，调用时可以传入取值；仅内部使用的参数始终采用默认值。">
      {initial.restored && <Guidance>已将原先写进语句的条件还原为过滤参数，保存后生效。</Guidance>}
      {!!filters.length && <TableScroll label="过滤参数"><table className="centered-table sql-filters"><thead><tr><th>过滤参数</th><th>条件与字段</th><th>说明</th><th>默认值</th><th>对外提供</th></tr></thead><tbody>
        {filters.map(f=>{
          const p = parameters.find(v=>v.name===f.name)
          return p && <tr key={f.name}><td><code>{f.name}</code></td><td className="sql-filter-rule">{filterText(f,columns)}</td>
            <td>{labelInput(p)}</td><td>{defaultInput(p)}</td>
            <td><div className="sql-parameter-actions">{exposure(p)}
              <FilterEditor columns={columns} used={parameters.map(v=>v.name)} save={saveFilter} blocked={filterBlocked} current={f} parameter={p}/>
              <Button className="icon-button" aria-label={'移除过滤参数 '+f.name} title="移除过滤参数" disabled={parsing} onClick={()=>dropFilter(f.name)}><Trash2 size={16} aria-hidden/></Button></div></td></tr>
        })}
      </tbody></table></TableScroll>}
      {!!written.length && <TableScroll label="语句参数"><table className="centered-table sql-written"><thead><tr><th>语句参数</th><th>说明</th><th>类型</th><th>取值</th><th>默认值</th><th>对外提供</th></tr></thead><tbody>
        {written.map(p=>{
          const linked = !!p.parameterId
          return <tr key={p.name}><td><code>{p.name}</code></td><td>{labelInput(p)}</td>
            <td><select className="hub-cell" aria-label={p.name+' 类型'} disabled={linked} value={p.type} onChange={e=>patchParameter(p.name,{type:e.target.value as ParameterType,text:''})}>
              {Object.entries(parameterTypes).map(([k,n])=><option key={k} value={k}>{n}</option>)}</select></td>
            <td><select className="hub-cell" aria-label={p.name+' 取值'} disabled={linked} value={p.shape||''} onChange={e=>patchParameter(p.name,{shape:e.target.value as ''|'list',text:''})}>
              <option value="">{parameterShapes.scalar}</option><option value="list">{parameterShapes.list}</option></select></td>
            <td>{defaultInput(p)}</td><td>{exposure(p)}</td></tr>
        })}
      </tbody></table></TableScroll>}
      {!parameters.length && <p className="muted">还没有参数。解析字段后点击「添加过滤参数」，选择匹配字段和条件即可，不会改写 SQL 语句。</p>}
      {parameterError && <Guidance tone="warning">{parameterError}</Guidance>}
    </Card>
    {!!columns.length && <>
      <Card icon={FilePenLine} title="业务定义"><div className="hub-grid">
        <TextInput label="数据集名称" required maxLength={40} value={profile.name} onChange={e=>{setProfile({...profile,name:e.target.value});changed()}}/>
        <TextInput label="分类" maxLength={80} value={profile.category||''} onChange={e=>{setProfile({...profile,category:e.target.value});changed()}}/>
        <TextInput label="标签" maxLength={200} value={profile.tags||''} onChange={e=>{setProfile({...profile,tags:e.target.value});changed()}}/>
        <TextInput label="业务说明" maxLength={1000} value={profile.description||''} onChange={e=>{setProfile({...profile,description:e.target.value});changed()}}/>
      </div></Card>
      <Card className="dataset-columns" icon={Table2} title="输出字段" subtitle={'已选 '+kept.length+' / '+columns.length}
        help="字段与类型来自语句的查询结果。需要调整类型时，请在语句中使用 CAST。单位不适用时可留空。" actions={<>
          <Button onClick={()=>{setExcluded(new Set());changed()}}>全选</Button>
          <Button onClick={()=>{setExcluded(new Set(columns.map(c=>c.id)));changed()}}>清空选择</Button></>}>
        <TableScroll label="输出字段"><table><thead><tr><th>保留</th><th>输出列</th><th>业务名称</th><th>单位</th><th>说明</th></tr></thead><tbody>
          {columns.map(c=>{
            const selected = !excluded.has(c.id)
            return <tr key={c.id} aria-selected={selected}>
              <td><input type="checkbox" checked={selected} aria-label={'保留 '+c.columnName} onChange={e=>{
                const next = new Set(excluded)
                if (e.target.checked) next.delete(c.id)
                else next.add(c.id)
                setExcluded(next); changed()
              }}/></td>
              <td>{c.columnName}<small className="subline">{parameterTypes[c.type as ParameterType]||c.type}</small></td>
              {(['name','unit','description'] as const).map((k,i)=><td key={k} data-label={['业务名称','单位','说明'][i]}>
                <input className="hub-cell" aria-label={c.columnName+['业务名称','单位','说明'][i]} disabled={!selected} value={c[k]||''} placeholder={k==='unit'?'无单位':undefined}
                  onChange={e=>patchColumn(c.id,{[k]:e.target.value})}/></td>)}
            </tr>
          })}
        </tbody></table></TableScroll>
        {invalidNames && <Guidance tone="warning">业务名称须非空且不重复，最长 80 个字符，不能使用 __rowKey。</Guidance>}
      </Card>
      <DatasetPreview base={base} csrf={csrf} body={{spec}} fields={output} parameters={trial} statement disabled={incomplete}/>
      <ErrorNotice error={error}/>
    </>}
    {!columns.length && !parsing && <Empty>填写语句后点击「解析字段」，即可设置输出字段。</Empty>}
    <div className="actions dataset-submit">{link(root+'/datasets','取消')}
      <Button busy={saving} primary disabled={!!blocked||!columns.length} tooltip={blocked} onClick={save}><Save size={16} aria-hidden/>{old?'保存修改':'创建数据集'}</Button>
    </div>
  </>
}
