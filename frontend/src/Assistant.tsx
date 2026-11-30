import { Bot, X } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { APIError, admin, adminPath, arrayValue, type JsonObject } from './api'
import { makeParams, ParameterInputs, ResultsTable } from './Preview'
import { Button, ErrorNotice, Guidance, JsonView, Loading, TextArea } from './ui'

type Page = { kind: string; mode: string; resourceCode?: string; sourceId?: string; tab?: string }
type Context = { contextId: string; pageTitle: string; capabilities: string[]; quickActions: { label: string; prompt: string }[] }
type Proposal = { proposalId: string; formRevision: number; changes: JsonObject[]; operations: JsonObject[]; canPreview: boolean }
type Preview = Parameters<typeof ResultsTable>[0]['section']
type Props = {
  base: string; csrf: string; page: Page
  draftRevision?: number; config?: JsonObject
  apply?: (config: JsonObject) => void
}

const showAssistant = false

export function Assistant(props: Props) {
  return showAssistant ? <AssistantPanel {...props} /> : null
}

function AssistantPanel({ base, csrf, page, draftRevision, config, apply }: Props) {
  const dialog = useRef<HTMLDialogElement>(null)
  const controller = useRef<AbortController | undefined>(undefined)
  const instance = useRef(crypto.randomUUID())
  const titleId = useId()
  const trigger = useRef<HTMLButtonElement>(null)
  const contextKey = JSON.stringify([base, page, draftRevision])
  const lastContextKey = useRef(contextKey)
  const [context, setContext] = useState<Context>()
  const [opened, setOpened] = useState(false)
  const [prompt, setPrompt] = useState('')
  const [text, setText] = useState('')
  const [proposal, setProposal] = useState<Proposal>()
  const [proposalBasis, setProposalBasis] = useState('')
  const [preview, setPreview] = useState<Preview>()
  const [values, setValues] = useState<Record<string, string>>({})
  const [changes, setChanges] = useState<string>()
  const [error, setError] = useState<unknown>()
  const [busy, setBusy] = useState('')
  const form = useRef({ fingerprint: '', revision: 0 })
  const fingerprint = config ? JSON.stringify(config) : ''
  if (fingerprint !== form.current.fingerprint) form.current = { fingerprint, revision: form.current.revision + 1 }
  const path = base + '/assistant/contexts'
  const stale = !!proposal && fingerprint !== proposalBasis

  function close() {
    controller.current?.abort()
    dialog.current?.close()
    setOpened(false)
    trigger.current?.focus()
  }
  useEffect(() => {
    controller.current?.abort()
    setContext(undefined); setProposal(undefined); setPreview(undefined); setText(''); setChanges(undefined)
    setBusy(''); setError(undefined)
    if (lastContextKey.current !== contextKey && dialog.current?.open) void open()
    lastContextKey.current = contextKey
    return () => controller.current?.abort()
  }, [contextKey])
  useEffect(() => {
    if (!opened) return
    const media = window.matchMedia('(min-width: 1340px)')
    const panel = dialog.current
    if (!panel) return
    function layout() {
      if (!panel || !panel.open) return
      const modal = panel.matches(':modal')
      if (modal === !media.matches) return
      panel.close()
      if (media.matches) panel.show()
      else panel.showModal()
    }
    media.addEventListener('change', layout)
    return () => media.removeEventListener('change', layout)
  }, [opened])

  async function open() {
    if (!dialog.current?.open) {
      if (window.matchMedia('(min-width: 1340px)').matches) dialog.current?.show()
      else dialog.current?.showModal()
    }
    setOpened(true); setError(undefined); setBusy('context')
    setText(''); setProposal(undefined); setPreview(undefined); setChanges(undefined)
    const request = new AbortController()
    controller.current?.abort()
    controller.current = request
    try {
      const result = await admin<Context>(path, { method: 'POST', csrf, signal: request.signal,
        body: { pageInstanceId: instance.current, page, draftRevision } })
      if (!request.signal.aborted) setContext(result)
    } catch (error) { if (!request.signal.aborted) setError(error) }
    finally { if (controller.current === request) setBusy('') }
  }

  async function run(value: string) {
    if (!context || !value.trim() || busy) return
    setPrompt(value)
    setProposal(undefined); setText(''); setPreview(undefined); setChanges(undefined); setError(undefined); setBusy('run')
    const request = new AbortController()
    controller.current = request
    const mayPropose = context.capabilities.includes('proposeSceneChanges')
    try {
      const response = await fetch(adminPath + path + '/' + encodeURIComponent(context.contextId) + '/runs', {
        method: 'POST', credentials: 'same-origin', signal: request.signal,
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf, Accept: 'text/event-stream' },
        body: JSON.stringify({ prompt: value, form: config && mayPropose ? { formRevision: form.current.revision, config } : undefined }),
      })
      if (!response.ok) {
        const result = await response.json()
        throw new APIError(response.status, result.requestId, result.error)
      }
      if (!response.body) throw new Error('助手流不可用。')
      const reader = response.body.pipeThrough(new TextDecoderStream()).getReader()
      let buffer = '', complete = false
      let runId = ''
      const handle = (event: string) => {
        const lines = event.split('\n')
        const kind = lines.find(line => line.startsWith('event:'))?.slice(6).trim()
        const payload = lines.find(line => line.startsWith('data:'))?.slice(5).trim()
        if (!kind || !payload || request.signal.aborted) return
        const entry = JSON.parse(payload)
        if (entry.contextId !== context.contextId) return
        if (kind === 'started') runId = entry.runId
        if (entry.runId !== runId) return
        if (kind === 'text') setText(old => old + (entry.delta || ''))
        if (kind === 'proposal') { setProposal(entry); setProposalBasis(fingerprint) }
        if (kind === 'error') setError(new Error(entry.message || '助手运行失败。'))
        if (kind === 'done') {
          complete = true
          if (entry.state !== 'completed') setProposal(undefined)
        }
      }
      for (;;) {
        const { done, value } = await reader.read()
        if (done) break
        buffer += value
        let boundary
        while ((boundary = buffer.indexOf('\n\n')) >= 0) {
          handle(buffer.slice(0, boundary))
          buffer = buffer.slice(boundary + 2)
        }
      }
      if (!complete && !request.signal.aborted) throw new Error('助手连接已中断，请重新发送。')
    } catch (error) {
      if (!request.signal.aborted) { setError(error); setProposal(undefined) }
    } finally { if (controller.current === request) setBusy('') }
  }

  async function operate(operation: 'preview' | 'apply' | 'revise') {
    if (!context || !proposal || !config || stale || busy) return
    setBusy(operation); setError(undefined)
    const request = new AbortController()
    controller.current = request
    try {
      const body: JsonObject = { form: { formRevision: form.current.revision, config } }
      if (operation === 'preview') {
        const params = makeParams(arrayValue<JsonObject>(config.parameterBindings), values, arrayValue<JsonObject>(config.parameterConstraints))
        if (params.error) throw new Error(params.error)
        body.params = params.params ?? {}
      }
      if (operation === 'revise') {
        try { body.changes = JSON.parse(changes || '[]') } catch { throw new Error('请输入有效的建议操作 JSON。') }
      }
      const result = await admin<{ preview?: Preview; config?: JsonObject } & Proposal>(
        path + '/' + encodeURIComponent(context.contextId) + '/proposals/' + encodeURIComponent(proposal.proposalId) + '/' + operation,
        { method: 'POST', csrf, body, signal: request.signal },
      )
      if (request.signal.aborted || form.current.fingerprint !== fingerprint) return
      if (result.preview) setPreview(result.preview)
      if (operation === 'revise') { setProposal(result); setChanges(undefined); setPreview(undefined) }
      if (operation === 'apply' && result.config) { apply?.(result.config); setProposal(undefined); setPreview(undefined); setText('变更已填入当前表单。核对后可保存草稿。') }
    } catch (error) { if (!request.signal.aborted) setError(error) }
    finally { if (controller.current === request) setBusy('') }
  }

  return <>
    <Button ref={trigger} aria-haspopup="dialog" onClick={() => void open()}><Bot size={17} aria-hidden="true" />AI 助手</Button>
    <dialog className="dialog assistant-dialog" ref={dialog} aria-labelledby={titleId} aria-describedby={titleId + '-context'}
      onCancel={e => { e.preventDefault(); close() }}>
      <div className="inline-heading"><div><h2 id={titleId}>AI 助手</h2>
        <p id={titleId + '-context'} className="muted">{context?.pageTitle || '当前页面'} · 本地助手替身</p></div>
        <Button className="icon-button" aria-label="关闭 AI 助手" tooltip="关闭 AI 助手" onClick={close}><X size={17} aria-hidden="true" /></Button>
      </div>
      {!context && busy === 'context' && <Loading label="正在加载助手" />}
      <ErrorNotice error={error} retry={!context && !busy ? () => void open() : undefined} />
      {context && <div className="fields">
        {context.quickActions.length > 0 && <div className="adaptive-grid assistant-quick-actions">{context.quickActions.map(item => <Button key={item.prompt} disabled={!!busy} onClick={() => void run(item.prompt)}>{item.label}</Button>)}</div>}
        <form className="fields" onSubmit={e => { e.preventDefault(); void run(prompt) }}>
          <TextArea label="你的问题" rows={3} value={prompt} onChange={e => setPrompt(e.target.value)} />
          <div className="actions assistant-form-actions"><Button primary type="submit" busy={busy === 'run'} disabled={!prompt.trim() || !!busy}>发送</Button>
            {busy === 'run' && <Button onClick={() => { controller.current?.abort(); setBusy(''); setProposal(undefined) }}>停止</Button>}</div>
        </form>
        {text && <p className="assistant-message" role="status">{text}</p>}
        {proposal && <section className="fields assistant-proposal">
          <h3>建议差异</h3>
          <JsonView value={proposal.changes} label="建议差异" />
          {stale && <Guidance tone="warning">表单已更新，请重新生成建议。</Guidance>}
          {changes !== undefined && <TextArea label="调整建议操作" rows={7} value={changes} onChange={e => setChanges(e.target.value)} />}
          {proposal.canPreview && config && !stale && <>
            <ParameterInputs declarations={arrayValue<JsonObject>(config.parameterBindings)} values={values} setValues={setValues} />
          </>}
          <div className="control-row">
            <Button busy={busy === 'revise'} disabled={stale || !!busy} onClick={() => changes === undefined ? setChanges(JSON.stringify(proposal.operations, null, 2)) : void operate('revise')}>
              {changes === undefined ? '调整建议' : '校验调整'}
            </Button>
            {proposal.canPreview && <Button busy={busy === 'preview'} disabled={stale || !!busy} onClick={() => void operate('preview')}>试跑建议</Button>}
            {apply && <Button primary busy={busy === 'apply'} disabled={stale || !!busy} onClick={() => void operate('apply')}>应用到表单</Button>}
          </div>
          {preview && <ResultsTable section={preview} label="建议试跑结果" />}
        </section>}
      </div>}
    </dialog>
  </>
}
