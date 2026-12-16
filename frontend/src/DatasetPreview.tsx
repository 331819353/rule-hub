import { Eye, ListFilter, Plus, X } from 'lucide-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import { admin, type Field } from './api'
import { makeParams } from './Preview'
import { parameterTypes, type ParameterType } from './parameterAssetConfig'
import { Button, Card, DateInput, Empty, ErrorNotice, numericColumn, Select, TableScroll, TextInput } from './ui'

export type TrialParameter = {type: string; shape?: string; required?: boolean}
export type TrialParameters = Record<string, TrialParameter>
type Selection = {id: string; value: string}
type TrialFilter = Selection & {operator: string}
type Sample = {
  columns: {field: string; label: string; type: string}[]; rows: {data: Record<string,unknown>}[]
  count: number; nulls: Record<string,number>; duplicates: number; counts: number[]
}

const comparisons = {eq:'等于',neq:'不等于',gt:'大于',gte:'大于等于',lt:'小于',lte:'小于等于',contains:'包含',notContains:'不包含',isNull:'为空',isNotNull:'非空'}

/** 与查询引擎的类型约束对齐，文本和布尔字段不提供数值排序运算。 */
function supportsComparison(type: string | undefined, operator: string) {
  if (operator==='isNull' || operator==='isNotNull') return true
  if (operator==='eq' || operator==='neq') return type!=='stringList'
  if (operator==='contains' || operator==='notContains') return type==='string'
  return ['date','timestamp','integer','decimal'].includes(type||'')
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
export function TrialInput({label, parameter, value, change, disabled}: {
  label: string; parameter: TrialParameter & {enum?: unknown[]}; value: string; change: (value: string) => void; disabled?: boolean
}) {
  const {type, shape, required} = parameter
  const props = {label, value, required, disabled}
  if (shape === 'list' || shape === 'range') return <TextInput {...props}
    placeholder={shape === 'list' ? '多个值用逗号分隔' : '下界,上界'} onChange={e=>change(e.target.value)}/>
  if (type === 'boolean' || parameter.enum?.length) return <Select {...props} onChange={e=>change(e.target.value)}>
    <option value="">请选择</option>
    {(parameter.enum?.length ? parameter.enum : [true,false]).map(v=><option key={String(v)} value={String(v)}>
      {v===true?'是':v===false?'否':String(v)}
    </option>)}
  </Select>
  if (type === 'date') return <DateInput label={label} value={value} required={required} readOnly={disabled} onValueChange={change}/>
  if (type === 'timestamp') return <TextInput {...props} type="datetime-local" step="1" onChange={e=>change(e.target.value)}/>
  return <TextInput {...props} inputMode={type==='integer'?'numeric':type==='decimal'?'decimal':'text'}
    placeholder={disabled?'请先选择字段':'请输入'+(parameterTypes[type as ParameterType] || '值')} onChange={e=>change(e.target.value)}/>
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
      label={'试算参数 '+code+(p.required?'':'（留空用默认值）')} value={Object.hasOwn(values,code)?values[code]:''}
      change={value=>change({...values,[code]:value})}/>)}
  </div>
}

/** 保留完整入参路径用于提交，把嵌套位置显示为可读层级，不要求用户填写 JSON。 */
function inputField(path: string): Field {
  const alias = path.slice(1).split('/').map(item=>item.replaceAll('~1','/').replaceAll('~0','~')).join(' › ')
  return {fieldId:path,alias,type:'string'}
}

