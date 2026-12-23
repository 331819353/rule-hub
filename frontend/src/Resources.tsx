import { CircleAlert, CircleCheck, Copy, ClipboardList, LoaderCircle, PencilLine, Eye, FileClock, FilePlus2, GitBranch, GitCommitHorizontal, Layers3, Network, Rocket, Save, Trash2, Workflow } from 'lucide-react'
import { useCallback, useEffect, useEffectEvent, useMemo, useRef, useState } from 'react'
import { APIError, admin, arrayValue, collect, formatTime, getTables, objectValue, permitted, recordPath, resources, textValue, withBase, type ChainState, type Issue, type JsonObject, type Resource, type ResourceType, type Version } from './api'
import { OverviewFields, ServiceFields, published, type PublishedResource } from './ConfigFields'
import { TopicOverview, TopicUnitConfiguration } from './TopicFields'
import { ChainBadges, OperatorChains } from './OperatorChains'
import { topicDraftSearchConfig } from './topicPreviewSearch'
import { StructuredRules } from './StructuredRules'
import { SceneDatasets, repairSceneDatasetBindings, sceneDatasets } from './SceneFields'
import { SceneParameters } from './SceneParameters'
import { loadParameterAssets } from './parameterAssetConfig'
import { ParameterManagerDialog } from './ParameterAssets'
import { EditorViewSwitch, EffectPreviewLayout, useEditorView } from './EffectPreviewLayout'
import { MoreActions } from './MoreActions'
import { TopicEffectPreview } from './EffectResult'
import { PreviewProcessingNotice, withPreviewConnectionRecovery } from './previewProcessing'
import { SceneDataPreview, type PreviewSettings } from './Preview'
import { topicUnitVersion } from './topicUnits'
import { previewHelp, RuleConfigurationFlow, type RuleSave, type UnitPreviewView } from './RuleConfigurationFlow'
import { VersionSwitch } from './VersionSwitch'
import { OwnerTransfer } from './WorkspaceAdmin'
import { DialogHeading, Tabs } from './ui'
import { ManagementMetrics } from './ManagementMetrics'
import { Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, FormValidityContext, Guidance, InfoPairs, IssueList, JsonView, Loading, PageHead, SearchInput, Select, Status, Success, TableScroll, TextArea, TextInput, useLoad } from './ui'

type Navigation = {
  link: (href: string, label: string) => React.ReactNode
  navigate: (href: string, options?: { replace?: boolean; force?: boolean; stay?: boolean }) => void
}

type ListProps = Navigation & {
  type: ResourceType
  base: string
  root: string
  capabilities: string[]
  csrf: string
}

const descriptions: Record<ResourceType, string> = {
  scenes: '管理分析单元的基本信息、数据范围、统一参数和规则。',
  topics: '编排已发布的分析单元并预览整体效果。',
  'conclusion-services': '使用 DeerFlow 智能体、技能和已校验的证据生成分析结论。',
}

export function resourceHref(root: string, type: ResourceType, code?: string) {
  const group = type === 'scenes' ? '/scenes'
    : type === 'topics' ? '/topics' : '/services/' + type
  return root + group + (code ? '/' + encodeURIComponent(code) : '')
}

export function ResourceList({ type, base, root, capabilities, csrf, link, navigate }: ListProps) {
  const metadata = resources[type]
  const ItemIcon = type === 'topics' ? Network : type.includes('services') ? Workflow : Layers3
  const isScene = type === 'scenes'
  const [filter, setFilter] = useState('')
  const [tags, setTags] = useState('')
  const [sceneQuery, setSceneQuery] = useState('')
  const [feedback, setFeedback] = useState('')
  const query = new URLSearchParams()
  if (filter.trim()) query.set('q', filter.trim())
  for (const tag of new Set(tags.split(/[,，]/).map(tag => tag.trim()).filter(Boolean))) query.append('tag', tag)
  const pendingQuery = query.toString()
  useEffect(() => {
    if (!isScene) return
    const timer = window.setTimeout(() => setSceneQuery(pendingQuery), 250)
    return () => window.clearTimeout(timer)
  }, [isScene, pendingQuery])
  const [duplicatingCode, setDuplicatingCode] = useState('')
  const [listError, setListError] = useState<unknown>()
  const path = '/catalog/' + type + (isScene && sceneQuery ? '?' + sceneQuery : '')
  const result = useLoad(signal => collect<Resource>(path, signal), path)
  const canDelete = (item: Resource) => permitted(item.capabilities ?? capabilities, metadata.capability + '.delete')
  const canCreate = permitted(capabilities, metadata.capability + '.create')
  const showActions = canCreate || Boolean(result.data?.some(canDelete))
  const trimmed = filter.trim().toLowerCase()
  const filtered = isScene ? !!sceneQuery : !!trimmed
  const items = isScene ? result.data : result.data?.filter(item => [item.name || textValue(item.config?.name), item.code].some(value => value.toLowerCase().includes(trimmed)))
  const href = resourceHref(root, type)
  const newButton = () => <Button primary onClick={() => navigate(href + '/new')}>
    <FilePlus2 size={17} aria-hidden="true" />新建{metadata.label}
  </Button>

  async function duplicateRow(item: Resource) {
    if (duplicatingCode) return
    const itemBase = item.scope ? recordPath(item.scope) : base
    const itemRoot = item.scope ? recordPath(item.scope) : root
    const itemPath = itemBase + '/' + type + '/' + encodeURIComponent(item.code)
    setDuplicatingCode(item.code)
    setListError(undefined)
    setFeedback('')
    try {
      const full = item.config && Object.keys(item.config).length > 1 ? item : await admin<Resource>(itemPath)
      const sourceConfig = full.config ?? {}
      const rawTitle = full.name || textValue(sourceConfig.name) || item.code
      const copyTitle = Array.from(rawTitle.trim()).slice(0, 113).join('') + ' · 副本'
      const bodyConfig = { ...sourceConfig, name: copyTitle }
      const created = await admin<Resource>(itemBase + '/' + type, { method: 'POST', csrf, body: { config: bodyConfig } })
      navigate(resourceHref(itemRoot, type, created.code))
    } catch (problem) {
      setListError(problem)
    } finally {
      setDuplicatingCode('')
    }
  }

  return <>
    <PageHead title={metadata.label} help={descriptions[type]} actions={canCreate && newButton()} />
    <div className="card-stack">
      <section className="management-overview" aria-label="发布状态">
        <h2>发布状态</h2>
        {result.loading ? <Loading shape="metrics"/> : <ManagementMetrics label="发布状态" metrics={[
          { label: metadata.label + '总数', value: result.data?.length, icon: ItemIcon, tint: 'blue' },
          { label: '已发布', value: result.data?.filter(item => item.currentVersion).length, icon: Rocket, tint: 'mint' },
          { label: '待首次发布', value: result.data?.filter(item => !item.currentVersion).length, icon: FileClock, tint: 'violet' },
        ]} />}
      </section>
      <Card icon={ClipboardList} title={metadata.label + '列表'} actions={
        <>
          <SearchInput label={'搜索' + metadata.label} placeholder={isScene ? '搜索名称、编码或说明' : '按名称或编码查找'} value={filter}
            onChange={event => { setFilter(event.target.value); setFeedback('') }} />
          {type === 'scenes' && <SearchInput label="按标签筛选" placeholder="标签筛选，逗号分隔" value={tags}
            onChange={event => { setTags(event.target.value); setFeedback('') }} />}
        </>
      }>
        {result.loading && <Loading shape="table" />}
        <ErrorNotice error={listError ?? result.error} retry={result.error ? result.reload : undefined} />
        {feedback && <Success>{feedback}</Success>}
        {items && (items.length ? <TableScroll label={metadata.label + '列表'}><table className="management-list-table resource-list-table">
          <thead><tr><th scope="col">名称</th><th scope="col">状态</th><th scope="col" className="numeric">草稿修订</th><th scope="col" className="numeric">当前版本</th>{showActions && <th scope="col">操作</th>}</tr></thead>
          <tbody>{items.map(item => {
            return <tr key={(item.scope ?? base) + '/' + item.code}>
              <th scope="row" className="management-description"><div className="item-name"><span className="item-icon"><ItemIcon size={17} aria-hidden="true" /></span><div className={isScene ? 'scene-list-description' : undefined}>
                {link(resourceHref(item.scope ? recordPath(item.scope) : root, type, item.code), item.name || textValue(item.config?.name) || (isScene ? '未命名分析单元' : item.code))}
                <small className="subline"><code>{item.code}</code></small>
                {isScene && <>
                  {(item.description || textValue(item.config?.description)) && <small className="subline">{item.description || textValue(item.config?.description)}</small>}
                  {!!item.tags?.length && <div className="field-legend">{item.tags.map(tag => <Badge key={tag}>{tag}</Badge>)}</div>}
                </>}
              </div></div></th>
              <td data-label="状态"><Status status={item.status || (item.currentVersion ? 'published' : 'draft')} /></td>
              <td data-label="草稿修订" className="numeric">{item.draftRevision}</td><td data-label="当前版本" className="numeric">{item.currentVersion ? 'v' + item.currentVersion : '—'}</td>
              {showActions && <td className="row-actions"><div className="actions management-table-actions">
                {canCreate && type !== 'conclusion-services' && <Button className="compact-button" busy={duplicatingCode === item.code} disabled={!!duplicatingCode}
                  onClick={() => void duplicateRow(item)}><Copy size={16} aria-hidden="true" />复制</Button>}
                {canDelete(item) && <ResourceDelete type={type} item={item} compact
                  path={(item.scope ? recordPath(item.scope) : base) + '/' + type + '/' + encodeURIComponent(item.code)} csrf={csrf}
                  onDelete={() => { setFeedback('已删除「' + (item.name || textValue(item.config?.name) || item.code) + '」。'); result.reload() }} />}
              </div></td>}
            </tr>
          })}</tbody>
        </table></TableScroll> : <Empty kind={filtered ? 'filter' : 'empty'} action={!filtered && canCreate && newButton()}>{filtered ? '没有符合筛选条件的记录。' : '还没有已创建的' + metadata.label + '。'}</Empty>)}
      </Card>
    </div>
  </>
}

