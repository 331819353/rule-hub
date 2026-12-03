import { rulesInPriorityOrder, withListPriority } from './rulePriority'
import { sceneDatasetNames, sceneDatasets } from './SceneFields'
import { describeDiagnostic, type DiagnosticRegistry } from './assistantDiagnostics'
import { arrayValue, textValue, type JsonObject } from './api'
import { labels, propose, type EditorForm } from './assistantBinding'
import { bindingOperators, supportsField } from './SceneParameters'
import { newTopicSection } from './topicUnits'
import { databases, sourceDraftFromPrompt, wantsSourceCreation, type SourceDraft } from './sourceDraft'

export type Intent = 'preview'|'repair'|'conflict'|'logs'|'rule'|'ask' | 'diagnose' | 'scene' | 'source' | 'binding' | 'sections' | 'fill'
export type Env = { diagnostics?: DiagnosticRegistry; form?: EditorForm; openScene?: (goal:string) => void; sceneFormOpen?: boolean; openSource?: (d: SourceDraft) => void; sourceFormOpen: boolean }
export type Step = { changeKeys?:string[]; expectsName?:boolean; writesForm?:boolean; runPreview?:boolean; applied?:boolean; text: string; reply?: (s:string, env:Env) => Step; undo?: (env:Env) => boolean }
export const confirmed = (s:string) => /^(确认|确定|是的?|好的?|可以|应用|继续|打开)(应用|打开|追加|填充)?[。！!]?$/u.test(s.trim())
export const cancelled = (s:string) => /^(取消|算了|不用了|停止)[。！!]?$/u.test(s.trim())
export const isInquiry = (s:string) => /如何|怎么|为什么|能否|是否|哪些|什么|多少|哪里|查看|不要|别帮|不需要|解释|[?？]$/.test(s) && !/能否帮我|能不能帮我/.test(s)
const createScene = /(?:^|[，,；;。])\s*(?:(?:现在|接下来|然后|还是|改为|改成|我要|我想|想要|请|先|再|帮我|给我)\s*)*(?:新建|创建|新增|添加|建)\s*(?:(?:一个|一条|个)\s*)?分析单元/
const literalName = /^(?:(?:就叫|名为|名称为|命名为|名字叫|名称[：:])\s*(.+)|[「“"](.+)[」”"])$/u
export function startsNewTask(s:string, action:Intent) {
  if (literalName.test(s)) return false
  if (['preview','repair','conflict','logs','rule'].includes(action)) return true
  if (action==='diagnose' || action==='scene' || action==='source') return true
  return /^(?:请|帮我|现在|接下来|改为|我想|我要|先|再)*\s*(?:新建|创建|新增|添加|删除|发布|填充|绑定|规划|配置)(?:一个|个|一下)?(?:分析|数据|规则|主题|参数|章节|名称|描述|表单|服务)/.test(s) ||
    (action!=='ask' && /^(?:请|帮我|新建|创建|添加|填充|绑定|规划)/.test(s))
}
export function intentOf(s:string): Intent {
  if(createScene.test(s)&&!isInquiry(s))return 'scene'
  if(/(?:日志|排查|查询).*(?:req-|at_)|(?:req-|at_).*日志|(?:上次|本次|当前)任务(?:记录|审计|日志)/.test(s))return 'logs'
  if(/对比|比较|冲突/.test(s)&&/草稿|修订|远端|冲突/.test(s))return 'conflict'
  if(/修正|规范|修复|转换/.test(s)&&/日期|格式|预览参数/.test(s))return 'repair'
  if(!isInquiry(s)&&/逻辑规则|样式规则|规则草稿|规则优先级|规则作用范围/.test(s))return 'rule'
  if(!isInquiry(s)&&/^(?:请|帮我|再|重新|运行|执行|开始|现在|看一下|检查一下|确认)*预览/.test(s))return 'preview'
  if (!/^(不要|不用|别)/.test(s) && /(?:诊断|排查|处理|修复|看看|重试).{0,16}(?:报错|异常|错误|失败)|(?:页面|当前|这里|刚才|预览|保存|发布|测试连接).{0,12}(?:报错|异常|错误|失败)|^(?:为什么|怎么).{0,4}(?:报错|失败)|^(?:重试|排查一下)[。？?]?$/.test(s)) return 'diagnose'
  if (isInquiry(s)) return 'ask'
  if (createScene.test(s)) return 'scene'
  if (wantsSourceCreation(s)) return 'source'
  if (/绑定|筛选|添加数据集|配置数据集|新增数据集/.test(s)) return 'binding'
  if (/章节|追加单元|规划主题|先.+再/.test(s)) return 'sections'
  if (/填[入充写]|起名|命名|取名|生成.{0,6}(名称|描述)|写.{0,6}(名称|描述)/.test(s)) return 'fill'
  return 'ask'
}

