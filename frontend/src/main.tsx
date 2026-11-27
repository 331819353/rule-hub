import { Blocks, ChevronDown, Database, FileSliders, FileText, GitBranch, Layers3, LogOut, Menu, Network, PanelTop, Settings2, SquareTerminal, UserRound, UsersRound, X } from 'lucide-react'
import { StrictMode, useCallback, useEffect, useRef, useState, type MouseEvent, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { APIError, admin, adminPath, collect, formatTime, permitted, resources, spacePath, textValue, type ResourceType, type Session, type Tenant, type Version } from './api'
import { Callers } from './Callers'
import type { PreviewSettings } from './Preview'
import { ResourceEditor, ResourceList, isSceneRuleTab, resourceHref } from './Resources'
import { Sources } from './Sources'
import { ResultTables } from './ResultTables'
import { AcceptInvitation, ActivityLogs, Members, PlatformAdmin } from './WorkspaceAdmin'
import { Assistant } from './Assistant'
import { Badge, Button, Card, Empty, ErrorNotice, Loading, PageHead, Status, TableScroll, useLoad } from './ui'
import './styles.css'

function locationHref() {
  return window.location.pathname + window.location.search
}

function decode(segment: string) {
  try { return decodeURIComponent(segment) } catch { return '' }
}

function editorPath(path: string) {
  return path.replace(/^(\/workspaces\/[^/]+)\/(?:scenes|rule-configurations)(\/[^/]+)\/?$/, '$1/scenes$2')
}

type NavigateOptions = { replace?: boolean; force?: boolean }

const navModules = [
  { key: 'sources', label: '数据源', icon: Database, permissions: ['source.read'] },
  { key: 'scenes', label: resources.scenes.label, icon: Layers3, permissions: ['scene.read'] },
  { key: 'rule-configurations', label: '规则配置', icon: FileSliders, permissions: ['scene.read'] },
  { key: 'topics', label: '主题', icon: Network, permissions: ['topic.read'] },
  { key: 'services', label: '对外服务', icon: PanelTop, permissions: ['ruleService.read', 'dataService.read'] },
  { key: 'callers', label: '调用方', icon: SquareTerminal, permissions: ['caller.read'] },
  { key: 'versions', label: '版本', icon: GitBranch, permissions: ['scene.read', 'topic.read', 'ruleService.read', 'dataService.read'] },
  { key: 'members', label: '成员', icon: UsersRound, permissions: ['member.read'] },
  { key: 'logs', label: '日志', icon: FileText, permissions: ['audit.read', 'callLog.read'] },
]

function App() {
  const [href, setHref] = useState(locationHref)
  const currentHref = useRef(href)
  const dirty = useRef(false)
  const [sessionRevision, setSessionRevision] = useState(0)
  const [workspaceSession, setWorkspaceSession] = useState<Session>()
  const [actionError, setActionError] = useState<unknown>()
  const [menu, setMenu] = useState(false)
  const [previewHandoff, setPreviewHandoff] = useState<{ path: string; settings: PreviewSettings }>()
  const probed = useLoad(signal => admin<Session>('/session', { signal }), String(sessionRevision))
  const session = workspaceSession ?? probed.data
  const route = new URL(href, window.location.origin)
  const segments = route.pathname.split('/').filter(Boolean).map(decode)
  const pathTenant = segments[0] === 'workspaces' ? segments[1] : undefined
  const tenant = session?.tenants?.find(item => item.tenantId === (pathTenant ?? session.tenantId))
  const currentKey = segments[2] || 'sources'
  const tab = route.searchParams.get('tab') || (currentKey === 'rule-configurations' ? 'logic' : 'overview')
  const isScene = currentKey === 'scenes' || currentKey === 'rule-configurations'
  const ruleConfiguration = currentKey === 'rule-configurations' || currentKey === 'scenes' && !!segments[3] && isSceneRuleTab(tab)
  const activeModule = ruleConfiguration ? 'rule-configurations' : currentKey

  const setDirty = useCallback((value: boolean) => { dirty.current = value }, [])
  const mayLeave = useCallback(() => !dirty.current || window.confirm('当前表单有未保存改动。放弃改动并离开？'), [])

  const navigate = useCallback((next: string, options: NavigateOptions = {}) => {
    if (next === currentHref.current || !options.force && !mayLeave()) return
    const method = options.replace ? 'replaceState' : 'pushState'
    const previousPath = new URL(currentHref.current, window.location.origin).pathname
    window.history[method](null, '', next)
    currentHref.current = next
    setHref(next)
    setMenu(false)
    const nextPath = new URL(next, window.location.origin).pathname
    setPreviewHandoff(previous => previous?.path === nextPath ? previous : undefined)
    if (nextPath !== previousPath) {
      window.scrollTo(0, 0)
      window.requestAnimationFrame(() => document.getElementById('main-content')?.focus({ preventScroll: true }))
    }
  }, [mayLeave])

  useEffect(() => {
    function onPop() {
      const next = locationHref()
      const oldPath = new URL(currentHref.current, window.location.origin).pathname
      const newPath = new URL(next, window.location.origin).pathname
      if (editorPath(oldPath) !== editorPath(newPath) && !mayLeave()) {
        window.history.pushState(null, '', currentHref.current)
        return
      }
      currentHref.current = next
      setHref(next)
      setMenu(false)
      setPreviewHandoff(previous => previous?.path === newPath ? previous : undefined)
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
  }, [mayLeave])

  useEffect(() => {
    if (!session || pathTenant || !session.tenantId || segments.length) return
    const entry = navModules.find(module => module.permissions.some(permission => permitted(session.capabilities, permission)))?.key || 'sources'
    navigate('/workspaces/' + encodeURIComponent(session.tenantId) + '/' + entry, { replace: true, force: true })
  }, [session, pathTenant, segments.length, navigate])

  function follow(event: MouseEvent<HTMLAnchorElement>, address: string, keepForm = false) {
    if (event.button !== 0 || event.metaKey || event.ctrlKey || event.altKey || event.shiftKey) return
    event.preventDefault()
    navigate(address, { force: keepForm })
  }

  function link(address: string, label: string) {
    const url = new URL(address, window.location.origin)
    return <a href={address} onClick={event => follow(event, address, editorPath(url.pathname) === editorPath(route.pathname))} aria-current={address === href ? 'page' : undefined}>{label}</a>
  }

  async function changeTenant(next: string) {
    if (!session || !next || next === tenant?.tenantId || !mayLeave()) return
    setActionError(undefined)
    try {
      const active = await admin<{ tenantId: string; role: string; capabilities: string[] }>('/session/tenant', {
        method: 'POST', csrf: session.csrfToken, body: { tenantId: next },
      })
      setWorkspaceSession({ ...session, tenantId: active.tenantId, capabilities: active.capabilities })
      const entry = navModules.find(module => module.key === activeModule && module.permissions.some(permission => permitted(active.capabilities, permission)))
        ?? navModules.find(module => module.permissions.some(permission => permitted(active.capabilities, permission)))
      navigate('/workspaces/' + encodeURIComponent(active.tenantId) + '/' + (entry?.key || 'sources'), { force: true })
    } catch (error) {
      setActionError(error)
    }
  }

  async function logout() {
    if (!session || !mayLeave()) return
    setActionError(undefined)
    try {
      await admin('/auth/logout', { method: 'POST', csrf: session.csrfToken, body: {} })
      setWorkspaceSession(undefined)
      setSessionRevision(value => value + 1)
      navigate('/', { force: true, replace: true })
    } catch (error) {
      setActionError(error)
    }
  }

  if (!session) {
    const isUnauthorized = probed.error instanceof APIError && probed.error.status === 401
    const targetPath = route.pathname.startsWith('/workspaces/') || segments[0] === 'invitations' || segments[0] === 'platform' ? href : '/'
    return <div className="login-shell">
      <div className="login-brand"><Brand /></div>
      <Card className="login-card">
        <span className="login-icon"><Blocks size={28} /></span>
        <h1>登录规则管理平台</h1>
        <p className="muted">进入工作区后，管理数据源、规则和发布版本。</p>
        {probed.loading && <Loading label="正在检查登录状态" />}
        {isUnauthorized && <div className="actions">
          <a className="button button-primary" href={adminPath + '/auth/login?returnTo=' + encodeURIComponent(targetPath)}>使用统一身份登录</a>
          {segments[0] === 'invitations' && <a className="button" href={adminPath + '/auth/login?account=secondary&returnTo=' + encodeURIComponent(targetPath)}>以本地样例用户登录</a>}
        </div>}
        {!probed.loading && !isUnauthorized && <ErrorNotice error={probed.error} retry={probed.reload} />}
      </Card>
    </div>
  }

  const root = tenant ? '/workspaces/' + encodeURIComponent(tenant.tenantId) : ''
  const base = tenant ? spacePath(tenant.tenantId) : ''
  const capabilities = session.capabilities ?? []
  const available = navModules.filter(module => module.permissions.some(permission => permitted(capabilities, permission)))
  const firstService = permitted(capabilities, 'ruleService.read') ? 'rule-services' : 'data-services'
  const inResourceEditor = ((isScene || currentKey === 'topics') && !!segments[3]) || (currentKey === 'services' && !!segments[4])
  const assistantKind = currentKey === 'sources' ? 'dataSource' : isScene ? 'scene' : currentKey === 'topics' ? 'topic'
    : currentKey === 'versions' ? 'version' : currentKey === 'services' ? firstService === 'rule-services' ? 'ruleService' : 'dataService' : 'workspace'

  function renderWorkspace() {
    if (segments[0] === 'platform' && session?.user.platformRole === 'platform_admin') {
      return <PlatformAdmin csrf={session.csrfToken} refreshSession={async () => {
        setWorkspaceSession(await admin<Session>('/session'))
      }} />
    }
    if (segments[0] === 'invitations' && segments[1]) return <AcceptInvitation csrf={session!.csrfToken} id={segments[1]} />
    if (!tenant) return <Card><Empty>{pathTenant ? '该工作区不可访问。可使用页头的租户选择器进入其他工作区。' : '当前账号没有有效的工作区。'}</Empty></Card>
    const common = { base, root, csrf: session!.csrfToken, capabilities, link, navigate }
    if (currentKey === 'sources') return <Sources {...common} haierIAMConfigured={session!.haierIAMConfigured === true}
      sourceId={segments[3]} key={tenant.tenantId + '/' + (segments[3] || '')} />
    if (currentKey === 'result-tables' && permitted(capabilities, 'resultTable.manage')) return <ResultTables {...common}
      tableId={segments[3]} userId={session!.user.userId} sourceId={route.searchParams.get('sourceId') || undefined}
      key={base + '/result-tables/' + (segments[3] || '')} />
    if (currentKey === 'callers') return <Callers {...common} callerId={segments[3]} key={tenant.tenantId + '/' + (segments[3] || '')} />
    if (currentKey === 'versions') return <VersionIndex {...common} key={tenant.tenantId} />
    if (currentKey === 'members') return <Members {...common} key={tenant.tenantId} />
    if (currentKey === 'logs') return <ActivityLogs {...common} key={tenant.tenantId} />
    if (isScene || currentKey === 'topics' || currentKey === 'services') {
      const type: ResourceType = currentKey === 'services'
        ? (segments[3] === 'data-services' ? 'data-services' : segments[3] === 'rule-services' ? 'rule-services' : firstService)
        : isScene ? 'scenes' : 'topics'
      const code = currentKey === 'services' ? segments[4] : segments[3]
      return code ? <ResourceEditor {...common} type={type} ruleConfiguration={ruleConfiguration} routeCode={code} tab={tab} setDirty={setDirty}
        initialPreview={previewHandoff?.path === route.pathname ? previewHandoff.settings : undefined}
        carryPreview={(path, settings) => setPreviewHandoff({ path, settings })} key={base + '/' + type + '/' + code} />
        : <ResourceList {...common} type={type} ruleConfiguration={ruleConfiguration} key={base + '/' + (ruleConfiguration ? 'rule-configurations' : type)} />
    }
    return <Card><Empty action={root && link(root + '/sources', '返回数据源')}>此工作区页面不存在。</Empty></Card>
  }

  const displayName = session.user.displayName || session.user.name || session.user.email || session.user.userId
  return <div className="app-shell">
    <a className="skip-link" href="#main-content">跳至主内容</a>
    <header className="topbar">
      <div className="topbar-brand"><Button className="mobile-toggle icon-button" aria-label={menu ? '关闭导航' : '打开导航'} aria-expanded={menu} onClick={() => setMenu(!menu)}>{menu ? <X size={20} /> : <Menu size={20} />}</Button><Brand /></div>
      <div className="topbar-actions">
        {base && !inResourceEditor && <Assistant key={route.pathname} base={base} csrf={session.csrfToken}
          page={{ kind: assistantKind, mode: currentKey === 'sources' && segments[3] ? segments[3] === 'new' ? 'create' : 'view' : 'list',
            sourceId: currentKey === 'sources' && segments[3] !== 'new' ? segments[3] : undefined }} />}
        <label className="tenant-select">
          <span className="sr-only">切换工作区</span>
          <select value={tenant?.tenantId ?? ''} onChange={event => void changeTenant(event.target.value)}>
            {!tenant && <option value="">选择工作区</option>}
            {session.tenants?.map(item => <option key={item.tenantId} value={item.tenantId}>{tenantName(item)}</option>)}
          </select><ChevronDown size={15} aria-hidden="true" />
        </label>
        <details className="account">
          <summary aria-label="账号菜单"><span className="avatar"><UserRound size={17} /></span><span className="account-name">{displayName}</span><ChevronDown size={14} /></summary>
          <div className="account-menu"><strong>{displayName}</strong>
            {session.user.email && <small>{session.user.email}</small>}
            <Button onClick={() => void logout()}><LogOut size={16} />退出登录</Button>
          </div>
        </details>
      </div>
    </header>
    <div className="workspace-shell">
      <aside className={'sidebar ' + (menu ? 'sidebar-open' : '')} aria-label="工作区导航">
        <div className="sidebar-title">工作区</div>
        <nav>{root && available.map(module => {
          const address = root + '/' + module.key + (module.key === 'services' ? '/' + firstService : '')
          return <a key={module.key} href={address} aria-current={activeModule === module.key ? 'page' : undefined} onClick={event => follow(event, address)}>
            <module.icon size={18} aria-hidden="true" /><span>{module.label}</span>
          </a>
        })}{session.user.platformRole === 'platform_admin' && <a href="/platform" aria-current={segments[0] === 'platform' ? 'page' : undefined}
          onClick={event => follow(event, '/platform')}><Settings2 size={18} aria-hidden="true" /><span>平台管理</span></a>}</nav>
      </aside>
      <main tabIndex={-1} id="main-content" className="main-content">
        <ErrorNotice error={actionError} />
        {renderWorkspace()}
      </main>
    </div>
  </div>
}

function tenantName(tenant: Tenant) {
  return tenant.name || tenant.code || tenant.tenantId
}

function Brand() {
  return <div className="brand">
    <span className="brand-symbol"><Blocks size={21} strokeWidth={2.2} aria-hidden="true" /></span>
    <span>规则管理平台</span>
  </div>
}

type VersionRecord = Version & { code?: string; objectType?: string; name?: string }

function VersionIndex({ base, root, link }: { base: string; root: string; link: (href: string, label: string) => ReactNode }) {
  const result = useLoad(signal => collect<VersionRecord>(base + '/versions', signal), base + '/versions')
  const [search, setSearch] = useState('')
  const visible = result.data?.filter(item => !search || [item.code, item.name, item.changeNote].some(value => value?.toLowerCase().includes(search.toLowerCase())))
  return <>
    <PageHead title="版本记录" description="查看工作区中已发布的场景、主题和对外服务版本。" />
    <Card title="发布历史" actions={<label className="search"><span className="sr-only">筛选版本</span><input type="search" value={search} placeholder="按编码或说明筛选" onChange={event => setSearch(event.target.value)} /></label>}>
      {result.loading && <Loading />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {visible && (visible.length ? <TableScroll label="工作区发布历史"><table>
        <thead><tr><th scope="col">对象</th><th scope="col">版本</th><th scope="col">状态</th><th scope="col">发布时间</th><th scope="col">变更说明</th></tr></thead>
        <tbody>{visible.map((item, index) => {
          const type = (Object.entries(resources) as [ResourceType, { capability: string; label: string }][]).find(([, metadata]) => metadata.capability === item.objectType)?.[0]
          return <tr key={index}>
            <td>{type && item.code ? link(resourceHref(root, type, item.code) + '?tab=versions', item.name || item.code) : textValue(item.code)}</td>
            <td><Badge>v{item.version}</Badge></td><td><Status status={item.status} /></td><td>{formatTime(item.publishedAt)}</td><td>{item.changeNote || '—'}</td>
          </tr>
        })}</tbody>
      </table></TableScroll> : <Empty>{search ? '没有符合筛选条件的版本。' : '工作区还没有已发布版本。'}</Empty>)}
    </Card>
  </>
}

const root = document.getElementById('root')
if (root) createRoot(root).render(<StrictMode><App /></StrictMode>)
