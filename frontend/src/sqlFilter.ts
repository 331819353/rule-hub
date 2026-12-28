/** 独立于 SQL 语句定义的过滤参数：用参数 name 的取值按 operator 比较输出列 columns。执行时由服务端套用，不改写语句。 */
export type SQLFilter = {name: string; operator: SQLOperator; columns: string[]}
export type SQLOperator = 'eq'|'ne'|'in'|'any'|'contains'|'ge'|'le'
/** 介于只在填写时使用，保存为大于等于与小于等于两个过滤参数。 */
export type FilterChoice = SQLOperator|'between'
export const sqlOperators: Record<FilterChoice,string> = {
  eq:'等于', ne:'不等于', in:'属于任一', any:'多值字段命中任一', contains:'模糊匹配（LIKE）', ge:'大于等于', le:'小于等于', between:'介于',
}

/** 各类型字段可用的条件。布尔值只有等于，文本不比较大小。 */
export function operatorsFor(type: string): FilterChoice[] {
  if (type==='boolean') return ['eq']
  return ['integer','decimal','date','timestamp'].includes(type) ? ['eq','ne','in','ge','le','between'] : ['eq','contains','in','any','ne']
}

/** 由填写内容得到过滤参数，介于拆成上下界两个参数。 */
export function buildFilters(operator: FilterChoice, columns: string[], name: string): SQLFilter[] {
  return operator==='between' ? [{name:name+'_start',operator:'ge',columns},{name:name+'_end',operator:'le',columns}] : [{name,operator,columns}]
}

const open = 'SELECT * FROM (\n'
const close = '\n) rulehub_filter\nWHERE '
const quoted = String.raw`rulehub_filter\.(?:\x60(?:[^\x60\n]|\x60\x60)+\x60|"(?:[^"\n]|"")+")`
/** 早期版本写进语句的各种条件，每种写法的捕获组依次为比较符与参数名。 */
const written: [RegExp, SQLOperator?][] = [
  [new RegExp(`^${quoted} (=|<>|>=|<=) :(\\w+)$`)],
  [new RegExp(`^${quoted} (IN) \\(:(\\w+)\\)$`),'in'],
  [new RegExp(`^(HAS_ANY)\\(${quoted}, :(\\w+)\\)$`),'any'],
  [new RegExp(`^(INSTR)\\(${quoted}, :(\\w+)\\) > 0$`),'contains'],
  [new RegExp(`^\\((INSTR)\\(${quoted}, :(\\w+)\\) > 0(?: OR INSTR\\(${quoted}, :\\2\\) > 0)+\\)$`),'contains'],
]
const signs: Record<string,SQLOperator> = {'=':'eq','<>':'ne','>=':'ge','<=':'le'}

/** 解析一条早期生成的条件，不是该写法时返回空值。 */
function parseCondition(text: string): SQLFilter|undefined {
  for (const [pattern,operator] of written) {
    const match = pattern.exec(text)
    if (!match) continue
    const columns = [...text.matchAll(new RegExp(quoted,'g'))].map(([v])=>{
      const name = v.slice('rulehub_filter.'.length), mark = name[0]
      return name.slice(1,-1).replaceAll(mark+mark,mark)
    })
    return {name:match[2],operator:operator||signs[match[1]],columns}
  }
}

/**
 * 早期版本把条件写进了语句。打开这类数据集时还原原语句，并把条件转为独立的过滤参数。
 * 用户改动过的写法、与原语句共用的参数，以及没有默认值的必填条件（fallback 返回假）保持原样，避免改变结果。
 */
export function separateFilters(text: string, fallback: (name: string) => boolean): {text: string; filters: SQLFilter[]} {
  const unchanged = {text,filters:[]}
  const at = text.lastIndexOf(close)
  if (!text.startsWith(open) || at<open.length) return unchanged
  const inner = text.slice(open.length,at)
  const [first,...rest] = text.slice(at+close.length).trimEnd().split('\n')
  const lines = first==='1 = 1' ? rest : ['  AND '+first,...rest]
  const filters: SQLFilter[] = []
  for (const line of lines) {
    const optional = line.startsWith('  [[AND ') && line.endsWith(']]')
    const filter = optional ? parseCondition(line.slice(8,-2)) : line.startsWith('  AND ') ? parseCondition(line.slice(6)) : undefined
    if (!filter || !optional && !fallback(filter.name) || filters.some(f=>f.name===filter.name) || new RegExp(':'+filter.name+'\\b').test(inner)) return unchanged
    filters.push(filter)
  }
  return filters.length ? {text:inner,filters} : unchanged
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
