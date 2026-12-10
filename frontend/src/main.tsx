import { ArrowRight, ChevronDown, Database, FileSliders, Layers3, LogOut, Menu, Network, Settings2, UserRound, X } from 'lucide-react'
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
import { Badge, Button, Card, ConfirmDialog, Empty, ErrorNotice, Loading, PageHead, SearchInput, Select, Status, TableScroll, useLoad } from './ui'
import './theme.css'
import './styles.css'
import './management.css'
import './topic.css'
import './editor.css'
import './shell.css'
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
  return path
}

type NavigateOptions = { replace?: boolean; force?: boolean }
type DiscardRequest = { proceed: () => void; cancel?: () => void }

const workspaceModules = [
  { key: 'sources', label: '资产管理', icon: Database, permissions: ['source.read'] },
  { key: 'scenes', label: resources.scenes.label, icon: Layers3, permissions: ['scene.read'] },
  { key: 'rule-configurations', label: '规则配置', icon: FileSliders, permissions: ['scene.read'] },
  { key: 'topics', label: resources.topics.label, icon: Network, permissions: ['topic.read'] },
]

const managementModules = [
  { key: 'api-keys', label: 'API Key', permissions: ['apiKey.manage'] },
  { key: 'versions', label: '版本', permissions: ['scene.read', 'topic.read', 'conclusionService.read'] },
  { key: 'members', label: '成员', permissions: ['user.read'] },
  { key: 'logs', label: '日志', permissions: ['audit.read', 'callLog.read'] },
]

const navModules = [...workspaceModules, ...managementModules]

function canNavigate(module: { permissions: string[] }, capabilities: string[] | undefined) {
  return module.permissions.some(permission => permitted(capabilities, permission))
}