type EditorProps = ListProps & {
  routeCode: string
  tab: string
  setDirty: (dirty: boolean) => void
  initialPreview?: PreviewSettings
  carryPreview: (path: string, settings: PreviewSettings) => void
  /** 自动保存创建对象后、切换到正式地址前调用，使编辑器在新地址下继续使用而不重新挂载。 */
  onCreated: (code: string) => void
}

function ResourceDelete({ type, item, path, csrf, compact, disabled, dirty, onDelete }: {
  type: ResourceType; item: Resource; path: string; csrf: string; compact?: boolean; disabled?: boolean; dirty?: boolean; onDelete: () => void
}) {
  const label = resources[type].label
  const title = item.name || textValue(item.config?.name) || (type === 'scenes' ? '未命名分析单元' : item.code)
  return <ConfirmAction title={'删除' + label} confirmLabel="确认删除" pendingLabel="正在删除…" danger compact={compact} disabled={disabled}
    label={compact ? '删除' + label + ' ' + title + '（' + item.code + '）' : undefined}
    description={'删除「' + title + '」后，它将从管理列表移除。' + (dirty ? '当前未保存的改动也会丢失。' : '')}
    action={async () => { await admin(path, { method: 'DELETE', csrf }); onDelete() }}>
    <Trash2 size={16} />{compact ? '删除' : '删除' + label}
  </ConfirmAction>
}

function startingConfig(type: ResourceType): JsonObject {
  const shared = { name: '', description: '' }
  switch (type) {
    case 'scenes': return {
      ...shared, tags: [], analysisMarkdown: '', datasets: [], agentLogicRules: [], agentStyleRules: [],
    }
    case 'topics': return { ...shared, executionMode: 'deep', designMarkdown: '', designAttachments: [], sections: [] }
    case 'conclusion-services': return { ...shared, topicCode: '', topicVersion: 0, sections: [], parameters: [] }
  }
}

type EditorTab = readonly [id: string, name: string]

// 分析单元的页签：规则配置在单元内完成，润色、预览后随单元一起发布。
const sceneTabs: readonly EditorTab[] = [['overview', '基本信息'], ['scope', '数据范围'], ['parameters', '统一参数'], ['rules', '规则配置']]

/** 旧链接中的规则页签（logic、style、workflow）统一打开分析单元的规则配置页签。 */
export function sceneTabAlias(tab: string) {
  return tab === 'logic' || tab === 'style' || tab === 'workflow' ? 'rules' : tab
}

/**
 * 规则草稿在表单中的取值：逻辑、样式规则草稿与（可选）润色结果。
 * 用于判断草稿是否改动，以及“只有润色结果变化”这种可随发布一并保存的情况。
 */
export function ruleDraftValues(config?: JsonObject, includeOptimization = true) {
  const values: JsonObject = { agentLogicRules: config?.agentLogicRules, agentStyleRules: config?.agentStyleRules }
  if (includeOptimization) values.ruleOptimization = config?.ruleOptimization
  return values
}

function useReleaseRefresh(base: string, active: boolean, refresh: () => void) {
  const refreshRef = useRef(refresh)
  refreshRef.current = refresh
  useEffect(() => {
    if (!active) return
    const controller = new AbortController()
    let revision: number | undefined
    let checking = false
    async function check() {
      if (checking || document.visibilityState === 'hidden') return
      checking = true
      try {
        const next = await admin<{ revision: number }>(base + '/release-state', { signal: controller.signal })
        if (!controller.signal.aborted && revision !== undefined && revision !== next.revision) refreshRef.current()
        revision = next.revision
      } catch {
        // The next focus or interval retries a temporary connection failure.
      } finally {
        checking = false
      }
    }
    void check()
    const timer = window.setInterval(check, 15000)
    window.addEventListener('focus', check)
    document.addEventListener('visibilitychange', check)
    return () => {
      controller.abort()
      window.clearInterval(timer)
      window.removeEventListener('focus', check)
      document.removeEventListener('visibilitychange', check)
    }
  }, [active, base])
}

/** 据以发布的效果预览。ready 为假时 reason 说明需要先做什么；notes 只作提示，不影响发布。 */
type PreviewRelease = { ready: boolean; reason?: string; generatedAt?: string; title?: string; outputs?: { name: string; rows: number; steps: number }[]; notes?: string[] }
type Validation = { units?: Record<string, ChainState>; preview?: PreviewRelease; issues?: Issue[]; dependencies?: JsonObject[] | JsonObject }
type PublishAttempt = { key: string; body: { draftRevision: number; expectedCurrentVersion: number | null; changeNote: string } }

export function ResourceEditor(props: EditorProps) {
  const exists = props.routeCode !== 'new'
  const path = props.base + '/' + props.type + (exists ? '/' + encodeURIComponent(props.routeCode) : '')
  const result = useLoad(signal => exists ? admin<Resource>(path, { signal }) : Promise.resolve({
    code: '', currentVersion: null, draftRevision: 0, config: startingConfig(props.type),
  }), path)
  // 自动保存刚创建的对象：地址已换成正式编码，继续使用现有表单，不等待重新读取。
  const [created, setCreated] = useState<Resource>()
  const initial = created?.code === props.routeCode ? created : result.data
  const label = resources[props.type].label
  if (!initial) return <>
    <PageHead title={!exists ? '新建' + label : label}
      breadcrumb={props.link(resourceHref(props.root, props.type), label + '列表')} />
    {result.loading && <Loading shape="detail" />}
    <ErrorNotice error={result.error} retry={result.reload} />
  </>
  return <EditorBody {...props} initial={initial} path={path} exists={exists}
    onAutoCreated={resource => { setCreated(resource); props.onCreated(resource.code) }} />
}

/**
 * 标题旁的保存状态图标：编辑中（笔形图标呼吸闪烁）、保存中（旋转）、已保存（对勾弹出）、保存失败（警示）。
 * 以 role=status 播报状态文字，图标仅作示意。
 */
function SaveIndicator({ state }: { state: 'editing' | 'saving' | 'saved' | 'error' }) {
  const [Icon, label] = state === 'editing' ? [PencilLine, '编辑中'] : state === 'saving' ? [LoaderCircle, '保存中']
    : state === 'error' ? [CircleAlert, '保存失败'] : [CircleCheck, '已保存']
  return <span className="save-indicator" data-state={state} role="status" aria-label={label}>
    <Icon key={state} size={16} aria-hidden="true" /><span aria-hidden="true">{label}</span>
  </span>
}

/** 发布窗口中的效果预览摘要：预览时间、结论标题与将发布的加工结果；不能发布时说明原因。 */
function PreviewReleaseSummary({ value }: { value: PreviewRelease }) {
  return <section className="preview-release" aria-label="效果预览">
    {!value.ready && <Guidance tone="warning"><p role="status">{value.reason}</p></Guidance>}
    {value.generatedAt && <p className="muted">最近一次效果预览生成于 {formatTime(value.generatedAt)}{value.title && `：${value.title}`}</p>}
    {value.ready && !!value.outputs?.length && <ul className="rule-flow-notes">{value.outputs.map((output, index) =>
      <li key={index}>{output.name} · {output.steps} 步加工 · 预览 {output.rows} 行</li>)}</ul>}
    {value.ready && !!value.notes?.length && <Guidance>预览结论有未通过的核对项，仅供参考，不影响发布：{value.notes.join('；')}</Guidance>}
  </section>
}

