import { ArrowRight, History, ChevronDown, ChevronRight, LogOut, Menu, PanelLeftClose, PanelLeftOpen, UserRound, X } from 'lucide-react'
import { StrictMode, useCallback, useEffect, useRef, useState, type MouseEvent, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { APIError, admin, adminPath, collect, formatTime, permitted, recordPath, resources, stripBase, textValue, withBase, type ResourceType, type Session, type Version } from './api'
import { APIKeys } from './APIKeys'
import type { PreviewSettings } from './Preview'
import { NewRuleConfiguration, ResourceEditor, ResourceList, isSceneRuleTab, resourceHref } from './Resources'
import { Sources } from './Sources'
import { ParameterAssets } from './ParameterAssets'
import { SharedTopicAPIDocument } from './TopicAPIDocument'
import { ActivityLogs, Users } from './WorkspaceAdmin'
import { Badge, Button, Card, ConfirmDialog, Empty, ErrorNotice, Loading, PageHead, SearchInput, Select, Status, SubPageTitle, TableScroll, Tabs, useLoad } from './ui'
import { Brand, PLATFORM_DESCRIPTION, PLATFORM_TITLE } from './Brand'
import './theme.css'
import './styles.css'
import './management.css'
import './topic.css'
import './editor.css'
import './shell.css'
import './centers.css'
import './motion.css'
import { usePageMotion } from './Motion'
import { CenterNav, navModules, ServiceCatalog } from './Centers'
import { DatasetCatalog } from './DatasetCatalog'
import { Studio } from './Studio'
import brandMark from '../favicon.svg'
import ruleLayers from './assets/rule-layers.jpg'

function locationHref() {
  return stripBase(window.location.pathname) + window.location.search
}

function decode(segment: string) {
  try { return decodeURIComponent(segment) } catch { return '' }
}

function editorLocation(url: URL) {
  const path = isSceneRuleTab(url.searchParams.get('tab') ?? '')
    ? url.pathname.replace(/^((?:\/(?:records|workspaces)\/[^/]+)?)\/scenes(\/[^/]+)\/?$/, '$1/rule-configurations$2')
    : url.pathname
  if (/^(?:\/(?:records|workspaces)\/[^/]+)?\/rule-configurations\/new\/?$/.test(path)) {
    return path + '?scene=' + encodeURIComponent(url.searchParams.get('scene') ?? '')
  }
  // 数据集和流程编辑器通过查询参数选择对象，同页切换也需要确认未保存改动。
  if (/\/(datasets|designer|debug|operator-tests|custom-operators|compositions)$/.test(path)) return path+url.search
  return path
}

type NavigateOptions = { replace?: boolean; force?: boolean }
type DiscardRequest = { proceed: () => void; cancel?: () => void }

const managementModules = ['api-keys', 'versions', 'members', 'logs'].map(key => navModules.find(m => m.key === key)!)

function canNavigate(module: { permissions: string[] }, capabilities: string[] | undefined) {
  return module.permissions.some(permission => permitted(capabilities, permission))
}

function App() {
  const [href, setHref] = useState(locationHref)
  const currentHref = useRef(href)
  // 正常导航和前进后退均建立独立的编排编辑器。首次保存只补上定位编码，不能丢失试算结果。
  const [studioVisit, setStudioVisit] = useState(0)
  // 下级页面（带 breadcrumb 的 PageHead）上报的标题，顶栏显示为「上级页面 › 此标题」。
  const [subTitle, setSubTitle] = useState<string>()
  const dirty = useRef(false)
  const [sessionRevision, setSessionRevision] = useState(0)
  const [actionError, setActionError] = useState<unknown>()
  const [discardRequest, setDiscardRequest] = useState<DiscardRequest>()
  const main = usePageMotion(href)
  const [collapsed, setCollapsed] = useState(false)
  const [mobile, setMobile] = useState(() => matchMedia('(max-width: 820px)').matches)
  const compact = collapsed && !mobile
  const [menu, setMenu] = useState(false)
  const menuTrigger = useRef<HTMLButtonElement>(null)
  const sidebar = useRef<HTMLElement>(null)
  const [previewHandoff, setPreviewHandoff] = useState<{ path: string; settings: PreviewSettings }>()
  const probed = useLoad(signal => admin<Session>('/session', { signal }), String(sessionRevision))
  const session = probed.data
  const route = new URL(href, window.location.origin)
  const segments = route.pathname.split('/').filter(Boolean).map(decode)
  const hasScope = segments[0] === 'workspaces' || segments[0] === 'records'
  const pathScope = hasScope ? segments[1] : undefined
  const scope = pathScope ?? session?.contentScope
  const pageSegments = hasScope ? segments.slice(2) : segments
  const currentKey = pageSegments[0] || 'sources'
  const detail = pageSegments[1]
  const tab = route.searchParams.get('tab') || (currentKey === 'rule-configurations' ? 'workflow' : 'overview')
  const isScene = currentKey === 'scenes' || currentKey === 'rule-configurations'
  const ruleConfiguration = currentKey === 'rule-configurations' || currentKey === 'scenes' && !!detail && isSceneRuleTab(tab)
  const currentModule = currentKey === 'result-tables' ? 'sources'
    : ruleConfiguration ? 'rule-configurations' : currentKey
  const platformHome = currentKey === 'platform' || currentKey === 'callers'
  const managementPage = platformHome || managementModules.some(module => module.key === currentKey)

  const setDirty = useCallback((value: boolean) => { dirty.current = value }, [])
  const dismissMenu = useCallback(() => {
    setMenu(false)
    menuTrigger.current?.focus()
  }, [])

  // 桌面窄栏与移动抽屉互斥。监听断点切换，保持焦点和导航状态相符。
  useEffect(() => {
    const narrow = getComputedStyle(document.documentElement).getPropertyValue('--mobile-breakpoint').trim()
    const viewport = window.matchMedia(`(max-width: ${narrow})`)
    function updateLayout() {
      setMobile(viewport.matches)
      if (!viewport.matches) setMenu(false)
    }
    updateLayout()
    viewport.addEventListener('change', updateLayout)
    return () => viewport.removeEventListener('change', updateLayout)
  }, [])

  useEffect(() => {
    if (!menu) return
    const frame = window.requestAnimationFrame(() => {
      const target = sidebar.current?.querySelector<HTMLAnchorElement>('a[aria-current="page"]:not([inert] *)') ??
        sidebar.current?.querySelector<HTMLElement>('button, a:not([inert] *)')
      target?.focus()
    })
    function handleMenuKey(event: KeyboardEvent) {
      if (event.defaultPrevented || document.querySelector('dialog:modal')) return
      if (event.key === 'Escape') {
        event.preventDefault()
        dismissMenu()
      }
      if (event.key === 'Tab') {
        const links = sidebar.current?.querySelectorAll<HTMLElement>('a:not([inert] *), button')
        const last = links?.[links.length - 1]
        if (last && document.activeElement === (event.shiftKey ? menuTrigger.current : last)) {
          event.preventDefault()
          const target = event.shiftKey ? last : menuTrigger.current
          target?.focus()
        }
      }
    }
    window.addEventListener('keydown', handleMenuKey)
    return () => {
      window.cancelAnimationFrame(frame)
      window.removeEventListener('keydown', handleMenuKey)
    }
  }, [menu, dismissMenu])

  const navigate = useCallback(function navigate(next: string, options: NavigateOptions = {}) {
    if (next === currentHref.current) return
    if (!options.force && dirty.current) {
      setDiscardRequest({ proceed: () => navigate(next, { ...options, force: true }) })
      return
    }
    setDiscardRequest(undefined)
    const method = options.replace ? 'replaceState' : 'pushState'
    const previousPath = new URL(currentHref.current, window.location.origin).pathname
    window.history[method](null, '', withBase(next))
    currentHref.current = next
    setHref(next)
    setStudioVisit(value => value + 1)
    setMenu(false)
    const nextPath = new URL(next, window.location.origin).pathname
    setPreviewHandoff(previous => previous?.path === nextPath ? previous : undefined)
    if (nextPath !== previousPath || /\/(datasets|custom-operators|compositions)$/.test(nextPath)) {
      window.scrollTo(0, 0)
      window.requestAnimationFrame(() => document.getElementById('main-content')?.focus({ preventScroll: true }))
    }
  }, [])

  useEffect(() => {
    function onPop() {
      const next = locationHref()
      const previous = new URL(currentHref.current, window.location.origin)
      const nextRoute = new URL(next, window.location.origin)
      function applyLocation() {
        currentHref.current = next
        setHref(next)
        setStudioVisit(value => value + 1)
        setMenu(false)
        setPreviewHandoff(previous => previous?.path === nextRoute.pathname ? previous : undefined)
      }
      if (dirty.current && editorLocation(previous) !== editorLocation(nextRoute)) {
        setDiscardRequest({
          proceed: applyLocation,
          cancel: () => window.history.pushState(null, '', withBase(currentHref.current)),
        })
        return
      }
      setDiscardRequest(undefined)
      applyLocation()
    }
    function beforeUnload(event: BeforeUnloadEvent) {
      if (!dirty.current) return
      event.preventDefault()
      event.returnValue = true
    }
    window.addEventListener('popstate', onPop)
    window.addEventListener('beforeunload', beforeUnload)
    return () => {
      window.removeEventListener('popstate', onPop)
      window.removeEventListener('beforeunload', beforeUnload)
    }
  }, [])

  useEffect(() => {
    if (!session) return
    if (!segments.length) {
      const entry = navModules.find(module => canNavigate(module, session.capabilities))?.key || 'sources'
      navigate('/' + entry, { replace: true, force: true })
    } else if (currentKey === 'result-tables') {
      navigate((pathScope ? recordPath(pathScope) : '') + '/sources', { replace: true, force: true })
    }
  }, [session, segments.length, currentKey, pathScope, navigate])

  function follow(event: MouseEvent<HTMLAnchorElement>, address: string, keepForm = false) {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return
    event.preventDefault()
    if (menu && address === currentHref.current) dismissMenu()
    navigate(address, { force: keepForm })
  }

  function link(address: string, label: string) {
    const url = new URL(address, window.location.origin)
    return <a href={withBase(address)} onClick={event => follow(event, address, editorLocation(url) === editorLocation(route))} aria-current={address === href || (!url.search && url.pathname === '/' + currentKey && tab === 'overview' && !detail) ? 'page' : undefined}>{label}</a>
  }

  async function logout() {
    if (!session) return
    setActionError(undefined)
    try {
      await admin('/auth/logout', { method: 'POST', csrf: session.csrfToken, body: {} })
      setSessionRevision(value => value + 1)
      navigate('/', { force: true, replace: true })
    } catch (error) {
      setActionError(error)
    }
  }

  function requestLogout() {
    if (dirty.current) setDiscardRequest({ proceed: () => void logout() })
    else void logout()
  }

  if (!session) {
    const loginError = probed.error
    const isUnauthorized = loginError instanceof APIError && loginError.status === 401
    // 只在服务明确提供本地登录时展示样例身份，企业登录及原页面回跳保持一致。
    const localLogin = isUnauthorized && loginError.body.details?.localLogin === true
    const loginHref = withBase(adminPath + '/auth/login?returnTo=' + encodeURIComponent(withBase(href)))
    return <main className="login-shell">
      <Card className="login-card">
        <img className="login-art" src={ruleLayers} alt="" width={704} height={704} />
        <div className="login-content">
          <div className="login-heading">
            <div className="login-brand-row">
              <img className="brand-symbol" src={brandMark} alt="" width={42} height={42} />
              <h1>{PLATFORM_TITLE}</h1>
            </div>
            <p className="muted">{PLATFORM_DESCRIPTION}</p>
          </div>
          {probed.loading && <Loading label="正在检查登录状态" />}
          {localLogin ? <div className="local-login">
            <a className="button button-primary login-action" href={loginHref + '&account=secondary'}>
              本地用户登录<ArrowRight size={17} aria-hidden="true" />
            </a>
            <a className="button login-action" href={loginHref + '&account=primary'}>使用本地主账号</a>
            <small className="muted">本地测试环境 · 登录后可在右上角查看当前角色</small>
          </div> : isUnauthorized && <a className="button button-primary login-action" href={loginHref}>
            使用海尔 IAM 登录<ArrowRight size={17} aria-hidden="true" />
          </a>}
          {!probed.loading && !isUnauthorized && <ErrorNotice error={probed.error} retry={probed.reload} />}
        </div>
      </Card>
    </main>
  }

  const root = pathScope ? recordPath(pathScope) : ''
  const base = scope ? recordPath(scope) : ''
  const capabilities = session.capabilities
  const management = managementModules.filter(module => canNavigate(module, capabilities))
  const managementKey = platformHome ? management[0]?.key : currentKey

  /** 将刚保存的新流程固定到可重开的地址。离开后到达的响应不得改写其他页面的地址。 */
  function locateSavedFlow(code: string) {
    if (href !== currentHref.current || route.searchParams.has('code') || route.searchParams.has('run')) return
    const next = route.pathname + '?code=' + encodeURIComponent(code)
    window.history.replaceState(null, '', withBase(next))
    currentHref.current = next
    setHref(next)
  }

  function renderWorkspace() {
    const common = { base, root, csrf: session!.csrfToken, capabilities, link, navigate }
    const page = navModules.find(m => m.key === currentModule)
    const center = {...common, query:route.searchParams, setDirty}
    if (page && !canNavigate(page,capabilities)) return <Card><Empty kind="denied">当前账号没有此页面的访问权限。</Empty></Card>
    if (currentKey === 'datasets') return <DatasetCatalog {...center} key={href}/>
    if (page?.area === '算子中心' || page?.area === '数据加工') return <Studio {...center} page={currentKey} title={page.label} key={studioVisit} locateSavedFlow={locateSavedFlow}/>
    if (currentKey === 'service-versions') return <VersionIndex services link={link} key={currentKey}/>
    if (currentKey === 'service-catalog') return <ServiceCatalog {...center}/>
    const contracts = <Tabs active={tab} label="参数与输出契约">{link('/parameter-assets','统一参数')}{link('/parameter-assets?tab=output','输出契约')}</Tabs>
    if (currentKey === 'parameter-assets' && tab === 'output') return <ServiceCatalog {...center} output navigation={contracts}/>
    // 数据源管理与数据集目录各自独立，经侧栏进入，页内不再放互相跳转的标签页。
    if (currentKey === 'sources' || currentKey === 'result-tables') return <Sources {...common} httpApiEnabled={session!.httpApiEnabled === true} haierIAMConfigured={session!.haierIAMConfigured === true}
      sourceId={currentKey === 'sources' ? detail : undefined} key={base + '/' + (detail || '')} />
    if (currentKey === 'parameter-assets') return <ParameterAssets base={base} csrf={session!.csrfToken}
      canManage={permitted(capabilities, 'parameter.manage')} canTransfer={session!.user.role === 'admin'} navigation={contracts} key={base} />
    if (managementPage) {
      if (!management.some(module => module.key === managementKey)) return <Card><Empty kind="denied">当前账号没有此管理页面的访问权限。</Empty></Card>
      switch (managementKey) {
        case 'api-keys': return <APIKeys csrf={session!.csrfToken} />
        case 'versions': return <VersionIndex link={link} />
        case 'members': return <Users csrf={session!.csrfToken} userId={session!.user.userId} />
        case 'logs': return <ActivityLogs />
      }
    }
    if (currentKey === 'services' && (detail === 'data-services' || detail === 'rule-services')) {
      return <Card><Empty action={link(root + '/services/conclusion-services', '打开结论服务')}>
        {detail === 'rule-services' ? '规则服务已停止提供，对外输出仅保留结论服务。' : '数据输出已停止提供，对外输出仅保留结论服务。'}
      </Empty></Card>
    }
    if (isScene || currentKey === 'topics' || currentKey === 'services') {
      const type: ResourceType = currentKey === 'services'
        ? 'conclusion-services'
        : ruleConfiguration ? 'rule-configurations' : isScene ? 'scenes' : 'topics'
      const code = currentKey === 'services' ? pageSegments[2] : detail
      const editorProps = { ...common, setDirty, initialPreview: previewHandoff?.path === route.pathname ? previewHandoff.settings : undefined,
        carryPreview: (path: string, settings: PreviewSettings) => setPreviewHandoff({ path, settings }) }
      if (ruleConfiguration && code === 'new') {
        return <NewRuleConfiguration {...editorProps} sceneCode={route.searchParams.get('scene') ?? ''} key={base} />
      }
      const group = ruleConfiguration ? 'rule-configurations' : type
      return code ? <ResourceEditor {...editorProps} type={type} ruleConfiguration={ruleConfiguration} routeCode={code} tab={tab} key={base + '/' + group + '/' + code} />
        : <ResourceList {...common} type={type} ruleConfiguration={ruleConfiguration} key={base + '/' + group} />
    }
    return <Card><Empty action={link('/sources', '返回数据源')}>页面不存在。</Empty></Card>
  }

  const displayName = session.user.displayName || session.user.name || session.user.email || session.user.userId
  const activePage = navModules.find(m => m.key === (platformHome ? managementKey : currentModule))
  return <div className="app-shell" data-compact={compact}>
    <a className="skip-link" href="#main-content">跳至主内容</a>
    <header className="topbar">
      <div className="topbar-brand"><Button ref={menuTrigger} className="mobile-toggle icon-button" aria-label={menu ? '关闭导航' : '打开导航'}
        aria-expanded={menu} aria-controls="workspace-navigation" onClick={() => menu ? dismissMenu() : setMenu(true)}>
        {menu ? <X size={20} /> : <Menu size={20} />}
      </Button><Brand compact href="/sources" onNavigate={event => follow(event, '/sources')} /></div>
      {!mobile && <div className="workspace-location">
        <Button className="icon-button sidebar-toggle" aria-controls="workspace-navigation"
          aria-label={compact ? '展开侧栏' : '收起侧栏'} aria-expanded={!compact} onClick={() => setCollapsed(value => !value)}>
          {compact ? <PanelLeftOpen size={19} /> : <PanelLeftClose size={19} />}
        </Button>
        {/* 顶栏只显示上级页面：导航页本身只显示页名；下级页面显示可点击的导航页 › 当前页标题。 */}
        {activePage && <span>{subTitle ? <>{link('/' + activePage.key, activePage.label)}<ChevronRight size={15} aria-hidden /><strong>{subTitle}</strong></>
          : <strong>{activePage.label}</strong>}</span>}
      </div>}
      <div className="topbar-actions" inert={menu || undefined}>
        <AccountMenu displayName={displayName} user={session.user} scope={scope} onLogout={requestLogout} />
      </div>
    </header>
    <div className="workspace-shell">
      <div className="navigation-scrim" aria-hidden="true" onClick={dismissMenu} />
      <aside ref={sidebar} id="workspace-navigation" className={'sidebar ' + (menu ? 'sidebar-open' : '')} aria-label="主导航" inert={mobile && !menu}>
        <CenterNav compact={compact} current={platformHome ? managementKey || '' : currentModule} capabilities={capabilities} follow={follow}/>
      </aside>
      <main ref={main} data-module={currentModule} tabIndex={-1} id="main-content" className="main-content" inert={menu || undefined}>
        <ErrorNotice error={actionError} />
        <SubPageTitle.Provider value={setSubTitle}>{renderWorkspace()}</SubPageTitle.Provider>
      </main>
    </div>
    <ConfirmDialog open={!!discardRequest} title="放弃未保存的改动？"
      description="当前表单的改动尚未保存。" confirmLabel="放弃改动" danger
      onConfirm={() => { setDiscardRequest(undefined); discardRequest?.proceed() }}
      onDismiss={() => { setDiscardRequest(undefined); discardRequest?.cancel?.() }} />
  </div>
}

function AccountMenu({ displayName, user, scope, onLogout }: {
  displayName: string
  user: Session['user']
  scope?: string
  onLogout: () => void
}) {
  const details = useRef<HTMLDetailsElement>(null)
  useEffect(() => {
    function closeOutside(event: PointerEvent) {
      if (details.current?.open && event.target instanceof Node && !details.current.contains(event.target)) details.current.open = false
    }
    document.addEventListener('pointerdown', closeOutside)
    return () => document.removeEventListener('pointerdown', closeOutside)
  }, [])
  return <details className="account" ref={details} onKeyDown={event => {
    if (event.key === 'Escape' && event.currentTarget.open) {
      event.currentTarget.open = false
      event.currentTarget.querySelector('summary')?.focus()
      event.preventDefault()
    }
  }} onBlur={event => {
    if (!event.currentTarget.contains(event.relatedTarget)) event.currentTarget.open = false
  }}>
    <summary aria-label="账号菜单"><span className="avatar"><UserRound size={16} aria-hidden="true" /></span><span className="account-name">{displayName}</span><ChevronDown size={14} aria-hidden="true" /></summary>
    <div className="account-menu"><strong>{displayName}</strong>
      <small>角色：{user.role === 'admin' ? '管理员' : '普通用户'}</small>
      <small>账号 ID：<code>{user.userId}</code></small>
      {scope && <small>工作空间：<code>{scope}</code></small>}
      {user.email && <small>{user.email}</small>}
      <Button onClick={onLogout}><LogOut size={16} aria-hidden="true" />退出登录</Button>
    </div>
  </details>
}

type VersionRecord = Version & {
  code?: string; objectType?: string; name?: string; scope: string
  publishedByName?: string; publishedByAccount?: string
  publisherCurrentBinding?: { account: string; name?: string }
}

const friendlyAccountLabels: Record<string, string> = {
  primary: '本地管理员',
  secondary: '本地协作成员',
  user_support_a: '本地管理员',
  user_support_b: '本地协作成员',
}

function ReleasePublisher({ version }: { version: VersionRecord }) {
  const { publishedBy, publishedByName, publishedByAccount, publisherCurrentBinding } = version
  const rawActor = publishedByName || publishedByAccount || publishedBy || ''
  const friendly = friendlyAccountLabels[rawActor] ? `${friendlyAccountLabels[rawActor]}（${rawActor}）` : (rawActor || '历史记录未留存')
  return <>{friendly}
    {publishedByName && publishedByAccount && publishedByName !== publishedByAccount && <small className="subline">{publishedByAccount}</small>}
    {publisherCurrentBinding && <small className="subline">当前绑定 {[publisherCurrentBinding.name, publisherCurrentBinding.account].filter(Boolean).join(' · ')}</small>}
  </>
}

function VersionIndex({ link, services }: { services?: boolean; link: (href: string, label: string) => ReactNode }) {
  const result = useLoad(signal => collect<VersionRecord>('/catalog/versions', signal), '/catalog/versions')
  const [search, setSearch] = useState('')
  const [kindFilter, setKindFilter] = useState('all')
  const [statusFilter, setStatusFilter] = useState('all')
  const allValid = result.data?.filter(item => services ? item.objectType === 'topic' : item.objectType !== 'conclusionService')
  const visible = allValid?.filter(item => {
    if (kindFilter !== 'all' && item.objectType !== kindFilter) return false
    if (statusFilter !== 'all' && item.status !== statusFilter) return false
    if (search.trim()) {
      const q = search.trim().toLowerCase()
      return [item.code, item.name, item.changeNote, item.publishedBy, item.publishedByName].some(value => value?.toLowerCase().includes(q))
    }
    return true
  })
  const filtered = Boolean(search.trim() || kindFilter !== 'all' || statusFilter !== 'all')
  return <>
    <PageHead title={services ? "版本与发布" : "版本记录"} help={services ? "查看主题发布记录。打开主题可核对输出、比较历史并切换版本。" : "统一检索分析单元、规则配置与分析主题的发布历史及当前生效状态。"} actions={services && link("/topics","管理与发布主题")} />
    <Card icon={History} className="versions-index" title="发布历史" actions={<>
      <SearchInput label="筛选版本" value={search} placeholder="按名称、编码或变更说明筛选" onChange={event => setSearch(event.target.value)} />
      {!services && <Select label="对象类型" value={kindFilter} onChange={event => setKindFilter(event.target.value)}>
        <option value="all">全部类型</option>
        <option value="scene">分析单元</option>
        <option value="ruleConfiguration">规则配置</option>
        <option value="topic">分析主题</option>
      </Select>}
      <Select label="版本状态" value={statusFilter} onChange={event => setStatusFilter(event.target.value)}>
        <option value="all">全部状态</option>
        <option value="current">当前生效</option>
        <option value="historical">历史版本</option>
        <option value="retired">已下线</option>
      </Select>
    </>}>
      {result.loading && <Loading />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {visible && (visible.length ? <TableScroll label="发布历史"><table>
        <thead><tr><th scope="col">对象</th><th className="numeric" scope="col">版本</th><th scope="col">状态</th><th scope="col">发版人</th><th scope="col">发布时间</th><th scope="col">变更说明</th></tr></thead>
        <tbody>{visible.map((item, index) => {
          const type: ResourceType | undefined = item.objectType === 'ruleConfiguration'
            ? 'rule-configurations'
            : (Object.entries(resources) as [ResourceType, { capability: string; label: string }][]).find(([k, metadata]) => k !== 'rule-configurations' && metadata.capability === item.objectType)?.[0]
          const typeLabel = item.objectType === 'ruleConfiguration' ? '规则配置' : type ? resources[type].label : item.objectType
          return <tr key={index}>
            <td>{type && item.code ? link(resourceHref(recordPath(item.scope), type, item.code, type === 'rule-configurations'), item.name || item.code) : textValue(item.code)}
              <small className="subline">{typeLabel}{item.code && item.name ? ` · ${item.code}` : ''}</small></td>
            <td className="numeric"><Badge>v{item.version}</Badge></td><td><Status status={item.status} /></td><td><ReleasePublisher version={item} /></td><td>{formatTime(item.publishedAt)}</td><td className="table-description">{item.changeNote || '—'}{type && item.code && <div className="actions">{link(resourceHref(recordPath(item.scope), type, item.code, type==='rule-configurations')+'?tab=versions','比较与切换')}{services&&link(recordPath(item.scope)+'/topics/'+encodeURIComponent(item.code)+'?tab=outputs','输出与发布')}</div>}</td>
          </tr>
        })}</tbody>
      </table></TableScroll> : <Empty>{filtered ? '没有符合筛选条件的版本。' : '还没有已发布版本。'}</Empty>)}
    </Card>
  </>
}

const root = document.getElementById('root')
if (root) createRoot(root).render(<StrictMode>
  {stripBase(window.location.pathname).startsWith('/topic-api-docs/') ? <SharedTopicAPIDocument /> : <App />}
</StrictMode>)
