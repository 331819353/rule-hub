import { Braces, Lock, Pencil, Plus, Trash2 } from 'lucide-react'
import { useId, useRef, useState, type FormEvent, type ReactNode } from 'react'
import { admin, collect, objectValue, recordPath, textValue } from './api'
import { OwnerTransfer } from './WorkspaceAdmin'
import { formatParameterValue, parameterShapes, parameterTypeLabel, parameterTypes, parseShapedParameter, rangeParameterTypes, type ParameterAsset, type ParameterReference, type ParameterShape, type ParameterType } from './parameterAssetConfig'
import { DialogHeading, Badge, Button, Card, ConfirmAction, DateInput, Empty, ErrorNotice, Guidance, Loading, PageHead, SearchInput, Select, Success, TableScroll, TextArea, TextInput, useLoad } from './ui'

const blankParameter = {
  name: '', code: '', description: '',
  type: 'string' as ParameterType, shape: 'scalar' as ParameterShape,
  defaultText: '', rangeMin: '', rangeMax: '',
}

const referenceKindLabels: Record<string, string> = {
  datasets: '数据集', scenes: '分析单元',
  'rule-configurations': '规则配置',
  topics: '分析主题',
}

function extractRangeBounds(value: unknown): { rangeMin: string; rangeMax: string } {
  if (value && typeof value === 'object' && !Array.isArray(value)) {
    const obj = objectValue(value)
    return { rangeMin: obj.min != null ? String(obj.min) : '', rangeMax: obj.max != null ? String(obj.max) : '' }
  }
  if (typeof value === 'string' && value.trim()) {
    const parts = value.split(/[,，]/)
    if (parts.length === 2) return { rangeMin: parts[0].trim(), rangeMax: parts[1].trim() }
  }
  return { rangeMin: '', rangeMax: '' }
}

function formatDisplayDefault(item: ParameterAsset): string {
  if (item.default == null) return ''
  if (item.shape === 'range' && typeof item.default === 'object' && !Array.isArray(item.default)) {
    const { rangeMin, rangeMax } = extractRangeBounds(item.default)
    if (rangeMin || rangeMax) return `${rangeMin || '不限'} ~ ${rangeMax || '不限'}`
  }
  return formatParameterValue(item.default, item.shape)
}

function formatReferenceSummary(refs?: ParameterReference[]): string {
  if (!refs?.length) return ''
  return refs.map(ref => `${referenceKindLabels[ref.kind] ?? ref.kind}「${ref.name || ref.code}」`).join('、')
}

/**
 * 参数管理。页面模式带页头与导航；embedded 模式只渲染列表与新增、编辑弹窗，供分析单元等处在弹窗里直接管理参数。
 * 新增、编辑、删除成功后调用 onChange，让调用方刷新自己持有的参数清单。
 */
