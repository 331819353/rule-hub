import { Copy, FileClock, FilePlus2, GitBranch, GitCommitHorizontal, Layers3, Network, Rocket, Save, Trash2, Workflow } from 'lucide-react'
import { useCallback, useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from 'react'
import { APIError, admin, adminPreviewStream, arrayValue, collect, formatTime, getTables, permitted, recordPath, resources, textValue, withBase, type Issue, type JsonObject, type Resource, type ResourceType, type Version } from './api'
import { OverviewFields, ServiceFields, published, type PublishedResource } from './ConfigFields'
import { TopicOverview, TopicUnitConfiguration } from './TopicFields'
import { TopicOutputs } from './TopicOutputs'
import { TopicAPIDocumentPanel } from './TopicAPIDocument'
import { topicDraftSearchConfig } from './topicPreviewSearch'
import { StructuredRules } from './StructuredRules'
import { SceneDatasets, sceneDatasets } from './SceneFields'
import { SceneParameters } from './SceneParameters'
import { loadParameterAssets } from './parameterAssetConfig'
import { EffectPreviewLayout } from './EffectPreviewLayout'
import { TopicEffectPreview } from './EffectResult'
import { appendPiActivity, PiAgentActivity, type PiActivity } from './PiAgentActivity'
import { PreviewProcessingNotice, withPreviewConnectionRecovery, type PreviewFallback } from './previewProcessing'
import type { PreviewTool } from './assistantBinding'
import { SceneDataPreview, type PreviewSettings } from './Preview'
import { topicUnitVersion } from './topicUnits'
import { RuleConfigurationFlow, type RuleSave } from './RuleConfigurationFlow'
import { RuleDiagnostics, type RuleDiagnostic } from './RuleDiagnostics'
import { RulePublishFailure } from './RulePublishFailure'
import { VersionSwitch } from './VersionSwitch'
import { OwnerTransfer } from './WorkspaceAdmin'
import { ManagementMetrics } from './ManagementMetrics'
import type { AssistantTarget } from './Assistant'
import { Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, FormValidityContext, Guidance, InfoPairs, IssueList, JsonView, Loading, PageHead, SearchInput, Select, Status, Success, TableScroll, TextArea, useLoad } from './ui'

type Navigation = {
  link: (href: string, label: string) => React.ReactNode
  navigate: (href: string, options?: { replace?: boolean; force?: boolean }) => void
}

type ListProps = Navigation & {
  type: ResourceType
  ruleConfiguration?: boolean
  base: string
  root: string
  capabilities: string[]
  csrf: string
}

const descriptions: Record<ResourceType, string> = {
  scenes: '管理分析单元的基本信息、数据范围和统一参数。',
  'rule-configurations': '按分析单元的数据集配置规则并绑定发布版本。',
  topics: '编排已发布的分析单元并预览整体效果。',
  'rule-services': '向调用方提供公开规则和对应版本的校验包。',
  'conclusion-services': '使用 Pi Agent、Skills 和已校验的证据生成分析结论。',
  'data-services': '提供经 Skills 处理并经校验的结构化数据。',
}

export function resourceHref(root: string, type: ResourceType, code?: string, ruleConfiguration = false) {
  const group = type === 'rule-configurations' || ruleConfiguration ? '/rule-configurations' : type === 'scenes' ? '/scenes'
    : type === 'topics' ? '/topics' : '/services/' + type
  return root + group + (code ? '/' + encodeURIComponent(code) : '')
}

export function ResourceList({ type, ruleConfiguration = false, base, root, capabilities, csrf, link, navigate }: ListProps) {
  const metadata = resources[type]
  const ItemIcon = type === 'topics' ? Network : type.includes('services') ? Workflow : Layers3
  const isScene = type === 'scenes' || ruleConfiguration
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
  const path = '/catalog/' + type + (isScene && sceneQuery ? '?' + sceneQuery : '')
  const result = useLoad(signal => collect<Resource>(path, signal), path)
  const canDelete = (item: Resource) => permitted(item.capabilities ?? capabilities, metadata.capability + '.delete')
  const showActions = !ruleConfiguration && result.data?.some(canDelete)
  const trimmed = filter.trim().toLowerCase()
  const filtered = isScene ? !!sceneQuery : !!trimmed
  const items = isScene ? result.data : result.data?.filter(item => [item.name || textValue(item.config?.name), item.code].some(value => value.toLowerCase().includes(trimmed)))
  const href = resourceHref(root, type, undefined, ruleConfiguration)
  const canCreate = !ruleConfiguration && permitted(capabilities, metadata.capability + '.create')
  const canStartRuleConfiguration = ruleConfiguration && (permitted(capabilities, 'scene.create') || permitted(capabilities, 'scene.edit')
    || items?.some(item => permitted(item.capabilities, 'scene.edit')))
  const newButton = () => <Button primary onClick={() => navigate(href + '/new')}>
    <FilePlus2 size={17} />新建{ruleConfiguration ? '规则配置' : metadata.label}
  </Button>
  const nextModule: Record<ResourceType, [string, string]> = {
    scenes: ['/topics', '编排分析主题'],
    'rule-configurations': ['/topics', '编排分析主题'],
    topics: ['/services/conclusion-services', '查看结论服务'],
    'rule-services': ['/api-keys', '管理 API Key'],
    'conclusion-services': ['/api-keys', '管理 API Key'],
    'data-services': ['/api-keys', '管理 API Key'],
  }
  return <>
    <PageHead title={ruleConfiguration ? '规则配置' : metadata.label}
      description={ruleConfiguration ? '选择分析单元，配置逻辑规则和样式规则。' : descriptions[type]}
      actions={(canStartRuleConfiguration || canCreate) && newButton()} />
    {type.includes('services') && <div className="route-tabs">
      {link(root + '/services/rule-services', '规则服务')}{link(root + '/services/conclusion-services', '结论服务')}
    </div>}
    <div className="card-stack">
      {!ruleConfiguration && <section className="management-overview" aria-label="发布状态">
        <div className="inline-heading"><h2>发布状态</h2><div className="management-link-actions">{link(root + nextModule[type][0], nextModule[type][1])}</div></div>
        <ManagementMetrics label="发布状态" metrics={[
          { label: '已发布', value: result.data?.filter(item => item.currentVersion).length, icon: Rocket, tint: 'mint' },
          { label: '待首次发布', value: result.data?.filter(item => !item.currentVersion).length, icon: FileClock, tint: 'violet' },
        ]} />
      </section>}
      <Card title={metadata.label + '列表'} actions={
        <>
          <SearchInput label={'搜索' + metadata.label} placeholder={isScene ? '搜索名称或业务说明' : '按名称或编码查找'} value={filter}
            onChange={event => { setFilter(event.target.value); setFeedback('') }} />
          {isScene && <SearchInput label="按标签筛选" placeholder="标签筛选，逗号分隔" value={tags}
            onChange={event => { setTags(event.target.value); setFeedback('') }} />}
        </>
      }>
        {result.loading && <Loading />}
        <ErrorNotice operation={'读取'+metadata.label+'列表'} readOnlyRetry error={result.error} retry={result.reload} />
        {feedback && <Success>{feedback}</Success>}
        {items && (items.length ? <TableScroll label={metadata.label + '列表'}><table className="management-list-table resource-list-table">
          <thead><tr><th scope="col">名称</th><th scope="col">状态</th><th scope="col" className="numeric">草稿修订</th><th scope="col" className="numeric">当前版本</th>{showActions && <th scope="col">操作</th>}</tr></thead>
          <tbody>{items.map(item => <tr key={(item.scope ?? base) + '/' + item.code}>
            <th scope="row" className="management-description"><div className="item-name"><span className="item-icon"><ItemIcon size={17} aria-hidden="true" /></span><div className={isScene ? 'scene-list-description' : undefined}>
              {link(resourceHref(item.scope ? recordPath(item.scope) : root, type, item.code, ruleConfiguration), item.name || textValue(item.config?.name) || (isScene ? '未命名分析单元' : item.code))}
              {isScene ? <>
                {(item.description || textValue(item.config?.description)) && <small className="subline">{item.description || textValue(item.config?.description)}</small>}
                {!!item.tags?.length && <div className="field-legend">{item.tags.map(tag => <Badge key={tag}>{tag}</Badge>)}</div>}
              </> : <code className="subline">{item.code}</code>}
            </div></div></th>
            <td data-label="状态"><Status status={item.status || (item.currentVersion ? 'published' : 'draft')} /></td>
            <td data-label="草稿修订" className="numeric">{item.draftRevision}</td><td data-label="当前版本" className="numeric">{item.currentVersion ? 'v' + item.currentVersion : '—'}</td>
            {showActions && <td className="row-actions">{canDelete(item) && <ResourceDelete type={type} item={item} compact
              path={(item.scope ? recordPath(item.scope) : base) + '/' + type + '/' + encodeURIComponent(item.code)} csrf={csrf}
              onDelete={() => { setFeedback('已删除「' + (item.name || textValue(item.config?.name) || (isScene ? '未命名分析单元' : item.code)) + '」。'); result.reload() }} />}</td>}
          </tr>)}</tbody>
        </table></TableScroll> : <Empty action={!filtered && (ruleConfiguration ? link(resourceHref(root, 'scenes'), '前往分析单元') : canCreate && newButton())}>{filtered ? '没有符合筛选条件的记录。' : '还没有已创建的' + metadata.label + '。'}</Empty>)}
      </Card>
    </div>
  </>
}

export function NewRuleConfiguration({ sceneCode, ...props }: Omit<EditorProps, 'type' | 'ruleConfiguration' | 'routeCode' | 'tab' | 'inlineRules'> & { sceneCode: string }) {
  const { base, root, capabilities, link, navigate } = props
  const scenesPath = '/catalog/scenes'
  const scenes = useLoad(signal => collect<Resource>(scenesPath, signal), scenesPath)
  const editable = scenes.data?.filter(scene => permitted(scene.capabilities ?? capabilities, 'scene.edit'))
    .map(scene => ({ code: scene.code, name: scene.name || '未命名分析单元', scope: scene.scope, key: (scene.scope ? recordPath(scene.scope) : base) + '/' + scene.code }))
  const nameCounts = new Map<string, number>()
  for (const scene of editable ?? []) nameCounts.set(scene.name, (nameCounts.get(scene.name) ?? 0) + 1)
  const selected = editable?.find(scene => scene.key === sceneCode) ?? editable?.find(scene => scene.code === sceneCode && scene.key.startsWith(base + '/'))
  const canCreate = permitted(capabilities, 'scene.create')
  const href = resourceHref(root, 'scenes', undefined, true)
  const unavailable = !!editable && !!sceneCode && !selected
  return <>
    <PageHead title="新建规则配置" breadcrumb={link(href, '规则配置列表')} />
    <div className="card-stack rule-configuration-workflow">
      <Card title="分析单元">
        {scenes.loading && <Loading label="正在加载分析单元" />}
        <ErrorNotice error={scenes.error} retry={scenes.reload} />
        {!!editable?.length && <div className="rule-configuration-scene"><Select label="选择分析单元" required
          aria-controls="rule-configuration-editor" value={selected?.key ?? sceneCode} onChange={event => {
            const code = event.target.value
            navigate(href + '/new' + (code ? '?scene=' + encodeURIComponent(code) : ''))
          }}>
          <option value="">请选择分析单元</option>
          {unavailable && <option value={sceneCode} disabled>当前分析单元不可编辑</option>}
          {editable.map(scene => <option key={scene.key} value={scene.key}>
            {nameCounts.get(scene.name) === 1 ? scene.name : scene.name + ' · ' + scene.code}
          </option>)}
        </Select></div>}
        {editable?.length === 0 && <Empty action={canCreate && link(resourceHref(root, 'scenes', 'new'), '新建分析单元')}>
          当前没有可编辑的分析单元。
        </Empty>}
        {unavailable && <ErrorNotice error={new Error('当前分析单元不可编辑，请选择其他分析单元。')} />}
      </Card>
      <section className="card-stack" id="rule-configuration-editor" aria-label="规则配置区">
        {selected ? <ResourceEditor {...props} key={selected.key} base={selected.scope ? recordPath(selected.scope) : base}
          root={selected.scope ? recordPath(selected.scope) : root} type="rule-configurations" ruleConfiguration inlineRules
          routeCode={selected.code} tab="workflow" /> : <Card title="规则草稿">
          <Empty>选择上方的分析单元后，即可在此配置逻辑规则和样式规则。</Empty>
        </Card>}
      </section>
    </div>
  </>
}

type EditorProps = ListProps & {
  routeCode: string
  tab: string
  setAssistantTarget?: (target: AssistantTarget | undefined) => void
  inlineRules?: boolean
  setDirty: (dirty: boolean) => void
  initialPreview?: PreviewSettings
  carryPreview: (path: string, settings: PreviewSettings) => void
}

function ResourceDelete({ type, item, path, csrf, compact, disabled, dirty, onDelete }: {
  type: ResourceType; item: Resource; path: string; csrf: string; compact?: boolean; disabled?: boolean; dirty?: boolean; onDelete: () => void
}) {
  const label = resources[type].label
  const title = item.name || textValue(item.config?.name) || (type === 'scenes' ? '未命名分析单元' : item.code)
  return <ConfirmAction title={'删除' + label} confirmLabel="确认删除" pendingLabel="正在删除…" danger compact={compact} disabled={disabled}
    label={compact ? '删除' + label + ' ' + title + (type === 'scenes' ? '' : '（' + item.code + '）') : undefined}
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
    case 'rule-configurations': return { ...shared, agentLogicRules: [], agentStyleRules: [] }
    case 'topics': return { ...shared, designMarkdown: '', designAttachments: [], sections: [] }
    case 'rule-services': return { ...shared, scenes: [], parameters: [] }
    case 'data-services':
    case 'conclusion-services': return { ...shared, topicCode: '', topicVersion: 0, sections: [], parameters: [] }
  }
}

