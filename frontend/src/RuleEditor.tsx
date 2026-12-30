import { Trash2 } from 'lucide-react'
import { Fragment, useEffect, useState, type ReactNode } from 'react'
import { arrayValue, objectValue, textValue, type Field, type JsonObject } from './api'
import { localParameterLabel, type SceneLocalParameter } from './localParameters'
import { AddButton, Button, DateInput, Empty, ErrorNotice, Guidance, HelpTip, Loading, OrderButtons, RemoveButton, Select, TableScroll, TextInput } from './ui'

export const operationNames: Record<string, string> = {
  eq: '等于', neq: '不等于', gt: '大于', gte: '大于等于', lt: '小于', lte: '小于等于',
  contains: '包含（模糊匹配）', notContains: '不包含',
  isNull: '为空', isNotNull: '不为空', in: '在列表中', notIn: '不在列表中',
}
const fieldName = (field: Field) => field.label || field.alias || field.columnName || field.fieldId

export function operators(field?: Field) {
  const type = field?.type
  const common = ['isNull', 'isNotNull']
  if (type === 'stringList') return common
  const ordered = type && ['integer', 'decimal', 'date', 'timestamp'].includes(type)
  const textFuzzy = type === 'string' ? ['contains', 'notContains'] : []
  return ['eq', 'neq', ...textFuzzy, ...(ordered ? ['gt', 'gte', 'lt', 'lte'] : []), ...common, 'in', 'notIn']
}

// Use the field's wire type when editing a literal or a unit-local parameter value.
export function TypedValue({ label, type, value, change, readOnly, choices }: {
  label: string; type: string; value: unknown; change: (value: unknown) => void; readOnly: boolean; choices?: unknown[]
}) {
  if (choices?.length || type === 'boolean') {
    const entries = choices?.length ? choices : [true, false]
    return <Select label={label} value={value === undefined ? '' : JSON.stringify(value)} disabled={readOnly}
      onChange={e => change(entries.find(item => JSON.stringify(item) === e.target.value))}>
      <option value="">请选择</option>{entries.map(item => <option key={JSON.stringify(item)} value={JSON.stringify(item)}>
        {typeof item === 'boolean' ? item ? '是' : '否' : String(item)}</option>)}
    </Select>
  }
  if (type === 'stringList') {
    const items = arrayValue<string>(value)
    return <TextInput label={label} hint="用逗号分隔" value={items.join(',')} readOnly={readOnly}
      onChange={e => change(e.target.value.split(/[,，]/).map(entry => entry.trim()))} />
  }
  const input = String(value ?? '')
  if (type === 'date') return <DateInput label={label} value={input} onValueChange={change} readOnly={readOnly} />
  const integer = type === 'integer'
  return <TextInput label={label} type={integer ? 'number' : 'text'} step={integer ? 1 : undefined}
    value={input} readOnly={readOnly}
    placeholder={type === 'timestamp' ? 'YYYY-MM-DDTHH:mm:ss+08:00' : undefined}
    onChange={e => change(integer ? e.target.value === '' ? undefined : Number(e.target.value) : e.target.value)} />
}

type FieldValueLoader = (fieldId: string, signal: AbortSignal) => Promise<unknown[]>
type ConditionContext = {
  fields: Field[]
  bindings: JsonObject[]
  readOnly: boolean
  allowParameter?: boolean
  localParameters?: SceneLocalParameter[]
  loadFieldValues?: FieldValueLoader
}
/**
 * 参数作为条件取值时由调用方提供的能力。参数条件单独保存，与 value 中的条件同时满足（AND）。
 * choices 给出某字段可选的参数；add 把一条条件改为参数取值，rest 是去掉该条后剩余的条件；items 是已有的参数条件。
 */
export type ConditionParameters = {
  choices: (field?: Field) => { value: string; label: string }[]
  add: (condition: JsonObject, parameterId: string, rest: JsonObject | undefined) => void
  items: { key: string; field?: Field; operator: string; parameter?: string; editor: ReactNode; remove: () => void }[]
}
/** 单条条件选用参数的方式。pick 为空表示所在位置不能使用参数（分组内，或条件之间为 OR）。 */
type LeafParameters = { choices: ConditionParameters['choices']; pick?: (parameterId: string) => void }
type ConditionProps = ConditionContext & { parameters?: ConditionParameters; value: unknown; connectorType?: string; change: (value: JsonObject | undefined) => void }
type GroupMode = 'all' | 'any'
const groupConnectors = { all: 'AND', any: 'OR' }
type ValueSource = 'fieldValue' | 'fixedValue'

const groupOperator = (condition: JsonObject): GroupMode | undefined => Array.isArray(condition.all) ? 'all' : Array.isArray(condition.any) ? 'any' : undefined
const newCondition = () => ({ fieldId: '', operator: 'eq' })
const membershipOperator = (operator: string) => operator === 'in' || operator === 'notIn'
const fuzzyOperator = (operator: string) => operator === 'contains' || operator === 'notContains'
const emptyOperator = (operator: string) => operator === 'isNull' || operator === 'isNotNull'
const parameterOperator = (operator: string) => ['eq', 'gt', 'gte', 'lt', 'lte', 'contains'].includes(operator)

function preferredValueSource(field?: Field): ValueSource {
  return field?.type && ['integer', 'decimal', 'date', 'timestamp'].includes(field.type) ? 'fixedValue' : 'fieldValue'
}

