import { Check, ChevronDown, ChevronRight, Database, Search, Table2 } from 'lucide-react'
import { useEffect, useId, useRef, useState, type KeyboardEvent } from 'react'
import { byName } from './api'

/**
 * 规则可以选用的数据集。catalog 为 false 是分析单元内置的（已加入本单元），为 true 是数据集目录中的通用数据集。
 * source 是所属数据源名称，code 是数据集编码（只参与搜索），fields 是字段数量。
 */
export type DatasetChoice = { value: string; label: string; catalog: boolean; source?: string; code?: string; fields?: number }

/** 忽略大小写；以空格分隔的多个关键词须全部命中名称、编码或来源，顺序不限。 */
function matches(choice: DatasetChoice, query: string) {
  const text = [choice.label, choice.code, choice.source].join(' ').toLowerCase()
  return query.toLowerCase().split(/\s+/).every(word => text.includes(word))
}

/** 每次打开时两组的默认状态：内置展开，通用折叠。 */
const initialGroups = { own: true, common: false }

/** 按数据源归组并按名称排序：来源只在小标题出现一次，不在每一项重复。 */
function bySource(choices: DatasetChoice[]) {
  const groups = new Map<string, DatasetChoice[]>()
  for (const choice of choices) groups.set(choice.source || '其他来源', [...groups.get(choice.source || '其他来源') ?? [], choice])
  return [...groups].sort(([a], [b]) => byName(a, b)).map(([source, items]) => ({ source, items: items.sort((a, b) => byName(a.label, b.label)) }))
}

/**
 * 规则中的数据集选择：胶囊按钮展开一个面板，分为「分析单元内置」与「通用数据集」。
 * 列表按层级缩进：分组 → 数据源（仅通用数据集）→ 数据集，每项一行，字段数靠右。两组都可收起；
 * 内置默认展开、通用默认折叠，每次打开都恢复默认；输入关键词时自动展开并只列出命中的项，清空后回到原来的状态。
 * 面板使用原生 popover：位于最上层，不受规则卡片裁切；点击外部或按 Escape 由浏览器收起。
 */