type EditorTab = readonly [id: string, name: string]

const sceneTabs: readonly EditorTab[] = [['overview', '基本信息'], ['scope', '数据范围'], ['parameters', '统一参数']]

export function isSceneRuleTab(tab: string) {
  return tab === 'logic' || tab === 'style'
}

// Take the ordered datasets and their aliases from the selected unit. Only the
// binding and rule edits carry over when the editor switches its data source.
function withSceneRules(base: JsonObject | undefined, edited: JsonObject): JsonObject {
  const config = { ...base }
  for (const key of ['analysisUnitVersion', 'analysisUnitFollowCurrent', 'analysisUnitUseDraft', 'agentLogicRules', 'agentStyleRules', 'ruleOptimization']) {
    if (edited[key] === undefined) delete config[key]
    else config[key] = edited[key]
  }
  return config
}

export function analysisUnitSelection(config?: JsonObject) {
  return config?.analysisUnitFollowCurrent ? 'current' : String(config?.analysisUnitVersion || 0)
}

export function ruleDraftValues(config?: JsonObject, includeOptimization = true) {
  const values = withSceneRules(undefined, config ?? {})
  if (!includeOptimization) delete values.ruleOptimization
  delete values.analysisUnitVersion
  delete values.analysisUnitFollowCurrent
  delete values.analysisUnitUseDraft
  return [analysisUnitSelection(config), values]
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

type Validation = { issues?: Issue[]; dependencies?: JsonObject[] | JsonObject; executionPlan?: { capabilityGaps?: RuleDiagnostic[] } }
type PublishAttempt = { key: string; body: { draftRevision: number; expectedCurrentVersion: number | null; changeNote: string; expectedAnalysisUnitVersion?: number } }

export function ResourceEditor(props: EditorProps) {
  const exists = props.routeCode !== 'new'
  const path = props.base + '/' + props.type + (exists ? '/' + encodeURIComponent(props.routeCode) : '')
  const result = useLoad(signal => exists ? admin<Resource>(path, { signal }) : Promise.resolve({
    code: '', currentVersion: null, draftRevision: 0, config: startingConfig(props.type),
  }), path)
  if (!result.data && props.inlineRules) return <Card title="规则草稿">
    {result.loading && <Loading label="正在加载规则草稿" />}
    <ErrorNotice error={result.error} retry={result.reload} />
  </Card>
  const label = props.ruleConfiguration ? '规则配置' : resources[props.type].label
  if (!result.data) return <>
    <PageHead title={!exists ? '新建' + label : label}
      breadcrumb={props.link(resourceHref(props.root, props.type, undefined, props.ruleConfiguration), label + '列表')} />
    {result.loading && <Loading />}
    <ErrorNotice error={result.error} retry={result.reload} />
  </>
  return <EditorBody {...props} initial={result.data} path={path} exists={exists} />
}

function EditorBody({ type, ruleConfiguration = false, initial, path, exists, base, root, tab, inlineRules = false, setAssistantTarget, csrf, capabilities, setDirty, link, navigate, initialPreview, carryPreview }: EditorProps & {
  initial: Resource; path: string; exists: boolean
}) {
  const [saved, setSaved] = useState(initial)
  const [config, setConfig] = useState(initial.config ?? startingConfig(type))
  const [code, setCode] = useState(initial.code)
  const [previewEditorId] = useState(() => type === 'topics' && !exists ? crypto.randomUUID() : undefined)
  const [previewSettings, setPreviewSettings] = useState<PreviewSettings>(initialPreview ?? { values: {}, limit: 100 })
  const [errors, setErrors] = useState<Set<string>>(new Set())
  const [busy, setBusy] = useState('')
  const [error, setError] = useState<unknown>()
  const [feedback, setFeedback] = useState('')
  const [publishedDiagnostics, setPublishedDiagnostics] = useState<RuleDiagnostic[]>()
  const [draftDiagnostics, setDraftDiagnostics] = useState<RuleDiagnostic[]>()
  const diagnosticsRequest = useRef<AbortController | undefined>(undefined)
  useEffect(() => () => diagnosticsRequest.current?.abort(), [])
  const [latest, setLatest] = useState<Resource>()
  const [validation, setValidation] = useState<Validation>()
  const [publishError, setPublishError] = useState<unknown>()
  const publishing = useRef(false)
  const validationRequest = useRef<AbortController | null>(null)
  const [changeNote, setChangeNote] = useState('')
  const attempt = useRef<PublishAttempt | undefined>(undefined)
  const publishDialog = useRef<HTMLDialogElement>(null)
  const previewVersions = useLoad(signal => exists ? withPreviewConnectionRecovery(() => loadVersions(path, signal), signal) : Promise.resolve([]), path + '/versions')
  const tables = useLoad(signal => type === 'scenes' || ruleConfiguration ? getTables(base, signal) : Promise.resolve([]), base + '/editor-tables/' + type)
  const usesParameterAssets = !ruleConfiguration && (type === 'scenes' || type === 'topics')
  const parameterAssets = useLoad(signal => usesParameterAssets ? withPreviewConnectionRecovery(() => loadParameterAssets(base, signal), signal) : Promise.resolve([]),
    base + '/editor-parameter-assets/' + usesParameterAssets)
  const resourceCapabilities = saved.capabilities ?? capabilities
  const capability = resources[type].capability
  const canEdit = permitted(resourceCapabilities, capability + (exists ? '.edit' : '.create'))
  const canPreview = (type === 'scenes' || ruleConfiguration || type === 'topics') && (permitted(resourceCapabilities, capability + '.preview') || !exists && canEdit)
  const canPublish = exists && permitted(resourceCapabilities, capability + '.publish')
  const canDelete = type !== 'scenes' && !ruleConfiguration && exists && permitted(resourceCapabilities, capability + '.delete')
  const isService = type === 'rule-services' || type === 'conclusion-services' || type === 'data-services'
  const isScene = type === 'scenes' || ruleConfiguration
  const isTopic = type === 'topics'
  const unitVersions = useLoad(signal => isTopic ? Promise.all([
    published(base, 'rule-configurations', signal), published(base, 'scenes', signal),
    exists ? collect<PublishedResource>(path + '/unit-versions', signal) : Promise.resolve([]),
  ]).then(groups => [...new Map(groups.flat().map(version => [version.kind + '/' + version.code + '/' + version.version, version])).values()])
    : Promise.resolve([]), path + '/unit-versions/' + isTopic)
  const [assistantUndo, setAssistantUndo] = useState<{before: JsonObject; next: JsonObject; revision: number}>()
  const assistantPreview = useRef<PreviewTool | undefined>(undefined)
  const ruleView = useRef(config)
  const live = useRef({ config, writable: false })
  useLayoutEffect(() => { live.current = { config, writable: canEdit && !busy && (isScene || isTopic) }; return () => { live.current.writable = false } }, [config, canEdit, busy, ruleConfiguration, isScene, isTopic])
  useEffect(() => {
    if (!(isScene || isTopic)) return
    const form = canEdit ? {
      preview: isScene && !ruleConfiguration && canPreview ? () => assistantPreview.current : undefined,
      ruleSets: ruleConfiguration ? () => ruleView.current : undefined,
      conflict: (observed?:Resource) => {
        const server=observed??latest
        if (!server?.config || server.draftRevision === saved.draftRevision) return '当前没有检测到更新的远端草稿。'
        const start=saved.config??{}, mine=live.current.config, remote=server.config
        const keys=new Set([...Object.keys(start),...Object.keys(mine),...Object.keys(remote)])
        const rows=[...keys].flatMap(k=>{const a=JSON.stringify(start[k]),b=JSON.stringify(mine[k]),c=JSON.stringify(remote[k]);return a===b&&a===c?[]:[`${k}：${b===c?'两边一致':a===b?'仅远端修改':a===c?'仅本地修改':'双方分别修改，请人工核对'}`]})
        return `原修订 ${saved.draftRevision}，远端修订 ${server.draftRevision}。未覆盖表单。\\n`+rows.join('\\n')
      },
      topicUnits: isTopic ? () => unitVersions.data : undefined,
      catalog: isScene && !ruleConfiguration ? () => ({tables: tables.data, assets: parameterAssets.data}) : undefined,
      snapshot: () => live.current.config,
      replace: (expected: JsonObject, next: JsonObject) => {
        if (!live.current.writable || live.current.config !== expected) return false
        setAssistantUndo(last => last?.before === next && last.next === expected ? undefined : { before: expected, next, revision: saved.draftRevision })
        setConfig(current => current === expected ? next : current); return true
      },
    } : undefined
    setAssistantTarget?.({ base, page: exists ? { kind: capability, mode: canEdit ? 'edit' : 'view', resourceCode: saved.code } : { kind: 'project', mode: 'create', resourceCode: '' }, draftRevision: exists ? saved.draftRevision : undefined, form })
    return () => setAssistantTarget?.(undefined)
  }, [setAssistantTarget, exists, isScene, isTopic, ruleConfiguration, base, capability, canEdit, saved.code, saved.draftRevision, tables.data, parameterAssets.data, unitVersions.data, canPreview, latest, saved.config])
  const dirty = code !== saved.code || errors.size > 0 || (ruleConfiguration
    ? JSON.stringify(ruleDraftValues(config)) !== JSON.stringify(ruleDraftValues(saved.config))
    : JSON.stringify(config) !== JSON.stringify(saved.config))
  const onlyPolishChanged = ruleConfiguration && dirty && !!config.ruleOptimization && saved.draftRevision > 0 &&
    JSON.stringify(ruleDraftValues(config, false)) === JSON.stringify(ruleDraftValues(saved.config, false))
  const href = resourceHref('', type, undefined, ruleConfiguration)
  const editorTabs: readonly EditorTab[] = isScene ? ruleConfiguration ? [['workflow', '规则配置']] : sceneTabs
    : isTopic ? [['overview', '基本信息'], ['sections', '单元配置'], ['outputs', '对外输出']]
    : [['overview', '基本信息'], ['bindings', '服务绑定']]
  const utilityTabs: EditorTab[] = []
  if (isTopic && canPublish) utilityTabs.push(['api-document', '接口文档'])
  if (exists && isService) utilityTabs.push(['versions', '版本历史'])
  const tabs = [...editorTabs, ...utilityTabs]
  const selectedTab = tabs.some(([id]) => id === tab) ? tab : editorTabs[0][0]
  const showRuleFlow = selectedTab === 'workflow'
  const breadcrumbLabel = ruleConfiguration ? '规则配置列表' : resources[type].label + '列表'
  const configuringUnits = isTopic && selectedTab === 'sections'
  const editingTopic = isTopic && selectedTab !== 'api-document'
  const unitPath = base + '/scenes/' + encodeURIComponent(code)
  const unitDraft = useLoad(signal => ruleConfiguration
    ? withPreviewConnectionRecovery(() => admin<Resource>(unitPath, { signal }), signal) : Promise.resolve(undefined),
    base + '/rule-unit-draft/' + (ruleConfiguration ? code : ''))
  const refreshUnitDraft = useEffectEvent(() => unitDraft.reload())
  // A unit draft can be saved in another tab without advancing the release revision.
  useEffect(() => {
    if (!ruleConfiguration) return
    const refresh = () => refreshUnitDraft()
    window.addEventListener('focus', refresh)
    return () => window.removeEventListener('focus', refresh)
  }, [ruleConfiguration, unitPath])
  const analyzedUnitVersions = useLoad(signal => ruleConfiguration
    ? withPreviewConnectionRecovery(() => loadVersions(unitPath, signal), signal) : Promise.resolve([]),
    base + '/rule-unit-versions/' + (ruleConfiguration ? code : ''))
  const eligibleUnitVersions = analyzedUnitVersions.data?.filter(version => version.status !== 'retired') ?? []
  const currentUnitVersion = eligibleUnitVersions.find(item => item.status === 'current')
  const bindingSelection = analysisUnitSelection(config)
  const selectedRelease = bindingSelection === 'current' ? currentUnitVersion : eligibleUnitVersions.find(item => item.version === Number(bindingSelection))
  const analysisUnitVersion = selectedRelease?.version ?? Number(config.analysisUnitVersion || 0)
  const useUnitDraft = bindingSelection === '0'
  const selectedUnitConfig = useUnitDraft ? unitDraft.data?.config : selectedRelease?.config
  const ruleConfig = ruleConfiguration && saved.config?.analysisUnitCode && selectedUnitConfig
    ? { ...withSceneRules(selectedUnitConfig, config), analysisUnitCode: code, analysisUnitVersion } : config
  const canSelectUnitDraft = permitted(unitDraft.data?.capabilities, 'scene.edit')
  const draftDatasetsDiffer = !useUnitDraft && canSelectUnitDraft && unitDraft.data?.config &&
    JSON.stringify(sceneDatasets(unitDraft.data.config)) !== JSON.stringify(sceneDatasets(ruleConfig))
  useLayoutEffect(() => {ruleView.current=ruleConfig},[ruleConfig])
  const unitBindingSaved = bindingSelection === analysisUnitSelection(saved.config)
  // A rule configuration publishes once it has a rule to run: at least one
  // enabled logic or style rule with an instruction. Polish and effect preview
  // are advice and never gate publishing.
  const hasEnabledRule = [...arrayValue<JsonObject>(saved.config?.agentLogicRules), ...arrayValue<JsonObject>(saved.config?.agentStyleRules)]
    .some(rule => rule.enabled === true && textValue(rule.instruction).trim() !== '')
  const publishable = canPublish && (!dirty || onlyPolishChanged) &&
    (!ruleConfiguration || saved.draftRevision > 0 && hasEnabledRule)
  const checkUnitDraft = ruleConfiguration && useUnitDraft
  // The validator returns the exact released unit dependency. Pass it back on
  // confirmation so a publication in another tab cannot silently change it.
  const unitDependency = checkUnitDraft && Array.isArray(validation?.dependencies)
    ? validation.dependencies.find(item => item.kind === 'scenes' && item.code === code)?.version : undefined
  const checkedUnitVersion = typeof unitDependency === 'number' && unitDependency > 0 ? unitDependency : undefined
  const canConfirmPublish = publishable && (checkUnitDraft ? !!checkedUnitVersion : ruleConfiguration || !!validation)
  const submitting = busy === 'publish' || busy === 'save-polish'
  useEffect(() => () => validationRequest.current?.abort(), [])
  useReleaseRefresh(base, isTopic || ruleConfiguration, () => {
    if (isTopic) unitVersions.reload()
    if (ruleConfiguration) {
      analyzedUnitVersions.reload()
      unitDraft.reload()
    }
  })

  // Switch the dataset source as a whole so duplicate table references keep
  // their own IDs and filters. Existing rule scopes can then be reviewed by ID.
  function selectRuleUnit(selection: string) {
    const useDraft = selection === '0'
    const follow = selection === 'current'
    const version = follow ? currentUnitVersion : eligibleUnitVersions.find(item => item.version === Number(selection))
    const source = useDraft ? unitDraft.data?.config : version?.config
    if (!source || (useDraft && !canSelectUnitDraft)) return
    setConfig(current => ({
      ...withSceneRules(source, current), analysisUnitCode: code, analysisUnitVersion: version?.version ?? 0,
      analysisUnitFollowCurrent: follow || undefined, analysisUnitUseDraft: useDraft || undefined, ruleOptimization: undefined,
    }))
  }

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
    setPublishedDiagnostics(undefined)
    setBusy(next)
    setError(undefined)
    setFeedback('')
  }

  function updateResource(next: Resource) {
    setSaved(next)
    setConfig(next.config ?? config)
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

  async function persistDraft(stored: JsonObject, signal?: AbortSignal): Promise<Resource> {
    const body = exists ? { draftRevision: saved.draftRevision, config: stored } : isService ? { code: code.trim(), config: stored } : { config: stored }
    const next = await admin<Resource>(exists ? path + '/draft' : path, { method: exists ? 'PUT' : 'POST', csrf, signal, body })
    const complete = { ...saved, ...next, config: next.config ?? stored }
    updateResource(complete)
    if (!exists) {
      const nextPath = resourceHref(root, type, complete.code, ruleConfiguration)
      carryPreview(nextPath, previewSettings)
      navigate(nextPath + '?tab=' + selectedTab, { replace: true, force: true })
    } else setFeedback(isScene && !ruleConfiguration ? '已保存。' : '已保存草稿修订 ' + complete.draftRevision + '。')
    return complete
  }

  // Auto-persist a freshly generated polish result so reopening the editor keeps
  // it. The polish card remains responsible for generating; this only stores it.
  async function persistPolish(stored: JsonObject): Promise<Resource> {
    if (busy || !canEdit) throw new Error('当前无法保存润色结果。')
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

  async function save() {
    if (busy || !canEdit) return
    if ((isService && !/^[A-Za-z0-9_-]+$/.test(code.trim())) || (!ruleConfiguration && !textValue(config.name).trim())) {
      setError(new Error(isService ? '请填写名称，并为编码使用字母、数字、连字符或下划线。' : `请填写${resources[type].label}名称。`))
      navigate(editorTabHref('overview'), { force: true })
      return
    }
    begin('save')
    const controller = new AbortController()
    saving.current = controller
    try {
      const edited = ruleConfiguration ? withSceneRules(saved.config, config) : isTopic ? topicDraftSearchConfig(config) : config
      // The rule flow hands over the config to store, so a dropped polish answer is
      // also dropped from the form the save leaves behind.
      const persist = async (stored = edited) => {
        if (stored !== edited) setConfig(stored)
        const complete = await persistDraft(stored, controller.signal)
        return complete.config ?? stored
      }
      // Rule configurations save through the flow, which keeps a polish result
      // only while it still matches the stored rules. Polishing itself is
      // started from the polish card, never by saving.
      if (ruleConfiguration && ruleSaveBridge.current) {
        await ruleSaveBridge.current(persist, controller.signal)
      } else await persist()
    } catch (problem) {
      await handleFailure(problem)
    } finally {
      saving.current = undefined
      setBusy('')
    }
  }

  async function duplicateScene() {
    if (busy || dirty || !saved.config) return
    begin('duplicate')
    try {
      const name = Array.from(textValue(saved.config.name).trim()).slice(0, 113).join('') + ' · 副本'
      const copy = await admin<Resource>(base + '/scenes', { method: 'POST', csrf, body: { config: { ...saved.config, name } } })
      navigate(resourceHref(root, 'scenes', copy.code) + '?tab=overview', { force: true })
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
    const result = await admin<{ currentVersion: number | null; version: number; capabilityGaps?: RuleDiagnostic[]; notices?: { name?: string; code: string; version: number; warning?: string }[] }>(path + '/publish', {
      method: 'POST', csrf, key: attempt.current.key, body,
    })
    setSaved(previous => ({ ...previous, currentVersion: result.currentVersion, issues: [] }))
    attempt.current = undefined
    setChangeNote('')
    setValidation(undefined)
    publishDialog.current?.close()
    diagnosticsRequest.current?.abort()
    setPublishedDiagnostics(result.capabilityGaps)
    setFeedback('已发布 v' + result.version + (body.expectedAnalysisUnitVersion ? '，绑定分析单元 v' + body.expectedAnalysisUnitVersion : '') + '。' +
      (result.notices?.length ? `有 ${result.notices.length} 个自动跟随的下游版本需要修复或重新发布才能继续使用：${result.notices.map(item => `${item.name || item.code} · v${item.version}`).join('、')}。` : ''))
    previewVersions.reload()
  }

  async function submitPublish() {
    if (!publishDialog.current?.open || publishing.current || busy || !canConfirmPublish) return
    publishing.current = true
    setPublishError(undefined)
    begin('publish')
    try {
      const body = { draftRevision: saved.draftRevision, expectedCurrentVersion: saved.currentVersion, changeNote: changeNote.trim(),
        ...(checkedUnitVersion ? { expectedAnalysisUnitVersion: checkedUnitVersion } : {}) }
      const retrying = attempt.current && JSON.stringify(attempt.current.body) === JSON.stringify(body)
      if (onlyPolishChanged && !retrying) {
        setBusy('save-polish')
        const next = await admin<Resource>(path + '/draft', { method: 'PUT', csrf, body: {
          draftRevision: saved.draftRevision, config: withSceneRules(saved.config, config),
        } })
        updateResource({ ...saved, ...next })
        body.draftRevision = next.draftRevision
        setBusy('publish')
      }
      await publishVersion(body)
    } catch (problem) {
      setPublishError(problem)
      if (checkUnitDraft && problem instanceof APIError &&
        (problem.body.details?.reason === 'ANALYSIS_UNIT_DRAFT_UNPUBLISHED' || problem.body.field === '/expectedAnalysisUnitVersion')) {
        setValidation(undefined)
        attempt.current = undefined
      } else await handleFailure(problem, false)
    } finally {
      publishing.current = false
      setBusy('')
    }
  }

  async function validateForPublish() {
    const controller = new AbortController()
    validationRequest.current = controller
    setValidation(undefined)
    if (checkUnitDraft) setDraftDiagnostics(undefined)
    setPublishError(undefined)
    begin('validate')
    try {
      const result = await admin<Validation>(path + '/validate', { method: 'POST', csrf, signal: controller.signal, body: { draftRevision: saved.draftRevision } })
      if (!controller.signal.aborted) {
        setValidation(result)
        if (checkUnitDraft) setDraftDiagnostics(result.executionPlan?.capabilityGaps)
      }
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

  // Check the saved rule plan while the release dialog is open. The publisher
  // validates the exact revision again and returns the definitive diagnostics.
  async function loadDraftDiagnostics() {
    diagnosticsRequest.current?.abort()
    const controller = new AbortController()
    diagnosticsRequest.current = controller
    try {
      const plan = await admin<{ capabilityGaps?: RuleDiagnostic[] }>(path + '/execution-plan', {
        method: 'POST', csrf, body: {}, signal: controller.signal,
      })
      if (!controller.signal.aborted) setDraftDiagnostics(plan.capabilityGaps)
    } catch {
      // Full validation errors, including field paths, are handled by submitPublish.
    }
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
    setDraftDiagnostics(undefined)
    if (!ruleConfiguration || checkUnitDraft) void validateForPublish()
    else if (!onlyPolishChanged) void loadDraftDiagnostics()
  }

  function closePublish() {
    if (publishing.current) return
    diagnosticsRequest.current?.abort()
    if (validationRequest.current) {
      validationRequest.current.abort()
      validationRequest.current = null
      setBusy('')
    }
    publishDialog.current?.close()
  }

  function editorTabHref(id: string) {
    return resourceHref(root, type, exists ? code : 'new', ruleConfiguration) + '?tab=' + id
  }

  function tabLink([id, name]: EditorTab, className?: string) {
    const target = editorTabHref(id)
    return <a key={id} href={withBase(target)} className={className} aria-current={selectedTab === id ? 'page' : undefined} onClick={event => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
      event.preventDefault()
      navigate(target, { force: true })
    }}>{name}</a>
  }

  const ruleSaveBridge = useRef<RuleSave | undefined>(undefined)
  const saving = useRef<AbortController | undefined>(undefined)
  useEffect(() => () => saving.current?.abort(), [])
  const savingState = busy === 'save' || busy === 'save-polish' ? busy : undefined
  const shared = { config, change: setConfig, readOnly: !canEdit || !!busy }
  const catalogHref = link(root + '/parameter-assets', '参数管理')
  const label = resources[type].label
  const displayName = textValue(config.name) || (exists ? isScene ? saved.name || label : code : '新建' + label)
  const description = exists ? isService ? code : undefined
    : ruleConfiguration ? undefined : descriptions[type]
  const overview = <Card title="基本信息">{isTopic
    ? <TopicOverview {...shared} canEdit={canEdit} path={path} />
    : <OverviewFields {...shared} type={type} code={code} setCode={setCode} isNew={!exists} />}</Card>
  const sceneEditor = <>
    <div hidden={selectedTab !== 'overview'}>{overview}</div>
    <div className="card-stack" hidden={selectedTab !== 'scope'}>
      <SceneDatasets {...shared} base={base} tableResult={tables} assets={parameterAssets} loadFieldValues={loadFieldValues} />
      <StructuredRules {...shared} tables={tables.data} />
    </div>
    {selectedTab === 'parameters' && <SceneParameters {...shared} base={base} tableResult={tables}
      assets={parameterAssets} catalogHref={catalogHref} />}
  </>
  const draftSummary = <Card title="草稿与发布">
    <InfoPairs rows={[
      ['草稿修订', saved.draftRevision || '未保存'],
      ['当前发布', saved.currentVersion ? 'v' + saved.currentVersion : '待发布'],
    ]} />
    <IssueList issues={saved.issues} />
    {!!errors.size && <Guidance tone="warning">请修正表单中标记的问题。</Guidance>}
    {exists && isService && <div className="card-footer">{link(editorTabHref('versions'), '查看版本历史')}<GitBranch size={16} aria-hidden="true" /></div>}
  </Card>
  const topicEditor = <>
    <div className="card-stack" hidden={selectedTab !== 'overview'}>{overview}{draftSummary}</div>
    {configuringUnits && <TopicUnitConfiguration {...shared} result={unitVersions} base={base} />}
    {selectedTab === 'outputs' && <TopicOutputs {...shared} canPublish={canPublish || !exists && permitted(resourceCapabilities, 'topic.publish')} />}
  </>
  const unitVersionKey = isTopic ? JSON.stringify(arrayValue<JsonObject>(config.sections)
    .map(unit => {
      const version = topicUnitVersion(unitVersions.data ?? [], unit)
      return [version?.version, version?.config?.analysisUnitVersion]
    })) : ''
  const topicConfiguration = isTopic && <div hidden={!editingTopic}>
    {canPreview ? <EffectPreviewLayout editorTab={selectedTab} preview={(backAction, closeAction, visible) => <TopicEffectPreview path={path} csrf={csrf} config={config}
      draftRevision={saved.draftRevision || undefined} active={editingTopic && visible} valid={!errors.size} units={unitVersions} assets={parameterAssets}
      editorId={previewEditorId} versionKey={unitVersionKey} backAction={backAction} closeAction={closeAction} />}>{topicEditor}</EffectPreviewLayout> : topicEditor}
  </div>
  const editorStatus = <>
    {dirty && <Badge tone="warning">{onlyPolishChanged ? '润色待发布' : '未保存'}</Badge>}
    {saved.currentVersion ? <Badge tone="success">已发布 v{saved.currentVersion}</Badge> : exists && !isScene && <Badge>草稿</Badge>}
    {saved.status === 'disabled' && <Status status="disabled" />}
  </>
  // Keep resource management together and reserve the trailing group for draft and release actions.
  const editorActions = <div className="editor-tools">
    <div className="actions editor-context-actions">
      {exists && (type === 'scenes' || type === 'topics') && permitted(saved.capabilities, 'content.transfer') &&
        <OwnerTransfer base={base} kind={type} code={code} ownerId={saved.ownerId} csrf={csrf} disabled={dirty || !!busy}
          onTransfer={ownerId => setSaved(current => ({ ...current, ownerId }))} />}
      {exists && (isScene || isTopic) && <VersionSwitch label={ruleConfiguration ? '规则配置' : label} path={path} csrf={csrf}
        saved={saved} localConfig={ruleConfig} dirty={dirty} canEdit={canEdit} canSwitch={canPublish} disabled={!!busy} versions={previewVersions}
        openFromLink={ruleConfiguration && tab === 'versions'}
        renderDetails={ruleConfiguration ? (version, onError) => <Versions key={version} detailVersion={version} type={type}
          path={path} csrf={csrf} saved={saved} dirty={dirty} versions={previewVersions}
          canSavePreview={canEdit} onRestore={updateResource} onError={onError} /> : undefined}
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
      {exists && type === 'scenes' && !ruleConfiguration && permitted(capabilities, 'scene.create') &&
        <Button onClick={() => void duplicateScene()} busy={busy === 'duplicate'} disabled={dirty || !!busy}>{busy !== 'duplicate' && <Copy size={16} aria-hidden="true" />}
          {busy === 'duplicate' ? '正在复制…' : '复制为新单元'}</Button>}
      {isService && !!saved.currentVersion && permitted(resourceCapabilities, capability + (saved.status === 'disabled' ? '.enable' : '.disable')) &&
        <ConfirmAction title={saved.status === 'disabled' ? '启用服务' : '停用服务'}
          description={saved.status === 'disabled' ? '已授权调用方可继续调用此服务。' : '停用后，外部调用和续页都会被拒绝。'}
          confirmLabel={saved.status === 'disabled' ? '确认启用' : '确认停用'} pendingLabel="正在提交…" disabled={!!busy}
          action={async () => {
            const enable = saved.status === 'disabled'
            const updated = await admin<Resource>(path + (enable ? '/enable' : '/disable'), { method: 'POST', csrf })
            setSaved(updated)
            setFeedback(enable ? '服务已启用。' : '服务已停用。')
          }}>{saved.status === 'disabled' ? '启用服务' : '停用服务'}</ConfirmAction>}
      {canDelete && <ResourceDelete type={type} item={saved} path={path} csrf={csrf} disabled={!!busy} dirty={dirty}
        onDelete={() => { setDirty(false); navigate(href, { replace: true, force: true }) }} />}
    </div>
    <div className="actions editor-save-actions">
      {assistantUndo?.next === config && assistantUndo.revision === saved.draftRevision && dirty && canEdit && !busy && <Button onClick={() => {
        setConfig(assistantUndo.before); setAssistantUndo(undefined)
      }}>撤销上次助手填充</Button>}
      {canEdit && <Button onClick={() => void save()} busy={!!savingState} disabled={(!dirty && (!ruleConfiguration || saved.draftRevision > 0)) || !!busy || errors.size > 0} primary={!canPublish || dirty}>
        {!savingState && <Save size={16} aria-hidden="true" />}{savingState === 'save-polish' ? '正在保存并润色…' : savingState ? '正在保存…' : isScene && !ruleConfiguration ? '保存' : '保存草稿'}
      </Button>}
      {canPublish && <Button primary={!dirty || onlyPolishChanged} onClick={openPublish} aria-haspopup="dialog" disabled={!publishable || !!busy}
        tooltip={ruleConfiguration && !dirty && saved.draftRevision > 0 && !hasEnabledRule ? '请至少填写一条启用的逻辑规则或样式规则后再发布' : undefined}>
        <Rocket size={16} aria-hidden="true" />发布版本</Button>}
    </div>
  </div>
  return <FormValidityContext.Provider value={reportValidity}>
    {!inlineRules && <PageHead title={displayName} description={description} breadcrumb={link(href, breadcrumbLabel)}
      status={editorStatus} actions={editorActions} />}
    {!inlineRules && !showRuleFlow && <nav className="route-tabs" aria-label={label + '页签'}>{tabs.map(item => tabLink(item))}</nav>}
    <ErrorNotice error={error} />
    {feedback && <Success>{feedback}</Success>}
    <RuleDiagnostics items={publishedDiagnostics} datasets={sceneDatasets(ruleConfig)} />
    {isScene && saved.issues?.length && !dirty ? <IssueList issues={saved.issues} /> : null}
    {isScene && errors.size > 0 && <Guidance tone="warning"><p role="status">请修正表单中标记的问题。</p></Guidance>}
    {latest && <Card title="核对最新草稿" className="conflict-card" actions={<>
      <ConfirmAction title="保留表单并使用最新修订" description="将保留当前表单，并以最新草稿修订为保存基础。请先核对下方配置。"
        confirmLabel="确认保留" pendingLabel="正在应用…" action={async () => {
          if (ruleConfiguration) setConfig(current => withSceneRules(latest.config, current))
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
      {latest.config && <JsonView value={ruleConfiguration ? withSceneRules(undefined, latest.config) : latest.config}
        label={ruleConfiguration ? '最新规则草稿' : '最新草稿配置'} />}
    </Card>}
    {!showRuleFlow && topicConfiguration}
    {isTopic && selectedTab === 'api-document' && <TopicAPIDocumentPanel path={path} csrf={csrf} version={saved.currentVersion} />}
    {showRuleFlow ? <>
      <Card title="分析单元版本">
        {analyzedUnitVersions.loading && <Loading label="正在读取分析单元版本" />}
        <PreviewProcessingNotice error={analyzedUnitVersions.error} fallback="当前无法读取可绑定的分析单元版本。" />
        <PreviewProcessingNotice error={unitDraft.error} fallback="当前无法读取分析单元草稿。" />
        <Select label="绑定版本" value={bindingSelection} disabled={!canEdit || !!busy || (!eligibleUnitVersions.length && !canSelectUnitDraft)}
          onChange={event => selectRuleUnit(event.target.value)}>
          {(canSelectUnitDraft || useUnitDraft) && <option value="0" disabled={!canSelectUnitDraft}>分析单元草稿（已保存）</option>}
          <option value="current" disabled={!currentUnitVersion}>
            跟随当前发布版本{analysisUnitVersion && bindingSelection === 'current' ? ' · v' + analysisUnitVersion : currentUnitVersion ? ' · v' + currentUnitVersion.version : ''}
          </option>
          {!!analysisUnitVersion && !eligibleUnitVersions.some(item => item.version === analysisUnitVersion) &&
            <option value={analysisUnitVersion} disabled>v{analysisUnitVersion}</option>}
          {eligibleUnitVersions.map(item => <option value={item.version} key={item.version}>指定 v{item.version}{item.status === 'current' ? '（当前发布）' : ''}</option>)}
        </Select>
        {useUnitDraft ? <Guidance>规则使用分析单元草稿中已保存的数据集。发布规则时会核验该修订是否已发布，并绑定对应版本。</Guidance>
          : draftDatasetsDiffer ? <Guidance>此版本与分析单元草稿的数据集不同。可改绑包含所需数据集的发布版本，或选择「分析单元草稿（已保存）」。</Guidance>
          : !unitBindingSaved && <Guidance>保存新绑定后将按该分析单元版本预览。</Guidance>}
      </Card>
      <RuleConfigurationFlow {...shared} base={base} config={ruleConfig} savedConfig={saved.config} tables={tables.data} saveBridge={ruleSaveBridge}
        persistPolish={ruleConfiguration ? persistPolish : undefined}
        path={path} csrf={csrf} draftRevision={saved.draftRevision} canPreview={canEdit && canPreview && !!saved.draftRevision && unitBindingSaved && !!analysisUnitVersion}
        previewUnavailable={!analysisUnitVersion ? '绑定已发布的分析单元版本后可预览。'
          : !saved.draftRevision || !unitBindingSaved ? '保存草稿后可润色规则并查看效果预览。' : undefined}
        openDataScope={canEdit ? () => navigate(resourceHref(root, 'scenes', code) + '?tab=scope') : undefined}
        actions={inlineRules ? <>{editorStatus}{editorActions}</> : undefined} /></> : null}
    {isScene && !ruleConfiguration && (canPreview
      ? <EffectPreviewLayout editorTab={selectedTab} editorLabel="分析单元编辑" preview={(backAction, closeAction, visible) =>
        <Card title="效果预览" className="topic-effect-card" actions={<>{backAction}{closeAction}</>}>
          <SceneDataPreview assistantPreview={assistantPreview} path={path} csrf={csrf} active={visible}
            config={config} draftRevision={saved.draftRevision || undefined} dirty={dirty} formInvalid={errors.size > 0}
            versions={previewVersions.data} assets={parameterAssets} tables={tables.data} settings={previewSettings} setSettings={setPreviewSettings} />
        </Card>}>{sceneEditor}</EffectPreviewLayout>
      : sceneEditor)}
    {isService && <div className="bento">
      <div className="primary-span management-card-column" hidden={selectedTab === 'versions'}>
        <div hidden={selectedTab !== 'overview'}>{overview}</div>
        <div hidden={selectedTab !== 'bindings'}><Card title="服务绑定"><ServiceFields {...shared} base={base} type={type} /></Card></div>
      </div>
      {selectedTab !== 'versions' && <div className="secondary-span management-card-column">{draftSummary}</div>}
      {selectedTab === 'versions' && <Versions type={type} path={path} csrf={csrf} saved={saved} dirty={dirty} versions={previewVersions}
        canSavePreview={false} onRestore={updateResource} onError={setError} />}
    </div>}
    <dialog className="dialog management-form-dialog" ref={publishDialog} aria-labelledby="publish-heading" aria-describedby="publish-description" onCancel={event => {
      event.preventDefault()
      closePublish()
    }}>
      <h2 id="publish-heading">发布{label}</h2>
      <p id="publish-description"><strong>{displayName}</strong> · 草稿修订 {saved.draftRevision} · {saved.currentVersion ? '当前版本 v' + saved.currentVersion : '首次发布'}
        {ruleConfiguration && analysisUnitVersion > 0 && ' · 绑定分析单元 v' + analysisUnitVersion}</p>
      <TextArea label="变更说明" hint="选填。可说明本次改动及其影响范围。" rows={3} value={changeNote}
        readOnly={submitting || !!publishError && !!attempt.current} onChange={event => setChangeNote(event.target.value)} />
      {onlyPolishChanged && !submitting && !publishError && <p>确认发布时会一并保存本次规则润色。</p>}
      {!submitting && <RuleDiagnostics items={draftDiagnostics} datasets={sceneDatasets(ruleConfig)} />}
      {busy === 'validate' && <Loading label="正在校验配置…" />}
      {validation && <Success>{checkedUnitVersion ? '已核实分析单元草稿发布为 v' + checkedUnitVersion + '。' : '配置校验通过。'}</Success>}
      <IssueList issues={validation?.issues} />
      {!checkUnitDraft && validation?.dependencies && Object.keys(validation.dependencies).length > 0
        && <div className="fields"><h3>发布依赖</h3><JsonView value={validation.dependencies} label="发布依赖" /></div>}
      {submitting ? <Loading label={busy === 'save-polish' ? '正在保存润色结果…' : ruleConfiguration ? '正在校验并发布规则…' : '正在发布…'} />
        : ruleConfiguration && !!publishError && (!checkUnitDraft || !!validation) ? <RulePublishFailure error={publishError} close={closePublish}
          retry={canConfirmPublish ? () => void submitPublish() : undefined} /> : <>
        <ErrorNotice error={publishError} retry={!validation && !busy && publishable ? () => void validateForPublish() : undefined} />
        {checkUnitDraft && publishError instanceof APIError && publishError.body.details?.reason === 'ANALYSIS_UNIT_DRAFT_UNPUBLISHED' &&
          <a href={withBase(resourceHref(root, 'scenes', code))} target="_blank" rel="noreferrer">打开分析单元</a>}
        <div className="dialog-actions">
          <Button onClick={closePublish}>返回编辑</Button>
          <Button primary disabled={!!busy || !canConfirmPublish} onClick={() => void submitPublish()}>确认发布</Button>
        </div>
      </>}
    </dialog>
  </FormValidityContext.Provider>
}

async function loadVersions(path: string, signal: AbortSignal) {
  const versions = await collect<Version>(path + '/versions', signal)
  return Promise.all(versions.map(async version => {
    if (version.config) return version
    return { ...version, ...await admin<Version>(path + '/versions/' + version.version, { signal }) }
  }))
}

function Versions({ path, type, csrf, saved, dirty, versions, detailVersion, canSavePreview, onRestore, onError }: {
  path: string; type: ResourceType; csrf: string; saved: Resource; dirty: boolean; versions: ReturnType<typeof useLoad<Version[]>>
  detailVersion?: number
  canSavePreview: boolean
  onRestore: (resource: Resource) => void; onError: (error: unknown) => void
}) {
  const [selected, setSelected] = useState<number>()
  const [left, setLeft] = useState('draft')
  const [comparison, setComparison] = useState<JsonObject>()
  const [candidate, setCandidate] = useState<JsonObject>()
  const [busy, setBusy] = useState('')
  const [savedPreview, setSavedPreview] = useState<{ version: number; saved: number; total: number; error?: unknown }>()
  const [previewLog, setPreviewLog] = useState<{ version: number; pages: PiActivity[] }>()
  const previewRequest = useRef<AbortController | undefined>(undefined)
  useEffect(() => () => previewRequest.current?.abort(), [path])
  const active = versions.data?.find(item => item.version === (detailVersion ?? selected))
  const previewDatasets = canSavePreview && active?.status !== 'retired' ? sceneDatasets(active?.config).filter(item => item.tableId) : []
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

  // Save the selected version's effects in dataset order and relay each Pi run.
  async function savePreview() {
    if (!active || !previewDatasets.length) return
    const controller = new AbortController()
    previewRequest.current = controller
    const { signal } = controller
    const history: PiActivity[] = []
    setBusy('preview')
    onError(undefined)
    setSavedPreview(undefined)
    setPreviewLog({ version: active.version, pages: [] })
    let saved = 0
    let failure: unknown
    try {
      for (const item of previewDatasets) {
        let received = false
        try {
          const result = await withPreviewConnectionRecovery(() => adminPreviewStream<{ fallback?: PreviewFallback }, PiActivity>(
            path + '/published-rule-preview', {
              method: 'POST', csrf, signal,
              body: { version: active.version, datasetId: Array.isArray(active.config?.datasets) ? item.datasetId : undefined },
            }, event => {
              if (signal.aborted) return
              appendPiActivity(history, event, received)
              received = true
              setPreviewLog({ version: active.version, pages: [...history] })
            }), signal, () => !received)
          if (signal.aborted) return
          if (!result.fallback) saved++
        } catch (error) {
          if (signal.aborted) return
          failure ??= error
        }
      }
      setSavedPreview({ version: active.version, saved, total: previewDatasets.length, error: failure })
    } finally {
      if (previewRequest.current === controller) previewRequest.current = undefined
      if (!signal.aborted) setBusy('')
    }
  }

  return <>
    {detailVersion === undefined && <Card title="版本历史" className={'management-version-history ' + (active ? 'primary-span' : 'full-span')}>
      {versions.loading && <Loading />}
      {type === 'rule-configurations' ? <PreviewProcessingNotice error={versions.error} fallback="当前无法读取规则配置版本。" />
        : <ErrorNotice error={versions.error} retry={versions.reload} />}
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
      <InfoPairs rows={[[ '发布于', formatTime(active.publishedAt)], ['发布人', active.publishedBy || '—'], ['状态', <Status status={active.status} />]]} />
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
          {!!previewDatasets.length && <Button busy={busy === 'preview'} disabled={!!busy} onClick={() => void savePreview()}>
            {busy === 'preview' ? '正在补存预览…' : '补存效果预览'}
          </Button>}
          {canRetire && active.status === 'historical' && <ConfirmAction title={'下线版本 v' + active.version}
            description="有生效中的配置引用此版本时，平台会拦截下线。" confirmLabel="确认下线" pendingLabel="正在下线…" danger
            disabled={!!busy} action={async () => {
              onError(undefined)
              await admin(path + '/versions/' + active.version + '/retire', { method: 'POST', csrf, body: { reason: '通过版本历史下线' } })
              versions.reload()
            }}>下线版本</ConfirmAction>}
        </div>
        {previewLog?.version === active.version && (busy === 'preview'
          ? <PiAgentActivity pages={previewLog.pages} running task="效果预览" />
          : previewLog.pages.length > 0 && <details className="rule-flow-disclosure">
            <summary>查看本次预览进度</summary>
            <div className="rule-disclosure-content"><PiAgentActivity pages={previewLog.pages} running={false} task="效果预览" /></div>
          </details>)}
        {savedPreview?.version === active.version && (savedPreview.saved === savedPreview.total
          ? <Success>版本效果预览已保存。</Success>
          : <>
            {savedPreview.saved > 0 && <Success>已保存 {savedPreview.saved} 个数据集的效果预览。</Success>}
            {savedPreview.error
              ? <PreviewProcessingNotice error={savedPreview.error} fallback="本次部分效果预览暂未生成。" />
              : <Guidance><p role="status">{savedPreview.saved > 0 ? '其余数据集的效果预览暂未生成。'
                : '本次没有新增可保存的效果预览。'}</p></Guidance>}
          </>)}
      </div>
    </Card>}
    {comparison && <Card title="版本差异" className="full-span"><JsonView value={comparison} label="版本差异" /></Card>}
    {candidate && <Card title="恢复候选与诊断" className="full-span" actions={<Button primary busy={busy === 'applyRestore'} disabled={!!busy || dirty} onClick={() => void restore(true)}>恢复为新草稿</Button>}>
      <JsonView value={candidate} label="恢复候选与诊断" />
    </Card>}
    {active?.config && <Card title={'版本 v' + active.version + ' 配置'} className="full-span"><JsonView value={active.config} label="版本配置" /></Card>}
  </>
}