/** 新建、修订及详情共用相同的试算口径。接口入参随上游请求发送，数据库字段按标识在返回数据中匹配。 */
export function DatasetPreview({base,csrf,body,fields,parameters={},queryInputs,disabled,parameterFields,filterFields,savedFilter,unavailable}: {
  base:string; csrf:string; body:{spec:unknown}|{id:string}; fields:Field[]; parameters?:TrialParameters; disabled?:boolean
  queryInputs?:string[]
  parameterFields?:ReactNode; filterFields?:ReactNode; savedFilter?:ReactNode; unavailable?:boolean
}) {
  const [rows,setRows] = useState<Selection[]>([{id:'',value:''}])
  const [filters,setFilters] = useState<TrialFilter[]>([])
  const [values,setValues] = useState<Record<string,string>>({})
  const [sample,setSample] = useState<Sample>()
  const [error,setError] = useState<unknown>()
  const [busy,setBusy] = useState(false)
  const request = useRef<AbortController | null>(null)
  const key = JSON.stringify([body,parameters,queryInputs])
  const api = queryInputs !== undefined
  const choices = queryInputs?.map(inputField) ?? fields
  const selected = rows.map(row=>choices.find(f=>f.fieldId===row.id))
  const canAdd = rows.length < choices.length && selected.every(Boolean)
  const canFilter = !!fields.length && filters.length<32 && filters.every(f=>f.id)
  const byId = new Map(fields.map(f=>[f.fieldId,f]))

  // 取消过期请求，不能用前一份配置的结果覆盖当前反馈。取消保留的字段同时丢弃先前的试算值。
  useEffect(()=>{
    setSample(undefined)
    setError(undefined)
    setBusy(false)
    if (rows.some((r,i)=>r.id && !selected[i])) setRows(rows.map((r,i)=>selected[i]?r:{id:'',value:''}))
    if (filters.some(f=>f.id&&!byId.has(f.id))) setFilters(filters.filter(f=>!f.id||byId.has(f.id)))
    const stale = Object.keys(values).filter(k=>!Object.hasOwn(parameters,k))
    if (stale.length) setValues(Object.fromEntries(Object.entries(values).filter(([k])=>!stale.includes(k))))
    return ()=>request.current?.abort()
  },[key,rows,filters,values])

  /** 先校验已选行，再向后台提交临时筛选。空白行不限制查询，已选字段则必须填写值。 */
  async function preview() {
    const controller = new AbortController()
    request.current = controller
    setBusy(true)
    setError(undefined)
    setSample(undefined)
    try {
      const trial = Object.fromEntries(rows.flatMap((r,i)=>{
        const field = selected[i]
        if (!field) return []
        return [[field.fieldId, trialValue('“'+(field.alias||field.fieldId)+'”的试算值',field,r.value)]]
      }))
      // 仅对本次数据示例追加比较条件，不修改上游保存的过滤定义。
      const conditions = filters.map(({id,operator,value})=>{
        const field = byId.get(id)
        if (!field) throw new Error('请选择过滤字段，或移除未使用的条件。')
        const empty = operator==='isNull' || operator==='isNotNull'
        return {fieldId:id,operator,value:empty ? undefined : trialValue('“'+(field.alias||id)+'”的过滤值', field, value)}
      })
      const params = trialOverrides(parameters,values)
      const inputs = api ? {apiInputs:trial} : {fieldValues:trial}
      const result = await admin<Sample>(base+'/datasets/preview',{method:'POST',csrf,signal:controller.signal,body:{...body,params,...inputs,filters:conditions}})
      if (!controller.signal.aborted) setSample(result)
    } catch (e) {
      if (!controller.signal.aborted) setError(e)
    } finally {
      if (!controller.signal.aborted) setBusy(false)
    }
  }

  /** 切换字段时清空旧类型的值，删除最后一行后仍保留可直接使用的空选择器。 */
  function update(index:number, row?:Selection) {
    const next = row ? rows.map((r,i)=>i===index?row:r) : rows.filter((_,i)=>i!==index)
    setRows(next.length?next:[{id:'',value:''}])
  }
  /** 过滤字段可以重复使用，例如在同一数值列上分别设置上下界。 */
  function updateFilter(index:number, next?:TrialFilter) {
    setFilters(current=>next ? current.map((item,i)=>index===i?next:item) : current.filter((_,i)=>i!==index))
  }

  const subtitle = sample
    ? '读取 '+sample.counts[0]+' 行 · 输出 '+sample.count+' 行 · 重复 '+sample.duplicates+' 行 · 最多展示 60 行'
    : '按当前设置读取数据，最多展示 60 行。'
  const parameterHint = api
    ? choices.length ? '选择接口入参并填写试算值。未指定的入参沿用默认值。' : '该接口没有可填写的业务入参，可直接预览。'
    : '可选当前数据集的全部字段，多个试算值须同时匹配。不选字段可直接预览。'
  return <>
    <Card icon={ListFilter} title="试算参数">
      <fieldset disabled={unavailable} className="hub-fieldset hub-stack dataset-trial">
        <section aria-label="参数字段" className="hub-stack">
          <div className="dataset-group-heading">
            <div><h3>参数字段</h3><p>{parameterHint}</p></div>
            {choices.length>1 && <Button disabled={!canAdd} onClick={()=>setRows([...rows,{id:'',value:''}])}><Plus size={16} aria-hidden/>添加试算参数</Button>}
          </div>
          {!!choices.length && rows.map((row,i)=><div className="hub-line dataset-trial-row" key={i}>
            <Select label={api?'接口入参':'返回字段'} value={row.id} onChange={e=>update(i,{id:e.target.value,value:''})}>
              <option value="">{api?'选择接口入参':'选择返回字段'}</option>
              {choices.map(f=><option key={f.fieldId} value={f.fieldId} disabled={rows.some((r,j)=>i!==j&&r.id===f.fieldId)}>
                {f.alias || f.columnName || f.fieldId}{!api && ' · '+(parameterTypes[f.type as ParameterType] || f.type)}
              </option>)}
            </Select>
            <TrialInput label="试算值" parameter={selected[i]||{type:'string'}} disabled={!selected[i]}
              value={row.value} change={value=>update(i,{...row,value})}/>
            <Button aria-label={'移除试算参数 '+(i+1)} disabled={rows.length===1&&!row.id} onClick={()=>update(i)}><X size={16} aria-hidden/>移除</Button>
          </div>)}
          {parameterFields}
        </section>
        <section aria-label="过滤字段" className="hub-stack">
          <div className="dataset-group-heading">
            <div><h3>过滤字段</h3><p>{filterFields?'以下条件会随数据集保存。可使用未保留的上游字段过滤。':'按返回字段筛选数据，只影响本次数据示例。'}</p></div>
            {!filterFields && <Button disabled={!canFilter} onClick={()=>setFilters([...filters,{id:'',operator:'eq',value:''}])}>
              <Plus size={16} aria-hidden/>添加过滤字段</Button>}
          </div>
          {savedFilter}
          {filterFields || filters.map((item,i)=>{
            const f = byId.get(item.id)
            const noValue = item.operator==='isNull' || item.operator==='isNotNull'
            return <div className="hub-line dataset-trial-row" key={i}>
              <Select label="过滤字段" value={item.id} onChange={e=>{
                const id=e.target.value
                updateFilter(i,{id,operator:byId.get(id)?.type==='stringList'?'isNotNull':'eq',value:''})
              }}>
                <option value="">选择过滤字段</option>
                {fields.map(field=><option key={field.fieldId} value={field.fieldId}>{field.alias||field.fieldId}</option>)}
              </Select>
              <Select label="比较方式" value={item.operator} disabled={!f} onChange={e=>updateFilter(i,{...item,operator:e.target.value,value:''})}>
                {comparisonOptions(f?.type).map(([k,n])=><option key={k} value={k}>{n}</option>)}
              </Select>
              {!noValue && <TrialInput label="过滤值" parameter={f||{type:'string'}} disabled={!f}
                value={item.value} change={value=>updateFilter(i,{...item,value})}/>}
              <Button aria-label={'移除过滤字段 '+(i+1)} onClick={()=>updateFilter(i)}><X size={16} aria-hidden/>移除</Button>
            </div>
          })}
          <TrialOverrides parameters={parameters} values={values} change={setValues}/>
        </section>
      </fieldset>
    </Card>
    <Card icon={Eye} title="数据示例" subtitle={subtitle}
      actions={<Button busy={busy} disabled={disabled||unavailable} onClick={preview}><Eye size={16} aria-hidden/>预览数据</Button>}>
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