function EditorBody({ type, initial, path, exists, base, root, tab, csrf, capabilities, setDirty, link, navigate, initialPreview, carryPreview, onAutoCreated }: EditorProps & {
  initial: Resource; path: string; exists: boolean; onAutoCreated: (resource: Resource) => void
}) {
  const [saved, setSaved] = useState(initial)
  // savedRef 总是指向最新保存结果：自动保存进行中点击保存或润色时，等它完成后要用新的草稿修订继续。
  const savedRef = useRef(saved)
  savedRef.current = saved
  const [formConfig, setConfig] = useState(initial.config ?? startingConfig(type))
  // 自动保存：表单有改动后每 3 秒保存一次，不锁定表单；状态显示在标题旁。
  const [autoSave, setAutoSave] = useState<{ state: 'saving' | 'saved' | 'error'; failedKey?: string; error?: unknown }>()
  const autoSaving = useRef<Promise<unknown> | undefined>(undefined)
  const autoSaveAbort = useRef<AbortController | undefined>(undefined)
  const [code, setCode] = useState(initial.code)
  const [codeFocused, setCodeFocused] = useState(false)
  const [previewEditorId] = useState(() => type === 'topics' && !exists ? crypto.randomUUID() : undefined)
  const [previewSettings, setPreviewSettings] = useState<PreviewSettings>(initialPreview ?? { values: {}, limit: 100 })
  // 分析单元共用一个预览面板，内容随页签变化：基本信息与规则配置看加工结果（结论、数据、图形卡片，由规则配置流程挂入），
  // 数据范围与统一参数只看所选数据集的数据预览。
  const [unitPreviewView, setUnitPreviewView] = useState<UnitPreviewView>('conclusion')
  const [rulePreviewTarget, setRulePreviewTarget] = useState<HTMLDivElement | null>(null)
  const [rulePreviewActions, setRulePreviewActions] = useState<HTMLDivElement | null>(null)
  const [rulePreviewStale, setRulePreviewStale] = useState(false)
  // 编辑默认占满内容区，需要时再切到并排或预览。
  const tabBar = useRef<HTMLDivElement>(null)
  const editorView = useEditorView(tabBar)
  const [errors, setErrors] = useState<Set<string>>(new Set())
  const [busy, setBusy] = useState('')
  const [error, setError] = useState<unknown>()
  // 刚发布成功时在提示中给出下一步入口。
  const [justPublished, setJustPublished] = useState(false)
  const [feedback, setFeedback] = useState('')
  const [latest, setLatest] = useState<Resource>()
  const [validation, setValidation] = useState<Validation>()
  const [publishError, setPublishError] = useState<unknown>()
  const publishing = useRef(false)
  const validationRequest = useRef<AbortController | null>(null)
  const [changeNote, setChangeNote] = useState('')
  // 编排完成后自动补发的链路版本号，变化时「链路版本」重新读取状态。
  const [followedChain, setFollowedChain] = useState(0)
  // 已点击发布、正在等最后一次自动保存完成。
  const [publishPending, setPublishPending] = useState(false)
  const attempt = useRef<PublishAttempt | undefined>(undefined)
  const publishDialog = useRef<HTMLDialogElement>(null)
  const previewVersions = useLoad(signal => exists ? withPreviewConnectionRecovery(() => loadVersions(path, signal), signal) : Promise.resolve([]), path + '/versions')
  const tables = useLoad(signal => type === 'scenes' ? getTables(base, signal) : Promise.resolve([]), base + '/editor-tables/' + type)
  const usesParameterAssets = type === 'scenes' || type === 'topics'
  const parameterAssets = useLoad(signal => usesParameterAssets ? withPreviewConnectionRecovery(() => loadParameterAssets(base, signal), signal) : Promise.resolve([]),
    base + '/editor-parameter-assets/' + usesParameterAssets)
  const resourceCapabilities = saved.capabilities ?? capabilities
  const capability = resources[type].capability
  const canEdit = permitted(resourceCapabilities, capability + (exists ? '.edit' : '.create'))
  // 修复仅作用于可编辑的单元表单。保留服务端草稿供差异比较，预览立即用修复后的配置，保存时才写回。
  const config = useMemo(() => type === 'scenes' && canEdit ? repairSceneDatasetBindings(formConfig) : formConfig,
    [type, canEdit, formConfig])
  const canPreview = (type === 'scenes' || type === 'topics') && (permitted(resourceCapabilities, capability + '.preview') || !exists && canEdit)
  const canPublish = exists && permitted(resourceCapabilities, capability + '.publish')
  const canDelete = exists && permitted(resourceCapabilities, capability + '.delete')
  const isService = type === 'conclusion-services'
  const isScene = type === 'scenes'
  const isTopic = type === 'topics'
  // 打开时已存在的主题才需要补齐历史引用；新建主题自动保存后沿用已读取的列表，单元卡片不会闪回加载状态。
  const [storedTopicPath] = useState(exists ? path : '')
  const unitVersions = useLoad(signal => isTopic ? Promise.all([
    // 已有引用补齐历史记录。同一版本以资源列表为准，保留单元的停用状态。
    storedTopicPath ? collect<PublishedResource>(storedTopicPath + '/unit-versions', signal) : Promise.resolve([]),
    published(base, 'scenes', signal),
  ]).then(groups => [...new Map(groups.flat().map(version => [version.kind + '/' + version.code + '/' + version.version, version])).values()])
    : Promise.resolve([]), (storedTopicPath || base + '/topics/new') + '/unit-versions/' + isTopic)
  // 新表单以初始值为基线。浏览页签不产生改动，自定义编码也属于需要保护的输入。
  const dirty = code !== saved.code || errors.size > 0 || JSON.stringify(config) !== JSON.stringify(saved.config)
  const href = resourceHref(root, type)
  const editorTabs: readonly EditorTab[] = isScene ? sceneTabs
    : isTopic ? [['overview', '基本信息'], ['sections', '单元配置']]
    : [['overview', '基本信息'], ['bindings', '服务绑定']]
  const utilityTabs: EditorTab[] = []
  if (exists && isService) utilityTabs.push(['versions', '版本历史'])
  const tabs = [...editorTabs, ...utilityTabs]
  const selectedTab = tabs.some(([id]) => id === tab) ? tab : editorTabs[0][0]
  // 保存期间可能切换页签，自动创建后更换地址时要停留在当前页签。
  const selectedTabRef = useRef(selectedTab)
  selectedTabRef.current = selectedTab
  const breadcrumbLabel = resources[type].label + '列表'
  const configuringUnits = isTopic && selectedTab === 'sections'
  const showsResult = selectedTab === 'overview' || selectedTab === 'rules'
  // 未保存的改动在打开发布窗口前先自动保存，不要求用户等待；表单有错误、草稿冲突或待确认的清理时不能发布。
  const publishable = canPublish && errors.size === 0 && !latest && config === formConfig
  const canConfirmPublish = publishable && !dirty && !!validation
  const submitting = busy === 'publish'
  useEffect(() => () => validationRequest.current?.abort(), [])
  useReleaseRefresh(base, isTopic, () => unitVersions.reload())

  const loadFieldValues = useCallback(async (tableId: string, fieldId: string, signal: AbortSignal) => {
    const query = new URLSearchParams({ fieldId })
    const result = await admin<{ values: unknown[] }>(base + '/result-tables/' + encodeURIComponent(tableId) + '/values?' + query, { signal })
    return result.values
  }, [base])

  const reportValidity = useCallback((id: string, invalid: boolean) => {
    setErrors(current => {
      if (current.has(id) === invalid) return current
      const next = new Set(current)
      if (invalid) next.add(id)
      else next.delete(id)
      return next
    })
  }, [])

  useEffect(() => {
    setDirty(dirty)
    return () => setDirty(false)
  }, [dirty, setDirty])

  function begin(next: string) {
    setBusy(next)
    setError(undefined)
    setFeedback('')
  }

  /**
   * 写入保存结果。keepEdits 为保存开始时的表单：自动保存期间用户继续编辑时保留新的编辑，
   * 只有表单仍是保存时那一份才换成服务端返回的配置。
   */
  function updateResource(next: Resource, keepEdits?: JsonObject) {
    savedRef.current = next
    setSaved(next)
    if (keepEdits) setConfig(current => current === keepEdits ? next.config ?? current : current)
    else setConfig(next.config ?? config)
    setLatest(undefined)
    attempt.current = undefined
  }

  async function handleFailure(problem: unknown, showInPage = true) {
    if (showInPage) setError(problem)
    if (exists && problem instanceof APIError && ([403, 404].includes(problem.status) || ['DRAFT_CONFLICT', 'VERSION_CONFLICT'].includes(problem.body.code))) {
      try {
        const remote = await admin<Resource>(path)
        setLatest(remote)
        setSaved(previous => ({ ...previous, capabilities: remote.capabilities }))
      } catch (refreshError) {
        if (refreshError instanceof APIError && [401, 403, 404].includes(refreshError.status)) {
          setSaved(previous => ({ ...previous, capabilities: [], config: {} }))
          setConfig({})
        }
      }
    }
  }

  /**
   * 保存草稿。polishAfter 表示新建后跳转到正式地址时继续执行“生成润色”。
   * keepEdits 仅由自动保存传入（保存开始时的表单），见 updateResource。
   */
  async function persistDraft(stored: JsonObject, signal?: AbortSignal, polishAfter = false, keepEdits?: JsonObject): Promise<Resource> {
    const trimmedCode = code.trim()
    const body = exists
      ? { draftRevision: savedRef.current.draftRevision, config: stored }
      : isService
        ? { code: trimmedCode, config: stored }
        : { ...(trimmedCode ? { code: trimmedCode } : {}), config: stored }
    const next = await admin<Resource>(exists ? path + '/draft' : path, { method: exists ? 'PUT' : 'POST', csrf, signal, body })
    const complete = { ...savedRef.current, ...next, config: next.config ?? stored }
    setCode(complete.code)
    updateResource(complete, keepEdits)
    if (!exists && keepEdits) {
      // 自动保存创建的主题留在原编辑器中，只把地址换成正式编码。
      onAutoCreated(complete)
      setAutoSave({ state: 'saved' })
      navigate(resourceHref(root, type, complete.code) + '?tab=' + selectedTabRef.current, { replace: true, force: true, stay: true })
    } else if (!exists) {
      const nextPath = resourceHref(root, type, complete.code)
      carryPreview(nextPath, polishAfter ? { ...previewSettings, polish: true } : previewSettings)
      navigate(nextPath + '?tab=' + selectedTab, { replace: true, force: true })
    } else setAutoSave({ state: 'saved' })
    return complete
  }

  /**
   * 自动保存一次当前表单。与手动保存走同一条路径（分析单元经规则流程决定是否保留润色），
   * 但不设置 busy，表单保持可编辑；失败时记录失败的表单，直到再次编辑才重试。
   */
  async function runAutoSave() {
    if (autoSaving.current || busy) return
    const snapshot = formConfig
    const failedKey = JSON.stringify([code, config])
    const controller = autoSaveAbort.current = new AbortController()
    setAutoSave({ state: 'saving' })
    const run = (async () => {
      const edited = isTopic ? topicDraftSearchConfig(config) : config
      const persist = async (stored = edited) => {
        if (stored !== edited) setConfig(stored)
        const complete = await persistDraft(stored, controller.signal, false, stored !== edited ? stored : snapshot)
        return complete.config ?? stored
      }
      if (isScene && ruleSaveBridge.current) await ruleSaveBridge.current(persist, controller.signal)
      else await persist()
    })()
    autoSaving.current = run
    try {
      await run
      // 之前自动保存失败的提示在成功后撤下，其他操作的错误保留。
      setError((current: unknown) => current && current === autoSave?.error ? undefined : current)
    } catch (problem) {
      if (controller.signal.aborted) return
      setAutoSave({ state: 'error', failedKey, error: problem })
      // 失败原因显示在页面上（如校验问题、草稿冲突），修正后再次编辑即重新自动保存。
      await handleFailure(problem)
    } finally {
      autoSaving.current = undefined
      if (autoSaveAbort.current === controller) autoSaveAbort.current = undefined
    }
  }

  /** 手动保存、润色前保存等操作先等进行中的自动保存结束，避免用旧修订提交。 */
  async function settleAutoSave() {
    await autoSaving.current?.catch(() => undefined)
  }

  // Auto-persist a freshly generated polish result so reopening the editor keeps
  // it. The polish card remains responsible for generating; this only stores it.
  async function persistPolish(stored: JsonObject): Promise<Resource> {
    if (busy || !canEdit) throw new Error('当前无法保存润色结果。')
    await settleAutoSave()
    begin('save')
    const controller = new AbortController()
    saving.current = controller
    try {
      setConfig(stored)
      return await persistDraft(stored, controller.signal)
    } catch (problem) {
      await handleFailure(problem)
      throw problem
    } finally {
      saving.current = undefined
      setBusy('')
    }
  }

  /**
   * 点“生成润色”前自动保存当前表单，不需要另点保存。
   * 已有单元返回保存后的资源，按新修订继续润色；新建单元会跳转到正式地址并在那里自动继续，返回 undefined。
   */
  async function saveForPolish(stored: JsonObject): Promise<Resource | undefined> {
    if (busy || !canEdit) throw new Error('当前无法保存规则草稿。')
    await settleAutoSave()
    begin('save')
    const controller = new AbortController()
    saving.current = controller
    try {
      const result = await persistDraft(stored, controller.signal, true)
      return exists ? result : undefined
    } catch (problem) {
      await handleFailure(problem)
      throw problem
    } finally {
      saving.current = undefined
      setBusy('')
    }
  }

  async function save() {
    if (busy || !canEdit) return
    const trimmedCode = code.trim()
    if (!exists && trimmedCode && !/^[A-Za-z0-9_-]+$/.test(trimmedCode)) {
      setError(new Error('编码仅支持字母、数字、连字符或下划线。'))
      navigate(editorTabHref('overview'), { force: true })
      return
    }
    if ((isService && !/^[A-Za-z0-9_-]+$/.test(trimmedCode)) || !textValue(config.name).trim()) {
      setError(new Error(isService ? '请填写名称，并为编码使用字母、数字、连字符或下划线。' : `请填写${resources[type].label}名称。`))
      navigate(editorTabHref('overview'), { force: true })
      return
    }
    await settleAutoSave()
    begin('save')
    const controller = new AbortController()
    saving.current = controller
    try {
      const edited = isTopic ? topicDraftSearchConfig(config) : config
      // The rule flow hands over the config to store, so a dropped polish answer is
      // also dropped from the form the save leaves behind.
      const persist = async (stored = edited) => {
        if (stored !== edited) setConfig(stored)
        const complete = await persistDraft(stored, controller.signal)
        return complete.config ?? stored
      }
      // 分析单元经规则流程保存：润色结果只在仍对应已保存规则时保留。
      // 润色本身只从润色卡片发起，保存不会触发润色。
      if (isScene && ruleSaveBridge.current) {
        await ruleSaveBridge.current(persist, controller.signal)
      } else await persist()
    } catch (problem) {
      await handleFailure(problem)
    } finally {
      saving.current = undefined
      setBusy('')
    }
  }

  async function duplicateCurrentResource() {
    if (busy || dirty || !saved.config) return
    begin('duplicate')
    try {
      const baseTitle = textValue(saved.config.name) || saved.name || code
      const copyTitle = Array.from(baseTitle.trim()).slice(0, 113).join('') + ' · 副本'
      const bodyConfig = { ...saved.config, name: copyTitle }
      const copy = await admin<Resource>(base + '/' + type, { method: 'POST', csrf, body: { config: bodyConfig } })
      navigate(resourceHref(root, type, copy.code) + '?tab=overview', { force: true })
    } catch (problem) {
      setError(problem)
    } finally {
      setBusy('')
    }
  }

  async function publishVersion(body: PublishAttempt['body']) {
    if (!attempt.current || JSON.stringify(attempt.current.body) !== JSON.stringify(body)) {
      attempt.current = { key: crypto.randomUUID(), body }
    }
    const result = await admin<{ currentVersion: number | null; version: number; chain?: ChainState; chainNotice?: string; notices?: { name?: string; code: string; version: number; warning?: string }[] }>(path + '/publish', {
      method: 'POST', csrf, key: attempt.current.key, body,
    })
    setSaved(previous => ({ ...previous, currentVersion: result.currentVersion, issues: [] }))
    attempt.current = undefined
    setChangeNote('')
    setValidation(undefined)
    publishDialog.current?.close()
    setJustPublished(true)
    setFeedback('已发布 v' + result.version + '。' +
      (result.chainNotice ? '链路待更新：' + result.chainNotice : result.chain?.version ? `使用算子链路 v${result.chain.version}。` : '') +
      (result.notices?.length ? `有 ${result.notices.length} 个自动跟随的下游版本需要修复或重新发布才能继续使用：${result.notices.map(item => `${item.name || item.code} · v${item.version}`).join('、')}。` : ''))
    previewVersions.reload()
  }

  async function submitPublish() {
    if (!publishDialog.current?.open || publishing.current || busy || !canConfirmPublish) return
    publishing.current = true
    setPublishError(undefined)
    begin('publish')
    try {
      const body = { draftRevision: saved.draftRevision, expectedCurrentVersion: saved.currentVersion, changeNote: changeNote.trim() }
      await publishVersion(body)
    } catch (problem) {
      setPublishError(problem)
      await handleFailure(problem, false)
    } finally {
      publishing.current = false
      setBusy('')
    }
  }

  // 审核内容来自服务端。每次重验先撤销旧勾选，防止依赖更新后复用。
  async function validateForPublish() {
    const controller = new AbortController()
    validationRequest.current = controller
    setValidation(undefined)
    setPublishError(undefined)
    begin('validate')
    try {
      const result = await admin<Validation>(path + '/validate', { method: 'POST', csrf, signal: controller.signal, body: { draftRevision: saved.draftRevision } })
      if (!controller.signal.aborted) setValidation(result)
    } catch (problem) {
      if (controller.signal.aborted) return
      setPublishError(problem)
      await handleFailure(problem, false)
    } finally {
      if (validationRequest.current === controller) {
        validationRequest.current = null
        setBusy('')
      }
    }
  }

  /**
   * 发布入口：有未保存的改动时立即保存，保存完成（dirty 归零）后再打开窗口核对，
   * 保证核验信息与最新草稿一致。保存失败时不打开，原因显示在页面上。
   */
  function requestPublish() {
    if (busy || !publishable || publishDialog.current?.open) return
    setPublishPending(true)
    if (dirty) void runAutoSave()
  }

  function openPublish() {
    if (busy || !publishable || publishDialog.current?.open) return
    setValidation(undefined)
    setPublishError(undefined)
    const last = attempt.current?.body
    setChangeNote(last && last.draftRevision === saved.draftRevision && last.expectedCurrentVersion === saved.currentVersion ? last.changeNote : '')
    setFeedback('')
    setError(undefined)
    publishDialog.current?.showModal()
    void validateForPublish()
  }

  function closePublish() {
    if (publishing.current) return
    if (validationRequest.current) {
      validationRequest.current.abort()
      validationRequest.current = null
      setBusy('')
    }
    publishDialog.current?.close()
  }

  function editorTabHref(id: string) {
    return resourceHref(root, type, exists ? code : 'new') + '?tab=' + id
  }

  function tabLink([id, name]: EditorTab, className?: string) {
    const target = editorTabHref(id)
    return <a key={id} href={withBase(target)} className={className} aria-current={selectedTab === id ? 'page' : undefined} onClick={event => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
      event.preventDefault()
      // 页签对应编辑内容，只看预览时点击页签先回到编辑。
      if (editorView.view === 'preview') editorView.setView('edit')
      navigate(target, { force: true })
    }}>{name}</a>
  }

  const ruleSaveBridge = useRef<RuleSave | undefined>(undefined)
  const saving = useRef<AbortController | undefined>(undefined)
  useEffect(() => () => { saving.current?.abort(); autoSaveAbort.current?.abort() }, [])
  // 有改动后 3 秒自动保存；保存后仍有新改动（草稿修订变化）则再隔 3 秒保存。计时不因持续输入重置，
  // 编辑中也会每 3 秒落一次盘。失败的表单不重试，直到再次编辑；冲突待处理、表单有错误或缺少名称时暂停；
  // 表单自动清理了失效的数据集关联（config !== formConfig）时需要用户核对，点「确认并保存」后才写回。
  // 新建主题填好名称即自动创建，之后照常保存；正在填写编码或编码格式不对时先等待。其他对象仍需点「创建」。
  const configKey = dirty ? JSON.stringify([code, config]) : ''
  const autoCreates = isTopic && !exists
  const codePending = autoCreates && (codeFocused || !!code.trim() && !/^[A-Za-z0-9_-]+$/.test(code.trim()))
  const autoSaveBlocked = !exists && !autoCreates || codePending || !canEdit || !!busy || !!latest || errors.size > 0 || !textValue(config.name).trim() || config !== formConfig ||
    (autoSave?.state === 'error' && autoSave.failedKey === configKey)
  const autoSaveTick = useEffectEvent(() => { void runAutoSave() })
  const publishWhenSaved = useEffectEvent(() => { setPublishPending(false); openPublish() })
  useEffect(() => {
    if (!publishPending || autoSave?.state === 'saving') return
    if (!dirty) publishWhenSaved()
    else if (autoSave?.state === 'error') setPublishPending(false)
    else autoSaveTick()
  }, [publishPending, dirty, autoSave])
  useEffect(() => {
    if (!dirty || autoSaveBlocked) return
    const timer = window.setTimeout(autoSaveTick, 3000)
    return () => window.clearTimeout(timer)
  }, [dirty, autoSaveBlocked, saved.draftRevision])
  const savingState = busy === 'save'
  const shared = { config, change: setConfig, readOnly: !canEdit || !!busy }
  // 参数管理在弹窗中完成，新增或修改后刷新本页可选参数。
  const parameterManager = <ParameterManagerDialog base={base} csrf={csrf} canManage={permitted(capabilities, 'parameter.manage')} onChange={parameterAssets.reload} />
  const label = resources[type].label
  const displayName = textValue(config.name) || (exists ? isScene ? saved.name || label : code : '新建' + label)
  const description = isService && exists ? code : undefined
  const overview = <Card icon={ClipboardList} title="基本信息">{isTopic
    ? <TopicOverview {...shared} canEdit={canEdit} path={path} code={code} setCode={setCode} isNew={!exists} onCodeFocus={setCodeFocused} />
    : <OverviewFields {...shared} type={type} code={code} setCode={setCode} isNew={!exists} />}</Card>
  const sceneEditor = <>
    <div hidden={selectedTab !== 'overview'}>{overview}</div>
    <div className="card-stack" hidden={selectedTab !== 'scope'}>
      <SceneDatasets {...shared} base={base} csrf={csrf} tableResult={tables} assets={parameterAssets} loadFieldValues={loadFieldValues} />
      <StructuredRules {...shared} tables={tables.data} />
    </div>
    {selectedTab === 'parameters' && <SceneParameters {...shared} base={base} tableResult={tables}
      assets={parameterAssets} manager={parameterManager} />}
    {/* 规则配置页签：编写规则草稿、生成润色；结论预览挂到共用的效果预览面板。
        流程在其他页签也保持挂载，切换页签不丢失润色进度与预览结果。 */}
    {isScene && <div hidden={selectedTab !== 'rules'}><RuleConfigurationFlow {...shared} base={base} savedConfig={saved.config} tables={tables.data}
      assets={parameterAssets} saveBridge={ruleSaveBridge}
      persistPolish={persistPolish} saveForPolish={saveForPolish} autoPolish={initialPreview?.polish}
      canPolish={canEdit && canPreview}
      path={path} csrf={csrf} draftRevision={saved.draftRevision} canPreview={canEdit && canPreview && !!saved.draftRevision}
      previewUnavailable={!saved.draftRevision ? '点击「生成润色」会先创建分析单元再润色；创建后可查看效果预览。' : undefined}
      sharedPreview={canPreview} previewTarget={rulePreviewTarget} previewActionsTarget={rulePreviewActions} previewView={unitPreviewView} onPreviewStale={setRulePreviewStale}
      onChainPublished={chain => {
        setFollowedChain(chain.version)
        setFeedback(`编排完成，已为单元 v${chain.unitVersion} 自动发布链路 v${chain.version}。`)
        previewVersions.reload()
      }}
      openDataScope={canEdit ? () => navigate(editorTabHref('scope'), { force: true }) : undefined} /></div>}
  </>
  const draftSummary = <Card icon={GitBranch} title="草稿与发布">
    <InfoPairs rows={[
      ['草稿修订', saved.draftRevision || '未保存'],
      ['当前发布', saved.currentVersion ? 'v' + saved.currentVersion : '待发布'],
    ]} />
    <IssueList issues={saved.issues} />
    {!!errors.size && <Guidance tone="warning">请修正表单中标记的问题。</Guidance>}
    {exists && isService && <div className="card-footer">{link(editorTabHref('versions'), '查看版本历史')}<GitBranch size={16} aria-hidden="true" /></div>}
  </Card>
  const topicEditor = <>
    <div hidden={selectedTab !== 'overview'}>{overview}</div>
    {configuringUnits && <TopicUnitConfiguration {...shared} result={unitVersions} base={base} />}
  </>
  const unitVersionKey = isTopic ? JSON.stringify(arrayValue<JsonObject>(config.sections)
    .map(unit => topicUnitVersion(unitVersions.data ?? [], unit)?.version)) : ''
  const topicConfiguration = isTopic && <div>
    {canPreview ? <EffectPreviewLayout view={editorView.view} preview={visible => <TopicEffectPreview path={path} exists={exists} csrf={csrf} config={config}
      draftRevision={saved.draftRevision || undefined} active={visible} valid={!errors.size} units={unitVersions} assets={parameterAssets}
      editorId={previewEditorId} versionKey={unitVersionKey} />}>{topicEditor}</EffectPreviewLayout> : topicEditor}
  </div>
  const editorStatus = <>
    {autoCreates && canEdit && !textValue(config.name).trim() && <span className="muted" role="status">填写名称后自动保存</span>}
    {(exists || autoCreates && !!textValue(config.name).trim()) && canEdit && <SaveIndicator state={autoSave?.state === 'saving' || busy === 'save' ? 'saving'
      : autoSave?.state === 'error' && autoSave.failedKey === configKey ? 'error'
      : dirty ? 'editing' : 'saved'} />}
    {saved.currentVersion ? <Badge tone="success">已发布 v{saved.currentVersion}</Badge> : exists && !isScene && <Badge>草稿</Badge>}
    {saved.status === 'disabled' && <Status status="disabled" />}
  </>
  const canDuplicateCurrent = exists && !isService && permitted(capabilities, capability + '.create')
  const canToggleDisable = exists && !!saved.currentVersion &&
    permitted(resourceCapabilities, capability + (saved.status === 'disabled' ? '.enable' : '.disable'))
  // Keep resource management together and reserve the trailing group for draft and release actions.
  const editorActions = <div className="editor-tools">
    <div className="actions editor-context-actions">
      {exists && (isScene || isTopic) && <VersionSwitch label={label} path={path} csrf={csrf}
        saved={saved} localConfig={config} dirty={dirty} canEdit={canEdit} canSwitch={canPublish} disabled={!!busy} versions={previewVersions}
        openFromLink={tab === 'versions'}
        renderDetails={(version, onError) => <Versions key={version} detailVersion={version} type={type}
          path={path} csrf={csrf} saved={saved} dirty={dirty} versions={previewVersions}
          onRestore={updateResource} onError={onError} />}
        onRefresh={next => {
          if (!dirty) updateResource(next)
          else {
            setSaved(previous => ({ ...previous, currentVersion: next.currentVersion }))
            if (next.draftRevision !== saved.draftRevision) setLatest(next)
          }
        }}
        onSwitched={({ resource, affected, draftBackedUp, notices }) => {
          updateResource(resource)
          setErrors(new Set())
          setError(undefined)
          setFeedback(`已切换到 v${resource.currentVersion} 并重置草稿。${draftBackedUp ? '旧草稿已备份。' : ''}${affected ? `${affected} 个下游发布版本已自动跟随。` : ''}${notices?.length ? `其中 ${notices.length} 个下游版本需要修复或重新发布才能继续使用。` : ''}`)
          previewVersions.reload()
        }} />}
      {exists && isScene && <OperatorChains path={path} csrf={csrf} canPublish={canPublish} revision={saved.currentVersion + '/' + followedChain} onPublished={previewVersions.reload} />}
      <MoreActions>
        {exists && (type === 'scenes' || type === 'topics') && permitted(saved.capabilities, 'content.transfer') &&
          <OwnerTransfer base={base} kind={type} code={code} ownerId={saved.ownerId} csrf={csrf} disabled={dirty || !!busy}
            onTransfer={ownerId => setSaved(current => ({ ...current, ownerId }))} />}
        {canDuplicateCurrent &&
          <Button onClick={() => void duplicateCurrentResource()} busy={busy === 'duplicate'} disabled={dirty || !!busy}>{busy !== 'duplicate' && <Copy size={16} aria-hidden="true" />}
            {busy === 'duplicate' ? '正在复制…' : type === 'scenes' ? '复制为新单元' : '复制为新' + label}</Button>}
        {canToggleDisable &&
          <ConfirmAction danger={saved.status !== 'disabled'} title={(saved.status === 'disabled' ? '启用' : '停用') + label}
            description={saved.status === 'disabled'
              ? `启用后，「${displayName}」的当前发布版本将恢复生效。`
              : `停用后，「${displayName}」的当前生效版本将暂停对外提供调用与下游引用，草稿与历史版本仍会保留，可随时重新启用。`}
            confirmLabel={saved.status === 'disabled' ? '确认启用' : '确认停用'} pendingLabel="正在提交…" disabled={!!busy}
            action={async () => {
              const enable = saved.status === 'disabled'
              const updated = await admin<Resource>(path + (enable ? '/enable' : '/disable'), { method: 'POST', csrf })
              setSaved(previous => ({ ...previous, ...updated }))
              setFeedback(label + (enable ? '已启用。' : '已停用。'))
            }}>{(saved.status === 'disabled' ? '启用' : '停用') + label}</ConfirmAction>}
        {canDelete && <ResourceDelete type={type} item={saved} path={path} csrf={csrf} disabled={!!busy} dirty={dirty}
          onDelete={() => { setDirty(false); navigate(href, { replace: true, force: true }) }} />}
      </MoreActions>
    </div>
    <div className="actions editor-save-actions">
      {!exists && <Button disabled={!!busy} onClick={() => navigate(href)}>取消</Button>}
      {/* 已有对象与分析主题自动保存；其他对象新建时先创建，才有可保存的地址。 */}
      {canEdit && !exists && !isTopic && <Button primary onClick={() => void save()} busy={savingState} disabled={!dirty || !!busy || errors.size > 0}>
        {!savingState && <Save size={16} aria-hidden="true" />}{savingState ? '正在创建…' : '创建'}
      </Button>}
      {canPublish && <Button primary onClick={requestPublish} aria-haspopup="dialog" busy={publishPending} disabled={!publishable || !!busy || publishPending}>
        {!publishPending && <Rocket size={16} aria-hidden="true" />}发布版本</Button>}
    </div>
  </div>
  return <FormValidityContext.Provider value={reportValidity}>
    <PageHead title={displayName} description={description} help={exists ? undefined : descriptions[type]} breadcrumb={link(href, breadcrumbLabel)}
      status={editorStatus} actions={editorActions} />
    <div className="editor-tabbar" ref={tabBar}>
      <Tabs label={label + '页签'} active={selectedTab}>{tabs.map(item => tabLink(item))}</Tabs>
      {canPreview && <EditorViewSwitch {...editorView} stale={isScene && rulePreviewStale} />}
    </div>
    <ErrorNotice error={error} retry={autoSave?.state === 'error' && autoSave.error === error && !latest ? () => void runAutoSave() : undefined} />
    {feedback && <Success>{feedback}{justPublished && isScene && <> {link('/topics/new', '下一步：用于新建分析主题')}</>}
      {justPublished && isTopic && <> {link('/service-versions?topic=' + encodeURIComponent(code), '需要对外提供时，前往发行管理')}</>}</Success>}
    {config !== formConfig && <Guidance tone="warning">当前表单已清理指向已移除数据集的统一参数关联，请核对。{canEdit && <> <Button className="compact-button" busy={savingState} disabled={!!busy || errors.size > 0} onClick={() => void save()}>确认并保存</Button></>}</Guidance>}
    {(isScene || isTopic) && saved.issues?.length && !dirty ? <IssueList issues={saved.issues} /> : null}
    {(isScene || isTopic) && errors.size > 0 && <Guidance tone="warning"><p role="status">请修正表单中标记的问题。</p></Guidance>}
    {latest && <Card title="核对最新草稿" className="conflict-card" actions={<>
      <ConfirmAction title="保留表单并使用最新修订" description="将保留当前表单，并以最新草稿修订为保存基础。请先核对下方配置。"
        confirmLabel="确认保留" pendingLabel="正在应用…" action={async () => {
          setSaved(latest)
          setLatest(undefined)
          setError(undefined)
        }}>保留表单并使用最新修订</ConfirmAction>
      <ConfirmAction title="加载最新草稿" description="此操作会放弃本地编辑并加载最新草稿。"
        confirmLabel="加载草稿" pendingLabel="正在加载…" danger action={async () => {
          updateResource(latest)
          setError(undefined)
        }}>加载最新草稿</ConfirmAction>
    </>}>
      <p>最新草稿修订 {latest.draftRevision} · {latest.currentVersion ? '已发布 v' + latest.currentVersion : '尚未发布'}</p>
      {latest.config && <JsonView value={latest.config} label="最新草稿配置" />}
    </Card>}
    {topicConfiguration}
    {isScene && (canPreview
      ? <EffectPreviewLayout view={editorView.view} editorLabel="分析单元编辑" preview={visible =>
        <Card icon={Eye} title={showsResult ? '效果预览' : '数据预览'} className="topic-effect-card" actions={<div className="actions" ref={setRulePreviewActions} hidden={!showsResult} />}
          help={showsResult ? previewHelp : '展示所选数据集在当前数据范围和参数下的数据，尚未经过规则加工。'}
          status={showsResult && rulePreviewStale && <Badge tone="warning">待更新</Badge>}>
          {/* 两类内容都保持挂载，切换页签不会中断预览生成，也不丢失已填的参数。 */}
          <div hidden={!showsResult}>
            <div className="preview-toolbar"><div className="preview-view-switch" role="group" aria-label="预览内容">
              {([['conclusion', '结论'], ['data', '数据'], ['chart', '图形卡片']] as const).map(([id, name]) =>
                <Button key={id} className="compact-button" aria-pressed={unitPreviewView === id} onClick={() => setUnitPreviewView(id)}>{name}</Button>)}
            </div></div>
            <div ref={setRulePreviewTarget} />
          </div>
          <div hidden={showsResult}><SceneDataPreview path={path} csrf={csrf} active={visible && !showsResult}
            config={config} draftRevision={saved.draftRevision || undefined} dirty={dirty} formInvalid={errors.size > 0}
            versions={previewVersions.data} assets={parameterAssets} tables={tables.data} settings={previewSettings} setSettings={setPreviewSettings} /></div>
        </Card>}>{sceneEditor}</EffectPreviewLayout>
      : sceneEditor)}
    {isService && <div className="bento">
      <div className="primary-span management-card-column" hidden={selectedTab === 'versions'}>
        <div hidden={selectedTab !== 'overview'}>{overview}</div>
        <div hidden={selectedTab !== 'bindings'}><Card icon={Network} title="服务绑定"><ServiceFields {...shared} base={base} type={type} /></Card></div>
      </div>
      {selectedTab !== 'versions' && <div className="secondary-span management-card-column">{draftSummary}</div>}
      {selectedTab === 'versions' && <Versions type={type} path={path} csrf={csrf} saved={saved} dirty={dirty} versions={previewVersions}
        onRestore={updateResource} onError={setError} />}
    </div>}
    <dialog className={'dialog management-form-dialog' + ''} ref={publishDialog} aria-labelledby="publish-heading" aria-describedby="publish-description" onCancel={event => {
      event.preventDefault()
      closePublish()
    }}>
      <DialogHeading id="publish-heading" icon={Rocket} pending={submitting}>发布{label}</DialogHeading>
      <p id="publish-description"><strong>{displayName}</strong> · 草稿修订 {saved.draftRevision} · {saved.currentVersion ? '当前版本 v' + saved.currentVersion : '首次发布'}
        </p>
      <TextArea label="变更说明" hint="可说明本次改动及其影响范围。" rows={3} value={changeNote}
        readOnly={submitting || !!publishError && !!attempt.current} onChange={event => setChangeNote(event.target.value)} />
      {busy === 'validate' && <Loading label="正在校验配置…" />}
      {validation && <Success>{validation.preview?.ready ? '配置校验通过。算子链路有变化时会同时发布新的链路版本。' : '配置校验通过。'}</Success>}
      {validation?.preview && !validation.preview.ready && <Guidance tone="warning">单元可以发布，但不会产生新的链路版本：{validation.preview.reason}发布后请重新编排，结论通过核验后会自动发布对应的链路。</Guidance>}
      {validation && isScene && !validation.preview && textValue(saved.config?.analysisMarkdown).trim() !== '' &&
        <Guidance tone="warning">设计思路中没有已整理、可计算的指标，发布后只展示授权记录数。需要计算指标时，请返回规则配置生成润色。</Guidance>}
      {validation?.preview?.ready && <PreviewReleaseSummary value={validation.preview} />}
      {isTopic && validation?.units && <section className="fields"><h3>使用的最新版本</h3>
        <p className="muted">主题发布后仍跟随单元与链路的最新版本，只在平台内使用；对外提供服务请到「数据服务 → 发行管理」发布。</p>
        <ul className="rule-flow-notes">{arrayValue<JsonObject>(saved.config?.sections).map(section => {
          const chain = validation.units?.[textValue(section.sectionCode)]
          return <li key={textValue(section.sectionCode)}>{textValue(section.title)} <ChainBadges chain={chain} latest={chain?.unitVersion} /></li>
        })}</ul></section>}
      <IssueList issues={validation?.issues} />
      {!isTopic && !validation?.preview && validation?.dependencies && Object.keys(validation.dependencies).length > 0
        && <div className="fields"><h3>发布依赖</h3><DependencySummary dependencies={validation.dependencies}
          knownNames={new Map((unitVersions.data ?? []).map(u => [u.code, textValue(u.config?.name)] as const).filter(([, v]) => Boolean(v)))} /></div>}
      {submitting ? <Loading label={'正在发布…'} /> : <>
        <ErrorNotice error={publishError} retry={!validation && !busy && publishable ? () => void validateForPublish() : undefined} />
        <div className="dialog-actions">
          <Button onClick={closePublish}>返回编辑</Button>
          <Button primary disabled={!!busy || !canConfirmPublish} onClick={() => void submitPublish()}>确认发布</Button>
        </div>
      </>}
    </dialog>
  </FormValidityContext.Provider>
}

