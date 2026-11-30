import { ArrowUpRight, Bot, Send, X } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import { APIError, admin, adminPath } from './api'
import { Button, ErrorNotice, Loading, TextArea } from './ui'

type Page = { kind: string; mode: string; resourceCode: string }
type Context = { contextId: string; pageTitle: string; quickActions: { label: string; prompt: string }[] }
type Props = { base: string; csrf: string; page: Page; draftRevision: number }

export function Assistant({ base, csrf, page, draftRevision }: Props) {
  const dialog = useRef<HTMLDialogElement>(null)
  const controller = useRef<AbortController | undefined>(undefined)
  const [instance] = useState(() => crypto.randomUUID())
  const title = useId()
  const [context, setContext] = useState<Context>()
  const [question, setQuestion] = useState('')
  const [answer, setAnswer] = useState('')
  const [source, setSource] = useState('')
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const path = base + '/assistant/contexts'

  useEffect(() => {
    const width = window.matchMedia('(min-width: 1340px)')
    function adaptDialog() {
      const node = dialog.current
      if (!node?.open) return
      const focus = node.contains(document.activeElement) ? document.activeElement as HTMLElement : null
      node.close()
      if (width.matches) node.show()
      else node.showModal()
      focus?.focus({ preventScroll: true })
    }
    width.addEventListener('change', adaptDialog)
    return () => width.removeEventListener('change', adaptDialog)
  }, [])

  useEffect(() => {
    dialog.current?.close()
    setContext(undefined)
    setBusy(false)
    setQuestion('')
    return () => controller.current?.abort()
  }, [base, page.kind, page.resourceCode, page.mode, draftRevision])

  function begin() {
    controller.current?.abort()
    const request = new AbortController()
    controller.current = request
    setAnswer('')
    setSource('')
    setError(undefined)
    setBusy(true)
    return request
  }

  async function open() {
    if (!dialog.current?.open) {
      if (window.matchMedia('(min-width: 1340px)').matches) dialog.current?.show()
      else dialog.current?.showModal()
    }
    const request = begin()
    setContext(undefined)
    try {
      const value = await admin<Context>(path, { method: 'POST', csrf, signal: request.signal,
        body: { pageInstanceId: instance, page, draftRevision } })
      if (!request.signal.aborted) setContext(value)
    } catch (error) { if (!request.signal.aborted) setError(error) }
    finally { if (controller.current === request) setBusy(false) }
  }

  async function ask(prompt: string) {
    if (!context || !prompt.trim() || busy) return
    setQuestion(prompt)
    const request = begin()
    try {
      const response = await fetch(adminPath + path + '/' + encodeURIComponent(context.contextId) + '/runs', {
        method: 'POST', credentials: 'same-origin', signal: request.signal,
        headers: { 'Content-Type': 'application/json', 'X-CSRF-Token': csrf, Accept: 'text/event-stream' },
        body: JSON.stringify({ prompt }),
      })
      if (!response.ok) {
        const problem = await response.json()
        throw new APIError(response.status, problem.requestId, problem.error)
      }
      const events = (await response.text()).trim().split('\n\n')
      if (request.signal.aborted) return
      let runId = '', text = '', origin = '', done = false
      for (const event of events) {
        const lines = event.split('\n')
        const type = lines.find(line => line.startsWith('event:'))?.slice(6).trim()
        const data = lines.find(line => line.startsWith('data:'))?.slice(5)
        if (!data) continue
        const entry = JSON.parse(data)
        if (entry.contextId !== context.contextId) continue
        if (type === 'started') runId = entry.runId
        if (!runId || entry.runId !== runId) continue
        if (type === 'text') { text += entry.delta; origin = entry.source }
        if (type === 'done') done = entry.state === 'completed'
      }
      if (!done || !text) throw new Error('未收到完整答复，请重试。')
      setAnswer(text)
      setSource(origin)
    } catch (error) { if (!request.signal.aborted) setError(error) }
    finally { if (controller.current === request) setBusy(false) }
  }

  return <>
    <Button aria-haspopup="dialog" onClick={() => void open()}><Bot size={17} aria-hidden="true" />页面助手</Button>
    {createPortal(<dialog className="dialog assistant-dialog" ref={dialog} aria-labelledby={title}
      onKeyDown={event => { if (event.key === 'Escape') dialog.current?.close() }}
      onClose={() => { if (!dialog.current?.open) controller.current?.abort() }}>
      <header className="assistant-heading">
        <span className="assistant-mark"><Bot size={22} aria-hidden="true" /></span>
        <div><h2 id={title}>页面助手</h2>
          <p className="muted">{context?.pageTitle || '当前页面'} · 已保存的草稿修订 {draftRevision}</p></div>
        <Button className="icon-button" aria-label="关闭页面助手" onClick={() => dialog.current?.close()}><X size={17} aria-hidden="true" /></Button>
      </header>
      <div className="assistant-body">
        {busy && <Loading label={context ? '正在核对页面信息' : '正在读取页面'} />}
        <ErrorNotice error={error} retry={!busy && !context ? () => void open() : undefined} />
        {context && <div className="fields">
          {context.quickActions.length > 0 && <div className="assistant-quick-actions">{context.quickActions.map(item =>
            <Button key={item.prompt} disabled={busy} onClick={() => void ask(item.prompt)}>{item.label}<ArrowUpRight size={15} aria-hidden="true" /></Button>)}</div>}
          <form className="fields" onSubmit={event => { event.preventDefault(); void ask(question) }}>
            <TextArea label="关于本页配置的问题" rows={2} maxLength={2600} value={question} onChange={event => setQuestion(event.target.value)} />
            <div className="assistant-form-actions"><Button primary type="submit" disabled={busy || !question.trim()}><Send size={15} aria-hidden="true" />提问</Button></div>
          </form>
          {answer && <section className="assistant-answer" aria-live="polite"><small>{source === 'model' ? '由 Pi 选取的页面依据' : source === 'fallback' ? '本地页面摘要' : '当前页面配置'}</small>
            <p className="assistant-message">{answer}</p></section>}
        </div>}
      </div>
    </dialog>, document.body)}
  </>
}