export function ParameterAssets({ base, csrf, canManage, canTransfer, navigation, embedded = false, onChange }: {
  base: string; csrf: string; canManage: boolean; canTransfer: boolean; navigation?: ReactNode; embedded?: boolean; onChange?: () => void
}) {
  const path = base + '/parameter-assets'
  const result = useLoad(signal => collect<ParameterAsset>('/catalog/parameter-assets', signal), '/catalog/parameter-assets')
  const [filter, setFilter] = useState('')
  const [current, setCurrent] = useState<ParameterAsset>()
  const [form, setForm] = useState(blankParameter)
  const [unlockContract, setUnlockContract] = useState(false)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<unknown>()
  const [feedback, setFeedback] = useState('')
  const dialog = useRef<HTMLDialogElement>(null)
  const headingId = useId()
  const term = filter.trim().toLowerCase()
  const visible = result.data?.filter(item => [item.name, item.code, item.description].some(value => value.toLowerCase().includes(term)))
  const currentRefs = current?.references ?? []
  const contractLocked = currentRefs.length > 0 && !unlockContract

  // Load the stored value into the editor, preserving zero and false as text.
  function open(item?: ParameterAsset) {
    setCurrent(item)
    setUnlockContract(false)
    if (item) {
      const shape = item.shape ?? 'scalar'
      const bounds = shape === 'range' ? extractRangeBounds(item.default) : { rangeMin: '', rangeMax: '' }
      setForm({
        name: item.name,
        code: item.code,
        description: item.description,
        type: item.type,
        shape,
        defaultText: shape === 'range' ? '' : formatParameterValue(item.default, shape),
        ...bounds,
      })
    } else {
      setForm(blankParameter)
    }
    setError(undefined)
    dialog.current?.showModal()
  }

  // Submit blank defaults as null so the same form can clear a saved value.
  async function save(event: FormEvent) {
    event.preventDefault()
    if (busy || !canManage || !form.name.trim()) return
    setBusy(true)
    setError(undefined)
    const details = { name: form.name.trim(), description: form.description.trim() }
    try {
      let defaultValue: unknown = null
      if (form.shape === 'range') {
        const minText = form.rangeMin.trim()
        const maxText = form.rangeMax.trim()
        if (minText || maxText) {
          try {
            defaultValue = parseShapedParameter(`${minText},${maxText}`, 'range', form.type)
          } catch (problem) {
            throw new Error(problem instanceof SyntaxError ? '请检查区间默认值格式。' : textValue((problem as Error).message))
          }
        }
      } else {
        const raw = form.type === 'string' && form.shape === 'scalar' ? form.defaultText : form.defaultText.trim()
        defaultValue = raw
        if (!raw.trim()) defaultValue = null
        else if (form.shape !== 'scalar') {
          try {
            defaultValue = parseShapedParameter(raw, form.shape, form.type)
          } catch (problem) {
            throw new Error(problem instanceof SyntaxError ? '请检查默认值的格式。' : textValue((problem as Error).message))
          }
        }
      }
      const parameter = await admin<ParameterAsset>(current ? (current.scope ? recordPath(current.scope) + '/parameter-assets' : path) + '/' + encodeURIComponent(current.parameterId) : path, {
        method: current ? 'PUT' : 'POST', csrf,
        body: { ...details, code: form.code.trim(), type: form.type, shape: form.shape, default: defaultValue },
      })
      dialog.current?.close()
      setFeedback('已保存「' + parameter.name + '」。')
      result.reload()
      onChange?.()
    } catch (problem) {
      setError(problem)
    } finally {
      setBusy(false)
    }
  }

  const addButton = canManage && <Button primary aria-haspopup="dialog" onClick={() => open()}><Plus size={17} />新增参数</Button>
  const search = <SearchInput label="筛选参数" placeholder="按名称、编码或说明筛选" value={filter} onChange={event => setFilter(event.target.value)} />
  // 弹窗内不再套卡片：筛选与新增并排放在顶部，列表直接跟随。
  // 用普通函数而非组件包裹，避免每次渲染重建外层导致筛选框失焦。
  const frame = (children: ReactNode) => embedded
    ? <div className="fields parameter-manager"><div className="control-row parameter-manager-toolbar">{search}{addButton}</div>{children}</div>
    : <Card icon={Braces} title="参数管理" actions={search}>{children}</Card>
  return <>
    {!embedded && <PageHead title="参数与输出契约" actions={addButton} />}
    {navigation}
    {frame(<>
      {feedback && <Success>{feedback}</Success>}
      {result.loading && <Loading label="正在读取参数" />}
      <ErrorNotice error={result.error} retry={result.reload} />
      {visible?.length ? <TableScroll label="参数列表"><table className="management-list-table">
        <thead><tr><th scope="col">名称</th><th scope="col">编码</th><th scope="col">类型</th><th scope="col">默认值</th><th scope="col">引用情况</th><th scope="col">说明</th>
          {canManage && <th scope="col">操作</th>}</tr></thead>
        <tbody>{visible.map(item => {
          const refs = item.references ?? []
          return <tr key={(item.scope ?? base) + '/' + item.parameterId}>
            <th scope="row" className="management-description">{item.name}</th>
            <td data-label="编码" className="management-description"><code>{item.code}</code></td>
            <td data-label="类型">{parameterTypeLabel(item)}</td>
            <td data-label="默认值" className="management-description">{formatDisplayDefault(item) || '—'}</td>
            <td data-label="引用情况" className="management-description" title={formatReferenceSummary(refs) || undefined}>
              {refs.length > 0 ? <Badge tone="primary"><Lock size={12} aria-hidden="true" />{refs.length} 处引用</Badge> : <span className="muted">未引用</span>}
            </td>
            <td data-label="说明" className="management-description row-description">{item.description || '—'}</td>
            {canManage && <td className="row-actions"><div className="actions management-table-actions"><Button className="compact-button" aria-label={'编辑' + item.name} aria-haspopup="dialog" onClick={() => open(item)}><Pencil size={15} />编辑</Button>
              <DeleteParameter item={item} path={item.scope ? recordPath(item.scope) : base} csrf={csrf} disabled={busy || refs.length > 0}
                onDelete={() => { setFeedback('已删除「' + item.name + '」。'); result.reload(); onChange?.() }} />
              {canTransfer && <OwnerTransfer base={item.scope ? recordPath(item.scope) : base} kind="parameter-assets"
                code={item.parameterId} ownerId={item.ownerId} csrf={csrf} compact onTransfer={result.reload} />}
            </div></td>}
          </tr>
        })}</tbody>
      </table></TableScroll> : visible && <Empty kind={term ? 'filter' : 'empty'}>{term ? '没有符合条件的参数。' : '还没有参数。'}</Empty>}
    </>)}
    {canManage && <dialog ref={dialog} className="dialog dialog-panes" aria-labelledby={headingId} onCancel={event => { if (busy) event.preventDefault() }}>
      <form className="dialog-form" aria-busy={busy} onSubmit={event => void save(event)}>
        <DialogHeading id={headingId} pending={busy}>{current ? '编辑参数' : '新增参数'}</DialogHeading>
        <div className="fields dialog-body">
          <ErrorNotice error={error} />
          {currentRefs.length > 0 && <Guidance tone={unlockContract ? 'warning' : undefined}>
            <p><strong>已被 {currentRefs.length} 个下游对象引用：</strong>{formatReferenceSummary(currentRefs)}。</p>
            <p>为保护外部接口契约与下游筛选条件，「编码」「类型」「入参形态」已默认锁定；名称、默认值与说明可直接安全修改。</p>
            <label className="check" style={{ marginTop: 6 }}>
              <input type="checkbox" checked={unlockContract} disabled={busy}
                onChange={event => setUnlockContract(event.target.checked)} />
              解锁修改契约字段（可能影响下游草稿与下次发版契约）
            </label>
          </Guidance>}
          <div className="field-grid management-pair">
            <TextInput label="名称" required value={form.name} readOnly={busy}
              onChange={event => setForm({ ...form, name: event.target.value })} />
            <TextInput label="编码" required value={form.code} maxLength={64} pattern="[A-Za-z0-9][A-Za-z0-9_\-]*"
              readOnly={busy || contractLocked} disabled={busy || contractLocked} hint="编码是主题对外接口的请求参数名（params.{编码}）。"
              onChange={event => setForm({ ...form, code: event.target.value })} />
          </div>
          <div className="field-grid management-pair">
            <Select label="类型" disabled={busy || contractLocked} value={form.type} onChange={event => {
              const type = event.target.value as ParameterType
              const shape = form.shape === 'range' && !rangeParameterTypes.includes(type) ? 'scalar' : form.shape
              setForm({ ...form, type, shape, defaultText: type === 'boolean' && shape === 'scalar' ? '' : form.defaultText, rangeMin: '', rangeMax: '' })
            }}>
              {Object.entries(parameterTypes).map(([type, name]) => <option key={type} value={type}>{name}</option>)}
            </Select>
            <Select label="入参形态" disabled={busy || contractLocked} value={form.shape}
              onChange={event => {
                const shape = event.target.value as ParameterShape
                setForm({ ...form, shape, defaultText: form.type === 'boolean' && shape === 'scalar' ? '' : form.defaultText })
              }}>
              {Object.entries(parameterShapes).map(([shape, name]) => <option key={shape} value={shape}
                disabled={shape === 'range' && !rangeParameterTypes.includes(form.type)}>{name}</option>)}
            </Select>
          </div>
          {form.shape === 'range' ? <div className="fields" style={{ gap: 'var(--space-2)' }}>
            <div className="field-grid management-pair">
              {form.type === 'date' ? <>
                <DateInput label="默认值下界（起始日期）" value={form.rangeMin} readOnly={busy}
                  onValueChange={rangeMin => setForm({ ...form, rangeMin })} />
                <DateInput label="默认值上界（结束日期）" value={form.rangeMax} readOnly={busy}
                  onValueChange={rangeMax => setForm({ ...form, rangeMax })} />
              </> : <>
                <TextInput label="默认值下界（最小值）" readOnly={busy} value={form.rangeMin}
                  inputMode={form.type === 'integer' ? 'numeric' : form.type === 'decimal' ? 'decimal' : undefined}
                  placeholder={form.type === 'timestamp' ? '2026-01-01T00:00:00+08:00' : '留空表示不限下界'}
                  onChange={event => setForm({ ...form, rangeMin: event.target.value })} />
                <TextInput label="默认值上界（最大值）" readOnly={busy} value={form.rangeMax}
                  inputMode={form.type === 'integer' ? 'numeric' : form.type === 'decimal' ? 'decimal' : undefined}
                  placeholder={form.type === 'timestamp' ? '2026-01-31T23:59:59+08:00' : '留空表示不限上界'}
                  onChange={event => setForm({ ...form, rangeMax: event.target.value })} />
              </>}
            </div>
            <small className="field-hint">平台内预览及外部 API 调用未传此参数时均自动采用该默认区间；可仅填写单侧边界。</small>
          </div> : form.type === 'boolean' && form.shape === 'scalar'
            ? <Select label="默认值" name="default" disabled={busy} value={form.defaultText}
              onChange={event => setForm({ ...form, defaultText: event.target.value })}>
              <option value="">未设置</option><option value="true">是</option><option value="false">否</option>
            </Select>
            : form.type === 'date' && form.shape === 'scalar'
              ? <DateInput label="默认值" value={form.defaultText} readOnly={busy} hint={defaultHint(form.type, form.shape)}
                onValueChange={defaultText => setForm({ ...form, defaultText })} />
              : <TextInput label="默认值" name="default" readOnly={busy} value={form.defaultText}
                placeholder={listExamplePlaceholder(form.type, form.shape)}
                hint={defaultHint(form.type, form.shape)} onChange={event => setForm({ ...form, defaultText: event.target.value })} />}
          <TextArea label="说明" value={form.description} rows={3} readOnly={busy}
            onChange={event => setForm({ ...form, description: event.target.value })} />
        </div>
        <div className="dialog-actions">
          <Button disabled={busy} onClick={() => dialog.current?.close()}>取消</Button>
          <Button primary type="submit" busy={busy} disabled={!form.name.trim()}>{busy ? '正在保存…' : '保存'}</Button>
        </div>
      </form>
    </dialog>}
  </>
}

