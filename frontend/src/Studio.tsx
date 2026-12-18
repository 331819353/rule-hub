import { Boxes, History } from 'lucide-react'
import { useState } from 'react'
import { admin, formatTime } from './api'
import { Badge, Card, ConfirmAction, Empty, ErrorNotice, Loading, PageHead, SearchInput, Select, TableScroll, useLoad } from './ui'
import type { CenterProps } from './Centers'
import { callArguments, matchArguments, OperatorTile } from './OperatorTile'
import type { OperatorCategory, OperatorEntry } from './operatorTypes'

type Version = {definition:{code:string;name:string;version:number;script?:string;flow?:Record<string,unknown>[]}; published:string;retired?:string;references:string[]}
type Index = {operators:OperatorEntry[];operatorCategories?:OperatorCategory[];versions:Version[]}
type Props = CenterProps & {page:string; title:string}
type Loaded = Props & {data:Index; reload:()=>void}
const stages:Record<string,string>={source:'来源',relation:'多列与明细运算',input:'明细与分组',aggregate:'聚合',formula:'跨期与双侧',scale:'单位换算',result:'结果处理',custom:'已发布'}

/**
 * 按业务词、方法、用途类别、阶段及应用样式搜索授权清单。
 * 类别名称来自后端 operatorCategories；搜索词也匹配类别名，与 Agent 检索接口口径一致。
 */
function Library({items,categories=[]}: {items:OperatorEntry[];categories?:OperatorCategory[]}){
  const [search,setSearch]=useState('')
  const [stage,setStage]=useState('')
  const [category,setCategory]=useState('')
  const categoryName=(key?:string)=>categories.find(c=>c.key===key)?.name||''
  const filtered=items.filter(o=>(!stage||stage===o.stage)&&(!category||category===o.category)&&[o.name,o.method,o.description,o.parameters,o.application,o.effect,...(o.arguments??[]).map(a=>a.name),categoryName(o.category)].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  return <Card icon={Boxes} title={'算子清单 · '+filtered.length} actions={<>
    <SearchInput label="查找算子" placeholder="名称、方法或参数" value={search} onChange={e=>setSearch(e.target.value)}/>
    <Select label="用途类别" value={category} onChange={e=>setCategory(e.target.value)}><option value="">全部类别</option>
      {categories.filter(c=>items.some(o=>o.category===c.key)).map(c=><option key={c.key} value={c.key} title={c.description}>{c.name}</option>)}</Select>
    <Select label="处理阶段" value={stage} onChange={e=>setStage(e.target.value)}><option value="">全部阶段</option>
      {Object.entries(stages).filter(([key])=>items.some(o=>o.stage===key)).map(([key,v])=><option key={key} value={key}>{v}</option>)}</Select></>}>
    <div className="hub-grid operator-grid">{filtered.map(o=><OperatorTile key={o.application} stage={o.stage} name={o.name} method={o.stage==='custom'?o.application:o.method} category={categoryName(o.category)} description={o.description}
      parameters={o.arguments?matchArguments(o.arguments,callArguments(o.application)):undefined} parameterText={o.arguments?undefined:o.parameters} example={o.application} effect={o.effect}/>)}</div>{!filtered.length&&<Empty kind="filter">没有匹配的算子。</Empty>}
  </Card>
}

/** 一个版本的内容：脚本原文，或组合算子的步骤。 */
function content(version: Version) {
  const {script,flow=[]}=version.definition
  return script ?? flow.map((step,i)=>`第 ${i+1} 步 `+JSON.stringify(step,null,2)).join('\n')
}

/** 自订算子与组合算子的历史版本，停用只影响新的编排。 */
function Versions({data,base,csrf,reload,root,link}: Loaded) {
  const [search,setSearch]=useState('')
  const [compare,setCompare]=useState<string[]>([])
  const key=(v:Version)=>v.definition.code+'/'+v.definition.version
  const versions=data.versions.filter(v=>[v.definition.name,v.definition.code].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  return <Card icon={History} title="已发布版本" help="勾选两项可并排比较。已发布的链路保留原定义。" actions={<SearchInput label="筛选版本" placeholder="名称或编码" value={search} onChange={e=>setSearch(e.target.value)}/>}>
    {compare.length===2&&<div className="hub-grid version-comparison" aria-live="polite">{data.versions.filter(v=>compare.includes(key(v))).map(v=><article className="hub-tile" key={key(v)}>
      <b>{v.definition.name} · v{v.definition.version}</b><span>{v.definition.flow?'组合算子':'自订算子'}</span><code className="hub-code">{content(v)}</code></article>)}</div>}
    {!versions.length?<Empty>没有符合条件的版本。</Empty>:<TableScroll label="算子版本"><table><thead><tr><th>比较</th><th>算子</th><th>编码与内容</th><th>发布时间</th><th>使用它的地方</th><th>操作</th></tr></thead><tbody>
      {versions.map(v=>{const d=v.definition;return <tr key={key(v)} aria-selected={compare.includes(key(v))}><td><input type="checkbox" aria-label={'比较 '+d.name+' v'+d.version} checked={compare.includes(key(v))} onChange={e=>setCompare(e.target.checked?[...compare.slice(-1),key(v)]:compare.filter(x=>x!==key(v)))}/></td>
        <td>{d.name} <Badge>v{d.version}</Badge><small className="subline">{d.flow?'组合算子 · '+d.flow.length+' 步':'自订算子 · Python 脚本'}</small></td>
        <td><code>{d.code}</code><details><summary>{d.flow?'查看步骤':'查看脚本'}</summary><code className="hub-code">{content(v)}</code></details></td>
        <td>{formatTime(v.published)}</td><td>{v.references?.join('、')||'—'}</td>
        <td>{v.retired?<><Badge>已停用</Badge><small className="subline">{formatTime(v.retired)}</small></>:<div className="actions">{link(root+(d.flow?'/compositions':'/custom-operators')+'?code='+encodeURIComponent(d.code),'查看与测试')}
          <ConfirmAction danger title="停用该算子版本？" description="新编排将无法选取这个版本。已发布的链路与组合算子封存了原定义，仍可执行。" confirmLabel="停用" pendingLabel="停用中" action={async()=>{
            await admin(base+'/studio/retire',{method:'POST',csrf,body:{ref:{code:d.code,version:d.version}}});reload()
          }}>停用</ConfirmAction></div>}</td></tr>})}</tbody></table></TableScroll>}
  </Card>
}

/** 内置算子清单与算子版本管理，共用一次经过权限投影的目录读取。 */
export function Studio(props: Props) {
  const {base,title,page}=props
  const index=useLoad(signal=>admin<Index>(base+'/studio',{signal}),base)
  if(!index.data)return index.loading?<Loading/>:<ErrorNotice error={index.error} retry={index.reload}/>
  return <>
    <PageHead title={title} help={page==='operators'?'人工与 Agent 使用同一份 Go 算子清单。可下推的查询由数据库执行，接口数据由 Go 按授权范围处理。':undefined}/>
    {page==='operators'?<Library items={index.data.operators.filter(o=>o.stage!=='custom')} categories={index.data.operatorCategories}/>:<Versions {...props} data={index.data} reload={index.reload}/>}
  </>
}