const sqlOperators: Record<string, string | undefined> = {
  eq: '=', neq: '<>', gt: '>', gte: '>=', lt: '<', lte: '<=',
  contains: 'LIKE', notContains: 'NOT LIKE',
  isNull: 'IS NULL', isNotNull: 'IS NOT NULL', in: 'IN', notIn: 'NOT IN',
}

function validDate(value: string) {
  if (!/^(?!0000)\d{4}-\d{2}-\d{2}$/.test(value)) return false
  const date = new Date(value + 'T00:00:00Z')
  return Number.isFinite(date.getTime()) && date.toISOString().slice(0, 10) === value
}

function sqlTimestamp(value: string, connectorType?: string): string | undefined {
  const parts = /^(\d{4}-\d{2}-\d{2})T((?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d)(?:[.,](\d+))?(Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.exec(value)
  if (!parts || !validDate(parts[1])) return undefined
  const [, day, clock, fraction = '', offset] = parts
  // Convert the offset without losing fractional seconds to JavaScript's millisecond precision.
  const instant = new Date(`${day}T${clock}${offset}`)
  if (!Number.isFinite(instant.getTime())) return undefined
  const utc = instant.toISOString()
  if (!validDate(utc.slice(0, 10))) return undefined
  const mysqlStyle = connectorType === 'mysql' || connectorType === 'starrocks'
  const digits = fraction.slice(0, mysqlStyle ? 6 : 9).replace(/0+$/, '')
  const dateTime = utc.slice(0, 19).replace('T', ' ') + (digits ? '.' + digits : '')
  switch (connectorType) {
    case 'mysql': return `CAST('${dateTime}' AS DATETIME(6))`
    case 'starrocks': return `CAST('${dateTime}' AS DATETIME)`
    case 'postgresql': return `TIMESTAMPTZ '${dateTime}+00:00'`
    default: return `TIMESTAMP '${dateTime} +00:00'`
  }
}

function sqlLiteral(value: unknown, type?: string, connectorType?: string): string | undefined {
  switch (type) {
    case 'integer':
      return typeof value === 'number' && Number.isSafeInteger(value) ? String(value) : undefined
    case 'decimal':
      return typeof value === 'string' && /^-?[0-9]+(?:\.[0-9]+)?$/.test(value) ? value : undefined
    case 'boolean':
      return typeof value === 'boolean' ? (value ? 'TRUE' : 'FALSE') : undefined
    case 'string':
      return typeof value === 'string' ? "'" + value.replaceAll("'", "''") + "'" : undefined
    case 'date':
      if (typeof value !== 'string' || !validDate(value)) return undefined
      return connectorType === 'mysql' || connectorType === 'starrocks' ? `CAST('${value}' AS DATE)` : `DATE '${value}'`
    case 'timestamp':
      return typeof value === 'string' ? sqlTimestamp(value, connectorType) : undefined
  }
}

function ConditionPreview({ value, fields, bindings, localParameters, connectorType, parameters }: Pick<ConditionProps, 'value' | 'fields' | 'bindings' | 'localParameters' | 'connectorType' | 'parameters'>) {
  const fieldsById = new Map(fields.map(field => [field.fieldId, field]))
  const quote = connectorType === 'mysql' || connectorType === 'starrocks' ? '`' : '"'
  let incomplete = false

  function pending() {
    incomplete = true
    return '?'
  }

  function identifier(field?: Field) {
    return field ? quote + (field.columnName || field.fieldId).replaceAll(quote, quote + quote) + quote : pending()
  }

  function expression(condition: JsonObject, depth: number): string {
    const group = groupOperator(condition)
    if (group) {
      const indent = '  '.repeat(depth)
      const childIndent = indent + '  '
      const connector = groupConnectors[group]
      const parts = arrayValue<unknown>(condition[group]).map(child => expression(objectValue(child), depth + 1))
      return '(\n' + childIndent + (parts.length ? parts.join('\n' + childIndent + connector + ' ') : pending()) + '\n' + indent + ')'
    }

    const field = fieldsById.get(textValue(condition.fieldId))
    const left = identifier(field)
    const operator = textValue(condition.operator)
    if (!Object.hasOwn(sqlOperators, operator)) return left + ' ' + pending()
    const prefix = left + ' ' + sqlOperators[operator]
    if (emptyOperator(operator)) return prefix
    // Render the values from the current draft, including an edit made on another card.
    const local = localParameters?.find(parameter => parameter.localParameterId === condition.localParameterId && parameter.type === field?.type)
    if (membershipOperator(operator)) {
      const values = (local?.values ?? arrayValue<unknown>(condition.value)).map(item => sqlLiteral(item, field?.type, connectorType) ?? pending())
      return prefix + ' (' + (values.length ? values.join(', ') : pending()) + ')'
    }
    if (typeof condition.rightFieldId === 'string') return prefix + ' ' + identifier(fieldsById.get(condition.rightFieldId))
    if (typeof condition.parameter === 'string') {
      const parameter = condition.parameter
      const bound = parameter && bindings.some(binding => binding.name === parameter && binding.fieldId === field?.fieldId)
      return prefix + ' ' + (bound ? ':' + parameter : pending())
    }
    const literal = condition.localParameterId ? local?.values.length === 1 ? local.values[0] : undefined : condition.value
    if (fuzzyOperator(operator) && typeof literal === 'string' && literal !== '') {
      return prefix + " '%" + literal.replaceAll("'", "''") + "%'"
    }
    return prefix + ' ' + (sqlLiteral(literal, field?.type, connectorType) ?? pending())
  }

  // 参数条件与其余条件同时满足，依次接在后面，以「:参数编码」表示调用时传入的取值。
  const statement = 'WHERE ' + [...(value != null ? [expression(objectValue(value), 0)] : []), ...(parameters?.items ?? []).map(item => {
    const name = item.parameter ? ':' + item.parameter : pending()
    return identifier(item.field) + ' ' + item.operator + ' ' + (item.operator.endsWith('IN') ? '(' + name + ')' : name)
  })].join('\n  AND ')
  return <section className="condition-preview">
    <h4>条件语句预览</h4>
    <pre tabIndex={0} aria-label="SQL 风格条件语句"><code>{statement}</code></pre>
    {incomplete && <small>? 表示尚未填写或不可用的项。</small>}
  </section>
}

/** 在筛选条件末尾追加一条，且与原有条件同时满足；原条件之间为 OR 时先归为一组。 */
export function appendCondition(value: unknown, condition: JsonObject): JsonObject {
  if (value == null) return condition
  const config = objectValue(value)
  const group = groupOperator(config)
  return { all: [...(group === 'all' ? arrayValue<JsonObject>(config.all) : [config]), condition] }
}

/** 筛选条件编辑器：上方是固定值、字段等条件，随后是取值来自参数的条件（调用方提供 parameters 时）。 */
export function ConditionEditor({ value, change, connectorType, parameters, ...context }: ConditionProps) {
  const config = objectValue(value)
  const group = groupOperator(config)
  const mode = group ?? 'all'
  const rows = group ? arrayValue<JsonObject>(config[group]) : value ? [config] : []

  /** 由条件列表还原保存的结构：空列表为不筛选，单条直接保存，多条按当前关系成组。 */
  function compose(next: JsonObject[]): JsonObject | undefined {
    if (!next.length) return undefined
    return group || next.length > 1 || groupOperator(next[0]) ? { [mode]: next } : next[0]
  }
  const update = (next: JsonObject[]) => change(compose(next))
  const items = parameters?.items ?? []

  return <section className="condition-builder" aria-label="筛选条件">
    <div className="condition-builder-header">
      <h4>筛选条件<HelpTip label="筛选条件说明" text={'分组相当于括号。同一层的条件共用一个连接词。' + (parameters ? '\n值来源可选「参数」，调用时传入取值；参数条件与其他条件须同时满足。' : '')} /></h4>
    </div>
    <ConditionRows {...context} rows={rows} mode={mode} change={update}
      changeMode={next => change({ [next]: rows })}
      parameters={parameters && { choices: parameters.choices,
        pick: mode === 'all' || rows.length < 2
          ? (index, parameterId) => parameters.add(rows[index], parameterId, compose(rows.filter((_, position) => position !== index))) : undefined }}
      extra={items.map((item, index) => {
        const label = '条件 ' + (rows.length + index + 1)
        return <Fragment key={item.key}>
          {rows.length + index > 0 && <div className="condition-connector"><span className="condition-connector-label">AND</span></div>}
          <div className="condition-row" role="group" aria-label={label}>
            <div className="condition-row-header"><h4>{label}</h4>
              {!context.readOnly && <div className="condition-row-actions">
                <Button className="icon-button" aria-label={'移除' + label} title={'移除' + label} onClick={item.remove}><Trash2 size={15} aria-hidden="true" /></Button>
              </div>}
            </div>
            {item.editor}
          </div>
        </Fragment>
      })} />
    {!rows.length && !items.length && (context.readOnly || !context.fields.length) && <p className="condition-empty muted">{context.readOnly
      ? '没有已配置的筛选条件。' : '选择包含字段的结果表后可添加筛选条件。'}</p>}
    {(value != null || items.length > 0) && <ConditionPreview value={value} parameters={parameters} fields={context.fields} bindings={context.bindings} localParameters={context.localParameters} connectorType={connectorType} />}
  </section>
}

function ConditionJoin({ label, value, disabled, onChange }: {
  label: string; value: GroupMode; disabled: boolean; onChange: (value: GroupMode) => void
}) {
  return <div className="condition-join">
    <Select label={label} aria-label={label} value={value} disabled={disabled}
      onChange={event => onChange(event.target.value === 'any' ? 'any' : 'all')}>
      <option value="all">AND</option><option value="any">OR</option>
    </Select>
  </div>
}

function ConditionRows({ rows, mode, change, changeMode, nested = false, parameters, extra, ...context }: ConditionContext & {
  rows: JsonObject[]
  mode: GroupMode
  change: (rows: JsonObject[]) => void
  changeMode: (mode: GroupMode) => void
  nested?: boolean
  parameters?: { choices: ConditionParameters['choices']; pick?: (index: number, parameterId: string) => void }
  /** 接在本层条件之后、添加按钮之前的内容。 */
  extra?: ReactNode
}) {
  function replace(index: number, row: JsonObject) {
    change(rows.map((current, position) => position === index ? row : current))
  }

  function move(from: number, to: number) {
    const next = rows.slice()
    const [row] = next.splice(from, 1)
    next.splice(to, 0, row)
    change(next)
  }

  return <div className="condition-rows">
    {rows.map((row, index) => {
      const group = groupOperator(row)
      const label = (group ? '分组 ' : '条件 ') + (index + 1)
      const children = group ? arrayValue<JsonObject>(row[group]) : []
      return <Fragment key={index}>
        {index > 0 && <div className="condition-connector">
          {index === 1
            ? <ConditionJoin label={nested ? '组内关系' : '顶层条件关系'} value={mode}
              disabled={context.readOnly} onChange={changeMode} />
            : <span className="condition-connector-label">{groupConnectors[mode]}</span>}
        </div>}
        <div className="condition-row" role="group" aria-label={label}>
          <div className="condition-row-header">
            <h4>{label}</h4>
            {!context.readOnly && <div className="condition-row-actions">
              <OrderButtons name={label} index={index} length={rows.length} move={move} />
              <Button className="icon-button" aria-label={'移除' + label} title={'移除' + label}
                onClick={() => change(rows.filter((_, position) => position !== index))}><Trash2 size={15} aria-hidden="true" /></Button>
            </div>}
          </div>
          {group ? <div className="condition-children">
            <ConditionRows {...context} rows={children} mode={group} nested parameters={parameters && { choices: parameters.choices }}
              change={next => replace(index, { [group]: next })}
              changeMode={next => replace(index, { [next]: children })} />
          </div> : <ConditionLeaf {...context} config={row} change={next => replace(index, next)}
            parameters={parameters && { choices: parameters.choices, pick: parameters.pick && (id => parameters.pick?.(index, id)) }} />}
        </div>
      </Fragment>
    })}
    {extra}
    {!context.readOnly && context.fields.length > 0 && <div className="control-row condition-actions">
      <AddButton onClick={() => change([...rows, newCondition()])}>{nested ? '添加组内条件' : '添加条件'}</AddButton>
      <AddButton onClick={() => change([...rows, { all: [newCondition()] }])}>{nested ? '添加子分组' : '添加分组'}</AddButton>
    </div>}
  </div>
}

function useFieldValues(field: Field | undefined, selected: boolean, loadFieldValues?: FieldValueLoader) {
  const [request, setRequest] = useState<{ id: string; load: FieldValueLoader; values?: unknown[]; error?: unknown }>()
  const [revision, setRevision] = useState(0)
  const fieldId = field?.fieldId
  const local = field?.enum?.length ? field.enum : field?.type === 'boolean' ? [true, false] : undefined
  const shouldLoad = selected && !local && !!fieldId && !!loadFieldValues
  const active = shouldLoad && request?.id === fieldId && request?.load === loadFieldValues ? request : undefined

  useEffect(() => {
    if (!shouldLoad || !fieldId || !loadFieldValues) return
    const controller = new AbortController()
    setRequest({ id: fieldId, load: loadFieldValues })
    loadFieldValues(fieldId, controller.signal).then(values => {
      if (!controller.signal.aborted) setRequest({ id: fieldId, load: loadFieldValues, values })
    }).catch(error => {
      if (!controller.signal.aborted) setRequest({ id: fieldId, load: loadFieldValues, error })
    })
    return () => controller.abort()
  }, [shouldLoad, fieldId, loadFieldValues, revision])

  const values = local ?? active?.values ?? []
  const choices = [...new Map(values.filter(value => ['string', 'number', 'boolean'].includes(typeof value))
    .map(value => [JSON.stringify(value), value])).values()]
  return { choices, loading: shouldLoad && !active?.values && !active?.error, error: active?.error, retry: () => setRevision(value => value + 1) }
}

function CandidateValue({ label, value, options, readOnly, change }: {
  label: string; value: unknown; options: unknown[]; readOnly: boolean; change: (value: unknown) => void
}) {
  const selected = value === undefined || value === null ? '' : JSON.stringify(value)
  return <Select label={label} value={selected} disabled={readOnly || !options.length}
    onChange={event => change(options.find(item => JSON.stringify(item) === event.target.value))}>
    <option value="">请选择</option>
    {selected && !options.some(item => JSON.stringify(item) === selected) && <option value={selected}>{candidateLabel(value)}（当前值）</option>}
    {options.map(item => <option key={JSON.stringify(item)} value={JSON.stringify(item)}>{candidateLabel(item)}</option>)}
  </Select>
}

function candidateLabel(value: unknown) {
  if (typeof value === 'boolean') return value ? '是' : '否'
  return value === '' ? '空字符串' : String(value)
}

function ConditionLeaf({ config, fields, bindings, change, readOnly, allowParameter = false, localParameters, loadFieldValues, parameters }: ConditionContext & {
  config: JsonObject; change: (value: JsonObject) => void; parameters?: LeafParameters
}) {
  // 选了「参数」但还没选定是哪一个：只记在页面上，原条件保持不变，选定后才改写配置。
  const [choosing, setChoosing] = useState(false)
  const field = fields.find(candidate => candidate.fieldId === config.fieldId)
  const operator = textValue(config.operator)
  const membership = membershipOperator(operator)
  const takesValue = !!operator && !emptyOperator(operator)
  const comparisonFields = field ? fields.filter(candidate => candidate.type === field.type && candidate.fieldId !== field.fieldId) : []
  const bindingChoices = allowParameter && !membership ? bindings.filter(binding => binding.fieldId === config.fieldId) : []
  const rightField = typeof config.rightFieldId === 'string'
  const hasParameter = typeof config.parameter === 'string'
  const hasLocal = typeof config.localParameterId === 'string'
  const localChoices = localParameters?.filter(parameter => parameter.type === field?.type && (membership || parameter.values.length === 1)) ?? []
  const defaultSource = fuzzyOperator(operator) ? 'fixedValue' : preferredValueSource(field)
  const valueSource: ValueSource = fuzzyOperator(operator)
    ? 'fixedValue'
    : config.valueSource === 'fieldValue' || config.valueSource === 'fixedValue'
      ? config.valueSource
      : config.value !== undefined
        ? 'fixedValue'
        : defaultSource
  const sharedChoices = parameters?.pick && !fuzzyOperator(operator) ? parameters.choices(field) : []
  const pickingShared = choosing && sharedChoices.length > 0
  const valueMode = pickingShared ? 'shared' : hasLocal ? 'local' : rightField ? 'field' : hasParameter ? 'parameter' : valueSource
  const candidate = valueMode === 'fieldValue'
  const fieldValues = useFieldValues(field, takesValue && candidate && !readOnly, loadFieldValues)
  const list = arrayValue<unknown>(config.value)
  const nextCandidate = fieldValues.choices.find(item => !list.some(value => JSON.stringify(value) === JSON.stringify(item)))
  const base = { fieldId: config.fieldId, operator }

  function changeOperator(next: string) {
    const condition = { ...base, operator: next }
    if (!next || emptyOperator(next)) return change(condition)
    if (hasLocal) return change({ ...condition, localParameterId: config.localParameterId })
    if (!membershipOperator(next) && rightField) return change({ ...condition, rightFieldId: config.rightFieldId })
    if (!membershipOperator(next) && hasParameter) return change({ ...condition, parameter: config.parameter })
    const previous = config.value
    const value = membershipOperator(next) === membership ? previous
      : membershipOperator(next) ? previous === undefined ? [] : [previous]
      : list.length === 1 ? list[0] : undefined
    const nextSource: ValueSource = fuzzyOperator(next) ? 'fixedValue' : valueSource
    change({ ...condition, value, valueSource: nextSource })
  }

  function changeMode(next: string) {
    setChoosing(next === 'shared')
    if (next === 'shared') return
    if (next === 'field') return change({ ...base, rightFieldId: '' })
    if (next === 'parameter') return change({ ...base, parameter: textValue(bindingChoices[0]?.name) })
    if (next === 'local') return change({ ...base, localParameterId: localChoices[0]?.localParameterId ?? '' })
    change({ ...base, value: config.value, valueSource: next })
  }

  function setValue(value: unknown) {
    change({ ...base, value, valueSource })
  }

  function operand(label: string, value: unknown, update: (value: unknown) => void) {
    if (!field) return null
    return candidate ? <CandidateValue label={label} value={value} options={fieldValues.choices} readOnly={readOnly} change={update} />
      : <TypedValue label={label} type={field.type} value={value} readOnly={readOnly} change={update} />
  }

  let comparison: ReactNode
  if (takesValue && !field) {
    comparison = <Select label="比较值" disabled><option>请先选择筛选字段</option></Select>
  } else if (takesValue && pickingShared) {
    comparison = <Select label="参数" value="" disabled={readOnly} onChange={event => {
      if (!event.target.value) return
      setChoosing(false)
      parameters?.pick?.(event.target.value)
    }}>
      <option value="">请选择参数</option>
      {sharedChoices.map(item => <option key={item.value} value={item.value}>{item.label}</option>)}
    </Select>
  } else if (takesValue && hasLocal) {
    comparison = <Select label="比较用的局部参数" value={textValue(config.localParameterId)} disabled={readOnly}
      onChange={event => change({ ...base, localParameterId: event.target.value })}>
      <option value="">请选择</option>
      {!!config.localParameterId && !localChoices.some(parameter => parameter.localParameterId === config.localParameterId) &&
        <option value={textValue(config.localParameterId)}>当前参数不适用于此比较</option>}
      {localChoices.map(parameter => <option key={parameter.localParameterId} value={parameter.localParameterId}>{localParameterLabel(parameter)}</option>)}
    </Select>
  } else if (takesValue && rightField) {
    comparison = <FieldSelect label="比较字段" value={textValue(config.rightFieldId)} fields={comparisonFields} readOnly={readOnly}
      change={rightFieldId => change({ ...base, rightFieldId })} />
  } else if (takesValue && hasParameter) {
    comparison = <Select label="比较参数" value={textValue(config.parameter)} disabled={readOnly}
      onChange={event => change({ ...base, parameter: event.target.value })}>
      <option value="">请选择</option>
      {!!config.parameter && !bindingChoices.some(binding => binding.name === config.parameter) && <option value={textValue(config.parameter)}>当前参数不可用</option>}
      {bindingChoices.map(binding => <option key={textValue(binding.name)} value={textValue(binding.name)}>{textValue(binding.name)}</option>)}
    </Select>
  } else if (takesValue && !membership) {
    comparison = operand('比较值', config.value, setValue)
  }

  return <div className="fields condition-leaf">
    <div className="field-grid condition-controls">
      <FieldSelect label="筛选字段" placeholder="选择字段" value={textValue(config.fieldId)} fields={fields} readOnly={readOnly} change={fieldId => {
        const nextField = fields.find(item => item.fieldId === fieldId)
        const nextOperator = operators(nextField).includes(operator) ? operator : nextField?.type === 'stringList' ? 'isNull' : 'eq'
        const nextSource = fuzzyOperator(nextOperator) ? 'fixedValue'
          : (config.value === undefined && !config.fieldId) ? preferredValueSource(nextField)
          : preferredValueSource(nextField)
        change(emptyOperator(nextOperator) ? { fieldId, operator: nextOperator } : { fieldId, operator: nextOperator, valueSource: nextSource })
      }} />
      <Select label="运算符" value={operator} disabled={readOnly || !field} onChange={event => changeOperator(event.target.value)}>
        <option value="">请选择</option>{operators(field).map(op => <option value={op} key={op}>{operationNames[op]}</option>)}
      </Select>
      {takesValue && <Select label="值来源" value={valueMode} disabled={readOnly || !field}
        onChange={event => changeMode(event.target.value)}>
        <option value="fieldValue" disabled={fuzzyOperator(operator)}>字段值</option>
        <option value="fixedValue">固定值</option>
        <option value="field" disabled={membership || fuzzyOperator(operator) || (!comparisonFields.length && !rightField)}>字段</option>
        {parameters && <option value="shared" disabled={!sharedChoices.length}>{sharedChoices.length ? '参数'
          : !parameters.pick ? '参数（仅用于分组外、以 AND 连接的条件）' : fuzzyOperator(operator) ? '参数（不支持模糊匹配）' : '参数（暂无适用的参数）'}</option>}
        {(bindingChoices.length > 0 || hasParameter) && <option value="parameter">已绑定参数</option>}
        {(localChoices.length > 0 || hasLocal) && <option value="local" disabled={fuzzyOperator(operator)}>局部参数</option>}
      </Select>}
      {comparison}
    </div>
    {takesValue && field && !pickingShared && !rightField && !hasParameter && !hasLocal && <>
      {candidate && !readOnly && <>
        {fieldValues.loading && <Loading label="正在读取字段值" />}
        <ErrorNotice error={fieldValues.error} retry={fieldValues.retry} />
        {!fieldValues.loading && !fieldValues.error && !fieldValues.choices.length && <Guidance>当前没有可选字段值。可切换到固定值。</Guidance>}
      </>}
      {membership && <div className="fields">
        {list.map((entry, index) => <div className="inline-field-actions" key={index}>
          {operand((candidate ? '字段值 ' : '固定值 ') + (index + 1), entry, value => setValue(list.map((item, position) => position === index ? value : item)))}
          {!readOnly && <RemoveButton name={'移除值 ' + (index + 1)} onClick={() => setValue(list.filter((_, position) => position !== index))} />}
        </div>)}
        {!readOnly && (!candidate || nextCandidate !== undefined) && <div className="control-row"><AddButton onClick={() => {
          const initial = candidate ? nextCandidate : field.type === 'boolean' ? true : field.type === 'integer' ? 0 : ''
          setValue([...list, initial])
        }}>添加比较值</AddButton></div>}
      </div>}
    </>}
  </div>
}

export function FieldSelect({ label, placeholder = '请选择', value, fields, readOnly, change }: {
  label: string; placeholder?: string; value: string; fields: Field[]; readOnly: boolean; change: (id: string) => void
}) {
  return <Select label={label} value={value} disabled={readOnly} onChange={e => change(e.target.value)}>
    <option value="">{placeholder}</option>
    {value && !fields.some(field => field.fieldId === value) && <option value={value}>{value}（当前不可用）</option>}
    {fields.map(field => <option value={field.fieldId} key={field.fieldId}>{fieldName(field)}</option>)}
  </Select>
}

export function ActionEditor({ value, fields, derived, style, change, readOnly }: {
  value: unknown; fields: Field[]; derived: (Field & { allowedValues?: unknown[] })[]; style: boolean
  change: (value: JsonObject) => void; readOnly: boolean
}) {
  const action = objectValue(value)
  const type = textValue(action.type)
  const actions = style ? [['setRowStyle', '高亮整行'], ['setCellStyle', '高亮单元格']]
    : [['dropRow', '移除该行'], ['setField', '设置派生字段'], ['classify', '分类'], ['appendTag', '追加标签']]
  const targets = style ? fields : derived.filter(field => type === 'classify' ? !!field.allowedValues?.length : type === 'appendTag' ? field.type === 'stringList' : true)
  const target = derived.find(field => field.fieldId === action.fieldId)
  return <div className="field-grid">
    <Select label="动作类型" value={type} disabled={readOnly} onChange={e => {
      change(style ? { type: e.target.value, style: { highlight: 'warning' } } : { type: e.target.value })
    }}><option value="">请选择</option>{actions.map(([id, label]) => <option key={id} value={id}>{label}</option>)}</Select>
    {type && !['dropRow', 'setRowStyle'].includes(type) && <FieldSelect label="目标字段" value={textValue(action.fieldId)}
      fields={targets} readOnly={readOnly} change={fieldId => change({ ...action, fieldId, value: undefined })} />}
    {style && type && <Select label="高亮级别" value={textValue(objectValue(action.style).highlight)} disabled={readOnly}
      onChange={e => change({ ...action, style: { highlight: e.target.value } })}>
      <option value="info">提示</option><option value="warning">警示</option><option value="critical">严重</option>
    </Select>}
    {!style && type && target && <TypedValue label={type === 'appendTag' ? '标签' : '设为'} type={type === 'appendTag' ? 'string' : target.type}
      value={action.value} readOnly={readOnly} choices={target.allowedValues}
      change={value => change({ ...action, value })} />}
  </div>
}

export function ColumnEditor({ value, fields, change, readOnly }: {
  value: unknown; fields: Field[]; change: (next: JsonObject[]) => void; readOnly: boolean
}) {
  const columns = arrayValue<JsonObject>(value)
  function edit(index: number, column: JsonObject) { change(columns.map((current, i) => i === index ? column : current)) }
  const missingFields = fields.filter(option => !columns.some(column => column.fieldId === option.fieldId))

  return <div className="fields">
    <div className="inline-heading">
      <h3>展示列配置</h3>
      {!readOnly && <div className="actions">
        {columns.length > 0 && <>
          <Button className="compact-button" disabled={columns.every(col => col.visible === true)}
            onClick={() => change(columns.map(col => ({ ...col, visible: true })))}>全部显示</Button>
          <Button className="compact-button" disabled={columns.every(col => col.visible !== true)}
            onClick={() => change(columns.map(col => ({ ...col, visible: false })))}>全部隐藏</Button>
        </>}
        {missingFields.length > 0 && <Button className="compact-button" onClick={() => change([
          ...columns,
          ...missingFields.map(field => ({ fieldId: field.fieldId, label: fieldName(field), visible: true })),
        ])}>补齐剩余字段（{missingFields.length}）</Button>}
        <AddButton onClick={() => {
          const field = missingFields[0] ?? fields[0]
          if (field) change([...columns, { fieldId: field.fieldId, label: fieldName(field), visible: true }])
        }}>添加展示列</AddButton>
      </div>}
    </div>
    {!columns.length ? <Empty>还没有配置展示列。</Empty> : <TableScroll label="展示列配置">
      <table>
        <thead>
          <tr>
            <th scope="col" style={{ width: '4.5rem' }}>显示</th>
            <th scope="col">来源字段</th>
            <th scope="col">展示列标题</th>
            {!readOnly && <th scope="col" style={{ width: '9rem' }}>顺序与操作</th>}
          </tr>
        </thead>
        <tbody>
          {columns.map((column, index) => {
            const labelText = textValue(column.label) || '列 ' + (index + 1)
            return <tr key={index}>
              <td>
                <label className="check" aria-label={`显示 ${labelText}`}>
                  <input type="checkbox" checked={column.visible === true} disabled={readOnly}
                    onChange={e => edit(index, { ...column, visible: e.target.checked })} />
                </label>
              </td>
              <td>
                <FieldSelect label={`第 ${index + 1} 列来源字段`} value={textValue(column.fieldId)} fields={fields} readOnly={readOnly}
                  change={fieldId => {
                    const matched = fields.find(f => f.fieldId === fieldId)
                    edit(index, { ...column, fieldId, ...(matched && !textValue(column.label) ? { label: fieldName(matched) } : {}) })
                  }} />
              </td>
              <td>
                <TextInput label={`第 ${index + 1} 列标题`} value={textValue(column.label)} readOnly={readOnly}
                  onChange={e => edit(index, { ...column, label: e.target.value })} />
              </td>
              {!readOnly && <td>
                <div className="actions">
                  <OrderButtons name={labelText} index={index} length={columns.length} move={(from, to) => {
                    const next = [...columns]; const [item] = next.splice(from, 1); next.splice(to, 0, item); change(next)
                  }} />
                  <RemoveButton name={`移除展示列 ${labelText}`} onClick={() => change(columns.filter((_, i) => i !== index))} />
                </div>
              </td>}
            </tr>
          })}
        </tbody>
      </table>
    </TableScroll>}
  </div>
}

export const dataTypes = [['string','文本'],['integer','整数'],['decimal','小数'],['boolean','布尔值'],['date','日期'],['timestamp','时间戳'],['stringList','标签列表']]
export function ParameterEditor({ value, fields, scopeKey, change, readOnly }: {
  value: unknown; fields?: Field[]; scopeKey?: 'sceneCodes' | 'sectionCodes'; change: (value: JsonObject[]) => void; readOnly: boolean
}) {
  const entries = arrayValue<JsonObject>(value)
  return <div className="fields">
    <div className="inline-heading"><h3>{fields ? '业务参数绑定' : '对外参数声明'}</h3>
      {!readOnly && <AddButton onClick={() => change([...entries, { name: '', type: 'string', required: false, ...(fields ? { fieldId: '', operator: 'eq' } : {}) }])}>添加参数</AddButton>}</div>
    {entries.length > 0 && <div className="adaptive-grid service-parameter-grid">{entries.map((entry, index) => {
      const update = (next: JsonObject) => change(entries.map((item, i) => index === i ? next : item))
      const field = fields?.find(field => field.fieldId === entry.fieldId)
      const type = textValue(entry.type) || 'string'
      const ordered = ['date','timestamp','integer','decimal'].includes(type)
      const enumeration = arrayValue<unknown>(entry.enum)
      return <div key={index} className="editor-item">
        <div className="inline-heading"><h4>{textValue(entry.name) || '参数 ' + (index + 1)}</h4>
          {!readOnly && <RemoveButton name="删除参数" onClick={() => change(entries.filter((_, i) => i !== index))} />}</div>
        <div className="field-grid service-parameter-fields">
          <TextInput label="参数名称" value={textValue(entry.name)} readOnly={readOnly} onChange={e => update({ ...entry, name: e.target.value })} />
          <Select label="参数类型" value={type} disabled={readOnly} onChange={e => update({ ...entry, type: e.target.value, default: undefined, min: undefined, max: undefined, enum: undefined })}>
            {dataTypes.filter(([id]) => id !== 'stringList').map(([id, label]) => <option key={id} value={id}>{label}</option>)}
          </Select>
          {fields && <>
            <FieldSelect label="绑定字段" value={textValue(entry.fieldId)} fields={fields} readOnly={readOnly}
              change={fieldId => update({ ...entry, fieldId, operator: 'eq' })} />
            <Select label="绑定运算" value={textValue(entry.operator)} disabled={readOnly}
              onChange={e => update({ ...entry, operator: e.target.value })}>
              {operators(field).filter(parameterOperator).map(value => <option key={value} value={value}>{operationNames[value]}</option>)}
            </Select>
            {(field?.type === 'timestamp' && type === 'date' || !!entry.transform) && <Select label="转换方式" value={textValue(entry.transform)} disabled={readOnly}
              onChange={e => update({ ...entry, transform: e.target.value || undefined })}>
              <option value="">原值</option><option value="dateStartOfDay">业务日零点</option>
            </Select>}
          </>}
          <TypedValue label="默认值" type={type} value={entry.default} readOnly={readOnly} change={value => update({ ...entry, default: value === '' ? undefined : value })} />
          {ordered && <>
            <TypedValue label="下限" type={type} value={entry.min} readOnly={readOnly} change={value => update({ ...entry, min: value === '' ? undefined : value })} />
            <TypedValue label="上限" type={type} value={entry.max} readOnly={readOnly} change={value => update({ ...entry, max: value === '' ? undefined : value })} />
          </>}
          {scopeKey && <TextInput label={scopeKey === 'sceneCodes' ? '适用分析单元编码' : '适用主题内单元编码'} hint="多个编码用逗号分隔，留空适用全部"
            value={arrayValue<string>(entry[scopeKey]).join(',')} readOnly={readOnly}
            onChange={e => update({ ...entry, [scopeKey]: e.target.value.split(',') })}
            onBlur={e => update({ ...entry, [scopeKey]: e.target.value.split(',').map(item => item.trim()).filter(Boolean) })} />}
        </div>
        <div className="control-row service-parameter-actions">
          <label className="check"><input type="checkbox" checked={entry.required === true} disabled={readOnly}
            onChange={e => update({ ...entry, required: e.target.checked })} />必填参数</label>
          {!readOnly && <AddButton onClick={() => update({ ...entry, enum: [...enumeration, type === 'integer' ? 0 : type === 'boolean' ? true : ''] })}>添加枚举值</AddButton>}
        </div>
        {enumeration.map((value, i) => <div className="inline-field-actions" key={i}>
          <TypedValue label={'枚举值 ' + (i + 1)} type={type} value={value} readOnly={readOnly}
            change={value => update({ ...entry, enum: enumeration.map((old, k) => k === i ? value : old) })} />
          {!readOnly && <RemoveButton name="移除枚举值" onClick={() => update({ ...entry, enum: enumeration.filter((_, k) => k !== i) })} />}
        </div>)}
      </div>
    })}</div>}
  </div>
}

export function DerivedFieldEditor({ value, change, readOnly }: {
  value: unknown; change: (value: JsonObject[]) => void; readOnly: boolean
}) {
  const fields = arrayValue<JsonObject>(value)
  return <div className="fields">
    <div className="inline-heading"><h3>派生字段</h3>{!readOnly && <AddButton onClick={() => change([...fields, {
      fieldId: 'derived_' + crypto.randomUUID().slice(0, 8), alias: '', type: 'string', default: '',
    }])}>添加派生字段</AddButton>}</div>
    {fields.map((field, index) => {
      const update = (next: JsonObject) => change(fields.map((item, i) => i === index ? next : item))
      const type = textValue(field.type)
      return <div key={textValue(field.fieldId) || index} className="editor-item">
        <div className="inline-heading"><code>{textValue(field.fieldId)}</code>{!readOnly && <RemoveButton name="移除派生字段" onClick={() => change(fields.filter((_, i) => i !== index))} />}</div>
        <div className="field-grid">
          <TextInput label="字段别名" value={textValue(field.alias)} readOnly={readOnly} onChange={e => update({ ...field, alias: e.target.value })} />
          <Select label="字段类型" value={type} disabled={readOnly} onChange={e => {
            const next = e.target.value
            update({ ...field, type: next, default: next === 'stringList' ? [] : next === 'integer' ? 0 : next === 'boolean' ? false : '', allowedValues: undefined })
          }}>{dataTypes.map(([id, label]) => <option key={id} value={id}>{label}</option>)}</Select>
        </div>
        <TypedValue label="默认值" type={type} value={field.default} readOnly={readOnly} change={value => update({ ...field, default: value })} />
        {type === 'string' && <TextInput label="可选分类值" hint="多个值用逗号分隔"
          value={arrayValue<string>(field.allowedValues).join(',')} readOnly={readOnly}
          onChange={e => update({ ...field, allowedValues: e.target.value.split(',') })}
          onBlur={e => update({ ...field, allowedValues: e.target.value.split(',').map(item => item.trim()).filter(Boolean) })} />}
      </div>
    })}
  </div>
}

export function ConstraintEditor({ value, parameters, change, readOnly }: {
  value: unknown; parameters: JsonObject[]; change: (constraints: JsonObject[]) => void; readOnly: boolean
}) {
  const rules = arrayValue<JsonObject>(value)
  const names = parameters.map(parameter => textValue(parameter.name)).filter(Boolean)
  return <div className="fields">
    <div className="inline-heading"><h3>参数间约束</h3>{!readOnly && names.length > 1 &&
      <AddButton onClick={() => change([...rules, { left: names[0], operator: 'lt', right: names[1] }])}>添加约束</AddButton>}</div>
    {rules.map((constraint, index) => <div key={index} className="editor-item constraint-row">
      {(['left', 'right'] as const).map((side, i) => {
        const current = textValue(constraint[side])
        return <Select key={side} label={i === 0 ? '较小的参数' : '较大的参数'} value={current} disabled={readOnly}
          onChange={e => change(rules.map((rule,k) => index === k ? { ...rule, [side]: e.target.value } : rule))}>
          <option value="">请选择</option>{current && !names.includes(current) && <option value={current}>{current}（当前不可用）</option>}
          {names.map((name, i) => <option key={i} value={name}>{name}</option>)}
        </Select>
      })}
      {!readOnly && <RemoveButton name="删除参数约束" onClick={() => change(rules.filter((_, i) => i !== index))} />}
    </div>)}
  </div>
}
