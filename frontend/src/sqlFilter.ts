/**
 * 按输出字段添加的参数条件。原语句整体放进子查询，在外层追加 WHERE，因此不必改写 GROUP BY、UNION 或 WITH。
 * 生成的写法固定，页面可以据此识别并移除自己加入的条件；用户改动过的写法不再识别，按普通语句处理。
 */
const open = 'SELECT * FROM (\n'
const close = '\n) rulehub_filter\nWHERE '

export type SQLOperator = 'eq'|'ne'|'in'|'any'|'contains'|'ge'|'le'|'between'
export const sqlOperators: Record<SQLOperator,string> = {
  eq:'等于', ne:'不等于', in:'属于任一', any:'多值字段命中任一', contains:'包含文字', ge:'大于等于', le:'小于等于', between:'介于',
}

/** 各类型字段可用的条件。布尔值只有等于，文本不比较大小。 */
export function operatorsFor(type: string): SQLOperator[] {
  if (type==='boolean') return ['eq']
  return ['integer','decimal','date','timestamp'].includes(type) ? ['eq','ne','in','ge','le','between'] : ['eq','ne','in','any','contains']
}

/** 按数据库的写法引用列名，列名中的引号加倍。 */
function quoteColumn(connector: string, column: string) {
  const mark = connector==='oracle' ? '"' : '`'
  return 'rulehub_filter.'+mark+column.replaceAll(mark,mark+mark)+mark
}

/** 介于拆成上下界两个参数，其余条件只用一个。 */
export function parameterNames(operator: SQLOperator, name: string) {
  return operator==='between' ? [name+'_start',name+'_end'] : [name]
}

/**
 * 生成条件，每个条件只含一个参数，可以逐个移除。文字包含可同时匹配多个字段，任一字段命中即可。
 * HAS_ANY 是平台写法，执行时按完整值比对字段中以逗号、顿号等分隔的各个值。
 */
export function buildConditions(connector: string, columns: string[], operator: SQLOperator, name: string) {
  const target = quoteColumn(connector,columns[0])
  const [first,second] = parameterNames(operator,name)
  switch (operator) {
    case 'in': return [target+' IN (:'+first+')']
    case 'any': return ['HAS_ANY('+target+', :'+first+')']
    case 'contains': {
      const parts = columns.map(c=>'INSTR('+quoteColumn(connector,c)+', :'+first+') > 0')
      return [parts.length>1 ? '('+parts.join(' OR ')+')' : parts[0]]
    }
    case 'between': return [target+' >= :'+first, target+' <= :'+second]
    default: return [target+' '+{eq:'=',ne:'<>',ge:'>=',le:'<='}[operator]+' :'+first]
  }
}

const quoted = String.raw`rulehub_filter\.(?:\x60(?:[^\x60\n]|\x60\x60)+\x60|"(?:[^"\n]|"")+")`
const single = new RegExp(String.raw`^(?:${quoted} (?:=|<>|>=|<=) :(\w+)|${quoted} IN \(:(\w+)\)|HAS_ANY\(${quoted}, :(\w+)\)|INSTR\(${quoted}, :(\w+)\) > 0)$`)
const several = new RegExp(String.raw`^\(INSTR\(${quoted}, :(\w+)\) > 0(?: OR INSTR\(${quoted}, :\1\) > 0)+\)$`)
/** 取出条件使用的参数名，不是页面生成的写法时返回空值。 */
function conditionParameter(condition: string) {
  const match = single.exec(condition) || several.exec(condition)
  return match?.slice(1).find(Boolean)
}

/** 一个生成的条件。optional 表示写成 [[AND …]]，不传参数时整段去掉。 */
export type SQLCondition = {text: string; optional: boolean}

/** 分开原语句与页面生成的条件。任一条件不是生成的写法时，整句视为原语句。 */
export function splitFilter(text: string): {inner: string; conditions: SQLCondition[]} {
  const at = text.lastIndexOf(close)
  if (text.startsWith(open) && at>=open.length) {
    const [first,...rest] = text.slice(at+close.length).trimEnd().split('\n')
    // 含可选条件时以 1 = 1 开头，保证全部去掉后语句仍然完整。
    const conditions: (SQLCondition|undefined)[] = first==='1 = 1' ? [] : [{text:first,optional:false}]
    for (const line of rest) {
      conditions.push(line.startsWith('  [[AND ') && line.endsWith(']]') ? {text:line.slice(8,-2),optional:true}
        : line.startsWith('  AND ') ? {text:line.slice(6),optional:false} : undefined)
    }
    if (conditions.length && conditions.every(c=>c && conditionParameter(c.text))) return {inner:text.slice(open.length,at),conditions:conditions as SQLCondition[]}
  }
  return {inner:text,conditions:[]}
}

/** 由原语句与条件重新组成语句，没有条件时还原原语句。 */
function joinFilter(inner: string, conditions: SQLCondition[]) {
  if (!conditions.length) return inner
  const lines = conditions.map(c=>c.optional ? '  [[AND '+c.text+']]' : '  AND '+c.text)
  return open+inner+close+(conditions.some(c=>c.optional) ? ['1 = 1',...lines] : [conditions[0].text,...lines.slice(1)]).join('\n')
}

/** 追加条件。已有生成的条件时继续追加，不重复嵌套。 */
export function addConditions(text: string, added: string[], optional = false) {
  const {inner,conditions} = splitFilter(text)
  return joinFilter(conditions.length ? inner : inner.trim().replace(/[;\s]+$/,''),[...conditions,...added.map(v=>({text:v,optional}))])
}

/** 可以移除的参数：只在一个生成的条件中使用，原语句没有引用。 */
export function removableParameters(text: string) {
  const {inner,conditions} = splitFilter(text)
  const names = conditions.map(c=>conditionParameter(c.text)!)
  return new Set(names.filter((name,i)=>names.indexOf(name)===i && names.lastIndexOf(name)===i && !new RegExp(':'+name+'\\b').test(inner)))
}

/** 移除一个参数对应的条件。 */
export function removeCondition(text: string, name: string) {
  const {inner,conditions} = splitFilter(text)
  return joinFilter(inner,conditions.filter(c=>conditionParameter(c.text)!==name))
}

/** 由列名给出不重复的参数名。列名不能直接作参数名时用 param1 等代替，全大写的列名改为小写。 */
export function suggestName(column: string, used: string[]) {
  const taken = new Set(used.map(v=>v.toLowerCase()))
  const valid = validName(column)
  const stem = valid ? (column===column.toUpperCase() ? column.toLowerCase() : column) : 'param'
  for (let i = 1; ; i++) {
    const name = valid && i===1 ? stem : stem+(valid ? '_' : '')+i
    if (!['','_start','_end'].some(suffix=>taken.has((name+suffix).toLowerCase()))) return name
  }
}

/** 参数名须以英文字母开头，只含字母、数字和下划线，与服务端识别规则一致。 */
export function validName(name: string) { return /^[A-Za-z][A-Za-z0-9_]*$/.test(name) }