const configFieldLabels: Record<string, string> = {
  name: '名称',
  description: '业务说明',
  tags: '标签',
  analysisMarkdown: '设计思路',
  designMarkdown: '主题设计思路',
  designAttachments: '设计附件',
  datasets: '数据集与筛选范围',
  dataScope: '数据范围',
  unifiedParameterBindings: '统一参数绑定',
  parameterBindings: '局部参数定义',
  parameterConstraints: '参数约束',
  derivedFields: '派生字段',
  logicRules: '结构化条件',
  displayColumns: '展示列设置',
  agentLogicRules: '逻辑规则草稿',
  agentStyleRules: '样式规则草稿',
  ruleOptimization: '规则润色结果',
  sections: '编排单元章节',
  outputs: '对外输出配置',
  automaticSearch: '自动生成的查询条件',
  compiledTopicPlan: '发布时生成的主题执行方案',
  datasetInputsResolved: '已解析的数据集输入',
  searchParameters: '查询参数',
}

function DependencySummary({ dependencies, knownNames }: { dependencies: JsonObject[] | JsonObject; knownNames?: Map<string, string> }) {
  const items: JsonObject[] = Array.isArray(dependencies) ? dependencies : Object.entries(dependencies).map(([k, v]) =>
    typeof v === 'object' && v !== null ? { key: k, ...(v as JsonObject) } : { key: k, value: v })
  return <div className="fields">
    <ul className="rule-flow-notes">{items.map((item, index) => {
      const kindStr = textValue(item.kind)
      const kindLabel = (resources as Record<string, { label: string } | undefined>)[kindStr]?.label || (kindStr === 'sources' ? '数据源' : kindStr || textValue(item.key) || '依赖项')
      const rawCode = textValue(item.code) || textValue(item.tableId) || textValue(item.sourceId)
      const human = textValue(item.name) || textValue(item.tableName) || (rawCode ? knownNames?.get(rawCode) : '')
      const target = human && rawCode && human !== rawCode ? `${human}（${rawCode}）` : (human || rawCode || '已就绪')
      const ver = typeof item.version === 'number' ? (item.version > 0 ? ` · v${item.version}` : ' · 跟随当前发布版本') : ''
      return <li key={index}><strong>{kindLabel}</strong>：{target}{ver}</li>
    })}</ul>
    <details className="rule-flow-disclosure">
      <summary>查看原始依赖明细（JSON）</summary>
      <JsonView value={dependencies} label="发布依赖" />
    </details>
  </div>
}

