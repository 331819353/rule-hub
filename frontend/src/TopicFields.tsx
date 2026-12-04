import { GripVertical, Plus } from 'lucide-react'
import { lazy, Suspense, useId, useRef, useState } from 'react'
import { adminPath, arrayValue, objectValue, textValue, type JsonObject } from './api'
import type { PublishedResource } from './ConfigFields'
import { DesignMarkdown } from './DesignMarkdown'
import { PublishedRulePreview } from './EffectResult'
import { RuleSummary } from './RuleSummary'
import { newTopicSection, topicUnitName, topicUnitReleases, topicUnitVersion, type UnitVersions } from './topicUnits'
import { Badge, Button, Card, Empty, ErrorNotice, Loading, OrderButtons, RemoveButton, SearchInput, TextArea, TextInput } from './ui'

type EditProps = { config: JsonObject; change: (value: JsonObject) => void; readOnly: boolean }
type Attachment = { attachmentId: string; name: string; size: number }

const Markdown = lazy(() => import('react-markdown'))

function previewMarkdown(value: string) {
  return <div className="topic-markdown-preview" aria-label="设计思路预览">
    {value.trim() ? <Suspense fallback={<Loading label="正在渲染 Markdown" />}>
      <Markdown skipHtml components={{
        a: ({ href, children }) => <a href={href} target="_blank" rel="noreferrer">{children}</a>,
        img: ({ alt }) => <span>{alt}</span>,
      }}>{value}</Markdown>
    </Suspense> : <p className="muted">尚未填写设计思路。</p>}
  </div>
}

// Keep the cache choice on the topic draft so previews use current edits and
// published services inherit the setting of their selected topic version.
export function TopicOverview({ config, change, readOnly, canEdit, path }: EditProps & { canEdit: boolean; path: string }) {
  const attachments = arrayValue<Attachment>(config.designAttachments)
  const cacheHint = useId()

  return <div className="fields">
    <div className="topic-overview-fields">
      <TextInput label="名称" value={textValue(config.name)} readOnly={readOnly} required maxLength={120}
        onChange={event => change({ ...config, name: event.target.value })} />
      <TextArea label="描述" value={textValue(config.description)} readOnly={readOnly} rows={2}
        onChange={event => change({ ...config, description: event.target.value })} />
    </div>
    <div className="field">
      <label className="check">
        <input type="checkbox" checked={config.dailyCacheEnabled === true} disabled={readOnly}
          aria-describedby={cacheHint} onChange={event => change({ ...config, dailyCacheEnabled: event.target.checked })} />
        缓存当天的结论
      </label>
      <small id={cacheHint}>分析单元设计、规则优化、主题思路和检索条件相同时，复用结果至当天 23:59:59（UTC+8）。</small>
    </div>
    <DesignMarkdown value={textValue(config.designMarkdown)} readOnly={readOnly} canEdit={canEdit}
      hint="留空时按后台默认思路综合各单元结论，分析整体经营情况；填写后以您的设计思路为准。"
      renderPreview={previewMarkdown} onChange={designMarkdown => change({ ...config, designMarkdown })}
      savedFiles={attachments.map(({ attachmentId, name, size }) => ({
        id: attachmentId, name, size, href: adminPath + path + '/attachments/' + encodeURIComponent(attachmentId),
      }))}
      removeFile={id => change({ ...config, designAttachments: attachments.filter(item => item.attachmentId !== id) })} />
  </div>
}

function moveItem<T>(items: T[], from: number, to: number): T[] {
  const copy = items.slice()
  const [item] = copy.splice(from, 1)
  copy.splice(to, 0, item)
  return copy
}

function UnitCardContent({ unit, base, heading: Heading = 'h4' }: {
  unit: PublishedResource; base: string; heading?: 'h3' | 'h4'
}) {
  const id = useId()
  const optimization = objectValue(unit.config?.ruleOptimization)
  const summary = textValue(optimization.summary).trim() ||
    [...arrayValue<JsonObject>(optimization.logicCards), ...arrayValue<JsonObject>(optimization.styleCards)]
      .map(card => textValue(card.instruction).trim()).filter(Boolean).join('\n')

  return <div className="topic-unit-content">
    <section aria-labelledby={id + '-rules'}>
      <Heading id={id + '-rules'}>规则润色</Heading>
      {summary ? <RuleSummary text={summary} /> : <p className="muted">此版本暂无规则润色结果。</p>}
    </section>
    <section aria-labelledby={id + '-effect'}>
      <Heading id={id + '-effect'}>效果预览</Heading>
      <PublishedRulePreview key={unit.kind + ':' + unit.code + ':' + unit.version + ':' + (unit.config?.analysisUnitVersion ?? '')} version={unit.version}
        path={base + '/' + unit.kind + '/' + encodeURIComponent(unit.code)} />
    </section>
  </div>
}

