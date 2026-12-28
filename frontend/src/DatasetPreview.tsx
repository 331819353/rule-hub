import { Eye, ListFilter, Plus, X } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { admin, type QueryInputFormats, type Field } from './api'
import { inputFormatHint } from './FixedQueryInputs'
import { makeParams } from './Preview'
import { parameterTypes, type ParameterType } from './parameterAssetConfig'
import { Button, Card, DateInput, Empty, ErrorNotice, numericColumn, Select, TableScroll, TextInput } from './ui'

export type TrialParameter = {type: string; shape?: string; required?: boolean; /** 不传时不筛选。 */ optional?: boolean}
export type TrialParameters = Record<string, TrialParameter>
/** 预览条件。多值运算符（等于任一、包含任一关键词等）的取值放在 values，其余放在 value。 */
type TrialFilter = {id: string; value: string; operator: string; values?: string[]}
type Sample = {
  columns: {field: string; label: string; type: string}[]; rows: {data: Record<string,unknown>}[]
  count: number; nulls: Record<string,number>; duplicates: number; counts: number[]
}

const comparisons = {eq:'等于',neq:'不等于',gt:'大于',gte:'大于等于',lt:'小于',lte:'小于等于',in:'等于任一',notIn:'不等于任一',contains:'包含任一关键词',notContains:'不含任何关键词',isNull:'为空',isNotNull:'非空'}

/** 与查询引擎的类型约束对齐：文本也可比较大小（逐字比较，适合定长编码、年月）；布尔值只比较相等。 */
function supportsComparison(type: string | undefined, operator: string) {
  if (operator==='isNull' || operator==='isNotNull') return true
  if (operator==='eq' || operator==='neq') return type!=='stringList'
  if (operator==='in' || operator==='notIn') return type!=='stringList' && type!=='boolean'
  if (operator==='contains' || operator==='notContains') return type==='string'
  return ['date','timestamp','integer','decimal','string'].includes(type||'')
}

/** 取多个值的运算符：等于任一、不等于任一按任一值精确匹配；包含任一关键词、不含任何关键词按子串匹配。 */
export function multiValueOperator(operator?: string) {
  return operator==='in' || operator==='notIn' || operator==='contains' || operator==='notContains'
}

/**
 * 多值输入：一个输入框收集多个取值标签，不需要多个输入框。
 * 回车、输入逗号（中英文）或粘贴多行文本即拆分为标签；点标签上的 × 或在空输入框按退格删除。
 * 重复值自动忽略。
 */
export function ValuesInput({label, values, change, disabled, placeholder='输入后回车添加，可粘贴多行'}: {
  label: string; values: string[]; change: (next: string[]) => void; disabled?: boolean; placeholder?: string
}) {
  const [draft,setDraft] = useState('')
  /** 把一段文本按逗号与换行拆分，去空、去重后追加。 */
  function add(text: string) {
    const items = text.split(/[,，\n\r\t]/).map(v=>v.trim()).filter(Boolean)
    setDraft('')
    if (items.length) change([...values, ...items.filter((v,i)=>!values.includes(v) && items.indexOf(v)===i)])
  }
  return <label className="field values-field"><span className="field-label">{label}</span>
    <span className="values-input" data-disabled={disabled || undefined}>
      {values.map((v,i)=><span className="value-chip" key={v}>{v}
        <button type="button" disabled={disabled} aria-label={'移除 '+v} onClick={e=>{e.preventDefault();change(values.filter((_,j)=>j!==i))}}><X size={12} aria-hidden/></button></span>)}
      <input value={draft} disabled={disabled} aria-label={label} placeholder={values.length ? '' : placeholder} size={Math.max(8, contentSize(draft))}
        onChange={e=>{ const text=e.target.value; if (/[,，]/.test(text)) add(text); else setDraft(text) }}
        onPaste={e=>{ const text=e.clipboardData.getData('text'); if (/[,，\n\t]/.test(text)) { e.preventDefault(); add(draft+text) } }}
        onKeyDown={e=>{
          if (e.key==='Enter') { e.preventDefault(); add(draft) }
          else if (e.key==='Backspace' && !draft && values.length) change(values.slice(0,-1))
        }}
        onBlur={()=>add(draft)}/>
    </span>
  </label>
}