function ConfigHumanSummary({ config }: { config: JsonObject }) {
  const datasets = arrayValue<JsonObject>(config.datasets)
  const sections = arrayValue<JsonObject>(config.sections)
  const logicRules = arrayValue<JsonObject>(config.agentLogicRules).filter(r => r.enabled === true)
  const styleRules = arrayValue<JsonObject>(config.agentStyleRules).filter(r => r.enabled === true)
  const rows: [string, React.ReactNode][] = []
  if (textValue(config.ruleName) || textValue(config.name)) rows.push(['名称', textValue(config.ruleName) || textValue(config.name)])
  if (textValue(config.ruleDescription) || textValue(config.description)) rows.push(['说明', textValue(config.ruleDescription) || textValue(config.description)])
  if (datasets.length > 0) rows.push(['包含数据集', `${datasets.length} 个（${datasets.map(d => textValue(d.name) || textValue(d.tableId) || textValue(d.datasetId)).join('、')}）`])
  if (logicRules.length + styleRules.length > 0) rows.push(['启用规则', `逻辑规则 ${logicRules.length} 条 · 样式规则 ${styleRules.length} 条`])
  if (sections.length > 0) rows.push(['编排章节', `${sections.length} 个（${sections.map(s => textValue(s.title) || textValue(s.sceneCode)).join('、')}）`])
  if (config.outputs && typeof config.outputs === 'object') rows.push(['对外结论接口', objectValue(config.outputs).conclusions === true ? '已开启' : '未开启'])
  return <div className="fields">
    {rows.length > 0 && <InfoPairs rows={rows} />}
    <details className="rule-flow-disclosure">
      <summary>查看完整原始配置（JSON）</summary>
      <JsonView value={config} label="版本配置" />
    </details>
  </div>
}

