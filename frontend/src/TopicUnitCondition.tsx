import { useState } from 'react'
import { arrayValue, objectValue, textValue, type JsonObject } from './api'
import { Select, TextInput } from './ui'

const hint = '主题按入参分支时使用：只有本次入参符合条件，才读取并分析这个单元；不符合时，它的数据与结论都不会出现在主题结论中。效果预览与上线后的接口使用同一条件。'

/** 执行条件已开启但还没有填完，此时不能保存发布。 */
export function unitConditionIncomplete(section: JsonObject) {
  if (!section.when) return false
  const when = objectValue(section.when)
  return !textValue(when.parameter) || !arrayValue<string>(when.values).length
}

/** 单元的执行条件：每次都执行，或只在某个检索参数属于（不属于）指定取值时执行。 */
export function TopicUnitCondition({ name, section, parameters, readOnly, change }: {
  name: string; section: JsonObject; parameters: JsonObject[]; readOnly: boolean; change: (when?: JsonObject) => void
}) {
  const when = objectValue(section.when)
  const enabled = Boolean(section.when)
  const parameter = textValue(when.parameter)
  const values = arrayValue<string>(when.values)
  // 保留正在输入的分隔符，配置中只保存拆分后的取值；配置在别处被改动时以配置为准。
  const [text, setText] = useState(values.join('、'))
  const split = (value: string) => [...new Set(value.split(/[、,，;；\n]+/).map(item => item.trim()).filter(Boolean))]
  const shown = split(text).join('、') === values.join('、') ? text : values.join('、')
  const known = parameters.some(item => textValue(item.name) === parameter)
  const op = textValue(when.op) || 'in'

  return <div className="field-grid" role="group" aria-label={name + '的执行条件'}>
    <Select label="执行条件" hint={readOnly || enabled || parameters.length ? hint : hint + '当前主题没有检索参数，暂时不能设置：请先在分析单元的数据集设置中，为筛选条件选用参数并发布。'} disabled={readOnly || !enabled && !parameters.length} value={enabled ? op : 'always'}
      onChange={event => change(event.target.value === 'always' ? undefined
        : { parameter: parameter || textValue(parameters[0]?.name), op: event.target.value, values })}>
      <option value="always">每次都执行</option>
      <option value="in">入参属于指定取值时执行</option>
      <option value="not_in">入参不属于指定取值时执行</option>
    </Select>
    {enabled && <>
      <Select label="检索参数" required disabled={readOnly} value={parameter} aria-invalid={!parameter || undefined}
        onChange={event => change({ ...when, parameter: event.target.value })}>
        {!parameter && <option value="">请选择</option>}
        {parameter && !known && <option value={parameter}>{parameter}</option>}
        {parameters.map(item => {
          const code = textValue(item.name)
          const label = textValue(item.label)
          return <option key={code} value={code}>{label && label !== code ? `${label}（${code}）` : code}</option>
        })}
      </Select>
      <TextInput label="取值" required readOnly={readOnly} value={shown} placeholder="如 BU0102、BU0103"
        hint={values.length ? '多个取值用顿号或逗号分隔，与接口传入的参数值一致。' : '请至少填写一个取值，多个取值用顿号或逗号分隔。'}
        aria-invalid={!values.length || undefined}
        onChange={event => { setText(event.target.value); change({ ...when, values: split(event.target.value) }) }} />
    </>}
  </div>
}
