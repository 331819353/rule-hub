import { ArrowUp, Layers2, MessageSquareText, Sparkles, X } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { APIError, admin, adminPath, permitted, type Session, type Resource } from './api'
import type { SourceDraft } from './sourceDraft'
import type { EditorForm } from './assistantBinding'
import type { DiagnosticRegistry } from './assistantDiagnostics'
import { bindingStep, diagnosticStep, cancelled, confirmed, intentOf, isInquiry, patchStep, ruleStep, resumeScene, sectionsStep, sourceStep, sceneStep, startsNewTask, type Env, type Intent, type Step } from './assistantConversation'
import { Button } from './ui'
import './assistantChat.css'

type Page = { kind: string; mode: string; resourceCode: string }
export type AssistantTarget = { base: string; page: Page; draftRevision?: number; form?: EditorForm }
type Message = { id:number; time:string; who:'我'|'助手'; text:string }
const clock = new Intl.DateTimeFormat('zh-CN', {hour:'2-digit', minute:'2-digit', hour12:false})

function ChatMessage({ message }: { message:Message }) {
  const mine = message.who === '我'
  return <article className={'chat-turn ' + (mine ? 'chat-mine' : 'chat-reply')}>
    {!mine && <span className="chat-mini-mark" aria-hidden="true"><Layers2 size={14}/></span>}
    <div className="chat-content"><div className="chat-meta"><strong>{mine ? '你' : '智能助手'}</strong><time>{message.time}</time></div>
      <div className="chat-bubble">{message.text}</div>
    </div>
  </article>
}
type Run = { text:string; source:string; intent?:Intent; proposal?:Record<string,unknown>; hints:string[] }

async function run(path:string, csrf:string, contextId:string, body:object, signal:AbortSignal):Promise<Run> {
  const response=await fetch(adminPath+path+'/'+encodeURIComponent(contextId)+'/runs',{method:'POST', credentials:'same-origin',signal,
    headers:{'Content-Type':'application/json','X-CSRF-Token':csrf,Accept:'text/event-stream'},body:JSON.stringify(body)})
  if(!response.ok){const p=await response.json();throw new APIError(response.status,p.requestId,p.error)}
  const result:Run={text:'',source:'',hints:[]};let id='',done=false
  for(const event of (await response.text()).trim().split('\n\n')){
    const lines=event.split('\n');const type=lines.find(l=>l.startsWith('event:'))?.slice(6).trim(), data=lines.find(l=>l.startsWith('data:'))?.slice(5)
    if(!data)continue;const entry=JSON.parse(data);if(entry.contextId!==contextId)continue
    if(type==='started')id=entry.runId
    if(!id||entry.runId!==id)continue
    if(type==='text'){result.text+=entry.delta;result.source=entry.source;result.intent=entry.intent;result.proposal=entry.proposal;result.hints=Array.isArray(entry.unitHints)?entry.unitHints:[]}
    if(type==='done')done=entry.state==='completed'
  }
  if(!done||!result.text)throw Error('未收到完整答复，请重试。')
  return result
}