/** 比较保留全部原始差异。明确区分自动生成的发布内容与用户编辑，避免把发布过程解释成误改草稿。 */
function ComparisonHumanSummary({ comparison }: { comparison: JsonObject }) {
  const leftCfg = objectValue(objectValue(comparison.left).config ?? comparison.leftConfig)
  const rightCfg = objectValue(objectValue(comparison.right).config ?? comparison.rightConfig)
  const patchList = arrayValue<JsonObject>(comparison.changes ?? comparison.diff ?? comparison.patches)
  const changedKeys = new Set<string>()
  for (const key of new Set([...Object.keys(leftCfg), ...Object.keys(rightCfg)])) {
    if (JSON.stringify(leftCfg[key]) !== JSON.stringify(rightCfg[key])) changedKeys.add(key)
  }
  for (const item of patchList) {
    const p = textValue(item.path).replace(/^\/(?:config\/)?/, '').split('/')[0]
    if (p) changedKeys.add(p)
  }
  const generated = ['automaticSearch','compiledTopicPlan','datasetInputsResolved']
  const labels = [...changedKeys].filter(key => !generated.includes(key)).map(key => configFieldLabels[key] ?? key)
  const derived = generated.filter(key => changedKeys.has(key)).map(key => configFieldLabels[key])
  return <div className="fields">
    {labels.length > 0 ? <>
      <p>检测到以下配置模块发生变化：</p>
      <div className="field-legend">{labels.map(item => <Badge key={item} tone="warning">{item}</Badge>)}</div>
    </> : !derived.length && <p className="muted">对比结果已生成，未检测到顶层业务字段差异（可展开下方明细核对）。</p>}
    {!!derived.length && <p className="muted">系统生成内容的差异包括{derived.join('、')}。发布时会固定引用版本并整理配置，即使未再次编辑，草稿与发布版本也可能不同。</p>}
    <details className="rule-flow-disclosure">
      <summary>查看底层差异明细（JSON）</summary>
      <JsonView value={comparison} label="版本差异" />
    </details>
  </div>
}