function UnitCardDetails({ unit, base, compact }: { unit: PublishedResource; base: string; compact: boolean }) {
  const [open, setOpen] = useState(false)
  if (!compact) return <UnitCardContent unit={unit} base={base} />
  return <details className="topic-unit-details" onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>规则润色与效果预览</summary>
    {open && <UnitCardContent unit={unit} base={base} />}
  </details>
}

export function TopicUnitConfiguration({ config, change, readOnly, result, base }: EditProps & {
  result: UnitVersions
  base: string
}) {
  const versions = result.data ?? []
  const available = versions.filter(version => version.kind === 'rule-configurations' && version.status === 'current')
    .sort((a, b) => textValue(a.config?.name).localeCompare(textValue(b.config?.name), 'zh-CN', { numeric: true }))
  const sections = arrayValue<JsonObject>(config.sections)
  const [position, setPosition] = useState('')
  const [dropTarget, setDropTarget] = useState<number | null>(null)
  const [choosing, setChoosing] = useState(false)
  const [picked, setPicked] = useState<string[]>([])
  const [query, setQuery] = useState('')
  const visible = available.filter(unit => (textValue(unit.config?.name) + ' ' + unit.code).toLowerCase().includes(query.trim().toLowerCase()))
  const dialog = useRef<HTMLDialogElement>(null)
  const dialogTitle = useId()
  const dragging = useRef<number | null>(null)

  function move(from: number, to: number) {
    if (readOnly || from === to) return
    change({ ...config, sections: moveItem(sections, from, to) })
    setPosition(topicUnitName(sections[from], from) + '已移至第 ' + (to + 1) + ' 位')
  }

  function add(units: PublishedResource[]) {
    if (readOnly || !units.length) return
    change({ ...config, sections: [...sections, ...units.map(newTopicSection)] })
    dialog.current?.close()
  }

  return <Card title="单元配置" actions={!readOnly && <Button aria-haspopup="dialog" disabled={!available.length} onClick={() => {
    setChoosing(true)
    setQuery('')
    setPicked([])
    dialog.current?.showModal()
  }}><Plus size={16} aria-hidden="true" />添加单元</Button>}>
    <div className="fields">
      <span className="sr-only" role="status">{position}</span>
      {result.loading && <Loading label="正在读取已发布的分析单元" />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {sections.length === 0 && !result.loading && !result.error && <Empty>
        {readOnly ? '暂无分析单元。' : available.length ? '添加已发布的规则配置查看预览。' : '规则配置发布后可添加到主题。'}
      </Empty>}
      {sections.length > 0 && <ol className="topic-units" aria-label="已添加的分析单元">
        {sections.map((section, index) => {
          const name = topicUnitName(section, index)
          const code = textValue(section.sectionCode)
          const unit = topicUnitVersion(versions, section)
          const releases = topicUnitReleases(versions, section)
          const latest = releases.find(version => version.status === 'current')
          const selectedVersion = section.followCurrent ? 'current'
            : section.sceneVersion === 0 ? String(latest?.version ?? '') : String(section.sceneVersion ?? '')
          const uniqueCode = code && sections.findIndex(item => item.sectionCode === code) === index ? code : index
          return <li className="editor-item topic-unit-preview" key={uniqueCode} data-drop-target={dropTarget === index && dragging.current !== index}
            onDragOver={event => {
              if (dragging.current === null || readOnly) return
              event.preventDefault()
              event.dataTransfer.dropEffect = 'move'
              setDropTarget(index)
            }}
            onDragLeave={event => {
              if (event.relatedTarget instanceof Node && event.currentTarget.contains(event.relatedTarget)) return
              setDropTarget(current => current === index ? null : current)
            }}
            onDrop={event => {
              if (dragging.current === null || readOnly) return
              event.preventDefault()
              move(dragging.current, index)
              dragging.current = null
              setDropTarget(null)
            }}>
            <div className="inline-heading topic-unit-heading"><h3>
              {!readOnly && sections.length > 1 && <span className="drag-handle" draggable onDragStart={event => {
                dragging.current = index
                event.dataTransfer.effectAllowed = 'move'
                event.dataTransfer.setData('text/plain', name)
              }} onDragEnd={() => { dragging.current = null; setDropTarget(null) }} title="拖动调整单元顺序"><GripVertical size={16} aria-hidden="true" /></span>}
              {name}</h3>
              <div className="actions topic-unit-tools">
                {!readOnly && sections.length > 1 && <OrderButtons name={name} index={index} length={sections.length} move={move} />}
                <div className="topic-version-actions">
                  {readOnly || releases.length === 0
                    ? <Badge>{unit ? (section.followCurrent ? '跟随当前发布版本 · ' : '') + 'v' + unit.version : '版本不可用'}</Badge>
                    : <select aria-label={name + '的引用版本'} value={selectedVersion} onChange={event => {
                      const followCurrent = event.target.value === 'current'
                      const sceneVersion = followCurrent ? 0 : Number(event.target.value)
                      change({ ...config, sections: sections.map((item, position) => position === index
                        ? { ...item, sceneVersion, followCurrent: followCurrent || undefined } : item) })
                    }}>
                      {section.ruleConfiguration === true && <option value="current" disabled={!latest}>
                        跟随当前发布版本{latest ? ' · v' + latest.version : '（不可用）'}
                      </option>}
                      {!unit && selectedVersion !== 'current' && <option value={selectedVersion} disabled>{selectedVersion ? 'v' + selectedVersion + '（已不可用）' : '请选择版本'}</option>}
                      {releases.map(release => <option key={release.version} value={release.version}>指定 v{release.version}</option>)}
                    </select>}
                  {!readOnly && <RemoveButton name={'移除' + name} onClick={() => change({ ...config, sections: sections.filter((_, position) => position !== index) })} />}
                </div>
              </div>
            </div>
            {unit ? <UnitCardDetails unit={unit} base={base} compact={sections.length > 3} /> : <Empty>此单元版本暂无预览。</Empty>}
          </li>
        })}
      </ol>}
    </div>
    {!readOnly && <dialog className="dialog topic-unit-picker" ref={dialog} aria-labelledby={dialogTitle} onClose={() => setChoosing(false)}>
      <h2 id={dialogTitle}>添加单元</h2>
      {choosing && <div className="topic-picker-body">
        <div className="actions topic-picker-toolbar">
          <SearchInput label="搜索已发布单元" placeholder="搜索已发布单元" autoFocus value={query} onChange={event => setQuery(event.target.value)} />
          <Button disabled={!visible.length || visible.every(unit => picked.includes(unit.code))}
            onClick={() => setPicked([...new Set([...picked, ...visible.map(unit => unit.code)])])}>全选当前结果</Button>
          <Button disabled={!picked.length} onClick={() => setPicked([])}>清空选择</Button>
        </div>
        <ul className="topic-picker-results">{visible.map(unit => {
          const name = textValue(unit.config?.name).trim() || '未命名分析单元'
          return <li className="topic-picker-item" key={unit.code}>
            <div className="topic-picker-item-heading">
              <label className="topic-checkbox">
                <input type="checkbox" aria-label={'选择' + name} checked={picked.includes(unit.code)} onChange={event =>
                  setPicked(current => event.target.checked ? [...current, unit.code] : current.filter(code => code !== unit.code))} />
                <strong>{name}</strong>
              </label>
              <div className="actions">
                <Badge>v{unit.version}</Badge>
                <Button aria-label={'添加' + name} onClick={() => add([unit])}><Plus size={16} aria-hidden="true" />添加</Button>
              </div>
            </div>
            <UnitCardDetails unit={unit} base={base} compact={available.length > 3} />
          </li>
        })}
        {!visible.length && <li className="topic-picker-empty"><Empty>没有匹配的已发布单元。</Empty></li>}
        </ul>
      </div>}
      <div className="dialog-actions">
        <Button onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary disabled={!picked.length} onClick={() => add(picked.flatMap(code => {
          const unit = available.find(option => option.code === code)
          return unit ? [unit] : []
        }))}>
          添加所选单元{picked.length > 0 ? '（' + picked.length + '）' : ''}
        </Button>
      </div>
    </dialog>}
  </Card>
}