export function DatasetPicker({ label, value, choices, disabled, invalid, onChange }: {
  label: string; value: string; choices: DatasetChoice[]; disabled?: boolean; invalid?: boolean; onChange: (value: string) => void
}) {
  const id = useId()
  const trigger = useRef<HTMLButtonElement>(null)
  const panel = useRef<HTMLDivElement>(null)
  const search = useRef<HTMLInputElement>(null)
  const [open, setOpen] = useState(false)
  const [expanded, setExpanded] = useState(initialGroups)
  const [query, setQuery] = useState('')
  const keyword = query.trim()
  const shown = keyword ? choices.filter(choice => matches(choice, keyword)) : choices
  const own = shown.filter(choice => !choice.catalog)
  const common = shown.filter(choice => choice.catalog)
  const selected = choices.find(choice => choice.value === value)

  // 面板跟随按钮：下方空间不足且上方更宽裕时改为向上展开，高度不超过可用空间，超出部分在面板内滚动。
  useEffect(() => {
    if (!open) return
    const place = () => {
      const element = panel.current
      const bounds = trigger.current?.getBoundingClientRect()
      if (!element || !bounds) return
      const below = window.innerHeight - bounds.bottom - 14
      const above = bounds.top - 14
      const upward = below < 240 && above > below
      element.style.left = Math.max(8, Math.min(bounds.left, window.innerWidth - element.offsetWidth - 8)) + 'px'
      element.style.top = upward ? 'auto' : bounds.bottom + 6 + 'px'
      element.style.bottom = upward ? window.innerHeight - bounds.top + 6 + 'px' : 'auto'
      element.style.maxHeight = Math.min(480, upward ? above : below) + 'px'
    }
    place()
    search.current?.focus({ preventScroll: true })
    const controller = new AbortController()
    window.addEventListener('scroll', place, { capture: true, signal: controller.signal })
    window.addEventListener('resize', place, { signal: controller.signal })
    return () => controller.abort()
  }, [open])

  /** 选中后收起；与当前值相同时不通知调用方，避免按新数据集重置规则内容。 */
  function pick(next: string) {
    panel.current?.hidePopover()
    if (next !== value) onChange(next)
  }
  /** 上下键在搜索框、折叠标题与各数据集之间移动；在搜索框按回车选中第一个命中的数据集。输入法组字时不处理。 */
  function onKey(event: KeyboardEvent<HTMLDivElement>) {
    if (event.nativeEvent.isComposing || event.keyCode === 229) return
    if (event.key === 'Enter' && event.target === search.current) {
      event.preventDefault()
      const first = keyword ? own[0] ?? bySource(common)[0]?.items[0] : undefined
      if (first) pick(first.value)
    } else if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      const items = [...event.currentTarget.querySelectorAll<HTMLElement>('input, button')]
      const at = items.indexOf(document.activeElement as HTMLElement)
      items[(at + (event.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length]?.focus()
    }
  }
  /** 一个数据集：名称在左，字段数在右，当前选用的带对勾。内置数据集同名时在名称下注明来源，其余情况来源放在悬停提示中。 */
  const option = (choice: DatasetChoice) => {
    const twin = !choice.catalog && own.some(item => item !== choice && item.label === choice.label)
    return <li key={choice.value}><button type="button" className="dataset-picker-option" aria-pressed={choice.value === value} title={choice.source && '来源：' + choice.source} onClick={() => pick(choice.value)}>
      <Table2 size={15} aria-hidden="true" />
      <span className="dataset-picker-name">{choice.label}{twin && choice.source && <small>{choice.source}</small>}</span>
      {!!choice.fields && <small>{choice.fields} 字段</small>}
      {choice.value === value && <Check size={15} aria-hidden="true" />}
    </button></li>
  }
  /** 分组标题：整行可点，收起或展开该组；搜索时始终展开，不可收起。 */
  const heading = (group: 'own' | 'common', title: string, count: number) => <h4 className="dataset-picker-group-title">
    <button id={id + '-' + group} type="button" aria-expanded={expanded[group] || !!keyword} disabled={!!keyword} onClick={() => setExpanded({ ...expanded, [group]: !expanded[group] })}>
      <ChevronRight size={14} aria-hidden="true" />{title}<small>{count}</small></button></h4>

  return <>
    <span className="rule-token" data-tone="dataset" data-empty={!value || undefined} data-invalid={invalid || undefined}>
      <button ref={trigger} type="button" className="dataset-picker-trigger" disabled={disabled} popoverTarget={id} aria-haspopup="dialog" aria-expanded={open}
        aria-label={label + '：' + (selected?.label ?? (value ? '已移除的数据集' : '选择数据集'))}>
        <span>{selected?.label ?? (value ? '已移除的数据集' : '选择数据集')}</span><ChevronDown size={13} aria-hidden="true" />
      </button>
    </span>
    <div ref={panel} id={id} popover="auto" role="dialog" aria-label={label} className="dataset-picker" onKeyDown={onKey}
      onToggle={event => {
        const next = event.newState === 'open'
        setOpen(next)
        if (!next) { setExpanded(initialGroups); setQuery('') }
      }}>
      {open && <>
        <div className="dataset-picker-search"><Search size={16} aria-hidden="true" />
          <input ref={search} type="search" aria-label="搜索数据集" placeholder="搜索名称、编码或来源" value={query} onChange={event => setQuery(event.target.value)} /></div>
        <div className="dataset-picker-body">
          {(own.length > 0 || !keyword) && <section aria-labelledby={id + '-own'}>
            {heading('own', '分析单元内置', own.length)}
            {(expanded.own || !!keyword) && (own.length ? <ul className="dataset-picker-options">{own.map(option)}</ul>
              : <p className="dataset-picker-empty">暂无内置数据集，可从通用数据集中选取</p>)}
          </section>}
          {common.length > 0 && <section aria-labelledby={id + '-common'}>
            {heading('common', '通用数据集', common.length)}
            {(expanded.common || !!keyword) && bySource(common).map(group => <div key={group.source} className="dataset-picker-source">
              <h5><Database size={14} aria-hidden="true" /><span>{group.source}</span></h5>
              <ul className="dataset-picker-options">{group.items.map(option)}</ul>
            </div>)}
          </section>}
          {!shown.length && keyword && <p className="dataset-picker-empty" data-search role="status">没有匹配「{keyword}」的数据集，请换个关键词。</p>}
        </div>
      </>}
    </div>
  </>
}