/** 两种过滤表单共用运算符，避免页面提供引擎不支持的组合。 */
export function comparisonOptions(type?: string) {
  return Object.entries(comparisons).filter(([op])=>supportsComparison(type,op))
}

/** 展示已保存的过滤方式，历史版本中未识别的比较方式保留原标识。 */
export function comparisonName(op: string) {
  return comparisons[op as keyof typeof comparisons] || op
}

/** 只在页面使用本地时间控件，发送时将明确的时间点转换到服务端接受的 RFC3339 格式。 */
export function trialValue(label: string, parameter: TrialParameter, value: string) {
  if (!parameter.shape && parameter.type === 'timestamp' && value) {
    const time = new Date(value)
    if (!Number.isFinite(time.valueOf())) throw new Error('请填写有效的' + label + '。')
    return time.toISOString()
  }
  // 以固定键复用查询表单的类型校验，避免将别名、参数编码误作对象内置属性。
  const result = makeParams([{...parameter, name:'value', label, required:true}], {value})
  if (result.error || !result.params) throw new Error(result.error)
  return result.params.value
}

/** 依据字段类型选择控件。枚举和布尔值都有明确的空选项，数字 0 和假值均可正常提交。 */
/**
 * 按输入内容估算文本框宽度（字符数），中日韩等全角字符按两个字符计，供胶囊输入框随内容扩宽；
 * 支持 CSS field-sizing 的浏览器会以样式为准，此值作为其余浏览器的回退。
 */
export function contentSize(value: string, min = 3) {
  let width = 0
  for (const ch of value) width += /[\u1100-\u115f\u2e80-\ua4cf\uac00-\ud7a3\uf900-\ufaff\ufe30-\ufe4f\uff00-\uff60\uffe0-\uffe6]/.test(ch) ? 2 : 1
  return Math.max(min, width + 1)
}

/**
 * 试算输入控件。pill 模式用于胶囊样式的参数行：不显示占位文字（默认空），格式提示改为字段名旁的问号说明，
 * 文本框宽度随内容自动扩展。
 */
export function TrialInput({label, parameter, value, change, disabled, pill}: {
  label: string; parameter: TrialParameter & {enum?: unknown[]}; value: string; change: (value: string) => void; disabled?: boolean; pill?: boolean
}) {
  const {type, shape, required} = parameter
  const props = {label, value, required, disabled}
  /** 占位提示：普通模式显示在输入框内，胶囊模式改为问号说明并按内容设置宽度。 */
  const text = (placeholder: string) => pill ? {hint: placeholder, size: contentSize(value)} : {placeholder}
  if (shape === 'list' || shape === 'range') return <TextInput {...props}
    {...text(shape === 'list' ? '多个值用逗号分隔' : '下界,上界')} onChange={e=>change(e.target.value)}/>
  if (type === 'boolean' || parameter.enum?.length) return <Select {...props} onChange={e=>change(e.target.value)}>
    <option value="">请选择</option>
    {(parameter.enum?.length ? parameter.enum : [true,false]).map(v=><option key={String(v)} value={String(v)}>
      {v===true?'是':v===false?'否':String(v)}
    </option>)}
  </Select>
  if (type === 'date') return <DateInput label={label} value={value} required={required} readOnly={disabled} onValueChange={change}/>
  if (type === 'timestamp') return <TextInput {...props} type="datetime-local" step="1" onChange={e=>change(e.target.value)}/>
  return <TextInput {...props} inputMode={type==='integer'?'numeric':type==='decimal'?'decimal':'text'}
    {...text(disabled?'请先选择字段':'请输入'+(parameterTypes[type as ParameterType] || '值'))} onChange={e=>change(e.target.value)}/>
}

/** 仅提交当前定义引用且实际填写的参数，未填的可选参数交给服务端应用已保存的默认值。 */
export function trialOverrides(parameters: TrialParameters, values: Record<string,string>, requireValues=true) {
  return Object.fromEntries(Object.entries(parameters).flatMap(([code,p])=>{
    const value = Object.hasOwn(values,code) ? values[code] : ''
    if (!value && (!requireValues || !p.required)) return []
    return [[code, trialValue('参数 '+code, p, value)]]
  }))
}

