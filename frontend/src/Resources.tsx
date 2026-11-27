import { ArrowUpRight, CheckCircle2, FilePlus2, GitBranch, GitCommitHorizontal, Layers3, Rocket, Save, Trash2 } from 'lucide-react'
import { useCallback, useEffect, useId, useRef, useState } from 'react'
import { APIError, admin, collect, formatTime, getTables, permitted, resources, textValue, type Issue, type JsonObject, type Resource, type ResourceType, type Version } from './api'
import { OverviewFields, ServiceFields, TopicFields } from './ConfigFields'
import { SceneAgentRules, SceneDatasets } from './SceneFields'
import { Preview, type PreviewSettings } from './Preview'
import { ObjectGrants } from './WorkspaceAdmin'
import { Assistant } from './Assistant'
import { Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, FormValidityContext, InfoPairs, IssueList, JsonView, Loading, PageHead, Select, Status, Success, TableScroll, TextArea, useLoad } from './ui'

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
  scenes: '管理规则场景的基本信息和数据范围。',
  topics: '将已发布场景编排为有序的分析章节。',
  'rule-services': '公开获准的场景、规则和参数声明。',
  'data-services': '为外部调用方提供按章节查询的数据结果。',
}

export function resourceHref(root: string, type: ResourceType, code?: string, ruleConfiguration = false) {
  const group = type === 'scenes' ? ruleConfiguration ? '/rule-configurations' : '/scenes'
    : type === 'topics' ? '/topics' : '/services/' + type
  return root + group + (code ? '/' + encodeURIComponent(code) : '')
}

export function ResourceList({ type, ruleConfiguration = false, base, root, capabilities, csrf, link, navigate }: ListProps) {
  const metadata = resources[type]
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
  const path = base + '/' + type + (isScene && sceneQuery ? '?' + sceneQuery : '')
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
  const newButton = () => <Button primary onClick={() => navigate(href + '/new')}><FilePlus2 size={17} />新建{metadata.label}</Button>
  const nextModule: Record<ResourceType, [string, string]> = {
    scenes: ['/topics', '编排分析主题'],
    topics: ['/services/data-services', '配置数据服务'],
    'rule-services': ['/callers', '管理调用方'],
    'data-services': ['/callers', '管理调用方'],
  }
  return <>
    <PageHead title={ruleConfiguration ? '规则配置' : metadata.label}
      description={ruleConfiguration ? '选择场景，配置其逻辑规则和样式规则。' : descriptions[type]}
      actions={canStartRuleConfiguration ? <NewRuleConfiguration base={base} root={root} capabilities={capabilities} navigate={navigate} />
        : canCreate && newButton()} />
    {type.includes('services') && <div className="route-tabs">
      {link(root + '/services/rule-services', '规则服务')}{link(root + '/services/data-services', '数据服务')}
    </div>}
    <div className="bento">
      <Card title={metadata.label + '列表'} className={ruleConfiguration ? 'full-span' : 'primary-span'} actions={
        <>
          <label className="search"><span className="sr-only">搜索{metadata.label}</span><input type="search" placeholder={isScene ? '搜索名称或业务说明' : '按名称或编码查找'} value={filter}
            onChange={event => { setFilter(event.target.value); setFeedback('') }} /></label>
          {isScene && <label className="search"><span className="sr-only">按标签筛选</span><input type="search" placeholder="标签筛选，逗号分隔" value={tags}
            onChange={event => { setTags(event.target.value); setFeedback('') }} /></label>}
        </>
      }>
        {result.loading && <Loading />}
        <ErrorNotice error={result.error} retry={result.reload} />
        {feedback && <Success>{feedback}</Success>}
        {items && (items.length ? <TableScroll label={metadata.label + '列表'}><table>
          <thead><tr><th scope="col">名称</th><th scope="col">状态</th><th scope="col">草稿修订</th><th scope="col">当前版本</th>{showActions && <th scope="col">操作</th>}</tr></thead>
          <tbody>{items.map(item => <tr key={item.code}>
            <td><div className="item-name"><span className="item-icon"><Layers3 size={16} /></span><div className={isScene ? 'scene-list-description' : undefined}>
              {link(resourceHref(root, type, item.code, ruleConfiguration), item.name || textValue(item.config?.name) || (isScene ? '未命名规则场景' : item.code))}
              {isScene ? <>
                {(item.description || textValue(item.config?.description)) && <small className="subline">{item.description || textValue(item.config?.description)}</small>}
                {!!item.tags?.length && <div className="field-legend">{item.tags.map(tag => <Badge key={tag}>{tag}</Badge>)}</div>}
              </> : <code className="subline">{item.code}</code>}
            </div></div></td>
            <td><Status status={item.status || (item.currentVersion ? 'published' : 'draft')} /></td>
            <td>{item.draftRevision}</td><td>{item.currentVersion ? 'v' + item.currentVersion : '—'}</td>
            {showActions && <td>{canDelete(item) && <ResourceDelete type={type} item={item} compact
              path={base + '/' + type + '/' + encodeURIComponent(item.code)} csrf={csrf}
              onDelete={() => { setFeedback('已删除「' + (item.name || textValue(item.config?.name) || (isScene ? '未命名规则场景' : item.code)) + '」。'); result.reload() }} />}</td>}
          </tr>)}</tbody>
        </table></TableScroll> : <Empty action={!filtered && (ruleConfiguration ? link(resourceHref(root, 'scenes'), '前往规则场景') : canCreate && newButton())}>{filtered ? '没有符合筛选条件的记录。' : '还没有已创建的' + metadata.label + '。'}</Empty>)}
      </Card>
      {!ruleConfiguration && <Card title="发布状态" className="secondary-span">
        <InfoPairs rows={[
          ['已发布', result.data?.filter(item => item.currentVersion).length ?? '—'],
          ['待首次发布', result.data?.filter(item => !item.currentVersion).length ?? '—'],
        ]} />
        <div className="card-footer">{link(root + nextModule[type][0], nextModule[type][1])}<ArrowUpRight size={16} aria-hidden="true" /></div>
      </Card>}
    </div>
  </>
}

