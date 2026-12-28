import { GripVertical, Plus } from 'lucide-react'
import { lazy, Suspense, useContext, useEffect, useId, useMemo, useRef, useState } from 'react'
import { admin, adminPath, arrayValue, formatTime, objectValue, textValue, type JsonObject } from './api'
import type { PublishedResource } from './ConfigFields'
import { ChainBadges } from './OperatorChains'
import { DesignMarkdown } from './DesignMarkdown'
import { RuleSummary } from './RuleSummary'
import { TopicUnitCondition, unitConditionIncomplete } from './TopicUnitCondition'
import { TopicConclusion, type TopicConclusionReport } from './TopicConclusion'
import { newTopicSection, publishedTopicUnits, topicSectionUnitCode, topicUnitName, topicUnitReleases, topicUnitVersion, type UnitVersions } from './topicUnits'
import { DialogHeading, Badge, Button, Card, Empty, ErrorNotice, FormValidityContext, Guidance, Loading, OrderButtons, RemoveButton, SearchInput, TextArea, TextInput, useLoad } from './ui'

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

export function TopicOverview({ config, change, readOnly, canEdit, path, code, setCode, isNew, onCodeFocus }: EditProps & {
  canEdit: boolean; path: string; code: string; setCode: (code: string) => void; isNew: boolean
  /** 正在填写编码时暂缓自动创建，避免编码未写完就固定下来。 */
  onCodeFocus?: (focused: boolean) => void
}) {
  const attachments = arrayValue<Attachment>(config.designAttachments)

  return <div className="fields">
    <div className="topic-overview-fields">
      <div className="field-grid">
        <TextInput label="编码" value={code} readOnly={readOnly || !isNew}
          pattern="[a-zA-Z0-9_\-]+" autoComplete="off"
          placeholder={isNew ? '留空则保存时自动生成，如 appliance_ops_monthly' : undefined}
          hint={isNew ? '将作为对外结论接口 URL 中的主题标识（/api/v1/topics/{编码}/conclusions），首次自动保存后不可更改，需要自定义时请先填写编码，再填写名称。' : undefined}
          onFocus={() => onCodeFocus?.(true)} onBlur={() => onCodeFocus?.(false)}
          onChange={event => setCode(event.target.value)} />
        <TextInput label="名称" value={textValue(config.name)} readOnly={readOnly} required maxLength={120}
          onChange={event => change({ ...config, name: event.target.value })} />
      </div>
      <TextArea label="描述" value={textValue(config.description)} readOnly={readOnly} rows={2}
        onChange={event => change({ ...config, description: event.target.value })} />
    </div>
    <DesignMarkdown value={textValue(config.designMarkdown)} readOnly={readOnly} canEdit={canEdit}
      hint="结论由智能体按设计思路做深度分析：在这里写明要回答的问题、编排顺序、关注的指标和表达方式。可用材料是每个分析单元的结论，以及各单元经规则加工后的数据；指标口径以单元规则为准。写明要哪些内容或格式时，只输出这些，不会增加其他章节；例如在「## 展示标题」下逐行列出标题。只写方向时由智能体组织章节；留空时按默认思路综合，包含总体判断、关键发现、关联与对比、风险与关注点、建议。图形卡片的类型也可在这里指定，如「各区域的收入与同比用组合图」，优先于分析单元中的要求；不写时按数据选择。"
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

type VersionConclusion = { exists: boolean; matched?: boolean; generatedAt?: string; conclusion?: TopicConclusionReport }

/**
 * 展示所引用单元版本的结论样式：与分析单元效果预览相同的标题、章节与表格，内容为发布时的预览数据。
 * 早期版本没有保存发布时的结论，改用最近一次预览并注明可能与该版本不同。
 */
function UnitVersionConclusion({ base, unit }: { base: string; unit: PublishedResource }) {
  const path = `${base}/scenes/${encodeURIComponent(unit.code)}/versions/${unit.version}/conclusion`
  const result = useLoad(signal => admin<VersionConclusion>(path, { signal }), path)
  if (result.loading) return <Loading label="正在读取结论样式" />
  if (result.error) return <ErrorNotice error={result.error} retry={result.reload} />
  const { exists, matched, generatedAt, conclusion } = result.data ?? { exists: false }
  if (!exists || !conclusion) return <p className="muted">此版本还没有可展示的结论样式。在该分析单元的效果预览中编排并发布后，会显示在这里。</p>
  return <>
    <small>{matched ? '发布时的预览' : '单元最近一次预览，可能与此版本不同'}{generatedAt && ' · 生成于 ' + formatTime(generatedAt)}</small>
    <div className="topic-unit-conclusion" tabIndex={0} role="region" aria-label={(textValue(unit.config?.name) || unit.code) + '的结论样式'}>
      <TopicConclusion report={conclusion} label="单元结论样式" hideProcessed />
    </div>
  </>
}

/** 单元卡片正文。传入 base 时（已添加的单元）在单元概览中展示结论样式；添加弹窗只展示说明，便于快速挑选。 */
function UnitCardContent({ unit, base, heading: Heading = 'h4' }: {
  unit: PublishedResource; base?: string; heading?: 'h3' | 'h4'
}) {
  const id = useId()
  if (unit.kind === 'scenes') {
    const datasets = arrayValue<JsonObject>(unit.config?.datasets)
    const description = textValue(unit.config?.description).trim()
    return <div className="topic-unit-content">
      <section aria-labelledby={id + '-scene'}>
        <Heading id={id + '-scene'}>单元概览</Heading>
        {(description || !base) && <p className="muted">{description || `包含 ${datasets.length || 1} 个数据集。`}</p>}
        {base && <UnitVersionConclusion base={base} unit={unit} />}
      </section>
    </div>
  }
  const optimization = objectValue(unit.config?.ruleOptimization)
  const summary = textValue(optimization.summary).trim() ||
    [...arrayValue<JsonObject>(optimization.logicCards), ...arrayValue<JsonObject>(optimization.styleCards)]
      .map(card => textValue(card.instruction).trim()).filter(Boolean).join('\n')
  const drafts = [...arrayValue<JsonObject>(unit.config?.agentLogicRules), ...arrayValue<JsonObject>(unit.config?.agentStyleRules)]
    .filter(rule => rule.enabled === true && textValue(rule.instruction).trim())
    .map(rule => textValue(rule.instruction).trim()).join('\n')

  return <div className="topic-unit-content">
    <section aria-labelledby={id + '-rules'}>
      <Heading id={id + '-rules'}>{summary ? '规则润色' : '生效规则'}</Heading>
      {summary || drafts ? <RuleSummary text={summary || drafts} /> : <p className="muted">此版本暂无已配置的规则。</p>}
    </section>
  </div>
}

function UnitCardDetails({ unit, compact, base }: { unit: PublishedResource; compact: boolean; base?: string }) {
  const [open, setOpen] = useState(false)
  if (!compact) return <UnitCardContent unit={unit} base={base} />
  return <details className="topic-unit-details" onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>{unit.kind !== 'scenes' ? '查看规则摘要' : base ? '查看单元概览' : '查看单元说明'}</summary>
    {open && <UnitCardContent unit={unit} base={base} />}
  </details>
}

/** 旧章节仍按保存的单元版本回显，说明规则未发布、停用或版本不匹配的原因。 */
/** 说明所选单元版本如何参与主题：带已编制规则的按规则计算，没有规则的按数据集展示授权记录数。 */
function unitRuleSummary(unit: PublishedResource) {
  const enabled = (key: string) => arrayValue<JsonObject>(unit.config?.[key]).filter(rule => rule.enabled === true).length
  const logic = enabled('agentLogicRules'), style = enabled('agentStyleRules')
  const metrics = arrayValue<JsonObject>(objectValue(unit.config?.ruleOptimization).metrics).filter(metric => metric.basis === 'field').length
  if (!logic && !style && !metrics) return '该版本没有规则，按数据集展示授权记录数。'
  if (!unit.rulePackage) return '该版本还没有算子链路，请在单元中编排并发布链路。'
  return `按规则计算：逻辑规则 ${logic} 条 · 样式规则 ${style} 条` + (metrics ? ` · 设计思路指标 ${metrics} 项` : '')
}

export function TopicUnitConfiguration({ config, change, readOnly, result, base, parameters }: EditProps & {
  result: UnitVersions
  /** 主题的检索参数，供单元执行条件选择。 */
  parameters: JsonObject[]
  base?: string
}) {
  const versions = result.data ?? []
  const published = useMemo(() => publishedTopicUnits(versions), [versions])
  const sections = arrayValue<JsonObject>(config.sections)
  const [position, setPosition] = useState('')
  const [dropTarget, setDropTarget] = useState<number | null>(null)
  const [choosing, setChoosing] = useState(false)
  const [picked, setPicked] = useState<string[]>([])
  const [query, setQuery] = useState('')
  const reportValidity = useContext(FormValidityContext)
  const validityId = useId()

  const sectionCodes = sections.map(section => textValue(section.sectionCode).trim())
  const invalidSectionCode = sections.some((_, idx) => {
    const c = sectionCodes[idx]
    return !c || !/^[A-Za-z0-9_-]+$/.test(c) || sectionCodes.indexOf(c) !== idx
  })
  const invalid = invalidSectionCode || sections.some(unitConditionIncomplete)
  useEffect(() => {
    reportValidity(validityId, invalid)
    return () => reportValidity(validityId, false)
  }, [invalid, reportValidity, validityId])

  // 以本主题当前表单里的单元编码去重，改标题、章节编码或引用版本都不影响判断。
  // 先排除已添加项，再执行搜索和选择，移除章节后对应单元立即恢复可选。
  const addedKeys = new Set(sections.map(section => topicSectionUnitCode(section)))
  const available = published.filter(unit => !addedKeys.has(unit.code))
  const allAdded = published.length > 0 && available.length === 0
  const visible = available.filter(unit =>
    (textValue(unit.config?.name) + ' ' + unit.code).toLowerCase().includes(query.trim().toLowerCase()),
  )
  // 弹窗打开期间可能刷新发布状态。按最新候选还原选择，保留跨搜索的选择顺序。
  const selectedUnits = picked.flatMap(key => available.find(unit => unit.code === key) ?? [])
  const dialog = useRef<HTMLDialogElement>(null)
  const dialogTitle = useId()
  const dragging = useRef<number | null>(null)

  function move(from: number, to: number) {
    if (readOnly || from === to) return
    change({ ...config, sections: moveItem(sections, from, to) })
    setPosition(topicUnitName(sections[from], from) + '已移至第 ' + (to + 1) + ' 位')
  }

  function updateSection(index: number, patch: JsonObject) {
    if (readOnly) return
    change({ ...config, sections: sections.map((item, pos) => pos === index ? { ...item, ...patch } : item) })
  }

  /** 单选和批量添加共用入口，按单元编码拦截已存在的引用和同批次的重复选择。 */
  function add(units: PublishedResource[]) {
    if (readOnly) return
    const unique = new Map(units.filter(unit => !addedKeys.has(unit.code)).map(unit => [unit.code, unit]))
    if (!unique.size) return
    const usedCodes = new Set(sections.map(item => textValue(item.sectionCode).trim()).filter(Boolean))
    change({ ...config, sections: [...sections, ...Array.from(unique.values(), unit => newTopicSection(unit, usedCodes))] })
    dialog.current?.close()
  }

  return <Card className="topic-unit-list" title="单元配置" actions={!readOnly && <Button primary aria-haspopup="dialog" disabled={!available.length} onClick={() => {
    setChoosing(true)
    setQuery('')
    setPicked([])
    dialog.current?.showModal()
  }}><Plus size={16} aria-hidden="true" />添加单元</Button>}>
    <div className="fields">
      <span className="sr-only" role="status">{position}</span>
      {result.loading && <Loading label="正在读取分析单元和已发布规则" />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {!readOnly && allAdded && <p className="muted" role="status">当前可用的分析单元已全部添加。</p>}
      {!result.loading && !result.error && (!sections.length || !readOnly && !published.length) && <Empty>
        {readOnly ? '暂无分析单元。' : available.length ? '点击「添加单元」，选择已发布的分析单元，主题会一直使用它的最新版本。' : '暂无可添加的分析单元。请先发布分析单元。'}
      </Empty>}
      {sections.length > 0 && <ol className="topic-units" aria-label="已添加的分析单元">
        {sections.map((section, index) => {
          const name = topicUnitName(section, index)
          const code = textValue(section.sectionCode)
          const trimmedCode = code.trim()
          const duplicateCode = trimmedCode !== '' && sectionCodes.indexOf(trimmedCode) !== index
          const patternBad = trimmedCode !== '' && !/^[A-Za-z0-9_-]+$/.test(trimmedCode)
          const codeInvalid = !trimmedCode || duplicateCode || patternBad
          const unit = topicUnitVersion(versions, section)
          const releases = topicUnitReleases(versions, section)
          const latest = releases.find(version => version.status === 'current')
          // 读取版本期间只有主题配置，尚不能断定单元失效。请求失败时由上方错误提示负责重试。
          const versionsReady = !result.loading && !result.error
          return <li className="editor-item topic-unit-preview" key={index} data-drop-target={dropTarget === index && dragging.current !== index}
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
              {name}
            </h3>
              <div className="actions topic-unit-tools">
                {!readOnly && sections.length > 1 && <OrderButtons name={name} index={index} length={sections.length} move={move} />}
                <div className="topic-version-actions">
                  {latest ? <ChainBadges chain={latest.chain} latest={latest.version} /> : versionsReady && <Badge tone="warning">单元不可用</Badge>}
                  {!readOnly && <RemoveButton name={'移除' + name} onClick={() => change({ ...config, sections: sections.filter((_, position) => position !== index) })} />}
                </div>
              </div>
            </div>
            <div className="field-grid">
              <TextInput label="章节展示标题" value={textValue(section.title)} readOnly={readOnly} maxLength={120}
                placeholder={textValue(unit?.config?.name) || textValue(section.sceneCode)}
                onChange={event => updateSection(index, { title: event.target.value })} />
              <TextInput label="章节编码" value={code} readOnly={readOnly} required pattern="[A-Za-z0-9_\-]+"
                aria-invalid={codeInvalid || undefined}
                hint={duplicateCode ? '章节编码在当前主题内重复，请修改。' : patternBad ? '仅限字母、数字、下划线与连字符。' : '已自动生成，一般无需修改。外部系统通过接口只查询这一章节时使用（参数 sectionCode）。'}
                onChange={event => updateSection(index, { sectionCode: event.target.value })} />
            </div>
            <TopicUnitCondition name={name} section={section} parameters={parameters} readOnly={readOnly}
              change={when => updateSection(index, { when })} />
            {latest?.chain?.state === 'stale' && <Guidance tone="warning">单元已更新到 v{latest.version}，算子链路还没有跟上，目前使用 v{latest.chain.unitVersion} 与链路 v{latest.chain.version}。请在该单元重新编排并发布链路。</Guidance>}
            {latest?.chain?.state === 'missing' && <Guidance tone="warning">该单元还没有算子链路，请先在单元中编排并发布链路。</Guidance>}
            {unit && <p className="muted">{unitRuleSummary(unit)}</p>}
            {unit ? <UnitCardDetails unit={unit} base={base} compact={sections.length > 3} /> : versionsReady && <Empty>此单元版本暂无预览。</Empty>}
          </li>
        })}
      </ol>}
    </div>
    {!readOnly && <dialog className="dialog topic-unit-picker" ref={dialog} aria-labelledby={dialogTitle} onClose={() => setChoosing(false)}>
      <DialogHeading id={dialogTitle}>添加单元</DialogHeading>
      {choosing && <div className="topic-picker-body">
        <div className="actions topic-picker-toolbar">
          <SearchInput label="搜索已发布单元" placeholder="按名称或编码搜索" autoFocus value={query} onChange={event => setQuery(event.target.value)} />
          <Button disabled={visible.every(unit => picked.includes(unit.code))}
            onClick={() => setPicked([...new Set([...picked, ...visible.map(unit => unit.code)])])}>全选未添加结果</Button>
          <Button disabled={!picked.length} onClick={() => setPicked([])}>清空选择</Button>
        </div>
        <ul className="topic-picker-results">{visible.map(unit => {
          const name = textValue(unit.config?.name).trim() || '未命名分析单元'
          const key = unit.code
          return <li className="topic-picker-item" key={key}>
            <div className="topic-picker-item-heading">
              <label className="topic-checkbox">
                <input type="checkbox" aria-label={'选择' + name} checked={picked.includes(key)} onChange={event =>
                  setPicked(current => event.target.checked ? [...current, key] : current.filter(item => item !== key))} />
                <strong>{name}</strong>
              </label>
              <div className="actions">
                <Badge>v{unit.version}</Badge>
                <Button aria-label={'添加' + name} onClick={() => add([unit])}>
                  <Plus size={16} aria-hidden="true" />添加
                </Button>
              </div>
            </div>
            <small className="subline"><code>{unit.code}</code></small>
            <UnitCardDetails unit={unit} compact={available.length > 3} />
          </li>
        })}
        {!visible.length && <li className="topic-picker-empty"><Empty>没有匹配的分析单元。这里只显示本主题尚未添加且已发布的单元。</Empty></li>}
        </ul>
      </div>}
      <div className="dialog-actions">
        <Button onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary disabled={!selectedUnits.length} onClick={() => add(selectedUnits)}>
          添加所选单元{selectedUnits.length > 0 ? '（' + selectedUnits.length + '）' : ''}
        </Button>
      </div>
    </dialog>}
  </Card>
}
