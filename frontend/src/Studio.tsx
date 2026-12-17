import { Activity, Boxes, CheckCheck, CircleCheck, CircleX, ClipboardCheck, Database, Eye, FilePenLine, Gauge,
  GitBranch, GripVertical, History, ListFilter, Play, Plus, Rocket, Save, Sigma, SquareFunction, Table2, Workflow, type LucideIcon } from 'lucide-react'
import { ManagementMetrics } from './ManagementMetrics'
import { useEffect, useRef, useState } from 'react'
import { admin, APIError, formatTime } from './api'
import { numericColumn, Badge, Button, Card, ConfirmAction, Empty, ErrorNotice, Guidance, Loading, OrderButtons, PageHead, SearchInput, Select, Success, TableScroll, TextArea, TextInput, useLoad } from './ui'
import type { CenterProps } from './Centers'
import { BindingReport, ChainParameters, type ChainBinding, type ChainDictionary } from './ChainParameters'
import { TrialOverrides, trialOverrides, type TrialParameters } from './DatasetPreview'
import type { OperatorCategory, OperatorEntry } from './OperatorChainEditor'

type Spec = {code:string; name:string; description?:string; chain:string; unit?:string; precision:number; suffix?:string; expected?:string}
type Flow = Spec & {revision:number; updated:string; parents:string[]; output?:string}
type Version = {definition:{code:string;name:string;version:number;unit?:string;steps:unknown[]}; published:string;retired?:string;references:string[];application:string;chain:string}
type Run = {id:string; owner:string; at:string; spec:Spec; count:number; revision:number;mode:string; error?:string;published?:boolean;stats:{millis:number;sourceRows:number;sourceBytes:number;pages:number;rows:number;peakStateBytes:number;peakBufferBytes:number;peakTempBytes:number;apiBytes:number;reads:number}}
type Trial = {bindings?:ChainBinding[];run:Run;table?:{columns:{id:string;name:string;type:string}[];rows:unknown[][]};rows?:{object?:string[];period?:string;rank?:number;value:string;notice?:string;exact?:string}[];chain:string; trace?:Record<string,{Op:string;Input:number;Output:number;Nanos:number;StartedAt:number}>}
type Task = {job:string; status:string; message?:string; pages:number; rows:number; bytes:number; millis:number; peakTempBytes:number; result?:Trial}
/** 流量和临时占用均以二进制单位显示，小响应保留精确字节数。 */
function bytesLabel(n:number){return n>=1048576?(n/1048576).toFixed(1)+' MiB':(n||0).toLocaleString()+' B'}
type Index = ChainDictionary & {names:Record<string,string>;datasets:Record<string,string>; datasetParameters:Record<string,TrialParameters>; fields:Record<string,{id:string;name:string;type:string}[]>;operators:OperatorEntry[];operatorCategories?:OperatorCategory[];versions:Version[];flows:Flow[];runs:Run[]}
type Props = CenterProps & {page:string; title:string; locateSavedFlow:(code:string)=>void}
type Loaded = Props & {data:Index; reload:()=>void}
const stages:Record<string,string>={source:'来源',relation:'多列与明细运算',input:'明细与分组',aggregate:'聚合',formula:'跨期与双侧',scale:'单位换算',result:'结果处理',custom:'已发布'}
const shapes:Record<string,string>={source:'授权数据集 → 明细',relation:'一个或多个授权输入 → 多列结果',input:'明细 → 筛选后的明细或分组键',aggregate:'明细 → 分组数值',formula:'聚合数值 → 对齐后的数值',scale:'聚合或公式 → 换算值',result:'结果集 → 处理后的结果集',custom:'匹配单位的结果 → 已封装的步骤'}
const modes:Record<string,string>={step:'运行至节点',debug:'调试',test:'试算',replay:'再次执行'}

/** 只在外层方法边界切分，保留 JSON 转义、值中的小数点及完整右侧子链。服务器负责最终的语法和类型检查。 */
export function chainSteps(chain:string) {
  const calls:string[]=[]
  let depth=0, start=0, quoted=false, escaped=false
  for (let i=0;i<chain.length;i++){
    const c=chain[i]
    if (quoted) {
      if (escaped) escaped=false
      else if(c==='\\') escaped=true
      else if(c==='"') quoted=false
    } else if (c==='"') quoted=true
    else if (c==='(') depth++
    else if (c===')') depth--
    else if (c==='.' && depth===0 && i>start && chain.slice(start,i).trim()){
      calls.push(chain.slice(start,i).trim());start=i
    }
  }
  if(chain.slice(start).trim()) calls.push(chain.slice(start).trim())
  return calls
}

/** 阶段颜色只作辅助，由图标和完整阶段名共同标识来源、分组、运算和输出。 */
function StageIcon({ stage }: { stage: string }) {
  const icons: Record<string, LucideIcon> = { source: Database, relation: Table2, input: ListFilter, aggregate: Sigma,
    formula: SquareFunction, scale: Gauge, result: ClipboardCheck, custom: Boxes }
  const Icon = icons[stage] ?? Boxes
  return <span className="stage-icon" aria-hidden><Icon size={18} /></span>
}

/**
 * 按业务词、方法、用途类别、阶段及应用样式搜索授权清单，直接将真实调用样式传给编辑器。
 * 类别名称来自后端 operatorCategories；搜索词也匹配类别名，与 Agent 检索接口口径一致。
 */
