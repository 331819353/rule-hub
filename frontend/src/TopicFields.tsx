import { GripVertical, Plus } from 'lucide-react'
import { lazy, Suspense, useContext, useEffect, useId, useRef, useState } from 'react'
import { adminPath, arrayValue, objectValue, textValue, type JsonObject } from './api'
import type { PublishedResource } from './ConfigFields'
import { DesignMarkdown } from './DesignMarkdown'
import { RuleSummary } from './RuleSummary'
import { newTopicSection, topicUnitName, topicUnitReleases, topicUnitVersion, type UnitVersions } from './topicUnits'
import { Badge, Button, Card, Empty, ErrorNotice, FormValidityContext, Loading, OrderButtons, RemoveButton, SearchInput, Select, TextArea, TextInput } from './ui'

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

export function TopicOverview({ config, change, readOnly, canEdit, path, code, setCode, isNew }: EditProps & {
  canEdit: boolean; path: string; code: string; setCode: (code: string) => void; isNew: boolean
}) {
  const attachments = arrayValue<Attachment>(config.designAttachments)
  const mode = textValue(config.executionMode)
  const optional = mode === 'deep' || mode === 'synthesis'

  return <div className="fields">
    <div className="topic-overview-fields">
      <div className="field-grid">
        <TextInput label={isNew ? '编码（选填）' : '编码'} value={code} readOnly={readOnly || !isNew}
          pattern="[a-zA-Z0-9_\-]+" autoComplete="off"
          placeholder={isNew ? '留空自动生成，如 appliance_ops_monthly' : undefined}
          hint={isNew ? '将作为对外结论接口 URL 中的主题标识（/api/v1/topics/{编码}/conclusions），创建后不可更改。' : undefined}
          onChange={event => setCode(event.target.value)} />
        <TextInput label="名称" value={textValue(config.name)} readOnly={readOnly} required maxLength={120}
          onChange={event => change({ ...config, name: event.target.value })} />
      </div>
      <div className="field-grid">
        <Select label="结论生成方式" value={mode} disabled={readOnly} onChange={e => {
          const executionMode = e.target.value
          change({ ...config, executionMode, executionBudget: ['deep','synthesis'].includes(executionMode) ? (config.executionBudget || 48000) : 0 })
        }}>
          {!mode && <option value="" disabled>原有版本 · 选择方式后迁移</option>}
          <option value="direct">直接组装 · 不调用模型</option>
          <option value="template">固定模板 · 汇总业务提示</option>
          <option value="synthesis">智慧综合 · 最多一次</option>
          <option value="deep">深度分析 · 独立复核，最多三次</option>
        </Select>
        {optional && <TextInput label="单次请求总令牌上限" type="number" min={mode === 'deep' ? 3072 : 1024} max={300000}
          value={String(config.executionBudget ?? 48000)} required readOnly={readOnly}
          onChange={e => change({ ...config, executionBudget: Number(e.target.value) })} />}
        {optional && <TextInput label="美元上限（选填）" type="number" min={0} step="any" readOnly={readOnly}
          value={String(config.executionUSD || '')} placeholder="需配置模型单价" onChange={e => change({ ...config, executionUSD: Number(e.target.value) })} />}
      </div>
      {mode && <p className="muted">发布时固定各章节的已验证规则版本。{optional ? '模型只能选取已核验的重点，证据或预算不足时使用固定模板。' : '只按已批准的业务口径生成报告。'}</p>}
      <TextArea label="描述" value={textValue(config.description)} readOnly={readOnly} rows={2}
        onChange={event => change({ ...config, description: event.target.value })} />
    </div>
    <DesignMarkdown value={textValue(config.designMarkdown)} readOnly={readOnly} canEdit={canEdit}
      hint={mode ? (optional ? '可指定关注的对象或指标，前 1000 个字作为综合重点。模型只能选择已核对事实，附件仅用于审核和版本追溯。' : '固定模式按章节顺序和已核对的规则展示。设计说明及附件供审核与版本追溯。') : '填写业务关注点、指标和判断方式。'}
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

function UnitCardContent({ unit, heading: Heading = 'h4' }: {
  unit: PublishedResource; heading?: 'h3' | 'h4'
}) {
  const id = useId()
  if (unit.kind === 'scenes') {
    const datasets = arrayValue<JsonObject>(unit.config?.datasets)
    const description = textValue(unit.config?.description).trim()
    return <div className="topic-unit-content">
      <section aria-labelledby={id + '-scene'}>
        <Heading id={id + '-scene'}>数据单元概览</Heading>
        <p className="muted">{description || `包含 ${datasets.length || 1} 个数据集，编制主题时仅展示各数据集的授权记录数。`}</p>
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

function UnitCardDetails({ unit, compact }: { unit: PublishedResource; compact: boolean }) {
  const [open, setOpen] = useState(false)
  if (!compact) return <UnitCardContent unit={unit} />
  return <details className="topic-unit-details" onToggle={event => setOpen(event.currentTarget.open)}>
    <summary>{unit.kind === 'scenes' ? '查看单元说明' : '查看规则摘要'}</summary>
    {open && <UnitCardContent unit={unit} />}
  </details>
}

function pickerUnitKey(unit: PublishedResource) {
  return unit.kind + ':' + unit.code
}

export function TopicUnitConfiguration({ config, change, readOnly, result }: EditProps & {
  result: UnitVersions
  base?: string
}) {
  const versions = result.data ?? []
  const available = versions.filter(version => (version.kind === 'rule-configurations' || version.kind === 'scenes') && version.status === 'current')
    .sort((a, b) => {
      if (a.kind !== b.kind) return a.kind === 'rule-configurations' ? -1 : 1
      return textValue(a.config?.name).localeCompare(textValue(b.config?.name), 'zh-CN', { numeric: true })
    })
  const sections = arrayValue<JsonObject>(config.sections)
  const [position, setPosition] = useState('')
  const [dropTarget, setDropTarget] = useState<number | null>(null)
  const [choosing, setChoosing] = useState(false)
  const [picked, setPicked] = useState<string[]>([])
  const [query, setQuery] = useState('')
  const [kindFilter, setKindFilter] = useState<'all' | 'rule-configurations' | 'scenes'>('all')
  const reportValidity = useContext(FormValidityContext)
  const validityId = useId()

  const sectionCodes = sections.map(section => textValue(section.sectionCode).trim())
  const invalidSectionCode = sections.some((_, idx) => {
    const c = sectionCodes[idx]
    return !c || !/^[A-Za-z0-9_-]+$/.test(c) || sectionCodes.indexOf(c) !== idx
  })
  useEffect(() => {
    reportValidity(validityId, invalidSectionCode)
    return () => reportValidity(validityId, false)
  }, [invalidSectionCode, reportValidity, validityId])

  const addedKeys = new Set(sections.map(section => (section.ruleConfiguration ? 'rule-configurations:' : 'scenes:') + textValue(section.sceneCode)))
  const visible = available.filter(unit =>
    (kindFilter === 'all' || unit.kind === kindFilter) &&
    (textValue(unit.config?.name) + ' ' + unit.code).toLowerCase().includes(query.trim().toLowerCase()),
  )
  const unaddedVisible = visible.filter(unit => !addedKeys.has(pickerUnitKey(unit)))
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

  function add(units: PublishedResource[]) {
    if (readOnly || !units.length) return
    const usedCodes = new Set(sections.map(item => textValue(item.sectionCode).trim()).filter(Boolean))
    change({ ...config, sections: [...sections, ...units.map(u => newTopicSection(u, usedCodes))] })
    dialog.current?.close()
  }

  return <Card title="单元配置" actions={!readOnly && <Button aria-haspopup="dialog" disabled={!available.length} onClick={() => {
    setChoosing(true)
    setQuery('')
    setKindFilter('all')
    setPicked([])
    dialog.current?.showModal()
  }}><Plus size={16} aria-hidden="true" />添加单元</Button>}>
    <div className="fields">
      <span className="sr-only" role="status">{position}</span>
      {result.loading && <Loading label="正在读取已发布的规则配置与分析单元" />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {sections.length === 0 && !result.loading && !result.error && <Empty>
        {readOnly ? '暂无分析单元。' : available.length ? '点击右上角「添加单元」，选择已发布的规则配置或分析单元编排到主题中。' : '发布规则配置或分析单元后可添加到主题。'}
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
          const selectedVersion = section.followCurrent ? 'current'
            : section.sceneVersion === 0 ? String(latest?.version ?? '') : String(section.sceneVersion ?? '')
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
              {name}{' '}
              <Badge tone={section.ruleConfiguration ? 'primary' : 'neutral'}>{section.ruleConfiguration ? '规则配置' : '分析单元'}</Badge>
            </h3>
              <div className="actions topic-unit-tools">
                {!readOnly && sections.length > 1 && <OrderButtons name={name} index={index} length={sections.length} move={move} />}
                <div className="topic-version-actions">
                  {readOnly || releases.length === 0
                    ? <Badge>{unit ? (section.followCurrent ? '跟随当前发布版本 · ' : '') + 'v' + unit.version : '版本不可用'}</Badge>
                    : <select aria-label={name + '的引用版本'} value={selectedVersion} onChange={event => {
                      const followCurrent = event.target.value === 'current'
                      const sceneVersion = followCurrent ? 0 : Number(event.target.value)
                      updateSection(index, { sceneVersion, followCurrent: followCurrent || undefined })
                    }}>
                      <option value="current" disabled={!latest}>
                        跟随当前发布版本{latest ? ' · v' + latest.version : '（不可用）'}
                      </option>
                      {!unit && selectedVersion !== 'current' && <option value={selectedVersion} disabled>{selectedVersion ? 'v' + selectedVersion + '（已不可用）' : '请选择版本'}</option>}
                      {releases.map(release => <option key={release.version} value={release.version}>指定 v{release.version}</option>)}
                    </select>}
                  {!readOnly && <RemoveButton name={'移除' + name} onClick={() => change({ ...config, sections: sections.filter((_, position) => position !== index) })} />}
                </div>
              </div>
            </div>
            <div className="field-grid">
              <TextInput label="章节展示标题" value={textValue(section.title)} readOnly={readOnly} maxLength={120}
                placeholder={textValue(unit?.config?.name) || textValue(section.sceneCode)}
                onChange={event => updateSection(index, { title: event.target.value })} />
              <TextInput label="章节编码（sectionCode）" value={code} readOnly={readOnly} required pattern="[A-Za-z0-9_\-]+"
                aria-invalid={codeInvalid || undefined}
                hint={duplicateCode ? '章节编码在当前主题内重复，请修改。' : patternBad ? '仅限字母、数字、下划线与连字符。' : '外部接口按 sectionCode 指定单章节查询时使用。'}
                onChange={event => updateSection(index, { sectionCode: event.target.value })} />
            </div>
            {unit ? <UnitCardDetails unit={unit} compact={sections.length > 3} /> : <Empty>此单元版本暂无预览。</Empty>}
          </li>
        })}
      </ol>}
    </div>
    {!readOnly && <dialog className="dialog topic-unit-picker" ref={dialog} aria-labelledby={dialogTitle} onClose={() => setChoosing(false)}>
      <h2 id={dialogTitle}>添加单元</h2>
      {choosing && <div className="topic-picker-body">
        <div className="actions topic-picker-toolbar">
          <SearchInput label="搜索已发布单元" placeholder="按名称或编码搜索" autoFocus value={query} onChange={event => setQuery(event.target.value)} />
          <Select label="单元类型" value={kindFilter} onChange={event => setKindFilter(event.target.value as 'all' | 'rule-configurations' | 'scenes')}>
            <option value="all">全部已发布（{available.length}）</option>
            <option value="rule-configurations">已发布规则配置</option>
            <option value="scenes">已发布纯分析单元</option>
          </Select>
          <Button disabled={!unaddedVisible.length || unaddedVisible.every(unit => picked.includes(pickerUnitKey(unit)))}
            onClick={() => setPicked([...new Set([...picked, ...unaddedVisible.map(pickerUnitKey)])])}>全选未添加结果</Button>
          <Button disabled={!picked.length} onClick={() => setPicked([])}>清空选择</Button>
        </div>
        <ul className="topic-picker-results">{visible.map(unit => {
          const name = textValue(unit.config?.name).trim() || '未命名分析单元'
          const key = pickerUnitKey(unit)
          const alreadyAdded = addedKeys.has(key)
          return <li className="topic-picker-item" key={key}>
            <div className="topic-picker-item-heading">
              <label className="topic-checkbox">
                <input type="checkbox" aria-label={'选择' + name} checked={picked.includes(key)} onChange={event =>
                  setPicked(current => event.target.checked ? [...current, key] : current.filter(item => item !== key))} />
                <strong>{name}</strong>
              </label>
              <div className="actions">
                <Badge tone={unit.kind === 'rule-configurations' ? 'primary' : 'neutral'}>{unit.kind === 'rule-configurations' ? '规则配置' : '分析单元'}</Badge>
                <Badge>v{unit.version}</Badge>
                {alreadyAdded && <Badge tone="warning">已添加</Badge>}
                <Button aria-label={(alreadyAdded ? '再次添加' : '添加') + name} onClick={() => add([unit])}>
                  <Plus size={16} aria-hidden="true" />{alreadyAdded ? '再次添加' : '添加'}
                </Button>
              </div>
            </div>
            <small className="subline"><code>{unit.code}</code></small>
            <UnitCardDetails unit={unit} compact={available.length > 3} />
          </li>
        })}
        {!visible.length && <li className="topic-picker-empty"><Empty>没有匹配的已发布单元。</Empty></li>}
        </ul>
      </div>}
      <div className="dialog-actions">
        <Button onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary disabled={!picked.length} onClick={() => add(picked.flatMap(key => {
          const unit = available.find(option => pickerUnitKey(option) === key)
          return unit ? [unit] : []
        }))}>
          添加所选单元{picked.length > 0 ? '（' + picked.length + '）' : ''}
        </Button>
      </div>
    </dialog>}
  </Card>
}
