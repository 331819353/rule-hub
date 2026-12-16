import { useIndicator } from './Motion'
import { type MouseEvent, type ReactNode, useRef, useState } from 'react'
import { Blocks, ChevronDown, Database, Layers3, Network, Settings2, Workflow, Table2, DatabaseZap, BookOpen, SlidersHorizontal, GitBranch, Library, Boxes, Box, FlaskConical, History, ListTree, Waypoints, Bug, ListChecks, BookMarked, Braces, GitCompare, KeyRound, Users, ScrollText, type LucideIcon } from 'lucide-react'
import { admin, collect, permitted, recordPath, withBase, type Resource } from './api'
import { Badge, Button, Card, Empty, ErrorNotice, Loading, PageHead, SearchInput, TableScroll, useLoad } from './ui'
import { TopicAPIDocumentPanel } from './TopicAPIDocument'

export type CenterProps = {
  base: string; root: string; csrf: string; capabilities?: string[]
  link: (href: string, label: string) => ReactNode
  navigate: (href: string, options?: {force?: boolean}) => void
  setDirty: (value: boolean) => void
  query: URLSearchParams
}

// 路由、菜单和默认落点使用同一份权限表，旧链接继续指向原编辑器。
const areas: [string, typeof Database, [string, string, ...string[]][]][] = [
  ['数据中心', Database, [['sources', '数据源管理', 'source.read'], ['datasets', '数据集目录', 'source.read']]],
  ['分析中心', Layers3, [['scenes', '分析单元', 'scene.read'], ['rule-configurations', '规则配置', 'scene.read'],
    ['topics', '分析主题', 'topic.read'], ['versions', '版本管理', 'scene.read', 'topic.read', 'conclusionService.read']]],
  ['算子中心', Blocks, [['operators', '内置算子', 'scene.read'], ['custom-operators', '自订算子', 'scene.read'],
    ['compositions', '组合算子', 'scene.read'], ['operator-tests', '算子测试', 'scene.read'], ['operator-versions', '版本管理', 'scene.read']]],
  ['数据加工', Workflow, [['flows', '加工流程', 'scene.read'], ['designer', '可视化编排', 'scene.read'],
    ['debug', '执行调试', 'scene.read'], ['runs', '执行记录', 'scene.read']]],
  ['数据服务', Network, [['service-catalog', '数据目录', 'topic.read'], ['parameter-assets', '参数与输出契约', 'parameter.manage', 'source.read', 'topic.read'],
    ['service-versions', '版本与发布', 'topic.read'], ['api-keys', '服务授权', 'apiKey.manage']]],
  ['系统管理', Settings2, [['members', '成员', 'user.read'], ['logs', '日志', 'audit.read', 'callLog.read']]],
]
export const navModules = areas.flatMap(([area, , pages]) => pages.map(([key, label, ...permissions]) => ({area, key, label, permissions})))

/** 折叠后各入口仍有独立图标和名称。每个键直接对应权限表中的页面。 */
const symbols: Record<string, LucideIcon> = {
  sources: DatabaseZap, datasets: Table2, scenes: Layers3, 'rule-configurations': SlidersHorizontal,
  topics: BookOpen, versions: GitBranch, operators: Library, 'custom-operators': Box,
  compositions: Boxes, 'operator-tests': FlaskConical, 'operator-versions': History, flows: ListTree,
  designer: Waypoints, debug: Bug, runs: ListChecks, 'service-catalog': BookMarked,
  'parameter-assets': Braces, 'service-versions': GitCompare, 'api-keys': KeyRound, members: Users, logs: ScrollText,
}

/** 分组高度独立变化。收起分组同时移出 Tab 顺序，窄栏直接显示所有已获授权的链接。 */
export function CenterNav({current, capabilities, follow, compact}: {
  current: string; capabilities?: string[]; compact: boolean
  follow: (event: MouseEvent<HTMLAnchorElement>, address: string) => void
}) {
  const [opened, setOpened] = useState<Record<string, boolean>>({})
  const nav = useRef<HTMLElement>(null)
  useIndicator(nav, current)
  return <nav className="center-nav" ref={nav}>{areas.map(([area, Icon], index) => {
    const pages = navModules.filter(page => page.area === area && page.permissions.some(p => permitted(capabilities, p)))
    if (!pages.length) return null
    const active = pages.some(p => p.key === current)
    const key = area + (active ? '-active' : '')
    const open = compact || (opened[key] ?? (active || index < 2))
    return <section key={area} aria-label={area} data-active={active}>
      <button type="button" aria-expanded={open} aria-controls={'nav-' + index}
        onClick={() => setOpened(old => ({...old, [key]: !open}))}>
        <Icon size={19} aria-hidden />{area}<ChevronDown size={16} aria-hidden /></button>
      <div className="nav-group" id={'nav-' + index} inert={!open} aria-hidden={!open} data-open={open}>
        <div>{pages.map(({key,label}) => {
          const Symbol = symbols[key]
          return <a key={key} href={withBase('/'+key)} aria-current={current === key ? 'page' : undefined}
            aria-label={compact ? area + ' · ' + label : undefined} title={compact ? area + ' · ' + label : undefined}
            onClick={e => follow(e, '/'+key)}><Symbol size={18} aria-hidden /><span>{label}</span></a>
        })}</div>
      </div>
    </section>
  })}</nav>
}

