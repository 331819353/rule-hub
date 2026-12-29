import { useEffect, useId, useRef, useState, type KeyboardEvent } from 'react'
import { FieldLabel } from './ui'

/** detail 是名称下方的辅助标识（如物理表名），note 是右侧状态；名称与 detail 都参与搜索。 */
export type SearchOption = { value: string; label: string; detail?: string; note?: string }

/** 忽略大小写与首尾空格。以空格分隔的多个关键词须全部命中，顺序不限。 */
function matches(option: SearchOption, query: string) {
  const text = (option.label + ' ' + (option.detail ?? '')).toLowerCase()
  return query.toLowerCase().split(/\s+/).every(word => text.includes(word))
}

/**
 * 可输入搜索的单选框，用于选项较多、逐个翻找不便的场景。
 * query 为 undefined 时输入框显示已选名称并列出全部选项；开始输入后才按关键词筛选。
 * 输入内容只用于查找：未选中选项就离开时恢复原选择，不会把关键词当成值提交。
 */
export function SearchSelect({ label, options, value, onChange, disabled, placeholder, searchHint }: {
  label: string; options: SearchOption[]; value: string; onChange: (value: string) => void
  disabled?: boolean; placeholder: string; searchHint: string
}) {
  const id = useId()
  const input = useRef<HTMLInputElement>(null)
  const list = useRef<HTMLDivElement>(null)
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState<string>()
  const [active, setActive] = useState(0)
  const selected = options.find(option => option.value === value)
  const keyword = query?.trim() ?? ''
  // 未输入关键词时首项用于清除选择，与普通下拉框的空选项一致。
  const shown = keyword ? options.filter(option => matches(option, keyword)) : [{ value: '', label: placeholder }, ...options]
  const expanded = open && !disabled
  const current = Math.min(active, shown.length - 1)

  // 键盘移动或重新展开时，让高亮项保持在列表可视范围内。
  useEffect(() => {
    if (expanded) list.current?.querySelector('[data-active]')?.scrollIntoView({ block: 'nearest' })
  }, [expanded, current])

  // 点击或用方向键展开后全选已有名称，直接输入即可替换；因输入而展开时不能选中刚输入的内容。
  useEffect(() => {
    if (expanded && query === undefined) input.current?.select()
  // 只在展开时执行一次，关键词变化不重新全选。
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [expanded])

  /** 展开全部选项，并从已选项开始定位。 */
  function show() {
    if (expanded) return
    setQuery(undefined)
    setActive(options.findIndex(option => option.value === value) + 1)
    setOpen(true)
  }
  /** 收起并丢弃关键词，输入框恢复显示已选名称。 */
  function close() {
    setOpen(false)
    setQuery(undefined)
  }
  /** 选项未变化时不通知调用方，避免重复选择清空已填内容。 */
  function pick(option?: SearchOption) {
    if (!option) return
    close()
    if (option.value !== value) onChange(option.value)
  }
  /** 上下键移动，回车选中，Escape 收起。输入法组字期间的按键交给输入法处理。 */
  function onKey(event: KeyboardEvent<HTMLInputElement>) {
    if (event.nativeEvent.isComposing || event.keyCode === 229) return
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      if (!expanded) show()
      else if (shown.length) setActive((current + (event.key === 'ArrowDown' ? 1 : -1) + shown.length) % shown.length)
    } else if (event.key === 'Enter' && expanded) {
      event.preventDefault()
      pick(shown[current])
    } else if (event.key === 'Escape' && expanded) {
      event.preventDefault()
      close()
    }
  }

  return <div className="field">
    <label htmlFor={id}><FieldLabel id={id + '-label'} label={label} /></label>
    <span className="select-control search-select">
      <input ref={input} id={id} type="text" role="combobox" autoComplete="off" spellCheck={false} disabled={disabled}
        aria-labelledby={id + '-label'} aria-autocomplete="list" aria-expanded={expanded} aria-controls={id + '-list'}
        aria-activedescendant={expanded && shown.length ? id + '-' + current : undefined}
        placeholder={expanded ? searchHint : placeholder} value={query ?? selected?.label ?? ''} title={selected?.detail}
        onClick={show} onBlur={close} onKeyDown={onKey}
        onChange={event => { setQuery(event.target.value); setActive(0); setOpen(true) }} />
      {/* 按下鼠标时保留输入框焦点，避免失焦先收起列表而点不中选项。 */}
      {expanded && <div className="search-select-panel" onMouseDown={event => event.preventDefault()}>
        <div ref={list} id={id + '-list'} role="listbox" aria-label={label}>
          {shown.map((option, index) => <div key={option.value} id={id + '-' + index} role="option"
            aria-selected={option.value === value} data-active={index === current || undefined}
            onMouseMove={() => setActive(index)} onClick={() => pick(option)}>
            <span>{option.label}{option.detail && <small>{option.detail}</small>}</span>
            {option.note && <small>{option.note}</small>}
          </div>)}
        </div>
        {!shown.length && <p role="status">没有匹配「{keyword}」的选项，请换个关键词。</p>}
      </div>}
    </span>
  </div>
}