function listExamplePlaceholder(type: ParameterType, shape: ParameterShape): string | undefined {
  if (shape === 'list') {
    switch (type) {
      case 'date': return '例如：2026-01-01,2026-02-01'
      case 'timestamp': return '例如：2026-01-01T00:00:00+08:00,2026-02-01T00:00:00+08:00'
      case 'integer': return '例如：10,20,30'
      case 'decimal': return '例如：10.5,20.0,35.8'
      case 'boolean': return '例如：true,false'
      default: return '例如：冰箱,洗衣机,空调'
    }
  }
  if (type === 'timestamp') return '例如：2026-01-01T00:00:00+08:00'
  if (type === 'integer') return '例如：100'
  if (type === 'decimal') return '例如：99.5'
  return undefined
}

// Give list and range defaults accurate, type-aware examples and clarify runtime behavior.
function defaultHint(type: ParameterType, shape: ParameterShape) {
  const example = listExamplePlaceholder(type, shape)
  const shapeHint = shape === 'list' ? `多个值用逗号分隔（${example}）。` : ''
  const formatHint = type === 'date' ? '日期格式为 YYYY-MM-DD。' : type === 'timestamp' ? '时间戳使用 RFC3339（如 2026-01-01T00:00:00+08:00）。' : ''
  return '平台内预览及外部 API 调用未传此参数时均自动采用该默认值。' + shapeHint + formatHint
}