/** 已声明参数与返回字段分列显示，避免同名时把覆盖默认值误当成追加筛选。 */
export function TrialOverrides({parameters, values, change}: {
  parameters: TrialParameters; values: Record<string,string>; change: (next: Record<string,string>) => void
}) {
  if (!Object.keys(parameters).length) return null
  return <div className="hub-grid">
    {Object.entries(parameters).map(([code,p])=><TrialInput key={code} parameter={p}
      label={'试算参数 '+code+(p.required?'':p.optional?'（留空不筛选）':'（留空用默认值）')} value={Object.hasOwn(values,code)?values[code]:''}
      change={value=>change({...values,[code]:value})}/>)}
  </div>
}

/** 保留完整入参路径用于提交，把嵌套位置显示为可读层级，不要求用户填写 JSON。 */
function inputField(path: string): Field {
  const alias = path.slice(1).split('/').map(item=>item.replaceAll('~1','/').replaceAll('~0','~')).join(' › ')
  return {fieldId:path,alias,type:'string'}
}

/**
 * 新建、修订及详情共用相同的试算口径。
 * “对外参数”只作展示：接口数据集列出全部接口入参（不可操作），数据表列出全部已选字段，
 * 提供 onExternalChange 时可移除并随数据集保存（external 为移除的字段标识）。对外参数不再
 * 作为预览过滤项；预览时如需过滤，在“数据示例”中添加比较条件，只影响本次示例。
 */