function Library({items,categories=[],insert,drag}: {items:OperatorEntry[];categories?:OperatorCategory[];insert?:(entry:OperatorEntry)=>void;drag?:(entry?:OperatorEntry)=>void}){
  const [search,setSearch]=useState('')
  const [stage,setStage]=useState('')
  const [category,setCategory]=useState('')
  const categoryName=(key?:string)=>categories.find(c=>c.key===key)?.name||''
  const filtered=items.filter(o=>(!stage||stage===o.stage)&&(!category||category===o.category)&&[o.name,o.method,o.description,o.parameters,o.application,categoryName(o.category)].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  return <Card icon={Boxes} title={'算子清单 · '+filtered.length} actions={<>
    <SearchInput label="查找算子" placeholder="名称、方法或参数" value={search} onChange={e=>setSearch(e.target.value)}/>
    <Select label="用途类别" value={category} onChange={e=>setCategory(e.target.value)}><option value="">全部类别</option>
      {categories.filter(c=>items.some(o=>o.category===c.key)).map(c=><option key={c.key} value={c.key} title={c.description}>{c.name}</option>)}</Select>
    <Select label="处理阶段" value={stage} onChange={e=>setStage(e.target.value)}><option value="">全部阶段</option>
      {Object.entries(stages).filter(([key])=>items.some(o=>o.stage===key)).map(([key,v])=><option key={key} value={key}>{v}</option>)}</Select></>}>
    <div className={'hub-grid operator-grid'+(insert?' hub-library':'')}>{filtered.map(o=><article className="hub-tile" data-stage={o.stage} key={o.application} draggable={!!insert} onDragStart={e=>{drag?.(o);e.dataTransfer.effectAllowed='copy';e.dataTransfer.setData('text/plain',o.application)}} onDragEnd={()=>drag?.()}>
      <div className="actions operator-name"><StageIcon stage={o.stage} /><strong>{o.name}</strong>{o.category&&<Badge tone="primary">{categoryName(o.category)}</Badge>}<Badge>{stages[o.stage]}</Badge></div>
      <small>{shapes[o.stage]}{o.execution && ' · '+o.execution.strategy}</small><p>{o.description}</p><p><b>参数</b>　{o.parameters}</p><code className="hub-code">{o.application}</code>
      {insert&&<Button onClick={()=>insert(o)}><Plus size={16} aria-hidden />{o.method==='datasource'?'设置来源':'插入 '+o.method}</Button>}
    </article>)}</div>{!filtered.length&&<Empty kind="filter">没有匹配的算子。</Empty>}
  </Card>
}

/** 运行详情按引擎采集的处理时间和输入输出数呈现，不用推算值填充。 */
function TrialResult({result}: {result:Trial}) {
  const {run,trace,rows,table}=result
  const s=run.stats
  return <Card icon={Activity} title="试算结果" subtitle={s.sourceRows+' 行来源 · '+run.count+' 行输出 · '+s.pages+' 页 · '+s.millis+' ms · 输入 '+bytesLabel(s.apiBytes||s.sourceBytes)+' · 暂存峰值 '+bytesLabel(s.peakTempBytes)+' · 单段缓冲峰值 '+bytesLabel(s.peakBufferBytes)}>
    <div className="hub-stack">
    <BindingReport bindings={result.bindings}/>
    {run.error?<Guidance tone="warning">{run.error}{run.error==='首项实际值与预期不一致'&&'。请核对首项预期值、排序和单位，修改后重新试算。'}</Guidance>:<Success>{run.mode==='step'?'已完成所选节点，发布前仍需完整试算。':'完整试算已完成，请核对分组、单位与结果。'}预览最多显示 100 行。</Success>}
    <code className="hub-code">{run.spec.chain}{run.spec.suffix}</code>
    {table&&<TableScroll label="多列试算输出"><table><thead><tr>{table.columns.map(c=><th className={numericColumn(c.type)} key={c.id}>{c.name}<small className="subline">{c.type}</small></th>)}</tr></thead>
      <tbody>{table.rows.map((row,i)=><tr key={i}>{row.map((v,j)=><td className={numericColumn(table.columns[j]?.type)} key={j}>{v===null?<em aria-label="空值">NULL</em>:v===''?<small>空字符串</small>:String(v)}</td>)}</tr>)}</tbody></table></TableScroll>}
    {!!rows?.length&&<TableScroll label="试算输出"><table><thead><tr><th>分组</th><th>期间</th><th className="numeric">数值</th><th className="numeric">排名</th><th>提示</th></tr></thead><tbody>
      {rows.map((v,i)=><tr key={i}><td>{v.object?.join(' / ')||'全部'}</td><td>{v.period||'—'}</td><td className="numeric" title={v.exact}>{v.value}{run.spec.unit}</td><td className="numeric">{v.rank||'—'}</td><td>{v.notice||'—'}</td></tr>)}</tbody></table></TableScroll>}
    {trace&&<details open><summary>节点执行路径</summary><TableScroll label="节点统计"><table><thead><tr><th>节点</th><th>方法</th><th className="numeric">输入</th><th className="numeric">输出</th><th className="numeric">耗时（ms）</th></tr></thead><tbody>
      {Object.entries(trace).sort(([,a],[,b])=>a.StartedAt-b.StartedAt).map(([id,v])=><tr key={id}><td>{id}</td><td>{v.Op}</td><td className="numeric">{v.Input}</td><td className="numeric">{v.Output}</td><td className="numeric">{(v.Nanos/1e6).toFixed(3)}</td></tr>)}</tbody></table></TableScroll></details>}
    </div>
  </Card>
}

/** 历史版本逐项保留调用方式、封装参数与依赖，停用只影响新的引用。 */
function Versions({data,base,csrf,reload,root,link,page}: Loaded) {
  const [search,setSearch]=useState('')
  const [compare,setCompare]=useState<string[]>([])
  const versions=data.versions.filter(v=>(page==='operator-versions'||(v.definition.steps.length===1)===(page==='custom-operators')) &&
    [v.definition.name,v.definition.code,v.chain].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  return <Card icon={History} title="已发布版本" help="勾选两项可并排比较。已发布的规则与加工数据集保留原定义。" actions={<SearchInput label="筛选版本" placeholder="名称、编码或表达式" value={search} onChange={e=>setSearch(e.target.value)}/>}>
    {compare.length===2&&<div className="hub-grid version-comparison" aria-live="polite">{data.versions.filter(v=>compare.includes(v.application)).map(v=><article className="hub-tile" key={v.application}>
      <b>{v.definition.name} · v{v.definition.version}</b><span>单位 {v.definition.unit||'无'}</span><code className="hub-code">{v.application}</code>
      {chainSteps(v.chain).map((step,i)=><code key={i}>{i+1}　{step}</code>)}</article>)}</div>}
    {!versions.length?<Empty>没有符合条件的版本。</Empty>:<TableScroll label="算子版本"><table><thead><tr><th>比较</th><th>算子</th><th>调用与定义</th><th>发布时间</th><th>加工与规则引用</th><th>操作</th></tr></thead><tbody>
      {versions.map(v=>{const d=v.definition;return <tr key={v.application} aria-selected={compare.includes(v.application)}><td><input type="checkbox" aria-label={'比较 '+v.application} checked={compare.includes(v.application)} onChange={e=>setCompare(e.target.checked?[...compare.slice(-1),v.application]:compare.filter(x=>x!==v.application))}/></td>
        <td>{d.name} <Badge>v{d.version}</Badge><small className="subline">{d.steps.length} 步 · {d.unit||'无单位'}</small></td>
        <td><code>{v.application}</code><details><summary>展开步骤</summary><code className="hub-code">{v.chain}</code></details></td>
        <td>{formatTime(v.published)}</td><td>{v.references?.join('、')||'—'}</td>
        <td>{v.retired?<><Badge>已停用</Badge><small className="subline">{formatTime(v.retired)}</small></>:<div className="actions">{link(root+'/operator-tests?use='+encodeURIComponent(v.application),'测试')}
          <ConfirmAction danger title="停用该算子版本？" description="新编排将无法选取这个版本。已发布的定义仍可执行。" confirmLabel="停用" pendingLabel="停用中" action={async()=>{
            await admin(base+'/studio/retire',{method:'POST',csrf,body:{ref:{code:d.code,version:d.version}}});reload()
          }}>停用</ConfirmAction></div>}</td></tr>})}</tbody></table></TableScroll>}
  </Card>
}

/** 还原可编辑定义，去除服务端维护的草稿修订和测试凭证。 */
function toSpec(s:Spec): Spec {
  const {code,name,chain,suffix,precision,unit,description,expected}=s
  return {code,name,chain,suffix,precision,unit,description,expected}
}

/** 删除仅针对草稿，已发布版本和运行记录独立保留。 */
function Drafts({data,base,root,link,page,csrf,reload}: Loaded) {
  const operator=page!=='flows'
  const drafts=data.flows.filter(f=>operator ? f.suffix && (chainSteps(f.suffix).length===1)===(page==='custom-operators') : !f.suffix)
  return <Card className="studio-drafts" icon={FilePenLine} title={operator?'算子草稿':'流程列表'} actions={link(root+'/'+(operator?page:'designer')+'?new=1',operator?'新建设计':'新建流程')}>
    {!drafts.length ? <Empty>暂无草稿。完成链式配置后可保存并试算。</Empty>:<TableScroll label="已保存的草稿"><table><thead><tr><th>名称</th><th>算子链</th><th>修订</th><th>最近发布</th><th>操作</th></tr></thead><tbody>
      {drafts.map(f=>{const q='?code='+encodeURIComponent(f.code)
        return <tr key={f.code}><td>{f.name}<small className="subline">{f.code} · {f.description}</small></td><td><code className="hub-code">{f.suffix||f.chain}</code></td>
          <td>v{f.revision}<small className="subline">{formatTime(f.updated)}</small></td><td>{!f.output?'—':operator?f.output:link(root+'/datasets?id='+f.output,'查看数据集')}</td>
          <td><div className="actions">{link(root+'/'+(operator?page:'designer')+q,'编辑')}{!operator&&link(root+'/debug'+q,'调试')}
            <ConfirmAction danger title="删除草稿？" description="已经发布的版本与数据集会保留。" confirmLabel="删除草稿" pendingLabel="删除中" action={async()=>{
              await admin(base+'/studio/remove',{method:'POST',csrf,body:{spec:toSpec(f),revision:f.revision}});reload()
            }}>删除</ConfirmAction></div></td></tr>})}</tbody></table></TableScroll>}
  </Card>
}

/** 可视化编排和文本编辑共用一条链。每次变更立即撤销旧试算，发布由服务器复核输入、版本和凭证。 */
function Editor({base,root,page,query,csrf,data,link,setDirty,locateSavedFlow}:Loaded) {
  const replay=data.runs.find(r=>r.id===query.get('run'))
  const custom=page==='custom-operators'||page==='compositions'||!!replay?.spec.suffix
  const flow=data.flows.find(f=>f.code===(replay?.spec.code||query.get('code'))&&Boolean(f.suffix)===custom)
  const initial=replay?.spec || flow
  const sources=Object.entries(data.datasets).sort((a,b)=>a[1].localeCompare(b[1]))
  const [source,setSource]=useState(sources.find(([,code])=>initial?.chain.startsWith('datasource('+JSON.stringify(code)+')'))?.[0]||sources[0]?.[0]||'')
  const use=query.get('use')
  const [spec,setSpec]=useState<Spec>(()=>initial?toSpec(initial):{
    code:'',name:'',chain:source?'datasource('+JSON.stringify(data.datasets[source])+')'+(custom||use?'.count()':'')+(use||''):'',
    unit:data.versions.find(v=>v.application===use)?.definition.unit||'',precision:2,
    suffix:custom?(page==='compositions'?'.sort("desc").limit(5,false)':'.compute("value * 2")'):undefined,
  })
  const [saved,setSaved]=useState(flow)
  // 新流程留空时只生成一次编码，检查、试算、保存及发布绑定同一份定义。自订算子仍需明确命名。
  const [autoCode]=useState(()=>'flow_'+crypto.randomUUID().replaceAll('-',''))
  const [position,setPosition]=useState(-1)
  const [refreshParents,setRefreshParents]=useState(false)
  const [inputSample,setInputSample]=useState<{count:number; columns:{field:string;label:string;type:string}[]; rows:{data:Record<string,unknown>}[]}>()
  const needsRefresh=saved?.parents.some(id=>!data.datasets[id])
  const chainRef=useRef<HTMLDivElement>(null)
  // 只接受本编辑器发起的拖动。浏览器可能去掉自定义传输类型，外部文本也不能冒充节点序号。
  const dragging=useRef<OperatorEntry|number|undefined>(undefined)
  const [over,setOver]=useState(-1)
  /** 放下或取消拖动均清空来源和目标，避免下次误用历史节点。 */
  function drag(entry?:OperatorEntry|number){
    dragging.current=entry
    setOver(-1)
  }
  const [insertion,setInsertion]=useState('after')
  const [encapsulate,setEncapsulate]=useState(false)
  const [field,setField]=useState('')
  const [intent,setIntent]=useState('')
  const [params,setParams]=useState<Record<string,string>>({})
  /** 从编译结果读取完整参数契约，避免把链中的常量、无关的统一参数或其他分支的参数提交给试算。 */
  async function declarations(draft:Spec,signal?:AbortSignal) {
    if (!/param\s*\(/.test(draft.chain+(draft.suffix||'')) && !Object.keys(data.datasetParameters).length) return {}
    const result=await admin<{previewParameters:TrialParameters}>(base+'/studio/check',{
      method:'POST',csrf,signal,body:{spec:draft,refreshParents,revision:saved?.revision||0},
    })
    return result.previewParameters
  }
  // 等待输入停顿再检查语法，不读业务数据。编辑中不完整的链在显式检查或试算时显示具体错误。
  const parameterKey=JSON.stringify([spec.chain,spec.suffix,spec.suffix&&spec.code,spec.suffix&&spec.name,spec.unit,spec.precision,saved?.revision,refreshParents])
  const declared=useLoad(async signal=>{
    await new Promise(resolve=>setTimeout(resolve,300))
    if (signal.aborted || !spec.chain) return {}
    return declarations(spec,signal)
  },parameterKey)
  const chainInput=useRef<HTMLTextAreaElement>(null)
  /** 以纯文本替换选区，保持光标位置，并撤销上一次试算凭证。 */
  function insertParameter(call:string) {
    const field=chainInput.current
    if(!field)return
    field.setRangeText(call,field.selectionStart,field.selectionEnd,'end')
    patch({chain:field.value})
    setDesignSuffix(false)
    setPosition(-1)
    field.focus()
  }
  const [busy,setBusy]=useState('')
  const [error,setError]=useState<unknown>()
  const [message,setMessage]=useState('')
  const [trial,setTrial]=useState<Trial>()
  const [task,setTask]=useState<Task>()
  const [reconnecting,setReconnecting]=useState(false)
  const alive=useRef(true)
  useEffect(()=>{alive.current=true;return ()=>{alive.current=false}},[])
  /** 通过任务编号查询进度。页面退出会停止轮询，后台继续执行并保存统计。 */
  async function runTask(options:Parameters<typeof admin>[1]){
    const {job}=await admin<{job:string}>(base+'/studio/start',options)
    let failures=0
    while(alive.current){
      let state:Task
      try{
        state=await admin<Task>(base+'/studio/status',{method:'POST',csrf,body:{job}})
        setReconnecting(false)
        failures=0
      }catch(e){
        // 只重查短暂中断的进度，不重新发起任务，也不重试权限和参数错误。
        if(e instanceof APIError ? e.status<500 : !(e instanceof TypeError))throw e
        if(++failures>=3)throw new Error('暂时无法查询进度。任务可能仍在执行，请稍后到执行记录查看结果。')
        setReconnecting(true)
        await new Promise(resolve=>setTimeout(resolve,1500))
        continue
      }
      if(state.result)return state.result
      if(state.status!=='running'&&state.status!=='cancelling')throw new Error(state.message||'任务已停止，未交付结果。')
      setTask(state)
      await new Promise(resolve=>setTimeout(resolve,1200))
    }
    throw new Error('已离开当前试算。')
  }
  /** 取消与最终提交在服务端互斥，等待轮询确认终态。 */
  async function cancelTask(){
    if(!task)return
    try{setTask(await admin<Task>(base+'/studio/cancel',{method:'POST',csrf,body:{job:task.job}}))}
    catch(e){setError(e)}
  }
  const [proof,setProof]=useState('')
  const [trialAge,setTrialAge]=useState(false)
  // 超时主动禁用发布。服务端仍逐次按授权时间核验，不依赖浏览器时钟。
  useEffect(()=>{
    if(!proof)return
    setTrialAge(false)
    const timer=window.setTimeout(()=>{setProof('');setTrialAge(true)},30*60*1000)
    return ()=>window.clearTimeout(timer)
  },[proof])
  const [designSuffix,setDesignSuffix]=useState(custom)
  const operatorEditor=custom||encapsulate
  const input=designSuffix?spec.suffix||'':spec.chain
  const parts=chainSteps(input)
  const active=position>=0&&position<parts.length?position:parts.length-1
  const fields=data.fields[source]||[]
  const chosen=fields.find(f=>f.id===field) || fields[0]
  const method=parts[active]?.split('(')[0]?.replace(/^\./,'')
  const help=data.operators.find(o=>o.method===method)
  const library=data.operators.filter(o=>!designSuffix || o.stage==='result')
  useEffect(()=>()=>setDirty(false),[setDirty])
  /** 只更新受控输入，节点选择和浏览算子不改变凭证。 */
  function patch(changes:Partial<Spec>){
    // Agent 可能返回与当前链完全相同的建议，此时不制造未保存状态，也不撤销有效试算。
    if((Object.keys(changes) as (keyof Spec)[]).every(key=>changes[key]===spec[key]))return
    setSpec(current=>({...current,...changes}));setProof('');setTrial(undefined);setError(undefined);setMessage('');setDirty(true)
  }
  /** 节点按自然调用顺序拼接。 */
  function changeSteps(next:string[],index:number) {
    patch(designSuffix?{suffix:next.join('')}:{chain:next.join('')});setPosition(index)
  }
  /** 拖放与键盘按钮复用同一重排操作。 */
  function move(from:number,to:number) {
    const next=[...parts]
    if(!Number.isInteger(from)||from<0||from>=next.length||from===to)return
    next.splice(to,0,...next.splice(from,1));changeSteps(next,to)
  }
  /** 插入示例时将输入位置映射为当前选中的真实字段，保留其余待编辑参数。 */
  function insert(entry:OperatorEntry,at=active){
    const next=[...parts]
    let call=entry.application
    if(entry.method==='input'){
      const path=data.apiInputs?.[source]?.[0]
      if(!path){setError(new Error('请先选择有可用查询位置的 API 数据集。'));return}
      call='.input('+JSON.stringify(path)+',"")'
      at=0
    }
    if(entry.method==='datasource'){
      call='datasource('+JSON.stringify(data.datasets[source]||'')+')'
      next.splice(0,next[0]?.startsWith('datasource')?1:0,call);changeSteps(next,0);return
    }
    if(chosen&&(['group','filter','caseWhen','month'].includes(entry.method)||entry.stage==='aggregate')){
      // 与服务端名称解析保持一致，重名或与其他字段编号冲突时才回退至稳定编号。
      const unique=chosen.name&&!fields.some(f=>f.id!==chosen.id&&(f.id===chosen.name||f.name===chosen.name))
      call=call.replace(/"[^"]*"/,()=>JSON.stringify(unique?chosen.name:chosen.id))
    }
    // 明细链优先插入当前字段；不会自动修改右侧数据范围或保留上次运行的凭证。
    if(chosen&&entry.stage==='relation'){
      const name=chosen.name&&!fields.some(f=>f.id!==chosen.id&&(f.id===chosen.name||f.name===chosen.name))?chosen.name:chosen.id
      const key=JSON.stringify(name)
      const quoted='"'+name.replaceAll('"','""')+'"'
      if(['select','drop','orderBy','distinctRows','isNull','isNotNull'].includes(entry.method))call='.'+entry.method+'('+key+')'
      else if(['between','notBetween','in','notIn','like','notLike','rename'].includes(entry.method))call=call.replace(/"[^"]*"/,()=>key)
      else if(entry.method==='where')call='.where('+JSON.stringify(quoted+' IS NOT NULL')+')'
      else if(entry.method==='derive')call='.derive("新字段",'+JSON.stringify(quoted)+')'
      else if(entry.method==='aggregate')call='.aggregate("count(*) AS 笔数",'+JSON.stringify((['integer','decimal'].includes(chosen.type)?'sum(':'count(distinct ')+quoted+') AS 汇总值')+')'
      else if(entry.method==='window')call='.window("序号","row_number()","",'+JSON.stringify(quoted+' ASC')+')'
      else if(call.includes('datasource(')&&source){
        const right='datasource('+JSON.stringify(data.datasets[source])+')'
        call=call.replace(/datasource\(".*?"\)/,()=>right)
        if(['join','semiJoin','antiJoin'].includes(entry.method))call='.'+entry.method+'('+right+','+key+','+key+(entry.method==='join'?',"left","r_"':'')+')'
      }
    }
    if(entry.stage==='formula'&&call.includes('datasource(')&&source) call=call.replace(/datasource\(".*?"\)\.sum\(".*?"\)/,()=>'datasource('+JSON.stringify(data.datasets[source])+').count()')
    const i=entry.method==='input'?1:insertion==='replace'&&at>=0?at:insertion==='before'?Math.max(0,at):at+1
    next.splice(i,insertion==='replace'&&entry.method!=='input'?1:0,call);changeSteps(next,i)
    requestAnimationFrame(()=>chainRef.current?.scrollIntoView({block:'center'}))
  }
  /** 拉取选中输入的真实投影和类型。调试全链时使用的外层覆盖参数可在这里单独检查。 */
  async function previewInput(){
    setBusy('preview');setError(undefined)
    try{
      const values=trialOverrides(data.datasetParameters[source]||{},params)
      setInputSample(await admin(base+'/datasets/preview',{method:'POST',csrf,body:{id:source,params:values}}))
    }catch(e){setError(e)}finally{setBusy('')}
  }
  /** 选中结果节点时，把它和后续步骤拆成独立算子草稿。原流程与已发布输出保持不变。 */
  function capture(){
    const suffix=parts.slice(active)
    if(active<=0||!suffix.length||suffix.length>8||suffix.some(s=>!library.some(o=>o.stage==='result'&&s.startsWith('.'+o.method+'('))))return
    patch({name:'',code:'',description:'',chain:parts.slice(0,active).join(''),suffix:suffix.join('')})
    setSaved(undefined);setDesignSuffix(true);setEncapsulate(true);setPosition(-1)
  }
  /** 首次选择自动同步未加工的输入。已有计算步骤可继续选取其他数据集用于关联，不能静默替换。 */
  function selectSource(id:string){
    if(!operatorEditor && !saved && spec.chain==='datasource('+JSON.stringify(data.datasets[source])+')'){
      patch({chain:'datasource('+JSON.stringify(data.datasets[id])+')'})
    }
    setSource(id);setField('');setInputSample(undefined)
  }
  /** 提交当前快照。局部运行在聚合前追加行数统计，不能作为完整链的发布依据。 */
  async function submit(action:string){
    setBusy(action);setMessage('');setError(undefined)
    const step=action==='step'
    const test=action==='test'||action==='start'||step
    if(test){setProof('');setTrial(undefined)}
    try{
      if((action==='save'||action==='publish')&&!spec.name.trim())throw new Error(operatorEditor?'请填写算子名称。':'请填写流程名称。')
      let draft={...spec,code:!operatorEditor&&!spec.code.trim()?autoCode:spec.code}
      if(step){
        const prefix=parts.slice(0,active+1)
        const agg=prefix.some(c=>data.operators.some(o=>o.stage==='aggregate'&&c.startsWith('.'+o.method+'(')))
        const table=prefix.every(c=>c.startsWith('datasource(')||c.startsWith('.input(')||c.startsWith('.filter('))||prefix.some(c=>data.operators.some(o=>o.stage==='relation'&&c.startsWith('.'+o.method+'(')))&&!prefix.at(-1)?.startsWith('.group(')
        draft=designSuffix?{...draft,suffix:prefix.join(''),expected:undefined}:{...draft,chain:prefix.join('')+(agg||table?'':'.count()'),suffix:undefined,expected:undefined}
      }
      if(operatorEditor&&!step&&action!=='design'&&(!draft.suffix?.trim()||page==='custom-operators'&&chainSteps(draft.suffix).length!==1||page==='compositions'&&chainSteps(draft.suffix).length<2)) throw new Error('自订算子为单步，组合算子需要 2 至 8 个结果步骤。')
      // 局部执行只发送该前缀实际使用的参数，保存和设计均不需要临时试算值。
      const inputs=action==='design'||action==='save' ? {} : step||!declared.data ? await declarations(draft) : declared.data
      const values=trialOverrides(inputs,params,action!=='check')
      const body={spec:draft,refreshParents,revision:saved?.revision||0,proof,params:values,mode:step?'step':replay?'replay':page==='debug'?'debug':'test',instruction:intent,designOperator:designSuffix}
      const url=base+'/studio/'+(test?'test':action)
      const options={method:'POST',csrf,body}
      if(test){
        const out=action==='start'?await runTask(options):await admin<Trial>(url,options)
        if(action==='start'&&!out.run.error)setMessage('后台试算完成，已核验全量输入。')
        setTrial(out)
        if(!step&&!out.run.error)setProof(out.run.id)
        if(step&&!out.run.error)setMessage('已执行到第 '+(active+1)+' 个节点。'+(out.table?'已返回该节点的列和行。':''))
      }else if(action==='check'||action==='design'){
        const out=await admin<{chain:string;groupFields?:string[]}>(url,options)
        if(action==='design'){
          patch(designSuffix?{suffix:out.chain}:{chain:out.chain});setPosition(-1)
          const grouping=out.groupFields?.length?'按「'+out.groupFields.join('、')+'」分组。':''
          setMessage('已填入 Agent 建议。'+grouping+'请核对再试算。')
        }else setMessage('链式语法、字段授权和类型检查通过。')
      }else{
        const out=await admin<Flow>(url,options)
        if(!alive.current)return
        setSaved(out);setSpec(toSpec(out));setDirty(false);setRefreshParents(false)
        if(!saved&&!operatorEditor&&!replay)locateSavedFlow(out.code)
        if(action==='publish'){setProof('');setMessage(operatorEditor?'已注册发布 '+out.output:'已发布到数据集目录。')}
        else setMessage('已保存草稿 · 修订 '+out.revision)
      }
    }catch(e){setError(e)}finally{setBusy('');setTask(undefined);setReconnecting(false)}
  }
  if((query.has('run')&&!replay)||(query.has('code')&&!flow&&saved?.code!==query.get('code')))return <Empty>草稿或记录已不可用。</Empty>
  if(!sources.length) return <Empty action={link(root+'/datasets?new=base','新建数据集')}>请先建立可读取的业务数据集，再编排和试算。</Empty>
  return <><fieldset disabled={!!busy} className="hub-stack hub-fieldset">
    {needsRefresh&&<Guidance tone="warning">上游已有新修订或当前不可用。请核对字段与数据范围。<label><input type="checkbox" checked={refreshParents} onChange={e=>{setRefreshParents(e.target.checked);setProof('')}}/> 改用当前最新修订重新核验</label></Guidance>}
    {encapsulate&&<Guidance>已将所选节点至链尾拆出为可复用算子。请另填名称和编码，再试算发布。</Guidance>}
    <Card icon={GitBranch} title={operatorEditor?'定义与测试输入':'输入和输出'} help={operatorEditor?'输入链生成试算数值，只封装结果步骤。':'流程发布后按需从上游读取，保留当前版本的字段与算子。'} actions={<>
      {saved&&<Badge>修订 {saved.revision}</Badge>}{saved?.output&&(operatorEditor?<code>{saved.output}</code>:link(root+'/datasets?id='+saved.output,'查看已发布结果'))}</>}>
      <div className="hub-grid studio-inputs">
        <TextInput label={operatorEditor?'算子名称':'流程名称'} maxLength={40} value={spec.name} onChange={e=>patch({name:e.target.value})}/>
        <TextInput label={operatorEditor?'算子编码':'输出数据集编码'} disabled={!!saved} placeholder={operatorEditor?'小写字母开头，如 sales_top':'留空自动生成'} value={spec.code} onChange={e=>patch({code:e.target.value})}/>
        <TextInput label="功能描述" value={spec.description||''} onChange={e=>patch({description:e.target.value})}/>
        <TextInput label="单位" value={spec.unit||''} onChange={e=>patch({unit:e.target.value})}/>
        <TextInput label="小数位" type="number" min={0} max={8} value={spec.precision} onChange={e=>patch({precision:Number(e.target.value)})}/>
        <TextInput label="首项预期值" value={spec.expected||''} onChange={e=>patch({expected:e.target.value})}/>
      </div>
    </Card>
    <div className="hub-stack hub-composer">
    <Card icon={Workflow} title="链式编排" help="从清单拖到节点，或选中节点再插入。拖动节点可排序，也可直接编辑整条链。" actions={operatorEditor&&<>
      <Button primary={!designSuffix} onClick={()=>{setDesignSuffix(false);setPosition(-1)}}>编辑输入</Button>
      <Button primary={designSuffix} onClick={()=>{setDesignSuffix(true);setPosition(-1)}}>封装步骤</Button></>}>
      <div className="hub-stack">
        <div className="hub-line">
          <Select label="选择数据集" value={source} onChange={e=>selectSource(e.target.value)}>{sources.map(([id,code])=><option key={id} value={id}>{code} · {data.names[id]||'当前修订'}</option>)}</Select>
          <Select label="插入用字段" value={chosen?.id||''} onChange={e=>setField(e.target.value)}>{fields.map(f=><option key={f.id} value={f.id}>{f.name} · {f.id} · {f.type}</option>)}</Select>
          <Button onClick={()=>{patch({chain:'datasource('+JSON.stringify(data.datasets[source])+')'+(operatorEditor?'.count()':'')});setPosition(-1)}}>重设输入</Button>
          <Button busy={busy==='preview'} onClick={()=>inputSample?setInputSample(undefined):previewInput()}><Eye size={16} aria-hidden />{inputSample?'收起输入':'预览输入'}</Button>
        </div>
        {!spec.chain.startsWith('datasource('+JSON.stringify(data.datasets[source])+')')&&<Guidance>当前选择用于预览和插入字段，原流程输入未变。「重设输入」会清除原有步骤。</Guidance>}
        {inputSample&&<details open><summary>输入字段与样本 · 共 {inputSample.count} 行</summary>
          <TableScroll label="输入样本"><table><thead><tr>{inputSample.columns.map(c=><th className={numericColumn(c.type)} key={c.field}>{c.label||c.field}<small className="subline">{c.type}</small></th>)}</tr></thead>
            <tbody>{inputSample.rows?.slice(0,8).map((r,i)=><tr key={i}>{inputSample.columns.map(c=><td className={numericColumn(c.type)} key={c.field}>{String(r.data[c.field]??'—')}</td>)}</tr>)}</tbody></table></TableScroll>
        </details>}
        <details className="hub-query-help"><summary>多列查询与窗口写法</summary>
          <p>筛选用 where，字段名含空格时加双引号，文本常量用单引号。多指标用 aggregate，计算列需用 AS 命名。清单中的关联会引用上方选择的数据集，请确认左右键与前缀。</p>
          <code className="hub-code">{'datasource("销售").where("金额 IS NOT NULL").group("城市").aggregate("sum(金额) AS 总额","count(*) AS 笔数").orderBy("总额 DESC")'}</code>
          <p>窗口函数支持 row_number、rank、dense_rank、lag、lead、首末值、分桶和聚合。分区留空表示全部行。默认累计到当前并列组末尾，按单行累计可指定 ROWS，按并列组用 GROUPS，按数值范围用 RANGE。多列试算的首项预期值对应第一行第一列。</p>
          <code className="hub-code">{'.window("近三笔均值","avg(金额)","城市","日期 ASC","ROWS BETWEEN 2 PRECEDING AND CURRENT ROW")'}</code>
        </details>
        <TextArea inputRef={chainInput} label={operatorEditor?'测试输入链':'算子链'} rows={3} spellCheck={false} value={spec.chain} onChange={e=>{patch({chain:e.target.value});setPosition(-1)}}/>
        <ChainParameters dictionary={data} names={data.names} insert={insertParameter} disabled={!!busy}/>
        {operatorEditor&&<TextArea label="封装步骤" hint={'可用 .threshold("gt",param("threshold"),"超标") 声明形参。试算按形参名传值，发布后用具名参数绑定。'} rows={2} value={spec.suffix||''} onChange={e=>{patch({suffix:e.target.value});setPosition(-1)}}/>}
        <div className="hub-chain" ref={chainRef}>{parts.map((call,i)=><button type="button" key={i} draggable aria-pressed={active===i} data-target={over===i||undefined}
          onDragStart={e=>{drag(i);e.dataTransfer.effectAllowed='move';e.dataTransfer.setData('text/plain',call)}} onDragEnd={()=>drag()}
          onDragOver={e=>{
            if(dragging.current===undefined)return
            e.preventDefault()
            e.dataTransfer.dropEffect=typeof dragging.current==='number'?'move':'copy'
            setOver(i)
          }} onDragLeave={()=>setOver(-1)} onDrop={e=>{
            e.preventDefault()
            const item=dragging.current
            drag()
            if(typeof item==='number')move(item,i)
            else if(item&&library.includes(item))insert(item,i)
          }} onClick={()=>setPosition(i)}><GripVertical size={16} aria-hidden /><b>{i+1}</b><code>{call}</code></button>)}</div>
        {active>=0&&<><div className="hub-line">
          <TextInput label={'节点 '+(active+1)+' · '+(help?.name||'编辑调用')} value={parts[active]} onChange={e=>changeSteps(parts.map((s,i)=>active===i?e.target.value:s),active)}/>
          <Select label="清单插入方式" value={insertion} onChange={e=>setInsertion(e.target.value)}>
            <option value="after">节点后插入</option><option value="before">节点前插入</option><option value="replace">替换当前节点</option>
          </Select>
          <OrderButtons name="节点" index={active} length={parts.length} move={move}/>
          <Button data-danger onClick={()=>changeSteps(parts.filter((_,i)=>i!==active),active-1)}>移除节点</Button>
          {!operatorEditor&&active>0&&parts.length-active<=8&&parts.slice(active).every(s=>library.some(o=>o.stage==='result'&&s.startsWith('.'+o.method+'(')))&&
            <Button onClick={capture}>封装至链尾</Button>}
          <Button busy={busy==='step'} onClick={()=>submit('step')}><Play size={16} aria-hidden />执行至此</Button>
        </div>{help&&<small>{shapes[help.stage]} · {help.parameters}</small>}</>}
        <div className="hub-line"><TextInput label={designSuffix?'Agent 设计要求':'Agent 串接要求'} placeholder="说明目标、分组和计算口径" value={intent} onChange={e=>setIntent(e.target.value)}/>
          <Button busy={busy==='design'} disabled={!intent.trim()} onClick={()=>submit('design')}>{designSuffix?'让 Agent 设计':'让 Agent 串接'}</Button></div>
        <TrialOverrides parameters={declared.data||{}} values={params} change={values=>{
          setParams(values);setTrial(undefined);setInputSample(undefined);setProof('');setError(undefined);setMessage('')
        }}/>
        <div className="actions studio-submit">
          <Button busy={busy==='check'} onClick={()=>submit('check')}><CheckCheck size={16} aria-hidden />检查配置</Button>
          <Button busy={busy==='save'} onClick={()=>submit('save')}><Save size={16} aria-hidden />保存草稿</Button>
          <Button primary={!proof} busy={busy==='test'} onClick={()=>submit('test')}><Play size={16} aria-hidden />完整试算</Button>
          <Button busy={busy==='start'} onClick={()=>submit('start')}>后台试算</Button>
          <Button primary={!!proof} busy={busy==='publish'} disabled={!proof||!spec.name.trim()||(operatorEditor&&!spec.code)} onClick={()=>submit('publish')}><Rocket size={16} aria-hidden />{operatorEditor?'注册发布':'发布为数据集'}</Button>
          {link(root+'/runs','执行记录')}
        </div>
        <small>大规模数据可选后台试算，最多运行 30 分钟。完整试算通过后 30 分钟内可发布。修改定义后需重新试算。试算参数仅用于验证。</small>
        {trialAge&&<Guidance tone="warning">上次完整试算已超过 30 分钟，请重新试算。</Guidance>}
        {busy&&<p role="status">{reconnecting?'进度查询中断，正在重新连接原任务…':({
          design:'已收到要求，正在生成并检查计算步骤…',check:'正在核对字段、类型与授权…',save:'正在保存草稿…',
          test:'正在读取数据并执行完整试算…',step:'正在试算至所选节点…',preview:'正在读取输入样本…',
          start:task?'后台试算中，可在下方查看进度或取消。':'正在提交后台试算…',publish:'正在核对试算凭证并发布…',
        } as Record<string,string>)[busy]}</p>}
        <ErrorNotice error={error}/>{message&&<Success>{message}</Success>}
        {saved&&!operatorEditor&&<small>可以从「加工流程」重新打开已保存的修订。</small>}
      </div>
    </Card>
    <Library items={library} categories={data.operatorCategories} insert={entry=>insert(entry)} drag={drag}/>
    </div>
    {trial&&<TrialResult result={trial}/>}
  </fieldset>
  {busy==='start'&&task&&<Card title="后台试算进度" actions={<Button disabled={task.status!=='running'} onClick={cancelTask}>{task.status==='cancelling'?'正在取消':'取消试算'}</Button>}>
    <p role="status">已读取 {task.pages} 页 · {task.rows.toLocaleString()} 行 · {bytesLabel(task.bytes)} · 暂存峰值 {bytesLabel(task.peakTempBytes)} · {Math.floor(task.millis/1000)} 秒</p>
    <small>离开页面后可在执行记录查看完成状态。取消会丢弃本次计算。</small>
  </Card>}</>
}

/** 限定当前操作者的运行记录。只存配置及统计，再执行时重新鉴权并读取当前业务数据。 */
function Runs({data,root,link}:Loaded) {
  const [search,setSearch]=useState('')
  const [status,setStatus]=useState('')
  const visible=data.runs.filter(r=>(!status||status===(r.error?'fail':'ok'))&&[r.spec.name,r.spec.code,r.spec.chain,r.owner,r.error].join(' ').toLowerCase().includes(search.trim().toLowerCase()))
  const failures = visible.filter(r => r.error).length
  return <>
    <ManagementMetrics label="筛选范围内的执行统计" metrics={[
      {label:'筛选结果', value:visible.length, icon:Activity, tint:'blue'},
      {label:'通过（含已发布）', value:visible.length - failures, icon:CircleCheck, tint:'mint'},
      {label:'失败', value:failures, icon:CircleX, tint:'orange'}
    ]} />
    <Card icon={History} title="最近执行" help="保留最近 200 次试算统计。再次执行会重新读取数据，临时参数请重新填写。" actions={<>
    <SearchInput label="筛选记录" value={search} onChange={e=>setSearch(e.target.value)} placeholder="流程、发起人或错误"/>
    <Select label="执行状态" value={status} onChange={e=>setStatus(e.target.value)}><option value="">全部</option><option value="ok">通过</option><option value="fail">失败</option></Select></>}>
    {!visible.length?<Empty kind={search||status?'filter':'empty'}>当前没有匹配的执行记录。</Empty>:<TableScroll label="执行记录"><table><thead><tr><th>名称与修订</th><th>执行时间与发起人</th><th>状态</th><th className="numeric">来源 → 输出</th><th className="numeric">分页与耗时</th><th>操作</th></tr></thead><tbody>
      {visible.map(r=><tr key={r.id}><td>{r.spec.name||'临时试算'} · {r.revision?'v'+r.revision:'未保存'}<details><summary>{modes[r.mode]||'试算'}</summary><code className="hub-code">{r.spec.chain}{r.spec.suffix}</code></details></td>
        <td>{formatTime(r.at)}<small className="subline">{r.owner}</small></td><td><Badge tone={r.error?'danger':'success'}>{r.error?'失败':r.published?'已发布':'通过'}</Badge>{r.error&&<p>{r.error}</p>}</td>
        <td className="numeric">{r.stats.sourceRows} → {r.count}</td><td className="numeric">{r.stats.pages} 页 · {r.stats.millis} ms</td>
        <td>{link(root+'/debug?run='+r.id,'再次执行')}</td></tr>)}
    </tbody></table></TableScroll>}
  </Card></>
}

/** 各页面共享一次经过权限投影的目录读取，不在前端维护第二份算子定义。 */
export function Studio(props: Props) {
  const {base,title,page,root,query,link}=props
  const index=useLoad(signal=>admin<Index>(base+'/studio',{signal}),base)
  if(!index.data)return index.loading?<Loading/>:<ErrorNotice error={index.error} retry={index.reload}/>
  const context={...props,data:index.data,reload:index.reload}
  const custom=page==='custom-operators'||page==='compositions'
  return <>
    <PageHead title={title} help={page==='operators'?'人工与 Agent 使用同一份 Go 算子清单。可下推的查询由数据库执行，接口数据由 Go 按授权范围处理。':custom?'从授权数据验证计算，在当前账号下按版本发布复用。':undefined}
      actions={<>{page==='operators'&&link(root+'/operator-tests','打开测试')}{custom&&link(root+'/operator-versions','版本管理')}{page==='runs'&&link(root+'/debug','执行调试')}{['designer','debug'].includes(page)&&link(root+'/flows','加工流程')}</>}/>
    {page==='operators'?<Library items={index.data.operators.filter(o=>o.stage!=='custom')} categories={index.data.operatorCategories}/>:
      page==='operator-versions'?<Versions {...context}/>:page==='runs'?<Runs {...context}/>:page==='flows'?<Drafts {...context}/>:
      custom&&!query.has('new')&&!query.has('code')?<><Drafts {...context}/><Versions {...context}/></>:<Editor {...context}/>}
  </>
}
