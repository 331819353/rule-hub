/**
 * 按输出字段添加的参数条件。原语句整体放进子查询，在外层追加 WHERE，因此不必改写 GROUP BY、UNION 或 WITH。
 * 生成的写法固定，页面可以据此识别并移除自己加入的条件；用户改动过的写法不再识别，按普通语句处理。
 */
const open = 'SELECT * FROM (\n'
const close = '\n) rulehub_filter\nWHERE '
const joiner = '\n  AND '

export type SQLOperator = 'eq'|'ne'|'in'|'contains'|'ge'|'le'|'between'
export const sqlOperators: Record<SQLOperator,string> = {
  eq:'等于', ne:'不等于', in:'属于任一', contains:'包含文字', ge:'大于等于', le:'小于等于', between:'介于',
}

/** 各类型字段可用的条件。布尔值只有等于，文本不比较大小。 */
export function operatorsFor(type: string): SQLOperator[] {
  if (type==='boolean') return ['eq']
  return ['integer','decimal','date','timestamp'].includes(type) ? ['eq','ne','in','ge','le','between'] : ['eq','ne','in','contains']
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

/** 生成条件，每个条件只含一个参数，可以逐个移除。 */
export function buildConditions(connector: string, column: string, operator: SQLOperator, name: string) {
  const target = quoteColumn(connector,column)
  const [first,second] = parameterNames(operator,name)
  switch (operator) {
    case 'in': return [target+' IN (:'+first+')']
    case 'contains': return ['INSTR('+target+', :'+first+') > 0']
    case 'between': return [target+' >= :'+first, target+' <= :'+second]
    default: return [target+' '+{eq:'=',ne:'<>',ge:'>=',le:'<='}[operator]+' :'+first]
  }
}

const quoted = String.raw`rulehub_filter\.(?:\x60(?:[^\x60\n]|\x60\x60)+\x60|"(?:[^"\n]|"")+")`
const generated = new RegExp(String.raw`^(?:${quoted} (?:=|<>|>=|<=) :(\w+)|${quoted} IN \(:(\w+)\)|INSTR\(${quoted}, :(\w+)\) > 0)$`)
/** 取出条件使用的参数名，不是页面生成的写法时返回空值。 */
function conditionParameter(condition: string) {
  const match = generated.exec(condition)
  return match ? match[1]??match[2]??match[3] : undefined
}

/** 分开原语句与页面生成的条件。任一条件不是生成的写法时，整句视为原语句。 */
export function splitFilter(text: string): {inner: string; conditions: string[]} {
  const at = text.lastIndexOf(close)
  if (text.startsWith(open) && at>=open.length) {
    const conditions = text.slice(at+close.length).trimEnd().split(joiner)
    if (conditions.every(conditionParameter)) return {inner:text.slice(open.length,at),conditions}
  }
  return {inner:text,conditions:[]}
}

/** 由原语句与条件重新组成语句，没有条件时还原原语句。 */
function joinFilter(inner: string, conditions: string[]) {
  return conditions.length ? open+inner+close+conditions.join(joiner) : inner
}

/** 追加条件。已有生成的条件时继续追加，不重复嵌套。 */
export function addConditions(text: string, added: string[]) {
  const {inner,conditions} = splitFilter(text)
  return joinFilter(conditions.length ? inner : inner.trim().replace(/[;\s]+$/,''),[...conditions,...added])
}

/** 可以移除的参数：只在一个生成的条件中使用，原语句没有引用。 */
export function removableParameters(text: string) {
  const {inner,conditions} = splitFilter(text)
  const names = conditions.map(c=>conditionParameter(c)!)
  return new Set(names.filter((name,i)=>names.indexOf(name)===i && names.lastIndexOf(name)===i && !new RegExp(':'+name+'\\b').test(inner)))
}

/** 移除一个参数对应的条件。 */
export function removeCondition(text: string, name: string) {
  const {inner,conditions} = splitFilter(text)
  return joinFilter(inner,conditions.filter(c=>conditionParameter(c)!==name))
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