export function DatasetPreview({base,csrf,body,fields,parameters={},queryInputs,queryInputFormats,disabled,parameterFields,filterFields,savedFilter,unavailable,external=[],onExternalChange,statement}: {
  base:string; csrf:string; body:{spec:unknown}|{id:string}; fields:Field[]; parameters?:TrialParameters; disabled?:boolean
  queryInputs?:string[]; queryInputFormats?:QueryInputFormats
  parameterFields?:ReactNode; filterFields?:ReactNode; savedFilter?:ReactNode; unavailable?:boolean
  external?:string[]; onExternalChange?:(next:string[])=>void
  /** SQL 数据集：参数由语句决定并在独立卡片中列出，这里只提供试算值。 */
  statement?:boolean
}) {
  const [filters,setFilters] = useState<TrialFilter[]>([])
  const [values,setValues] = useState<Record<string,string>>({})
  const [sample,setSample] = useState<Sample>()
  const [error,setError] = useState<unknown>()
  const [busy,setBusy] = useState(false)
  const request = useRef<AbortController | null>(null)
  const key = JSON.stringify([body,parameters,queryInputs,queryInputFormats])
  const api = queryInputs !== undefined
  const choices = queryInputs?.map(inputField) ?? fields
  // 接口入参全部对外且不可移除；数据表按已保存的移除项分为对外和已移除两组。
  const removable = !api && !!onExternalChange
  const shown = api ? choices : choices.filter(f=>!external.includes(f.fieldId))
  const hidden = api ? [] : choices.filter(f=>external.includes(f.fieldId))
  const canFilter = !!fields.length && filters.length<32 && filters.every(f=>f.id)
  const byId = new Map(fields.map(f=>[f.fieldId,f]))

  // 取消过期请求，不能用前一份配置的结果覆盖当前反馈；丢弃引用已不存在字段的条件与参数值。
  useEffect(()=>{
    setSample(undefined)
    setError(undefined)
    setBusy(false)
    if (filters.some(f=>f.id&&!byId.has(f.id))) setFilters(filters.filter(f=>!f.id||byId.has(f.id)))
    const stale = Object.keys(values).filter(k=>!Object.hasOwn(parameters,k))
    if (stale.length) setValues(Object.fromEntries(Object.entries(values).filter(([k])=>!stale.includes(k))))
    return ()=>request.current?.abort()
  },[key,fields.map(f=>f.fieldId).join('\n'),filters,values])

  /** 按当前定义读取示例，只追加本次填写的比较条件与试算参数，不修改已保存的定义。 */
  async function preview() {
    const controller = new AbortController()
    request.current = controller
    setBusy(true)
    setError(undefined)
    setSample(undefined)
    try {
      const conditions = filters.map(({id,operator,value,values})=>{
        const field = byId.get(id)
        if (!field) throw new Error('请选择过滤字段，或移除未使用的条件。')
        const empty = operator==='isNull' || operator==='isNotNull'
        const label = '“'+(field.alias||id)+'”的过滤值'
        if (multiValueOperator(operator)) {
          const items = values || []
          if (!items.length) throw new Error('请为'+label+'至少添加一个值。')
          return {fieldId:id,operator,value:items.map(v=>trialValue(label, field, v))}
        }
        return {fieldId:id,operator,value:empty ? undefined : trialValue(label, field, value)}
      })
      const params = trialOverrides(parameters,values)
      const result = await admin<Sample>(base+'/datasets/preview',{method:'POST',csrf,signal:controller.signal,body:{...body,params,filters:conditions}})
      if (!controller.signal.aborted) setSample(result)
    } catch (e) {
      if (!controller.signal.aborted) setError(e)
    } finally {
      if (!controller.signal.aborted) setBusy(false)
    }
  }

  /** 对外参数的显示名称：接口入参显示可读层级，数据表字段附带类型。 */
  function fieldLabel(f:Field) {
    return (f.alias || f.columnName || f.fieldId)+(api ? '' : ' · '+(parameterTypes[f.type as ParameterType] || f.type))
  }
  /** 过滤字段可以重复使用，例如在同一数值列上分别设置上下界。 */
  function updateFilter(index:number, next?:TrialFilter) {
    setFilters(current=>next ? current.map((item,i)=>index===i?next:item) : current.filter((_,i)=>i!==index))
  }

  // 预览后的统计属于元数据，直接显示；预览前的用法说明收进标题旁的问号提示。
  const subtitle = sample
    ? '读取 '+sample.counts[0]+' 行 · 输出 '+sample.count+' 行 · 重复 '+sample.duplicates+' 行 · 最多展示 60 行'
    : undefined
  const externalHelp = api
    ? '接口数据集对外提供全部接口入参，仅作展示，不可移除，也不参与数据预览。'
    : '数据表对外提供全部已选字段，仅作展示，不参与数据预览。'+(removable ? '可移除不需要对外的字段，随数据集保存。' : '')
  // 数据过滤只属于定制数据集（过滤条件、统一参数）；直取接口的默认值是对外参数的取值，放在对外参数卡片里。
  const definition = !!(savedFilter || filterFields || Object.keys(parameters).length)
  return <>
    {!statement && <Card icon={ListFilter} title="对外参数" subtitle={(api?'接口入参 ':'字段 ')+shown.length+(hidden.length?' · 已移除 '+hidden.length:'')} help={externalHelp}
      actions={removable && !!hidden.length && <div className="dataset-trial-restore">
        <Select label="恢复字段" value="" onChange={e=>onExternalChange!(external.filter(k=>k!==e.target.value))}>
          <option value="">{'已移除 '+hidden.length+' 项，选择后恢复'}</option>
          {hidden.map(f=><option key={f.fieldId} value={f.fieldId}>{fieldLabel(f)}</option>)}
        </Select>
        <Button onClick={()=>onExternalChange!([])}><Plus size={16} aria-hidden/>恢复全部</Button>
      </div>}>
      {shown.length ? <ul className="dataset-trial-list" aria-label="对外参数">
        {shown.map(f=>{
          const label = fieldLabel(f)
          return <li className="dataset-trial-pill dataset-external-pill" key={f.fieldId}>
            <span>{label}</span>
            {api && queryInputFormats?.[f.fieldId] && <small className="muted">{inputFormatHint(queryInputFormats[f.fieldId])}</small>}
            {removable && <Button className="icon-button trial-pill-remove" aria-label={'移除对外参数 '+label} disabled={unavailable}
              onClick={()=>onExternalChange!([...external,f.fieldId])}><X size={14} aria-hidden/></Button>}
          </li>
        })}
      </ul> : <p className="muted" role="status">{api ? '该接口没有业务入参。' : '没有对外参数。'}</p>}
      {parameterFields && <fieldset disabled={unavailable} className="hub-fieldset dataset-external-defaults">{parameterFields}</fieldset>}
    </Card>}
    {definition && <Card icon={ListFilter} title={statement ? '试算参数' : '数据过滤'} help={statement ? '试算值只影响本次数据示例，留空时使用默认值。' : filterFields ? '过滤条件随数据集保存，可使用未保留的上游字段。' : '已保存的过滤条件；试算参数只影响本次数据示例。'}>
      <fieldset disabled={unavailable} className="hub-fieldset hub-stack dataset-trial">
        {savedFilter}
        {filterFields}
        <TrialOverrides parameters={parameters} values={values} change={setValues}/>
      </fieldset>
    </Card>}
    <Card icon={Eye} title="数据示例" subtitle={subtitle} help="按当前设置读取数据，最多展示 60 行。需要过滤时添加比较条件，条件只影响本次数据示例。"
      actions={<>
        {!filterFields && <Button disabled={!canFilter || unavailable} onClick={()=>setFilters([...filters,{id:'',operator:'eq',value:''}])}>
          <Plus size={16} aria-hidden/>添加过滤条件</Button>}
        <Button busy={busy} disabled={disabled||unavailable} onClick={preview}><Eye size={16} aria-hidden/>预览数据</Button>
      </>}>
      {!filterFields && !!filters.length && <fieldset disabled={unavailable} className="hub-fieldset dataset-trial">
        <ul className="dataset-trial-list" aria-label="预览条件">
          {/* 条件胶囊：字段 · 比较方式 · 值，控件名称仅供读屏软件读取。 */}
          {filters.map((item,i)=>{
            const f = byId.get(item.id)
            const noValue = item.operator==='isNull' || item.operator==='isNotNull'
            const filled = noValue || (multiValueOperator(item.operator) ? !!item.values?.length : !!item.value.trim())
            return <li className="dataset-trial-pill dataset-condition-pill" key={'condition-'+i}
              data-filled={f && filled ? '' : undefined}>
              <Select label="过滤字段" value={item.id} onChange={e=>{
                const id=e.target.value
                updateFilter(i,{id,operator:byId.get(id)?.type==='stringList'?'isNotNull':'eq',value:''})
              }}>
                <option value="">选择字段</option>
                {fields.map(field=><option key={field.fieldId} value={field.fieldId}>{field.alias||field.fieldId}</option>)}
              </Select>
              <Select label="比较方式" value={item.operator} disabled={!f} onChange={e=>updateFilter(i,{...item,operator:e.target.value,value:'',values:[]})}>
                {comparisonOptions(f?.type).map(([k,n])=><option key={k} value={k}>{n}</option>)}
              </Select>
              {!noValue && (multiValueOperator(item.operator)
                ? <ValuesInput label="过滤值" values={item.values||[]} disabled={!f} change={values=>updateFilter(i,{...item,values})}/>
                : <TrialInput label="过滤值" parameter={f||{type:'string'}} disabled={!f} pill
                  value={item.value} change={value=>updateFilter(i,{...item,value})}/>)}
              <Button className="icon-button trial-pill-remove" aria-label={'移除过滤字段 '+(i+1)} onClick={()=>updateFilter(i)}><X size={14} aria-hidden/></Button>
            </li>
          })}
        </ul>
      </fieldset>}
      <ErrorNotice error={error}/>
      {unavailable ? <p className="muted">上游不可用，暂时无法预览。</p>
        : sample ? <SampleView sample={sample}/>
        : !error && <p className="dataset-sample-empty" role="status">{busy?'正在读取数据…':disabled?'请先补齐业务字段和过滤条件。':'点击“预览数据”查看本次试算结果。'}</p>}
    </Card>
  </>
}

/** 汇总统计覆盖所有匹配记录，表格仅展示后台截取的样本。 */
function SampleView({sample}: {sample: Sample}) {
  if (!sample.count) return <Empty>当前条件没有匹配数据。</Empty>
  return <TableScroll label="预览结果">
    <table><thead><tr>{sample.columns.map(c=><th className={numericColumn(c.type)} key={c.field}>
      {c.label || c.field}<small className="subline">{c.type} · 空值 {sample.nulls[c.field] || 0}</small>
    </th>)}</tr></thead>
    <tbody>{sample.rows.map((r,i)=><tr key={i}>{sample.columns.map(c=><td className={numericColumn(c.type)} key={c.field}>
      {r.data[c.field]==null?'—':String(r.data[c.field])}
    </td>)}</tr>)}</tbody></table>
  </TableScroll>
}
