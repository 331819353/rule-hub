import { useRef, useState } from 'react'
import type { JsonObject } from './api'
import type { OperatorPlan } from './OperatorReview'
import { ChainParameters, type ChainDictionary } from './ChainParameters'
import { Button, ErrorNotice } from './ui'

/** 算子可用性与应用样式均由本次编制返回，前端只负责分组和选取。 */
export type OperatorEntry = {
  method: string; stage: string; name: string; description: string; parameters: string; application: string
  /** 业务用途类别键，名称由后端 operatorCategories 提供。 */
  category?: string
  /** 逐个参数的说明与示例效果；自订与组合算子没有登记。 */
  arguments?: { name: string; note?: string; optional?: boolean; repeat?: boolean }[] | null
  effect?: string
  execution?: {strategy:string; global?:boolean; key?:string; ordered?:boolean; spill?:boolean}
}

/** 算子业务用途类别，与后端 operatorCategories 一致。 */
export type OperatorCategory = { key: string; name: string; description: string }

const stages = {
  source: '数据集', relation: '多列与明细运算', input: '明细和分组', aggregate: '聚合', formula: '跨期与双侧计算',
  scale: '单位换算', result: '结果处理', custom: '已发布算子',
}

/** 编辑当前指标的完整链。Agent 始终从已核对的链出发，手动修改后须先应用或还原，避免丢失输入。 */
export function OperatorChainEditor({ metric, dictionary, library, onCancel, onApply, disabled, error }: {
  dictionary: ChainDictionary; metric: OperatorPlan['metrics'][number]; library: OperatorEntry[]; onCancel: () => void
  onApply: (edit: JsonObject) => void; disabled: boolean; error: unknown
}) {
  const [text, setText] = useState(metric.expression)
  const [intent, setIntent] = useState('')
  const [example, setExample] = useState(library.find(item => item.method === 'filter') ?? library[0])
  const editor = useRef<HTMLTextAreaElement>(null)
  const dirty = text !== metric.expression

  /** 使用输入框保留的光标或选区插入字面文本，不执行脚本，提交时由服务器核对签名和授权。 */
  function insert(value: string) {
    const node = editor.current
    if (!node || disabled || intent.trim()) return
    node.setRangeText(value, node.selectionStart, node.selectionEnd, 'end')
    setText(node.value)
    node.focus()
  }

  return <fieldset className="chain-editor" disabled={disabled}>
    <label>算子链配置
      <textarea readOnly={!!intent.trim()} spellCheck={false} autoFocus aria-label="算子链配置" ref={editor} value={text} rows={4}
        onChange={event => setText(event.target.value)} />
    </label>
    <small>以 datasource 开始，先筛选、分组，再聚合。可先关联、派生或计算窗口，规则指标须以单一数值聚合收尾。只写到 group 时按组计行。可使用唯一名称或逻辑编号。</small>
    <details>
      <summary>可用数据集与字段</summary>
      {metric.inputs.map((input, i) => <div className="chain-fields" key={i}>
        <b>{input.name} · {input.id}</b>
        {input.fields.map(f => <button type="button" disabled={!!intent.trim()} key={f.id} onClick={() => insert(JSON.stringify(f.id))}
          title={'插入字段编号 ' + f.id}>{f.name && f.name !== f.id ? f.name + " · " : ""}{f.id} · {f.type}</button>)}
      </div>)}
      <small>选中链中的字段和引号，再点字段名替换为逻辑编号。</small>
    </details>
    <ChainParameters dictionary={dictionary} names={Object.fromEntries(metric.inputs.map(x=>[x.id,x.name]))} insert={insert} disabled={disabled||!!intent.trim()}/>
    <div className="chain-library">
      <label>算子清单
        <select aria-label="选择算子" value={example.application} onChange={event => {
          const found = library.find(item => item.application === event.target.value)
          if (found) setExample(found)
        }}>
          {Object.entries(stages).map(([key, name]) => {
            const items = library.filter(item => item.stage === key)
            return items.length > 0 && <optgroup label={name} key={key}>
              {items.map(item => <option key={item.application} value={item.application}>
                {item.name} · {key === 'custom' ? item.application : item.method}
              </option>)}
            </optgroup>
          })}
        </select>
      </label>
      <dl aria-live="polite">
        <dt>算子名称</dt><dd>{example.name}</dd>
        <dt>功能描述</dt><dd>{example.description}</dd>
        <dt>参数说明</dt><dd>{example.parameters}</dd>
        <dt>应用样式</dt><dd><code>{example.application}</code></dd>
      </dl>
      <Button type="button" disabled={!!intent.trim()} onClick={() => insert(example.application)}>在光标处插入</Button>
    </div>
    <div className="chain-actions">
      <Button type="button" onClick={onCancel}>取消编辑</Button>
      {dirty && <Button type="button" onClick={() => setText(metric.expression)}>还原原链</Button>}
      <Button primary type="button" disabled={!dirty || !text.trim() || !!intent.trim()} onClick={() => onApply({ chain: text })}>应用算子链</Button>
    </div>
    <div className="chain-intent">
      <label>串接要求<input value={intent} maxLength={1200} placeholder="例如，按原值降序取前五项，含末位并列"
        disabled={dirty} onChange={event => setIntent(event.target.value)} /></label>
      <Button type="button" disabled={dirty || !intent.trim()} onClick={() => onApply({ link: intent.trim() })}>让 Agent 串接</Button>
    </div>
    <small>{dirty ? '请先应用修改或还原原链，再让 Agent 串接。' : intent.trim() ? '清空串接要求后可直接编辑配置。' :
      'Agent 会收到当前配置、逻辑字段和算子清单。请勿填写密钥或业务明细。修改后请重新试算。'}</small>
    <ErrorNotice error={error} />
  </fieldset>
}
