import { AlertCircle, ArrowDown, ArrowUp, Check, ChevronDown, ChevronRight, LoaderCircle, Plus, X } from 'lucide-react'
import { type ButtonHTMLAttributes, type ReactNode, type Ref, createContext, useContext, useEffect, useId, useRef, useState } from 'react'
import { APIError, type Issue, type JsonObject } from './api'

export function useLoad<T>(loader: (signal: AbortSignal) => Promise<T>, key: string) {
  const [state, setState] = useState<{ data?: T; error?: unknown; loading: boolean }>({ loading: true })
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    setState({ loading: true })
    loader(controller.signal).then(data => {
      if (!controller.signal.aborted) setState({ data, loading: false })
    }).catch(error => {
      if (!controller.signal.aborted) setState({ error, loading: false })
    })
    return () => controller.abort()
  // Each key represents the input used by the loader.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, revision])
  return { ...state, reload: () => setRevision(value => value + 1) }
}

export function Button({ children, className = '', primary = false, ...props }: ButtonHTMLAttributes<HTMLButtonElement> & { primary?: boolean; ref?: Ref<HTMLButtonElement> }) {
  return <button type="button" className={`button ${primary ? 'button-primary' : ''} ${className}`} {...props}>{children}</button>
}

export function ConfirmAction({ title, description, confirmLabel, pendingLabel, action, children, disabled, compact, label, danger }: {
  title: string
  description: string
  confirmLabel: string
  pendingLabel: string
  action: () => Promise<void>
  children: ReactNode
  disabled?: boolean
  compact?: boolean
  label?: string
  danger?: boolean
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  const descriptionId = useId()
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()
  async function execute() {
    if (pending) return
    setPending(true)
    setError(undefined)
    try {
      await action()
      dialog.current?.close()
    } catch (error) {
      setError(error)
    } finally {
      setPending(false)
    }
  }
  return <>
    <Button className={compact ? 'compact-button' : undefined} disabled={disabled} aria-label={label}
      onClick={() => { setError(undefined); dialog.current?.showModal() }}>{children}</Button>
    <dialog className="dialog" ref={dialog} aria-labelledby={titleId} aria-describedby={descriptionId}
      onCancel={event => { if (pending) event.preventDefault() }}>
      <h2 id={titleId}>{title}</h2>
      <p id={descriptionId}>{description}</p>
      <ErrorNotice error={error} />
      <div className="dialog-actions">
        <Button autoFocus disabled={pending} onClick={() => dialog.current?.close()}>取消</Button>
        <Button primary={!danger} className={danger ? 'button-danger' : undefined} disabled={pending}
          onClick={() => void execute()}>{pending ? pendingLabel : confirmLabel}</Button>
      </div>
    </dialog>
  </>
}

export function OrderButtons({ name, index, length, move }: { name: string; index: number; length: number; move: (from: number, to: number) => void }) {
  return <div className="order-buttons">
    <Button aria-label={`上移${name}`} title="上移" aria-disabled={index === 0} onClick={() => index > 0 && move(index, index - 1)}><ArrowUp size={15} /></Button>
    <Button aria-label={`下移${name}`} title="下移" aria-disabled={index === length - 1} onClick={() => index < length - 1 && move(index, index + 1)}><ArrowDown size={15} /></Button>
  </div>
}

export function Card({ title, subtitle, children, className = '', actions }: { title?: string; subtitle?: string; children: ReactNode; className?: string; actions?: ReactNode }) {
  return <section className={`card ${className}`}>
    {(title || actions) && <div className="card-heading">
      <div>{title && <h2>{title}</h2>}{subtitle && <p>{subtitle}</p>}</div>
      {actions && <div className="actions">{actions}</div>}
    </div>}
    {children}
  </section>
}

export function PageHead({ title, description, breadcrumb, actions, status }: { title: string; description?: string; breadcrumb?: ReactNode; actions?: ReactNode; status?: ReactNode }) {
  return <div className="page-top">
    {breadcrumb && <div className="breadcrumbs">{breadcrumb}<ChevronRight size={14} aria-hidden="true" /><span aria-current="page">{title}</span></div>}
    <div className="page-head">
      <div><div className="heading-title"><h1>{title}</h1>{status}</div>{description && <p>{description}</p>}</div>
      {actions && <div className="actions">{actions}</div>}
    </div>
  </div>
}

export function Badge({ children, tone = 'neutral' }: { children: ReactNode; tone?: 'neutral' | 'success' | 'warning' | 'primary' | 'danger' }) {
  return <span className={`badge badge-${tone}`}>{children}</span>
}

export function Loading({ label = '正在加载' }: { label?: string }) {
  return <div role="status" className="loading"><LoaderCircle size={16} aria-hidden="true" />{label}</div>
}

export function ErrorNotice({ error, retry }: { error: unknown; retry?: () => void }) {
  if (!error) return null
  const apiError = error instanceof APIError ? error : null
  const message = error instanceof Error ? error.message : '操作暂时无法完成。'
  const dependents = apiError?.body.details?.dependents
  return <div className="notice notice-error" role="alert">
    <AlertCircle size={17} aria-hidden="true" />
    <div>
      <div>{message}</div>
      {apiError?.body.field && <small>{apiError.body.field}</small>}
      {apiError?.body.details?.sectionCode !== undefined && <small>章节 {String(apiError.body.details.sectionCode)}</small>}
      {Array.isArray(dependents) && dependents.length > 0 && <ul>
        {dependents.slice(0, 8).map((item, index) => <li key={index}>{item.code} · {item.version ? 'v' + item.version : '草稿'}</li>)}
        {dependents.length > 8 && <li>另有 {dependents.length - 8} 项引用</li>}
      </ul>}
      {apiError?.requestId && <small>请求 ID {apiError.requestId}</small>}
      <IssueList issues={apiError?.body.issues} />
      {retry && <button type="button" className="text-button" onClick={retry}>重试</button>}
    </div>
  </div>
}

export function Success({ children }: { children: ReactNode }) {
  return <div className="notice notice-success" role="status"><Check size={17} aria-hidden="true" /><div>{children}</div></div>
}

export function IssueList({ issues }: { issues?: Issue[] }) {
  if (!issues?.length) return null
  return <ul className="issues">{issues.map((issue, index) => <li key={index}>{issue.message}{issue.field && <code>{issue.field}</code>}</li>)}</ul>
}

export function Empty({ children, action }: { children: ReactNode; action?: ReactNode }) {
  return <div className="empty"><p>{children}</p>{action}</div>
}

export function TableScroll({ children, label }: { children: ReactNode; label: string }) {
  return <div className="table-scroll" tabIndex={0} role="region" aria-label={label}>{children}</div>
}

export function TextInput({ label, hint, ...props }: React.InputHTMLAttributes<HTMLInputElement> & { label: string; hint?: string }) {
  return <label className="field"><span>{label}{props.required && <span aria-hidden="true" className="required"> *</span>}</span><input {...props} />{hint && <small>{hint}</small>}</label>
}

export function TextArea({ label, hint, ...props }: React.TextareaHTMLAttributes<HTMLTextAreaElement> & { label: string; hint?: string }) {
  return <label className="field"><span>{label}</span><textarea {...props} />{hint && <small>{hint}</small>}</label>
}

export function Select({ label, children, chevron, ...props }: React.SelectHTMLAttributes<HTMLSelectElement> & { label: string; chevron?: boolean }) {
  const control = <select {...props}>{children}</select>
  return <label className="field">
    <span>{label}{props.required && <span aria-hidden="true" className="required"> *</span>}</span>
    {chevron ? <span className="select-chevron">{control}<ChevronDown size={15} aria-hidden="true" /></span> : control}
  </label>
}

export const FormValidityContext = createContext<(id: string, invalid: boolean) => void>(() => {})

export function JsonField({ label, value, onChange, readOnly, kind = 'array', optional = false }: { label: string; value: unknown; onChange: (value: unknown) => void; readOnly?: boolean; kind?: 'array' | 'object'; optional?: boolean }) {
  const serialized = value === undefined && optional ? '' : JSON.stringify(value ?? (kind === 'array' ? [] : {}), null, 2)
  const [text, setText] = useState(serialized)
  const [error, setError] = useState('')
  const id = useId()
  const report = useContext(FormValidityContext)
  useEffect(() => {
    report(id, !!error)
    return () => report(id, false)
  }, [id, report, error])
  // A template, restore, or external refresh may replace this section.
  useEffect(() => {
    setText(current => {
      try {
        if (JSON.stringify(JSON.parse(current), null, 2) === serialized) return current
      } catch {
        // Invalid text remains until the value is intentionally replaced.
      }
      return serialized
    })
    setError('')
  }, [serialized])
  return <label className="field json-field"><span>{label}</span>
    <textarea spellCheck={false} rows={Math.min(16, Math.max(4, text.split('\n').length))} aria-invalid={!!error}
      className="monospace" value={text} readOnly={readOnly}
      onChange={event => {
        const next = event.target.value
        setText(next)
        if (optional && !next.trim()) {
          setError('')
          onChange(undefined)
          return
        }
        try {
          const result: unknown = JSON.parse(next)
          const valid = kind === 'array' ? Array.isArray(result) : !!result && typeof result === 'object' && !Array.isArray(result)
          if (!valid) throw new Error()
          setError('')
          onChange(result)
        } catch {
          setError(kind === 'array' ? '请输入有效的 JSON 数组。' : '请输入有效的 JSON 对象。')
        }
      }} />
    {error && <small className="field-error">{error}</small>}
  </label>
}

export function InfoPairs({ rows }: { rows: [string, ReactNode][] }) {
  return <dl className="info-pairs">{rows.map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
}

export function Status({ status }: { status?: string }) {
  const labels: Record<string, string> = {
    active: '可用', enabled: '启用', disabled: '停用', success: '连接成功', succeeded: '连接成功', passed: '连接成功', failed: '连接失败',
    testing: '正在测试', draft: '草稿', current: '当前发布', historical: '历史版本', retired: '已下线',
    revoked: '已撤销', expired: '已过期', published: '已发布', registered: '已登记',
  }
  const tone = ['active', 'enabled', 'success', 'succeeded', 'passed', 'current', 'published', 'registered'].includes(status || '') ? 'success'
    : ['failed', 'revoked', 'expired'].includes(status || '') ? 'danger' : 'neutral'
  return <Badge tone={tone}>{status ? labels[status] || status : '未测试'}</Badge>
}

export function JsonView({ value, label }: { value: JsonObject | unknown[]; label: string }) {
  return <pre className="json-view" tabIndex={0} aria-label={label}>{JSON.stringify(value, null, 2)}</pre>
}

export function AddButton({ children, onClick }: { children: ReactNode; onClick: () => void }) {
  return <Button onClick={onClick}><Plus size={16} aria-hidden="true" />{children}</Button>
}

export function RemoveButton({ name, onClick }: { name: string; onClick: () => void }) {
  return <Button className="icon-button" title={name} aria-label={name} onClick={onClick}><X size={17} aria-hidden="true" /></Button>
}