function confirm(text:string, accept:(env:Env)=>Step, writesForm=false,changeKeys?:string[]):Step {
  const step:Step = {writesForm,changeKeys,text:text+'\n回复“确认”继续，或回复“取消”。',reply:(s,env)=>confirmed(s)?accept(env):{...step,text:'尚未执行。请回复“确认”或“取消”。'}}
  return step
}
export function patchStep(before:JsonObject, next:JsonObject, summary:string, valid:(env:Env)=>boolean=()=>true):Step {
  const keys=Array.from(new Set([...Object.keys(before),...Object.keys(next)])).filter(k=>JSON.stringify(before[k])!==JSON.stringify(next[k]))
  return confirm(summary,env=>valid(env) && env.form?.replace(before,next)
    ? {applied:true,changeKeys:keys,text:'已填入当前表单，尚未保存。可以回复“撤销”。',undo:e=>e.form?.replace(next,before)===true}
    : {text:'表单、权限或可用目录已变化，没有修改。请重新描述要求。'},true,keys)
}

type Option<T> = {value:T; names:string[]; label:string}
// Resolve only unique matches. Numbered replies refer to this one displayed page, never an unlisted option.
function choose<T>(label:string, options:Option<T>[], hint:string, done:(v:T)=>Step):Step {
  if (!options.length) return {text:`没有可用的${label}，未修改表单。`}
  const matches = hint ? options.filter(o=>o.names.some(n=>n && hint.toLowerCase().includes(n.toLowerCase()))) : []
  if(matches.length===1) return done(matches[0].value)
  function page(items:Option<T>[],offset=0):Step {
    const list=items.slice(offset,offset+10)
    return {text:`请选择${label}，回复编号或完整名称/编码：\n`+list.map((o,i)=>`${i+1}. ${o.label}`).join('\n')+(offset+10<items.length?'\n回复“下一页”查看更多。':''),reply:s=>{
      if(s==='下一页') return page(items,offset+10<items.length?offset+10:0)
      const index=/^(?:选(?:择)?|第)?\s*(\d+)\s*(?:个|项)?$/.exec(s)
      const o=index?list[Number(index[1])-1]:undefined
      if(o) return done(o.value)
      const exact=options.filter(o=>o.names.some(n=>n.toLowerCase()===s.toLowerCase()))
      const found=exact.length?exact:options.filter(o=>o.names.some(n=>n && s.toLowerCase().includes(n.toLowerCase())))
      return found.length===1?done(found[0].value):page(found.length?found:options)
    }}
  }
  return page(matches.length?matches:options)
}
export function diagnosticStep(env:Env, ticket?:symbol, prompt=''):Step {
  const registry = env.diagnostics
  const active = [...(registry ?? [])].filter(([,item]) => item.visible())
  if (!active.length) return {text:'当前页面没有可供助手诊断的可见接口错误。请复现问题，或提供错误码和请求 ID；不要发送连接凭据。'}
  function inspect(key:symbol):Step {
    const item=registry?.get(key)
    if (!item?.visible()) return {text:'该错误已不在当前页面，未执行重试。'}
    const text=describeDiagnostic(item)
    if (item.fieldTarget?.()) return confirm(text+'\n我可以带你定位到表单中对应的输入项，不读取或更改字段值。',e=>{
      const latest=e.diagnostics?.get(key), control=latest?.visible() && latest.fieldTarget?.()
      if (!control) return {text:'错误或字段已变化，未移动焦点。'}
      control.focus(); return {text:'已定位到对应输入项，未修改表单。'}
    })
    if (!item.retry) return {text:text+'\n未执行重试或修改。'}
    return confirm(text+'\n可重新发起一次只读请求：'+item.operation+'。',e=>{
      const latest=e.diagnostics?.get(key)
      if (!latest?.visible() || !latest.retry) return {text:'页面状态已变化或已重试，本次未重复发送。'}
      latest.retry(); return {text:'已重新发起一次只读请求，请查看页面结果。未修改配置。'}
    })
  }
  if (ticket) return inspect(ticket)
  if (active.length===1) return inspect(active[0][0])
  return choose('要诊断的错误',active.map(([key,d])=>({value:key,names:[d.requestId,d.code,d.operation],label:`${d.operation} · ${d.code}${d.requestId?' · '+d.requestId:''}`})),prompt,inspect)
}