export function Assistant({ target, csrf, base, diagnostics, sourceFormOpen, openSourceForm, sceneFormOpen, openScene, takeGoal }: { takeGoal:()=>{prompt:string;task:string}|undefined; diagnostics:DiagnosticRegistry; target?: AssistantTarget; csrf:string; base:string; sourceFormOpen:boolean; sceneFormOpen:boolean; openScene?:(prompt:string,task:string)=>void; openSourceForm?:(draft:SourceDraft)=>void }) {
  const panel=useId(), title=useId(), wrapper=useRef<HTMLDivElement>(null), trigger=useRef<HTMLButtonElement>(null), thread=useRef<HTMLDivElement>(null), seq=useRef(0)
  const [expanded,setExpanded]=useState(false),[question,setQuestion]=useState(''),[busy,setBusy]=useState(false),[messages,setMessages]=useState<Message[]>([])
  const request=useRef<AbortController|undefined>(undefined),pending=useRef<Step['reply']>(undefined),undo=useRef<Step['undo']>(undefined)
  const [verifyPending,setVerifyPending]=useState(false)
  const changes=useRef<string[]>([]), expectsName=useRef(false), ambiguous=useRef(''),history=useRef<{question:string;answer:string}[]>([])
  const task=useRef(''),tool=useRef<Intent>('ask'),auditQueue=useRef(Promise.resolve()),undoTask=useRef<{task:string;tool:Intent}|undefined>(undefined),wasProposal=useRef(false),writePending=useRef(false)
  const previousQA=useRef(''), live=useRef<Env>({sourceFormOpen});live.current={diagnostics,form:target?.form,sourceFormOpen,openSource:openSourceForm,sceneFormOpen,openScene:openScene?(g=>openScene(g,task.current)):undefined}
  const [instance]=useState(()=>crypto.randomUUID())
  function say(who:Message['who'],text:string){const message={who,text,id:++seq.current,time:clock.format(new Date())};setMessages(old=>[...old.slice(-39),message])}
  function trace(phase:string,outcome?:{rows:number;limited:boolean}){
    if(!task.current || tool.current==='ask')return
    const body={task:task.current,tool:tool.current,phase,...outcome,...(changes.current.length?{fields:changes.current}: {})},path=(target?.base??base)+'/assistant/events'
    auditQueue.current=auditQueue.current.then(async()=>{await admin(path,{method:'POST',csrf,body})}).catch(()=>say('助手','本次本地操作的审计记录未送达，不能视为已留档。'))
  }
  function startTask(intent:Intent){changes.current=[];tool.current=intent;task.current='at_'+crypto.randomUUID().replaceAll('-','')}
  async function previewNow(){
    const api=live.current.form?.preview?.();if(!api){say('助手','当前表单没有获准的只读分析单元预览。');return}
    const c=new AbortController();request.current=c;setBusy(true);tool.current='preview';changes.current=[]
    try{const result=await api.run(c.signal);if(!c.signal.aborted){say('助手',result.message);trace('verified',{rows:result.rows,limited:result.limited})}}catch(err){if(!c.signal.aborted){say('助手',(err instanceof Error?err.message:'预览未完成。')+' 可修正输入后回复“重新预览”。');trace('blocked')}}finally{if(request.current===c)setBusy(false)}
  }
  function present(step:Step){
    if(step.changeKeys){changes.current=step.changeKeys;const keys=step.changeKeys;tool.current=keys.includes('sections')?'sections':keys.some(k=>k.startsWith('agent'))?'rule':keys.includes('previewParams')?'repair':keys.some(k=>k==='datasets'||k==='unifiedParameterBindings')?'binding':'fill'}
    expectsName.current=!!step.expectsName;pending.current=step.reply;writePending.current=!!step.writesForm;wasProposal.current=!!step.reply&&/回复“确认”/.test(step.text);if(step.undo){undo.current=step.undo;undoTask.current={task:task.current,tool:tool.current}};if(step.applied)trace('applied');else if(wasProposal.current)trace('proposed');say('助手',step.text);if(step.runPreview)setVerifyPending(true)}
  useEffect(()=>{if(verifyPending){setVerifyPending(false);if(expanded)void previewNow()}},[verifyPending,expanded])
  useEffect(()=>{if(!target?.form?.catalog || !sceneFormOpen)return;const goal=takeGoal();if(goal){task.current=goal.task;tool.current='scene';setExpanded(true);say('我',goal.prompt);say('助手','已接续创建任务。不会自动保存或发布。');present(resumeScene(goal.prompt,live.current))}},[target,sceneFormOpen,takeGoal])
  function close(){setVerifyPending(false);request.current?.abort();setExpanded(false);setBusy(false)}
  useEffect(()=>()=>request.current?.abort(),[])
  useEffect(()=>{if(expanded && thread.current)thread.current.scrollTop=thread.current.scrollHeight},[messages,expanded,busy])
  useEffect(()=>{
    function diagnose(e:Event){const ticket=(e as CustomEvent).detail
      if(!live.current.diagnostics?.get(ticket)?.visible())return
      request.current?.abort();setBusy(false);setExpanded(true);previousQA.current=''
      startTask('diagnose');present(diagnosticStep(live.current,ticket))
    }
    window.addEventListener('rulehub:diagnose',diagnose);return()=>window.removeEventListener('rulehub:diagnose',diagnose)
  },[])
  useEffect(()=>{if(!expanded)return
    function outside(e:Event){if(!wrapper.current?.contains(e.target as Node))close()}
    function escape(e:KeyboardEvent){if(e.key==='Escape'){close();trigger.current?.focus()}}
    document.addEventListener('pointerdown',outside);document.addEventListener('focusin',outside);document.addEventListener('keydown',escape)
    return()=>{document.removeEventListener('pointerdown',outside);document.removeEventListener('focusin',outside);document.removeEventListener('keydown',escape)}
  },[expanded])

  async function editAccess(signal:AbortSignal){
    if(!target?.form)throw Error('当前已不在可编辑表单。')
    const session=await admin<Session>('/session',{signal});if(session.csrfToken!==csrf)throw Error('会话已变化，请重新登录。')
    if(target.page.kind==='project'){
      if(!permitted(session.capabilities,target.form.topicUnits?'topic.create':'scene.create'))throw Error('当前账号已无创建权限，未修改表单。')
    }else{
      const kind=target.page.kind==='topic'?'topics':target.page.kind==='scene'?'scenes':'rule-configurations'
      const r=await admin<Resource>(target.base+'/'+kind+'/'+encodeURIComponent(target.page.resourceCode),{signal})
      if(r.draftRevision!==target.draftRevision||!permitted(r.capabilities,target.page.kind+'.edit'))throw Error('草稿修订或编辑权限已变化，未修改表单。')
    }
  }
  async function send(){
    let s=question.trim();if(!s||busy)return
    setQuestion('');const secret=/(?:密码|password|token|令牌|api[_ -]?key)\s*(?:是|为|[：:=])\s*\S|:\/\/[^\s/]+:[^\s/]+@/i.test(s)
    say('我',secret?'（含凭据信息，已隐藏）':s)
    if(cancelled(s)){if(pending.current)trace('cancelled');ambiguous.current='';pending.current=undefined;say('助手','已取消待处理请求，未修改表单。');return}
    const env=live.current
    if(/^撤销(?:上次(?:填充|修改)?)?[。！!]?$/.test(s)){pending.current=undefined;if(undo.current){const c=new AbortController();request.current=c;setBusy(true);try{await editAccess(c.signal);if(c.signal.aborted)return}catch{undo.current=undefined;if(!c.signal.aborted)say('助手','权限或版本无法复核，未撤销。');return}finally{if(request.current===c)setBusy(false)}}const ok=undo.current?.(env);undo.current=undefined;if(ok&&undoTask.current){task.current=undoTask.current.task;tool.current=undoTask.current.tool;trace('undone')}say('助手',ok?'已撤销上次填充。':'没有可撤销的填充，或表单已改变。');return}
    let action=intentOf(s)
    if(secret && action!=='source'){say('助手','请不要在会话中发送凭据。请删除密码或令牌后重新描述。');return}
    const local=(intent:Intent)=>{
      if(intent==='diagnose'){previousQA.current='';present(diagnosticStep(env,undefined,s));return true}
      if(intent==='scene'){present(sceneStep(env,s));return true}
      if(intent==='preview'){void previewNow();return true}
      if(intent==='rule'){present(env.form?.ruleSets?ruleStep(s,env.form):{text:'请打开可编辑的规则配置草稿。'});return true}
      if(intent==='repair'){const fix=env.form?.preview?.()?.repair();if(!fix){say('助手','未找到可无歧义修正的预览参数格式，未改动。');return true}
        present({writesForm:true,changeKeys:['previewParams'],text:fix.summary+'。回复“确认”应用并重新预览。',reply:q=>confirmed(q)&&fix.apply()?{text:'已修正本地预览参数，正在重新验证。',applied:true,runPreview:true}:{text:'未应用：输入已变更或未确认。'}});return true}
      if(intent==='source'){present(sourceStep(s,env));return true}
      if(intent==='binding'){present(env.form?.catalog?bindingStep(s,env.form):{text:'请先打开可编辑的分析单元，再告诉我需要的数据集或筛选条件。'});return true}
      return false
    }
    let active:AbortController|undefined
    try {
      if(ambiguous.current){
        if(s==='作为名称'&&pending.current){const name=ambiguous.current;ambiguous.current='';present(pending.current(name,env));return}
        if(s==='新任务'){s=ambiguous.current;ambiguous.current='';action=intentOf(s);pending.current=undefined}else{say('助手','请回复“作为名称”“新任务”或“取消”。');return}
      }
      if(pending.current){
        if(expectsName.current && action==='ask'&&!isInquiry(s)&&/^(?:我想|我要|请帮|帮我|另外|顺便|换成|改为)/.test(s)){ambiguous.current=s;say('助手','这句话是名称，还是要切换任务？请回复“作为名称”或“新任务”。');return}
        if(!isInquiry(s) && !startsNewTask(s,action)){if(wasProposal.current&&confirmed(s)){trace('confirmed');if(writePending.current){active=new AbortController();request.current=active;setBusy(true);await editAccess(active.signal);if(active.signal.aborted)return}}present(pending.current(s,live.current));return}
        pending.current=undefined;previousQA.current='';say('助手','已结束上一项待处理请求，未应用其修改。')
      }
      if(action==='ask')tool.current='ask';else if(action!=='logs')startTask(action)
      if(local(action))return
      if(action==='conflict'){
        const compare=env.form?.conflict;if(!compare||!target||target.page.kind==='project'){say('助手','当前没有已保存的可比较草稿。');return}
        const c=new AbortController();active=c;request.current=c;setBusy(true)
        const kind=target.page.kind==='scene'?'scenes':target.page.kind==='topic'?'topics':'rule-configurations'
        const remote=await admin<Resource>(target.base+'/'+kind+'/'+encodeURIComponent(target.page.resourceCode),{signal:c.signal});if(!c.signal.aborted)say('助手',permitted(remote.capabilities,target.page.kind+'.edit')?compare(remote):'当前已无编辑权限，未比较草稿。');return
      }
      if(action==='logs'){
        const taskId=s.match(/\bat_[a-f0-9]{32}\b/)?.[0] || (/本次|上次|当前任务/.test(s)?task.current:undefined),id=s.match(/\breq-[\w-]{16}\b/)?.[0];if(!id&&!taskId){say('助手','请输入完整请求 ID 或助手任务 ID。');return}
        const path=target?.base??base;const c=new AbortController();active=c;request.current=c;setBusy(true)
        await auditQueue.current
        const qs=taskId?'?object='+taskId:'?requestId='+id
        const audit=await admin<{items:{at:string;action:string}[]}>(path+'/audit-logs'+qs,{signal:c.signal})
        const calls=taskId?[]:(await admin<{items:{status:number;durationMs:number;errorCode?:string}[]}>(path+'/call-logs'+qs,{signal:c.signal})).items
        if(!c.signal.aborted)say('助手',(taskId?'任务 '+taskId+'\n':'')+([...audit.items.slice(0,20).map(a=>a.at+' · '+a.action),...calls.slice(0,10).map(v=>`调用 HTTP ${v.status} · ${v.durationMs}ms ${v.errorCode??''}`)].join('\n')||'当前授权范围内没有匹配的审计或调用记录。'));return
      }
      if(confirmed(s)){say('助手','当前没有等待确认的操作。');return}
      if(action==='fill'&&(!env.form||env.form.ruleSets) || action==='sections'&&!env.form?.topicUnits){say('助手','请先打开支持该操作的可编辑表单。');return}
      const before=env.form?.snapshot(), controller=new AbortController();active=controller;request.current=controller;setBusy(true)
      const path=(target?.base??base)+'/assistant/contexts'
      const ctx=await admin<{contextId:string}>(path,{method:'POST',csrf,signal:controller.signal,body:{pageInstanceId:instance,page:target?.page??{kind:'project',mode:'view',resourceCode:''},draftRevision:target?.draftRevision}})
      const tools:Intent[]=['source',...(env.form&&!env.form.ruleSets?['fill' as const]:[]),...(env.form?.ruleSets?['rule' as const]:[]),...(env.form?.preview?['preview' as const,'repair' as const]:[]),...(env.form?.catalog?['binding' as const]:[]),...(env.form?.topicUnits?['sections' as const]:[])]
      const invoke=(intent:Intent)=>run(path,csrf,ctx.contextId,{prompt:s,previousQuestion:intent==='ask'?previousQA.current:undefined,history:intent==='ask'?history.current:undefined,fill:intent==='fill',topicPlan:intent==='sections',tools:intent==='ask'&&!isInquiry(s)?tools:[]},controller.signal)
      let r=await invoke(action);if(controller.signal.aborted)return
      if(action==='ask'&&!isInquiry(s)&&r.intent&&tools.includes(r.intent)){
        action=r.intent;startTask(action);if(local(action))return;r=await invoke(action);if(controller.signal.aborted)return
      }
      if(action==='sections'&&env.form&&before){const hints=r.hints.filter(h=>typeof h==='string'&&s.includes(h)).slice(0,8);present(sectionsStep(env.form,before,hints));return}
      if(action==='fill'&&before){const changes=Object.entries(r.proposal??{}).filter(([k,v])=>['name','description'].includes(k)&&typeof v==='string'&&v.trim()&&v!==before[k]);if(changes.length){present(patchStep(before,{...before,...Object.fromEntries(changes)},changes.map(([k,v])=>`${k==='name'?'名称':'描述'}：${before[k]||'（空）'} → ${v}`).join('\n')));return}}
      say('助手',r.text);if(action==='ask')history.current=[...history.current.slice(-3),{question:s.slice(0,380),answer:r.text.slice(0,750)}];previousQA.current=(previousQA.current+'\n'+s).trim().slice(-500)
    }catch(e){if(!active?.signal.aborted){pending.current=undefined;trace('blocked');say('助手',e instanceof Error?e.message:'请求未完成，请重试。')}}
    finally{if(active && request.current===active && !active.signal.aborted)setBusy(false)}
  }
  const pageLabel = target?.form?.topicUnits || target?.page.kind === 'topic' ? '分析主题' : target?.form?.catalog || sceneFormOpen || target?.page.kind === 'scene' ? '分析单元' : target?.page.kind === 'ruleConfiguration' ? '规则配置' : sourceFormOpen ? '新增数据源' : '工作区'
  const example = target?.form?.topicUnits ? '帮我规划主题章节：先销售，再库存。' : target?.form?.catalog ? '帮我给这个分析单元起个名字。' : '帮我新建一个 MySQL 数据源。'
  return <div className="assistant-anchor" ref={wrapper}>
    <Button ref={trigger} className="assistant-trigger" title="智能助手" aria-label="智能助手" aria-haspopup="dialog" aria-expanded={expanded} aria-controls={expanded?panel:undefined} onClick={()=>expanded?close():setExpanded(true)}><MessageSquareText size={19} aria-hidden="true"/></Button>
    {expanded&&<section id={panel} className="assistant-dialog" role="dialog" aria-labelledby={title}>
      <header className="chat-header">
        <span className="chat-brand-mark" aria-hidden="true"><Layers2 size={23}/></span>
        <div className="chat-title"><span lang="en">RULE HUB</span><h2 id={title}>智能助手</h2></div>
        <small className="chat-scope">{pageLabel}{target?.draftRevision!==undefined && ` · r${target.draftRevision}`}</small>
        <Button className="chat-close" aria-label="关闭智能助手" onClick={()=>{close();trigger.current?.focus()}}><X size={17}/></Button>
      </header>
      <div className={'chat-thread'+(!messages.length?' chat-empty':'')} role="log" aria-live="polite" ref={thread}>
        {!messages.length && <div className="chat-welcome">
          <span className="chat-welcome-icon" aria-hidden="true"><MessageSquareText size={30} strokeWidth={1.55}/><Sparkles size={15}/></span>
          <h3>今天想处理什么？</h3><p>描述你的需求，我会结合当前页面帮你处理。</p>
          <blockquote><small>比如，你可以说</small><p>{example}</p></blockquote>
        </div>}
        {messages.map(m=><ChatMessage key={m.id} message={m}/>)}
        {busy&&<p className="chat-thinking" role="status"><span aria-hidden="true">•••</span> 助手正在处理</p>}
      </div>
      <form className="chat-composer" onSubmit={e=>{e.preventDefault();void send()}}>
        <div className="chat-input-wrap">
          <textarea aria-label="项目问题或填表要求（请勿输入密码或令牌）" placeholder={pending.current?'输入你的选择或回复…':'输入问题，或告诉我你想做什么…'} rows={2} maxLength={2600} value={question} onChange={e=>setQuestion(e.target.value)} onKeyDown={e=>{if(e.key==='Enter'&&!e.shiftKey&&!e.nativeEvent.isComposing){e.preventDefault();void send()}}}/>
          <Button className="chat-send" aria-label="发送" type="submit" disabled={busy||!question.trim()}><ArrowUp size={18}/></Button>
        </div>
        <div className="chat-footer"><small>请勿发送密码或令牌</small><small className="chat-shortcuts">Enter 发送 · Shift + Enter 换行</small></div>
      </form>
    </section>}
  </div>
}