function NewRuleConfiguration({ base, root, capabilities, navigate }: Pick<ListProps, 'base' | 'root' | 'capabilities' | 'navigate'>) {
  const dialog = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  const [open, setOpen] = useState(false)
  const [sceneCode, setSceneCode] = useState('')
  const scenesPath = base + '/scenes'
  const scenes = useLoad(signal => open ? collect<Resource>(scenesPath, signal) : Promise.resolve(undefined), open ? scenesPath : '')
  const editable = scenes.data?.filter(scene => permitted(scene.capabilities ?? capabilities, 'scene.edit'))
  const selected = editable?.find(scene => scene.code === sceneCode)

  function goTo(path: string) {
    dialog.current?.close()
    navigate(path)
  }

  return <>
    <Button primary onClick={() => {
      setSceneCode('')
      setOpen(true)
      dialog.current?.showModal()
    }}><FilePlus2 size={17} />新建规则配置</Button>
    <dialog className="dialog" ref={dialog} aria-labelledby={titleId} onClose={() => setOpen(false)}>
      <h2 id={titleId}>新建规则配置</h2>
      <form className="fields" onSubmit={event => {
        event.preventDefault()
        if (selected) goTo(resourceHref(root, 'scenes', selected.code, true))
      }}>
        {scenes.loading && <Loading label="正在加载规则场景" />}
        <ErrorNotice error={scenes.error} retry={scenes.reload} />
        {!!editable?.length && <Select label="规则场景" required value={sceneCode} onChange={event => setSceneCode(event.target.value)}>
          <option value="">请选择规则场景</option>
          {editable.map(scene => <option key={scene.code} value={scene.code}>{scene.name || '未命名规则场景'}</option>)}
        </Select>}
        {editable?.length === 0 && <Empty>当前没有可编辑的规则场景。</Empty>}
        <div className="dialog-actions">
          <Button onClick={() => dialog.current?.close()}>取消</Button>
          {editable?.length === 0 && permitted(capabilities, 'scene.create')
            ? <Button primary onClick={() => goTo(resourceHref(root, 'scenes', 'new'))}>新建规则场景</Button>
            : <Button primary type="submit" disabled={!selected}>开始配置</Button>}
        </div>
      </form>
    </dialog>
  </>
}