/** 服务入口只引用发布主题的真实对外契约，文档管理沿用主题发布权限。 */
export function ServiceCatalog({base, csrf, link, capabilities, output, navigation}: CenterProps & {output?: boolean; navigation?: ReactNode}) {
  const adminAccess=permitted(capabilities,'apiKey.manage')
  const usage=useLoad(signal=>adminAccess ? admin<{items:{topicCode:string;scope:string;calls:number}[]}>('/api-keys/metrics',{signal}) : Promise.resolve({items:[]}),base+adminAccess)
  const consumers=useLoad(signal=>adminAccess ? collect<{name:string;revokedAt?:string;topics:Record<string,string>}>('/api-keys',signal) : Promise.resolve([]),base+adminAccess)
  const result = useLoad(signal => collect<Resource>('/catalog/topics',signal), base)
  const [search,setSearch] = useState('')
  const [selected,setSelected] = useState('')
  const rows = result.data?.filter(r => r.currentVersion && (output || r.apiCallable) &&
    [r.code,r.name,r.description].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  const topicPath = (item: Resource) => (item.scope ? recordPath(item.scope) : base)+'/topics/'+encodeURIComponent(item.code)
  const picked = rows?.find(r => topicPath(r) === selected)
  return <>
    <PageHead title={output ? '参数与输出契约' : '数据目录'} description={output ? '核对发布版本的入参、输出结构、错误与调用示例。' : '按已开放结论接口的分析主题查找服务。'}
      actions={permitted(capabilities, 'callLog.read') && link('/logs','调用记录')} />
    {navigation}
    <Card className="service-list" icon={output?Braces:BookMarked} title={output ? '主题契约' : '可调用服务'} actions={<SearchInput label="搜索主题" placeholder="名称、编码或说明" value={search} onChange={e=>setSearch(e.target.value)} />}>
      <ErrorNotice error={usage.error || consumers.error}/>
      {result.loading && <Loading/>}<ErrorNotice error={result.error} retry={result.reload}/>
      {rows && (!rows.length ? <Empty action={link('/topics','查看分析主题')}>没有符合条件的已发布主题。</Empty> :
        <TableScroll label="服务目录"><table><thead><tr><th>主题</th><th>生效版本</th><th>说明</th>{adminAccess&&<th className="numeric">近 24 小时调用 / 授权方</th>}<th>调用与授权</th></tr></thead>
          <tbody>{rows.map(r => <tr aria-selected={selected===topicPath(r)} key={topicPath(r)}><td>{link(topicPath(r)+'?tab=outputs',r.name || r.code)}<small className="subline">{r.code}</small></td>
            <td><Badge tone="primary">v{r.currentVersion}</Badge> {r.apiCallable ? '已开放' : '未开放'}</td><td>{r.description || '—'}</td>
            {adminAccess&&<td className="numeric">{usage.data?.items.filter(m=>m.scope===r.scope&&m.topicCode===r.code).reduce((n,m)=>n+m.calls,0)??'—'} 次
              <small className="subline">{consumers.data?.filter(k=>!k.revokedAt&&k.topics?.[r.code]===r.scope).map(k=>k.name).join('、')||'暂无有效授权'}</small></td>}
            <td><div className="actions">{r.apiCallable && <Button aria-expanded={selected===topicPath(r)} onClick={()=>setSelected(selected===topicPath(r)?'':topicPath(r))}><BookOpen size={16} aria-hidden />{selected===topicPath(r)?'收起':'查看契约'}</Button>}
              {link(topicPath(r)+'?tab=outputs','预览与发布')}{link(topicPath(r)+'?tab=versions','版本差异')}{permitted(capabilities,'apiKey.manage') && link('/api-keys','服务授权')}</div></td>
          </tr>)}</tbody></table></TableScroll>)}
    </Card>
    {picked && <TopicAPIDocumentPanel key={selected} path={selected} csrf={csrf} version={picked.currentVersion}/>}
  </>
}