function App() {
  const [href, setHref] = useState(locationHref)
  const currentHref = useRef(href)
  const dirty = useRef(false)
  const [sessionRevision, setSessionRevision] = useState(0)
  const [actionError, setActionError] = useState<unknown>()
  const [discardRequest, setDiscardRequest] = useState<DiscardRequest>()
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
  const currentModule = ['parameter-assets', 'result-tables'].includes(currentKey) ? 'sources'
    : ruleConfiguration ? 'rule-configurations' : currentKey
  const platformHome = currentKey === 'platform' || currentKey === 'callers'
  const managementPage = platformHome || managementModules.some(module => module.key === currentKey)

  const setDirty = useCallback((value: boolean) => { dirty.current = value }, [])
  const dismissMenu = useCallback(() => {
    setMenu(false)
    menuTrigger.current?.focus()
  }, [])

  useEffect(() => {
    if (!menu) return
    const narrow = getComputedStyle(document.documentElement).getPropertyValue('--mobile-breakpoint').trim()
    const viewport = window.matchMedia(`(max-width: ${narrow})`)
    const frame = window.requestAnimationFrame(() => {
      const target = sidebar.current?.querySelector<HTMLAnchorElement>('a[aria-current="page"]') ??
        sidebar.current?.querySelector<HTMLAnchorElement>('a')
      target?.focus()
    })
    function handleMenuKey(event: KeyboardEvent) {
      if (event.defaultPrevented || document.querySelector('dialog:modal')) return
      if (event.key === 'Escape') {
        event.preventDefault()
        dismissMenu()
      }
      if (event.key === 'Tab') {
        const links = sidebar.current?.querySelectorAll('a')
        const last = links?.[links.length - 1]
        if (last && document.activeElement === (event.shiftKey ? menuTrigger.current : last)) {
          event.preventDefault()
          const target = event.shiftKey ? last : menuTrigger.current
          target?.focus()
        }
      }
    }
    function handleViewport() {
      if (!viewport.matches) setMenu(false)
    }
    window.addEventListener('keydown', handleMenuKey)
    viewport.addEventListener('change', handleViewport)
    return () => {
      window.cancelAnimationFrame(frame)
      window.removeEventListener('keydown', handleMenuKey)
      viewport.removeEventListener('change', handleViewport)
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
    setMenu(false)
    const nextPath = new URL(next, window.location.origin).pathname
    setPreviewHandoff(previous => previous?.path === nextPath ? previous : undefined)
    if (nextPath !== previousPath) {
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
    return <a href={withBase(address)} onClick={event => follow(event, address, editorLocation(url) === editorLocation(route))} aria-current={address === href ? 'page' : undefined}>{label}</a>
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
    const isUnauthorized = probed.error instanceof APIError && probed.error.status === 401
    const targetPath = href
    return <main className="login-shell">
      <Card className="login-card">
        <img className="login-art" src={ruleLayers} alt="" width={704} height={704} />
        <div className="login-content">
          <Brand compact />
          <div className="login-heading"><h1>登录规则管理平台</h1>
            <p className="muted">登录后管理数据源、统一参数、分析单元、规则配置与分析主题。</p>
          </div>
          {probed.loading && <Loading label="正在检查登录状态" />}
          {isUnauthorized && <a className="button button-primary login-action" href={withBase(adminPath + '/auth/login?returnTo=' + encodeURIComponent(withBase(targetPath)))}>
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
  const available = workspaceModules.filter(module => canNavigate(module, capabilities))
  const management = managementModules.filter(module => canNavigate(module, capabilities))
  const platformHref = '/platform'
  const managementKey = platformHome ? management[0]?.key : currentKey
  const managementTabs = management.map(module => ({ ...module, href: '/' + module.key }))

  function renderWorkspace() {
    const common = { base, root, csrf: session!.csrfToken, capabilities, link, navigate }
    const assetNavigation = <nav className="route-tabs" aria-label="资产管理页签">
      {link('/sources', '数据源')}{link('/parameter-assets', '参数管理')}
    </nav>
    if (currentKey === 'sources' || currentKey === 'result-tables') return <Sources {...common} haierIAMConfigured={session!.haierIAMConfigured === true}
      navigation={assetNavigation} sourceId={currentKey === 'sources' ? detail : undefined} key={base + '/' + (detail || '')} />
    if (currentKey === 'parameter-assets') return <ParameterAssets base={base} csrf={session!.csrfToken}
      canManage={permitted(capabilities, 'parameter.manage')} canTransfer={session!.user.role === 'admin'} navigation={assetNavigation} key={base} />
    if (managementPage) {
      if (!management.some(module => module.key === managementKey)) return <Card><Empty>当前账号没有此管理页面的访问权限。</Empty></Card>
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
  return <div className="app-shell">
    <a className="skip-link" href="#main-content">跳至主内容</a>
    <header className="topbar">
      <div className="topbar-brand"><Button ref={menuTrigger} className="mobile-toggle icon-button" aria-label={menu ? '关闭导航' : '打开导航'}
        aria-expanded={menu} aria-controls="workspace-navigation" onClick={() => menu ? dismissMenu() : setMenu(true)}>
        {menu ? <X size={20} /> : <Menu size={20} />}
      </Button><Brand href="/sources" onNavigate={event => follow(event, '/sources')} /></div>
      <div className="topbar-actions" inert={menu || undefined}>
        <AccountMenu displayName={displayName} user={session.user} scope={scope} onLogout={requestLogout} />
      </div>
    </header>
    <div className="workspace-shell">
      {menu && <div className="navigation-scrim" aria-hidden="true" onClick={dismissMenu} />}
      <aside ref={sidebar} id="workspace-navigation" className={'sidebar ' + (menu ? 'sidebar-open' : '')} aria-label="主导航">
        {available.length > 0 && <p className="sidebar-label">工作区</p>}
        <nav>{available.map(module => {
          const address = '/' + module.key
          return <a key={module.key} href={withBase(address)} aria-current={!managementPage && currentModule === module.key ? 'page' : undefined} onClick={event => follow(event, address)}>
            <module.icon size={18} aria-hidden="true" /><span>{module.label}</span>
          </a>
        })}{managementTabs.length > 0 && <a className="sidebar-management" href={withBase(platformHref)} aria-current={managementPage ? 'page' : undefined}
          onClick={event => follow(event, platformHref)}><Settings2 size={18} aria-hidden="true" /><span>平台管理</span></a>}</nav>
      </aside>
      <main tabIndex={-1} id="main-content" className="main-content" inert={menu || undefined}>
        <ErrorNotice error={actionError} />
        {managementPage && managementTabs.length > 0 && <nav className="route-tabs" aria-label="平台管理页签">
          {managementTabs.map(entry => <a key={entry.key} href={withBase(entry.href)} onClick={event => follow(event, entry.href)}
            aria-current={managementKey === entry.key ? 'page' : undefined}>{entry.label}</a>)}
        </nav>}
        {renderWorkspace()}
      </main>
    </div>
    <ConfirmDialog open={!!discardRequest} title="放弃未保存的改动？"
      description="当前表单的改动尚未保存。" confirmLabel="放弃改动" danger
      onConfirm={() => { setDiscardRequest(undefined); discardRequest?.proceed() }}
      onDismiss={() => { setDiscardRequest(undefined); discardRequest?.cancel?.() }} />
  </div>
}

function Brand({ compact = false, href, onNavigate }: { compact?: boolean; href?: string; onNavigate?: (event: MouseEvent<HTMLAnchorElement>) => void }) {
  const content = <>
    <img className="brand-symbol" src={brandMark} alt="" width={36} height={36} />
    <strong lang="en">Rule Hub</strong>
    {!compact && <span className="brand-name">规则管理平台</span>}
  </>
  if (href) {
    return <a className="brand" href={withBase(href)} onClick={onNavigate} title="返回首页（资产管理）" style={{ textDecoration: 'none', color: 'inherit' }}>
      {content}
    </a>
  }
  return <div className="brand">{content}</div>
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

function VersionIndex({ link }: { link: (href: string, label: string) => ReactNode }) {
  const result = useLoad(signal => collect<VersionRecord>('/catalog/versions', signal), '/catalog/versions')
  const [search, setSearch] = useState('')
  const [kindFilter, setKindFilter] = useState('all')
  const [statusFilter, setStatusFilter] = useState('all')
  const allValid = result.data?.filter(item => item.objectType !== 'conclusionService')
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
    <PageHead title="版本记录" description="统一检索分析单元、规则配置与分析主题的发布历史及当前生效状态。" />
    <Card title="发布历史" actions={<>
      <SearchInput label="筛选版本" value={search} placeholder="按名称、编码或变更说明筛选" onChange={event => setSearch(event.target.value)} />
      <Select label="对象类型" value={kindFilter} onChange={event => setKindFilter(event.target.value)}>
        <option value="all">全部类型</option>
        <option value="scene">分析单元</option>
        <option value="ruleConfiguration">规则配置</option>
        <option value="topic">分析主题</option>
      </Select>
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
            <td className="numeric"><Badge>v{item.version}</Badge></td><td><Status status={item.status} /></td><td><ReleasePublisher version={item} /></td><td>{formatTime(item.publishedAt)}</td><td className="table-description">{item.changeNote || '—'}</td>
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
