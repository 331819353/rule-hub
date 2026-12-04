import { AlertCircle, ArrowDown, ArrowUp, Check, ChevronRight, Inbox, Info, LoaderCircle, Plus, Search, TriangleAlert, X } from 'lucide-react'
import { type ButtonHTMLAttributes, type ReactNode, type Ref, createContext, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { APIError, type Issue, type JsonObject } from './api'
export { DateInput } from './DateInput'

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

export function Button({
  children, className = '', primary = false, busy = false, tooltip, title,
  disabled, onPointerEnter, onPointerLeave, onFocus, onBlur, onClick, ...props
}: ButtonHTMLAttributes<HTMLButtonElement> & {
  primary?: boolean
  busy?: boolean
  tooltip?: string
  ref?: Ref<HTMLButtonElement>
}) {
  const hint = tooltip ?? title
  const hintId = useId()
  const bubble = useRef<HTMLSpanElement>(null)
  const anchor = useRef<HTMLButtonElement>(null)
  const dismissTimer = useRef<number | undefined>(undefined)
  const listeners = useRef<AbortController | null>(null)
  const customTooltip = !!hint && typeof HTMLElement !== 'undefined' && 'showPopover' in HTMLElement.prototype
  const description = [props['aria-describedby'], customTooltip && hint !== props['aria-label'] && hintId].filter(Boolean).join(' ') || undefined

  useEffect(() => () => {
    window.clearTimeout(dismissTimer.current)
    listeners.current?.abort()
  }, [])

  function hideHint() {
    window.clearTimeout(dismissTimer.current)
    listeners.current?.abort()
    if (bubble.current?.matches(':popover-open')) bubble.current.hidePopover()
  }

  function scheduleHintDismissal() {
    if (!bubble.current?.matches(':popover-open')) return
    window.clearTimeout(dismissTimer.current)
    dismissTimer.current = window.setTimeout(() => {
      if (!anchor.current?.matches(':hover, :focus-visible') && !bubble.current?.matches(':hover')) hideHint()
    }, 160)
  }

  function showHint(trigger: HTMLButtonElement) {
    const element = bubble.current
    if (!element || trigger.getAttribute('aria-expanded') === 'true') return
    window.clearTimeout(dismissTimer.current)
    if (element.matches(':popover-open')) return
    anchor.current = trigger
    element.showPopover()
    const positionHint = () => {
      const bounds = trigger.getBoundingClientRect()
      if (bounds.bottom <= 0 || bounds.top >= window.innerHeight) {
        hideHint()
        return
      }
      const { width, height } = element.getBoundingClientRect()
      const left = bounds.left + (bounds.width - width) / 2
      const top = bounds.bottom + height + 16 > window.innerHeight ? bounds.top - height - 8 : bounds.bottom + 8
      element.style.left = Math.max(8, Math.min(left, window.innerWidth - width - 8)) + 'px'
      element.style.top = Math.max(8, top) + 'px'
    }

    listeners.current?.abort()
    const controller = new AbortController()
    listeners.current = controller
    window.addEventListener('scroll', positionHint, { capture: true, signal: controller.signal })
    window.addEventListener('resize', positionHint, { signal: controller.signal })
    window.addEventListener('pointerdown', event => {
      if (!element.contains(event.target as Node)) hideHint()
    }, { signal: controller.signal })
    window.addEventListener('keydown', event => {
      if (event.key === 'Escape' && element.matches(':popover-open')) {
        event.preventDefault()
        hideHint()
      }
    }, { signal: controller.signal })
    positionHint()
  }

  return <>
    <button type="button" className={`button ${primary ? 'button-primary' : ''} ${className}`} {...props}
      disabled={disabled || busy} aria-busy={busy || props['aria-busy']} aria-describedby={description}
      title={customTooltip ? undefined : hint}
      onClick={event => { hideHint(); onClick?.(event) }}
      onPointerEnter={event => {
        onPointerEnter?.(event)
        if (event.pointerType !== 'touch') showHint(event.currentTarget)
      }}
      onPointerLeave={event => { onPointerLeave?.(event); scheduleHintDismissal() }}
      onFocus={event => {
        onFocus?.(event)
        if (event.currentTarget.matches(':focus-visible')) showHint(event.currentTarget)
      }}
      onBlur={event => { onBlur?.(event); scheduleHintDismissal() }}>
      {busy && <ProgressSpinner />}
      {children}
    </button>
    {customTooltip && <span id={hintId} ref={bubble} role="tooltip" className="tooltip" popover="manual"
      onPointerEnter={() => window.clearTimeout(dismissTimer.current)} onPointerLeave={scheduleHintDismissal}>{hint}</span>}
  </>
}

export function ConfirmDialog({ open, title, description, confirmLabel, onConfirm, onDismiss, pending, pendingLabel, error, danger }: {
  open: boolean
  title: string
  description: string
  confirmLabel: string
  onConfirm: () => void
  onDismiss: () => void
  pending?: boolean
  pendingLabel?: string
  error?: unknown
  danger?: boolean
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const titleId = useId()
  const descriptionId = useId()
  useEffect(() => {
    const element = dialog.current
    if (open && element && !element.open) element.showModal()
    if (!open && element?.open) element.close()
  }, [open])
  return <dialog className="dialog" ref={dialog} aria-labelledby={titleId} aria-describedby={descriptionId}
    onCancel={event => { event.preventDefault(); if (!pending) onDismiss() }}>
    <h2 id={titleId}>{title}</h2>
    <p id={descriptionId}>{description}</p>
    <ErrorNotice error={error} />
    <div className="dialog-actions">
      <Button disabled={pending} onClick={onDismiss}>取消</Button>
      <Button primary={!danger} className={danger ? 'button-danger' : undefined} busy={pending}
        onClick={onConfirm}>{pending ? pendingLabel : confirmLabel}</Button>
    </div>
  </dialog>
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
  const [open, setOpen] = useState(false)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<unknown>()
  async function execute() {
    if (pending) return
    setPending(true)
    setError(undefined)
    try {
      await action()
      setOpen(false)
    } catch (error) {
      setError(error)
    } finally {
      setPending(false)
    }
  }
  return <>
    <Button className={compact ? 'compact-button' : undefined} data-danger={danger || undefined} disabled={disabled} aria-label={label} aria-haspopup="dialog"
      onClick={() => { setError(undefined); setOpen(true) }}>{children}</Button>
    <ConfirmDialog open={open} title={title} description={description} confirmLabel={confirmLabel}
      pending={pending} pendingLabel={pendingLabel} error={error} danger={danger}
      onConfirm={() => void execute()} onDismiss={() => setOpen(false)} />
  </>
}

export function OrderButtons({ name, index, length, move }: { name: string; index: number; length: number; move: (from: number, to: number) => void }) {
  return <div className="order-buttons">
    <Button aria-label={`上移${name}`} title="上移" aria-disabled={index === 0} onClick={() => index > 0 && move(index, index - 1)}><ArrowUp size={15} /></Button>
    <Button aria-label={`下移${name}`} title="下移" aria-disabled={index === length - 1} onClick={() => index < length - 1 && move(index, index + 1)}><ArrowDown size={15} /></Button>
  </div>
}

export function Card({ title, subtitle, children, className = '', actions, tone }: {
  title?: string; subtitle?: string; children: ReactNode; className?: string; actions?: ReactNode; tone?: 'highlight'
}) {
  return <section className={`card ${className}`} data-tone={tone}>
    {(title || subtitle || actions) && <div className="card-heading">
      {(title || subtitle) && <div>{title && <h2>{title}</h2>}{subtitle && <p>{subtitle}</p>}</div>}
      {actions && <div className="actions">{actions}</div>}
    </div>}
    {children}
  </section>
}

export function PageHead({ title, description, breadcrumb, actions, status }: { title: string; description?: string; breadcrumb?: ReactNode; actions?: ReactNode; status?: ReactNode }) {
  return <header className="page-top">
    {breadcrumb && <nav className="breadcrumbs" aria-label="当前位置">{breadcrumb}<ChevronRight size={14} aria-hidden="true" /><span aria-current="page">{title}</span></nav>}
    <div className="page-head">
      <div><div className="heading-title"><h1>{title}</h1>{status}</div>{description && <p>{description}</p>}</div>
      {actions && <div className="actions">{actions}</div>}
    </div>
  </header>
}

export function Badge({ children, tone = 'neutral' }: { children: ReactNode; tone?: 'neutral' | 'success' | 'warning' | 'primary' | 'danger' }) {
  return <span className={`badge badge-${tone}`}>{children}</span>
}

// Share the same fixed-size animated arc across inline status messages and busy buttons.
export function ProgressSpinner() {
  return <LoaderCircle className="progress-spinner" size={16} aria-hidden="true" />
}

export function Loading({ label = '正在加载' }: { label?: string }) {
  return <div role="status" className="loading"><ProgressSpinner />{label}</div>
}

export const AssistantDiagnostics = createContext<import('./assistantDiagnostics').DiagnosticRegistry | undefined>(undefined)

export function ErrorNotice({ error, retry, readOnlyRetry = false, operation = '页面请求' }: { error: unknown; retry?: () => void; readOnlyRetry?: boolean; operation?: string }) {
  const diagnostics = useContext(AssistantDiagnostics)
  const apiError = error instanceof APIError ? error : null
  const node = useRef<HTMLDivElement>(null)
  const ticket = useMemo(() => Symbol('visible API failure'), [apiError, diagnostics])
  const consumed = useRef<symbol | undefined>(undefined)
  useLayoutEffect(() => {
    if (!diagnostics || !apiError || !node.current) return
    const visible = () => !!node.current?.isConnected && !!node.current.getClientRects().length && !node.current.closest('[hidden], [inert]')
    const paths = [apiError.body.field, ...(apiError.body.issues ?? []).map(issue => issue.field)]
    const fields = [...new Set(paths.filter((p): p is string => typeof p === 'string' && /^\/[\w/-]{1,120}$/.test(p)))].slice(0,5)
    // Only navigate to an exact, top-level named field in this notice's own form. Never read its value.
    const fieldTarget = () => {
      const form = node.current?.closest('form')
      for (const path of fields) {
        if (!/^\/[\w-]+$/.test(path)) continue
        const control = form?.elements.namedItem(path.slice(1))
        if (control instanceof HTMLElement && control.matches('input:not([type=hidden]),textarea,select') && !control.matches(':disabled') && control.getClientRects().length) return control
      }
    }
    const safeRetry = readOnlyRetry && retry && [502,503,504].includes(apiError.status) ? retry : undefined
    diagnostics.set(ticket, { operation, visible, code: /^[A-Z0-9_]{1,80}$/.test(apiError.body.code) ? apiError.body.code : 'API_ERROR',
      status: apiError.status, requestId: /^[\w-]{1,100}$/.test(apiError.requestId) ? apiError.requestId : '',
      fields, fieldTarget: [400,422].includes(apiError.status) ? fieldTarget : undefined,
      retry: safeRetry && consumed.current !== ticket ? () => {
        if (consumed.current === ticket || !visible()) return
        consumed.current = ticket
        const current = diagnostics.get(ticket); if (current) current.retry = undefined
        safeRetry()
      } : undefined,
    })
    return () => { diagnostics.delete(ticket) }
  }, [diagnostics, ticket, apiError, retry, readOnlyRetry, operation])
  if (!error) return null
  const message = error instanceof Error ? error.message : '操作暂时无法完成。'
  const dependents = apiError?.body.details?.dependents
  const affected = apiError?.body.details?.affected
  const datasetName = apiError?.body.details?.datasetName
  const rule = apiError?.body.field?.match(/^\/config\/agent(Logic|Style)Rules\/(\d+)(?:\/|$)/)
  return <div className="notice notice-error" role="alert" ref={node}>
    <AlertCircle size={17} aria-hidden="true" />
    <div>
      <div>{message}</div>
      {(typeof datasetName === 'string' || rule) && <small>{[
        typeof datasetName === 'string' && datasetName,
        rule && (rule[1] === 'Logic' ? '逻辑规则草稿 ' : '样式规则草稿 ') + (Number(rule[2]) + 1),
      ].filter(Boolean).join(' · ')}</small>}
      {apiError?.body.field && <small>{apiError.body.field}</small>}
      {apiError?.body.details?.sectionCode !== undefined && <small>主题内单元 {String(apiError.body.details.sectionCode)}</small>}
      {Array.isArray(dependents) && dependents.length > 0 && <ul>
        {dependents.slice(0, 8).map((item, index) => <li key={index}>{item.code} · {item.version ? 'v' + item.version : '草稿'}</li>)}
        {dependents.length > 8 && <li>另有 {dependents.length - 8} 项引用</li>}
      </ul>}
      {Array.isArray(affected) && affected.length > 0 && <ul>
        {affected.slice(0, 8).map((item, index) => <li key={index}>{item.name || item.code} · v{item.version} · {item.problem}</li>)}
        {affected.length > 8 && <li>另有 {affected.length - 8} 项受影响</li>}
      </ul>}
      {apiError?.requestId && <small>请求 ID {apiError.requestId}</small>}
      <IssueList issues={apiError?.body.issues} />
      {retry && <button type="button" className="text-button" onClick={retry}>重试</button>}
      {diagnostics && apiError && <button type="button" className="text-button" onClick={() => {
        window.dispatchEvent(new CustomEvent('rulehub:diagnose', {detail:ticket}))
      }}>让助手诊断</button>}
    </div>
  </div>
}

export function Success({ children }: { children: ReactNode }) {
  return <div className="notice notice-success" role="status"><Check size={17} aria-hidden="true" /><div>{children}</div></div>
}

export function Guidance({ children, tone = 'info', className = '' }: {
  children: ReactNode; tone?: 'info' | 'warning'; className?: string
}) {
  const Icon = tone === 'warning' ? TriangleAlert : Info
  return <div className={`guidance guidance-${tone} ${className}`}><Icon size={16} aria-hidden="true" /><div>{children}</div></div>
}

export function IssueList({ issues }: { issues?: Issue[] }) {
  if (!issues?.length) return null
  return <ul className="issues">{issues.map((issue, index) => <li key={index}>{issue.message}{issue.field && <code>{issue.field}</code>}</li>)}</ul>
}

export function Empty({ children, action }: { children: ReactNode; action?: ReactNode }) {
  return <div className="empty"><div className="empty-message"><Inbox size={17} aria-hidden="true" /><p>{children}</p></div>{action}</div>
}

export function TableScroll({ children, label }: { children: ReactNode; label: string }) {
  return <div className="table-scroll" tabIndex={0} role="region" aria-label={label}>{children}</div>
}

export function TextInput({ label, hint, ...props }: React.InputHTMLAttributes<HTMLInputElement> & { label: string; hint?: string }) {
  const labelId = useId()
  const hintId = labelId + '-hint'
  const description = [props['aria-describedby'], hint && hintId].filter(Boolean).join(' ') || undefined
  return <label className="field"><span id={labelId}>{label}{props.required && <span aria-hidden="true" className="required"> *</span>}</span>
    <input {...props} aria-labelledby={props['aria-labelledby'] ?? (props['aria-label'] ? undefined : labelId)}
      aria-describedby={description} />{hint && <small id={hintId}>{hint}</small>}</label>
}

export function TextArea({ label, hint, ...props }: React.TextareaHTMLAttributes<HTMLTextAreaElement> & { label: string; hint?: string }) {
  const labelId = useId()
  const hintId = labelId + '-hint'
  const description = [props['aria-describedby'], hint && hintId].filter(Boolean).join(' ') || undefined
  return <label className="field"><span id={labelId}>{label}{props.required && <span aria-hidden="true" className="required"> *</span>}</span>
    <textarea {...props} aria-labelledby={props['aria-labelledby'] ?? (props['aria-label'] ? undefined : labelId)}
      aria-describedby={description} />{hint && <small id={hintId}>{hint}</small>}</label>
}

export function SearchInput({ label, ...props }: React.InputHTMLAttributes<HTMLInputElement> & { label: string; ref?: Ref<HTMLInputElement> }) {
  return <label className="search search-input">
    <Search size={16} aria-hidden="true" />
    <input {...props} type="search" aria-label={label} />
  </label>
}

/** Render a labelled native select. The shared control style reserves space for its arrow. */
export function Select({ label, children, ...props }: React.SelectHTMLAttributes<HTMLSelectElement> & { label: string }) {
  return <label className="field">
    <span>{label}{props.required && <span aria-hidden="true" className="required"> *</span>}</span>
    <select {...props}>{children}</select>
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
    <textarea spellCheck={false} rows={Math.min(16, Math.max(4, text.split('\n').length))} aria-invalid={!!error} aria-describedby={error ? id + '-error' : undefined}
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
    {error && <small id={id + '-error'} className="field-error">{error}</small>}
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
