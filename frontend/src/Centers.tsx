import { useIndicator } from './Motion'
import { type MouseEvent, type ReactNode, useRef, useState } from 'react'
import { Blocks, ChevronDown, Database, Layers3, Network, Settings2, Workflow, Table2, DatabaseZap, BookOpen, GitBranch, Library, Boxes, Box, FlaskConical, History, ListTree, Waypoints, Bug, ListChecks, Braces, GitCompare, KeyRound, Users, ScrollText, type LucideIcon } from 'lucide-react'
import { permitted, withBase } from './api'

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
  ['分析中心', Layers3, [['scenes', '分析单元', 'scene.read'],
    ['topics', '分析主题', 'topic.read'], ['versions', '版本管理', 'scene.read', 'topic.read', 'conclusionService.read']]],
  ['算子中心', Blocks, [['operators', '内置算子', 'scene.read'], ['custom-operators', '自订算子', 'scene.read'],
    ['compositions', '组合算子', 'scene.read'], ['operator-tests', '算子测试', 'scene.read'], ['operator-versions', '版本管理', 'scene.read']]],
  ['数据加工', Workflow, [['flows', '加工流程', 'scene.read'], ['designer', '可视化编排', 'scene.read'],
    ['debug', '执行调试', 'scene.read'], ['runs', '执行记录', 'scene.read']]],
  ['数据服务', Network, [['service-versions', 'Release 管理', 'topic.read'], ['api-keys', '服务授权', 'apiKey.manage'],
    ['parameter-assets', '统一参数', 'parameter.manage', 'source.read', 'topic.read']]],
  ['系统管理', Settings2, [['members', '成员', 'user.read'], ['logs', '日志', 'audit.read', 'callLog.read']]],
]
export const navModules = areas.flatMap(([area, , pages]) => pages.map(([key, label, ...permissions]) => ({area, key, label, permissions})))

/** 折叠后各入口仍有独立图标和名称。每个键直接对应权限表中的页面。 */
const symbols: Record<string, LucideIcon> = {
  sources: DatabaseZap, datasets: Table2, scenes: Layers3,
  topics: BookOpen, versions: GitBranch, operators: Library, 'custom-operators': Box,
  compositions: Boxes, 'operator-tests': FlaskConical, 'operator-versions': History, flows: ListTree,
  designer: Waypoints, debug: Bug, runs: ListChecks,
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