type EditorProps = ListProps & {
  routeCode: string
  tab: string
  setDirty: (dirty: boolean) => void
  initialPreview?: PreviewSettings
  carryPreview: (path: string, settings: PreviewSettings) => void
}

function ResourceDelete({ type, item, path, csrf, compact, disabled, dirty, onDelete }: {
  type: ResourceType; item: Resource; path: string; csrf: string; compact?: boolean; disabled?: boolean; dirty?: boolean; onDelete: () => void
}) {
  const label = resources[type].label
  const title = item.name || textValue(item.config?.name) || (type === 'scenes' ? '未命名规则场景' : item.code)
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
    case 'topics': return { ...shared, sections: [] }
    case 'rule-services': return { ...shared, scenes: [], parameters: [] }
    case 'data-services': return { ...shared, topicCode: '', topicVersion: 0, sections: [], parameters: [] }
  }
}

type EditorTab = readonly [id: string, name: string]

const sceneTabs: readonly EditorTab[] = [['overview', '基本信息'], ['scope', '数据范围']]
const ruleTabs: readonly EditorTab[] = [['logic', '逻辑规则'], ['style', '样式规则']]

export function isSceneRuleTab(tab: string) {
  return ruleTabs.some(([id]) => id === tab)
}

type Validation = { issues?: Issue[]; dependencies?: JsonObject[] | JsonObject }
type PublishAttempt = { key: string; body: { draftRevision: number; expectedCurrentVersion: number | null; changeNote: string } }

export function ResourceEditor(props: EditorProps) {
  const exists = props.routeCode !== 'new'
  const path = props.base + '/' + props.type + (exists ? '/' + encodeURIComponent(props.routeCode) : '')
  const result = useLoad(signal => exists ? admin<Resource>(path, { signal }) : Promise.resolve({
    code: '', currentVersion: null, draftRevision: 0, config: startingConfig(props.type),
  }), path)
  const label = props.ruleConfiguration ? '规则配置' : resources[props.type].label
  if (!result.data) return <>
    <PageHead title={exists ? label : '新建' + resources[props.type].label}
      breadcrumb={props.link(resourceHref(props.root, props.type, undefined, props.ruleConfiguration), label + '列表')} />
    {result.loading && <Loading />}
    <ErrorNotice error={result.error} retry={result.reload} />
  </>
  return <EditorBody {...props} initial={result.data} path={path} exists={exists} />
}