function CandidateHumanSummary({ candidate }: { candidate: JsonObject }) {
  const issues = arrayValue<Issue>(candidate.issues)
  return <div className="fields">
    {issues.length > 0 ? <IssueList issues={issues} /> : <Guidance>恢复前检查通过：引用的数据源、参数与依赖均有效，可安全恢复为最新草稿。</Guidance>}
    <details className="rule-flow-disclosure">
      <summary>查看恢复诊断详情（JSON）</summary>
      <JsonView value={candidate} label="恢复候选与诊断" />
    </details>
  </div>
}

async function loadVersions(path: string, signal: AbortSignal) {
  const versions = await collect<Version>(path + '/versions', signal)
  return Promise.all(versions.map(async version => {
    if (version.config) return version
    return { ...version, ...await admin<Version>(path + '/versions/' + version.version, { signal }) }
  }))
}

function Versions({ path, type, csrf, saved, dirty, versions, detailVersion, onRestore, onError }: {
  path: string; type: ResourceType; csrf: string; saved: Resource; dirty: boolean; versions: ReturnType<typeof useLoad<Version[]>>
  detailVersion?: number
  onRestore: (resource: Resource) => void; onError: (error: unknown) => void
}) {
  const [selected, setSelected] = useState<number>()
  const [left, setLeft] = useState('draft')
  const [comparison, setComparison] = useState<JsonObject>()
  const [candidate, setCandidate] = useState<JsonObject>()
  const [busy, setBusy] = useState('')
  const active = versions.data?.find(item => item.version === (detailVersion ?? selected))
  const canRestore = permitted(saved.capabilities, resources[type].capability + '.restore')
  const canRetire = permitted(saved.capabilities, resources[type].capability + '.retire')

  async function compare() {
    if (!active) return
    setBusy('compare')
    setComparison(undefined)
    onError(undefined)
    try {
      setComparison(await admin<JsonObject>(path + '/versions/compare?left=' + encodeURIComponent(left) + '&right=' + active.version))
    } catch (error) {
      onError(error)
    } finally {
      setBusy('')
    }
  }

  async function restore(apply: boolean) {
    if (!active || dirty) return
    setBusy(apply ? 'applyRestore' : 'checkRestore')
    onError(undefined)
    try {
      const result = await admin<JsonObject>(path + '/versions/' + active.version + '/restore', { method: 'POST', csrf, body: { draftRevision: saved.draftRevision, apply } })
      if (apply) {
        const next = await admin<Resource>(path)
        onRestore(next)
        setCandidate(undefined)
      } else setCandidate(result)
    } catch (error) {
      onError(error)
    } finally {
      setBusy('')
    }
  }

  return <>
    {detailVersion === undefined && <Card title="版本历史" className={'management-version-history ' + (active ? 'primary-span' : 'full-span')}>
      {versions.loading && <Loading />}
      <ErrorNotice error={versions.error} retry={versions.reload} />
      {versions.data && (versions.data.length ? <TableScroll label="版本历史"><table>
        <thead><tr><th scope="col" className="numeric">版本</th><th scope="col">状态</th><th scope="col">发布时间</th><th scope="col">变更说明</th></tr></thead>
        <tbody>{versions.data.map(version => <tr key={version.version}>
          <td className="numeric"><button type="button" className="text-button" aria-pressed={selected === version.version} onClick={() => {
            setSelected(version.version)
            setComparison(undefined)
            setCandidate(undefined)
          }}><GitCommitHorizontal size={16} />v{version.version}</button></td>
          <td><Status status={version.status} /></td><td className="management-date">{formatTime(version.publishedAt)}</td><td className="management-description">{version.changeNote || '—'}</td>
        </tr>)}</tbody>
      </table></TableScroll> : <Empty>首次发布后，版本记录会显示在这里。</Empty>)}
    </Card>}
    {active && <Card title={'版本 v' + active.version} className="secondary-span">
      <InfoPairs rows={[[ '发布于', formatTime(active.publishedAt)], ['发布人', active.publishedBy === 'primary' ? '本地管理员 (primary)' : active.publishedBy === 'secondary' ? '本地协作成员 (secondary)' : (active.publishedBy || '—')], ['状态', <Status status={active.status} />]]} />
      {!!active.dependencies?.length && <section className="spaced">
        <h3>引用版本</h3>
        <ul>{active.dependencies.map((item, index) => <li key={index}>{item.code} · v{item.version}</li>)}</ul>
      </section>}
      <div className="fields spaced">
        <Select label="比较基准" value={left} onChange={event => setLeft(event.target.value)}>
          <option value="draft">当前已保存草稿</option>
          {versions.data?.filter(item => item.version !== active.version).map(item => <option value={item.version} key={item.version}>v{item.version}</option>)}
        </Select>
        <div className="actions">
          <Button busy={busy === 'compare'} disabled={!!busy || left === String(active.version)} onClick={() => void compare()}>比较差异</Button>
          {canRestore && <Button busy={busy === 'checkRestore'} disabled={!!busy || dirty} onClick={() => void restore(false)}>检查恢复</Button>}
          {canRetire && active.status === 'historical' && <ConfirmAction title={'下线版本 v' + active.version}
            description="有生效中的配置引用此版本时，平台会拦截下线。" confirmLabel="确认下线" pendingLabel="正在下线…" danger
            disabled={!!busy} action={async () => {
              onError(undefined)
              await admin(path + '/versions/' + active.version + '/retire', { method: 'POST', csrf, body: { reason: '通过版本历史下线' } })
              versions.reload()
            }}>下线版本</ConfirmAction>}
        </div>
      </div>
    </Card>}
    {comparison && <Card title="版本差异" className="full-span"><ComparisonHumanSummary comparison={comparison} /></Card>}
    {candidate && <Card title="恢复候选与诊断" className="full-span" actions={<Button primary busy={busy === 'applyRestore'} disabled={!!busy || dirty} onClick={() => void restore(true)}>恢复为新草稿</Button>}>
      <CandidateHumanSummary candidate={candidate} />
    </Card>}
    {active?.config && <Card title={'版本 v' + active.version + ' 配置概览'} className="full-span"><ConfigHumanSummary config={active.config} /></Card>}
  </>
}
