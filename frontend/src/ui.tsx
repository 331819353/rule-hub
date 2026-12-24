import { AlertCircle, ArrowDown, ArrowUp, Check, ChevronRight, CircleHelp, Inbox, Info, SearchX, ShieldAlert, type LucideIcon, LoaderCircle, Plus, Search, TriangleAlert, X } from 'lucide-react'
import { type ButtonHTMLAttributes, type ReactNode, type Ref, createContext, useContext, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { APIError, type Issue, type JsonObject } from './api'
import { issueLocation } from './configLabels'
import { useIndicator, useListMotion, useReveal } from './Motion'
export { DateInput } from './DateInput'

/** 仅在调用方明确要求时保留同一资源的上次结果，避免局部刷新卸载列表并使页面高度骤降。 */
export function useLoad<T>(loader: (signal: AbortSignal) => Promise<T>, key: string,
  { keepDataOnReload = false }: { keepDataOnReload?: boolean } = {}) {
  const [state, setState] = useState<{ key: string; data?: T; error?: unknown; loading: boolean }>({ key, loading: true })
  const [revision, setRevision] = useState(0)
  useEffect(() => {
    const controller = new AbortController()
    setState(previous => ({ key, loading: true, data: keepDataOnReload && previous.key === key ? previous.data : undefined }))
    loader(controller.signal).then(data => {
      if (!controller.signal.aborted) setState({ key, data, loading: false })
    }).catch(error => {
      if (controller.signal.aborted) return
      // 断网或服务暂时不可用时允许重试。权限变更或资源失效必须移除旧内容。
      const temporary = error instanceof TypeError || (error instanceof APIError && error.status >= 500)
      setState(previous => ({
        key, error, loading: false,
        data: keepDataOnReload && temporary && previous.key === key ? previous.data : undefined,
      }))
    })
    return () => controller.abort()
  // Each key represents the input used by the loader.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, revision, keepDataOnReload])
  const { key: loadedKey, ...result } = state
  return { ...(keepDataOnReload && loadedKey !== key ? { loading: true } : result), reload: () => setRevision(value => value + 1) }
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
  const hint = tooltip ?? title ?? (className.includes('icon-button') ? props['aria-label'] : undefined)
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
    if (!element || (trigger.hasAttribute('aria-haspopup') && trigger.getAttribute('aria-expanded') === 'true')) return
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
      const { offsetWidth: width, offsetHeight: height } = element
      const left = bounds.left + (bounds.width - width) / 2
      const top = bounds.bottom + height + 16 > window.innerHeight ? bounds.top - height - 8 : bounds.bottom + 8
      element.style.left = Math.max(8, Math.min(left, window.innerWidth - width - 8)) + 'px'
      element.style.top = Math.max(8, Math.min(top, window.innerHeight - height - 8)) + 'px'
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

/**
 * 说明提示：放在标题或字段名旁的问号图标。悬停或键盘聚焦时以浮层显示说明文字，不占用版面；
 * 复用 Button 的 popover 提示，读屏软件通过 aria-describedby 读取同一段说明。
 */
export function HelpTip({ text, label = '说明' }: { text?: string; label?: string }) {
  if (!text) return null
  return <Button className="icon-button help-tip" aria-label={label} tooltip={text}><CircleHelp size={14} aria-hidden="true" /></Button>
}

/** 判断控件是否处于校验失败状态：失败时提示属于错误信息，需要直接显示在控件下方。 */
function invalidState(value: React.AriaAttributes['aria-invalid']) {
  return value === true || value === 'true' || value === 'grammar' || value === 'spelling'
}

/** 共用原生弹窗标题栏。关闭按钮沿用取消事件，让发布、保存和版本回退仍能阻止关闭。 */
export function DialogHeading({ id, children, icon: Icon, pending, headingRef }: {
  id: string; children: ReactNode; icon?: LucideIcon; pending?: boolean; headingRef?: Ref<HTMLHeadingElement>
}) {
  return <div className="dialog-heading">
    {Icon && <Icon size={20} aria-hidden />}
    <h2 id={id} ref={headingRef} tabIndex={headingRef ? -1 : undefined}>{children}</h2>
    <Button className="icon-button" aria-label="关闭窗口" disabled={pending} onClick={event => {
      const dialog = event.currentTarget.closest('dialog')
      if (!dialog) return
      if (typeof dialog.requestClose === 'function') dialog.requestClose()
      else if (dialog.dispatchEvent(new Event('cancel', { cancelable: true }))) dialog.close()
    }}><X size={18} aria-hidden /></Button>
  </div>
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
  return <dialog className="dialog confirm-dialog" ref={dialog} aria-labelledby={titleId} aria-describedby={descriptionId}
    onCancel={event => { event.preventDefault(); if (!pending) onDismiss() }}>
    <h2 id={titleId} className="dialog-heading" data-danger={danger || undefined}>
      {danger ? <TriangleAlert size={21} aria-hidden /> : <Info size={21} aria-hidden />}{title}
    </h2>
    <p id={descriptionId}>{description}</p>
    <ErrorNotice error={error} />
    <div className="dialog-actions">
      <Button disabled={pending} onClick={onDismiss}>取消</Button>
      <Button primary={!danger} className={danger ? 'button-danger' : undefined} busy={pending}
        onClick={onConfirm}>{pending ? pendingLabel : confirmLabel}</Button>
    </div>
  </dialog>
}

export function ConfirmAction({ title, description, confirmLabel, pendingLabel, action, children, disabled, compact, label, tooltip, danger }: {
  title: string
  description: string
  confirmLabel: string
  pendingLabel: string
  action: () => Promise<void>
  children: ReactNode
  disabled?: boolean
  compact?: boolean
  label?: string
  /** 只显示图标时的悬停提示。 */
  tooltip?: string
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
    <Button className={compact ? 'compact-button' : undefined} data-danger={danger || undefined} disabled={disabled} aria-label={label} tooltip={tooltip} aria-haspopup="dialog"
      onClick={() => { setError(undefined); setOpen(true) }}>{children}</Button>
    <ConfirmDialog open={open} title={title} description={description} confirmLabel={confirmLabel}
      pending={pending} pendingLabel={pendingLabel} error={error} danger={danger}
      onConfirm={() => void execute()} onDismiss={() => setOpen(false)} />
  </>
}

export function OrderButtons({ name, index, length, move }: { name: string; index: number; length: number; move: (from: number, to: number) => void }) {
  return <div className="order-buttons">
    <Button aria-label={`上移${name}`} title="上移" aria-disabled={index === 0} onClick={() => index > 0 && move(index, index - 1)}><ArrowUp size={16} /></Button>
    <Button aria-label={`下移${name}`} title="下移" aria-disabled={index === length - 1} onClick={() => index < length - 1 && move(index, index + 1)}><ArrowDown size={16} /></Button>
  </div>
}

/** 标签栏只处理选中指示条，链接和按钮仍使用页面提供的路由或切换函数。 */
export function Tabs({ label, active, children, buttons = false }: {
  label: string; active: string; children: ReactNode; buttons?: boolean
}) {
  const ref = useRef<HTMLElement>(null)
  useIndicator(ref, active)
  return <nav ref={ref} className="route-tabs" aria-label={label} role={buttons ? 'group' : undefined}>{children}</nav>
}

/** 分段切换：一组互斥的视图按钮，选中底块从原选项滑到新选项。active 变化时重新测量位置。 */
export function Segmented({ label, active, className = '', children }: {
  label: string; active: string; className?: string; children: ReactNode
}) {
  const ref = useRef<HTMLDivElement>(null)
  useIndicator(ref, active)
  return <div ref={ref} className={'preview-view-switch ' + className} role="group" aria-label={label}>{children}</div>
}

/**
 * 表格行内的图标按钮文字。宽表格只显示图标，悬停显示提示；窄屏卡片空间充足时显示文字。
 * 文字始终保留在页面结构中，读屏软件可以读到。
 */
export function ActionLabel({ children }: { children: ReactNode }) {
  return <span className="action-label">{children}</span>
}

/** 卡片的标题、操作和说明均按需呈现。保留子元素结构，兼容表格、编辑器和报告布局。 */
/** 卡片容器。subtitle 显示元数据（如数量、来源），help 为说明文字，以标题旁的问号提示呈现。 */
export function Card({ title, subtitle, help, status, children, className = '', actions, tone, icon: Icon }: {
  title?: string; subtitle?: string; help?: string; status?: ReactNode; children: ReactNode; className?: string; actions?: ReactNode; tone?: 'highlight'; icon?: LucideIcon
}) {
  const ref = useReveal<HTMLElement>()
  return <section ref={ref} className={`card ${className}`} data-tone={tone}>
    {(title || subtitle || actions) && <div className="card-heading">
      {(title || subtitle) && <div>{title && <h2>{Icon && <Icon size={20} aria-hidden />}{title}<HelpTip text={help} label={title + '说明'} />{status}</h2>}{subtitle && <p>{subtitle}</p>}</div>}
      {actions && <div className="actions">{actions}</div>}
    </div>}
    {children}
  </section>
}

/**
 * 子页面标题上报：带 breadcrumb 的 PageHead 是某个导航页的下级页面（新建、详情等），
 * 把自身标题交给顶栏，顶栏据此显示「上级页面 › 当前页面」；离开时清除。
 */
export const SubPageTitle = createContext<((title?: string) => void) | undefined>(undefined)

/**
 * 页头。description 显示标识等元数据，help 为页面说明，以标题旁的问号提示呈现。
 * sticky 用于编辑页：滚动长表单时标题、保存状态和发布按钮停在顶栏下方。标题与操作可能换行，
 * 因此把实测高度写入 --editor-head，供其下的页签栏和预览栏计算停留位置。
 */
export function PageHead({ title, description, help, breadcrumb, actions, status, sticky }: { sticky?: boolean; title: string; description?: string; help?: string; breadcrumb?: ReactNode; actions?: ReactNode; status?: ReactNode }) {
  const report = useContext(SubPageTitle)
  const sub = !!breadcrumb
  useEffect(() => {
    if (!sub || !report) return
    report(title)
    return () => report(undefined)
  }, [sub, title, report])
  const head = useRef<HTMLElement>(null)
  useLayoutEffect(() => {
    const node = head.current
    if (!sticky || !node) return
    const root = document.documentElement.style
    const measure = () => root.setProperty('--editor-head', node.offsetHeight + 'px')
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(node)
    return () => { observer.disconnect(); root.removeProperty('--editor-head') }
  }, [sticky])
  return <header ref={head} className="page-top" data-sticky={sticky || undefined}>
    {breadcrumb && <nav className="breadcrumbs" aria-label="当前位置">{breadcrumb}<ChevronRight size={14} aria-hidden="true" /><span aria-current="page">{title}</span></nav>}
    <div className="page-head">
      <div><div className="heading-title"><h1>{title}</h1><HelpTip text={help} label={title + '说明'} />{status}</div>{description && <p>{description}</p>}</div>
      {actions && <div className="actions">{actions}</div>}
    </div>
  </header>
}

export function Badge({ children, changed, tone = 'neutral' }: { children: ReactNode; changed?: boolean; tone?: 'neutral' | 'success' | 'warning' | 'primary' | 'danger' | 'processing' }) {
  return <span className={`badge badge-${tone}`} data-changed={changed || undefined}>{children}</span>
}

// Share the same fixed-size animated arc across inline status messages and busy buttons.
export function ProgressSpinner() {
  return <LoaderCircle className="progress-spinner" size={16} aria-hidden="true" />
}

/** 局部请求沿用紧凑提示。列表、指标与详情首次等待时以相应结构预留阅读空间。 */
export function Loading({ label = '正在加载', shape }: {
  label?: string; shape?: 'metrics' | 'table' | 'detail' | 'report' | 'library' | 'chart'
}) {
  return <div role="status" className="loading" data-shape={shape}>
    <span className={shape ? 'sr-only' : 'loading-label'}>{!shape && <ProgressSpinner />}{label}</span>
    {shape && <div aria-hidden className="skeleton"><i/><i/><i/></div>}
  </div>
}

export function ErrorNotice({ error, retry }: { error: unknown; retry?: () => void }) {
  if (!error) return null
  const apiError = error instanceof APIError ? error : null
  const message = error instanceof Error ? error.message : '操作暂时无法完成。'
  const dependents = apiError?.body.details?.dependents
  const datasetName = apiError?.body.details?.datasetName
  const rule = apiError?.body.field?.match(/^\/config\/agent(Logic|Style)Rules\/(\d+)(?:\/|$)/)
  return <div className="notice notice-error" role="alert">
    <AlertCircle size={17} aria-hidden="true" />
    <div>
      <div>{message}</div>
      {(typeof datasetName === 'string' || rule) && <small>{[
        typeof datasetName === 'string' && datasetName,
        rule && (rule[1] === 'Logic' ? '逻辑规则草稿 ' : '样式规则草稿 ') + (Number(rule[2]) + 1),
      ].filter(Boolean).join(' · ')}</small>}
      {apiError?.body.field && <small>{apiError.body.field}</small>}
      {apiError?.body.details?.sectionCode !== undefined && <small>{typeof apiError.body.details.sectionTitle === 'string'
        ? `分析单元「${apiError.body.details.sectionTitle}」` : `主题内单元 ${String(apiError.body.details.sectionCode)}`}</small>}
      {Array.isArray(dependents) && dependents.length > 0 && <ul>
        {dependents.slice(0, 8).map((item, index) => <li key={index}>{item.code} · {item.version ? 'v' + item.version : '草稿'}</li>)}
        {dependents.length > 8 && <li>另有 {dependents.length - 8} 项引用</li>}
      </ul>}
      {(apiError?.body.code || apiError?.requestId) && <small>{[
        apiError.body.code && '错误码 ' + apiError.body.code, apiError.requestId && '请求 ID ' + apiError.requestId,
      ].filter(Boolean).join(' · ')}</small>}
      <IssueList issues={apiError?.body.issues} />
      {retry && <button type="button" className="text-button" onClick={retry}>重试</button>}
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
  return <ul className="issues">{issues.map((issue, index) => <li key={index}>{issue.message}{issueLocation(issue.field) && <small>{issueLocation(issue.field)}</small>}</li>)}</ul>
}

/** 通过不同图标和原有业务说明区分权限、筛选与空列表。按钮只由业务页传入。 */
export function Empty({ children, action, kind = 'empty' }: {
  children: ReactNode; action?: ReactNode; kind?: 'empty' | 'filter' | 'denied'
}) {
  const Icon = kind === 'denied' ? ShieldAlert : kind === 'filter' ? SearchX : Inbox
  return <div className="empty" data-kind={kind}><div className="empty-message">
    <span className="empty-symbol"><Icon size={32} aria-hidden /></span><p>{children}</p>
  </div>{action}</div>
}

/** 只根据上游声明的数值类型右对齐。保留编码、原始精度、空值与业务格式。 */
export function numericColumn(type?: string) {
  return /^(number|integer|int|bigint|float|double|decimal|numeric|money)(?:$|\()/i.test(type || '') ? 'numeric' : undefined
}

/** 表格容器，窄屏时自身横向滚动。行的出现、移位和新增由 useListMotion 统一呈现。 */
export function TableScroll({ children, label }: { children: ReactNode; label: string }) {
  const ref = useRef<HTMLDivElement>(null)
  useListMotion(ref, ':scope > table > tbody > tr')
  return <div ref={ref} className="table-scroll" tabIndex={0} role="region" aria-label={label}>{children}</div>
}

/** 算子卡片网格。筛选后留下的卡片滑到新位置，让用户看清哪些被筛掉。 */
export function TileGrid({ children }: { children: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null)
  useListMotion(ref, ':scope > *')
  return <div ref={ref} className="hub-grid operator-grid">{children}</div>
}

/**
 * 字段名行：字段名本身带 id 供输入框引用为名称；有说明且未处于错误状态时，在字段名旁放问号提示。
 * 问号按钮放在名称元素之外，不会混入输入框的可访问名称。
 */
export function FieldLabel({ id, label, required, hint, invalid }: {
  id: string; label: string; required?: boolean; hint?: string; invalid?: React.AriaAttributes['aria-invalid']
}) {
  return <span className="field-label">
    <span id={id}>{label}{required && <span aria-hidden="true" className="required"> *</span>}</span>
    {!invalidState(invalid) && <HelpTip text={hint} label={label + '说明'} />}
  </span>
}

/**
 * 字段说明文本：错误状态下直接显示在控件下方；其余情况仅供读屏软件读取（视觉上由问号提示呈现）。
 */
export function FieldHint({ id, hint, invalid }: { id: string; hint?: string; invalid?: React.AriaAttributes['aria-invalid'] }) {
  if (!hint) return null
  return <small id={id} className={invalidState(invalid) ? undefined : 'sr-only'}>{hint}</small>
}

export function TextInput({ label, hint, ...props }: React.InputHTMLAttributes<HTMLInputElement> & { label: string; hint?: string }) {
  const labelId = useId()
  const hintId = labelId + '-hint'
  const description = [props['aria-describedby'], hint && hintId].filter(Boolean).join(' ') || undefined
  return <label className="field"><FieldLabel id={labelId} label={label} required={props.required} hint={hint} invalid={props['aria-invalid']} />
    <input {...props} aria-labelledby={props['aria-labelledby'] ?? (props['aria-label'] ? undefined : labelId)}
      aria-describedby={description} /><FieldHint id={hintId} hint={hint} invalid={props['aria-invalid']} /></label>
}

export function TextArea({ label, hint, inputRef, ...props }: React.TextareaHTMLAttributes<HTMLTextAreaElement> & { label: string; hint?: string; inputRef?: Ref<HTMLTextAreaElement> }) {
  const labelId = useId()
  const hintId = labelId + '-hint'
  const description = [props['aria-describedby'], hint && hintId].filter(Boolean).join(' ') || undefined
  return <label className="field"><FieldLabel id={labelId} label={label} required={props.required} hint={hint} invalid={props['aria-invalid']} />
    <textarea {...props} ref={inputRef} aria-labelledby={props['aria-labelledby'] ?? (props['aria-label'] ? undefined : labelId)}
      aria-describedby={description} /><FieldHint id={hintId} hint={hint} invalid={props['aria-invalid']} /></label>
}

export function SearchInput({ label, ...props }: React.InputHTMLAttributes<HTMLInputElement> & { label: string; ref?: Ref<HTMLInputElement> }) {
  return <label className="search search-input">
    <Search size={16} aria-hidden="true" />
    <input {...props} type="search" aria-label={label} />
  </label>
}

/** Render a labelled native select. The shared control style reserves space for its arrow. */
/** 下拉框字段，可选 hint 说明以字段名旁的问号提示呈现。 */
export function Select({ label, hint, children, ...props }: React.SelectHTMLAttributes<HTMLSelectElement> & { label: string; hint?: string }) {
  const labelId = useId()
  const hintId = labelId + '-hint'
  const description = [props['aria-describedby'], hint && hintId].filter(Boolean).join(' ') || undefined
  return <label className="field">
    <FieldLabel id={labelId} label={label} required={props.required} hint={hint} invalid={props['aria-invalid']} />
    <span className="select-control"><select {...props} aria-labelledby={props['aria-labelledby'] ?? (props['aria-label'] ? undefined : labelId)}
      aria-describedby={description}>{children}</select></span>
    <FieldHint id={hintId} hint={hint} invalid={props['aria-invalid']} />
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

/** 状态标签。停留在页面期间状态发生变化时弹出一次，让用户看到操作已生效；首次显示不播放。 */
export function Status({ status }: { status?: string }) {
  const [initial] = useState(status)
  const labels: Record<string, string> = {
    active: '可用', enabled: '启用', disabled: '停用', success: '连接成功', succeeded: '连接成功', passed: '连接成功', failed: '连接失败',
    testing: '正在测试', draft: '草稿', current: '当前发布', historical: '历史版本', retired: '已下线',
    revoked: '已撤销', expired: '已过期', published: '已发布', registered: '已登记',
  }
  const tone = ['active', 'enabled', 'success', 'succeeded', 'passed', 'current', 'published', 'registered'].includes(status || '') ? 'success'
    : ['failed', 'revoked', 'expired'].includes(status || '') ? 'danger' : status === 'testing' ? 'processing' : status === 'draft' ? 'warning' : 'neutral'
  return <Badge key={status} tone={tone} changed={status !== initial}><i className="status-dot" aria-hidden />{status ? labels[status] || status : '未测试'}</Badge>
}

export function JsonView({ value, label }: { value: JsonObject | unknown[]; label: string }) {
  return <pre className="json-view" tabIndex={0} aria-label={label}>{JSON.stringify(value, null, 2)}</pre>
}

export function AddButton({ children, onClick }: { children: ReactNode; onClick: () => void }) {
  return <Button onClick={onClick}><Plus size={16} aria-hidden="true" />{children}</Button>
}

export function RemoveButton({ name, onClick }: { name: string; onClick: () => void }) {
  return <Button className="icon-button" data-danger title={name} aria-label={name} onClick={onClick}><X size={17} aria-hidden="true" /></Button>
}