function EditorBody({ type, ruleConfiguration = false, initial, path, exists, base, root, tab, csrf, capabilities, setDirty, link, navigate, initialPreview, carryPreview }: EditorProps & {
  initial: Resource; path: string; exists: boolean
}) {
  const [saved, setSaved] = useState(initial)
  const [config, setConfig] = useState(initial.config ?? startingConfig(type))
  const [code, setCode] = useState(initial.code)
  const [previewSettings, setPreviewSettings] = useState<PreviewSettings>(initialPreview ?? { values: {}, section: '', limit: 100 })
  const [errors, setErrors] = useState<Set<string>>(new Set())
  const [busy, setBusy] = useState('')
  const [error, setError] = useState<unknown>()
  const [feedback, setFeedback] = useState('')
  const [latest, setLatest] = useState<Resource>()
  const [validation, setValidation] = useState<Validation>()
  const [changeNote, setChangeNote] = useState('')
  const attempt = useRef<PublishAttempt | undefined>(undefined)
  const publishDialog = useRef<HTMLDialogElement>(null)
  const previewVersions = useLoad(signal => exists ? loadVersions(path, signal) : Promise.resolve([]), path + '/versions')
  const tables = useLoad(signal => type === 'scenes' ? getTables(base, signal) : Promise.resolve([]), base + '/editor-tables/' + type)
  const resourceCapabilities = saved.capabilities ?? capabilities
  const capability = resources[type].capability
  const canEdit = permitted(resourceCapabilities, capability + (exists ? '.edit' : '.create'))
  const canPreview = (type === 'scenes' || type === 'topics') && (permitted(resourceCapabilities, capability + '.preview') || !exists && canEdit)
  const canPublish = exists && permitted(resourceCapabilities, capability + '.publish')
  const canDelete = type !== 'scenes' && exists && permitted(resourceCapabilities, capability + '.delete')
  const canGrant = exists && permitted(resourceCapabilities, capability + '.grant')
  const isService = type === 'rule-services' || type === 'data-services'
  const isScene = type === 'scenes'
  const isTopic = type === 'topics'
  const dirty = code !== saved.code || JSON.stringify(config) !== JSON.stringify(saved.config) || errors.size > 0
  const href = resourceHref(root, type, undefined, ruleConfiguration)
  const editorTabs: readonly EditorTab[] = isScene ? ruleConfiguration ? ruleTabs : sceneTabs
    : isTopic ? [['overview', '基本信息'], ['sections', '章节编排']] : [['overview', '基本信息'], ['bindings', '服务绑定']]
  const utilityTabs: EditorTab[] = []
  if (isScene && canPreview) utilityTabs.push(['preview', '应用效果'])
  if (exists) utilityTabs.push(['versions', '版本历史'])
  if (canGrant) utilityTabs.push(['grants', '授权'])
  const tabs = [...editorTabs, ...utilityTabs]
  const selectedTab = tabs.some(([id]) => id === tab) ? tab : editorTabs[0][0]
  const breadcrumbLabel = ruleConfiguration ? '规则配置列表' : resources[type].label + '列表'
  const previewActive = (isScene && selectedTab === 'preview') || (isTopic && selectedTab === 'sections')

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

  function updateResource(next: Resource) {
    setSaved(next)
    setConfig(next.config ?? config)
    setLatest(undefined)
    attempt.current = undefined
  }

  async function handleFailure(problem: unknown) {
    setError(problem)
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

  async function save() {
    if (busy || !canEdit) return
    if ((!isScene && !/^[A-Za-z0-9_-]+$/.test(code.trim())) || !textValue(config.name).trim()) {
      setError(new Error(isScene ? '请填写规则场景名称。' : '请填写名称，并为编码使用字母、数字、连字符或下划线。'))
      navigate(editorTabHref('overview'), { force: true })
      return
    }
    begin('save')
    try {
      const next = exists
        ? await admin<Resource>(path + '/draft', { method: 'PUT', csrf, body: { draftRevision: saved.draftRevision, config } })
        : await admin<Resource>(path, { method: 'POST', csrf, body: isScene ? { config } : { code: code.trim(), config } })
      const complete = { ...saved, ...next, config: next.config ?? config }
      updateResource(complete)
      if (!exists) {
        const nextPath = resourceHref(root, type, complete.code, isSceneRuleTab(selectedTab))
        carryPreview(nextPath, previewSettings)
        navigate(nextPath + '?tab=' + selectedTab, { replace: true, force: true })
      } else setFeedback(isScene ? '已保存。' : '已保存草稿修订 ' + complete.draftRevision + '。')
    } catch (problem) {
      await handleFailure(problem)
    } finally {
      setBusy('')
    }
  }

  async function openPublish() {
    if (busy || dirty || !canPublish) return
    begin('validate')
    try {
      const result = await admin<Validation>(path + '/validate', { method: 'POST', csrf, body: { draftRevision: saved.draftRevision } })
      setValidation(result)
      publishDialog.current?.showModal()
    } catch (problem) {
      await handleFailure(problem)
    } finally {
      setBusy('')
    }
  }

  async function submitPublish() {
    if (busy || dirty || !canPublish) return
    begin('publish')
    const body = { draftRevision: saved.draftRevision, expectedCurrentVersion: saved.currentVersion, changeNote: changeNote.trim() }
    if (JSON.stringify(attempt.current?.body) !== JSON.stringify(body)) attempt.current = { key: crypto.randomUUID(), body }
    try {
      const result = await admin<{ currentVersion?: number; version?: number }>(path + '/publish', {
        method: 'POST', csrf, key: attempt.current?.key, body,
      })
      const currentVersion = result.currentVersion ?? result.version ?? null
      setSaved(previous => ({ ...previous, currentVersion }))
      setChangeNote('')
      setValidation(undefined)
      attempt.current = undefined
      publishDialog.current?.close()
      setFeedback('已发布 v' + currentVersion + '。')
      previewVersions.reload()
    } catch (problem) {
      if (problem instanceof APIError && [403, 404, 409, 422].includes(problem.status)) publishDialog.current?.close()
      await handleFailure(problem)
    } finally {
      setBusy('')
    }
  }

  function editorTabHref(id: string) {
    return resourceHref(root, type, exists ? code : 'new', isSceneRuleTab(id)) + '?tab=' + id
  }

  function tabLink([id, name]: EditorTab) {
    const target = editorTabHref(id)
    return <a key={id} href={target} aria-current={selectedTab === id ? 'page' : undefined} onClick={event => {
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
      event.preventDefault()
      navigate(target, { force: true })
    }}>{name}</a>
  }

  const shared = { config, change: setConfig, readOnly: !canEdit || !!busy }
  const label = resources[type].label
  const displayName = textValue(config.name) || (exists ? isScene ? saved.name || label : code : '新建' + label)
  const description = exists ? isScene ? undefined : code
    : ruleConfiguration ? '为当前场景配置逻辑规则和样式规则。' : descriptions[type]
  return <FormValidityContext.Provider value={reportValidity}>
    <PageHead title={displayName} description={description} breadcrumb={link(href, breadcrumbLabel)}
      status={<>{dirty && <Badge tone="warning">未保存</Badge>}{saved.currentVersion ? <Badge tone="success">已发布 v{saved.currentVersion}</Badge> : exists && !isScene && <Badge>草稿</Badge>}{saved.status === 'disabled' && <Status status="disabled" />}</>}
      actions={<>
        <Assistant base={base} csrf={csrf} page={{ kind: capability, mode: exists ? canEdit ? 'edit' : 'view' : 'create', resourceCode: exists ? code : undefined, tab: selectedTab }}
          draftRevision={exists ? saved.draftRevision : undefined} config={isScene && canEdit ? config : undefined}
          apply={isScene && canEdit ? setConfig : undefined} />
        {canEdit && <Button onClick={() => void save()} disabled={!dirty || !!busy || errors.size > 0} primary={!canPublish || dirty}><Save size={16} />{busy === 'save' ? '正在保存…' : isScene ? '保存' : '保存草稿'}</Button>}
        {canPublish && <Button primary={!dirty} onClick={() => void openPublish()} disabled={dirty || !!busy}><Rocket size={16} />{busy === 'validate' ? '正在校验…' : '发布版本'}</Button>}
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
      </>} />
    {isScene ? <div className="route-tabs scene-editor-navigation">
      <nav aria-label={ruleConfiguration ? '规则配置页签' : '规则场景页签'}>
        {editorTabs.map(item => tabLink(item))}
      </nav>
      <nav className="scene-editor-utilities" aria-label="场景相关功能">
        {utilityTabs.map(item => tabLink(item))}
        {tabLink(ruleConfiguration ? ['overview', '查看场景信息'] : ['logic', '配置此场景的规则'])}
      </nav>
    </div> : <nav className="route-tabs" aria-label={label + '页签'}>{tabs.map(item => tabLink(item))}</nav>}
    <ErrorNotice error={error} />
    {feedback && <Success>{feedback}</Success>}
    {isScene && saved.issues?.length && !dirty ? <IssueList issues={saved.issues} /> : null}
    {isScene && errors.size > 0 && <p className="field-error" role="status">请修正表单中标记的问题。</p>}
    {latest && <Card title="核对最新草稿" className="conflict-card" actions={<>
      <Button onClick={() => {
        if (window.confirm('将保留当前表单，并以最新草稿修订为保存基础。请先核对下方配置。')) {
          setSaved(latest)
          setLatest(undefined)
          setError(undefined)
        }
      }}>保留表单并使用最新修订</Button>
      <Button onClick={() => {
        if (window.confirm('放弃本地编辑并加载最新草稿？')) {
          updateResource(latest)
          setError(undefined)
        }
      }}>加载最新草稿</Button>
    </>}>
      <p>最新草稿修订 {latest.draftRevision} · {latest.currentVersion ? '已发布 v' + latest.currentVersion : '尚未发布'}</p>
      {latest.config && <JsonView value={latest.config} label="最新草稿配置" />}
    </Card>}
    <div className={'bento ' + (isTopic && selectedTab === 'sections' ? 'topic-bento' : '')}>
      <div className={isScene ? 'full-span' : isTopic && selectedTab === 'sections' ? 'secondary-span' : 'primary-span'} hidden={['preview', 'versions', 'grants'].includes(selectedTab)}>
        <div hidden={selectedTab !== 'overview'}>
          <Card title="基本信息"><OverviewFields {...shared} type={type} code={code} setCode={setCode} isNew={!exists} /></Card>
        </div>
        {isScene && <>
          <div hidden={selectedTab !== 'scope'}><Card title="数据范围">
            {tables.loading && <Loading label="正在读取可用结果表" />}
            <ErrorNotice error={tables.error} retry={tables.reload} />
            <SceneDatasets {...shared} tables={tables.data ?? []} loadFieldValues={loadFieldValues} />
          </Card></div>
          <div hidden={selectedTab !== 'logic'}><Card title="逻辑规则"><SceneAgentRules {...shared} style={false} savedConfig={saved.config} /></Card></div>
          <div hidden={selectedTab !== 'style'}><Card title="样式规则"><SceneAgentRules {...shared} style savedConfig={saved.config} /></Card></div>
        </>}
        {isTopic && <div hidden={selectedTab !== 'sections'}><Card title="章节编排"><TopicFields {...shared} base={base} /></Card></div>}
        {(type === 'rule-services' || type === 'data-services') && <div hidden={selectedTab !== 'bindings'}><Card title="服务绑定"><ServiceFields {...shared} base={base} type={type} /></Card></div>}
      </div>
      {!isScene && !['preview', 'versions', 'grants'].includes(selectedTab) && !(isTopic && selectedTab === 'sections') && <div className="secondary-span card-stack">
        <Card title="草稿与发布">
          <InfoPairs rows={[
            ['草稿修订', saved.draftRevision || '未保存'],
            ['当前发布', saved.currentVersion ? 'v' + saved.currentVersion : '待发布'],
          ]} />
          <IssueList issues={saved.issues} />
          {!!errors.size && <p className="field-error">请修正表单中标记的问题。</p>}
          {exists && <div className="card-footer">{link(editorTabHref('versions'), '查看版本历史')}<GitBranch size={16} aria-hidden="true" /></div>}
        </Card>
      </div>}
      {(isScene || isTopic) && canPreview && <div className={isTopic ? 'primary-span' : 'full-span'} hidden={!previewActive}>
        <Preview type={type} base={base} path={path} csrf={csrf} active={previewActive}
          config={config} draftRevision={saved.draftRevision || undefined} dirty={dirty} formInvalid={errors.size > 0} versions={previewVersions.data} settings={previewSettings} setSettings={setPreviewSettings} />
      </div>}
      {selectedTab === 'versions' && <Versions type={type} path={path} csrf={csrf} saved={saved} dirty={dirty} versions={previewVersions}
        onRestore={updateResource} onError={setError} />}
      {selectedTab === 'grants' && canGrant && <ObjectGrants label={label} path={path} base={base} csrf={csrf} />}
    </div>
    <dialog className="dialog" ref={publishDialog} aria-labelledby="publish-heading" onCancel={event => {
      if (busy === 'publish') event.preventDefault()
    }}>
      <h2 id="publish-heading">发布{label}</h2>
      <p className="muted">{isScene ? '将发布当前已保存的配置。' : '发布将使用草稿修订 ' + saved.draftRevision + '。'}当前版本 {saved.currentVersion ? 'v' + saved.currentVersion : '尚未发布'}。</p>
      {validation && <Success><CheckCircle2 size={15} />配置校验通过。</Success>}
      <IssueList issues={validation?.issues} />
      {validation?.dependencies && <JsonView value={validation.dependencies} label="发布依赖" />}
      <TextArea label="变更说明" rows={3} value={changeNote} disabled={busy === 'publish'} onChange={event => setChangeNote(event.target.value)} />
      <ErrorNotice error={error} />
      <div className="dialog-actions">
        <Button onClick={() => publishDialog.current?.close()} disabled={busy === 'publish'}>返回编辑</Button>
        <Button primary onClick={() => void submitPublish()} disabled={busy === 'publish'}>{busy === 'publish' ? '正在发布…' : '确认发布'}</Button>
      </div>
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

function Versions({ path, type, csrf, saved, dirty, versions, onRestore, onError }: {
  path: string; type: ResourceType; csrf: string; saved: Resource; dirty: boolean; versions: ReturnType<typeof useLoad<Version[]>>
  onRestore: (resource: Resource) => void; onError: (error: unknown) => void
}) {
  const [selected, setSelected] = useState<number>()
  const [left, setLeft] = useState('draft')
  const [comparison, setComparison] = useState<JsonObject>()
  const [candidate, setCandidate] = useState<JsonObject>()
  const [busy, setBusy] = useState('')
  const active = versions.data?.find(item => item.version === selected)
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
    setBusy('restore')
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

  async function retire() {
    if (!active || !window.confirm('下线版本 v' + active.version + '？仍有有效引用时服务会拒绝该操作。')) return
    setBusy('retire')
    onError(undefined)
    try {
      await admin(path + '/versions/' + active.version + '/retire', { method: 'POST', csrf, body: { reason: '通过版本历史下线' } })
      versions.reload()
    } catch (error) {
      onError(error)
    } finally {
      setBusy('')
    }
  }

  return <>
    <Card title="版本历史" className="primary-span">
      {versions.loading && <Loading />}
      <ErrorNotice error={versions.error} retry={versions.reload} />
      {versions.data && (versions.data.length ? <TableScroll label="版本历史"><table>
        <thead><tr><th scope="col">版本</th><th scope="col">状态</th><th scope="col">发布时间</th><th scope="col">变更说明</th></tr></thead>
        <tbody>{versions.data.map(version => <tr key={version.version}>
          <td><button type="button" className="text-button" aria-pressed={selected === version.version} onClick={() => {
            setSelected(version.version)
            setComparison(undefined)
            setCandidate(undefined)
          }}><GitCommitHorizontal size={16} />v{version.version}</button></td>
          <td><Status status={version.status} /></td><td>{formatTime(version.publishedAt)}</td><td>{version.changeNote || '—'}</td>
        </tr>)}</tbody>
      </table></TableScroll> : <Empty>首次发布后，版本记录会显示在这里。</Empty>)}
    </Card>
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
          <Button disabled={!!busy || left === String(active.version)} onClick={() => void compare()}>比较差异</Button>
          {canRestore && <Button disabled={!!busy || dirty} onClick={() => void restore(false)}>检查恢复</Button>}
          {canRetire && active.status === 'historical' && <Button disabled={!!busy} onClick={() => void retire()}>下线版本</Button>}
        </div>
      </div>
    </Card>}
    {comparison && <Card title="版本差异" className="full-span"><JsonView value={comparison} label="版本差异" /></Card>}
    {candidate && <Card title="恢复候选与诊断" className="full-span" actions={<Button primary disabled={!!busy || dirty} onClick={() => void restore(true)}>恢复为新草稿</Button>}>
      <JsonView value={candidate} label="恢复候选与诊断" />
    </Card>}
    {active?.config && <Card title={'版本 v' + active.version + ' 配置'} className="full-span"><JsonView value={active.config} label="版本配置" /></Card>}
  </>
}