function DeleteParameter({ item, path, csrf, disabled, onDelete }: {
  item: ParameterAsset; path: string; csrf: string; disabled?: boolean; onDelete: () => void
}) {
  return <ConfirmAction compact danger disabled={disabled}
    title={'删除参数「' + item.name + '」'} label={'删除参数 ' + item.name}
    description="被分析单元、主题或已发布规则配置使用的参数无法删除；请先解除引用。删除后编码可被重新使用。"
    confirmLabel="删除" pendingLabel="正在删除…"
    action={async () => { await admin(path + '/parameter-assets/' + encodeURIComponent(item.parameterId), { method: 'DELETE', csrf }); onDelete() }}>
    <Trash2 size={15} />删除
  </ConfirmAction>
}

/**
 * “参数管理”按钮与弹窗：在当前页面打开参数清单，可直接新增、编辑参数，不跳转页面。
 * 打开时与参数变更后都会调用 onChange，让调用方刷新可选参数。
 */
export function ParameterManagerDialog({ base, csrf, canManage, onChange }: {
  base: string; csrf: string; canManage: boolean; onChange: () => void
}) {
  const dialog = useRef<HTMLDialogElement>(null)
  const headingId = useId()
  const [opened, setOpened] = useState(false)
  return <>
    <Button aria-haspopup="dialog" onClick={() => { setOpened(true); dialog.current?.showModal() }}><Braces size={16} aria-hidden="true" />参数管理</Button>
    <dialog ref={dialog} className="dialog dialog-wide parameter-manager-dialog" aria-labelledby={headingId}
      onClose={event => {
        // React 会把内层“新增/编辑参数”弹窗的 close 事件冒泡到这里，只处理外层弹窗自身的关闭。
        if (event.target !== event.currentTarget) return
        setOpened(false); onChange()
      }}>
      <DialogHeading id={headingId}>参数管理</DialogHeading>
      <div className="dialog-body">
        {/* 关闭后卸载，下次打开重新读取最新参数。 */}
        {opened && <ParameterAssets base={base} csrf={csrf} canManage={canManage} canTransfer={false} embedded onChange={onChange} />}
      </div>
      <div className="dialog-actions"><Button onClick={() => dialog.current?.close()}>关闭</Button></div>
    </dialog>
  </>
}