export function sceneStep(env:Env,goal:string):Step {
  if (!env.openScene) return {text:'当前账号没有新建分析单元的权限（scene.create）。'}
  if (env.sceneFormOpen) return {text:'已经在新建分析单元页面，当前输入未被覆盖。'}
  return confirm('将打开当前工作区的新建分析单元表单，不会自动保存。', e => {
    if (!e.openScene) return {text:'当前账号没有新建分析单元的权限。'}
    e.openScene(goal); return {text:'已打开新建分析单元表单。'}
  })
}
export function sourceStep(prompt:string,env:Env):Step {
  if(!env.openSource) return {text:'当前账号没有新建数据源的权限（source.create），请联系工作区管理员。'}
  if(env.sourceFormOpen) return {text:'已经在新增数据源页面，已有输入不会被覆盖。请在连接表单中继续填写。'}
  const types=[...Object.keys(databases),'api'] as SourceDraft['connectorType'][]
  const draft=sourceDraftFromPrompt(prompt)
  return choose('数据源类型',types.map(value=>({value,names:value==='postgresql'?[value,'postgres']:[value],label:value==='api'?'API 接口':databases[value].label})),prompt,type=>{
    const named=(name:string)=>confirm(`将打开 ${type} 新增表单${name?'，名称为「'+name+'」':''}。连接地址和凭据只在正式表单填写。`,e=>{
      e.openSource?.({name,connectorType:type});return {text:e.openSource?'已打开新增表单。':'当前账号没有新建数据源的权限。'}
    })
    if(draft.name) return named(draft.name)
    const getName:Step={expectsName:true,text:'数据源叫什么名字？也可以回复“跳过”。请勿发送密码或令牌。',reply:s=>{
      if(s==='跳过') return named('')
      const match=literalName.exec(s), name=(match?.[1]??match?.[2]??s).replace(/^[「“"](.+)[」”"]$/, '$1').trim()
      return /^[\p{L}\p{N} _-]{1,100}$/u.test(name)?named(name):getName
    }}
    return getName
  })
}
// Continue only after the previous proposal was actually applied. Each subsequent
// step takes a fresh form snapshot; an old diff never wins over manual edits.
function afterApply(step:Step, nextLabel:string, next:(env:Env)=>Step):Step {
  if(step.applied && !step.reply)return {...step,text:step.text+'\n回复“继续”'+nextLabel+'。',reply:(s,e)=>confirmed(s)?next(e):{text:'已停止后续步骤。'}}
  if(!step.reply)return step
  return {...step,reply:(s,e)=>afterApply(step.reply!(s,e),nextLabel,next)}
}
export function resumeScene(goal:string, env:Env):Step {
  const form=env.form
  if(!form?.catalog)return {text:'当前表单不可编辑，已停止任务。'}
  const before=form.snapshot(), match=/(?:名为|名称为|叫做|命名为|叫)\s*[「“"]?([^，。；、“”「」"\n]{1,100})/.exec(goal)
  function named(name:string):Step {
    let step=patchStep(before,{...before,name},`名称：${before.name||'（空）'} → ${name}`)
    if(/数据集|结果表|绑定|筛选|过滤/.test(goal))step=afterApply(step,'配置数据集与参数',e=>e.form?.catalog?bindingStep(goal,e.form):{text:'目录不可用，已停止。'})
    if(/预览|试跑/.test(goal))step=afterApply(step,'执行只读预览',()=>({text:'正在复验当前表单。',runPreview:true}))
    return step
  }
  const ask:Step={expectsName:true,text:'已进入新建分析单元表单。你希望单元叫什么名字？',reply:s=>s.length<=100?named(s):ask}
  return match?named(match[1].trim()):ask
}
export function ruleStep(prompt:string,form:EditorForm):Step {
  const before=form.snapshot(),view=form.ruleSets?.();if(!view)return {text:'请在可编辑的规则配置中操作。'}
  const scopeKey=(v:JsonObject|undefined)=>JSON.stringify([v?.analysisUnitVersion,sceneDatasets(v)])
  const expectedScope=scopeKey(view)
  const kinds=[{value:'agentLogicRules',names:['逻辑规则'],label:'逻辑规则'},{value:'agentStyleRules',names:['样式规则'],label:'样式规则'}]
  return choose('规则类型',kinds,prompt,key=>{
    const group=key==='agentLogicRules'?'逻辑规则':'样式规则',rules=rulesInPriorityOrder(arrayValue<JsonObject>(before[key]))
    const edit=/修改|更新|调整|范围|优先级/.test(prompt)&&!/新增|添加/.test(prompt)
    function configure(index:number):Step {
      const old=rules[index],instruction=String(old?.instruction??'')
      const build=(body:string, pos:number,scope:'keep'|'all'|'bind'|'exclude',id=''):Step=>{
        if(!body.trim()||body.length>2000)return {text:'规则说明须为 1–2000 字，请重新描述。'}
        const rule:JsonObject={...(old??{ruleId:(key==='agentLogicRules'?'logic_':'style_')+crypto.randomUUID().slice(0,12),type:'other',enabled:true}),name:old?.name||body.slice(0,40),instruction:body}
        if(scope!=='keep'){delete rule.datasetId;delete rule.datasetIds;delete rule.excludedDatasetIds;if(scope==='bind')rule.datasetIds=[id];if(scope==='exclude')rule.excludedDatasetIds=[id]}
        const list=rules.filter((_,i)=>i!==index);list.splice(pos-1,0,rule);const next:JsonObject={...before,[key]:withListPriority(list)};delete next.ruleOptimization
        const description=scope==='keep'?'保持原范围':scope==='all'?'全部数据集':(scope==='bind'?'仅绑定 ':'排除 ')+id
        return patchStep(before,next,`${old?'修改':'追加'}${group}：${body}\n优先级：第 ${pos} 位；作用范围：${description}。原有润色结果将失效。`,e=>!!e.form?.ruleSets && scopeKey(e.form.ruleSets())===expectedScope)
      }
      const finish=(body:string):Step=>{
        const max=old?rules.length:rules.length+1,position=Number(/第\s*(\d+)\s*位/.exec(prompt)?.[1]??(/置顶|最高优先/.test(prompt)?1:old?index+1:max))
        if(position<1||position>max)return {text:`目标位置超出范围（1–${max}），未修改。`}
        const sets=sceneDatasets(view);const datasetLabels=sceneDatasetNames(sets);const options=[{value:'*',names:['全部数据集'],label:'全部数据集'},...(old?[{value:'=',names:['保持原范围'],label:'保持原范围'}]:[]),...sets.map(d=>({value:d.datasetId,names:[d.datasetId,datasetLabels.get(d.datasetId)||''],label:`${datasetLabels.get(d.datasetId)||d.datasetId} · ${d.datasetId}`}))]
        if(old&&!/数据集|范围|绑定|排除/.test(prompt))return build(body,position,'keep')
        return choose('规则作用范围',options,prompt,id=>build(body,position,id==='='?'keep':id==='*'?'all':/排除/.test(prompt)?'exclude':'bind',id))
      }
      const body=prompt.match(/(?:说明|规则|改为|内容)[：:]\s*(.+)$/s)?.[1]?.trim()
      if(body)return finish(body)
      if(old&&/优先级|置顶|第\s*\d+\s*位|范围|绑定|排除/.test(prompt))return finish(instruction)
      return {text:'请输入这条规则的完整说明。',reply:s=>finish(s)}
    }
    return edit?choose('要修改的规则',rules.map((r,i)=>({value:i,names:[String(r.ruleId),String(r.name)],label:`${r.name} · ${r.ruleId}`})),prompt,configure):configure(-1)
  })
}
export function bindingStep(prompt:string,form:EditorForm):Step {
  const catalog=form.catalog?.(), before=form.snapshot()
  const tables=catalog?.tables?.filter(t=>t.status!=='disabled')??[]
  return choose('结果表',tables.map(t=>({value:t,names:[t.tableId,t.name??''],label:`${t.name||t.tableId} · ${t.tableId}`})),prompt,table=>{
    function plan(parameter:string,field:string,operator:string){
      try {const p=propose(before,table,catalog?.assets?.find(a=>a.parameterId===parameter),{table:table.tableId,parameter,field,operator,bind:!!parameter})
        return patchStep(before,p.next,p.summary.join('\n'),e=>{const c=e.form?.catalog?.();return !!c && c.tables===catalog?.tables && c.assets===catalog?.assets})
      } catch(e){return {text:(e as Error).message}}
    }
    if(!/参数|绑定|筛选|过滤/.test(prompt)||/不绑定|仅添加数据集/.test(prompt)) return plan('','','')
    return choose('统一参数',(catalog?.assets??[]).map(a=>({value:a,names:[a.code,a.name],label:`${a.name} · ${a.code}`})),prompt,a=>
      choose('兼容字段',(table.fields??[]).filter(f=>supportsField(a,f.type)).map(f=>({value:f,names:[f.fieldId,f.label??'',f.alias??'',f.columnName??''],label:`${f.label||f.columnName||f.fieldId} · ${f.fieldId}`})),prompt,f=>{
        const ops=bindingOperators(a,f.type)
        return ops.length===1?plan(a.parameterId,f.fieldId,ops[0]):choose('比较方式',ops.map(op=>({value:op,names:[op,labels[op]],label:labels[op]})),prompt,op=>plan(a.parameterId,f.fieldId,op))
      }))
  })
}
export function sectionsStep(form:EditorForm,before:JsonObject,hints:string[]):Step {
  const catalog=form.topicUnits?.(), sections=arrayValue<JsonObject>(before.sections)
  const units=(catalog??[]).filter(u=>u.kind==='rule-configurations'&&u.status==='current')
  function pick(picked:typeof units):Step {
    const hint=hints[picked.length]??''
    const remaining=units.filter(u=>!picked.some(p=>p.code===u.code)&&!sections.some(s=>s.ruleConfiguration===true&&s.sceneCode===u.code))
    const matches=units.filter(u=>u.code===hint||textValue(u.config?.name)===hint)
    return choose(`第 ${sections.length+picked.length+1} 章${hint?'「'+hint+'」':''}的规则版本`,remaining.map(u=>({value:u,names:[u.code,textValue(u.config?.name)],label:`${textValue(u.config?.name)} · ${u.code} · v${u.version}`})),matches.length===1 && remaining.includes(matches[0])?matches[0].code:'',u=>{
      const list=[...picked,u];if(list.length<hints.length)return pick(list)
      const plan=patchStep(before,{...before,sections:[...sections,...list.map(newTopicSection)]},'按顺序追加章节（固定引用版本）：\n'+list.map(v=>`${textValue(v.config?.name)} · ${v.code} · v${v.version}`).join('\n'),e=>e.form?.topicUnits?.()===catalog)
      if(list.length===8)return plan
      return {...plan,text:plan.text+' 也可回复“再加一章”。',reply:(s,e)=>s==='再加一章'?pick(list):plan.reply!(s,e)}
    })
  }
  return pick([])
}
